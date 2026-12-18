package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/pluginhost"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

type folderBrowserDriver interface {
	LoginCheck() error
	ListFiles(ctx context.Context, dirID string) ([]vfs.File, error)
	GetFileByPath(ctx context.Context, path string) (*vfs.File, error)
}

type freshFolderBrowserDriver interface {
	GetFileByPathFresh(ctx context.Context, path string) (*vfs.File, error)
}

type folderItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

func qrcode115Token(c *gin.Context) {
	client, err := pluginhost.Default().EnsureClient(c.Request.Context(), "115")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}
	resp, err := client.StartAuthFlow(c.Request.Context(), "cookie_qrcode", map[string]any{"auto_complete": false})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"state": true,
		"data": gin.H{
			"sign": resp.Result["sign"],
			"time": resp.Result["time"],
			"uid":  resp.Result["uid"],
		},
	})
}

func qrcode115Status(c *gin.Context) {
	sign := c.Query("sign")
	timeStr := c.Query("time")
	uid := c.Query("uid")

	if sign == "" || timeStr == "" || uid == "" {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "缺少参数"})
		return
	}

	timeVal, err := strconv.ParseInt(timeStr, 10, 64)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "time 参数格式错误"})
		return
	}

	client, err := pluginhost.Default().EnsureClient(c.Request.Context(), "115")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}
	resp, err := client.ExecutePluginAction(c.Request.Context(), "cookie_qrcode_status", map[string]any{
		"uid":  uid,
		"sign": sign,
		"time": timeVal,
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"state": true,
		"data": gin.H{
			"status": resp.Data["status"],
		},
	})
}

func qrcode115Result(c *gin.Context) {
	var req struct {
		App         string `json:"app"`
		UID         string `json:"uid"`
		DisplayName string `json:"display_name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "请求格式错误"})
		return
	}

	if req.UID == "" {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "缺少 uid"})
		return
	}

	client, err := pluginhost.Default().EnsureClient(c.Request.Context(), "115")
	if err != nil {
		hexlog.New("error", "115", "115.qr_login_failed").
			Narrative("115 Cookie 扫码登录失败（无法连接 115 插件）").
			Group("登录", hexlog.F("客户端", firstNonEmpty(req.App, "默认")), hexlog.F("阶段", "连接 115 插件")).
			Error(err).
			Emit(store)
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}
	resp, err := client.ExecutePluginAction(c.Request.Context(), "cookie_qrcode_result", map[string]any{
		"app":          req.App,
		"uid":          req.UID,
		"display_name": req.DisplayName,
	})
	if err != nil {
		hexlog.New("error", "115", "115.qr_login_failed").
			Narrative("115 Cookie 扫码登录失败（获取登录凭证出错）").
			Group("登录", hexlog.F("客户端", firstNonEmpty(req.App, "默认")), hexlog.F("阶段", "获取登录凭证")).
			Error(err).
			Emit(store)
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}

	accountLabel := firstNonEmpty(fmt.Sprint(resp.Data["account_name"]), fmt.Sprint(resp.Data["user_name"]), req.DisplayName)
	if accountLabel == "<nil>" {
		accountLabel = ""
	}
	if accountLabel != "" {
		hexlog.New("success", "115", "115.qr_login_ok").
			Narrative("115 账号「%s」已通过扫码完成 Cookie 登录", accountLabel).
			Group("登录", hexlog.F("账号", accountLabel), hexlog.F("客户端", firstNonEmpty(req.App, "默认"))).
			Emit(store)
	} else {
		hexlog.New("success", "115", "115.qr_login_ok").
			Narrative("已通过扫码完成 115 Cookie 登录（客户端：%s）", firstNonEmpty(req.App, "默认")).
			Group("登录", hexlog.F("客户端", firstNonEmpty(req.App, "默认"))).
			Emit(store)
	}
	c.JSON(http.StatusOK, gin.H{
		"state": true,
		"data": gin.H{
			"cookie":       resp.Data["cookie"],
			"user_name":    resp.Data["user_name"],
			"account_name": resp.Data["account_name"],
		},
	})
}

func signIn115(c *gin.Context) {
	var req struct {
		CookieType string `json:"cookie_type"`
	}
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "请求格式错误"})
			return
		}
	}

	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"success": false, "error": "加载配置失败"})
		return
	}

	var activeCookies []gcfg.CookieEntry
	switch req.CookieType {
	case "main_cookies":
		activeCookies = cfg.ActiveCookies()
	case "guest_cookies":
		activeCookies = cfg.ActiveAllGuestCookies()
	default:
		activeCookies = cfg.ActiveAllCookies()
	}
	activeCookies = unique115SignInCookiesByUserID(activeCookies)
	if len(activeCookies) == 0 {
		c.JSON(http.StatusOK, gin.H{"success": false, "error": "没有可用的 Cookie"})
		return
	}

	var results []signInResult
	allSuccess := true

	for _, cookieEntry := range activeCookies {
		d, err := dualdriver.NewCookie115DualDriver(cookieEntry.Name, cookieEntry.Cookie, cfg.Cookies.QPS, "")
		if err != nil {
			hexlog.New("warn", "115", "115.signin_failed").
				Narrative("115 账号「%s」手动签到失败（初始化驱动出错）", cookieEntry.Name).
				Group("账号", hexlog.F("名称", cookieEntry.Name), hexlog.F("方式", "手动签到")).
				Error(err).
				Emit(store)
			results = append(results, signInResult{Name: cookieEntry.Name, Success: false, Error: err.Error()})
			allSuccess = false
			continue
		}

		result, err := d.SignIn(context.Background())
		if err != nil {
			hexlog.New("warn", "115", "115.signin_failed").
				Narrative("115 账号「%s」手动签到失败（签到接口请求异常）", cookieEntry.Name).
				Group("账号", hexlog.F("名称", cookieEntry.Name), hexlog.F("方式", "手动签到")).
				Error(err).
				Emit(store)
			results = append(results, signInResult{Name: cookieEntry.Name, Success: false, Error: err.Error()})
			allSuccess = false
			continue
		}

		if !result.Success {
			hexlog.New("warn", "115", "115.signin_failed").
				Narrative("115 账号「%s」手动签到未成功：%s", cookieEntry.Name, result.Msg).
				Group("账号", hexlog.F("名称", cookieEntry.Name), hexlog.F("返回信息", result.Msg)).
				Emit(store)
			results = append(results, signInResult{Name: cookieEntry.Name, Success: false, Error: result.Msg})
			allSuccess = false
			continue
		}

		hexlog.New("success", "115", "115.signin_ok").
			Narrative("115 账号「%s」手动签到成功：%s", cookieEntry.Name, result.Msg).
			Group("账号", hexlog.F("名称", cookieEntry.Name), hexlog.F("签到回执", result.Msg)).
			Emit(store)
		results = append(results, signInResult{
			Name:    cookieEntry.Name,
			Success: result.Success,
			Points:  result.Points,
			Msg:     result.Msg,
		})
	}

	if len(results) == 1 {
		r := results[0]
		if !r.Success {
			c.JSON(http.StatusOK, gin.H{"success": false, "error": r.Error})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"success": r.Success,
			"points":  r.Points,
			"msg":     r.Msg,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success":      allSuccess,
		"results":      results,
		"total_points": totalPoints(results),
		"msg":          fmt.Sprintf("签到完成: %d/%d 成功", countSuccess(results), len(results)),
	})
}

func cookie115AccountInfo(c *gin.Context) {
	var req struct {
		AccountName string `json:"account_name"`
		Cookie      string `json:"cookie"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}

	if strings.TrimSpace(req.Cookie) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 Cookie"})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()

	client, err := pluginhost.Default().EnsureClient(ctx, "115")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"error": err.Error()})
		return
	}
	resp, err := client.ExecutePluginAction(ctx, "cookie_account_info", map[string]any{
		"account_name": req.AccountName,
		"cookie":       req.Cookie,
	})
	if err != nil {
		hexlog.New("warn", "115", "115.account_info_failed").
			Narrative("查询 115 Cookie 账号「%s」信息失败", firstNonEmpty(req.AccountName, "未命名")).
			Group("账号", hexlog.F("名称", firstNonEmpty(req.AccountName, "未命名"))).
			Error(err).
			Emit(store)
		c.JSON(http.StatusOK, gin.H{"error": err.Error()})
		return
	}

	hexlog.New("success", "115", "115.account_info_ok").
		Narrative("已验证 115 Cookie 账号「%s」（网盘昵称：%v）", firstNonEmpty(req.AccountName, "未命名"), resp.Data["user_name"]).
		Group("账号", hexlog.F("名称", firstNonEmpty(req.AccountName, "未命名")), hexlog.F("昵称", fmt.Sprintf("%v", resp.Data["user_name"]))).
		Emit(store)
	c.JSON(http.StatusOK, resp.Data)
}

func list115Folders(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}

	requested := strings.TrimSpace(c.Query("driver_name"))
	if requested != "" {
		if storage := cfg.FindStoragePluginByName(requested); storage != nil && strings.EqualFold(strings.TrimSpace(storage.Name), requested) {
			listStorageFolders(c)
			return
		}
	}

	driverRefs := findFolderBrowserDriverRefs(cfg, requested)
	if len(driverRefs) == 0 {
		if requested == "" && cfg.FirstActiveStoragePlugin() != nil {
			listStorageFolders(c)
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "没有可用的 115 驱动"})
		return
	}

	primaryRef := driverRefs[0]
	primaryName := primaryRef.Name
	cacheKey := folderBrowserCacheKey(primaryRef)

	path := strings.Trim(strings.TrimSpace(c.Query("path")), "/")
	refresh := c.Query("refresh") == "1" || strings.EqualFold(c.Query("refresh"), "true")

	if !refresh {
		if folders, ok := loadFolderBrowserCache(cacheKey, primaryName, path); ok {
			c.JSON(http.StatusOK, gin.H{
				"path":        path,
				"id":          cachedDirID(cacheKey, primaryName, path),
				"driver_name": primaryName,
				"driver_type": "cookie",
				"folders":     folders,
				"cached":      true,
			})
			return
		}
	}

	ctx := c.Request.Context()
	var (
		drv        folderBrowserDriver
		driverName string
		driverType string
		current    *vfs.File
		files      []vfs.File
		lastErr    error
		lastStatus int
	)
	for _, ref := range driverRefs {
		candDrv, candName, candType := newFolderBrowserDriver(cfg, ref)
		if candDrv == nil {
			continue
		}
		candCacheKey := folderBrowserCacheKey(ref)
		if err := candDrv.LoginCheck(); err != nil {
			lastErr = fmt.Errorf("115 登录失败 [%s]: %v", candName, err)
			lastStatus = http.StatusBadGateway
			continue
		}
		candCurrent, err := resolveFolderForBrowser(ctx, candDrv, candCacheKey, candName, path, true)
		if err != nil {
			lastErr = fmt.Errorf("目录不存在: %v", err)
			lastStatus = http.StatusBadRequest
			continue
		}
		if candCurrent == nil || !candCurrent.IsDir() {
			c.JSON(http.StatusBadRequest, gin.H{"error": "当前路径不是文件夹"})
			return
		}
		candFiles, err := candDrv.ListFiles(ctx, candCurrent.ID)
		if err != nil {
			lastErr = fmt.Errorf("读取目录失败: %v", err)
			lastStatus = http.StatusBadGateway
			continue
		}
		drv = candDrv
		driverName = candName
		driverType = candType
		cacheKey = candCacheKey
		current = candCurrent
		files = candFiles
		lastErr = nil
		break
	}
	if drv == nil {
		if lastErr == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "没有可用的 115 驱动"})
			return
		}
		if lastStatus == 0 {
			lastStatus = http.StatusBadGateway
		}
		c.JSON(lastStatus, gin.H{"error": lastErr.Error()})
		return
	}

	folders := make([]folderItem, 0)
	cacheFolders := make([]database.RemoteFolderCache, 0)
	for _, f := range files {
		if !f.IsDir() {
			continue
		}
		childPath := f.Name
		if path != "" {
			childPath = path + "/" + f.Name
		}
		folders = append(folders, folderItem{
			ID:   f.ID,
			Name: f.Name,
			Path: childPath,
		})
		cacheFolders = append(cacheFolders, database.RemoteFolderCache{
			DriverName: cacheKey,
			DriverType: driverType,
			ParentPath: path,
			Path:       childPath,
			FolderID:   f.ID,
			Name:       f.Name,
		})
	}
	sort.Slice(folders, func(i, j int) bool {
		return strings.ToLower(folders[i].Name) < strings.ToLower(folders[j].Name)
	})

	saveFolderBrowserCache(database.RemoteDirCache{
		DriverName: cacheKey,
		DriverType: driverType,
		Path:       path,
		FolderID:   current.ID,
	}, cacheFolders)

	c.JSON(http.StatusOK, gin.H{
		"path":        path,
		"id":          current.ID,
		"driver_name": driverName,
		"driver_type": driverType,
		"folders":     folders,
		"cached":      false,
	})
}

func folderBrowserCacheKey(ref *gcfg.DualDriverRef) string {
	if ref == nil {
		return ""
	}
	if ref.Cookie != nil {
		if uid := cookie115UserID(ref.Cookie.Cookie); uid != "" {
			return "uid:" + uid
		}
		if name := strings.TrimSpace(ref.Cookie.Name); name != "" {
			return name
		}
	}
	return strings.TrimSpace(ref.Name)
}

func loadFolderBrowserCache(cacheKey, fallbackName, path string) ([]folderItem, bool) {
	if store == nil || store.DB == nil || store.RemoteFolders == nil {
		return nil, false
	}
	keys := []string{cacheKey}
	if fallbackName != "" && fallbackName != cacheKey {
		keys = append(keys, fallbackName)
	}
	for _, key := range keys {
		if key == "" {
			continue
		}
		if _, err := store.RemoteFolders.GetLoadedDir(store.DB, key, path); err != nil {
			continue
		}
		cachedFolders, err := store.RemoteFolders.ListChildren(store.DB, key, path)
		if err != nil || len(cachedFolders) == 0 {
			continue
		}
		folders := make([]folderItem, 0, len(cachedFolders))
		for _, f := range cachedFolders {
			folders = append(folders, folderItem{
				ID:   f.FolderID,
				Name: f.Name,
				Path: f.Path,
			})
		}
		return folders, true
	}
	return nil, false
}

func cachedDirID(cacheKey, fallbackName, path string) string {
	if path == "" {
		return "0"
	}
	if store == nil || store.DB == nil || store.RemoteFolders == nil {
		return ""
	}
	keys := []string{cacheKey}
	if fallbackName != "" && fallbackName != cacheKey {
		keys = append(keys, fallbackName)
	}
	for _, key := range keys {
		if key == "" {
			continue
		}
		if dir, err := store.RemoteFolders.GetLoadedDir(store.DB, key, path); err == nil {
			return dir.FolderID
		}
		if folder, err := store.RemoteFolders.GetFolderByPath(store.DB, key, path); err == nil {
			return folder.FolderID
		}
	}
	return ""
}

func resolveFolderForBrowser(ctx context.Context, drv folderBrowserDriver, cacheKey, fallbackName, path string, fresh bool) (*vfs.File, error) {
	if path == "" {
		return &vfs.File{ID: "0", IsDirFlag: 1, Name: "/"}, nil
	}
	if !fresh && store != nil && store.DB != nil && store.RemoteFolders != nil {
		keys := []string{cacheKey}
		if fallbackName != "" && fallbackName != cacheKey {
			keys = append(keys, fallbackName)
		}
		for _, key := range keys {
			if key == "" {
				continue
			}
			if dir, err := store.RemoteFolders.GetLoadedDir(store.DB, key, path); err == nil && dir.FolderID != "" {
				return &vfs.File{ID: dir.FolderID, IsDirFlag: 1, Name: pathBase(path)}, nil
			}
			if folder, err := store.RemoteFolders.GetFolderByPath(store.DB, key, path); err == nil && folder.FolderID != "" {
				return &vfs.File{ID: folder.FolderID, IsDirFlag: 1, Name: folder.Name}, nil
			}
		}
	}
	if freshDrv, ok := drv.(freshFolderBrowserDriver); ok {
		return freshDrv.GetFileByPathFresh(ctx, path)
	}
	return drv.GetFileByPath(ctx, path)
}

func saveFolderBrowserCache(dir database.RemoteDirCache, folders []database.RemoteFolderCache) {
	if store == nil || store.DB == nil || store.RemoteFolders == nil {
		return
	}
	if err := store.RemoteFolders.ReplaceChildren(store.DB, dir, folders); err != nil {
		hexlog.New("warn", "115", "115.dir_cache_failed").
			Narrative("写入 115 目录「%s」本地缓存失败", firstNonEmpty(dir.Path, "/")).
			Group("缓存", hexlog.F("驱动", firstNonEmpty(dir.DriverName, "默认")), hexlog.Mono("路径", firstNonEmpty(dir.Path, "/"))).
			Error(err).
			Emit(store)
	}
}

func pathBase(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 {
		return "/"
	}
	return parts[len(parts)-1]
}

func findFolderBrowserDriverRef(cfg *gcfg.Config, name string) *gcfg.DualDriverRef {
	refs := findFolderBrowserDriverRefs(cfg, name)
	if len(refs) == 0 {
		return nil
	}
	return refs[0]
}

// findFolderBrowserDriverRefs 返回用于目录浏览的有序主账号候选列表：
// 固定优先首个活跃主 Cookie（不再每次请求轮询切换驱动名导致缓存击穿），仅在失败时顺序故障转移。
func findFolderBrowserDriverRefs(cfg *gcfg.Config, name string) []*gcfg.DualDriverRef {
	if cfg == nil {
		return nil
	}
	trimmed := strings.TrimSpace(name)
	if trimmed != "" {
		// Exact active cookie match first, followed by same-UID active sibling cookies for failover.
		if acc := cfg.FindLogicalMain115Account(trimmed); acc != nil {
			refs := make([]*gcfg.DualDriverRef, 0, len(acc.Entries))
			seen := make(map[string]struct{}, len(acc.Entries))
			addEntry := func(entry gcfg.CookieEntry) {
				if strings.TrimSpace(entry.Cookie) == "" {
					return
				}
				if _, dup := seen[entry.Cookie]; dup {
					return
				}
				seen[entry.Cookie] = struct{}{}
				displayName := strings.TrimSpace(entry.Name)
				if displayName == "" {
					displayName = acc.Name
				}
				refs = append(refs, &gcfg.DualDriverRef{
					Name:   displayName,
					Cookie: &gcfg.CookieRef{Name: displayName, Cookie: entry.Cookie},
				})
			}
			// Prioritize the matched entry (which is exact-named if caller passed an exact cookie name).
			addEntry(acc.Entry)
			for _, entry := range acc.Entries {
				addEntry(entry)
			}
			return refs
		}
		return nil
	}

	refs := make([]*gcfg.DualDriverRef, 0, len(cfg.Cookies.MainCookies))
	for i := range cfg.Cookies.MainCookies {
		entry := &cfg.Cookies.MainCookies[i]
		if !entry.Enabled || strings.TrimSpace(entry.Cookie) == "" {
			continue
		}
		displayName := strings.TrimSpace(entry.Name)
		if displayName == "" {
			displayName = fmt.Sprintf("cookie#%d", i+1)
		}
		refs = append(refs, &gcfg.DualDriverRef{
			Name:   displayName,
			Cookie: &gcfg.CookieRef{Name: displayName, Cookie: entry.Cookie},
		})
	}
	return refs
}

func newFolderBrowserDriver(cfg *gcfg.Config, driverRef *gcfg.DualDriverRef) (folderBrowserDriver, string, string) {
	if driverRef != nil && driverRef.Cookie != nil {
		var qps float64
		if cfg != nil {
			qps = cfg.Cookies.QPS
		}
		dd, err := dualdriver.NewCookie115DualDriver(driverRef.Cookie.Name, driverRef.Cookie.Cookie, qps, "")
		if err != nil {
			return nil, "", ""
		}
		return dd, driverRef.Cookie.Name, "cookie"
	}
	return nil, "", ""
}

func countSuccess(results []signInResult) int {
	n := 0
	for _, r := range results {
		if r.Success {
			n++
		}
	}
	return n
}

func totalPoints(results []signInResult) int {
	n := 0
	for _, r := range results {
		if r.Success {
			n += r.Points
		}
	}
	return n
}

func unique115SignInCookiesByUserID(entries []gcfg.CookieEntry) []gcfg.CookieEntry {
	seen := map[string]bool{}
	out := entries[:0]
	for _, entry := range entries {
		userID := cookie115UserID(entry.Cookie)
		if userID != "" {
			if seen[userID] {
				continue
			}
			seen[userID] = true
		}
		out = append(out, entry)
	}
	return out
}

type signInResult struct {
	Name    string `json:"name"`
	Success bool   `json:"success"`
	Points  int    `json:"points"`
	Msg     string `json:"msg"`
	Error   string `json:"error,omitempty"`
}

func cookie115UserID(cookieHeader string) string {
	req := &http.Request{Header: http.Header{"Cookie": {cookieHeader}}}
	for _, cookie := range req.Cookies() {
		if strings.EqualFold(cookie.Name, "UID") {
			return normalize115UserID(cookie.Value)
		}
	}
	return ""
}

func normalize115UserID(value string) string {
	return strings.SplitN(strings.TrimSpace(value), "_", 2)[0]
}
