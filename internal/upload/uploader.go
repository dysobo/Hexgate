package upload

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/strm"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
	"github.com/Qoo-330ml/Hexgate/pkg/ed2k"
	"github.com/Qoo-330ml/Hexgate/pkg/strmpath"
)

type UploadDriver interface {
	ListFiles(ctx context.Context, dirID string) ([]vfs.File, error)
	MakeDir(ctx context.Context, parentID, dirName string) (*vfs.File, error)
	UploadFile(ctx context.Context, dirID, localPath string) (*vfs.UploadResult, error)
	TryRapidUpload(ctx context.Context, dirID, localPath string) (*vfs.UploadResult, bool, error)
	Delete(ctx context.Context, fileIDs ...string) error
	LoginCheck() error
}

type uploadWithoutPickCodeDriver interface {
	UploadFileWithoutPickCode(ctx context.Context, dirID, localPath string) (*vfs.UploadResult, error)
}

type uploadStrmGenerateDriver interface {
	UploadDriver
	GetFileByPath(ctx context.Context, path string) (*vfs.File, error)
	ExportDirTree(ctx context.Context, dirID string, timeout time.Duration) ([]string, error)
	ExportDirTreeEntries(ctx context.Context, dirID, rootPath string, timeout time.Duration) ([]vfs.File, error)
}

type dirTreeExporter interface {
	ExportDirTree(ctx context.Context, dirID string, timeout time.Duration) ([]string, error)
}

type rapidUploadCapability interface {
	SupportsRapidUpload() bool
}

type uploadDriverStorageMeta interface {
	Kind() vfs.Kind
	GetAccountName() string
}

type FileStatus string

const (
	StatusPending   FileStatus = "pending"
	StatusUploading FileStatus = "uploading"
	StatusSkipped   FileStatus = "skipped"
	StatusUploaded  FileStatus = "uploaded"
	StatusFailed    FileStatus = "failed"
	StatusCanceled  FileStatus = "canceled"
)

var rapidUploadCooldowns = []time.Duration{
	30 * time.Minute,
	90 * time.Minute,
}

const uploadFileInterval = time.Second
const normalUploadStrmFullGenerationThreshold = 2
const uploadManifestFileName = ".hexgate-upload-cache.json"

type FileEntry struct {
	RelPath    string     `json:"rel_path"`
	AbsPath    string     `json:"abs_path"`
	Size       int64      `json:"size"`
	ModTime    time.Time  `json:"mod_time"`
	LocalSHA1  string     `json:"local_sha1"`
	RemoteSHA1 string     `json:"remote_sha1"`
	Status     FileStatus `json:"status"`
	Message    string     `json:"message"`
}

type indexedFile struct {
	Index int
	File  FileEntry
}

type uploadStrmCandidate struct {
	RelPath     string
	RemotePath  string
	TargetDirID string
	FileName    string
	PickCode    string
}

type uploadManifest struct {
	Version int                            `json:"version"`
	Entries map[string]uploadManifestEntry `json:"entries"`
	dirty   bool                           `json:"-"`
}

type uploadManifestEntry struct {
	TaskName        string `json:"task_name"`
	DriverName      string `json:"driver_name,omitempty"`
	RemotePath      string `json:"remote_path"`
	RelPath         string `json:"rel_path"`
	FileSize        int64  `json:"file_size"`
	ModTimeUnixNano int64  `json:"mod_time_unix_nano"`
	SHA1            string `json:"sha1"`
	ED2K            string `json:"ed2k,omitempty"`
	PickCode        string `json:"pick_code,omitempty"`
	Status          string `json:"status"`
	UpdatedAt       string `json:"updated_at"`
}

type TaskProgress struct {
	TaskName  string      `json:"task_name"`
	Running   bool        `json:"running"`
	Total     int         `json:"total"`
	Completed int         `json:"completed"`
	Skipped   int         `json:"skipped"`
	Failed    int         `json:"failed"`
	Files     []FileEntry `json:"files"`
	StartTime *time.Time  `json:"start_time"`
	EndTime   *time.Time  `json:"end_time"`
}

type Uploader struct {
	configPath string
	logger     *zap.SugaredLogger
	store      *database.Store

	mu                  sync.Mutex
	manifestMu          sync.Mutex
	running             map[int]context.CancelFunc
	progress            map[int]*TaskProgress
	strmRunner          func(ctx context.Context, taskIndex int, remotePaths []string) error
	onUploadDirComplete func(ctx context.Context, driverName, remoteDir string)
}

func (u *Uploader) SetPostUploadHooks(
	strmRunner func(ctx context.Context, taskIndex int, remotePaths []string) error,
	onUploadDirComplete func(ctx context.Context, driverName, remoteDir string),
) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.strmRunner = strmRunner
	u.onUploadDirComplete = onUploadDirComplete
}

type remotePathIndex struct {
	treeDirs      map[string]bool
	dirIDCache    map[string]string
	childrenCache map[string]map[string]*vfs.File
	checkedDirs   map[string]bool
}

func newRemotePathIndex(rootPath, rootDirID string) *remotePathIndex {
	idx := &remotePathIndex{
		treeDirs:      make(map[string]bool),
		dirIDCache:    make(map[string]string),
		childrenCache: make(map[string]map[string]*vfs.File),
		checkedDirs:   make(map[string]bool),
	}
	idx.cacheDirID(rootPath, rootDirID)
	return idx
}

func normalizeRemotePath(path string) string {
	clean := strings.Trim(filepath.Clean(strings.TrimSpace(path)), "/")
	if clean == "." {
		return ""
	}
	return clean
}

func (i *remotePathIndex) cacheDirID(path, dirID string) {
	path = normalizeRemotePath(path)
	i.dirIDCache[path] = dirID
}

func (i *remotePathIndex) getDirID(path string) (string, bool) {
	path = normalizeRemotePath(path)
	dirID, ok := i.dirIDCache[path]
	return dirID, ok
}

func (i *remotePathIndex) loadTree(paths []string) {
	for _, p := range paths {
		clean := normalizeRemotePath(p)
		if clean == "" {
			continue
		}
		cur := clean
		for {
			i.treeDirs[cur] = true
			if cur == "" {
				break
			}
			parent := filepath.Dir(cur)
			parent = normalizeRemotePath(parent)
			if parent == cur || parent == "." {
				if parent != "" {
					i.treeDirs[parent] = true
				}
				break
			}
			cur = parent
		}
	}
}

func (i *remotePathIndex) mayContainDir(path string) bool {
	path = normalizeRemotePath(path)
	if path == "" {
		return true
	}
	if len(i.treeDirs) == 0 {
		return true
	}
	return i.treeDirs[path]
}

func (i *remotePathIndex) markChecked(path string) {
	i.checkedDirs[normalizeRemotePath(path)] = true
}

func (i *remotePathIndex) isChecked(path string) bool {
	return i.checkedDirs[normalizeRemotePath(path)]
}

func NewUploader(configPath string, logger *zap.SugaredLogger) *Uploader {
	return &Uploader{
		configPath: configPath,
		logger:     logger,
		running:    make(map[int]context.CancelFunc),
		progress:   make(map[int]*TaskProgress),
	}
}

func (u *Uploader) SetStore(store *database.Store) {
	u.store = store
}

func (u *Uploader) reloadConfig() (*gcfg.Config, error) {
	return gcfg.Load(u.configPath)
}

func (u *Uploader) getDriverForTask(taskIndex int) (UploadDriver, error) {
	cfg, err := u.reloadConfig()
	if err != nil {
		return nil, fmt.Errorf("加载配置失败: %w", err)
	}

	var requested string
	if taskIndex >= 0 && taskIndex < len(cfg.Upload.Tasks) {
		task := cfg.Upload.Tasks[taskIndex]
		requested = strings.TrimSpace(task.DriverName)
		if requested == "" {
			requested = strings.TrimSpace(task.CookieName)
		}
	}

	activeCookies := cfg.ActiveCookies()
	activeOpenAccounts := cfg.ActiveOpen115Accounts()

	buildCookieDriver := func(active gcfg.CookieEntry) (UploadDriver, error) {
		dd, err := dualdriver.NewCookie115DualDriver(active.Name, active.Cookie, cfg.Cookies.QPS, "")
		if err != nil {
			return nil, err
		}
		if err := dd.LoginCheck(); err != nil {
			return nil, fmt.Errorf("115 登录失败: %w", err)
		}
		return dd, nil
	}

	buildStorageDriver := func(storage gcfg.PluginInstance) (UploadDriver, error) {
		dd, err := dualdriver.NewPluginInstanceDualDriver(storage)
		if err != nil {
			return nil, fmt.Errorf("初始化网盘存储失败 [%s]: %w", storage.Name, err)
		}
		if err := dd.LoginCheck(); err != nil {
			return nil, fmt.Errorf("网盘存储连接检查失败 [%s]: %w", storage.Name, err)
		}
		return dd, nil
	}

	if requested != "" {
		if storage := cfg.FindStoragePluginByName(requested); storage != nil && strings.EqualFold(strings.TrimSpace(storage.Name), requested) {
			return buildStorageDriver(*storage)
		}
		for _, active := range activeCookies {
			if strings.EqualFold(strings.TrimSpace(active.Name), requested) {
				return buildCookieDriver(active)
			}
		}
		if acc := cfg.FindLogicalMain115Account(requested); acc != nil {
			return buildCookieDriver(acc.Entry)
		}
		for _, openAcc := range activeOpenAccounts {
			if strings.EqualFold(strings.TrimSpace(openAcc.Name), requested) {
				return nil, fmt.Errorf("115 开放平台账号「%s」暂不支持文件上传，请改用 115 Cookie 账号或 WebDAV/OpenList 网盘存储", openAcc.Name)
			}
		}
		return nil, fmt.Errorf("上传任务指定的网盘驱动不可用: %s", requested)
	}

	// 当前 Open115 插件实例尚未实现 VFS 写/上传接口（CapUploadStream/CapVFSWrite），
	// 不将其混入自动轮询上传池，避免随机抽中后在深层报 ErrCodeUnsupported。
	if len(activeCookies) == 0 {
		if storage := cfg.FirstActiveStoragePlugin(); storage != nil {
			return buildStorageDriver(*storage)
		}
		if len(activeOpenAccounts) > 0 {
			return nil, fmt.Errorf("当前仅配置了 115 开放平台（Open115）账号，暂不支持文件上传，请配置 115 Cookie 账号或 WebDAV/OpenList 网盘存储")
		}
		return nil, fmt.Errorf("没有可用的 115 账号或 WebDAV/OpenList 网盘存储")
	}
	driverIndex := taskIndex
	if driverIndex < 0 {
		driverIndex = 0
	}
	driverIndex %= len(activeCookies)

	return buildCookieDriver(activeCookies[driverIndex])
}

type uploadDirResolver interface {
	GetDirByPath(ctx context.Context, path string) (*vfs.File, error)
}

type uploadPathResolver interface {
	GetFileByPath(ctx context.Context, path string) (*vfs.File, error)
}

func resolveUploadDirDirect(ctx context.Context, d UploadDriver, normalized string) (*vfs.File, error) {
	if resolver, ok := d.(uploadDirResolver); ok {
		return resolver.GetDirByPath(ctx, normalized)
	}
	if resolver, ok := d.(uploadPathResolver); ok {
		return resolver.GetFileByPath(ctx, normalized)
	}
	return nil, nil
}

func (u *Uploader) ensureRemoteDir(ctx context.Context, d UploadDriver, idx *remotePathIndex, remotePath string) (string, error) {
	normalized := normalizeRemotePath(remotePath)
	if normalized == "" {
		return "0", nil
	}

	parts := strings.Split(normalized, "/")
	currentPath := ""
	currentDirID := "0"
	startIdx := 0

	if idx != nil {
		if cachedID, ok := idx.getDirID(""); ok {
			currentDirID = cachedID
		}
		for i := len(parts); i >= 1; i-- {
			prefix := strings.Join(parts[:i], "/")
			if cachedID, ok := idx.getDirID(prefix); ok {
				currentPath = prefix
				currentDirID = cachedID
				startIdx = i
				break
			}
		}
	}

	// 若目标目录尚未命中本地索引，优先用 GetDirByPath（115 底层仅发 1 次 files/getid，避免未命中 4 连击）直达。
	if startIdx < len(parts) {
		if existing, err := resolveUploadDirDirect(ctx, d, normalized); err == nil && existing != nil && existing.ID != "" && existing.IsDir() {
			if idx != nil {
				idx.cacheDirID(normalized, existing.ID)
			}
			return existing.ID, nil
		}
		if startIdx == 0 && len(parts) > 1 {
			parentPath := strings.Join(parts[:len(parts)-1], "/")
			if parentFile, err := resolveUploadDirDirect(ctx, d, parentPath); err == nil && parentFile != nil && parentFile.ID != "" && parentFile.IsDir() {
				currentPath = parentPath
				currentDirID = parentFile.ID
				startIdx = len(parts) - 1
				if idx != nil {
					idx.cacheDirID(parentPath, parentFile.ID)
				}
			}
		}
	}

	for _, part := range parts[startIdx:] {
		if part == "" {
			continue
		}

		if currentPath == "" {
			currentPath = part
		} else {
			currentPath += "/" + part
		}

		if idx != nil {
			if cachedID, ok := idx.getDirID(currentPath); ok {
				currentDirID = cachedID
				continue
			}
		}

		files, err := d.ListFiles(ctx, currentDirID)
		if err != nil {
			return "", fmt.Errorf("列出目录失败 (dirID=%s): %w", currentDirID, err)
		}

		found := false
		for _, f := range files {
			if f.Name == part && f.IsDir() {
				currentDirID = f.ID
				found = true
				if idx != nil {
					idx.cacheDirID(currentPath, currentDirID)
				}
				break
			}
		}

		if !found {
			newDir, err := d.MakeDir(ctx, currentDirID, part)
			if err != nil {
				// Concurrent creator may have created the directory; re-list to recover.
				if retryFiles, listErr := d.ListFiles(ctx, currentDirID); listErr == nil {
					for _, rf := range retryFiles {
						if rf.Name == part && rf.IsDir() {
							newDir = &rf
							err = nil
							break
						}
					}
				}
			}
			if err != nil {
				return "", fmt.Errorf("创建目录失败 (%s/%s): %w", currentDirID, part, err)
			}
			currentDirID = newDir.ID
			if idx != nil {
				idx.cacheDirID(currentPath, currentDirID)
			}
			u.logger.Infof("创建远程目录: %s (ID=%s)", part, currentDirID)
		}
	}

	return currentDirID, nil
}

func (u *Uploader) resolveRemoteDir(ctx context.Context, d UploadDriver, remotePath string) (string, error) {
	normalized := normalizeRemotePath(remotePath)
	if normalized == "" {
		return "0", nil
	}

	if existing, err := resolveUploadDirDirect(ctx, d, normalized); err == nil && existing != nil && existing.ID != "" {
		if !existing.IsDir() {
			return "", fmt.Errorf("远程路径不是目录: %s", normalized)
		}
		return existing.ID, nil
	} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", err
	}

	parts := strings.Split(normalized, "/")
	currentDirID := "0"
	currentPath := ""

	for _, part := range parts {
		if part == "" {
			continue
		}
		if currentPath == "" {
			currentPath = part
		} else {
			currentPath += "/" + part
		}

		files, err := d.ListFiles(ctx, currentDirID)
		if err != nil {
			return "", fmt.Errorf("列出远程目录失败 (%s): %w", currentPath, err)
		}

		found := false
		for _, f := range files {
			if f.Name == part {
				if !f.IsDir() {
					return "", fmt.Errorf("远程路径不是目录: %s", currentPath)
				}
				currentDirID = f.ID
				found = true
				break
			}
		}
		if !found {
			return "", fmt.Errorf("远程目录不存在: %s", currentPath)
		}
	}

	return currentDirID, nil
}

func (u *Uploader) listRemoteChildren(ctx context.Context, d UploadDriver, dirID string, idx *remotePathIndex, remotePath string) (map[string]*vfs.File, error) {
	if idx != nil {
		if cached, ok := idx.childrenCache[dirID]; ok {
			return cached, nil
		}
	}

	files, err := d.ListFiles(ctx, dirID)
	if err != nil {
		return nil, err
	}
	result := make(map[string]*vfs.File, len(files))
	for i := range files {
		f := &files[i]
		result[f.Name] = f
		if f.IsDir() && idx != nil {
			childPath := remotePath
			if childPath != "" {
				childPath += "/"
			}
			childPath += f.Name
			idx.cacheDirID(childPath, f.ID)
		}
	}
	if idx != nil {
		idx.childrenCache[dirID] = result
	}
	return result, nil
}

func (u *Uploader) listRemoteFiles(ctx context.Context, d UploadDriver, dirID string) (map[string]*vfs.File, error) {
	result := make(map[string]*vfs.File)

	var listAll func(parentID string, prefix string) error
	listAll = func(parentID string, prefix string) error {
		files, err := d.ListFiles(ctx, parentID)
		if err != nil {
			return err
		}
		for i := range files {
			f := &files[i]
			if f.IsDir() {
				subPrefix := f.Name
				if prefix != "" {
					subPrefix = prefix + "/" + f.Name
				}
				if err := listAll(f.ID, subPrefix); err != nil {
					return fmt.Errorf("递归列出子目录失败 (ID=%s, path=%s): %w", f.ID, subPrefix, err)
				}
			} else {
				key := f.Name
				if prefix != "" {
					key = prefix + "/" + f.Name
				}
				result[key] = f
			}
		}
		return nil
	}

	if err := listAll(dirID, ""); err != nil {
		return nil, err
	}
	return result, nil
}

func (u *Uploader) buildRemotePathIndex(ctx context.Context, d UploadDriver, rootRemotePath, rootDirID string) (*remotePathIndex, error) {
	idx := newRemotePathIndex(rootRemotePath, rootDirID)
	_, storageType := driverStorageMeta(d)
	if isCustomVFSStorage(storageType) {
		return idx, nil
	}
	exporter, ok := d.(dirTreeExporter)
	if !ok {
		return idx, nil
	}

	paths, err := exporter.ExportDirTree(ctx, rootDirID, 5*time.Minute)
	if err != nil {
		return idx, err
	}
	idx.loadTree(paths)
	return idx, nil
}

func groupIndexedFilesByDir(files []indexedFile, remoteRoot string) map[string][]indexedFile {
	result := make(map[string][]indexedFile)
	root := normalizeRemotePath(remoteRoot)
	for _, item := range files {
		relDir := normalizeRemotePath(filepath.ToSlash(filepath.Dir(item.File.RelPath)))
		remoteDir := root
		if relDir != "" && relDir != "." {
			if remoteDir != "" {
				remoteDir += "/"
			}
			remoteDir += relDir
		}
		result[remoteDir] = append(result[remoteDir], item)
	}
	return result
}

func sortedRemoteDirs(groups map[string][]indexedFile) []string {
	dirs := make([]string, 0, len(groups))
	for dir := range groups {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs
}

func (u *Uploader) calcFileSHA1(path string) (string, error) {
	sha1Val, _, err := u.calcFileHashes(path)
	return sha1Val, err
}

// calcFileHashes computes SHA1 and full eD2k link in a single sequential read pass.
func (u *Uploader) calcFileHashes(path string) (string, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	hSHA1 := sha1.New()
	hED2K := ed2k.New()
	if _, err := io.Copy(io.MultiWriter(hSHA1, hED2K), f); err != nil {
		return "", "", err
	}
	sha1Hex := strings.ToUpper(hex.EncodeToString(hSHA1.Sum(nil)))
	ed2kLink := ed2k.FormatLink(filepath.Base(path), hED2K.TotalSize(), hED2K.SumHex())
	return sha1Hex, ed2kLink, nil
}

func (u *Uploader) fallbackUploadManifestPath(localPath string) string {
	if strings.TrimSpace(u.configPath) == "" {
		return ""
	}
	absLocal, err := filepath.Abs(localPath)
	if err != nil {
		absLocal = filepath.Clean(localPath)
	}
	sum := sha1.Sum([]byte(absLocal))
	return filepath.Join(filepath.Dir(u.configPath), "cache", "upload-manifests", hex.EncodeToString(sum[:])+".json")
}

func (u *Uploader) readUploadManifestFile(path string) (*uploadManifest, bool) {
	if strings.TrimSpace(path) == "" {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			u.logger.Warnf("读取上传缓存失败 (%s): %v", path, err)
		}
		return nil, false
	}
	m := &uploadManifest{Version: 1, Entries: make(map[string]uploadManifestEntry)}
	if err := json.Unmarshal(data, m); err != nil {
		u.logger.Warnf("解析上传缓存失败 (%s)，将忽略旧缓存: %v", path, err)
		return nil, false
	}
	if m.Entries == nil {
		m.Entries = make(map[string]uploadManifestEntry)
	}
	return m, true
}

func mergeUploadManifestEntries(dst, src *uploadManifest) {
	if dst == nil || src == nil {
		return
	}
	for k, entry := range src.Entries {
		existing, ok := dst.Entries[k]
		if !ok || entry.UpdatedAt > existing.UpdatedAt {
			dst.Entries[k] = entry
		}
	}
}

func (u *Uploader) loadUploadManifest(localPath string) *uploadManifest {
	u.manifestMu.Lock()
	defer u.manifestMu.Unlock()
	return u.loadUploadManifestLocked(localPath)
}

func (u *Uploader) loadUploadManifestLocked(localPath string) *uploadManifest {
	m := &uploadManifest{Version: 1, Entries: make(map[string]uploadManifestEntry)}
	if strings.TrimSpace(localPath) == "" {
		return m
	}
	if localM, ok := u.readUploadManifestFile(filepath.Join(localPath, uploadManifestFileName)); ok {
		mergeUploadManifestEntries(m, localM)
	}
	if fallbackPath := u.fallbackUploadManifestPath(localPath); fallbackPath != "" {
		if fallbackM, ok := u.readUploadManifestFile(fallbackPath); ok {
			mergeUploadManifestEntries(m, fallbackM)
		}
	}
	m.dirty = false
	return m
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	cleanup := func() {
		_ = os.Remove(tmp)
	}
	if err := tmpFile.Chmod(perm); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		cleanup()
		return err
	}
	return nil
}

func (u *Uploader) saveUploadManifest(localPath string, m *uploadManifest) {
	if m == nil || !m.dirty || strings.TrimSpace(localPath) == "" {
		return
	}
	u.manifestMu.Lock()
	defer u.manifestMu.Unlock()

	merged := u.loadUploadManifestLocked(localPath)
	for k, entry := range m.Entries {
		existing, ok := merged.Entries[k]
		if !ok || entry.UpdatedAt >= existing.UpdatedAt {
			merged.Entries[k] = entry
		}
	}
	merged.Version = 1
	data, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		u.logger.Warnf("序列化上传缓存失败: %v", err)
		return
	}
	primaryPath := filepath.Join(localPath, uploadManifestFileName)
	if err := writeFileAtomic(primaryPath, data, 0600); err == nil {
		m.Entries = merged.Entries
		m.dirty = false
		return
	} else {
		fallbackPath := u.fallbackUploadManifestPath(localPath)
		if fallbackPath != "" {
			if fbErr := writeFileAtomic(fallbackPath, data, 0600); fbErr == nil {
				m.Entries = merged.Entries
				m.dirty = false
				return
			} else {
				u.logger.Warnf("写入上传缓存失败 (本地=%v, 备用=%v)", err, fbErr)
				return
			}
		}
		u.logger.Warnf("保存上传缓存失败: %v", err)
	}
}

func uploadTaskDriverKey(task gcfg.UploadTask) string {
	driverKey := strings.TrimSpace(task.DriverName)
	if driverKey == "" {
		driverKey = strings.TrimSpace(task.CookieName)
	}
	return driverKey
}

func normalizeUploadConflictMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "overwrite":
		return "overwrite"
	default:
		return "skip"
	}
}

func uploadManifestKey(task gcfg.UploadTask, relPath string) string {
	return strings.Join([]string{uploadTaskDriverKey(task), normalizeRemotePath(task.RemotePath), filepath.ToSlash(relPath)}, "|")
}

func manifestEntryReusableForTask(entry uploadManifestEntry, task gcfg.UploadTask) bool {
	if entry.SHA1 == "" {
		return false
	}
	status := strings.ToLower(strings.TrimSpace(entry.Status))
	if status == "uploaded" {
		return true
	}
	if status == "skipped" {
		return normalizeUploadConflictMode(task.ConflictMode) == "skip"
	}
	return false
}

func uploadManifestEntryMatches(entry uploadManifestEntry, lf FileEntry) bool {
	return entry.FileSize == lf.Size && entry.ModTimeUnixNano == lf.ModTime.UnixNano() && entry.SHA1 != ""
}

func (u *Uploader) findManifestEntry(m *uploadManifest, task gcfg.UploadTask, relPath string) (uploadManifestEntry, bool) {
	if m == nil {
		return uploadManifestEntry{}, false
	}
	entry, ok := m.Entries[uploadManifestKey(task, relPath)]
	return entry, ok
}

func (u *Uploader) cachedFileSHA1(m *uploadManifest, task gcfg.UploadTask, lf FileEntry) (string, bool) {
	entry, ok := u.findManifestEntry(m, task, lf.RelPath)
	if !ok || !manifestEntryReusableForTask(entry, task) || !uploadManifestEntryMatches(entry, lf) {
		return "", false
	}
	return strings.ToUpper(entry.SHA1), true
}

func (u *Uploader) cachedFileHashes(m *uploadManifest, task gcfg.UploadTask, lf FileEntry) (string, string, bool) {
	entry, ok := u.findManifestEntry(m, task, lf.RelPath)
	if !ok || !uploadManifestEntryMatches(entry, lf) {
		return "", "", false
	}
	return strings.ToUpper(entry.SHA1), strings.TrimSpace(entry.ED2K), true
}

func (u *Uploader) calcFileSHA1Cached(m *uploadManifest, task gcfg.UploadTask, lf FileEntry) (string, error) {
	if sha1Value, ok := u.cachedFileSHA1(m, task, lf); ok {
		return sha1Value, nil
	}
	return u.calcFileSHA1(lf.AbsPath)
}

func (u *Uploader) calcFileHashesCached(m *uploadManifest, task gcfg.UploadTask, lf FileEntry) (string, string, error) {
	if sha1Value, ed2kLink, ok := u.cachedFileHashes(m, task, lf); ok && ed2kLink != "" {
		return sha1Value, ed2kLink, nil
	}
	return u.calcFileHashes(lf.AbsPath)
}

func (u *Uploader) rememberUploadedFile(m *uploadManifest, task gcfg.UploadTask, lf FileEntry, sha1Value, status string, extras ...string) {
	if m == nil || sha1Value == "" {
		return
	}
	ed2kVal := ""
	if len(extras) > 0 {
		ed2kVal = strings.TrimSpace(extras[0])
	}
	pickCodeVal := ""
	if len(extras) > 1 {
		pickCodeVal = strings.TrimSpace(extras[1])
	}
	key := uploadManifestKey(task, lf.RelPath)
	next := uploadManifestEntry{
		TaskName:        task.Name,
		DriverName:      uploadTaskDriverKey(task),
		RemotePath:      normalizeRemotePath(task.RemotePath),
		RelPath:         filepath.ToSlash(lf.RelPath),
		FileSize:        lf.Size,
		ModTimeUnixNano: lf.ModTime.UnixNano(),
		SHA1:            strings.ToUpper(sha1Value),
		ED2K:            ed2kVal,
		PickCode:        pickCodeVal,
		Status:          status,
		UpdatedAt:       time.Now().Format(time.RFC3339Nano),
	}
	if existing, ok := m.Entries[key]; ok {
		if next.PickCode == "" && existing.PickCode != "" {
			next.PickCode = existing.PickCode
		}
		if existing.TaskName == next.TaskName &&
			existing.DriverName == next.DriverName &&
			existing.RemotePath == next.RemotePath &&
			existing.RelPath == next.RelPath &&
			existing.FileSize == next.FileSize &&
			existing.ModTimeUnixNano == next.ModTimeUnixNano &&
			existing.SHA1 == next.SHA1 &&
			existing.ED2K == next.ED2K &&
			existing.PickCode == next.PickCode &&
			existing.Status == next.Status {
			return
		}
	}
	m.Entries[key] = next
	m.dirty = true
}

func (u *Uploader) skipFileFromUploadManifest(ctx context.Context, drv UploadDriver, taskIndex, fileIndex int, task gcfg.UploadTask, lf FileEntry, sha1Value, pickCode string) {
	u.updateFileProgress(taskIndex, fileIndex, StatusSkipped, "已有本地上传缓存(SHA1匹配)")
	u.mu.Lock()
	progress := u.progress[taskIndex]
	if progress != nil && fileIndex >= 0 && fileIndex < len(progress.Files) {
		progress.Files[fileIndex].LocalSHA1 = sha1Value
		progress.Skipped++
	}
	u.mu.Unlock()
	u.logger.Infof("[%s] 跳过（命中本地上传缓存）: %s", task.Name, lf.RelPath)
	u.generateStrmIfNeeded(ctx, drv, task, lf.RelPath, "", filepath.Base(lf.RelPath), pickCode)
}

func (u *Uploader) scanLocalFiles(localPath string) ([]FileEntry, error) {
	var entries []FileEntry

	err := filepath.Walk(localPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if isIgnoredUploadFile(path) {
			return nil
		}

		relPath, err := filepath.Rel(localPath, path)
		if err != nil {
			return err
		}

		entries = append(entries, FileEntry{
			RelPath: relPath,
			AbsPath: path,
			Size:    info.Size(),
			ModTime: info.ModTime(),
			Status:  StatusPending,
		})
		return nil
	})

	return entries, err
}

func (u *Uploader) pendingFilesAfterUploadHistory(ctx context.Context, drv UploadDriver, taskIndex int, task gcfg.UploadTask, localFiles []FileEntry, manifest *uploadManifest) []indexedFile {
	pending := make([]indexedFile, 0, len(localFiles))
	hasDB := u.store != nil && u.store.DB != nil && u.store.UploadRecords != nil

	for i, lf := range localFiles {
		if err := ctx.Err(); err != nil {
			return pending
		}

		if entry, ok := u.findManifestEntry(manifest, task, lf.RelPath); ok && manifestEntryReusableForTask(entry, task) && uploadManifestEntryMatches(entry, lf) {
			u.skipFileFromUploadManifest(ctx, drv, taskIndex, i, task, lf, strings.ToUpper(entry.SHA1), entry.PickCode)
			continue
		}

		// 如果仅修改时间变化（如挂载精度差异、硬链/touch）而大小一致，按 SHA1 复核本地缓存，避免重复上传。
		if entry, ok := u.findManifestEntry(manifest, task, lf.RelPath); ok && manifestEntryReusableForTask(entry, task) && entry.FileSize == lf.Size {
			localSHA1, err := u.calcFileSHA1(lf.AbsPath)
			if err == nil && strings.EqualFold(entry.SHA1, localSHA1) {
				status := strings.TrimSpace(entry.Status)
				if status == "" {
					status = "uploaded"
				}
				u.rememberUploadedFile(manifest, task, lf, localSHA1, status, entry.ED2K, entry.PickCode)
				u.skipFileFromUploadManifest(ctx, drv, taskIndex, i, task, lf, localSHA1, entry.PickCode)
				continue
			}
		}

		if !hasDB {
			pending = append(pending, indexedFile{Index: i, File: lf})
			continue
		}

		record, err := u.store.UploadRecords.GetLatestReusableForTarget(u.store.DB, task.Name, uploadTaskDriverKey(task), lf.AbsPath, task.RemotePath, lf.Size)
		if err != nil {
			u.logger.Warnf("[%s] 查询上传记录失败 %s: %v", task.Name, lf.RelPath, err)
			pending = append(pending, indexedFile{Index: i, File: lf})
			continue
		}
		if record == nil {
			pending = append(pending, indexedFile{Index: i, File: lf})
			continue
		}

		localSHA1, err := u.calcFileSHA1Cached(manifest, task, lf)
		if err != nil {
			u.logger.Warnf("[%s] 复用上传记录前计算SHA1失败 %s: %v", task.Name, lf.RelPath, err)
			pending = append(pending, indexedFile{Index: i, File: lf})
			continue
		}
		if !strings.EqualFold(record.Sha1, localSHA1) {
			pending = append(pending, indexedFile{Index: i, File: lf})
			continue
		}

		u.updateFileProgress(taskIndex, i, StatusSkipped, "已有成功上传记录(SHA1匹配)")
		u.rememberUploadedFile(manifest, task, lf, localSHA1, "uploaded", record.ED2K)
		u.mu.Lock()
		progress := u.progress[taskIndex]
		if progress != nil && i >= 0 && i < len(progress.Files) {
			progress.Files[i].LocalSHA1 = localSHA1
			progress.Skipped++
		}
		u.mu.Unlock()
		u.logger.Infof("[%s] 跳过（命中历史上传记录）: %s", task.Name, lf.RelPath)
		u.generateStrmIfNeeded(ctx, drv, task, lf.RelPath, "", filepath.Base(lf.RelPath), "")
	}

	return pending
}

func (u *Uploader) RunTask(taskIndex int) error {
	cfg, err := u.reloadConfig()
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}

	if taskIndex < 0 || taskIndex >= len(cfg.Upload.Tasks) {
		return fmt.Errorf("任务索引超出范围（共 %d 个任务）", len(cfg.Upload.Tasks))
	}

	task := cfg.Upload.Tasks[taskIndex]
	if !task.Enabled {
		return fmt.Errorf("任务 %q 未启用", task.Name)
	}

	u.mu.Lock()
	if _, exists := u.running[taskIndex]; exists {
		u.mu.Unlock()
		return fmt.Errorf("任务 %q 正在运行中", task.Name)
	}
	u.mu.Unlock()

	d, err := u.getDriverForTask(taskIndex)
	if err != nil {
		return fmt.Errorf("任务 %q 初始化失败: %w", task.Name, err)
	}

	rootDirID, err := u.resolveRemoteDir(context.Background(), d, task.RemotePath)
	if err != nil {
		return fmt.Errorf("任务 %q 远程目录不可用: %w", task.Name, err)
	}

	u.mu.Lock()
	if _, exists := u.running[taskIndex]; exists {
		u.mu.Unlock()
		return fmt.Errorf("任务 %q 正在运行中", task.Name)
	}

	ctx, cancel := context.WithCancel(context.Background())
	progress := &TaskProgress{
		TaskName:  task.Name,
		Running:   true,
		StartTime: timePtr(time.Now()),
	}
	u.running[taskIndex] = cancel
	u.progress[taskIndex] = progress
	u.mu.Unlock()

	go func() {
		defer func() {
			if ctx.Err() != nil {
				u.cancelPendingFiles(taskIndex)
			}
			u.mu.Lock()
			progress.Running = false
			now := time.Now()
			progress.EndTime = &now
			delete(u.running, taskIndex)
			u.mu.Unlock()
			u.logTaskCompletion(ctx, taskIndex, task)
		}()

		u.executeTask(ctx, taskIndex, task, d, rootDirID)
	}()

	return nil
}

func (u *Uploader) RetryRecord(record database.UploadRecord) error {
	cfg, err := u.reloadConfig()
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}

	taskIndex := -1
	for i, task := range cfg.Upload.Tasks {
		if task.Name == record.TaskName && normalizeRemotePath(task.RemotePath) == normalizeRemotePath(record.RemotePath) {
			taskIndex = i
			break
		}
	}
	if taskIndex < 0 {
		return fmt.Errorf("未找到匹配的上传任务: %s", record.TaskName)
	}

	task := cfg.Upload.Tasks[taskIndex]
	if !task.Enabled {
		return fmt.Errorf("任务 %q 未启用", task.Name)
	}

	u.mu.Lock()
	if _, exists := u.running[taskIndex]; exists {
		u.mu.Unlock()
		return fmt.Errorf("任务 %q 正在运行中", task.Name)
	}
	u.mu.Unlock()

	info, err := os.Stat(record.FilePath)
	if err != nil {
		return fmt.Errorf("本地文件不可用: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("本地路径不是文件: %s", record.FilePath)
	}

	relPath, err := filepath.Rel(task.LocalPath, record.FilePath)
	if err != nil {
		return fmt.Errorf("计算相对路径失败: %w", err)
	}
	if strings.HasPrefix(relPath, ".."+string(filepath.Separator)) || relPath == ".." || filepath.IsAbs(relPath) {
		return fmt.Errorf("文件不在任务本地目录内: %s", record.FilePath)
	}

	d, err := u.getDriverForTask(taskIndex)
	if err != nil {
		return fmt.Errorf("任务 %q 初始化失败: %w", task.Name, err)
	}

	rootDirID, err := u.resolveRemoteDir(context.Background(), d, task.RemotePath)
	if err != nil {
		return fmt.Errorf("任务 %q 远程目录不可用: %w", task.Name, err)
	}

	u.mu.Lock()
	if _, exists := u.running[taskIndex]; exists {
		u.mu.Unlock()
		return fmt.Errorf("任务 %q 正在运行中", task.Name)
	}
	ctx, cancel := context.WithCancel(context.Background())
	file := FileEntry{
		RelPath: filepath.ToSlash(relPath),
		AbsPath: record.FilePath,
		Size:    info.Size(),
		ModTime: info.ModTime(),
		Status:  StatusPending,
	}
	progress := &TaskProgress{
		TaskName:  task.Name,
		Running:   true,
		Total:     1,
		Files:     []FileEntry{file},
		StartTime: timePtr(time.Now()),
	}
	u.running[taskIndex] = cancel
	u.progress[taskIndex] = progress
	u.mu.Unlock()

	go func() {
		defer func() {
			if ctx.Err() != nil {
				u.cancelPendingFiles(taskIndex)
			}
			u.mu.Lock()
			progress.Running = false
			now := time.Now()
			progress.EndTime = &now
			delete(u.running, taskIndex)
			u.mu.Unlock()
			u.logTaskCompletion(ctx, taskIndex, task)
		}()

		u.executeSingleFile(ctx, taskIndex, task, d, rootDirID, file)
	}()

	return nil
}

func (u *Uploader) CancelTask(taskIndex int) bool {
	u.mu.Lock()
	cancel, ok := u.running[taskIndex]
	if !ok {
		u.mu.Unlock()
		return false
	}
	u.mu.Unlock()

	cancel()
	u.markPendingFilesCanceled(taskIndex)
	return true
}

func (u *Uploader) executeTask(ctx context.Context, taskIndex int, task gcfg.UploadTask, d UploadDriver, dirID string) {
	// 必须持锁取 map：其他任务并发 StartTask 时会写 u.progress，无锁读会触发
	// fatal error: concurrent map read and map write（运行时不可 recover）。
	u.mu.Lock()
	progress := u.progress[taskIndex]
	u.mu.Unlock()
	if progress == nil {
		u.logger.Warnf("[%s] 任务进度已不存在，跳过执行", task.Name)
		return
	}

	localFiles, err := u.scanLocalFiles(task.LocalPath)
	if err != nil {
		u.updateFileProgress(taskIndex, -1, StatusFailed, fmt.Sprintf("扫描本地文件失败: %v", err))
		u.incrementTaskFailed(taskIndex)
		u.logger.Errorf("[%s] 扫描本地文件失败: %v", task.Name, err)
		return
	}

	u.mu.Lock()
	progress.Files = localFiles
	progress.Total = len(localFiles)
	u.mu.Unlock()

	if len(localFiles) == 0 {
		u.logger.Infof("[%s] 本地目录为空，无文件需要上传", task.Name)
		return
	}

	manifest := u.loadUploadManifest(task.LocalPath)
	defer u.saveUploadManifest(task.LocalPath, manifest)

	pendingFiles := u.pendingFilesAfterUploadHistory(ctx, d, taskIndex, task, localFiles, manifest)
	if len(pendingFiles) == 0 {
		u.logger.Infof("[%s] 本地文件均已有成功上传记录，无需检查远程目录", task.Name)
		return
	}

	remoteIndex, err := u.buildRemotePathIndex(ctx, d, task.RemotePath, dirID)
	if err != nil {
		u.logger.Warnf("[%s] 构建远程目录树索引失败（将退化为逐目录扫描）: %v", task.Name, err)
		remoteIndex = newRemotePathIndex(task.RemotePath, dirID)
	}

	localGroups := groupIndexedFilesByDir(pendingFiles, task.RemotePath)
	processedPending := 0
	var normalUploadStrm []uploadStrmCandidate
	deferNormalUploadPickCode := u.shouldDeferNormalUploadPickCode(task, pendingFiles)
	for _, remoteDir := range sortedRemoteDirs(localGroups) {
		if err := ctx.Err(); err != nil {
			u.logger.Infof("[%s] 上传任务已取消: %v", task.Name, err)
			return
		}
		remoteDirID, ok := remoteIndex.getDirID(remoteDir)
		if !ok {
			var err error
			remoteDirID, err = u.ensureRemoteDir(ctx, d, remoteIndex, remoteDir)
			if err != nil {
				u.logger.Warnf("[%s] 创建/定位远程目录失败 %s: %v", task.Name, remoteDir, err)
				for _, item := range localGroups[remoteDir] {
					msg := fmt.Sprintf("创建/定位远程目录失败: %v", err)
					u.updateFileProgress(taskIndex, item.Index, StatusFailed, msg)
					u.incrementTaskFailed(taskIndex)
					u.recordUpload(task.Name, filepath.Base(item.File.RelPath), item.File.AbsPath, task.RemotePath, item.File.Size, "", "failed", "", msg)
				}
				continue
			}
			remoteIndex.cacheDirID(remoteDir, remoteDirID)
		}

		remoteFiles, err := u.listRemoteChildren(ctx, d, remoteDirID, remoteIndex, remoteDir)
		if err != nil {
			u.logger.Errorf("[%s] 列出远程目录失败，跳过该目录以防重复上传 %s: %v", task.Name, remoteDir, err)
			for _, item := range localGroups[remoteDir] {
				msg := fmt.Sprintf("列出远程目录失败: %v", err)
				u.updateFileProgress(taskIndex, item.Index, StatusFailed, msg)
				u.incrementTaskFailed(taskIndex)
				u.recordUpload(task.Name, filepath.Base(item.File.RelPath), item.File.AbsPath, task.RemotePath, item.File.Size, "", "failed", "", msg)
			}
			continue
		}
		remoteIndex.markChecked(remoteDir)

		for _, item := range localGroups[remoteDir] {
			if err := ctx.Err(); err != nil {
				u.logger.Infof("[%s] 上传任务已取消: %v", task.Name, err)
				return
			}
			if candidate := u.processFile(ctx, d, taskIndex, item.Index, item.File, remoteDirID, task, remoteFiles, deferNormalUploadPickCode, manifest); candidate != nil {
				normalUploadStrm = append(normalUploadStrm, *candidate)
			}
			processedPending++
			if processedPending < len(pendingFiles) {
				if err := sleepWithContext(ctx, uploadFileInterval); err != nil {
					u.logger.Infof("[%s] 上传任务已取消: %v", task.Name, err)
					return
				}
			}
		}
	}

	u.generateStrmForNormalUploads(ctx, d, task, normalUploadStrm)

	total, completed, skipped, failed := u.progressCounters(taskIndex)
	u.logger.Infof("[%s] 上传任务完成: 总计=%d, 上传=%d, 跳过=%d, 失败=%d",
		task.Name, total, completed, skipped, failed)
}

// progressCounters 在锁内取计数快照，避免与 CancelTask 等并发写入产生数据竞争。
func (u *Uploader) progressCounters(taskIndex int) (total, completed, skipped, failed int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	p := u.progress[taskIndex]
	if p == nil {
		return 0, 0, 0, 0
	}
	return p.Total, p.Completed, p.Skipped, p.Failed
}

func (u *Uploader) executeSingleFile(ctx context.Context, taskIndex int, task gcfg.UploadTask, d UploadDriver, dirID string, file FileEntry) {
	manifest := u.loadUploadManifest(task.LocalPath)
	defer u.saveUploadManifest(task.LocalPath, manifest)

	remoteIndex, err := u.buildRemotePathIndex(ctx, d, task.RemotePath, dirID)
	if err != nil {
		u.logger.Warnf("[%s] 构建远程目录树索引失败（将退化为逐目录扫描）: %v", task.Name, err)
		remoteIndex = newRemotePathIndex(task.RemotePath, dirID)
	}

	remoteDir := groupIndexedFilesByDir([]indexedFile{{Index: 0, File: file}}, task.RemotePath)
	for dir := range remoteDir {
		remoteDirID, ok := remoteIndex.getDirID(dir)
		if !ok {
			remoteDirID, err = u.ensureRemoteDir(ctx, d, remoteIndex, dir)
			if err != nil {
				u.updateFileProgress(taskIndex, 0, StatusFailed, fmt.Sprintf("创建/定位远程目录失败: %v", err))
				u.incrementTaskFailed(taskIndex)
				u.recordUpload(task.Name, filepath.Base(file.RelPath), file.AbsPath, task.RemotePath, file.Size, "", "failed", "", fmt.Sprintf("创建/定位远程目录失败: %v", err))
				return
			}
		}
		remoteFiles, err := u.listRemoteChildren(ctx, d, remoteDirID, remoteIndex, dir)
		if err != nil {
			msg := fmt.Sprintf("列出远程目录失败: %v", err)
			u.logger.Errorf("[%s] 列出远程目录失败，中止单文件上传以防重复 %s: %v", task.Name, dir, err)
			u.updateFileProgress(taskIndex, 0, StatusFailed, msg)
			u.incrementTaskFailed(taskIndex)
			u.recordUpload(task.Name, filepath.Base(file.RelPath), file.AbsPath, task.RemotePath, file.Size, "", "failed", "", msg)
			return
		}
		if candidate := u.processFile(ctx, d, taskIndex, 0, file, remoteDirID, task, remoteFiles, false, manifest); candidate != nil {
			u.generateStrmForNormalUploads(ctx, d, task, []uploadStrmCandidate{*candidate})
		}
		return
	}
}

func (u *Uploader) cancelPendingFiles(taskIndex int) {
	u.markPendingFilesCanceled(taskIndex)
	u.mu.Lock()
	defer u.mu.Unlock()
	progress := u.progress[taskIndex]
	if progress == nil {
		return
	}
	for i := range progress.Files {
		if progress.Files[i].Status == StatusUploading {
			progress.Files[i].Status = StatusCanceled
			progress.Files[i].Message = "任务已停止"
		}
	}
}

func (u *Uploader) markPendingFilesCanceled(taskIndex int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	progress := u.progress[taskIndex]
	if progress == nil {
		return
	}
	for i := range progress.Files {
		if progress.Files[i].Status == StatusPending {
			progress.Files[i].Status = StatusCanceled
			progress.Files[i].Message = "任务已停止"
		}
	}
}

func (u *Uploader) incrementTaskFailed(taskIndex int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if progress := u.progress[taskIndex]; progress != nil {
		progress.Failed++
	}
}

func (u *Uploader) logTaskCompletion(ctx context.Context, taskIndex int, task gcfg.UploadTask) {
	if u.store == nil {
		return
	}
	progress := u.GetProgress(taskIndex)
	if progress == nil {
		return
	}
	taskDisplay := strings.TrimSpace(task.Name)
	if taskDisplay == "" {
		taskDisplay = fmt.Sprintf("#%d", taskIndex)
	}
	if ctx.Err() != nil {
		cancelSummary := hexlog.SummarizeCounts(
			hexlog.CountPart{Label: "已上传", Count: progress.Completed},
			hexlog.CountPart{Label: "跳过", Count: progress.Skipped},
			hexlog.CountPart{Label: "失败", Count: progress.Failed},
		)
		cancelMsg := fmt.Sprintf("上传「%s」已取消", taskDisplay)
		if cancelSummary != "" {
			cancelMsg = fmt.Sprintf("上传「%s」已取消（%s）", taskDisplay, cancelSummary)
		}
		hexlog.New("warn", "upload", "upload.cancelled").
			Narrative("%s", cancelMsg).
			FlowLabeled("上传路径", task.LocalPath, task.RemotePath).
			Group("归属", hexlog.F("任务", fmt.Sprintf("%s (#%d)", taskDisplay, taskIndex))).
			Group("统计",
				hexlog.F("总计", fmt.Sprintf("%d", progress.Total)),
				hexlog.F("已上传", fmt.Sprintf("%d", progress.Completed)),
				hexlog.F("跳过", fmt.Sprintf("%d", progress.Skipped)),
				hexlog.F("失败", fmt.Sprintf("%d", progress.Failed)),
			).
			Emit(u.store)
		return
	}
	level := "success"
	if progress.Failed > 0 {
		level = "error"
	}
	duration := time.Duration(0)
	if progress.StartTime != nil && progress.EndTime != nil {
		duration = progress.EndTime.Sub(*progress.StartTime).Round(time.Millisecond)
	}
	durText := hexlog.FormatDuration(duration)
	if durText == "" {
		durText = duration.String()
	}
	var totalBytes int64
	fileDetails := make([]hexlog.FileDetail, 0, len(progress.Files))
	for _, f := range progress.Files {
		totalBytes += f.Size
		fileDetails = append(fileDetails, hexlog.FileDetail{
			Name:      filepath.Base(f.RelPath),
			From:      f.RelPath,
			To:        task.RemotePath,
			SizeBytes: f.Size,
			Status:    string(f.Status),
			Reason:    f.Message,
		})
	}
	sizeText := hexlog.FormatBytes(totalBytes)
	failed := failedFileSummary(progress.Files, 3)

	var uploadNarrative string
	switch {
	case progress.Failed > 0:
		summary := hexlog.SummarizeCounts(
			hexlog.CountPart{Label: "上传", Count: progress.Completed, Unit: "个"},
			hexlog.CountPart{Label: "跳过", Count: progress.Skipped, Unit: "个"},
			hexlog.CountPart{Label: "失败", Count: progress.Failed, Unit: "个"},
		)
		uploadNarrative = fmt.Sprintf("上传「%s」存在失败：%s", taskDisplay, summary)
	case progress.Completed > 0:
		extra := ""
		if sizeText != "" && progress.Skipped > 0 {
			extra = fmt.Sprintf("（%s，跳过 %d 个）", sizeText, progress.Skipped)
		} else if sizeText != "" {
			extra = fmt.Sprintf("（%s）", sizeText)
		} else if progress.Skipped > 0 {
			extra = fmt.Sprintf("（跳过 %d 个）", progress.Skipped)
		}
		uploadNarrative = fmt.Sprintf("上传「%s」已送达 %d 个文件%s", taskDisplay, progress.Completed, extra)
	default:
		uploadNarrative = fmt.Sprintf("上传「%s」巡检完毕，%d 个文件均已存在", taskDisplay, progress.Total)
	}

	ev := hexlog.New(level, "upload", "upload.complete").
		Narrative("%s", uploadNarrative).
		FlowLabeled("上传路径", task.LocalPath, task.RemotePath).
		DurationText(durText).
		Metric("上传", fmt.Sprintf("%d / %d", progress.Completed, progress.Total), "good")
	if progress.Failed > 0 {
		ev.Metric("失败", fmt.Sprintf("%d", progress.Failed), "bad")
	}
	ev.
		Group("归属",
			hexlog.F("任务", fmt.Sprintf("%s (#%d)", taskDisplay, taskIndex)),
			hexlog.F("目标驱动", strings.TrimSpace(task.DriverName)),
			hexlog.F("秒传", map[bool]string{true: "开启", false: "关闭"}[task.RapidUpload]),
		).
		Group("统计",
			hexlog.F("总计", fmt.Sprintf("%d", progress.Total)),
			hexlog.F("上传", fmt.Sprintf("%d", progress.Completed)),
			hexlog.F("跳过", fmt.Sprintf("%d", progress.Skipped)),
			hexlog.F("失败", fmt.Sprintf("%d", progress.Failed)),
			hexlog.F("总大小", sizeText),
		).
		Files(fileDetails...).
		Data("task_name", taskDisplay).
		Data("local", task.LocalPath).
		Data("remote", task.RemotePath).
		Data("total", progress.Total).
		Data("uploaded", progress.Completed).
		Data("skipped", progress.Skipped).
		Data("failed", progress.Failed).
		Data("duration", durText)

	if sizeText != "" {
		ev.Metric("大小", sizeText)
	}
	if failed != "" {
		ev.Group("诊断", hexlog.Mono("失败文件", failed)).Data("failed_files", failed)
	}
	ev.Emit(u.store)
}

func failedFileSummary(files []FileEntry, limit int) string {
	var parts []string
	for _, file := range files {
		if file.Status != StatusFailed {
			continue
		}
		item := file.RelPath
		if file.Message != "" {
			item += "(" + file.Message + ")"
		}
		parts = append(parts, item)
		if len(parts) >= limit {
			break
		}
	}
	return strings.Join(parts, "；")
}

func (u *Uploader) processFile(ctx context.Context, d UploadDriver, taskIndex int, fileIndex int, lf FileEntry, dirID string, task gcfg.UploadTask, remoteFiles map[string]*vfs.File, deferNormalUploadPickCode bool, manifest *uploadManifest) *uploadStrmCandidate {
	// 同 executeTask：map 读取必须持锁，字段写入已在下面各自加锁。
	u.mu.Lock()
	progress := u.progress[taskIndex]
	u.mu.Unlock()
	if progress == nil {
		return nil
	}

	u.updateFileProgress(taskIndex, fileIndex, StatusUploading, "")
	if err := ctx.Err(); err != nil {
		u.updateFileProgress(taskIndex, fileIndex, StatusCanceled, "任务已取消")
		return nil
	}

	localSHA1, localED2K, err := u.calcFileHashesCached(manifest, task, lf)
	if err != nil {
		u.updateFileProgress(taskIndex, fileIndex, StatusFailed, fmt.Sprintf("计算SHA1失败: %v", err))
		u.incrementTaskFailed(taskIndex)
		u.logger.Errorf("[%s] 计算SHA1失败 %s: %v", task.Name, lf.RelPath, err)
		u.recordUploadForTask(task, filepath.Base(lf.RelPath), lf.AbsPath, task.RemotePath, lf.Size, "", "", "failed", "", fmt.Sprintf("计算SHA1失败: %v", err))
		return nil
	}

	if stat, statErr := os.Stat(lf.AbsPath); statErr != nil || stat.Size() != lf.Size || (!lf.ModTime.IsZero() && !stat.ModTime().Equal(lf.ModTime)) {
		u.updateFileProgress(taskIndex, fileIndex, StatusSkipped, "文件仍在写入中，等待下次同步")
		u.mu.Lock()
		progress.Skipped++
		u.mu.Unlock()
		u.logger.Infof("[%s] 跳过（文件仍在写入中）: %s", task.Name, lf.RelPath)
		return nil
	}

	u.mu.Lock()
	progress.Files[fileIndex].LocalSHA1 = localSHA1
	u.mu.Unlock()

	fileName := filepath.Base(lf.RelPath)
	conflictMode := normalizeUploadConflictMode(task.ConflictMode)

	if rf, exists := remoteFiles[fileName]; exists {
		if rf.Sha1 != "" && strings.EqualFold(rf.Sha1, localSHA1) {
			u.updateFileProgress(taskIndex, fileIndex, StatusSkipped, "远程已存在相同文件(SHA1匹配)")
			u.mu.Lock()
			progress.Files[fileIndex].RemoteSHA1 = rf.Sha1
			progress.Skipped++
			u.mu.Unlock()
			u.logger.Infof("[%s] 跳过（云端已存在相同文件）: %s", task.Name, lf.RelPath)
			u.recordUploadForTask(task, fileName, lf.AbsPath, task.RemotePath, lf.Size, localSHA1, localED2K, "skipped", "", "远程已存在相同文件(SHA1匹配)")
			u.rememberUploadedFile(manifest, task, lf, localSHA1, "uploaded", localED2K, rf.PickCode)
			u.saveUploadManifest(task.LocalPath, manifest)
			u.generateStrmIfNeeded(ctx, d, task, lf.RelPath, dirID, fileName, rf.PickCode)
			return nil
		}

		if conflictMode == "skip" {
			u.updateFileProgress(taskIndex, fileIndex, StatusSkipped, "远程存在同名文件(冲突策略:跳过)")
			u.mu.Lock()
			progress.Files[fileIndex].RemoteSHA1 = rf.Sha1
			progress.Skipped++
			u.mu.Unlock()
			u.logger.Infof("[%s] 跳过（云端存在同名冲突文件）: %s", task.Name, lf.RelPath)
			u.recordUploadForTask(task, fileName, lf.AbsPath, task.RemotePath, lf.Size, localSHA1, "", "skipped", "", "远程存在同名文件(冲突策略:跳过)")
			u.rememberUploadedFile(manifest, task, lf, localSHA1, "skipped", localED2K)
			u.saveUploadManifest(task.LocalPath, manifest)
			return nil
		}

		if conflictMode == "overwrite" {
			u.logger.Infof("[%s] 覆盖: %s (远程SHA1=%s, 本地SHA1=%s)", task.Name, lf.RelPath, rf.Sha1, localSHA1)
			if err := d.Delete(ctx, rf.ID); err != nil {
				u.updateFileProgress(taskIndex, fileIndex, StatusFailed, fmt.Sprintf("删除远程旧文件失败: %v", err))
				u.incrementTaskFailed(taskIndex)
				u.logger.Errorf("[%s] 删除远程旧文件失败 %s: %v", task.Name, lf.RelPath, err)
				u.recordUploadForTask(task, fileName, lf.AbsPath, task.RemotePath, lf.Size, localSHA1, "", "failed", "", fmt.Sprintf("删除远程旧文件失败: %v", err))
				return nil
			}
			delete(remoteFiles, fileName)
			u.logger.Infof("[%s] 已删除远程旧文件: %s (ID=%s)", task.Name, fileName, rf.ID)
		}
	}

	targetDirID := dirID

	var uploadResult *vfs.UploadResult
	if task.RapidUpload && supportsRapidUpload(d) {
		uploadResult, err = u.tryRapidUploadWithCooldowns(ctx, d, taskIndex, fileIndex, task.Name, lf, targetDirID)
		if err != nil {
			u.updateFileProgress(taskIndex, fileIndex, StatusFailed, fmt.Sprintf("秒传失败: %v", err))
			u.mu.Lock()
			progress.Failed++
			u.mu.Unlock()
			u.logger.Errorf("[%s] 秒传失败 %s: %v", task.Name, lf.RelPath, err)
			u.recordUpload(task.Name, fileName, lf.AbsPath, task.RemotePath, lf.Size, localSHA1, "failed", "rapid", fmt.Sprintf("秒传失败: %v", err))
			return nil
		}
	}

	if uploadResult == nil {
		u.updateFileProgress(taskIndex, fileIndex, StatusUploading, "普通上传中")
		if deferNormalUploadPickCode {
			if noPickDrv, ok := d.(uploadWithoutPickCodeDriver); ok {
				uploadResult, err = noPickDrv.UploadFileWithoutPickCode(ctx, targetDirID, lf.AbsPath)
			} else {
				uploadResult, err = d.UploadFile(ctx, targetDirID, lf.AbsPath)
			}
		} else {
			uploadResult, err = d.UploadFile(ctx, targetDirID, lf.AbsPath)
		}
	}
	if err != nil {
		u.updateFileProgress(taskIndex, fileIndex, StatusFailed, fmt.Sprintf("上传失败: %v", err))
		u.mu.Lock()
		progress.Failed++
		u.mu.Unlock()
		u.logger.Errorf("[%s] 上传失败 %s: %v", task.Name, lf.RelPath, err)
		u.recordUpload(task.Name, fileName, lf.AbsPath, task.RemotePath, lf.Size, localSHA1, "failed", "", fmt.Sprintf("上传失败: %v", err))
		return nil
	}

	uploadType := "normal"
	statusMsg := "上传成功"
	if uploadResult != nil && uploadResult.IsRapid {
		uploadType = "rapid"
		statusMsg = "秒传成功"
	}

	u.updateFileProgress(taskIndex, fileIndex, StatusUploaded, statusMsg)
	u.mu.Lock()
	progress.Completed++
	u.mu.Unlock()
	u.logger.Infof("[%s] %s: %s", task.Name, statusMsg, lf.RelPath)
	pickCode := ""
	if uploadResult != nil {
		pickCode = uploadResult.PickCode
	}
	u.recordUploadForTask(task, fileName, lf.AbsPath, task.RemotePath, lf.Size, localSHA1, localED2K, "uploaded", uploadType, statusMsg)
	u.rememberUploadedFile(manifest, task, lf, localSHA1, "uploaded", localED2K, pickCode)
	u.saveUploadManifest(task.LocalPath, manifest)
	if uploadType == "normal" {
		return &uploadStrmCandidate{
			RelPath:     lf.RelPath,
			RemotePath:  uploadRemoteFilePath(task.RemotePath, lf.RelPath),
			TargetDirID: targetDirID,
			FileName:    fileName,
			PickCode:    pickCode,
		}
	}
	u.generateStrmIfNeeded(ctx, d, task, lf.RelPath, targetDirID, fileName, pickCode)
	return nil
}

func (u *Uploader) tryRapidUploadWithCooldowns(ctx context.Context, d UploadDriver, taskIndex int, fileIndex int, taskName string, lf FileEntry, dirID string) (*vfs.UploadResult, error) {
	const attemptsPerRound = 3
	totalRounds := len(rapidUploadCooldowns) + 1

	for round := 0; round < totalRounds; round++ {
		for attempt := 1; attempt <= attemptsPerRound; attempt++ {
			msg := fmt.Sprintf("秒传尝试中（第 %d/%d 轮，第 %d/%d 次）", round+1, totalRounds, attempt, attemptsPerRound)
			u.updateFileProgress(taskIndex, fileIndex, StatusUploading, msg)
			u.logger.Infof("[%s] %s: %s", taskName, msg, lf.RelPath)

			result, ok, err := d.TryRapidUpload(ctx, dirID, lf.AbsPath)
			if err != nil {
				u.updateFileProgress(taskIndex, fileIndex, StatusUploading, fmt.Sprintf("%s 失败: %v", msg, err))
				u.logger.Warnf("[%s] %s 失败: %s: %v", taskName, msg, lf.RelPath, err)
				return nil, err
			}
			if ok {
				return result, nil
			}
		}

		if round < len(rapidUploadCooldowns) {
			cooldown := rapidUploadCooldowns[round]
			msg := fmt.Sprintf("秒传未命中，冷却 %s 后重试", formatCooldown(cooldown))
			u.updateFileProgress(taskIndex, fileIndex, StatusUploading, msg)
			u.logger.Infof("[%s] %s: %s", taskName, msg, lf.RelPath)
			if err := sleepWithContext(ctx, cooldown); err != nil {
				return nil, err
			}
		}
	}

	u.updateFileProgress(taskIndex, fileIndex, StatusUploading, "秒传未命中，转普通上传")
	u.logger.Infof("[%s] 秒传多轮未命中，转普通上传: %s", taskName, lf.RelPath)
	return nil, nil
}

func (u *Uploader) recordUpload(taskName, fileName, filePath, remotePath string, fileSize int64, sha1, status, uploadType, message string) {
	u.recordUploadWithED2K(taskName, fileName, filePath, remotePath, fileSize, sha1, "", status, uploadType, message)
}

func (u *Uploader) recordUploadWithED2K(taskName, fileName, filePath, remotePath string, fileSize int64, sha1, ed2kLink, status, uploadType, message string) {
	u.recordUploadWithMeta(taskName, "", fileName, filePath, remotePath, fileSize, sha1, ed2kLink, status, uploadType, message)
}

func (u *Uploader) recordUploadForTask(task gcfg.UploadTask, fileName, filePath, remotePath string, fileSize int64, sha1, ed2kLink, status, uploadType, message string) {
	u.recordUploadWithMeta(task.Name, uploadTaskDriverKey(task), fileName, filePath, remotePath, fileSize, sha1, ed2kLink, status, uploadType, message)
}

func (u *Uploader) recordUploadWithMeta(taskName, driverName, fileName, filePath, remotePath string, fileSize int64, sha1, ed2kLink, status, uploadType, message string) {
	if u.store == nil {
		return
	}
	if err := u.store.RecordUploadWithMeta(taskName, driverName, fileName, filePath, remotePath, fileSize, sha1, ed2kLink, status, uploadType, message); err != nil {
		u.logger.Warnf("[%s] 写入上传记录失败: %v", taskName, err)
	}
}

func (u *Uploader) generateStrmIfNeeded(ctx context.Context, drv UploadDriver, task gcfg.UploadTask, relPath, targetDirID, fileName, pickCode string) {
	if !task.GenerateStrm {
		return
	}
	cfg, err := u.reloadConfig()
	if err != nil {
		u.logger.Warnf("[%s] 读取配置失败，跳过 STRM 生成: %v", task.Name, err)
		return
	}
	if !cfg.Strm.MediaExtMap()[strings.ToLower(filepath.Ext(relPath))] {
		return
	}
	if task.RemotePath == "" {
		u.logger.Warnf("[%s] 远程路径为空，跳过 STRM 生成", task.Name)
		return
	}
	if strings.TrimSpace(cfg.System.Host) == "" || strings.Contains(cfg.System.Host, "请填写") {
		u.logger.Warnf("[%s] system.host 未配置，跳过 STRM 生成", task.Name)
		return
	}
	remotePath := uploadRemoteFilePath(task.RemotePath, relPath)
	storageName, storageType := driverStorageMeta(drv)
	matches := matchingUploadStrmTasksForDriver(cfg, remotePath, task, storageName, storageType)
	u.mu.Lock()
	strmRunner := u.strmRunner
	onUploadDir := u.onUploadDirComplete
	u.mu.Unlock()

	if len(matches) == 0 {
		if onUploadDir != nil {
			go onUploadDir(context.Background(), firstNonEmptyUpload(storageName, task.DriverName), task.RemotePath)
		}
		u.logger.Warnf("[%s] 上传后的远程路径未匹配任何启用的 STRM 任务，跳过生成: %s", task.Name, remotePath)
		return
	}

	for _, match := range matches {
		if strmRunner != nil {
			if err := strmRunner(ctx, match.Index, []string{remotePath}); err != nil {
				u.logger.Warnf("[%s] 排队生成 STRM 失败，任务 #%d (%s): %v", task.Name, match.Index, match.Task.Name, err)
			}
			continue
		}
		resolvedName, resolvedType := resolveUploadStrmTargetStorage(cfg, match.Task, storageName, storageType)
		taskPickCode := pickCode
		if !isCustomVFSStorage(resolvedType) && strmTaskUsesPickCode(match.Task) && taskPickCode == "" {
			if targetDirID != "" {
				resolved, err := resolveUploadedPickCode(ctx, drv, targetDirID, fileName)
				if err != nil {
					u.logger.Warnf("[%s] 获取上传文件 pickCode 失败，跳过 STRM 任务 #%d (%s): %v", task.Name, match.Index, match.Task.Name, err)
					continue
				}
				taskPickCode = resolved
			} else if pathDrv, ok := drv.(interface {
				GetFileByPath(ctx context.Context, path string) (*vfs.File, error)
			}); ok && pathDrv != nil {
				if existingFile, err := pathDrv.GetFileByPath(ctx, remotePath); err == nil && existingFile != nil && existingFile.PickCode != "" {
					taskPickCode = existingFile.PickCode
				}
			}
		}
		if err := writeUploadStrmWithStorage(cfg, match.Task, remotePath, task.Name, cfg.RedirectHostForPort(match.Task.RedirectPort), taskPickCode, resolvedName, resolvedType, u.logger); err != nil {
			u.logger.Warnf("[%s] 生成 STRM 失败，任务 #%d (%s): %v", task.Name, match.Index, match.Task.Name, err)
		}
	}
}

func (u *Uploader) generateStrmForNormalUploads(ctx context.Context, drv UploadDriver, task gcfg.UploadTask, candidates []uploadStrmCandidate) {
	if len(candidates) == 0 || !task.GenerateStrm {
		return
	}
	if len(candidates) < normalUploadStrmFullGenerationThreshold {
		for _, candidate := range candidates {
			u.generateStrmIfNeeded(ctx, drv, task, candidate.RelPath, candidate.TargetDirID, candidate.FileName, candidate.PickCode)
		}
		return
	}

	cfg, err := u.reloadConfig()
	if err != nil {
		u.logger.Warnf("[%s] 读取配置失败，跳过批量 STRM 生成: %v", task.Name, err)
		return
	}
	if strings.TrimSpace(cfg.System.Host) == "" || strings.Contains(cfg.System.Host, "请填写") {
		u.logger.Warnf("[%s] system.host 未配置，跳过批量 STRM 生成", task.Name)
		return
	}

	mediaExts := cfg.Strm.MediaExtMap()
	storageName, storageType := driverStorageMeta(drv)
	matched := make(map[int]uploadStrmTaskMatch)
	for _, candidate := range candidates {
		if !mediaExts[strings.ToLower(filepath.Ext(candidate.RemotePath))] {
			continue
		}
		for _, match := range matchingUploadStrmTasksForDriver(cfg, candidate.RemotePath, task, storageName, storageType) {
			matched[match.Index] = match
		}
	}
	if len(matched) == 0 {
		u.logger.Warnf("[%s] 普通上传文件未匹配任何启用的 STRM 任务，跳过批量生成", task.Name)
		return
	}

	genDrv, ok := drv.(uploadStrmGenerateDriver)
	if !ok {
		u.logger.Warnf("[%s] 当前上传驱动不支持 STRM 任务批量生成，退回逐文件生成", task.Name)
		for _, candidate := range candidates {
			u.generateStrmIfNeeded(ctx, drv, task, candidate.RelPath, candidate.TargetDirID, candidate.FileName, candidate.PickCode)
		}
		return
	}

	indexes := make([]int, 0, len(matched))
	for index := range matched {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	u.logger.Infof("[%s] 普通上传文件 %d 个，达到阈值 %d，改用 STRM 任务批量生成", task.Name, len(candidates), normalUploadStrmFullGenerationThreshold)
	for _, index := range indexes {
		match := matched[index]
		resolvedName, resolvedType := resolveUploadStrmTargetStorage(cfg, match.Task, storageName, storageType)
		if err := u.runMatchedStrmTask(ctx, genDrv, cfg, match.Task, task.Name, index, resolvedName, resolvedType); err != nil {
			u.logger.Warnf("[%s] 批量生成 STRM 任务 #%d (%s) 失败: %v", task.Name, index, match.Task.Name, err)
		}
	}
}

func (u *Uploader) shouldDeferNormalUploadPickCode(task gcfg.UploadTask, pendingFiles []indexedFile) bool {
	if !task.GenerateStrm || len(pendingFiles) < normalUploadStrmFullGenerationThreshold {
		return false
	}
	cfg, err := u.reloadConfig()
	if err != nil {
		return false
	}
	if strings.TrimSpace(cfg.System.Host) == "" || strings.Contains(cfg.System.Host, "请填写") {
		return false
	}
	mediaExts := cfg.Strm.MediaExtMap()
	matchedCount := 0
	for _, item := range pendingFiles {
		remotePath := uploadRemoteFilePath(task.RemotePath, item.File.RelPath)
		if !mediaExts[strings.ToLower(filepath.Ext(remotePath))] {
			continue
		}
		if len(matchingUploadStrmTasks(cfg, remotePath)) == 0 {
			continue
		}
		matchedCount++
		if matchedCount >= normalUploadStrmFullGenerationThreshold {
			return true
		}
	}
	return false
}

func (u *Uploader) runMatchedStrmTask(ctx context.Context, drv uploadStrmGenerateDriver, cfg *gcfg.Config, task gcfg.StrmTask, uploadTaskName string, taskIndex int, storageName, storageType string) error {
	u.mu.Lock()
	strmRunner := u.strmRunner
	u.mu.Unlock()
	if strmRunner != nil {
		return strmRunner(ctx, taskIndex, nil)
	}
	outputDir := task.OutputDir
	if outputDir == "" {
		outputDir = cfg.Strm.OutputDir
	}
	if outputDir == "" {
		return fmt.Errorf("STRM 任务未配置输出目录，且全局 STRM 输出目录为空")
	}
	taskCfg := strm.TaskConfig{
		Name:             task.Name,
		Path:             task.Path,
		Mode:             task.Mode,
		OutputDir:        task.OutputDir,
		StripPrefix:      task.StripPrefix,
		StrmFormat:       task.StrmFormat,
		StorageName:      storageName,
		StorageType:      storageType,
		DownloadMetadata: task.DownloadMetadata,
	}
	genCfg := strm.GenConfig{
		RedirectHost:   cfg.RedirectHostForPort(task.RedirectPort),
		APIDelayMs:     cfg.Strm.APIDelayMs,
		MediaExtMap:    cfg.Strm.MediaExtMap(),
		MetadataExtMap: cfg.Strm.MetadataExtMap(),
	}
	logFn := func(format string, args ...interface{}) {
		if u.logger != nil {
			u.logger.Infof("[%s][STRM任务#%d] "+format, append([]interface{}{uploadTaskName, taskIndex}, args...)...)
		}
	}
	stats, err := strm.GenerateForPath(ctx, drv, task.Path, outputDir, taskCfg, genCfg, logFn)
	if err != nil {
		return err
	}
	if u.logger != nil && stats != nil {
		u.logger.Infof("[%s] STRM 任务 #%d (%s) 批量生成完成: 媒体=%d 新增=%d 覆盖=%d 跳过=%d 失败=%d",
			uploadTaskName, taskIndex, task.Name, stats.MediaTotal, stats.Created, stats.Overwritten, stats.Skipped, stats.Failed)
	}
	return nil
}

type uploadStrmTaskMatch struct {
	Index int
	Task  gcfg.StrmTask
}

func matchingUploadStrmTasks(cfg *gcfg.Config, remotePath string) []uploadStrmTaskMatch {
	if cfg == nil {
		return nil
	}
	var matches []uploadStrmTaskMatch
	for i, task := range cfg.Strm.Tasks {
		if !task.Enabled {
			continue
		}
		if isRemotePathWithin(remotePath, task.Path) {
			matches = append(matches, uploadStrmTaskMatch{Index: i, Task: task})
		}
	}
	return matches
}

func strmTaskUsesPickCode(task gcfg.StrmTask) bool {
	format := strings.ToLower(strings.TrimSpace(task.StrmFormat))
	return format != "path"
}

func resolveUploadedPickCode(ctx context.Context, drv UploadDriver, targetDirID, fileName string) (string, error) {
	if drv == nil {
		return "", fmt.Errorf("上传驱动为空")
	}
	files, err := drv.ListFiles(ctx, targetDirID)
	if err != nil {
		return "", err
	}
	for _, file := range files {
		if file.Name == fileName {
			if file.PickCode == "" {
				return "", fmt.Errorf("文件缺少 pickCode: %s", fileName)
			}
			return file.PickCode, nil
		}
	}
	return "", fmt.Errorf("上传文件未在目标目录中找到: %s", fileName)
}

func uploadRemoteFilePath(remoteRoot, relPath string) string {
	root := normalizeRemotePath(remoteRoot)
	rel := normalizeRemotePath(strings.ReplaceAll(relPath, "\\", "/"))
	if root == "" {
		return rel
	}
	if rel == "" {
		return root
	}
	return root + "/" + rel
}

func writeUploadStrmWithTask(cfg *gcfg.Config, task gcfg.StrmTask, remotePath, uploadTaskName, redirectHost, pickCode string, logger *zap.SugaredLogger) error {
	return writeUploadStrmWithStorage(cfg, task, remotePath, uploadTaskName, redirectHost, pickCode, "", "", logger)
}

func writeUploadStrmWithStorage(cfg *gcfg.Config, task gcfg.StrmTask, remotePath, uploadTaskName, redirectHost, pickCode, storageName, storageType string, logger *zap.SugaredLogger) error {
	cleanRoot := normalizeRemotePath(task.Path)
	if cleanRoot == "" {
		return fmt.Errorf("所选 STRM 任务缺少来源路径")
	}
	if !isRemotePathWithin(remotePath, cleanRoot) {
		return fmt.Errorf("上传后的远程路径不在所选 STRM 任务来源目录内: %s 不属于 %s", remotePath, cleanRoot)
	}
	outputDir := task.OutputDir
	if outputDir == "" {
		outputDir = cfg.Strm.OutputDir
	}
	if outputDir == "" {
		return fmt.Errorf("所选 STRM 任务未配置输出目录，且全局 STRM 输出目录为空")
	}
	mode := task.Mode
	if mode == "" {
		mode = "skip"
	}
	logFn := func(format string, args ...interface{}) {
		if logger != nil {
			logger.Infof("[%s] "+format, append([]interface{}{uploadTaskName}, args...)...)
		}
	}
	isCustomStorage := isCustomVFSStorage(storageType)
	preferPickCode := !isCustomStorage && strmTaskUsesPickCode(task)
	entry := strm.MediaEntry{Path: remotePath, PickCode: pickCode}
	if isCustomStorage {
		entry.StorageName = strings.TrimSpace(storageName)
		entry.PickCode = ""
	} else if preferPickCode && pickCode == "" {
		if strings.EqualFold(mode, "skip") {
			if relStrm, err := strmpath.ExpectedStrmRelPath(remotePath, cleanRoot, task.StripPrefix); err == nil && relStrm != "" {
				if _, statErr := os.Stat(filepath.Join(outputDir, filepath.FromSlash(relStrm))); statErr == nil {
					return nil
				}
			}
		}
		return fmt.Errorf("所选 STRM 任务为 pickcode 形式，但上传文件缺少 pickCode")
	}
	created, skipped, overwritten, failed, _ := strm.WriteStrmFilesDetailed(
		redirectHost,
		mode,
		task.StripPrefix,
		[]strm.MediaEntry{entry},
		outputDir,
		cleanRoot,
		preferPickCode,
		logFn,
	)
	if failed > 0 {
		return fmt.Errorf("写入失败=%d", failed)
	}
	if logger != nil {
		logger.Infof("[%s] 已按 STRM 任务生成 STRM: %s (新建=%d, 跳过=%d, 覆盖=%d)", uploadTaskName, remotePath, created, skipped, overwritten)
	}
	return nil
}

func driverStorageMeta(d UploadDriver) (storageName, storageType string) {
	meta, ok := d.(uploadDriverStorageMeta)
	if !ok || meta == nil {
		return "", ""
	}
	return strings.TrimSpace(meta.GetAccountName()), strings.ToLower(strings.TrimSpace(string(meta.Kind())))
}

func isCustomVFSStorage(storageType string) bool {
	t := strings.ToLower(strings.TrimSpace(storageType))
	return t != "" && t != string(vfs.Kind115)
}

func supportsRapidUpload(d UploadDriver) bool {
	capDrv, ok := d.(rapidUploadCapability)
	if !ok || capDrv == nil {
		return true
	}
	return capDrv.SupportsRapidUpload()
}

func resolveUploadStrmTargetStorage(cfg *gcfg.Config, strmTask gcfg.StrmTask, fallbackName, fallbackType string) (string, string) {
	req := strings.TrimSpace(strmTask.DriverName)
	if req != "" && cfg != nil {
		if storage := cfg.FindStoragePluginByName(req); storage != nil && strings.EqualFold(strings.TrimSpace(storage.Name), req) {
			return strings.TrimSpace(storage.Name), strings.ToLower(strings.TrimSpace(storage.Type))
		}
		return req, ""
	}
	if strings.TrimSpace(fallbackName) != "" || strings.TrimSpace(fallbackType) != "" {
		return strings.TrimSpace(fallbackName), strings.ToLower(strings.TrimSpace(fallbackType))
	}
	return "", ""
}

func matchingUploadStrmTasksForDriver(cfg *gcfg.Config, remotePath string, uploadTask gcfg.UploadTask, storageName, storageType string) []uploadStrmTaskMatch {
	if cfg != nil && uploadTask.StrmTaskIndex > 0 && uploadTask.StrmTaskIndex < len(cfg.Strm.Tasks) {
		explicit := cfg.Strm.Tasks[uploadTask.StrmTaskIndex]
		if explicit.Enabled {
			return []uploadStrmTaskMatch{{Index: uploadTask.StrmTaskIndex, Task: explicit}}
		}
	}
	allMatches := matchingUploadStrmTasks(cfg, remotePath)
	if len(allMatches) == 0 {
		return nil
	}
	uploadReq := strings.TrimSpace(storageName)
	if uploadReq == "" {
		uploadReq = strings.TrimSpace(uploadTask.DriverName)
	}
	if uploadReq == "" {
		uploadReq = strings.TrimSpace(uploadTask.CookieName)
	}
	if uploadReq == "" && !isCustomVFSStorage(storageType) {
		return allMatches
	}
	filtered := make([]uploadStrmTaskMatch, 0, len(allMatches))
	for _, match := range allMatches {
		strmReq := strings.TrimSpace(match.Task.DriverName)
		if strmReq != "" && uploadReq != "" && !strings.EqualFold(strmReq, uploadReq) && (cfg == nil || !cfg.SameLogical115Account(strmReq, uploadReq)) {
			continue
		}
		filtered = append(filtered, match)
	}
	return filtered
}

func isRemotePathWithin(path, root string) bool {
	path = normalizeRemotePath(path)
	root = normalizeRemotePath(root)
	return root != "" && (path == root || strings.HasPrefix(path, root+"/"))
}

func firstNonEmptyUpload(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func formatCooldown(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	}
	if d%time.Minute == 0 {
		return fmt.Sprintf("%d 分钟", int(d/time.Minute))
	}
	return d.String()
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (u *Uploader) updateFileProgress(taskIndex int, fileIndex int, status FileStatus, message string) {
	u.mu.Lock()
	defer u.mu.Unlock()

	p, ok := u.progress[taskIndex]
	if !ok {
		return
	}

	if fileIndex >= 0 && fileIndex < len(p.Files) {
		p.Files[fileIndex].Status = status
		p.Files[fileIndex].Message = message
	}
}

func (u *Uploader) GetProgress(taskIndex int) *TaskProgress {
	u.mu.Lock()
	defer u.mu.Unlock()

	p, ok := u.progress[taskIndex]
	if !ok {
		return nil
	}

	cp := *p
	cp.Files = make([]FileEntry, len(p.Files))
	copy(cp.Files, p.Files)
	return &cp
}

func (u *Uploader) GetAllProgress() map[int]*TaskProgress {
	u.mu.Lock()
	defer u.mu.Unlock()

	result := make(map[int]*TaskProgress)
	for k, v := range u.progress {
		cp := *v
		cp.Files = make([]FileEntry, len(v.Files))
		copy(cp.Files, v.Files)
		result[k] = &cp
	}
	return result
}

func (u *Uploader) IsRunning(taskIndex int) bool {
	u.mu.Lock()
	defer u.mu.Unlock()

	_, ok := u.running[taskIndex]
	return ok
}

func (u *Uploader) HasRunningAtOrAfter(taskIndex int) bool {
	u.mu.Lock()
	defer u.mu.Unlock()

	for idx := range u.running {
		if idx >= taskIndex {
			return true
		}
	}
	return false
}

func (u *Uploader) RemoveTaskState(deletedIndex int) {
	u.mu.Lock()
	defer u.mu.Unlock()

	delete(u.progress, deletedIndex)
	nextProgress := make(map[int]*TaskProgress, len(u.progress))
	for idx, p := range u.progress {
		if idx > deletedIndex {
			nextProgress[idx-1] = p
		} else {
			nextProgress[idx] = p
		}
	}
	u.progress = nextProgress
}

func timePtr(t time.Time) *time.Time {
	return &t
}
