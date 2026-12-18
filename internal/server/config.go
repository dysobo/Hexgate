package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/pluginhost"
)

const configRevisionHeader = "X-Hexgate-Config-Revision"

func writeConfigRevisionHeaders(c *gin.Context, revision string) {
	rev := gcfg.NormalizeRevision(revision)
	if rev == "" {
		return
	}
	c.Header(configRevisionHeader, rev)
	c.Header("ETag", `"`+rev+`"`)
}

func getConfig(c *gin.Context) {
	cfg, rev, err := gcfg.LoadWithRevision(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	normalizeGuestCookieBindings(cfg)
	writeConfigRevisionHeaders(c, rev)
	c.JSON(http.StatusOK, gin.H{"data": cfg, "revision": rev})
}

func reloadCaddyConfig() {
	if err := EnsureCaddyfile(CaddyfileOptions{
		ConfigPath: configPath,
	}); err != nil {
		logger.Warnf("确保 Caddyfile 存在失败: %v", err)
	}
	reloadCaddy()
}

func reloadCaddy() {
	binPath := findCaddyBin()
	if binPath == "" {
		logger.Debugf("caddy 未找到，跳过 Caddy 热重载")
		return
	}
	caddyfilePath := filepath.Dir(configPath) + "/Caddyfile"
	cmd := exec.Command(binPath, "reload", "--config", caddyfilePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		logger.Warnf("重载 Caddy 失败: %v, 输出: %s", err, string(out))
		return
	}
	logger.Infof("Caddy 已重载")
}

func findCaddyBin() string {
	if p := os.Getenv("CADDY_BIN"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("caddy"); err == nil {
		return p
	}
	for _, p := range []string{"/usr/local/bin/caddy", "./caddy"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func putConfig(c *gin.Context) {
	var req struct {
		Data     gcfg.Config `json:"data"`
		Revision string      `json:"revision,omitempty"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	normalizeGuestCookieBindings(&req.Data)
	// HexPool sharing scope is locked to configured 115 STRM task paths.
	req.Data.HexPool.PublishDriver = ""
	req.Data.HexPool.PublishMode = ""
	req.Data.HexPool.PublishDirs = nil

	expectedRev := strings.TrimSpace(c.GetHeader(configRevisionHeader))
	if expectedRev == "" {
		expectedRev = strings.TrimSpace(c.GetHeader("If-Match"))
	}
	if expectedRev == "" {
		expectedRev = strings.TrimSpace(req.Revision)
	}

	newRev, currentRev, err := gcfg.SaveIfMatch(configPath, &req.Data, expectedRev)
	if errors.Is(err, gcfg.ErrConfigRevisionConflict) {
		writeConfigRevisionHeaders(c, currentRev)
		c.JSON(http.StatusPreconditionFailed, gin.H{
			"error":    "配置已在其他页面或终端被修改，请刷新最新配置后再保存",
			"code":     "CONFIG_REVISION_CONFLICT",
			"revision": currentRev,
		})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	writeConfigRevisionHeaders(c, newRev)
	c.JSON(http.StatusOK, gin.H{"message": "配置已保存", "data": req.Data, "revision": newRev})
	PublishServerEvent("config", map[string]any{"revision": newRev})
	PublishServerEvent("dashboard", map[string]any{"source": "config"})
	afterConfigSavedWG.Add(1)
	go func(cfg gcfg.Config) {
		defer afterConfigSavedWG.Done()
		afterConfigSaved(cfg)
	}(req.Data)
}

var (
	afterConfigSavedMu sync.Mutex
	afterConfigSavedWG sync.WaitGroup
)

func afterConfigSaved(cfg gcfg.Config) {
	afterConfigSavedMu.Lock()
	defer afterConfigSavedMu.Unlock()

	if locationService != nil {
		locationService.UpdateConfig(cfg.IPLocation)
	}
	reconcile115BindingGenerations(&cfg)
	reconcilePluginInstances(context.Background(), cfg)
	if cfg.Cookies.DailyBudget > 0 {
		names := make([]string, 0, len(cfg.ActiveAllCookies()))
		for _, c := range cfg.ActiveAllCookies() {
			if strings.TrimSpace(c.Name) != "" {
				names = append(names, strings.TrimSpace(c.Name))
			}
		}
		if len(names) > 0 {
			if client, err := pluginhost.Default().EnsureClient(context.Background(), "115"); err == nil {
				_, _ = client.ExecutePluginAction(context.Background(), "set_daily_budget", map[string]any{
					"account_names": names,
					"daily_budget":  cfg.Cookies.DailyBudget,
				})
			}
		}
	}
	if watcher != nil {
		watcher.Reload()
	}
	reloadEmbyStrmWatcher()
	reloadEmbySessionMonitor()
	reloadHexPoolManager()
	reloadCronScheduler()
	reloadStrmLifeEventPoller()
	reloadCaddyConfig()
	if store != nil {
		hexlog.New("success", "system", "config.saved").
			Narrative("系统配置已保存并热生效").
			Group("操作", hexlog.F("来源", "管理面板")).
			Emit(store)
	}
	syncWeChatWorkMenus(cfg)
}

func testConfigProxy(c *gin.Context) {
	var req struct {
		Proxy string `json:"proxy"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}

	proxyAddr := strings.TrimSpace(req.Proxy)
	if proxyAddr == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请先填写代理地址"})
		return
	}

	proxyURL, err := url.Parse(proxyAddr)
	if err != nil || proxyURL.Scheme == "" || proxyURL.Host == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "代理地址格式无效，请填写完整地址，例如 http://127.0.0.1:7890"})
		return
	}

	targetURL := "https://api.themoviedb.org/3/configuration"
	client := &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
		},
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	start := time.Now()
	resp, err := client.Do(httpReq)
	latency := time.Since(start)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{
			"error":   err.Error(),
			"proxy":   proxyAddr,
			"target":  targetURL,
			"latency": latency.Milliseconds(),
		})
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	c.JSON(http.StatusOK, gin.H{
		"proxy":       proxyAddr,
		"target":      targetURL,
		"latency":     latency.Milliseconds(),
		"status_code": resp.StatusCode,
	})
}
