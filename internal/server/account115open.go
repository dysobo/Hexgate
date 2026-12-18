package server

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/pluginhost"
)

var (
	open115OAuthStateMu sync.Mutex
	open115OAuthStates  = make(map[string]time.Time)

	open115AccountLockMu sync.Mutex
	open115AccountLocks  = make(map[string]*sync.Mutex)
)

func lockOpen115Account(key string) func() {
	key = strings.TrimSpace(key)
	if key == "" {
		key = "_default"
	}
	open115AccountLockMu.Lock()
	mu, ok := open115AccountLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		open115AccountLocks[key] = mu
	}
	open115AccountLockMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func issueOpen115OAuthState() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("生成 OAuth state 失败: %w", err)
	}
	state := hex.EncodeToString(buf)
	now := time.Now()
	open115OAuthStateMu.Lock()
	for k, exp := range open115OAuthStates {
		if now.After(exp) {
			delete(open115OAuthStates, k)
		}
	}
	open115OAuthStates[state] = now.Add(15 * time.Minute)
	open115OAuthStateMu.Unlock()
	return state, nil
}

func consumeOpen115OAuthState(state string) bool {
	state = strings.TrimSpace(state)
	if state == "" {
		return false
	}
	now := time.Now()
	open115OAuthStateMu.Lock()
	defer open115OAuthStateMu.Unlock()
	exp, ok := open115OAuthStates[state]
	delete(open115OAuthStates, state)
	return ok && now.Before(exp)
}

func save115OpenTokenToConfigWithExpiry(cfgPath, accountName, accessToken, refreshToken string, expiresIn, tokenObtainedAt int64) {
	err := gcfg.Update(cfgPath, func(cfg *gcfg.Config) error {
		for i := range cfg.Open115.Accounts {
			matched := accountName != "" && cfg.Open115.Accounts[i].Name == accountName
			matched = matched || accountName == "" && refreshToken != "" && cfg.Open115.Accounts[i].RefreshToken == refreshToken
			if matched {
				cfg.Open115.Accounts[i].AccessToken = accessToken
				if refreshToken != "" {
					cfg.Open115.Accounts[i].RefreshToken = refreshToken
				}
				if expiresIn > 0 {
					cfg.Open115.Accounts[i].ExpiresIn = expiresIn
				}
				if tokenObtainedAt > 0 {
					cfg.Open115.Accounts[i].TokenObtainedAt = tokenObtainedAt
				}
				break
			}
		}
		return nil
	})
	if err != nil {
		logger.Warnf("保存 115Open token 到配置文件失败: %v", err)
	}
}

func open115QRCodeToken(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "加载配置失败"})
		return
	}

	clientID := cfg.Open115.ClientID
	if clientID == "" {
		clientID = "100195135"
	}

	client, err := pluginhost.Default().EnsureClient(c.Request.Context(), "115")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}
	resp, err := client.StartAuthFlow(c.Request.Context(), "open_qrcode", map[string]any{"client_id": clientID})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"state": true,
		"data": gin.H{
			"uid":           resp.Result["uid"],
			"time":          resp.Result["time"],
			"qrcode":        resp.Result["qrcode"],
			"sign":          resp.Result["sign"],
			"code_verifier": resp.Result["code_verifier"],
		},
	})
}

func open115QRCodeStatus(c *gin.Context) {
	var req struct {
		UID          string `json:"uid"`
		CodeVerifier string `json:"code_verifier"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "请求格式错误"})
		return
	}

	if req.UID == "" || req.CodeVerifier == "" {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "缺少参数 uid/code_verifier"})
		return
	}

	cfg, _ := gcfg.Load(configPath)
	clientID := ""
	if cfg != nil {
		clientID = cfg.Open115.ClientID
	}
	if clientID == "" {
		clientID = "100195135"
	}

	client, err := pluginhost.Default().EnsureClient(c.Request.Context(), "115")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}
	resp, err := client.ExecutePluginAction(c.Request.Context(), "open_qrcode_status", map[string]any{
		"uid":           req.UID,
		"code_verifier": req.CodeVerifier,
		"client_id":     clientID,
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}

	if status, _ := resp.Data["status"].(string); status == "success" {
		c.JSON(http.StatusOK, gin.H{
			"state":  true,
			"status": "success",
			"data": gin.H{
				"access_token":  resp.Data["access_token"],
				"refresh_token": resp.Data["refresh_token"],
				"expires_in":    resp.Data["expires_in"],
				"open_id":       resp.Data["open_id"],
			},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"state":   true,
		"status":  "pending",
		"message": resp.Data["message"],
	})
}

func open115QRCodeResult(c *gin.Context) {
	var req struct {
		UID          string `json:"uid"`
		CodeVerifier string `json:"code_verifier"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "请求格式错误"})
		return
	}

	if req.UID == "" {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "缺少 uid"})
		return
	}

	cfg, _ := gcfg.Load(configPath)
	clientID := ""
	if cfg != nil {
		clientID = cfg.Open115.ClientID
	}
	if clientID == "" {
		clientID = "100195135"
	}

	client, err := pluginhost.Default().EnsureClient(c.Request.Context(), "115")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}
	resp, err := client.ExecutePluginAction(c.Request.Context(), "open_qrcode_status", map[string]any{
		"uid":           req.UID,
		"code_verifier": req.CodeVerifier,
		"client_id":     clientID,
	})
	if err != nil {
		hexlog.New("error", "115", "115open.qr_login_failed").
			Narrative("115 开放平台扫码登录失败").
			Error(err).
			Emit(store)
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}

	at, _ := resp.Data["access_token"].(string)
	if at == "" {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "尚未扫码或扫码未确认"})
		return
	}

	openID, _ := resp.Data["open_id"].(string)
	if openID != "" {
		hexlog.New("success", "115", "115open.qr_login_ok").
			Narrative("115 开放平台扫码登录成功（OpenID：%s）", openID).
			Group("凭证", hexlog.Mono("OpenID", openID)).
			Emit(store)
	} else {
		hexlog.New("success", "115", "115open.qr_login_ok").
			Narrative("115 开放平台扫码登录成功").
			Emit(store)
	}
	c.JSON(http.StatusOK, gin.H{
		"state": true,
		"data": gin.H{
			"access_token":  at,
			"refresh_token": resp.Data["refresh_token"],
			"expires_in":    resp.Data["expires_in"],
			"open_id":       resp.Data["open_id"],
		},
	})
}

func open115AccountInfo(c *gin.Context) {
	var req struct {
		AccountName     string `json:"account_name"`
		RefreshToken    string `json:"refresh_token"`
		AccessToken     string `json:"access_token"`
		ExpiresIn       int64  `json:"expires_in"`
		TokenObtainedAt int64  `json:"token_obtained_at"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}

	if req.RefreshToken == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 refresh_token"})
		return
	}

	unlockAccount := lockOpen115Account(req.AccountName)
	defer unlockAccount()

	cfg, _ := gcfg.Load(configPath)
	clientID := ""
	if cfg != nil {
		clientID = cfg.Open115.ClientID
	}
	if clientID == "" {
		clientID = "100195135"
	}

	client, err := pluginhost.Default().EnsureClient(c.Request.Context(), "115")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"error": err.Error()})
		return
	}
	resp, err := client.ExecutePluginAction(c.Request.Context(), "open_account_info", map[string]any{
		"account_name":      req.AccountName,
		"refresh_token":     req.RefreshToken,
		"access_token":      req.AccessToken,
		"expires_in":        req.ExpiresIn,
		"token_obtained_at": req.TokenObtainedAt,
		"client_id":         clientID,
	})
	if err != nil {
		errMsg := err.Error()
		hexlog.New("warn", "115", "115open.account_info_failed").
			Narrative("查询 115 开放平台账号「%s」信息失败", firstNonEmpty(req.AccountName, "默认")).
			Group("账号", hexlog.F("名称", firstNonEmpty(req.AccountName, "默认"))).
			Error(err).
			Emit(store)
		if strings.Contains(errMsg, "refresh token failed") || strings.Contains(errMsg, "refresh_token is empty") {
			c.JSON(http.StatusOK, gin.H{"error": "refresh_token 已过期或无效，请扫码重新登录"})
		} else if strings.Contains(errMsg, "get user info failed after refresh") {
			c.JSON(http.StatusOK, gin.H{"error": "access_token 已失效且刷新失败，请稍后重试"})
		} else {
			c.JSON(http.StatusOK, gin.H{"error": errMsg})
		}
		return
	}

	at, _ := resp.Data["access_token"].(string)
	rt, _ := resp.Data["refresh_token"].(string)
	tokenRefreshed, _ := resp.Data["token_refreshed"].(bool)
	var expIn int64
	if v, ok := resp.Data["expires_in"].(float64); ok {
		expIn = int64(v)
	}
	var obtainedAt int64
	if v, ok := resp.Data["token_obtained_at"].(float64); ok {
		obtainedAt = int64(v)
	}
	tokenChanged := tokenRefreshed ||
		(at != "" && at != req.AccessToken) ||
		(rt != "" && rt != req.RefreshToken)
	if tokenChanged {
		if obtainedAt <= 0 {
			obtainedAt = time.Now().Unix()
		}
		save115OpenTokenToConfigWithExpiry(configPath, req.AccountName, at, rt, expIn, obtainedAt)
	}

	hexlog.New("success", "115", "115open.account_info_ok").
		Narrative("已验证 115 开放平台账号「%s」（网盘昵称：%v）", firstNonEmpty(req.AccountName, "默认"), resp.Data["user_name"]).
		Group("账号", hexlog.F("名称", firstNonEmpty(req.AccountName, "默认")), hexlog.F("昵称", fmt.Sprintf("%v", resp.Data["user_name"]))).
		Emit(store)
	c.JSON(http.StatusOK, resp.Data)
}

func open115AuthorizeURL(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "加载配置失败"})
		return
	}

	clientID := cfg.Open115.ClientID
	if clientID == "" {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": "未配置 client_id，请先在 115 开放平台配置中填写 Client ID"})
		return
	}

	redirectURI := cfg.Open115.RedirectURI
	if redirectURI == "" {
		scheme := "http"
		if c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		redirectURI = fmt.Sprintf("%s://%s/api/115/open/callback", scheme, c.Request.Host)
	}

	state, err := issueOpen115OAuthState()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"state": false, "error": err.Error()})
		return
	}
	client, err := pluginhost.Default().EnsureClient(c.Request.Context(), "115")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}
	resp, err := client.ExecutePluginAction(c.Request.Context(), "open_authorize_url", map[string]any{
		"client_id":    clientID,
		"redirect_uri": redirectURI,
		"state":        state,
	})
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"state": false, "error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"state":         true,
		"authorize_url": resp.Data["authorize_url"],
		"redirect_uri":  redirectURI,
		"state_param":   state,
	})
}

func open115Callback(c *gin.Context) {
	code := c.Query("code")
	state := c.Query("state")
	errorMsg := c.Query("error")
	errorDesc := c.Query("error_description")

	if !consumeOpen115OAuthState(state) {
		c.Data(http.StatusBadRequest, "text/html; charset=utf-8", []byte(renderOAuthResultPage("授权失败", "授权失败: 无效或已过期的 state 参数，请重新发起授权", "", "")))
		return
	}

	if errorMsg != "" {
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(renderOAuthResultPage("授权失败", fmt.Sprintf("授权失败: %s - %s", errorMsg, errorDesc), "", "")))
		return
	}

	if code == "" {
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(renderOAuthResultPage("授权失败", "授权失败: 未获取到授权码", "", "")))
		return
	}

	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(renderOAuthResultPage("授权失败", fmt.Sprintf("加载配置失败: %v", err), "", "")))
		return
	}

	clientID := cfg.Open115.ClientID
	clientSecret := cfg.Open115.ClientSecret
	redirectURI := cfg.Open115.RedirectURI

	if redirectURI == "" {
		scheme := "http"
		if c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		redirectURI = fmt.Sprintf("%s://%s/api/115/open/callback", scheme, c.Request.Host)
	}

	if clientID == "" || clientSecret == "" {
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(renderOAuthResultPage("授权失败", "未配置 client_id 或 client_secret", "", "")))
		return
	}

	client, err := pluginhost.Default().EnsureClient(c.Request.Context(), "115")
	if err != nil {
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(renderOAuthResultPage("授权失败", fmt.Sprintf("获取 Token 失败: %v", err), "", "")))
		return
	}
	resp, err := client.ExecutePluginAction(c.Request.Context(), "open_callback", map[string]any{
		"client_id":     clientID,
		"client_secret": clientSecret,
		"code":          code,
		"redirect_uri":  redirectURI,
	})
	if err != nil {
		hexlog.New("error", "115", "115open.oauth_failed").
			Narrative("115 开放平台 OAuth 换取访问令牌失败").
			Error(err).
			Emit(store)
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(renderOAuthResultPage("授权失败", fmt.Sprintf("获取 Token 失败: %v", err), "", "")))
		return
	}

	accessToken, _ := resp.Data["access_token"].(string)
	refreshToken, _ := resp.Data["refresh_token"].(string)

	hexlog.New("success", "115", "115open.oauth_ok").
		Narrative("115 开放平台 OAuth 网页授权登录成功").
		Emit(store)

	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(renderOAuthResultPage(
		"授权成功",
		"授权成功！请复制以下 Token 到 Hexgate 管理面板的 115 开放平台配置中",
		accessToken, refreshToken)))
}

func renderOAuthResultPage(title, message, accessToken, refreshToken string) string {
	tokenHTML := ""
	if accessToken != "" || refreshToken != "" {
		if refreshToken != "" {
			tokenHTML += fmt.Sprintf(`<label>Refresh Token</label><div class="token-box">%s</div>`, html.EscapeString(refreshToken))
		}
		if accessToken != "" {
			tokenHTML += fmt.Sprintf(`<label>Access Token</label><div class="token-box">%s</div>`, html.EscapeString(accessToken))
		}
	}
	return fmt.Sprintf(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>%s</title>
<style>body{font-family:-apple-system,BlinkMacSystemFont,sans-serif;max-width:600px;margin:40px auto;padding:0 20px}
.token-box{background:#f5f5f5;border-radius:8px;padding:12px;margin:8px 0;word-break:break-all;font-family:monospace;font-size:14px;user-select:all}
label{font-weight:600;display:block;margin-top:12px;color:#555}</style></head>
<body><h2>%s</h2>%s</body></html>`, html.EscapeString(title), html.EscapeString(message), tokenHTML)
}
