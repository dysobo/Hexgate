package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

const (
	shareStreamResolveTimeout  = 65 * time.Second
	shareExportTreeMaxTimeout  = 10 * time.Minute
	shareFallbackWalkMaxDepth  = 16
	shareFallbackWalkMaxItems  = 50000
)

type shareInstanceSummary struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Role         string   `json:"role"`
	Enabled      bool     `json:"enabled"`
	Capabilities []string `json:"capabilities,omitempty"`
}

type shareStorageEntry struct {
	ID       string     `json:"id"`
	ParentID string     `json:"parent_id,omitempty"`
	Name     string     `json:"name"`
	Path     string     `json:"path"`
	IsDir    bool       `json:"is_dir"`
	Size     int64      `json:"size"`
	PickCode string     `json:"pick_code,omitempty"`
	SHA1     string     `json:"sha1,omitempty"`
	ModTime  *time.Time `json:"mod_time,omitempty"`
}

type shareExportTreeRequest struct {
	Instance   string   `json:"instance,omitempty"`
	Path       string   `json:"path"`
	Extensions []string `json:"extensions,omitempty"`
	TimeoutSec int      `json:"timeout_sec,omitempty"`
}

type shareStreamResolveRequest struct {
	InstanceID   string `json:"instance_id,omitempty"`
	Storage      string `json:"storage,omitempty"`
	PickCode     string `json:"pick_code,omitempty"`
	Path         string `json:"path,omitempty"`
	UserKey      string `json:"user_key,omitempty"`
	UserAgent    string `json:"user_agent,omitempty"`
	ClientIP     string `json:"client_ip,omitempty"`
	ForceRefresh bool   `json:"force_refresh,omitempty"`
}

func generateShareAPIToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func validShareAPIToken(cfg *gcfg.Config, token string) bool {
	if cfg == nil {
		return false
	}
	expected := strings.TrimSpace(cfg.System.ShareAPIToken)
	token = strings.TrimSpace(token)
	if expected == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(token)) == 1
}

func shareAPITokenFromRequest(c *gin.Context) string {
	if tok := strings.TrimSpace(c.GetHeader("X-Hexgate-Token")); tok != "" {
		return tok
	}
	if auth := strings.TrimSpace(c.GetHeader("Authorization")); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return strings.TrimSpace(c.Query("token"))
}

func shareAPIAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		cfg, err := gcfg.Load(configPath)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
			return
		}
		if !validShareAPIToken(cfg, shareAPITokenFromRequest(c)) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "共享接口令牌无效或未启用"})
			return
		}
		c.Set("share_cfg", cfg)
		c.Next()
	}
}

func shareConfigFromContext(c *gin.Context) (*gcfg.Config, error) {
	if raw, ok := c.Get("share_cfg"); ok {
		if cfg, ok := raw.(*gcfg.Config); ok && cfg != nil {
			return cfg, nil
		}
	}
	return gcfg.Load(configPath)
}

func rotateShareAPIToken(c *gin.Context) {
	token, err := generateShareAPIToken()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if err := gcfg.Update(configPath, func(cfg *gcfg.Config) error {
		cfg.System.ShareAPIToken = token
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if store != nil {
		hexlog.New("info", "system", "share_api.token_rotated").
			Narrative("已轮换外部共享存储接口令牌，旧令牌已即时失效").
			Emit(store)
	}
	c.JSON(http.StatusOK, gin.H{"token": token})
}

func revokeShareAPIToken(c *gin.Context) {
	if err := gcfg.Update(configPath, func(cfg *gcfg.Config) error {
		cfg.System.ShareAPIToken = ""
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if store != nil {
		hexlog.New("info", "system", "share_api.token_revoked").
			Narrative("已吊销外部共享存储接口令牌").
			Emit(store)
	}
	c.JSON(http.StatusOK, gin.H{"message": "共享接口令牌已吊销"})
}

func cleanSharePath(raw string) (string, bool) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if s == "" || s == "/" {
		return "/", true
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return "", false
		}
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	cleaned := path.Clean(s)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	return cleaned, true
}

func isSharePathAllowed(allowed []string, target string) bool {
	cleanedTarget, ok := cleanSharePath(target)
	if !ok {
		return false
	}
	if len(allowed) == 0 {
		return true
	}
	for _, rawPrefix := range allowed {
		prefix, pOK := cleanSharePath(rawPrefix)
		if !pOK || strings.TrimSpace(rawPrefix) == "" {
			continue
		}
		if prefix == "/" {
			return true
		}
		if cleanedTarget == prefix || strings.HasPrefix(cleanedTarget, prefix+"/") {
			return true
		}
	}
	return false
}

func vfsFileToShareEntry(f vfs.File, fallbackParentPath string) shareStorageEntry {
	entryPath := strings.TrimSpace(f.Path)
	if entryPath == "" {
		base := strings.TrimRight(fallbackParentPath, "/")
		if base == "" {
			entryPath = "/" + f.Name
		} else {
			entryPath = base + "/" + f.Name
		}
	} else if !strings.HasPrefix(entryPath, "/") {
		entryPath = "/" + entryPath
	}
	var modTime *time.Time
	if f.ModTime > 0 {
		t := time.Unix(f.ModTime, 0).UTC()
		modTime = &t
	}
	return shareStorageEntry{
		ID:       f.ID,
		ParentID: f.CID,
		Name:     f.Name,
		Path:     entryPath,
		IsDir:    f.IsDir(),
		Size:     f.Size,
		PickCode: f.PickCode,
		SHA1:     f.Sha1,
		ModTime:  modTime,
	}
}

func handleExtStorageInstances(c *gin.Context) {
	cfg, err := shareConfigFromContext(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}

	items := make([]shareInstanceSummary, 0)
	for _, acc := range managed115Accounts(cfg) {
		items = append(items, shareInstanceSummary{
			ID:           acc.ID,
			Name:         acc.Name,
			Type:         string(vfs.Kind115),
			Role:         acc.Role,
			Enabled:      acc.Entry.Enabled,
			Capabilities: []string{"list", "export_tree", "stream_resolve"},
		})
	}
	for _, inst := range cfg.ActivePluginInstances() {
		if inst.NormalizedCategory() != "storage" {
			continue
		}
		st := gcfg.NormalizePluginStorageType(inst.Type)
		if strings.EqualFold(st, string(vfs.Kind115)) {
			continue
		}
		name := strings.TrimSpace(inst.Name)
		id := strings.TrimSpace(inst.ID)
		if id == "" {
			id = name
		}
		if name == "" {
			name = id
		}
		items = append(items, shareInstanceSummary{
			ID:           id,
			Name:         name,
			Type:         st,
			Role:         "storage",
			Enabled:      inst.Enabled,
			Capabilities: []string{"list", "export_tree", "stream_resolve"},
		})
	}

	c.JSON(http.StatusOK, gin.H{"instances": items})
}

func handleExtStorageList(c *gin.Context) {
	cfg, err := shareConfigFromContext(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}

	reqPath, ok := cleanSharePath(c.Query("path"))
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "非法路径"})
		return
	}
	if !isSharePathAllowed(cfg.System.ShareAllowedPaths, reqPath) {
		c.JSON(http.StatusForbidden, gin.H{"error": "路径不在允许共享的白名单范围内"})
		return
	}

	instance := strings.TrimSpace(c.Query("instance"))
	remote, err := resolveManagedCloudDriverWithConfig(cfg, instance)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("存储实例不可用: %v", err)})
		return
	}

	ctx := c.Request.Context()
	dirID := "0"
	if reqPath != "/" {
		dirFile, err := remote.Driver.GetFileByPath(ctx, reqPath)
		if err != nil || dirFile == nil || !dirFile.IsDir() {
			c.JSON(http.StatusNotFound, gin.H{"error": fmt.Sprintf("目录不存在: %s", reqPath)})
			return
		}
		dirID = dirFile.ID
	}

	files, err := remote.Driver.ListFiles(ctx, dirID)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("列举目录失败: %v", err)})
		return
	}

	entries := make([]shareStorageEntry, 0, len(files))
	for _, f := range files {
		entries = append(entries, vfsFileToShareEntry(f, reqPath))
	}
	c.JSON(http.StatusOK, gin.H{
		"instance": remote.Name,
		"path":     reqPath,
		"entries":  entries,
	})
}

func handleExtStorageExportTree(c *gin.Context) {
	cfg, err := shareConfigFromContext(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}

	var req shareExportTreeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	reqPath, ok := cleanSharePath(req.Path)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "非法路径"})
		return
	}
	if !isSharePathAllowed(cfg.System.ShareAllowedPaths, reqPath) {
		c.JSON(http.StatusForbidden, gin.H{"error": "路径不在允许共享的白名单范围内"})
		return
	}

	timeout := 3 * time.Minute
	if req.TimeoutSec > 0 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
		if timeout > shareExportTreeMaxTimeout {
			timeout = shareExportTreeMaxTimeout
		}
	}

	remote, err := resolveManagedCloudDriverWithConfig(cfg, strings.TrimSpace(req.Instance))
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("存储实例不可用: %v", err)})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
	defer cancel()

	dirID := "0"
	if reqPath != "/" {
		dirFile, err := remote.Driver.GetFileByPath(ctx, reqPath)
		if err != nil || dirFile == nil || !dirFile.IsDir() {
			c.JSON(http.StatusNotFound, gin.H{"error": fmt.Sprintf("目录不存在: %s", reqPath)})
			return
		}
		dirID = dirFile.ID
	}

	rawFiles, err := remote.Driver.ExportDirTreeEntries(ctx, dirID, strings.TrimPrefix(reqPath, "/"), timeout)
	if err != nil {
		if vfs.ShouldAbortFallback(err) {
			c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("导出目录树失败: %v", err)})
			return
		}
		rawFiles, err = walkShareDirTreeFallback(ctx, remote.Driver, dirID, reqPath)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("导出目录树失败: %v", err)})
			return
		}
	}

	extSet := make(map[string]bool, len(req.Extensions))
	for _, ext := range req.Extensions {
		cleaned := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
		if cleaned != "" {
			extSet[cleaned] = true
		}
	}

	entries := make([]shareStorageEntry, 0, len(rawFiles))
	for _, f := range rawFiles {
		if f.IsDir() {
			continue
		}
		if len(extSet) > 0 {
			ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(f.Name), "."))
			if !extSet[ext] {
				continue
			}
		}
		entries = append(entries, vfsFileToShareEntry(f, reqPath))
	}

	c.JSON(http.StatusOK, gin.H{
		"instance": remote.Name,
		"path":     reqPath,
		"count":    len(entries),
		"entries":  entries,
	})
}

func walkShareDirTreeFallback(ctx context.Context, dd *dualdriver.DualDriver, rootID, rootPath string) ([]vfs.File, error) {
	type queueItem struct {
		dirID string
		path  string
		depth int
	}
	queue := []queueItem{{dirID: rootID, path: rootPath, depth: 0}}
	out := make([]vfs.File, 0, 256)
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cur := queue[0]
		queue = queue[1:]
		items, err := dd.ListFiles(ctx, cur.dirID)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			childPath := strings.TrimRight(cur.path, "/") + "/" + item.Name
			if item.Path == "" {
				item.Path = childPath
			}
			if item.IsDir() {
				if cur.depth < shareFallbackWalkMaxDepth {
					queue = append(queue, queueItem{dirID: item.ID, path: childPath, depth: cur.depth + 1})
				}
				continue
			}
			out = append(out, item)
			if len(out) >= shareFallbackWalkMaxItems {
				return out, nil
			}
		}
	}
	return out, nil
}

func resolveShareStorageTarget(cfg *gcfg.Config, instanceID, explicitStorage string) (inst115, customStorage string) {
	if s := strings.TrimSpace(explicitStorage); s != "" {
		return "", s
	}
	id := strings.TrimSpace(instanceID)
	if id == "" {
		return "", ""
	}
	if cfg != nil {
		if inst := cfg.FindPluginInstance(id); inst != nil && inst.NormalizedCategory() == "storage" {
			st := gcfg.NormalizePluginStorageType(inst.Type)
			if !strings.EqualFold(st, string(vfs.Kind115)) {
				return "", strings.TrimSpace(inst.Name)
			}
		}
	}
	return id, ""
}

func handleExtStorageStreamResolve(c *gin.Context) {
	cfg, err := shareConfigFromContext(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}

	var req shareStreamResolveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	req.PickCode = strings.TrimSpace(req.PickCode)
	req.Path = strings.TrimSpace(req.Path)
	if req.PickCode == "" && req.Path == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 pick_code 或 path"})
		return
	}

	// Enforce share_allowed_paths when configured so callers cannot bypass path scope via arbitrary pick_code.
	if len(cfg.System.ShareAllowedPaths) > 0 {
		if req.Path == "" {
			c.JSON(http.StatusForbidden, gin.H{"error": "已启用共享目录白名单，取链请求必须提供 path"})
			return
		}
		if !isSharePathAllowed(cfg.System.ShareAllowedPaths, req.Path) {
			c.JSON(http.StatusForbidden, gin.H{"error": "路径不在允许共享的白名单范围内"})
			return
		}
		// Force path-based resolution under whitelist mode so a caller cannot pair a whitelisted path
		// with an unrelated pick_code pointing outside the allowed directories.
		req.PickCode = ""
	}
	if req.Path != "" {
		cleaned, ok := cleanSharePath(req.Path)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "非法路径"})
			return
		}
		req.Path = cleaned
	}

	if strings.TrimSpace(req.ClientIP) == "" {
		req.ClientIP = c.ClientIP()
	}
	if strings.TrimSpace(req.UserAgent) == "" {
		req.UserAgent = c.Request.UserAgent()
	}

	inst115, customStorage := resolveShareStorageTarget(cfg, req.InstanceID, req.Storage)
	forwardPayload := shareStreamResolveRequest{
		InstanceID:   inst115,
		Storage:      customStorage,
		PickCode:     req.PickCode,
		Path:         req.Path,
		UserKey:      strings.TrimSpace(req.UserKey),
		UserAgent:    strings.TrimSpace(req.UserAgent),
		ClientIP:     strings.TrimSpace(req.ClientIP),
		ForceRefresh: req.ForceRefresh,
	}

	bodyBytes, err := json.Marshal(forwardPayload)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "序列化请求失败"})
		return
	}

	endpoints := redir302AdminEndpoints(cfg)
	if len(endpoints) == 0 {
		c.JSON(http.StatusBadGateway, gin.H{"error": "302 播放服务不可用"})
		return
	}

	targetURL := strings.TrimRight(endpoints[0], "/") + "/admin/stream/resolve"
	ctx, cancel := context.WithTimeout(c.Request.Context(), shareStreamResolveTimeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "构造内部请求失败"})
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: shareStreamResolveTimeout}
	resp, err := client.Do(httpReq)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("连接 302 播放服务失败: %v", err)})
		return
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "读取 302 播放服务响应失败"})
		return
	}
	c.Data(resp.StatusCode, "application/json; charset=utf-8", respBody)
}
