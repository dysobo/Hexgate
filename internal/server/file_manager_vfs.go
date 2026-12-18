package server

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/httpx"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

type managedCloudDriver struct {
	Driver   *dualdriver.DualDriver
	CacheKey string
	Name     string
	Type     string
}

func (m *managedCloudDriver) Is115() bool {
	return m != nil && ((m.Driver != nil && m.Driver.Kind() == vfs.Kind115) || strings.EqualFold(strings.TrimSpace(m.Type), string(vfs.Kind115)))
}

func isLocalManagedSource(source string) bool {
	return strings.EqualFold(strings.TrimSpace(source), "local")
}

func isValidManagedSource(source string) bool {
	s := strings.ToLower(strings.TrimSpace(source))
	if s == "" {
		return false
	}
	if s == "local" || s == "115" || s == "cloud" || s == "webdav" || s == "openlist" {
		return true
	}
	return strings.HasPrefix(s, "storage:") || strings.HasPrefix(s, "plugin:")
}

func managedCloudStorages(cfg *gcfg.Config) []gin.H {
	if cfg == nil {
		return nil
	}
	items := make([]gin.H, 0)
	for _, acc := range managed115Accounts(cfg) {
		items = append(items, gin.H{
			"id":           acc.ID,
			"name":         acc.Name,
			"driver_name":  acc.Name,
			"type":         string(vfs.Kind115),
			"role":         acc.Role,
			"uid":          acc.UID,
			"cookie_count": acc.CookieCount,
			"aliases":      acc.Aliases,
		})
	}
	for _, inst := range cfg.ActivePluginInstances() {
		if strings.EqualFold(gcfg.NormalizePluginStorageType(inst.Type), string(vfs.Kind115)) {
			continue
		}
		name := strings.TrimSpace(inst.Name)
		items = append(items, gin.H{
			"id":          "storage:" + name,
			"name":        name,
			"driver_name": name,
			"type":        gcfg.NormalizePluginStorageType(inst.Type),
			"base_url":    inst.BaseURL,
			"stream_mode": inst.StreamMode,
		})
	}
	return items
}

func resolveManagedCloudDriver(requestedName string) (*managedCloudDriver, error) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		return nil, err
	}
	return resolveManagedCloudDriverWithConfig(cfg, requestedName)
}

func resolveManagedCloudDriverWithConfig(cfg *gcfg.Config, requestedName string) (*managedCloudDriver, error) {
	raw := strings.TrimSpace(requestedName)
	if raw != "" && !strings.HasPrefix(raw, "storage:") && !strings.HasPrefix(raw, "plugin:") {
		if cfg != nil {
			if inst := cfg.FindPluginInstance(raw); inst == nil || gcfg.NormalizePluginStorageType(inst.Type) == string(vfs.Kind115) {
				if acc := findManaged115Account(cfg, raw); acc != nil {
					dd, err := dualdriver.NewCookie115DualDriver(acc.Name, acc.Entry.Cookie, cfg.Cookies.QPS, "")
					if err != nil {
						return nil, err
					}
					if err := dd.LoginCheck(); err != nil {
						return nil, fmt.Errorf("115 Cookie 登录失败 [%s]: %w", acc.Name, err)
					}
					return &managedCloudDriver{
						Driver:   dd,
						CacheKey: acc.ID,
						Name:     acc.Name,
						Type:     string(vfs.Kind115),
					}, nil
				}
			}
		}
	}
	res, err := dualdriver.ResolveConfiguredDriver(cfg, requestedName, dualdriver.ResolveOptions{
		AllowDefault: true,
	})
	if err != nil {
		return nil, err
	}
	return &managedCloudDriver{
		Driver:   res.Driver,
		CacheKey: res.CacheKey,
		Name:     res.Name,
		Type:     string(res.Driver.Kind()),
	}, nil
}

func getManagedFileByPathFresh(ctx context.Context, dd *dualdriver.DualDriver, path string) (*vfs.File, error) {
	if dd == nil {
		return nil, fmt.Errorf("存储驱动不可用")
	}
	return dd.GetFileByPathFresh(ctx, path)
}

func resolveManagedCloudFolder(ctx context.Context, dd *dualdriver.DualDriver, path string) (*vfs.File, error) {
	path = clean115ManagedPath(path)
	if path == "" {
		return &vfs.File{ID: "0", IsDirFlag: 1, Name: "/"}, nil
	}
	target := "/" + path
	file, err := getManagedFileByPathFresh(ctx, dd, target)
	if err != nil {
		return nil, fmt.Errorf("目录不存在: %w", err)
	}
	if !file.IsDir() {
		return nil, fmt.Errorf("当前路径不是目录")
	}
	return file, nil
}

func resolveManagedCloudFolderForList(ctx context.Context, dd *dualdriver.DualDriver, cacheKey, path string, refresh bool) (*vfs.File, error) {
	path = clean115ManagedPath(path)
	if path == "" {
		return &vfs.File{ID: "0", IsDirFlag: 1, Name: "/"}, nil
	}
	if !refresh && store != nil && store.DB != nil && store.RemoteFiles != nil {
		if dir, err := store.RemoteFiles.GetDir(store.DB, cacheKey, path); err == nil && dir.FolderID != "" {
			return &vfs.File{ID: dir.FolderID, IsDirFlag: 1, Name: filepath.Base(path)}, nil
		}
		if file, err := store.RemoteFiles.GetByPath(store.DB, cacheKey, path); err == nil && file.FileID != "" && file.IsDir {
			return &vfs.File{ID: file.FileID, IsDirFlag: 1, Name: file.Name}, nil
		}
	}
	return resolveManagedCloudFolder(ctx, dd, path)
}

func safeLocalChildPath(baseDir, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("非法的本地文件名: %q", name)
	}
	return safeLocalSubPath(baseDir, name)
}

func safeLocalSubPath(baseDir, relPath string) (string, error) {
	absBase, err := filepath.Abs(filepath.Clean(baseDir))
	if err != nil {
		return "", err
	}
	cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimSpace(relPath)))
	if cleanRel == "" || cleanRel == "." || cleanRel == ".." || filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("拒绝越界本地路径: %q", relPath)
	}
	target := filepath.Join(absBase, cleanRel)
	rel, err := filepath.Rel(absBase, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("拒绝越界本地路径: %q", relPath)
	}
	return target, nil
}

func managedTargetRefs(req fileOperationRequest, is115 bool) []string {
	if len(req.IDs) > 0 {
		return req.IDs
	}
	if !is115 && len(req.Paths) > 0 {
		refs := make([]string, 0, len(req.Paths))
		for _, p := range req.Paths {
			if cleaned := clean115ManagedPath(p); cleaned != "" {
				refs = append(refs, "/"+cleaned)
			}
		}
		return refs
	}
	return nil
}

func managedCloudSourceItems(ctx context.Context, dd *dualdriver.DualDriver, req fileOperationRequest) ([]rapidTransferSourceItem, error) {
	if len(req.SourceItems) > 0 {
		return req.SourceItems, nil
	}
	refs := req.SourceIDs
	if len(refs) == 0 && len(req.Paths) > 0 {
		refs = make([]string, 0, len(req.Paths))
		for _, p := range req.Paths {
			if cleaned := clean115ManagedPath(p); cleaned != "" {
				refs = append(refs, "/"+cleaned)
			}
		}
	}
	items := make([]rapidTransferSourceItem, 0, len(refs))
	for _, id := range refs {
		file, err := dd.GetFileInfo(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("读取源文件失败: %w", err)
		}
		items = append(items, rapidTransferSourceItem{ID: file.ID, Name: file.Name, Path: file.Path, IsDir: file.IsDir()})
	}
	return items, nil
}

func copyVFSToLocal(ctx context.Context, remote *managedCloudDriver, req fileOperationRequest) (bridgeCopyResult, error) {
	var result bridgeCopyResult
	if len(req.SourceIDs) == 0 && len(req.SourceItems) == 0 && len(req.Paths) == 0 {
		return result, fmt.Errorf("未选择源文件")
	}
	service, err := newLocalFileService()
	if err != nil {
		return result, err
	}
	targetDir, err := service.ResolveDir(firstFileManagerNonEmpty(req.TargetRoot, req.Root), req.Destination)
	if err != nil {
		return result, err
	}
	items, err := managedCloudSourceItems(ctx, remote.Driver, req)
	if err != nil {
		return result, err
	}
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if item.IsDir {
			count, err := downloadVFSFolder(ctx, remote, item, targetDir)
			if err != nil {
				result.Failed++
				result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", item.Name, err))
			} else {
				result.Downloaded += count
			}
			continue
		}
		fileRef := firstFileManagerNonEmpty(item.ID, "/"+clean115ManagedPath(item.Path))
		localDest, pathErr := safeLocalChildPath(targetDir, item.Name)
		if pathErr != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", item.Name, pathErr))
			continue
		}
		if err := downloadVFSFile(ctx, remote, fileRef, localDest); err != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", item.Name, err))
			continue
		}
		result.Downloaded++
	}
	if result.Downloaded == 0 && result.Failed > 0 {
		return result, fmt.Errorf("下载失败")
	}
	return result, nil
}

func downloadVFSFolder(ctx context.Context, remote *managedCloudDriver, item rapidTransferSourceItem, targetDir string) (int, error) {
	dirRef := firstFileManagerNonEmpty(item.ID, "/"+clean115ManagedPath(item.Path))
	folderRoot, err := safeLocalChildPath(targetDir, item.Name)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(folderRoot, 0o755); err != nil {
		return 0, err
	}
	entries, err := remote.Driver.ExportDirTreeEntries(ctx, dirRef, clean115ManagedPath(item.Path), 5*time.Minute)
	if err != nil {
		return 0, fmt.Errorf("读取源目录失败: %w", err)
	}
	basePrefix := clean115ManagedPath(item.Path)
	downloaded := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return downloaded, err
		}
		entryPath := clean115ManagedPath(entry.Path)
		if basePrefix != "" && entryPath == basePrefix {
			continue
		}
		rel := entry.Name
		if basePrefix != "" {
			trimmed := strings.TrimPrefix(entryPath, basePrefix)
			trimmed = strings.TrimPrefix(trimmed, "/")
			if trimmed != "" {
				rel = trimmed
			}
		}
		localPath, pathErr := safeLocalSubPath(folderRoot, rel)
		if pathErr != nil {
			return downloaded, pathErr
		}
		if entry.IsDir() {
			if err := os.MkdirAll(localPath, 0o755); err != nil {
				return downloaded, err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
			return downloaded, err
		}
		if err := downloadVFSFile(ctx, remote, entry.ID, localPath); err != nil {
			return downloaded, err
		}
		downloaded++
	}
	return downloaded, nil
}

var (
	insecureStreamingClientOnce sync.Once
	insecureStreamingClient     *http.Client
)

func getInsecureStreamingClient() *http.Client {
	insecureStreamingClientOnce.Do(func() {
		insecureStreamingClient = &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			},
			Timeout: 0,
		}
	})
	return insecureStreamingClient
}

func streamingClientForDriver(dd *dualdriver.DualDriver) *http.Client {
	if dd != nil {
		if provider, ok := dd.VFS().(vfs.CDNClientProvider); ok {
			if c := provider.CDNClient(); c != nil {
				// 复用共享的 InsecureSkipVerify streaming transport，避免逐文件分配泄漏连接。
				if tr, ok := c.Transport.(*http.Transport); ok && tr != nil && tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
					return getInsecureStreamingClient()
				}
			}
		}
	}
	return httpx.Streaming()
}

func downloadVFSFile(ctx context.Context, remote *managedCloudDriver, ref, targetPath string) error {
	var info *vfs.DownloadInfo
	var err error
	if remote.Is115() {
		file, getErr := remote.Driver.GetFileInfo(ctx, ref)
		if getErr != nil {
			return getErr
		}
		if file.PickCode == "" {
			return fmt.Errorf("源文件缺少 PickCode")
		}
		info, err = remote.Driver.DownloadInfo(vfs.WithBackgroundPriority(ctx), file.PickCode)
	} else {
		info, err = remote.Driver.DownloadInfo(ctx, ref)
	}
	if err != nil {
		return err
	}
	if info == nil || info.URL == "" {
		return fmt.Errorf("下载地址为空")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL, nil)
	if err != nil {
		return err
	}
	for k, vals := range info.Header {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	resp, err := streamingClientForDriver(remote.Driver).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("下载返回状态码 %d", resp.StatusCode)
	}
	if _, statErr := os.Stat(targetPath); statErr == nil {
		return fmt.Errorf("目标文件已存在: %s", filepath.Base(targetPath))
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(targetPath), ".hexgate-dl-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := io.Copy(tmpFile, resp.Body); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		cleanup()
		return err
	}
	return os.Rename(tmpPath, targetPath)
}

func copyLocalToVFS(ctx context.Context, remote *managedCloudDriver, req fileOperationRequest) (bridgeCopyResult, error) {
	var result bridgeCopyResult
	if len(req.Paths) == 0 {
		return result, fmt.Errorf("未选择源文件")
	}
	service, err := newLocalFileService()
	if err != nil {
		return result, err
	}
	basePath := clean115ManagedPath(req.Destination)
	baseDir, err := resolveManagedCloudFolder(ctx, remote.Driver, basePath)
	if err != nil {
		return result, err
	}
	dirs := map[string]*vfs.File{basePath: baseDir}
	for _, sourcePath := range req.Paths {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		localPath, err := service.ResolveItemPath(firstFileManagerNonEmpty(req.SourceRoot, req.Root), sourcePath)
		if err != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", sourcePath, err))
			continue
		}
		info, err := os.Lstat(localPath)
		if err != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", sourcePath, err))
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: 不支持上传软链接", sourcePath))
			continue
		}
		if info.IsDir() {
			if err := uploadLocalFolderToVFS(ctx, remote.Driver, localPath, info.Name(), basePath, dirs, &result); err != nil {
				result.Failed++
				result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", sourcePath, err))
			}
			continue
		}
		if err := uploadLocalFileToVFS(ctx, remote.Driver, localPath, basePath, dirs, &result); err != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", sourcePath, err))
		}
	}
	if result.Uploaded+result.Existed == 0 && result.Failed > 0 {
		return result, fmt.Errorf("上传失败")
	}
	return result, nil
}

func uploadLocalFolderToVFS(ctx context.Context, dd *dualdriver.DualDriver, localRoot, rootName, basePath string, dirs map[string]*vfs.File, result *bridgeCopyResult) error {
	rootRemotePath := clean115ManagedPath(strings.Trim(basePath+"/"+rootName, "/"))
	if _, err := ensureManagedCloudDir(ctx, dd, rootRemotePath, dirs); err != nil {
		return err
	}
	return filepath.WalkDir(localRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == localRoot {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("不支持上传软链接: %s", path)
		}
		rel, err := filepath.Rel(localRoot, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			_, err = ensureManagedCloudDir(ctx, dd, clean115ManagedPath(strings.Trim(rootRemotePath+"/"+filepath.ToSlash(rel), "/")), dirs)
			return err
		}
		remoteDir := rootRemotePath
		if parent := filepath.ToSlash(filepath.Dir(rel)); parent != "." {
			remoteDir = clean115ManagedPath(strings.Trim(rootRemotePath+"/"+parent, "/"))
		}
		if err := uploadLocalFileToVFS(ctx, dd, path, remoteDir, dirs, result); err != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", filepath.ToSlash(rel), err))
		}
		return nil
	})
}

func uploadLocalFileToVFS(ctx context.Context, dd *dualdriver.DualDriver, localPath, targetPath string, dirs map[string]*vfs.File, result *bridgeCopyResult) error {
	targetDir, err := ensureManagedCloudDir(ctx, dd, targetPath, dirs)
	if err != nil {
		return err
	}
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := dd.UploadReader(ctx, targetDir.ID, filepath.Base(localPath), info.Size(), f); err != nil {
		return err
	}
	result.Uploaded++
	result.Normal++
	return nil
}

func copyCloudToCloud(ctx context.Context, source, target *managedCloudDriver, req fileOperationRequest) (bridgeCopyResult, error) {
	var result bridgeCopyResult
	items, err := managedCloudSourceItems(ctx, source.Driver, req)
	if err != nil {
		return result, err
	}
	if len(items) == 0 {
		return result, fmt.Errorf("未选择源文件")
	}
	basePath := clean115ManagedPath(req.Destination)
	baseDir, err := resolveManagedCloudFolder(ctx, target.Driver, basePath)
	if err != nil {
		return result, err
	}
	targetDirs := map[string]*vfs.File{basePath: baseDir}

	relayFile := func(ref, name, dstDirPath string) error {
		tmpDir, err := os.MkdirTemp("", "hexgate-relay-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmpDir)
		tmpPath := filepath.Join(tmpDir, filepath.Base(name))

		if err := downloadVFSFile(ctx, source, ref, tmpPath); err != nil {
			return err
		}
		if target.Is115() {
			targetDir, err := ensureManagedCloudDir(ctx, target.Driver, dstDirPath, targetDirs)
			if err != nil {
				return err
			}
			res, ok, err := target.Driver.TryRapidUpload(ctx, targetDir.ID, tmpPath)
			if err != nil {
				return err
			}
			if ok {
				result.Uploaded++
				if res != nil && res.IsRapid {
					result.Rapid++
				} else {
					result.Normal++
				}
				return nil
			}
			if _, err := target.Driver.UploadFile(ctx, targetDir.ID, tmpPath); err != nil {
				return err
			}
			result.Uploaded++
			result.Normal++
			return nil
		}

		dstDir, err := ensureManagedCloudDir(ctx, target.Driver, dstDirPath, targetDirs)
		if err != nil {
			return err
		}
		f, err := os.Open(tmpPath)
		if err != nil {
			return err
		}
		defer f.Close()
		stat, err := f.Stat()
		if err != nil {
			return err
		}
		if err := target.Driver.UploadReader(ctx, dstDir.ID, name, stat.Size(), f); err != nil {
			return err
		}
		result.Uploaded++
		result.Normal++
		return nil
	}

	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		itemRef := firstFileManagerNonEmpty(item.ID, "/"+clean115ManagedPath(item.Path))
		if !item.IsDir {
			if err := relayFile(itemRef, item.Name, basePath); err != nil {
				result.Failed++
				result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", item.Name, err))
			}
			continue
		}
		rootRemote := clean115ManagedPath(strings.Trim(basePath+"/"+item.Name, "/"))
		if _, err := ensureManagedCloudDir(ctx, target.Driver, rootRemote, targetDirs); err != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", item.Name, err))
			continue
		}
		entries, err := source.Driver.ExportDirTreeEntries(ctx, itemRef, clean115ManagedPath(item.Path), 5*time.Minute)
		if err != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", item.Name, err))
			continue
		}
		basePrefix := clean115ManagedPath(item.Path)
		for _, entry := range entries {
			entryPath := clean115ManagedPath(entry.Path)
			rel := entry.Name
			if basePrefix != "" {
				trimmed := strings.TrimPrefix(strings.TrimPrefix(entryPath, basePrefix), "/")
				if trimmed != "" {
					rel = trimmed
				}
			}
			if entry.IsDir() {
				_, _ = ensureManagedCloudDir(ctx, target.Driver, clean115ManagedPath(strings.Trim(rootRemote+"/"+rel, "/")), targetDirs)
				continue
			}
			dstDir := rootRemote
			if parent := filepath.ToSlash(filepath.Dir(rel)); parent != "." {
				dstDir = clean115ManagedPath(strings.Trim(rootRemote+"/"+parent, "/"))
			}
			if err := relayFile(entry.ID, entry.Name, dstDir); err != nil {
				result.Failed++
				result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", rel, err))
			}
		}
	}

	if result.Uploaded+result.Existed == 0 && result.Failed > 0 {
		return result, fmt.Errorf("跨云端复制失败")
	}
	return result, nil
}

func ensureManagedCloudDir(ctx context.Context, dd *dualdriver.DualDriver, targetPath string, dirs map[string]*vfs.File) (*vfs.File, error) {
	clean := clean115ManagedPath(targetPath)
	if existing, ok := dirs[clean]; ok && existing != nil {
		return existing, nil
	}
	if clean == "" {
		root := &vfs.File{ID: "0", IsDirFlag: 1, Name: "/"}
		dirs[""] = root
		return root, nil
	}
	parent := dirs[""]
	if parent == nil {
		parent = &vfs.File{ID: "0", IsDirFlag: 1, Name: "/"}
		dirs[""] = parent
	}
	acc := ""
	for _, part := range strings.Split(clean, "/") {
		if part == "" {
			continue
		}
		if acc == "" {
			acc = part
		} else {
			acc = acc + "/" + part
		}
		if cached, ok := dirs[acc]; ok && cached != nil {
			parent = cached
			continue
		}
		lookup := "/" + acc
		if found, err := getManagedFileByPathFresh(ctx, dd, lookup); err == nil && found != nil && found.IsDir() {
			dirs[acc] = found
			parent = found
			continue
		}
		created, err := dd.MakeDir(ctx, parent.ID, part)
		if err != nil {
			return nil, fmt.Errorf("创建目标目录 %s 失败: %w", acc, err)
		}
		dirs[acc] = created
		parent = created
	}
	return parent, nil
}
