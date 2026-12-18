package strm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/httpx"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
	"github.com/Qoo-330ml/Hexgate/pkg/strmpath"
	"golang.org/x/time/rate"
)

const maxOutputNameBytes = strmpath.MaxOutputNameBytes
const metadataDownloadQPS = 1

type StrmDriver interface {
	GetFileByPath(ctx context.Context, path string) (*vfs.File, error)
	ListFiles(ctx context.Context, dirID string) ([]vfs.File, error)
}

type DownloadInfoProvider interface {
	DownloadInfo(ctx context.Context, pickCode string) (*vfs.DownloadInfo, error)
}

type CDNClientProvider interface {
	CDNClient() *http.Client
}

type DirTreeExporter interface {
	ExportDirTree(ctx context.Context, dirID string, timeout time.Duration) ([]string, error)
}

type DirTreeEntryExporter interface {
	ExportDirTreeEntries(ctx context.Context, dirID, rootPath string, timeout time.Duration) ([]vfs.File, error)
}

type StrmDirTreeEntryExporter interface {
	ExportStrmDirTreeEntries(ctx context.Context, dirID, rootPath string, timeout time.Duration) ([]vfs.File, error)
}

type StrmDirTreeTypedEntryExporter interface {
	ExportStrmDirTreeEntriesWithType(ctx context.Context, dirID, rootPath string, timeout time.Duration, fileType int) ([]vfs.File, error)
}

type StrmDirResolver interface {
	GetDirByPath(ctx context.Context, path string) (*vfs.File, error)
}

var p115VideoTypeExts = map[string]bool{
	".mkv": true, ".mp4": true, ".avi": true, ".mov": true, ".wmv": true,
	".webm": true, ".m4v": true, ".ts": true, ".m2ts": true,
	".flv": true, ".rmvb": true, ".mpg": true, ".mpeg": true,
}

func strm115FileTypeFilter(task TaskConfig, cfg GenConfig) int {
	if task.DownloadMetadata || len(cfg.MediaExtMap) == 0 {
		return 0
	}
	for ext, enabled := range cfg.MediaExtMap {
		if !enabled {
			continue
		}
		if !p115VideoTypeExts[strings.ToLower(strings.TrimSpace(ext))] {
			return 0
		}
	}
	return 4
}

type MediaEntry struct {
	Path          string `json:"path"`
	PickCode      string `json:"pick_code,omitempty"`
	StorageName   string `json:"storage_name,omitempty"`
	MediaType     string `json:"media_type,omitempty"`
	TMDBID        int    `json:"tmdb_id,omitempty"`
	PipelineJobID uint   `json:"pipeline_job_id,omitempty"`
}

type GenConfig struct {
	RedirectHost   string
	APIDelayMs     int
	MediaExtMap    map[string]bool
	MetadataExtMap map[string]bool
}

type TaskConfig struct {
	Name             string
	Path             string
	Mode             string
	OutputDir        string
	StripPrefix      int
	StrmFormat       string
	StorageName      string
	StorageType      string
	DownloadMetadata bool
}

type GenerateStats struct {
	MediaTotal          int               `json:"media_total"`
	Created             int               `json:"created"`
	Skipped             int               `json:"skipped"`
	Overwritten         int               `json:"overwritten"`
	Failed              int               `json:"failed"`
	Written             []WrittenStrm     `json:"written,omitempty"`
	Expected            []string          `json:"expected,omitempty"`
	MetadataTotal       int               `json:"metadata_total"`
	MetadataDownloaded  int               `json:"metadata_downloaded"`
	MetadataSkipped     int               `json:"metadata_skipped"`
	MetadataOverwritten int               `json:"metadata_overwritten"`
	MetadataFailed      int               `json:"metadata_failed"`
	Duration            time.Duration     `json:"duration"`
	Incremental         bool              `json:"incremental,omitempty"`
	RemovedStrm         int               `json:"removed_strm,omitempty"`
	RootCID             string            `json:"-"`
	DirMap              map[string]string `json:"-"`
	FileMap             map[string]string `json:"-"`
}

func expectedStrmPaths(allMedia []MediaEntry, cleanRoot string, stripPrefix int) []string {
	paths := make([]string, 0, len(allMedia))
	for _, entry := range allMedia {
		strmRelPath, err := strmpath.ExpectedStrmRelPath(entry.Path, cleanRoot, stripPrefix)
		if err == nil {
			if strmRelPath != "" {
				paths = append(paths, strmRelPath)
			}
		}
	}
	return paths
}

func resolveStrmOutputPath(relPath, outputDir string) (string, string, error) {
	ext := filepath.Ext(relPath)
	strmRelPath := shortenOutputRelPath(relPath[:len(relPath)-len(ext)] + ".strm")
	strmFullPath, err := safeOutputPath(outputDir, strmRelPath)
	return strmRelPath, strmFullPath, err
}

type WrittenStrm struct {
	SourcePath  string `json:"source_path"`
	StrmRelPath string `json:"strm_rel_path"`
	Action      string `json:"action"`
}

type LogFunc func(format string, args ...interface{})

func normalizeConflictMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "overwrite", "cover", "覆盖", "覆盖已存在的文件":
		return "overwrite"
	default:
		return "skip"
	}
}

func escapeStrmQueryValue(value string) string {
	const hex = "0123456789ABCDEF"

	var builder strings.Builder
	builder.Grow(len(value))
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b >= 0x80 {
			builder.WriteByte(b)
			continue
		}
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || b == '-' || b == '.' || b == '_' || b == '~' {
			builder.WriteByte(b)
			continue
		}
		builder.WriteByte('%')
		builder.WriteByte(hex[b>>4])
		builder.WriteByte(hex[b&0x0F])
	}
	return builder.String()
}

func IsMediaFile(name string, extMap map[string]bool) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return extMap[ext]
}

func FilterMediaFromTree(paths []string, rootPath string, extMap map[string]bool) []MediaEntry {
	var result []MediaEntry
	for _, p := range paths {
		name := filepath.Base(p)
		if IsMediaFile(name, extMap) {
			result = append(result, MediaEntry{Path: p})
		}
	}
	return result
}

func FilterByExt(files []MediaEntry, extMap map[string]bool) []MediaEntry {
	var result []MediaEntry
	for _, f := range files {
		if IsMediaFile(filepath.Base(f.Path), extMap) {
			result = append(result, f)
		}
	}
	return result
}

func pathWithinRoot(path, root string) bool {
	path = cleanRemotePath(path)
	root = cleanRemotePath(root)
	return root == "" || path == root || strings.HasPrefix(path, root+"/")
}

func EntriesFromPaths(paths []string) []MediaEntry {
	result := make([]MediaEntry, 0, len(paths))
	for _, p := range paths {
		result = append(result, MediaEntry{Path: p})
	}
	return result
}

func RelativeOutputPath(path, cleanRoot string, stripPrefix int) string {
	return strmpath.RelativeOutputPath(path, cleanRoot, stripPrefix)
}

func normalizeExportedMediaPath(path, cleanRoot string) string {
	path = cleanRemotePath(path)
	cleanRoot = cleanRemotePath(cleanRoot)
	if path == "" || cleanRoot == "" {
		return path
	}
	if path == cleanRoot || strings.HasPrefix(path, cleanRoot+"/") {
		return path
	}

	rootParts := strings.Split(cleanRoot, "/")
	pathParts := strings.Split(path, "/")
	maxOverlap := len(rootParts)
	if len(pathParts) < maxOverlap {
		maxOverlap = len(pathParts)
	}
	for overlap := maxOverlap; overlap > 0; overlap-- {
		matches := true
		for i := 0; i < overlap; i++ {
			if rootParts[len(rootParts)-overlap+i] != pathParts[i] {
				matches = false
				break
			}
		}
		if matches {
			prefix := strings.Join(rootParts[:len(rootParts)-overlap], "/")
			if prefix == "" {
				return path
			}
			return prefix + "/" + path
		}
	}

	return cleanRoot + "/" + path
}

func shortenOutputRelPath(relPath string) string {
	return strmpath.ShortenOutputRelPath(relPath)
}

func safeOutputPath(outputDir, relPath string) (string, error) {
	cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimSpace(relPath)))
	if cleanRel == "." || cleanRel == "" {
		return "", fmt.Errorf("输出路径为空")
	}
	if filepath.IsAbs(cleanRel) || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("拒绝不安全的输出路径: %s", relPath)
	}

	baseAbs, err := filepath.Abs(outputDir)
	if err != nil {
		return "", err
	}
	targetAbs, err := filepath.Abs(filepath.Join(baseAbs, cleanRel))
	if err != nil {
		return "", err
	}
	relToBase, err := filepath.Rel(baseAbs, targetAbs)
	if err != nil {
		return "", err
	}
	if relToBase == ".." || strings.HasPrefix(relToBase, ".."+string(filepath.Separator)) || filepath.IsAbs(relToBase) {
		return "", fmt.Errorf("输出路径越界: %s", relPath)
	}
	return targetAbs, nil
}

func WriteStrmFiles(redirectHost string, mode string, stripPrefix int, allMedia []MediaEntry, outputDir, cleanRoot string, log LogFunc) (created, skipped, overwritten, failed int) {
	created, skipped, overwritten, failed, _ = WriteStrmFilesDetailed(redirectHost, mode, stripPrefix, allMedia, outputDir, cleanRoot, true, log)
	return
}

func WriteStrmFilesDetailed(redirectHost string, mode string, stripPrefix int, allMedia []MediaEntry, outputDir, cleanRoot string, preferPickCode bool, log LogFunc) (created, skipped, overwritten, failed int, written []WrittenStrm) {
	mode = normalizeConflictMode(mode)
	for _, entry := range allMedia {
		relPath := RelativeOutputPath(entry.Path, cleanRoot, stripPrefix)

		if relPath == "" {
			log("跳过 (路径为空): %s", entry.Path)
			continue
		}

		ext := filepath.Ext(relPath)
		if ext == "" {
			log("跳过 (无扩展名): %s", entry.Path)
			continue
		}
		strmRelPath, strmFullPath, err := resolveStrmOutputPath(relPath, outputDir)
		if err != nil {
			failed++
			log("跳过非法路径 %s：%v", strmRelPath, err)
			continue
		}

		exists := false
		if _, err := os.Stat(strmFullPath); err == nil {
			exists = true
		}

		content := fmt.Sprintf("%s/strm/api/302?path=%s",
			redirectHost, escapeStrmQueryValue(entry.Path))
		if strings.TrimSpace(entry.StorageName) != "" {
			storagePath := strings.TrimSpace(entry.Path)
			if storagePath != "" && !strings.HasPrefix(storagePath, "/") {
				storagePath = "/" + storagePath
			}
			content = fmt.Sprintf("%s/strm/api/302?storage=%s&path=%s",
				redirectHost, escapeStrmQueryValue(strings.TrimSpace(entry.StorageName)), escapeStrmQueryValue(storagePath))
		} else if preferPickCode && entry.PickCode != "" {
			content = fmt.Sprintf("%s/strm/api/302?pickcode=%s&path=%s",
				redirectHost, escapeStrmQueryValue(entry.PickCode), escapeStrmQueryValue(entry.Path))
		}

		if exists && mode != "overwrite" {
			shouldRefreshPickCode := false
			if preferPickCode && entry.PickCode != "" {
				if existingBytes, readErr := os.ReadFile(strmFullPath); readErr == nil {
					if strings.TrimSpace(string(existingBytes)) != content {
						shouldRefreshPickCode = true
					}
				}
			}
			if !shouldRefreshPickCode {
				skipped++
				log("跳过 (已存在): %s", strmRelPath)
				continue
			}
		}

		if err := os.MkdirAll(filepath.Dir(strmFullPath), 0755); err != nil {
			failed++
			log("创建目录失败 %s：%v", strmRelPath, err)
			continue
		}
		if err := os.WriteFile(strmFullPath, []byte(content), 0644); err != nil {
			failed++
			log("写入 STRM 失败 %s：%v", strmRelPath, err)
			continue
		}
		if exists {
			overwritten++
			written = append(written, WrittenStrm{SourcePath: entry.Path, StrmRelPath: strmRelPath, Action: "overwrite"})
			log("覆盖: %s", strmRelPath)
		} else {
			created++
			written = append(written, WrittenStrm{SourcePath: entry.Path, StrmRelPath: strmRelPath, Action: "create"})
			log("生成: %s", strmRelPath)
		}
	}
	return
}

func GenerateForEntries(ctx context.Context, drv StrmDriver, rootPath, outputDir string, entries []MediaEntry, task TaskConfig, cfg GenConfig, log LogFunc) (*GenerateStats, error) {
	startTime := time.Now()
	stats := &GenerateStats{Incremental: true}
	cleanRoot := cleanRemotePath(rootPath)

	label := task.Name
	if label == "" {
		label = cleanRoot
	}
	log("◈ 增量 STRM 任务「%s」", label)
	log("来源模板：%s", cleanRoot)
	log("输出目录：%s", outputDir)
	log("写入策略：%s，剔除前缀 %d 级，链接形式：%s", humanStrmMode(task.Mode), task.StripPrefix, humanStrmFormat(task.StrmFormat))

	isCustomStorage := strings.TrimSpace(task.StorageType) != "" && !strings.EqualFold(strings.TrimSpace(task.StorageType), "115")
	strmFormat := strings.ToLower(strings.TrimSpace(task.StrmFormat))
	if strmFormat != "path" && strmFormat != "pickcode" {
		strmFormat = "pickcode"
	}
	preferPickCode := !isCustomStorage && strmFormat == "pickcode"

	seen := make(map[string]bool)
	allMedia := make([]MediaEntry, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			stats.Failed++
			return stats, err
		}
		entry.Path = cleanRemotePath(entry.Path)
		if entry.Path == "" {
			continue
		}
		if mapped, ok := remapEntryPathToRoot(entry.Path, cleanRoot); ok {
			entry.Path = mapped
		} else {
			log("跳过 (不在 STRM 任务来源内): %s", entry.Path)
			continue
		}
		if seen[entry.Path] {
			continue
		}
		seen[entry.Path] = true
		if !IsMediaFile(filepath.Base(entry.Path), cfg.MediaExtMap) {
			log("跳过非媒体文件: %s", entry.Path)
			continue
		}
		if isCustomStorage && entry.StorageName == "" {
			entry.StorageName = strings.TrimSpace(task.StorageName)
		}
		if preferPickCode && entry.PickCode == "" {
			file, err := drv.GetFileByPath(ctx, entry.Path)
			if err != nil {
				stats.Failed++
				log("获取 PickCode 失败 %s：%v", entry.Path, err)
				continue
			}
			if file == nil || file.IsDir() {
				stats.Failed++
				log("失败（目标不是文件）: %s", entry.Path)
				continue
			}
			entry.PickCode = file.PickCode
		}
		allMedia = append(allMedia, entry)
	}

	stats.MediaTotal = len(allMedia)
	log("本次增量媒体文件 %d 个", len(allMedia))

	created, skipped, overwritten, failed, written := WriteStrmFilesDetailed(cfg.RedirectHost, task.Mode, task.StripPrefix, allMedia, outputDir, cleanRoot, preferPickCode, log)
	stats.Created = created
	stats.Skipped = skipped
	stats.Overwritten = overwritten
	stats.Failed += failed
	stats.Written = written

	if !isCustomStorage {
		SavePickCodesToDB(allMedia, log)
	}

	if task.DownloadMetadata && len(allMedia) > 0 && len(cfg.MetadataExtMap) > 0 {
		metaSeen := make(map[string]bool)
		var metaFiles []MediaEntry
		checkedDirs := make(map[string]bool)
		for _, m := range allMedia {
			parentDir := cleanRemotePath(filepath.Dir(m.Path))
			if parentDir == "" || parentDir == "." || checkedDirs[parentDir] {
				continue
			}
			checkedDirs[parentDir] = true
			dirFile, dErr := drv.GetFileByPath(ctx, parentDir)
			if dErr != nil || dirFile == nil || !dirFile.IsDir() {
				continue
			}
			children, lErr := drv.ListFiles(ctx, dirFile.ID)
			if lErr != nil {
				continue
			}
			for _, ch := range children {
				if ch.IsDir() || !IsMediaFile(ch.Name, cfg.MetadataExtMap) {
					continue
				}
				childPath := cleanRemotePath(parentDir + "/" + ch.Name)
				if metaSeen[childPath] {
					continue
				}
				metaSeen[childPath] = true
				metaFiles = append(metaFiles, MediaEntry{
					Path:        childPath,
					PickCode:    ch.PickCode,
					StorageName: m.StorageName,
				})
			}
		}
		if len(metaFiles) > 0 {
			stats.MetadataTotal = len(metaFiles)
			dl, sk, ov, fl := DownloadMetadataFiles(ctx, drv, task.StripPrefix, metaFiles, outputDir, cleanRoot, log)
			stats.MetadataDownloaded = dl
			stats.MetadataSkipped = sk
			stats.MetadataOverwritten = ov
			stats.MetadataFailed = fl
		}
	}

	elapsed := time.Since(startTime).Round(time.Millisecond)
	stats.Duration = elapsed
	log("耗时 %v → 新增 %d, 覆盖 %d, 跳过 %d, 失败 %d", elapsed, created, overwritten, skipped, stats.Failed)
	if stats.Failed > 0 {
		return stats, fmt.Errorf("STRM 写入失败 %d 个文件", stats.Failed)
	}

	return stats, nil
}

// remapEntryPathToRoot checks whether entryPath is already under cleanRoot, and otherwise
// handles cross-storage mount prefix separation (e.g. 115 organizer path "媒体库/剧集/Show/S01E01.mkv"
// vs OpenList/WebDAV playback STRM root "115/媒体库/剧集").
func remapEntryPathToRoot(entryPath, cleanRoot string) (string, bool) {
	if pathWithinRoot(entryPath, cleanRoot) {
		return entryPath, true
	}
	if cleanRoot == "" || entryPath == "" {
		return entryPath, false
	}
	rootParts := strings.Split(cleanRoot, "/")
	entryParts := strings.Split(entryPath, "/")
	// Find the longest non-empty suffix of cleanRoot that matches a prefix of entryPath.
	for i := 1; i < len(rootParts); i++ {
		suffix := rootParts[i:]
		if len(suffix) >= len(entryParts) {
			continue
		}
		matched := true
		for j := range suffix {
			if !strings.EqualFold(suffix[j], entryParts[j]) {
				matched = false
				break
			}
		}
		if matched {
			prefix := strings.Join(rootParts[:i], "/")
			return cleanRemotePath(prefix + "/" + entryPath), true
		}
	}
	return entryPath, false
}

func DownloadMetadataFiles(ctx context.Context, drv StrmDriver, stripPrefix int, files []MediaEntry, outputDir, cleanRoot string, log LogFunc) (downloaded, skipped, overwritten, failed int) {
	downloader, ok := drv.(DownloadInfoProvider)
	if !ok {
		log("跳过元数据下载：当前存储驱动不支持文件下载接口")
		return
	}
	pathCache := newStrmPathCache(drv)

	// 元数据是整文件下载（写入磁盘，体积不可预设），与 DualDriver.CDNClient() 返回的
	// streaming client 保持一致：不设整体超时，避免长传输被 60s 打断。
	client := httpx.Streaming()
	if provider, ok := drv.(CDNClientProvider); ok {
		if cdn := provider.CDNClient(); cdn != nil {
			client = cdn
		}
	}
	downloadLimiter := rate.NewLimiter(rate.Limit(metadataDownloadQPS), 1)

	for _, entry := range files {
		if err := ctx.Err(); err != nil {
			failed++
			log("元数据下载已取消: %v", err)
			return
		}
		relPath := RelativeOutputPath(entry.Path, cleanRoot, stripPrefix)
		if relPath == "" {
			log("元数据跳过 (路径为空): %s", entry.Path)
			continue
		}
		relPath = shortenOutputRelPath(relPath)

		localPath, err := safeOutputPath(outputDir, relPath)
		if err != nil {
			failed++
			log("元数据路径非法 %s：%v", relPath, err)
			continue
		}
		exists := false
		if _, err := os.Stat(localPath); err == nil {
			exists = true
		}
		if exists {
			skipped++
			log("元数据跳过 (已存在): %s", relPath)
			continue
		}

		pickCode := entry.PickCode
		if pickCode == "" {
			file, err := pathCache.resolveFile(ctx, entry.Path)
			if err != nil {
				failed++
				log("获取元数据文件信息失败 %s：%v", entry.Path, err)
				continue
			}
			pickCode = file.PickCode
		}
		if pickCode == "" {
			failed++
			log("元数据跳过 (无 pick_code): %s", entry.Path)
			continue
		}

		if err := downloadLimiter.Wait(ctx); err != nil {
			failed++
			log("元数据下载已取消 %s：%v", entry.Path, err)
			return
		}
		// STRM 元数据批量下载属于后台任务：显式标记为低优先级，避免与播放取链抢 115 限速队列。
		info, err := downloader.DownloadInfo(vfs.WithBackgroundPriority(ctx), pickCode)
		if err != nil {
			failed++
			log("获取元数据下载链接失败 %s：%v", entry.Path, err)
			continue
		}

		if err := downloadFile(ctx, client, info, localPath); err != nil {
			failed++
			log("元数据下载失败 %s：%v", relPath, err)
			continue
		}

		downloaded++
		log("元数据下载: %s", relPath)
	}
	return
}

type strmPathCache struct {
	drv         StrmDriver
	filesByPath map[string]*vfs.File
	dirIDs      map[string]string
	listedDirs  map[string]bool
	dirErrors   map[string]error
}

func newStrmPathCache(drv StrmDriver) *strmPathCache {
	cache := &strmPathCache{
		drv:         drv,
		filesByPath: make(map[string]*vfs.File),
		dirIDs:      make(map[string]string),
		listedDirs:  make(map[string]bool),
		dirErrors:   make(map[string]error),
	}
	cache.cacheFile("", &vfs.File{ID: "0", IsDirFlag: 1, Name: "/"})
	return cache
}

func cleanRemotePath(path string) string {
	path = strings.TrimSpace(filepath.ToSlash(path))
	if path == "" || path == "/" {
		return ""
	}
	cleaned := filepath.ToSlash(filepath.Clean(path))
	cleaned = strings.TrimPrefix(cleaned, "./")
	cleaned = strings.Trim(cleaned, "/")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func remoteDir(path string) string {
	dir := filepath.Dir(cleanRemotePath(path))
	if dir == "." || dir == "/" {
		return ""
	}
	return cleanRemotePath(dir)
}

func joinRemotePath(parent, name string) string {
	parent = cleanRemotePath(parent)
	name = strings.Trim(name, "/")
	if parent == "" {
		return name
	}
	if name == "" {
		return parent
	}
	return parent + "/" + name
}

func (c *strmPathCache) cacheFile(path string, file *vfs.File) {
	if c == nil || file == nil {
		return
	}
	clean := cleanRemotePath(path)
	cp := *file
	cp.Path = clean
	c.filesByPath[clean] = &cp
	if cp.IsDir() && cp.ID != "" {
		c.dirIDs[clean] = cp.ID
	}
}

func (c *strmPathCache) resolveFile(ctx context.Context, path string) (*vfs.File, error) {
	clean := cleanRemotePath(path)
	if file := c.filesByPath[clean]; file != nil && file.ID != "" {
		return file, nil
	}
	parent := remoteDir(clean)
	if err := c.ensureListed(ctx, parent); err != nil {
		return nil, err
	}
	file := c.filesByPath[clean]
	if file == nil || file.ID == "" {
		return nil, fmt.Errorf("file not found: %s", clean)
	}
	return file, nil
}

func (c *strmPathCache) ensureListed(ctx context.Context, path string) error {
	clean := cleanRemotePath(path)
	if c.listedDirs[clean] {
		return nil
	}
	if err := c.dirErrors[clean]; err != nil {
		return err
	}
	dirID, err := c.ensureDirID(ctx, clean)
	if err != nil {
		c.dirErrors[clean] = err
		return err
	}
	files, err := c.drv.ListFiles(ctx, dirID)
	if err != nil {
		c.dirErrors[clean] = err
		return err
	}
	for _, file := range files {
		c.cacheFile(joinRemotePath(clean, file.Name), &file)
	}
	c.listedDirs[clean] = true
	return nil
}

func (c *strmPathCache) ensureDirID(ctx context.Context, path string) (string, error) {
	clean := cleanRemotePath(path)
	if id, ok := c.dirIDs[clean]; ok && id != "" {
		return id, nil
	}
	if clean == "" {
		return "0", nil
	}
	parent := remoteDir(clean)
	if err := c.ensureListed(ctx, parent); err != nil {
		return "", err
	}
	file := c.filesByPath[clean]
	if file == nil || file.ID == "" {
		return "", fmt.Errorf("directory not found: %s", clean)
	}
	if !file.IsDir() {
		return "", fmt.Errorf("path exists but is not a directory: %s", clean)
	}
	c.dirIDs[clean] = file.ID
	return file.ID, nil
}

func downloadFile(ctx context.Context, client *http.Client, info *vfs.DownloadInfo, localPath string) error {
	if info == nil || strings.TrimSpace(info.URL) == "" {
		return fmt.Errorf("下载信息为空")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", info.URL, nil)
	if err != nil {
		return err
	}
	for k, vv := range info.Header {
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
		return err
	}
	tmpPath := localPath + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		os.Remove(tmpPath)
		return copyErr
	}
	if closeErr != nil {
		os.Remove(tmpPath)
		return closeErr
	}
	return os.Rename(tmpPath, localPath)
}

func GenerateForPath(ctx context.Context, drv StrmDriver, rootPath, outputDir string, task TaskConfig, cfg GenConfig, log LogFunc) (*GenerateStats, error) {
	startTime := time.Now()
	stats := &GenerateStats{}
	cleanRoot := strings.Trim(filepath.Clean(rootPath), "/")

	label := task.Name
	if label == "" {
		label = cleanRoot
	}
	log("◈ STRM 任务「%s」", label)
	log("来源目录：%s", cleanRoot)
	log("输出目录：%s", outputDir)
	log("写入策略：%s，剔除前缀 %d 级，链接形式：%s", humanStrmMode(task.Mode), task.StripPrefix, humanStrmFormat(task.StrmFormat))

	var target *vfs.File
	var err error
	if dirResolver, ok := drv.(StrmDirResolver); ok {
		target, err = dirResolver.GetDirByPath(ctx, cleanRoot)
	} else {
		target, err = drv.GetFileByPath(ctx, cleanRoot)
	}
	if err != nil || target == nil || target.IsDirFlag != 1 {
		return stats, fmt.Errorf("找不到目录: '%s'", cleanRoot)
	}
	rootCID := target.ID
	stats.RootCID = rootCID
	stats.DirMap = map[string]string{rootCID: cleanRoot}
	stats.FileMap = make(map[string]string)

	var allFiles []MediaEntry

	isCustomStorage := strings.TrimSpace(task.StorageType) != "" && !strings.EqualFold(strings.TrimSpace(task.StorageType), "115")
	strmFormat := strings.ToLower(strings.TrimSpace(task.StrmFormat))
	if strmFormat != "path" && strmFormat != "pickcode" {
		strmFormat = "pickcode"
	}
	preferPickCode := !isCustomStorage && strmFormat == "pickcode"

	if isCustomStorage {
		log("使用 %s 网盘存储扫描目录树 (%s)...", task.StorageType, task.StorageName)
		var treeFiles []vfs.File
		var err error
		if entryExporter, ok := drv.(StrmDirTreeEntryExporter); ok {
			treeFiles, err = entryExporter.ExportStrmDirTreeEntries(ctx, rootCID, cleanRoot, 5*time.Minute)
		} else if entryExporter, ok := drv.(DirTreeEntryExporter); ok {
			treeFiles, err = entryExporter.ExportDirTreeEntries(ctx, rootCID, cleanRoot, 5*time.Minute)
		} else {
			return stats, fmt.Errorf("当前存储驱动不支持目录树扫描")
		}
		if err != nil {
			return stats, fmt.Errorf("网盘目录扫描失败：%v", err)
		}
		log("网盘目录扫描完成，共 %d 个条目", len(treeFiles))
		allFiles = make([]MediaEntry, 0, len(treeFiles))
		for _, f := range treeFiles {
			if f.IsDir() {
				continue
			}
			allFiles = append(allFiles, MediaEntry{
				Path:        f.Path,
				PickCode:    f.PickCode,
				StorageName: strings.TrimSpace(task.StorageName),
			})
		}
		if len(allFiles) == 0 {
			return stats, fmt.Errorf("网盘目录扫描返回空列表，已停止生成以避免空跑")
		}
	} else if preferPickCode {
		fileTypeFilter := strm115FileTypeFilter(task, cfg)
		if fileTypeFilter > 0 {
			log("正在通过 115 常规同步扫描目录 (目录ID=%s，已启用服务端视频过滤 type=%d)...", rootCID, fileTypeFilter)
		} else {
			log("正在通过 115 常规同步扫描目录 (目录ID=%s)...", rootCID)
		}
		var treeFiles []vfs.File
		var err error
		if typedExporter, ok := drv.(StrmDirTreeTypedEntryExporter); ok && fileTypeFilter > 0 {
			treeFiles, err = typedExporter.ExportStrmDirTreeEntriesWithType(ctx, rootCID, cleanRoot, 5*time.Minute, fileTypeFilter)
		} else if entryExporter, ok := drv.(StrmDirTreeEntryExporter); ok {
			treeFiles, err = entryExporter.ExportStrmDirTreeEntries(ctx, rootCID, cleanRoot, 5*time.Minute)
		} else if entryExporter, ok := drv.(DirTreeEntryExporter); ok {
			treeFiles, err = entryExporter.ExportDirTreeEntries(ctx, rootCID, cleanRoot, 5*time.Minute)
		} else {
			return stats, fmt.Errorf("当前驱动不支持 115 常规同步，无法生成 pickcode 形式 STRM")
		}
		if err != nil {
			return stats, fmt.Errorf("115 常规同步失败：%v", err)
		}
		log("常规同步完成，共 %d 个条目", len(treeFiles))
		allFiles = make([]MediaEntry, 0, len(treeFiles))
		for _, f := range treeFiles {
			cleanP := cleanRemotePath(f.Path)
			if f.IsDir() {
				if f.ID != "" && cleanP != "" {
					stats.DirMap[f.ID] = cleanP
				}
				continue
			}
			if f.CID != "" && cleanP != "" {
				if parentP := remoteDir(cleanP); parentP != "" {
					stats.DirMap[f.CID] = parentP
				}
			}
			if f.ID != "" && cleanP != "" {
				stats.FileMap[f.ID] = cleanP
			}
			allFiles = append(allFiles, MediaEntry{Path: f.Path, PickCode: f.PickCode})
		}
		if len(allFiles) == 0 {
			return stats, fmt.Errorf("115 常规同步返回空列表，已停止生成以避免空跑")
		}
	} else {
		exporter, ok := drv.(DirTreeExporter)
		if !ok {
			return stats, fmt.Errorf("当前驱动不支持 HTTP 目录树导出，无法生成路径形式 STRM")
		}
		log("STRM 路径形式：使用 HTTP 目录树导出 (CID: %s)...", rootCID)
		log("等待 115 服务端生成目录树文件（约 1-3 分钟）...")
		treePaths, err := exporter.ExportDirTree(ctx, rootCID, 5*time.Minute)
		if err != nil {
			return stats, fmt.Errorf("HTTP 目录树导出失败：%v", err)
		}
		log("目录树下载完成，共 %d 个条目", len(treePaths))
		for i := range treePaths {
			treePaths[i] = normalizeExportedMediaPath(treePaths[i], cleanRoot)
		}
		allFiles = EntriesFromPaths(treePaths)
		if len(allFiles) == 0 {
			return stats, fmt.Errorf("目录树导出返回空列表，已停止生成以避免空跑")
		}
	}

	allMedia := FilterByExt(allFiles, cfg.MediaExtMap)
	stats.MediaTotal = len(allMedia)
	stats.Expected = expectedStrmPaths(allMedia, cleanRoot, task.StripPrefix)
	log("共 %d 个媒体文件", len(allMedia))

	created, skipped, overwritten, failed, written := WriteStrmFilesDetailed(cfg.RedirectHost, task.Mode, task.StripPrefix, allMedia, outputDir, cleanRoot, preferPickCode, log)
	stats.Created = created
	stats.Skipped = skipped
	stats.Overwritten = overwritten
	stats.Failed = failed
	stats.Written = written

	if !isCustomStorage {
		SavePickCodesToDB(allMedia, log)
	}

	if task.DownloadMetadata {
		metadataFiles := FilterByExt(allFiles, cfg.MetadataExtMap)
		stats.MetadataTotal = len(metadataFiles)
		log("共 %d 个元数据文件", len(metadataFiles))
		downloaded, metadataSkipped, metadataOverwritten, metadataFailed := DownloadMetadataFiles(ctx, drv, task.StripPrefix, metadataFiles, outputDir, cleanRoot, log)
		stats.MetadataDownloaded = downloaded
		stats.MetadataSkipped = metadataSkipped
		stats.MetadataOverwritten = metadataOverwritten
		stats.MetadataFailed = metadataFailed
		log("元数据 → 下载 %d, 覆盖 %d, 跳过 %d, 失败 %d", downloaded, metadataOverwritten, metadataSkipped, metadataFailed)
	}

	elapsed := time.Since(startTime).Round(time.Millisecond)
	stats.Duration = elapsed
	log("耗时 %v → 新增 %d, 覆盖 %d, 跳过 %d, 失败 %d", elapsed, created, overwritten, skipped, failed)
	if failed > 0 {
		return stats, fmt.Errorf("STRM 写入失败 %d 个文件", failed)
	}

	return stats, nil
}

func SavePickCodesToDB(allMedia []MediaEntry, log LogFunc) {
	store := database.GetStore()
	if store == nil {
		return
	}
	var entries []database.PathPickCode
	saved := 0
	for _, m := range allMedia {
		if m.PickCode != "" {
			entries = append(entries, database.PathPickCode{
				Path:     m.Path,
				PickCode: m.PickCode,
			})
			saved++
		}
	}
	if len(entries) > 0 {
		if err := store.BatchLoadPathPickCodes(entries); err != nil {
			log("保存 PickCode 索引到数据库失败: %v", err)
		} else {
			log("已保存 %d 条 PickCode 索引到数据库", saved)
		}
	}
}

func humanStrmMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "overwrite":
		return "覆盖已有"
	case "skip", "":
		return "跳过已有"
	default:
		return mode
	}
}

func humanStrmFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "pickcode":
		return "PickCode 链接"
	case "path", "":
		return "路径链接"
	default:
		return format
	}
}

var _ = (*vfs.File)(nil)
