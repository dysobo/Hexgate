package server

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/playbackstate"
	"github.com/Qoo-330ml/Hexgate/internal/pluginhost"
	"github.com/Qoo-330ml/Hexgate/internal/subscription"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type resolvedServerDriver struct {
	Driver      *dualdriver.DualDriver
	Name        string
	StorageType string
}

func resolveServerDualDriver(cfg *gcfg.Config, requestedName string) (*resolvedServerDriver, error) {
	res, err := dualdriver.ResolveConfiguredDriver(cfg, requestedName, dualdriver.ResolveOptions{
		AllowDefault:  true,
		IsBusyAccount: playbackstate.HasActiveAccount,
	})
	if err != nil {
		return nil, err
	}
	return &resolvedServerDriver{
		Driver:      res.Driver,
		Name:        res.Name,
		StorageType: res.StorageType,
	}, nil
}

func extractStorageHost(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err == nil && parsed.Host != "" {
		return parsed.Host
	}
	if !strings.Contains(trimmed, "://") {
		if parsed2, err2 := url.Parse("http://" + trimmed); err2 == nil && parsed2.Host != "" {
			return parsed2.Host
		}
	}
	return ""
}

func extractStorageExtraAccount(extra map[string]any) string {
	if len(extra) == 0 {
		return ""
	}
	for _, key := range []string{"account", "account_name", "nickname", "username", "user", "phone", "mobile", "email"} {
		if raw, ok := extra[key]; ok {
			if s, ok := raw.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func buildPluginStorageAccountLabel(inst gcfg.PluginInstance) (string, string) {
	username := strings.TrimSpace(inst.Username)
	if username == "" {
		username = extractStorageExtraAccount(inst.Extra)
	}
	host := extractStorageHost(inst.BaseURL)
	if username != "" && host != "" {
		return username, fmt.Sprintf("%s @ %s", username, host)
	}
	if username != "" {
		return username, username
	}
	if host != "" {
		return "", host
	}
	if rp := strings.TrimSpace(inst.RootPath); rp != "" && rp != "/" {
		return "", rp
	}
	return "", ""
}

func build115AccountLabel(acc gcfg.Logical115Account) string {
	uid := strings.TrimSpace(acc.UID)
	if uid != "" {
		if acc.CookieCount > 1 {
			return fmt.Sprintf("UID %s · %d终端", uid, acc.CookieCount)
		}
		return fmt.Sprintf("UID %s", uid)
	}
	if acc.CookieCount > 1 {
		return fmt.Sprintf("%d个终端", acc.CookieCount)
	}
	return ""
}

func matchesResolvedDefaultStorage(defaultID, id, name string, aliases []string) bool {
	target := strings.TrimSpace(defaultID)
	if target == "" {
		return false
	}
	if strings.EqualFold(target, strings.TrimSpace(id)) || strings.EqualFold(target, strings.TrimSpace(name)) {
		return true
	}
	for _, alias := range aliases {
		if strings.EqualFold(target, strings.TrimSpace(alias)) {
			return true
		}
	}
	return false
}

func listConfiguredStorages(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	defaultStorageID := subscription.ResolveDefaultStorageID(cfg)
	type storageSummary struct {
		ID           string   `json:"id"`
		Name         string   `json:"name"`
		Type         string   `json:"type"`
		Enabled      bool     `json:"enabled"`
		BaseURL      string   `json:"base_url,omitempty"`
		RootPath     string   `json:"root_path,omitempty"`
		Username     string   `json:"username,omitempty"`
		UID          string   `json:"uid,omitempty"`
		CookieCount  int      `json:"cookie_count,omitempty"`
		AccountLabel string   `json:"account_label,omitempty"`
		IsDefault    bool     `json:"is_default,omitempty"`
		StreamMode   string   `json:"stream_mode,omitempty"`
		InsecureTLS  bool     `json:"insecure_tls,omitempty"`
		Aliases      []string `json:"aliases,omitempty"`
	}
	items := make([]storageSummary, 0, len(cfg.Plugins.Instances)+len(cfg.Cookies.MainCookies))
	seen := make(map[string]struct{})
	addItem := func(item storageSummary) {
		key := strings.ToLower(strings.TrimSpace(item.ID))
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(item.Name))
		}
		if key == "" {
			return
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		if nameKey := strings.ToLower(strings.TrimSpace(item.Name)); nameKey != "" {
			seen[nameKey] = struct{}{}
		}
		items = append(items, item)
	}
	for _, inst := range cfg.Plugins.Instances {
		if inst.NormalizedCategory() != "storage" {
			continue
		}
		id := strings.TrimSpace(inst.ID)
		name := strings.TrimSpace(inst.Name)
		if id == "" {
			id = name
		}
		if name == "" {
			name = id
		}
		username, accountLabel := buildPluginStorageAccountLabel(inst)
		addItem(storageSummary{
			ID:           id,
			Name:         name,
			Type:         inst.Type,
			Enabled:      inst.Enabled,
			BaseURL:      inst.BaseURL,
			RootPath:     inst.RootPath,
			Username:     username,
			AccountLabel: accountLabel,
			IsDefault:    inst.Enabled && matchesResolvedDefaultStorage(defaultStorageID, id, name, nil),
			StreamMode:   inst.StreamMode,
			InsecureTLS:  inst.InsecureTLS,
		})
	}
	for _, acc := range cfg.LogicalMain115Accounts() {
		addItem(storageSummary{
			ID:           acc.Name,
			Name:         acc.Name,
			Type:         "115",
			Enabled:      true,
			UID:          strings.TrimSpace(acc.UID),
			CookieCount:  acc.CookieCount,
			AccountLabel: build115AccountLabel(acc),
			IsDefault:    matchesResolvedDefaultStorage(defaultStorageID, acc.Name, acc.Name, acc.Aliases),
			Aliases:      acc.Aliases,
		})
	}
	c.JSON(http.StatusOK, gin.H{"storages": items})
}

func testConfiguredStorage(c *gin.Context) {
	var req gcfg.PluginInstance
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	pluginType := pluginhost.NormalizePluginType(req.Type)
	count, _, err := pluginhost.Default().TestEphemeralInstance(c.Request.Context(), vfsplugin.InstanceConfig{
		ID:          req.ID,
		Name:        req.Name,
		Type:        pluginType,
		Enabled:     req.Enabled,
		BaseURL:     req.BaseURL,
		RootPath:    req.RootPath,
		Username:    req.Username,
		Password:    req.Password,
		Token:       req.Token,
		StreamMode:  req.StreamMode,
		InsecureTLS: req.InsecureTLS,
		Extra:       req.Extra,
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("连接失败: %v", err)})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":           true,
		"name":         req.Name,
		"type":         pluginType,
		"root_entries": count,
	})
}

func listStorageFolders(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}
	driverName := strings.TrimSpace(c.Query("driver_name"))
	if driverName == "" {
		driverName = strings.TrimSpace(c.Query("storage"))
	}
	resolved, err := resolveServerDualDriver(cfg, driverName)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	reqPath := strings.Trim(strings.TrimSpace(c.Query("path")), "/")
	ctx := c.Request.Context()
	targetPath := "/"
	if reqPath != "" {
		targetPath = "/" + reqPath
	}
	current, err := resolved.Driver.GetFileByPath(ctx, targetPath)
	if err != nil || current == nil || !current.IsDir() {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("目录不存在: %v", err)})
		return
	}
	files, err := resolved.Driver.ListFiles(ctx, current.ID)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("读取目录失败: %v", err)})
		return
	}
	folders := make([]folderItem, 0)
	for _, f := range files {
		if !f.IsDir() {
			continue
		}
		childPath := f.Name
		if reqPath != "" {
			childPath = reqPath + "/" + f.Name
		}
		folders = append(folders, folderItem{
			ID:   f.ID,
			Name: f.Name,
			Path: childPath,
		})
	}
	sort.Slice(folders, func(i, j int) bool {
		return strings.ToLower(folders[i].Name) < strings.ToLower(folders[j].Name)
	})
	c.JSON(http.StatusOK, gin.H{
		"path":        reqPath,
		"id":          current.ID,
		"driver_name": resolved.Name,
		"driver_type": resolved.StorageType,
		"folders":     folders,
	})
}
