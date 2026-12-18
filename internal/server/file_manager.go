package server

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/filemanager"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/httpx"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type managedFile struct {
	ID         string `json:"id,omitempty"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	ParentID   string `json:"parent_id,omitempty"`
	IsDir      bool   `json:"is_dir"`
	Size       int64  `json:"size"`
	ModifiedAt int64  `json:"modified_at"`
	PickCode   string `json:"pick_code,omitempty"`
	SHA1       string `json:"sha1,omitempty"`
}

type fileOperationRequest struct {
	Source           string                    `json:"source"`
	Target           string                    `json:"target"`
	Root             string                    `json:"root"`
	SourceRoot       string                    `json:"source_root"`
	TargetRoot       string                    `json:"target_root"`
	DriverName       string                    `json:"driver_name"`
	Path             string                    `json:"path"`
	Paths            []string                  `json:"paths"`
	IDs              []string                  `json:"ids"`
	Name             string                    `json:"name"`
	Destination      string                    `json:"destination"`
	SourceDriverName string                    `json:"source_driver_name"`
	TargetDriverName string                    `json:"target_driver_name"`
	SourceIDs        []string                  `json:"source_ids"`
	SourcePath       string                    `json:"source_path"`
	SourceItems      []rapidTransferSourceItem `json:"source_items"`
	TaskIndex        int                       `json:"task_index"`
}

type rapidTransferSourceItem struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
}

type rapidTransferSourceFile struct {
	File          vfs.File
	RelativeDir   string
	DirectoryOnly bool
}

type rapidTransferTaskStatus struct {
	Running     bool       `json:"running"`
	SourceName  string     `json:"source_name,omitempty"`
	TargetName  string     `json:"target_name,omitempty"`
	Total       int        `json:"total"`
	Processed   int        `json:"processed"`
	Transferred int        `json:"transferred"`
	Existed     int        `json:"existed"`
	Failed      int        `json:"failed"`
	Message     string     `json:"message,omitempty"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
}

type crossAccountCopyResult struct {
	File    *vfs.File
	Existed bool
	Method  string
}

type bridgeCopyResult struct {
	Downloaded int      `json:"downloaded,omitempty"`
	Uploaded   int      `json:"uploaded,omitempty"`
	Rapid      int      `json:"rapid,omitempty"`
	Normal     int      `json:"normal,omitempty"`
	Existed    int      `json:"existed,omitempty"`
	Failed     int      `json:"failed,omitempty"`
	Failures   []string `json:"failures"`
}

var rapidTransferTask = struct {
	sync.Mutex
	cancel context.CancelFunc
	status rapidTransferTaskStatus
}{}

type managed115Account struct {
	ID          string
	Name        string
	Role        string
	UID         string
	CookieCount int
	Aliases     []string
	Entry       gcfg.CookieEntry
}

func getFileManagerRoots(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	localRoots := make([]gin.H, 0, len(cfg.FileManager.LocalRoots))
	for _, root := range cfg.FileManager.LocalRoots {
		localRoots = append(localRoots, gin.H{"name": root.Name})
	}
	accounts := make([]gin.H, 0)
	for _, account := range managed115Accounts(cfg) {
		accounts = append(accounts, gin.H{
			"id":           account.ID,
			"name":         account.Name,
			"role":         account.Role,
			"uid":          account.UID,
			"cookie_count": account.CookieCount,
			"aliases":      account.Aliases,
		})
	}
	c.JSON(http.StatusOK, gin.H{
		"local_roots":    localRoots,
		"accounts_115":   accounts,
		"cloud_storages": managedCloudStorages(cfg),
	})
}

func listManagedFiles(c *gin.Context) {
	source := c.Param("source")
	switch {
	case isLocalManagedSource(source):
		listLocalManagedFiles(c)
	case isValidManagedSource(source):
		list115ManagedFiles(c)
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "未知的文件来源"})
	}
}

func listLocalManagedFiles(c *gin.Context) {
	service, err := newLocalFileService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	entries, err := service.List(c.Query("root"), c.Query("path"), c.Query("query"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	files := make([]managedFile, 0, len(entries))
	for _, entry := range entries {
		files = append(files, managedFile{
			Name: entry.Name, Path: entry.Path, IsDir: entry.IsDir,
			Size: entry.Size, ModifiedAt: entry.ModifiedAt,
		})
	}
	c.JSON(http.StatusOK, gin.H{"files": files})
}

func list115ManagedFiles(c *gin.Context) {
	remote, err := resolveManagedCloudDriver(c.Query("driver_name"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	currentPath := clean115ManagedPath(c.Query("path"))
	query := strings.TrimSpace(c.Query("query"))
	refresh := c.Query("refresh") == "1" || strings.EqualFold(c.Query("refresh"), "true")
	if !refresh {
		if files, updatedAt, ok := loadManaged115FileCache(remote.CacheKey, currentPath, query); ok {
			c.JSON(http.StatusOK, gin.H{"files": files, "cached": true, "updated_at": updatedAt, "storage_type": remote.Type})
			return
		}
	}

	current, err := resolveManagedCloudFolderForList(c.Request.Context(), remote.Driver, remote.CacheKey, currentPath, refresh)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	entries, err := remote.Driver.ListFiles(c.Request.Context(), current.ID)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	allFiles := make([]managedFile, 0, len(entries))
	for _, entry := range entries {
		path := entry.Name
		if currentPath != "" {
			path = currentPath + "/" + entry.Name
		}
		allFiles = append(allFiles, managedFile{
			ID: entry.ID, Name: entry.Name, Path: path, ParentID: current.ID,
			IsDir: entry.IsDir(), Size: entry.Size, ModifiedAt: entry.ModTime,
			PickCode: entry.PickCode, SHA1: entry.Sha1,
		})
	}
	sortManagedFiles(allFiles)
	saveManaged115FileCache(remote.CacheKey, currentPath, current.ID, allFiles)
	files := filterManagedFiles(allFiles, query)
	c.JSON(http.StatusOK, gin.H{"files": files, "current_id": current.ID, "cached": false, "storage_type": remote.Type})
}

func loadManaged115FileCache(driverName, path, query string) ([]managedFile, any, bool) {
	if store == nil || store.DB == nil || store.RemoteFiles == nil {
		return nil, nil, false
	}
	dir, err := store.RemoteFiles.GetDir(store.DB, driverName, path)
	if err != nil {
		return nil, nil, false
	}
	entries, err := store.RemoteFiles.ListChildren(store.DB, driverName, path)
	if err != nil {
		return nil, nil, false
	}
	files := make([]managedFile, 0, len(entries))
	for _, entry := range entries {
		files = append(files, managedFile{
			ID: entry.FileID, Name: entry.Name, Path: entry.Path, ParentID: entry.ParentID,
			IsDir: entry.IsDir, Size: entry.Size, ModifiedAt: entry.ModifiedAt,
			PickCode: entry.PickCode, SHA1: entry.SHA1,
		})
	}
	return filterManagedFiles(files, query), dir.UpdatedAt, true
}

func saveManaged115FileCache(driverName, path, folderID string, files []managedFile) {
	if store == nil || store.DB == nil || store.RemoteFiles == nil {
		return
	}
	entries := make([]database.RemoteFileCache, 0, len(files))
	for _, file := range files {
		entries = append(entries, database.RemoteFileCache{
			DriverName: driverName, ParentPath: path, Path: file.Path,
			FileID: file.ID, ParentID: file.ParentID, Name: file.Name, IsDir: file.IsDir,
			Size: file.Size, ModifiedAt: file.ModifiedAt, PickCode: file.PickCode, SHA1: file.SHA1,
		})
	}
	if err := store.RemoteFiles.ReplaceChildren(store.DB, database.RemoteFileDirCache{
		DriverName: driverName, Path: path, FolderID: folderID,
	}, entries); err != nil {
		hexlog.New("warn", "file", "file.cache_save_failed").
			Narrative("写入 115 目录「%s」的文件列表缓存失败", firstNonEmpty(path, "/")).
			Group("缓存", hexlog.F("驱动", firstNonEmpty(driverName, "默认")), hexlog.Mono("路径", firstNonEmpty(path, "/"))).
			Error(err).
			Emit(store)
	}
}

func filterManagedFiles(files []managedFile, query string) []managedFile {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return files
	}
	filtered := make([]managedFile, 0)
	for _, file := range files {
		if strings.Contains(strings.ToLower(file.Name), query) {
			filtered = append(filtered, file)
		}
	}
	return filtered
}

func sortManagedFiles(files []managedFile) {
	sort.Slice(files, func(i, j int) bool {
		if files[i].IsDir != files[j].IsDir {
			return files[i].IsDir
		}
		return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name)
	})
}

func makeManagedDir(c *gin.Context) {
	var req fileOperationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	source, ok := managedFileSource(c)
	if !ok {
		return
	}
	if source == "local" {
		service, err := newLocalFileService()
		if err == nil {
			err = service.MakeDir(req.Root, req.Path, req.Name)
		}
		respondFileOperation(c, fileOpLog{
			Action:  "新建目录",
			Storage: "本地",
			Path:    firstNonEmpty(req.Path, "/"),
			Name:    req.Name,
		}, err)
		return
	}
	remote, err := resolveManagedCloudDriver(req.DriverName)
	if err == nil {
		var folder *vfs.File
		folder, err = resolveManagedCloudFolder(c.Request.Context(), remote.Driver, req.Path)
		if err == nil {
			_, err = remote.Driver.MakeDir(c.Request.Context(), folder.ID, req.Name)
		}
		if err == nil {
			invalidateManagedCloudCache(remote)
		}
	}
	respondFileOperation(c, fileOpLog{
		Action:  "新建目录",
		Storage: firstNonEmpty(req.DriverName, source),
		Path:    firstNonEmpty(req.Path, "/"),
		Name:    req.Name,
	}, err)
}

func renameManagedFile(c *gin.Context) {
	var req fileOperationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	source, ok := managedFileSource(c)
	if !ok {
		return
	}
	if source == "local" {
		service, err := newLocalFileService()
		if err == nil {
			err = service.Rename(req.Root, req.Path, req.Name)
		}
		respondFileOperation(c, fileOpLog{
			Action:  "重命名",
			Storage: "本地",
			Path:    firstNonEmpty(req.Path, "/"),
			Name:    req.Name,
		}, err)
		return
	}
	remote, err := resolveManagedCloudDriver(req.DriverName)
	if err == nil {
		id := firstID(req)
		if id == "" && !remote.Is115() && clean115ManagedPath(req.Path) != "" {
			id = "/" + clean115ManagedPath(req.Path)
		}
		if id == "" {
			err = fmt.Errorf("未选择文件")
		} else {
			err = remote.Driver.Rename(c.Request.Context(), id, req.Name)
		}
		if err == nil {
			invalidateManagedCloudCache(remote)
		}
	}
	respondFileOperation(c, fileOpLog{
		Action:  "重命名",
		Storage: firstNonEmpty(req.DriverName, source),
		Path:    firstNonEmpty(req.Path, firstID(req)),
		Name:    req.Name,
	}, err)
}

func deleteManagedFiles(c *gin.Context) {
	var req fileOperationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	source, ok := managedFileSource(c)
	if !ok {
		return
	}
	if source == "local" {
		service, err := newLocalFileService()
		if err == nil {
			err = service.Delete(req.Root, req.Paths)
		}
		respondFileOperation(c, fileOpLog{
			Action:  "删除",
			Storage: "本地",
			Count:   len(req.Paths),
		}, err)
		return
	}
	remote, err := resolveManagedCloudDriver(req.DriverName)
	deletedCount := len(req.Paths)
	if deletedCount == 0 {
		deletedCount = len(req.IDs)
	}
	if err == nil {
		refs := managedTargetRefs(req, remote.Is115())
		deletedCount = len(refs)
		if len(refs) == 0 {
			err = fmt.Errorf("未选择文件")
		} else {
			err = remote.Driver.Delete(c.Request.Context(), refs...)
		}
		if err == nil {
			invalidateManagedCloudCache(remote)
		}
	}
	respondFileOperation(c, fileOpLog{
		Action:  "删除",
		Storage: firstNonEmpty(req.DriverName, source),
		Count:   deletedCount,
	}, err)
}

func invalidateManagedCloudCache(remote *managedCloudDriver) {
	if remote == nil || store == nil || store.DB == nil {
		return
	}
	cacheKey := strings.TrimSpace(remote.CacheKey)
	if cacheKey == "" {
		cacheKey = strings.TrimSpace(remote.Name)
	}
	if cacheKey == "" {
		return
	}
	_ = store.DB.Where("driver_name = ?", cacheKey).Delete(&database.RemoteFileDirCache{}).Error
	_ = store.DB.Where("driver_name = ?", cacheKey).Delete(&database.RemoteFileCache{}).Error
}

func moveManagedFiles(c *gin.Context) {
	transferManagedFilesWithMode(c, true, "移动")
}

func copyManagedFiles(c *gin.Context) {
	transferManagedFilesWithMode(c, false, "复制")
}

func transferManagedFilesWithMode(c *gin.Context, move bool, action string) {
	var req fileOperationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	source, ok := managedFileSource(c)
	if !ok {
		return
	}
	if source == "local" {
		service, err := newLocalFileService()
		if err == nil && move {
			err = service.Move(req.Root, req.Paths, req.Destination)
		} else if err == nil {
			err = service.Copy(req.Root, req.Paths, req.Destination)
		}
		respondFileOperation(c, fileOpLog{
			Action:      action,
			Storage:     "本地",
			Count:       len(req.Paths),
			Destination: firstNonEmpty(req.Destination, "/"),
		}, err)
		return
	}
	remote, err := resolveManagedCloudDriver(req.DriverName)
	refs := []string(nil)
	if err == nil {
		refs = managedTargetRefs(req, remote.Is115())
		if len(refs) == 0 {
			err = fmt.Errorf("未选择文件")
		}
	}
	if err == nil {
		var folder *vfs.File
		folder, err = resolveManagedCloudFolder(c.Request.Context(), remote.Driver, req.Destination)
		if err == nil && move {
			err = remote.Driver.Move(c.Request.Context(), folder.ID, refs...)
		} else if err == nil {
			err = remote.Driver.Copy(c.Request.Context(), folder.ID, refs...)
		}
		if err == nil {
			invalidateManagedCloudCache(remote)
		}
	}
	respondFileOperation(c, fileOpLog{
		Action:      action,
		Storage:     firstNonEmpty(req.DriverName, source),
		Count:       len(refs),
		Destination: firstNonEmpty(req.Destination, "/"),
	}, err)
}

func bridgeCopyManagedFiles(c *gin.Context) {
	var req fileOperationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	req.Source = strings.TrimSpace(req.Source)
	req.Target = strings.TrimSpace(req.Target)
	if !isValidManagedSource(req.Source) || !isValidManagedSource(req.Target) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未知的文件来源"})
		return
	}
	if isLocalManagedSource(req.Source) && isLocalManagedSource(req.Target) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "本地同来源复制请直接粘贴"})
		return
	}

	var result bridgeCopyResult
	var err error
	srcLocal := isLocalManagedSource(req.Source)
	dstLocal := isLocalManagedSource(req.Target)
	switch {
	case !srcLocal && dstLocal:
		remote, resolveErr := resolveManagedCloudDriver(firstFileManagerNonEmpty(req.SourceDriverName, req.DriverName))
		if resolveErr != nil {
			err = resolveErr
		} else if remote.Is115() {
			result, err = copy115ToLocal(c.Request.Context(), req)
		} else {
			result, err = copyVFSToLocal(c.Request.Context(), remote, req)
		}
	case srcLocal && !dstLocal:
		remote, resolveErr := resolveManagedCloudDriver(firstFileManagerNonEmpty(req.TargetDriverName, req.DriverName))
		if resolveErr != nil {
			err = resolveErr
		} else if remote.Is115() {
			result, err = copyLocalTo115(c.Request.Context(), req)
		} else {
			result, err = copyLocalToVFS(c.Request.Context(), remote, req)
		}
	default:
		srcRemote, srcErr := resolveManagedCloudDriver(firstFileManagerNonEmpty(req.SourceDriverName, req.DriverName))
		dstRemote, dstErr := resolveManagedCloudDriver(firstFileManagerNonEmpty(req.TargetDriverName, req.DriverName))
		switch {
		case srcErr != nil:
			err = srcErr
		case dstErr != nil:
			err = dstErr
		case srcRemote.CacheKey == dstRemote.CacheKey:
			err = fmt.Errorf("同一存储内复制请直接粘贴")
		default:
			result, err = copyCloudToCloud(c.Request.Context(), srcRemote, dstRemote, req)
		}
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "failures": result.Failures})
		return
	}
	if store != nil {
		hexlog.New("info", "file", "file.cross_copy").
			Narrative("跨来源复制完成（%s ➔ %s）：成功 %d 项、已存在 %d 项、失败 %d 项", req.Source, req.Target, result.Downloaded+result.Uploaded, result.Existed, result.Failed).
			FlowLabeled("复制方向", req.Source, req.Target).
			Metric("成功", fmt.Sprintf("%d", result.Downloaded+result.Uploaded), "good").
			Metric("已存在", fmt.Sprintf("%d", result.Existed)).
			Metric("失败", fmt.Sprintf("%d", result.Failed)).
			Emit(store)
	}
	message := "跨来源复制完成"
	if result.Failed > 0 {
		message = fmt.Sprintf("跨来源复制完成，失败 %d 个", result.Failed)
	}
	c.JSON(http.StatusOK, gin.H{
		"message":    message,
		"downloaded": result.Downloaded,
		"uploaded":   result.Uploaded,
		"rapid":      result.Rapid,
		"normal":     result.Normal,
		"existed":    result.Existed,
		"failed":     result.Failed,
		"failures":   result.Failures,
	})
}

func organizeManagedFiles(c *gin.Context) {
	var req fileOperationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	if orgService == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "识别整理服务未初始化"})
		return
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if req.TaskIndex < 0 || req.TaskIndex >= len(cfg.Organizer.Tasks) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的整理任务"})
		return
	}
	task := cfg.Organizer.Tasks[req.TaskIndex]
	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = strings.TrimSpace(req.Target)
	}
	if !isValidManagedSource(source) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未知的文件来源"})
		return
	}
	if source == "local" && task.TaskType != "local" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请选择本地整理任务"})
		return
	}
	if source != "local" && task.TaskType == "local" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请选择云端整理任务"})
		return
	}
	files, err := manualOrganizerFiles(c.Request.Context(), source, req, task)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	selectedDriverName := ""
	if source != "local" {
		selectedDriverName = firstFileManagerNonEmpty(req.SourceDriverName, req.DriverName)
	}
	result, err := orgService.RunManualTaskWithDriverBlocking(c.Request.Context(), req.TaskIndex, files, selectedDriverName)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	hexlog.New("info", "organizer", "file.manual_organize").
		Narrative("已在文件管理中对选定的 %d 个项目完成手动识别整理（任务：%s）", len(files), task.Name).
		Metric("选择项", fmt.Sprintf("%d 项", len(files))).
		Group("任务", hexlog.F("整理任务", task.Name), hexlog.F("入口", "文件管理")).
		Emit(store)
	if task.AutoGenerateStrm && !task.DryRun && len(result.StrmPaths) > 0 {
		go runOrganizerAutoStrm(req.TaskIndex, result)
	}
	c.JSON(http.StatusOK, gin.H{"message": "识别整理完成", "strm_paths": result.StrmPaths})
}

func manualOrganizerFiles(ctx context.Context, source string, req fileOperationRequest, task gcfg.OrganizerTask) ([]organizer.ManualFile, error) {
	if source == "local" {
		if len(req.Paths) == 0 {
			return nil, fmt.Errorf("未选择文件")
		}
		service, err := newLocalFileService()
		if err != nil {
			return nil, err
		}
		rootName := firstFileManagerNonEmpty(req.SourceRoot, req.Root)
		files := make([]organizer.ManualFile, 0, len(req.Paths))
		for _, path := range req.Paths {
			localPath, err := service.ResolveItemPath(rootName, path)
			if err != nil {
				return nil, err
			}
			info, err := os.Stat(localPath)
			if err != nil {
				return nil, err
			}
			files = append(files, organizer.ManualFile{Name: info.Name(), Path: localPath, IsDir: info.IsDir(), Size: info.Size()})
		}
		return files, nil
	}

	remote, err := resolveManagedCloudDriver(firstFileManagerNonEmpty(req.SourceDriverName, req.DriverName, task.DriverName))
	if err != nil {
		return nil, err
	}
	items, err := managedCloudSourceItems(ctx, remote.Driver, req)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("未选择文件")
	}
	files := make([]organizer.ManualFile, 0, len(items))
	for _, item := range items {
		file, err := remote.Driver.GetFileInfo(ctx, item.ID)
		if err != nil {
			if item.Path == "" {
				return nil, fmt.Errorf("读取源文件失败: %w", err)
			}
			lookup := item.Path
			if !remote.Is115() {
				lookup = "/" + clean115ManagedPath(item.Path)
			}
			file, err = getManagedFileByPathFresh(ctx, remote.Driver, lookup)
			if err != nil {
				return nil, fmt.Errorf("读取源文件失败: %w", err)
			}
		}
		name := firstFileManagerNonEmpty(item.Name, file.Name)
		path := clean115ManagedPath(item.Path)
		if path == "" {
			path = clean115ManagedPath(file.Path)
		}
		if path == "" {
			path = name
		}
		fileID := firstFileManagerNonEmpty(item.ID, file.ID)
		files = append(files, organizer.ManualFile{ID: fileID, Name: name, Path: path, IsDir: item.IsDir || file.IsDir(), Size: file.Size, PickCode: file.PickCode, Sha1: file.Sha1})
		if item.IsDir || file.IsDir() {
			entries, err := remote.Driver.ExportDirTreeEntries(ctx, fileID, path, 5*time.Minute)
			if err != nil {
				return nil, fmt.Errorf("读取源目录失败: %w", err)
			}
			for _, entry := range entries {
				entryPath := clean115ManagedPath(entry.Path)
				if entryPath == "" {
					entryPath = clean115ManagedPath(path + "/" + entry.Name)
				}
				files = append(files, organizer.ManualFile{ID: entry.ID, Name: entry.Name, Path: entryPath, IsDir: entry.IsDir(), Size: entry.Size, PickCode: entry.PickCode, Sha1: entry.Sha1})
			}
		}
	}
	return files, nil
}

func copy115ToLocal(ctx context.Context, req fileOperationRequest) (bridgeCopyResult, error) {
	var result bridgeCopyResult
	if len(req.SourceIDs) == 0 && len(req.SourceItems) == 0 {
		return result, fmt.Errorf("未选择源文件")
	}
	drv, _, err := managed115Driver(firstFileManagerNonEmpty(req.SourceDriverName, req.DriverName))
	if err != nil {
		return result, err
	}
	service, err := newLocalFileService()
	if err != nil {
		return result, err
	}
	targetDir, err := service.ResolveDir(firstFileManagerNonEmpty(req.TargetRoot, req.Root), req.Destination)
	if err != nil {
		return result, err
	}
	items, err := managed115SourceItems(ctx, drv, req)
	if err != nil {
		return result, err
	}
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if item.IsDir {
			downloaded, err := download115Folder(ctx, drv, item, targetDir)
			if err != nil {
				result.Failed++
				result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", item.Name, err))
			} else {
				result.Downloaded += downloaded
			}
			continue
		}
		file, err := drv.GetFileInfo(ctx, item.ID)
		if err != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", item.Name, err))
			continue
		}
		file.Path = item.Path
		localDest, pathErr := safeLocalChildPath(targetDir, file.Name)
		if pathErr != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", item.Name, pathErr))
			continue
		}
		if err := download115File(ctx, drv, file, localDest); err != nil {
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

func copyLocalTo115(ctx context.Context, req fileOperationRequest) (bridgeCopyResult, error) {
	var result bridgeCopyResult
	if len(req.Paths) == 0 {
		return result, fmt.Errorf("未选择源文件")
	}
	service, err := newLocalFileService()
	if err != nil {
		return result, err
	}
	drv, _, err := managed115Driver(firstFileManagerNonEmpty(req.TargetDriverName, req.DriverName))
	if err != nil {
		return result, err
	}
	basePath := clean115ManagedPath(req.Destination)
	baseDir, err := resolve115ManagedFolder(ctx, drv, basePath)
	if err != nil {
		return result, err
	}
	targetDirs := map[string]*vfs.File{basePath: baseDir}
	targetChildren := map[string][]vfs.File{}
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
			if err := uploadLocalFolder(ctx, drv, localPath, info.Name(), basePath, targetDirs, targetChildren, &result); err != nil {
				result.Failed++
				result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", sourcePath, err))
			}
			continue
		}
		if err := uploadLocalFile(ctx, drv, localPath, basePath, targetDirs, targetChildren, &result); err != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", sourcePath, err))
		}
	}
	if result.Uploaded+result.Existed == 0 && result.Failed > 0 {
		return result, fmt.Errorf("上传失败")
	}
	return result, nil
}

func managed115SourceItems(ctx context.Context, drv *dualdriver.DualDriver, req fileOperationRequest) ([]rapidTransferSourceItem, error) {
	if len(req.SourceItems) > 0 {
		return req.SourceItems, nil
	}
	items := make([]rapidTransferSourceItem, 0, len(req.SourceIDs))
	for _, id := range req.SourceIDs {
		file, err := drv.GetFileInfo(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("读取源文件失败: %w", err)
		}
		items = append(items, rapidTransferSourceItem{ID: file.ID, Name: file.Name, Path: file.Path, IsDir: file.IsDir()})
	}
	return items, nil
}

func download115Folder(ctx context.Context, drv *dualdriver.DualDriver, item rapidTransferSourceItem, targetDir string) (int, error) {
	root, err := drv.GetFileInfo(ctx, item.ID)
	if err != nil {
		return 0, fmt.Errorf("读取源文件夹失败: %w", err)
	}
	if root.PickCode == "" {
		return 0, fmt.Errorf("源文件夹缺少 PickCode")
	}
	folderRoot, err := safeLocalChildPath(targetDir, item.Name)
	if err != nil {
		return 0, err
	}
	if err := os.Mkdir(folderRoot, 0o755); err != nil && !os.IsExist(err) {
		return 0, err
	}
	parent := clean115ManagedPath(filepath.Dir(clean115ManagedPath(item.Path)))
	if parent == "." {
		parent = ""
	}
	downloaded := 0
	err = drv.WalkDownloadDirEntries(ctx, root.PickCode, item.ID, clean115ManagedPath(item.Path), func(file vfs.File) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		relative := strings.TrimPrefix(clean115ManagedPath(file.Path), strings.Trim(parent+"/", "/")+"/")
		if relative == "" || relative == "." || relative == item.Name {
			return nil
		}
		localPath, pathErr := safeLocalSubPath(targetDir, relative)
		if pathErr != nil {
			return pathErr
		}
		if file.IsDir() {
			return os.Mkdir(localPath, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
			return err
		}
		if err := download115File(ctx, drv, &file, localPath); err != nil {
			return err
		}
		downloaded++
		return nil
	})
	return downloaded, err
}

func download115File(ctx context.Context, drv *dualdriver.DualDriver, file *vfs.File, targetPath string) error {
	if file == nil || file.IsDir() {
		return fmt.Errorf("源文件无效")
	}
	if file.PickCode == "" {
		return fmt.Errorf("源文件缺少 PickCode")
	}
	// 整目录下载属于后台批量任务：标记为低优先级，避免与播放取链抢 115 限速队列。
	info, err := drv.DownloadInfo(vfs.WithBackgroundPriority(ctx), file.PickCode)
	if err != nil {
		return err
	}
	if info == nil || info.URL == "" {
		return fmt.Errorf("下载地址为空")
	}
	return download115URLToFile(ctx, info, targetPath)
}

// download115URLToFile 把 115 CDN 下载地址的内容整份写到 targetPath。
// 抽成独立函数便于测试；大文件传输走 httpx.Streaming()：不设整体超时
// （避免长传输被 60s 打断），由 ctx 与共享 transport 的响应头超时兜底。
func download115URLToFile(ctx context.Context, info *vfs.DownloadInfo, targetPath string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL, nil)
	if err != nil {
		return err
	}
	for _, key := range []string{"User-Agent", "Cookie", "Referer"} {
		if value := info.Header.Get(key); value != "" {
			req.Header.Set(key, value)
		}
	}
	resp, err := httpx.Streaming().Do(req)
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
	if err := os.Rename(tmpPath, targetPath); err != nil {
		cleanup()
		return err
	}
	return nil
}

func uploadLocalFolder(ctx context.Context, drv *dualdriver.DualDriver, localRoot, rootName, basePath string, targetDirs map[string]*vfs.File, targetChildren map[string][]vfs.File, result *bridgeCopyResult) error {
	rootRemotePath := clean115ManagedPath(strings.Trim(basePath+"/"+rootName, "/"))
	if _, err := ensureRapidTransferTargetDir(ctx, drv, basePath, rootRemotePath, targetDirs, targetChildren); err != nil {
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
		remoteDir := rootRemotePath
		if entry.IsDir() {
			_, err = ensureRapidTransferTargetDir(ctx, drv, basePath, clean115ManagedPath(strings.Trim(rootRemotePath+"/"+filepath.ToSlash(rel), "/")), targetDirs, targetChildren)
			return err
		}
		if parent := filepath.ToSlash(filepath.Dir(rel)); parent != "." {
			remoteDir = clean115ManagedPath(strings.Trim(rootRemotePath+"/"+parent, "/"))
		}
		if err := uploadLocalFile(ctx, drv, path, remoteDir, targetDirs, targetChildren, result); err != nil {
			result.Failed++
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", filepath.ToSlash(rel), err))
		}
		return nil
	})
}

func uploadLocalFile(ctx context.Context, drv *dualdriver.DualDriver, localPath, targetPath string, targetDirs map[string]*vfs.File, targetChildren map[string][]vfs.File, result *bridgeCopyResult) error {
	targetDir, err := ensureRapidTransferTargetDir(ctx, drv, "", clean115ManagedPath(targetPath), targetDirs, targetChildren)
	if err != nil {
		return err
	}
	children, ok := targetChildren[clean115ManagedPath(targetPath)]
	if !ok {
		children, err = drv.ListFiles(ctx, targetDir.ID)
		if err != nil {
			return fmt.Errorf("检查目标目录失败: %w", err)
		}
		targetChildren[clean115ManagedPath(targetPath)] = children
	}
	name := filepath.Base(localPath)
	localSHA1, size, err := localFileSHA1(localPath)
	if err != nil {
		return err
	}
	for _, child := range children {
		if child.Name != name {
			continue
		}
		if !child.IsDir() && strings.EqualFold(child.Sha1, localSHA1) {
			result.Existed++
			return nil
		}
		return fmt.Errorf("目标目录已存在同名项目: %s", name)
	}
	uploadResult, ok, err := drv.TryRapidUpload(ctx, targetDir.ID, localPath)
	if err != nil {
		return fmt.Errorf("秒传失败: %w", err)
	}
	if !ok {
		uploadResult, err = drv.UploadFile(ctx, targetDir.ID, localPath)
		if err != nil {
			return err
		}
	}
	result.Uploaded++
	if uploadResult != nil && uploadResult.IsRapid {
		result.Rapid++
	} else {
		result.Normal++
	}
	targetChildren[clean115ManagedPath(targetPath)] = append(targetChildren[clean115ManagedPath(targetPath)], vfs.File{Name: name, Size: size, Sha1: localSHA1})
	return nil
}

func localFileSHA1(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", 0, err
	}
	hash := sha1.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", 0, err
	}
	return strings.ToUpper(hex.EncodeToString(hash.Sum(nil))), info.Size(), nil
}

func firstFileManagerNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func newLocalFileService() (*filemanager.LocalService, error) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		return nil, err
	}
	roots := make([]filemanager.Root, 0, len(cfg.FileManager.LocalRoots))
	for _, root := range cfg.FileManager.LocalRoots {
		roots = append(roots, filemanager.Root{Name: root.Name, Path: root.Path})
	}
	return filemanager.NewLocalService(roots)
}

func managed115Driver(name string) (*dualdriver.DualDriver, string, error) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		return nil, "", err
	}
	account := findManaged115Account(cfg, name)
	if account == nil {
		return nil, "", fmt.Errorf("没有可用的 115 Cookie 账号")
	}
	drv, err := dualdriver.NewCookie115DualDriver(account.Name, account.Entry.Cookie, cfg.Cookies.QPS, "")
	if err != nil {
		return nil, "", err
	}
	if err := drv.LoginCheck(); err != nil {
		return nil, "", fmt.Errorf("115 登录失败: %w", err)
	}
	return drv, account.Name, nil
}

func findManaged115Account(cfg *gcfg.Config, name string) *managed115Account {
	if cfg == nil {
		return nil
	}
	acc := cfg.FindLogicalAll115Account(name)
	if acc == nil || strings.TrimSpace(acc.Entry.Cookie) == "" {
		return nil
	}
	return &managed115Account{
		ID:          acc.ID,
		Name:        acc.Name,
		Role:        acc.Role,
		UID:         acc.UID,
		CookieCount: acc.CookieCount,
		Aliases:     acc.Aliases,
		Entry:       acc.Entry,
	}
}

func managed115Accounts(cfg *gcfg.Config) []managed115Account {
	if cfg == nil {
		return nil
	}
	logical := cfg.LogicalAll115Accounts()
	accounts := make([]managed115Account, 0, len(logical))
	for _, acc := range logical {
		accounts = append(accounts, managed115Account{
			ID:          acc.ID,
			Name:        acc.Name,
			Role:        acc.Role,
			UID:         acc.UID,
			CookieCount: acc.CookieCount,
			Aliases:     acc.Aliases,
			Entry:       acc.Entry,
		})
	}
	return accounts
}

func rapidTransferManagedFiles(c *gin.Context) {
	var req fileOperationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	if req.SourceDriverName == "" || req.TargetDriverName == "" || req.SourceDriverName == req.TargetDriverName {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请选择不同的源账号和目标账号"})
		return
	}
	if cfg, err := gcfg.Load(configPath); err == nil && cfg != nil && cfg.SameLogical115Account(req.SourceDriverName, req.TargetDriverName) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "源账号与目标账号属于同一个 115 账号，无需跨账号秒传"})
		return
	}
	if len(req.SourceIDs) == 0 && len(req.SourceItems) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未选择源文件"})
		return
	}
	if rapidTransferRequestHasFolder(req) {
		startRapidTransferTask(c, req)
		return
	}
	source, sourceName, err := managed115Driver(req.SourceDriverName)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	target, targetName, err := managed115Driver(req.TargetDriverName)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	targetDirs := map[string]*vfs.File{}
	targetChildren := map[string][]vfs.File{}
	basePath := clean115ManagedPath(req.Destination)
	baseDir, err := resolve115ManagedFolder(c.Request.Context(), target, basePath)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("读取目标目录失败: %v", err)})
		return
	}
	targetDirs[basePath] = baseDir
	if transferred, existed, err := tryChatBatchCopyRequest(c.Request.Context(), source, target, req, baseDir); err == nil {
		hexlog.New("info", "file", "file.cross_account_copy").
			Narrative("跨账号复制完成（%s ➔ %s）：聊天批量转存 %d 项，跳过已存在 %d 项", sourceName, targetName, transferred, existed).
			FlowLabeled("账号流向", sourceName, targetName).
			Metric("转存", fmt.Sprintf("%d 项", transferred), "good").
			Metric("已存在", fmt.Sprintf("%d 项", existed)).
			Group("方式", hexlog.F("通道", "115 聊天批量转存")).
			Emit(store)
		c.JSON(http.StatusOK, gin.H{
			"message":     fmt.Sprintf("跨账号复制完成：聊天批量转存 %d，已存在 %d", transferred, existed),
			"transferred": transferred,
			"existed":     existed,
			"failures":    []string{},
		})
		return
	}

	sourceFiles, containsFolder, err := collectRapidTransferSourceFiles(c.Request.Context(), source, req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	transferred := 0
	existed := 0
	rapidTransferred := 0
	failures := make([]string, 0)
	totalFiles := 0
	for _, sourceFile := range sourceFiles {
		if !sourceFile.DirectoryOnly {
			totalFiles++
		}
	}
	processedFiles := 0
	for _, sourceFile := range sourceFiles {
		targetPath := clean115ManagedPath(strings.Trim(basePath+"/"+sourceFile.RelativeDir, "/"))
		targetDir, dirErr := ensureRapidTransferTargetDir(c.Request.Context(), target, basePath, targetPath, targetDirs, targetChildren)
		if dirErr != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", sourceFile.File.Path, dirErr))
			continue
		}
		if sourceFile.DirectoryOnly {
			continue
		}
		processedFiles++
		children, ok := targetChildren[targetPath]
		if !ok {
			children, dirErr = target.ListFiles(c.Request.Context(), targetDir.ID)
			if dirErr != nil {
				failures = append(failures, fmt.Sprintf("%s: 检查目标目录失败: %v", sourceFile.File.Path, dirErr))
				continue
			}
			targetChildren[targetPath] = children
		}
		result, transferErr := crossAccountCopyFile(c.Request.Context(), source, target, &sourceFile.File, targetDir, children)
		if transferErr != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", sourceFile.File.Path, transferErr))
		} else if result.Existed {
			existed++
		} else {
			transferred++
			if result.Method == "rapid" {
				rapidTransferred++
			}
			targetChildren[targetPath] = append(targetChildren[targetPath], *result.File)
		}
		if shouldPauseRapidTransfer(containsFolder, processedFiles, totalFiles) {
			select {
			case <-c.Request.Context().Done():
				c.JSON(http.StatusRequestTimeout, gin.H{"error": "秒传已取消"})
				return
			case <-time.After(5 * time.Second):
			}
		}
	}
	hexlog.New("info", "file", "file.cross_account_copy").
		Narrative("跨账号复制完成（%s ➔ %s）：秒传回退 %d 项、已存在 %d 项、失败 %d 项", sourceName, targetName, rapidTransferred, existed, len(failures)).
		FlowLabeled("账号流向", sourceName, targetName).
		Metric("秒传", fmt.Sprintf("%d 项", rapidTransferred), "good").
		Metric("已存在", fmt.Sprintf("%d 项", existed)).
		Metric("失败", fmt.Sprintf("%d 项", len(failures))).
		Group("方式", hexlog.F("通道", "秒传回退")).
		Emit(store)
	status := http.StatusOK
	if transferred+existed == 0 {
		status = http.StatusBadRequest
	}
	c.JSON(status, gin.H{
		"message":     fmt.Sprintf("跨账号复制完成：秒传回退 %d，已存在 %d，失败 %d", rapidTransferred, existed, len(failures)),
		"transferred": transferred,
		"existed":     existed,
		"failures":    failures,
	})
}

func rapidTransferRequestHasFolder(req fileOperationRequest) bool {
	for _, item := range req.SourceItems {
		if item.IsDir {
			return true
		}
	}
	return false
}

func getRapidTransferTaskStatus(c *gin.Context) {
	rapidTransferTask.Lock()
	status := rapidTransferTask.status
	rapidTransferTask.Unlock()
	c.JSON(http.StatusOK, status)
}

func cancelRapidTransferTask(c *gin.Context) {
	rapidTransferTask.Lock()
	cancel := rapidTransferTask.cancel
	running := rapidTransferTask.status.Running
	rapidTransferTask.Unlock()
	if !running || cancel == nil {
		c.JSON(http.StatusConflict, gin.H{"error": "没有跨账号秒传任务正在运行"})
		return
	}
	cancel()
	c.JSON(http.StatusOK, gin.H{"message": "停止请求已发送"})
}

func startRapidTransferTask(c *gin.Context, req fileOperationRequest) {
	rapidTransferTask.Lock()
	if rapidTransferTask.status.Running {
		rapidTransferTask.Unlock()
		c.JSON(http.StatusConflict, gin.H{"error": "已有跨账号秒传任务正在运行"})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	rapidTransferTask.cancel = cancel
	rapidTransferTask.status = rapidTransferTaskStatus{Running: true, Message: "任务已启动", StartedAt: &now}
	rapidTransferTask.Unlock()

	go runRapidTransferTask(ctx, req)
	c.JSON(http.StatusOK, gin.H{"message": "跨账号复制任务已启动，可在页面查看进度"})
}

func runRapidTransferTask(ctx context.Context, req fileOperationRequest) {
	source, sourceName, err := managed115Driver(req.SourceDriverName)
	if err != nil {
		finishRapidTransferTask("启动源账号失败: " + err.Error())
		return
	}
	target, targetName, err := managed115Driver(req.TargetDriverName)
	if err != nil {
		finishRapidTransferTask("启动目标账号失败: " + err.Error())
		return
	}
	rapidTransferTask.Lock()
	rapidTransferTask.status.SourceName = sourceName
	rapidTransferTask.status.TargetName = targetName
	rapidTransferTask.Unlock()

	basePath := clean115ManagedPath(req.Destination)
	baseDir, err := resolve115ManagedFolder(ctx, target, basePath)
	if err != nil {
		finishRapidTransferTask("读取目标目录失败: " + err.Error())
		return
	}
	if transferred, existed, err := tryChatBatchCopyRequest(ctx, source, target, req, baseDir); err == nil {
		rapidTransferTask.Lock()
		rapidTransferTask.status.Total = transferred + existed
		rapidTransferTask.status.Processed = transferred + existed
		rapidTransferTask.status.Transferred = transferred
		rapidTransferTask.status.Existed = existed
		rapidTransferTask.Unlock()
		finishRapidTransferTask("任务完成：聊天批量转存")
		return
	} else {
		rapidTransferTask.Lock()
		rapidTransferTask.status.Message = "聊天批量转存失败，使用秒传回退: " + err.Error()
		rapidTransferTask.Unlock()
	}
	targetDirs := map[string]*vfs.File{basePath: baseDir}
	targetChildren := map[string][]vfs.File{}
	for _, item := range req.SourceItems {
		if err := ctx.Err(); err != nil {
			finishRapidTransferTask("任务已取消")
			return
		}
		if !item.IsDir {
			sourceFiles, _, err := collectRapidTransferSourceFiles(ctx, source, fileOperationRequest{SourcePath: req.SourcePath, SourceItems: []rapidTransferSourceItem{item}})
			if err != nil {
				incrementRapidTransferFailure(err.Error())
				continue
			}
			for _, sourceFile := range sourceFiles {
				transferRapidSourceFile(ctx, source, target, sourceFile, basePath, targetDirs, targetChildren)
			}
			continue
		}
		if err := transferRapidFolderStreaming(ctx, source, target, item, basePath, targetDirs, targetChildren); err != nil {
			if ctx.Err() != nil {
				finishRapidTransferTask("任务已取消")
				return
			}
			incrementRapidTransferFailure(err.Error())
		}
	}
	finishRapidTransferTask("任务完成")
}

func transferRapidFolderStreaming(ctx context.Context, source, target *dualdriver.DualDriver, item rapidTransferSourceItem, basePath string, targetDirs map[string]*vfs.File, targetChildren map[string][]vfs.File) error {
	root, err := source.GetFileInfo(ctx, item.ID)
	if err != nil {
		return fmt.Errorf("读取源文件夹失败: %w", err)
	}
	if root.PickCode == "" {
		return fmt.Errorf("源文件夹缺少 PickCode: %s", item.Name)
	}
	parent := clean115ManagedPath(filepath.Dir(clean115ManagedPath(item.Path)))
	if parent == "." {
		parent = ""
	}
	rootMarker := rapidTransferSourceFile{File: vfs.File{Name: item.Name, Path: item.Path, IsDirFlag: 1}, RelativeDir: item.Name, DirectoryOnly: true}
	if err := transferRapidSourceFile(ctx, source, target, rootMarker, basePath, targetDirs, targetChildren); err != nil {
		return err
	}
	return source.WalkDownloadDirEntries(ctx, root.PickCode, item.ID, clean115ManagedPath(item.Path), func(file vfs.File) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		relativePath := strings.TrimPrefix(clean115ManagedPath(file.Path), strings.Trim(parent+"/", "/")+"/")
		relativeDir := clean115ManagedPath(filepath.Dir(relativePath))
		if relativeDir == "." {
			relativeDir = ""
		}
		sourceFile := rapidTransferSourceFile{File: file, RelativeDir: relativeDir, DirectoryOnly: file.IsDir()}
		if file.IsDir() {
			sourceFile.RelativeDir = clean115ManagedPath(relativePath)
		}
		return transferRapidSourceFile(ctx, source, target, sourceFile, basePath, targetDirs, targetChildren)
	})
}

func transferRapidSourceFile(ctx context.Context, source, target *dualdriver.DualDriver, sourceFile rapidTransferSourceFile, basePath string, targetDirs map[string]*vfs.File, targetChildren map[string][]vfs.File) error {
	targetPath := clean115ManagedPath(strings.Trim(basePath+"/"+sourceFile.RelativeDir, "/"))
	targetDir, err := ensureRapidTransferTargetDir(ctx, target, basePath, targetPath, targetDirs, targetChildren)
	if err != nil {
		incrementRapidTransferFailure(fmt.Sprintf("%s: %v", sourceFile.File.Path, err))
		return nil
	}
	if sourceFile.DirectoryOnly {
		return nil
	}
	children, ok := targetChildren[targetPath]
	if !ok {
		children, err = target.ListFiles(ctx, targetDir.ID)
		if err != nil {
			incrementRapidTransferFailure(fmt.Sprintf("%s: 检查目标目录失败: %v", sourceFile.File.Path, err))
			return nil
		}
		targetChildren[targetPath] = children
	}
	result, err := crossAccountCopyFile(ctx, source, target, &sourceFile.File, targetDir, children)
	rapidTransferTask.Lock()
	rapidTransferTask.status.Total++
	rapidTransferTask.status.Processed++
	if err != nil {
		rapidTransferTask.status.Failed++
		rapidTransferTask.status.Message = fmt.Sprintf("%s: %v", sourceFile.File.Path, err)
	} else if result.Existed {
		rapidTransferTask.status.Existed++
	} else {
		rapidTransferTask.status.Transferred++
		targetChildren[targetPath] = append(targetChildren[targetPath], *result.File)
	}
	processed := rapidTransferTask.status.Processed
	rapidTransferTask.Unlock()
	if processed%10 == 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	return nil
}

func crossAccountCopyFile(ctx context.Context, source, target *dualdriver.DualDriver, sourceFile, targetDir *vfs.File, targetChildren []vfs.File) (*crossAccountCopyResult, error) {
	if sourceFile == nil || sourceFile.IsDir() {
		return nil, fmt.Errorf("跨账号秒传回退暂不支持直接复制目录文件项")
	}
	if targetDir == nil || !targetDir.IsDir() {
		return nil, fmt.Errorf("目标路径不是目录")
	}
	if existing, err := findMatchingTargetFile(sourceFile, targetChildren); existing != nil || err != nil {
		if err != nil {
			return nil, err
		}
		return &crossAccountCopyResult{File: existing, Existed: true, Method: "exists"}, nil
	}

	rapid, err := filemanager.RapidTransferFile(ctx, source, target, sourceFile, targetDir, targetChildren, nil)
	if err != nil {
		return nil, err
	}
	return &crossAccountCopyResult{
		File:    rapid.File,
		Existed: rapid.Existed,
		Method:  "rapid",
	}, nil
}

func tryChatBatchCopyRequest(ctx context.Context, source, target *dualdriver.DualDriver, req fileOperationRequest, targetDir *vfs.File) (int, int, error) {
	entries, err := collectChatBatchSourceFiles(ctx, source, req)
	if err != nil {
		return 0, 0, err
	}
	if len(entries) == 0 {
		return 0, 0, fmt.Errorf("没有可批量转存的文件")
	}
	cfg, cfgErr := gcfg.Load(configPath)
	if cfgErr != nil || cfg == nil {
		return 0, 0, fmt.Errorf("加载配置失败: %w", cfgErr)
	}
	targetAcc := findManaged115Account(cfg, req.TargetDriverName)
	if targetAcc == nil || strings.TrimSpace(targetAcc.Entry.Cookie) == "" {
		return 0, 0, fmt.Errorf("未找到目标 115 账号凭据")
	}
	pluginFiles := make([]vfsplugin.Entry, 0, len(entries))
	for _, f := range entries {
		pluginFiles = append(pluginFiles, vfsplugin.Entry{
			ID:         f.ID,
			ParentID:   f.CID,
			Name:       f.Name,
			Path:       f.Path,
			Size:       f.Size,
			IsDir:      f.IsDir(),
			ModTime:    f.ModTime,
			CreateTime: f.CreateTime,
			Hash:       f.Sha1,
			Ref:        f.PickCode,
			ThumbURL:   f.ThumbURL,
		})
	}
	resp, err := source.ExecuteAction(ctx, "chat_batch_copy", map[string]any{
		"target_cookie": targetAcc.Entry.Cookie,
		"target_name":   target.GetAccountName(),
		"target_dir_id": targetDir.ID,
		"files":         pluginFiles,
	})
	if err != nil {
		return 0, 0, err
	}
	return intFromAnyValue(resp.Data["transferred"]), intFromAnyValue(resp.Data["existed"]), nil
}

func collectChatBatchSourceFiles(ctx context.Context, source *dualdriver.DualDriver, req fileOperationRequest) ([]vfs.File, error) {
	if len(req.SourceItems) == 0 {
		files := make([]vfs.File, 0, len(req.SourceIDs))
		for _, id := range req.SourceIDs {
			file, err := source.GetFileInfo(ctx, id)
			if err != nil {
				return nil, fmt.Errorf("读取源文件失败: %w", err)
			}
			files = append(files, *file)
		}
		return files, nil
	}
	files := make([]vfs.File, 0, len(req.SourceItems))
	for _, item := range req.SourceItems {
		file, err := source.GetFileInfo(ctx, item.ID)
		if err != nil {
			return nil, fmt.Errorf("读取源文件失败: %w", err)
		}
		if file.Name == "" {
			file.Name = item.Name
		}
		file.Path = item.Path
		if item.IsDir {
			file.IsDirFlag = 1
		}
		files = append(files, *file)
	}
	return files, nil
}

func findMatchingTargetFile(sourceFile *vfs.File, targetChildren []vfs.File) (*vfs.File, error) {
	for i := range targetChildren {
		if targetChildren[i].Name != sourceFile.Name {
			continue
		}
		if !targetChildren[i].IsDir() && sourceFile.Sha1 != "" && targetChildren[i].Sha1 != "" && strings.EqualFold(targetChildren[i].Sha1, sourceFile.Sha1) {
			return &targetChildren[i], nil
		}
		return nil, fmt.Errorf("目标目录已存在同名项目: %s", sourceFile.Name)
	}
	return nil, nil
}

func incrementRapidTransferFailure(message string) {
	rapidTransferTask.Lock()
	rapidTransferTask.status.Failed++
	rapidTransferTask.status.Message = message
	rapidTransferTask.Unlock()
}

func finishRapidTransferTask(message string) {
	now := time.Now()
	rapidTransferTask.Lock()
	rapidTransferTask.status.Running = false
	rapidTransferTask.status.Message = message
	rapidTransferTask.status.EndedAt = &now
	rapidTransferTask.cancel = nil
	rapidTransferTask.Unlock()
}

func shouldPauseRapidTransfer(containsFolder bool, processed, total int) bool {
	return containsFolder && processed > 0 && processed%10 == 0 && processed < total
}

func collectRapidTransferSourceFiles(ctx context.Context, source *dualdriver.DualDriver, req fileOperationRequest) ([]rapidTransferSourceFile, bool, error) {
	if len(req.SourceItems) == 0 {
		files := make([]rapidTransferSourceFile, 0, len(req.SourceIDs))
		for _, id := range req.SourceIDs {
			file, err := source.GetFileInfo(ctx, id)
			if err != nil {
				return nil, false, fmt.Errorf("读取源文件失败: %w", err)
			}
			files = append(files, rapidTransferSourceFile{File: *file})
		}
		return files, false, nil
	}

	selectedFiles := make(map[string]rapidTransferSourceItem)
	containsFolder := false
	for _, item := range req.SourceItems {
		if item.IsDir {
			containsFolder = true
			continue
		}
		selectedFiles[item.ID] = item
	}

	result := make([]rapidTransferSourceFile, 0, len(req.SourceItems))
	if len(selectedFiles) > 0 {
		sourceDir, err := resolve115ManagedFolder(ctx, source, req.SourcePath)
		if err != nil {
			return nil, containsFolder, fmt.Errorf("读取源目录失败: %w", err)
		}
		files, err := source.ListFiles(ctx, sourceDir.ID)
		if err != nil {
			return nil, containsFolder, fmt.Errorf("批量读取源文件失败: %w", err)
		}
		for _, file := range files {
			item, ok := selectedFiles[file.ID]
			if !ok {
				continue
			}
			file.Path = item.Path
			result = append(result, rapidTransferSourceFile{File: file})
			delete(selectedFiles, file.ID)
		}
		if len(selectedFiles) > 0 {
			return nil, containsFolder, fmt.Errorf("有 %d 个选中文件未能从源目录批量读取", len(selectedFiles))
		}
	}

	for _, item := range req.SourceItems {
		if !item.IsDir {
			continue
		}
		result = append(result, rapidTransferSourceFile{
			File:          vfs.File{Name: item.Name, Path: item.Path, IsDirFlag: 1},
			RelativeDir:   item.Name,
			DirectoryOnly: true,
		})
		files, err := source.ExportDirTreeEntries(ctx, item.ID, clean115ManagedPath(item.Path), 5*time.Minute)
		if err != nil {
			return nil, true, fmt.Errorf("批量读取文件夹 %s 失败: %w", item.Name, err)
		}
		parent := clean115ManagedPath(filepath.Dir(clean115ManagedPath(item.Path)))
		if parent == "." {
			parent = ""
		}
		for _, file := range files {
			if file.IsDir() {
				relativeDir := strings.TrimPrefix(clean115ManagedPath(file.Path), strings.Trim(parent+"/", "/")+"/")
				result = append(result, rapidTransferSourceFile{
					File:          file,
					RelativeDir:   clean115ManagedPath(relativeDir),
					DirectoryOnly: true,
				})
				continue
			}
			relativePath := strings.TrimPrefix(clean115ManagedPath(file.Path), strings.Trim(parent+"/", "/")+"/")
			relativeDir := clean115ManagedPath(filepath.Dir(relativePath))
			if relativeDir == "." {
				relativeDir = ""
			}
			result = append(result, rapidTransferSourceFile{File: file, RelativeDir: relativeDir})
		}
	}
	return result, containsFolder, nil
}

func ensureRapidTransferTargetDir(ctx context.Context, target *dualdriver.DualDriver, basePath, targetPath string, dirs map[string]*vfs.File, children map[string][]vfs.File) (*vfs.File, error) {
	if dir := dirs[targetPath]; dir != nil {
		return dir, nil
	}
	currentPath := basePath
	current := dirs[basePath]
	relative := strings.Trim(strings.TrimPrefix(targetPath, basePath), "/")
	for _, name := range strings.Split(relative, "/") {
		if name == "" {
			continue
		}
		nextPath := clean115ManagedPath(strings.Trim(currentPath+"/"+name, "/"))
		if dir := dirs[nextPath]; dir != nil {
			currentPath, current = nextPath, dir
			continue
		}
		list, ok := children[currentPath]
		if !ok {
			var err error
			list, err = target.ListFiles(ctx, current.ID)
			if err != nil {
				return nil, err
			}
			children[currentPath] = list
		}
		var next *vfs.File
		for i := range list {
			if list[i].Name == name && list[i].IsDir() {
				next = &list[i]
				break
			}
		}
		if next == nil {
			created, err := target.MakeDir(ctx, current.ID, name)
			if err != nil {
				return nil, fmt.Errorf("创建目标目录 %s 失败: %w", nextPath, err)
			}
			next = created
			children[currentPath] = append(children[currentPath], *created)
		}
		dirs[nextPath] = next
		currentPath, current = nextPath, next
	}
	return current, nil
}

func resolve115ManagedFolder(ctx context.Context, drv *dualdriver.DualDriver, path string) (*vfs.File, error) {
	path = clean115ManagedPath(path)
	if path == "" {
		return &vfs.File{ID: "0", IsDirFlag: 1, Name: "/"}, nil
	}
	file, err := drv.GetFileByPathFresh(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("目录不存在: %w", err)
	}
	if !file.IsDir() {
		return nil, fmt.Errorf("当前路径不是目录")
	}
	return file, nil
}

func resolve115ManagedFolderForList(ctx context.Context, drv *dualdriver.DualDriver, driverName, path string) (*vfs.File, error) {
	path = clean115ManagedPath(path)
	if path == "" {
		return &vfs.File{ID: "0", IsDirFlag: 1, Name: "/"}, nil
	}
	if store != nil && store.DB != nil && store.RemoteFiles != nil {
		if dir, err := store.RemoteFiles.GetDir(store.DB, driverName, path); err == nil && dir.FolderID != "" {
			return &vfs.File{ID: dir.FolderID, IsDirFlag: 1, Name: filepath.Base(path)}, nil
		}
		if file, err := store.RemoteFiles.GetByPath(store.DB, driverName, path); err == nil && file.FileID != "" && file.IsDir {
			return &vfs.File{ID: file.FileID, IsDirFlag: 1, Name: file.Name}, nil
		}
	}
	return resolve115ManagedFolder(ctx, drv, path)
}

func clean115ManagedPath(path string) string {
	return strings.Trim(filepath.ToSlash(filepath.Clean("/"+strings.TrimSpace(path))), "/")
}

func firstID(req fileOperationRequest) string {
	if len(req.IDs) > 0 {
		return req.IDs[0]
	}
	return ""
}

func managedFileSource(c *gin.Context) (string, bool) {
	source := strings.ToLower(strings.TrimSpace(c.Param("source")))
	if !isValidManagedSource(source) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未知的文件来源"})
		return "", false
	}
	if source == "local" {
		return "local", true
	}
	return source, true
}

type fileOpLog struct {
	Action      string
	Storage     string
	Path        string
	Name        string
	Destination string
	Count       int
}

func respondFileOperation(c *gin.Context, op fileOpLog, err error) {
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if store != nil {
		storage := firstNonEmpty(op.Storage, "本地")
		ev := hexlog.New("info", "file", "file.operation")
		switch op.Action {
		case "新建目录":
			ev.Narrative("已在%s「%s」新建目录「%s」", storage, firstNonEmpty(op.Path, "/"), op.Name).
				FlowLabeled("新建位置", firstNonEmpty(op.Path, "/"), op.Name)
		case "重命名":
			oldLeaf := hexlog.PathLeaf(op.Path)
			if oldLeaf == "" {
				oldLeaf = op.Path
			}
			ev.Narrative("已将%s中的「%s」重命名为「%s」", storage, oldLeaf, op.Name).
				FlowLabeled("重命名", op.Path, op.Name)
		case "删除":
			ev.Narrative("已从%s删除 %d 个项目", storage, op.Count).
				Metric("删除", fmt.Sprintf("%d 项", op.Count), "warn")
		case "移动", "复制":
			ev.Narrative("已将%s中的 %d 个项目%s至「%s」", storage, op.Count, op.Action, hexlog.PathLeaf(firstNonEmpty(op.Destination, "/"))).
				FlowLabeled(op.Action+"目标", storage, firstNonEmpty(op.Destination, "/")).
				Metric(op.Action, fmt.Sprintf("%d 项", op.Count), "good")
		default:
			ev.Narrative("已完成%s的「%s」操作", storage, op.Action)
		}
		ev.Group("操作",
			hexlog.F("动作", op.Action),
			hexlog.F("存储", storage),
			hexlog.Mono("路径", op.Path),
			hexlog.Mono("名称", op.Name),
			hexlog.Mono("目标", op.Destination),
		)
		if op.Count > 0 {
			ev.Group("操作", hexlog.F("数量", fmt.Sprintf("%d 项", op.Count)))
		}
		ev.Emit(store)
	}
	c.JSON(http.StatusOK, gin.H{"message": op.Action + "完成"})
}
