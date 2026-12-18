package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const (
	defaultBaseURL          = "https://m.dian115.com"
	defaultUserAgent        = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	defaultMinIntervalSec   = 2.5
	defaultMaxUnlocksPerMin = 4
	hardMaxUnlocksPerMin    = 6
	defaultRiskCooldownSec  = 60
	maxResponseBodyBytes    = 4 << 20 // 4 MiB
)

type portalPolicy struct {
	TurnstileEnabled bool   `json:"turnstile_enabled"`
	TurnstileSiteKey string `json:"turnstile_site_key"`
}

type portalUser struct {
	ID                int64  `json:"id"`
	Username          string `json:"username"`
	Nickname          string `json:"nickname"`
	Email             string `json:"email"`
	Points            int    `json:"points"`
	Role              string `json:"role"`
	VIP               bool   `json:"vip"`
	VIPUntil          string `json:"vip_until"`
	ConsecutiveSignin int    `json:"consecutive_signin"`
}

type portalMeResponse struct {
	Code        string     `json:"code"`
	Msg         string     `json:"msg"`
	User        portalUser `json:"user"`
	UnlockCount int        `json:"unlock_count"`
}

type portalTagDecoded struct {
	Resolution string `json:"resolution"`
	Source     string `json:"source"`
	VideoCodec string `json:"video_codec"`
	AudioCodec string `json:"audio_codec"`
	HDR        string `json:"hdr"`
	FrameRate  string `json:"frame_rate"`
	ChnSub     string `json:"chn_sub"`
}

type portalShare struct {
	ID                 flexInt64        `json:"id"`
	ResourceID         flexInt64        `json:"resource_id"`
	Status             flexString       `json:"status"`
	ShareKind          flexString       `json:"share_kind"`   // "115" | "offline"
	OfflineType        flexString       `json:"offline_type"` // "magnet" | "ed2k"
	UnlockCost         flexInt          `json:"unlock_cost"`
	IsUnlocked         flexBool         `json:"is_unlocked"`
	TotalSizeBytes     flexInt64        `json:"total_size_bytes"`
	TotalSizeHuman     flexString       `json:"total_size_human"`
	TitleOverride      flexString       `json:"title_override"`
	OfflineTitle       flexString       `json:"offline_title"`
	FileName           flexString       `json:"file_name"`
	ResourceTitle      flexString       `json:"resource_title"`
	Season             flexInt          `json:"season"`
	Seasons            flexIntSlice     `json:"seasons"`
	SeasonsCSV         flexString       `json:"seasons_csv"`
	Episodes           flexIntSlice     `json:"episodes"`
	EpisodeCount       flexInt          `json:"episode_count"`
	FileList           flexFileList     `json:"file_list"`
	FileExtension      flexString       `json:"file_extension"`
	SubtitleLabel      flexString       `json:"subtitle_label"`
	HasChineseSubtitle flexBool         `json:"has_chinese_subtitle"`
	CreatedAt          flexString       `json:"created_at"`
	TagDecoded         portalTagDecoded `json:"tag_decoded"`
	// Occasionally populated when already unlocked or inline
	URL115      flexString `json:"url_115"`
	URL         flexString `json:"url"`
	ShareCode   flexString `json:"share_code"`
	ReceiveCode flexString `json:"receive_code"`
}

type portalResource struct {
	ID            flexInt64  `json:"id"`
	Title         flexString `json:"title"`
	OriginalTitle flexString `json:"original_title"`
	MediaType     flexString `json:"media_type"`
	TMDBID        flexInt    `json:"tmdb_id"`
	IMDbID        flexString `json:"imdb_id"`
	Year          flexInt    `json:"year"`
}

type portalResourceDetailData struct {
	Resource         portalResource `json:"resource"`
	Shares           []portalShare  `json:"shares"`
	AvailableSeasons flexIntSlice   `json:"available_seasons"`
}

type portalResourceDetailResponse struct {
	Code             flexString                `json:"code"`
	Msg              flexString                `json:"msg"`
	Resource         portalResource            `json:"resource"`
	Shares           []portalShare             `json:"shares"`
	AvailableSeasons flexIntSlice              `json:"available_seasons"`
	Data             *portalResourceDetailData `json:"data,omitempty"`
}

type portalUnlockResult struct {
	URL         string
	ReceiveCode string
	ShareKind   string
	OfflineType string
	CostPoints  int
	Already     bool
	Owner       bool
}

type portalSigninResult struct {
	AlreadySigned     bool
	PointsDelta       int
	PointsBalance     int
	ConsecutiveSignin int
	Message           string
}

type dian115Client struct {
	baseURL    string
	userAgent  string
	httpClient *http.Client
	email      string
	password   string
	store      *stateStore

	minInterval      time.Duration
	maxUnlocksPerMin int
	riskCooldown     time.Duration
	nowFn            func() time.Time

	reqMu             sync.Mutex
	lastRequestAt     time.Time
	lastHandshakeAt   time.Time
	unlockTimestamps  []time.Time
	riskCooldownUntil time.Time
	riskCooldownMsg   string

	handshakeMu      sync.Mutex
	loginMu          sync.Mutex
	authMu           sync.Mutex
	hasManualToken   bool
	portalToken      string
	browserProof     string
	browserCookie    string
	privKey          *ecdsa.PrivateKey
	pubJWK           ecPublicJWK
	serverOffsetMs   int64
	sessionExpiresAt time.Time
	signWithQuery    bool
	lastKnownPoints  int
	hasKnownPoints   bool
}

func newDian115Client(baseURL, rawToken, email, password string, httpClient *http.Client, store *stateStore, minInterval time.Duration, maxUnlocksPerMin int) *dian115Client {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	if maxUnlocksPerMin <= 0 {
		maxUnlocksPerMin = defaultMaxUnlocksPerMin
	}
	if maxUnlocksPerMin > hardMaxUnlocksPerMin {
		maxUnlocksPerMin = hardMaxUnlocksPerMin
	}
	cleanEmail := strings.TrimSpace(email)
	cleanPass := strings.TrimSpace(password)
	tok := extractPortalToken(rawToken)
	hasManualToken := tok != ""
	if tok == "" && store != nil {
		tok = store.GetSavedAuthTokenFor(cleanEmail)
	}
	return &dian115Client{
		baseURL:          baseURL,
		userAgent:        defaultUserAgent,
		httpClient:       httpClient,
		email:            cleanEmail,
		password:         cleanPass,
		store:            store,
		hasManualToken:   hasManualToken,
		portalToken:      tok,
		minInterval:      minInterval,
		maxUnlocksPerMin: maxUnlocksPerMin,
		riskCooldown:     defaultRiskCooldownSec * time.Second,
		nowFn:            time.Now,
	}
}

func (c *dian115Client) authModeLabel() string {
	c.authMu.Lock()
	manual := c.hasManualToken
	c.authMu.Unlock()
	if manual {
		if c.email != "" && c.password != "" {
			return "Cookie 优先（已配邮箱密码备援）"
		}
		return "Cookie 登录"
	}
	if c.email != "" && c.password != "" {
		return "邮箱密码自动登录"
	}
	return "未配置认证"
}

func (c *dian115Client) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

// extractPortalToken accepts a raw JWT, "portal_token=<jwt>", "__Host-portal_token=<jwt>",
// or a full browser Cookie header string and extracts the portal_token value.
func extractPortalToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "cookie:") {
		s = strings.TrimSpace(s[len("cookie:"):])
	}
	if !strings.Contains(s, "=") {
		return s
	}
	parts := strings.Split(s, ";")
	var fallback string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		eq := strings.IndexByte(p, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(p[:eq])
		v := strings.Trim(strings.TrimSpace(p[eq+1:]), `"'`)
		if v == "" {
			continue
		}
		switch k {
		case "__Host-portal_token":
			return v
		case "portal_token":
			fallback = v
		}
	}
	return fallback
}

func (c *dian115Client) hasAuthMaterial() bool {
	c.authMu.Lock()
	defer c.authMu.Unlock()
	return c.portalToken != "" || (c.email != "" && c.password != "")
}

func (c *dian115Client) getLastKnownPoints() (int, bool) {
	c.authMu.Lock()
	defer c.authMu.Unlock()
	return c.lastKnownPoints, c.hasKnownPoints
}

func (c *dian115Client) setLastKnownPoints(pts int) {
	c.authMu.Lock()
	c.lastKnownPoints = pts
	c.hasKnownPoints = true
	c.authMu.Unlock()
}

func (c *dian115Client) adjustLastKnownPoints(delta int) {
	c.authMu.Lock()
	if c.hasKnownPoints {
		c.lastKnownPoints += delta
		if c.lastKnownPoints < 0 {
			c.lastKnownPoints = 0
		}
	}
	c.authMu.Unlock()
}

func (c *dian115Client) waitRequestSlot(ctx context.Context, isHandshake bool) error {
	c.reqMu.Lock()
	defer c.reqMu.Unlock()

	now := c.now()
	if now.Before(c.riskCooldownUntil) {
		rem := int(time.Until(c.riskCooldownUntil).Seconds())
		if rem < 1 {
			rem = 1
		}
		return vfsplugin.NewError(vfsplugin.ErrCodeRateLimited, "颠影风控冷却中（剩余约 %d 秒）：%s", rem, c.riskCooldownMsg)
	}

	if isHandshake {
		// Internal browser-challenge -> browser-session handshake mirrors immediate page-load JS calls.
		// Apply a light human-like pacing instead of blocking for the full minInterval per handshake step,
		// so cold-start searches don't blow past the active search timeout.
		if c.minInterval > 0 && !c.lastHandshakeAt.IsZero() {
			pace := 180 * time.Millisecond
			if c.minInterval < pace {
				pace = c.minInterval
			}
			jitter := time.Duration(rand.Int63n(int64(80*time.Millisecond) + 1))
			target := c.lastHandshakeAt.Add(pace + jitter)
			if wait := target.Sub(now); wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return vfsplugin.NewError(vfsplugin.ErrCodeCanceled, "请求已取消")
				case <-timer.C:
				}
			}
		}
		c.lastHandshakeAt = c.now()
		return nil
	}

	if c.minInterval > 0 && !c.lastRequestAt.IsZero() {
		jitter := time.Duration(0)
		if c.minInterval >= 500*time.Millisecond {
			// Add 0..20% positive jitter to avoid robotic fixed intervals.
			jitter = time.Duration(rand.Int63n(int64(c.minInterval/5) + 1))
		}
		target := c.lastRequestAt.Add(c.minInterval + jitter)
		if wait := target.Sub(now); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return vfsplugin.NewError(vfsplugin.ErrCodeCanceled, "请求已取消")
			case <-timer.C:
			}
		}
	}
	c.lastRequestAt = c.now()
	return nil
}

func (c *dian115Client) reserveUnlockSlot() error {
	c.reqMu.Lock()
	defer c.reqMu.Unlock()

	now := c.now()
	if now.Before(c.riskCooldownUntil) {
		rem := int(c.riskCooldownUntil.Sub(now).Seconds())
		if rem < 1 {
			rem = 1
		}
		return vfsplugin.NewError(vfsplugin.ErrCodeRateLimited, "颠影风控冷却中（剩余约 %d 秒），已暂停解锁", rem)
	}
	cutoff := now.Add(-time.Minute)
	kept := c.unlockTimestamps[:0]
	for _, ts := range c.unlockTimestamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	c.unlockTimestamps = kept
	if len(c.unlockTimestamps) >= c.maxUnlocksPerMin {
		return vfsplugin.NewError(vfsplugin.ErrCodeRateLimited, "颠影每分钟解锁频控触发（上限 %d 次/分），请稍后再试", c.maxUnlocksPerMin)
	}
	c.unlockTimestamps = append(c.unlockTimestamps, now)
	return nil
}

func (c *dian115Client) triggerRiskCooldown(reason string) {
	if c.riskCooldown <= 0 {
		return
	}
	c.reqMu.Lock()
	c.riskCooldownUntil = c.now().Add(c.riskCooldown)
	c.riskCooldownMsg = reason
	c.reqMu.Unlock()
}

func (c *dian115Client) invalidateBrowserSession() {
	c.authMu.Lock()
	c.browserProof = ""
	c.browserCookie = ""
	c.sessionExpiresAt = time.Time{}
	c.authMu.Unlock()
}

func (c *dian115Client) applyCommonHeaders(req *http.Request, refererPath string) {
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if refererPath == "" {
		refererPath = "/"
	}
	req.Header.Set("Referer", c.baseURL+refererPath)
	if req.Method == http.MethodPost || req.Method == http.MethodPut || req.Method == http.MethodPatch {
		req.Header.Set("Origin", c.baseURL)
	}
}

func (c *dian115Client) buildCookieHeader(portalTok, browserCookie string) string {
	var parts []string
	if portalTok != "" {
		parts = append(parts, "portal_token="+portalTok)
		parts = append(parts, "__Host-portal_token="+portalTok)
	}
	if browserCookie != "" {
		parts = append(parts, "__Host-portal_browser="+browserCookie)
	}
	return strings.Join(parts, "; ")
}

func (c *dian115Client) doRaw(ctx context.Context, req *http.Request) (int, []byte, http.Header, error) {
	return c.doRawWithMode(ctx, req, false)
}

func (c *dian115Client) doRawWithMode(ctx context.Context, req *http.Request, isHandshake bool) (int, []byte, http.Header, error) {
	if err := c.waitRequestSlot(ctx, isHandshake); err != nil {
		return 0, nil, nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, nil, vfsplugin.NewError(vfsplugin.ErrCodeCanceled, "请求取消: %v", err)
		}
		return 0, nil, nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "请求颠影失败: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return resp.StatusCode, nil, resp.Header, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "读取响应失败: %v", err)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		c.triggerRiskCooldown("HTTP 429 请求过于频繁")
		return resp.StatusCode, body, resp.Header, vfsplugin.NewError(vfsplugin.ErrCodeRateLimited, "颠影返回 HTTP 429，已进入风控冷却")
	}
	if resp.StatusCode == http.StatusForbidden {
		bodyLower := strings.ToLower(string(body))
		if strings.Contains(bodyLower, "cloudflare") || strings.Contains(bodyLower, "just a moment") || strings.Contains(bodyLower, "cf-mitigated") || !json.Valid(body) {
			c.triggerRiskCooldown("HTTP 403 Cloudflare/地区拦截")
			return resp.StatusCode, body, resp.Header, vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "颠影返回 HTTP 403（可能触发 Cloudflare 地区拦截，请确认已配置海外代理节点）")
		}
	}
	return resp.StatusCode, body, resp.Header, nil
}

func (c *dian115Client) GetPolicy(ctx context.Context) (*portalPolicy, error) {
	status, body, _, err := c.signedRequestRaw(ctx, http.MethodGet, "/api/portal/auth/policy", "/login", nil, false)
	if err != nil {
		return nil, err
	}
	var out portalPolicy
	_ = json.Unmarshal(body, &out)
	if status < 200 || status >= 300 {
		var env struct {
			Code string `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.Unmarshal(body, &env)
		detail := firstNonEmpty(env.Msg, env.Code)
		if detail != "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "获取颠影认证策略失败 (HTTP %d: %s)", status, detail)
		}
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "获取颠影认证策略失败 (HTTP %d)", status)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析颠影认证策略失败: %v", err)
	}
	return &out, nil
}

func (c *dian115Client) ensureBrowserSession(ctx context.Context) error {
	c.authMu.Lock()
	if c.browserProof != "" && c.browserCookie != "" && c.privKey != nil && c.now().Before(c.sessionExpiresAt) {
		c.authMu.Unlock()
		return nil
	}
	c.authMu.Unlock()

	c.handshakeMu.Lock()
	defer c.handshakeMu.Unlock()

	c.authMu.Lock()
	if c.browserProof != "" && c.browserCookie != "" && c.privKey != nil && c.now().Before(c.sessionExpiresAt) {
		c.authMu.Unlock()
		return nil
	}
	c.authMu.Unlock()

	// Step 1: GET /api/portal/auth/browser-challenge
	chalReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/portal/auth/browser-challenge", nil)
	if err != nil {
		return err
	}
	c.applyCommonHeaders(chalReq, "/me")
	status, body, _, err := c.doRawWithMode(ctx, chalReq, true)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "获取颠影 browser-challenge 失败 (HTTP %d)", status)
	}
	var chalResp struct {
		Code  string `json:"code"`
		Msg   string `json:"msg"`
		Proof string `json:"proof"`
		TTL   int    `json:"ttl"`
	}
	if err := json.Unmarshal(body, &chalResp); err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析 browser-challenge 失败: %v", err)
	}
	if strings.TrimSpace(chalResp.Proof) == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "browser-challenge 未返回 proof: %s", chalResp.Msg)
	}

	// Step 2: Generate ephemeral ECDSA P-256 keypair and POST /api/portal/auth/browser-session
	priv, pubJWK, err := generateBrowserKeyPair()
	if err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "生成 ECDSA 密钥失败: %v", err)
	}
	sessPayload, _ := json.Marshal(map[string]any{"public_jwk": pubJWK})
	sessReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/portal/auth/browser-session", bytes.NewReader(sessPayload))
	if err != nil {
		return err
	}
	c.applyCommonHeaders(sessReq, "/me")
	sessReq.Header.Set("Content-Type", "application/json")
	sessReq.Header.Set("X-Portal-Browser-Proof", chalResp.Proof)

	status, body, hdr, err := c.doRawWithMode(ctx, sessReq, true)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "建立颠影 browser-session 失败 (HTTP %d)", status)
	}
	var sessResp struct {
		Code         string `json:"code"`
		Msg          string `json:"msg"`
		ServerTimeMs int64  `json:"server_time_ms"`
		TTL          int    `json:"ttl"`
	}
	if err := json.Unmarshal(body, &sessResp); err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析 browser-session 失败: %v", err)
	}
	browserCookie := extractCookieFromSetCookie(hdr.Values("Set-Cookie"), "__Host-portal_browser")
	if browserCookie == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "browser-session 未返回 __Host-portal_browser Cookie")
	}

	now := c.now()
	var offsetMs int64
	if sessResp.ServerTimeMs > 0 {
		offsetMs = sessResp.ServerTimeMs - now.UnixMilli()
	}
	ttlSec := chalResp.TTL
	if sessResp.TTL > 0 && (ttlSec <= 0 || sessResp.TTL < ttlSec) {
		ttlSec = sessResp.TTL
	}
	if ttlSec <= 120 {
		ttlSec = 300
	}
	ttlDur := time.Duration(ttlSec-60) * time.Second
	if ttlDur < 60*time.Second {
		ttlDur = 60 * time.Second
	}

	c.authMu.Lock()
	c.browserProof = chalResp.Proof
	c.browserCookie = browserCookie
	c.privKey = priv
	c.pubJWK = pubJWK
	c.serverOffsetMs = offsetMs
	c.sessionExpiresAt = now.Add(ttlDur)
	c.authMu.Unlock()
	return nil
}

func extractCookieFromSetCookie(setCookies []string, targetName string) string {
	for _, sc := range setCookies {
		first := sc
		if idx := strings.IndexByte(first, ';'); idx >= 0 {
			first = first[:idx]
		}
		eq := strings.IndexByte(first, '=')
		if eq <= 0 {
			continue
		}
		if strings.TrimSpace(first[:eq]) == targetName {
			return strings.TrimSpace(first[eq+1:])
		}
	}
	return ""
}

func (c *dian115Client) loginWithCredentials(ctx context.Context) error {
	if c.email == "" || c.password == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "未配置登录邮箱与密码，请填写邮箱密码或在高级设置粘贴 portal_token Cookie")
	}
	pol, err := c.GetPolicy(ctx)
	if err != nil {
		return err
	}
	if pol.TurnstileEnabled {
		return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "颠影当前开启了 Turnstile 人机验证，无法使用邮箱密码自动登录，请在浏览器登录后于高级设置粘贴 portal_token Cookie")
	}
	status, body, hdr, err := c.signedRequestRaw(ctx, http.MethodPost, "/api/portal/auth/login", "/login", map[string]any{
		"email":    c.email,
		"password": c.password,
	}, false)
	if err != nil {
		return err
	}
	var resp struct {
		Code        string `json:"code"`
		Msg         string `json:"msg"`
		Token       string `json:"token"`
		PortalToken string `json:"portal_token"`
		Data        struct {
			Token       string `json:"token"`
			PortalToken string `json:"portal_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &resp)
	if status < 200 || status >= 300 || (resp.Code != "" && resp.Code != "ok") {
		return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "颠影邮箱登录失败 (HTTP %d): %s", status, firstNonEmpty(resp.Msg, resp.Code))
	}
	tok := extractCookieFromSetCookie(hdr.Values("Set-Cookie"), "__Host-portal_token")
	if tok == "" {
		tok = extractCookieFromSetCookie(hdr.Values("Set-Cookie"), "portal_token")
	}
	if tok == "" {
		tok = firstNonEmpty(resp.Token, resp.PortalToken, resp.Data.Token, resp.Data.PortalToken)
	}
	if tok == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "颠影登录成功但未提取到 portal_token")
	}
	c.authMu.Lock()
	c.portalToken = tok
	c.authMu.Unlock()
	if c.store != nil {
		c.store.SaveAuthTokenFor(c.email, tok)
	}
	return nil
}

func (c *dian115Client) relogin(ctx context.Context) error {
	if c.email == "" || c.password == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "当前未配置登录邮箱与密码，无法执行账号密码重登")
	}
	c.authMu.Lock()
	c.portalToken = ""
	c.hasManualToken = false
	c.authMu.Unlock()
	if c.store != nil {
		c.store.ClearAuthToken()
	}
	return c.loginWithCredentials(ctx)
}

func (c *dian115Client) ensureAuthToken(ctx context.Context) error {
	c.authMu.Lock()
	hasTok := c.portalToken != ""
	c.authMu.Unlock()
	if hasTok {
		return nil
	}
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.authMu.Lock()
	hasTok = c.portalToken != ""
	c.authMu.Unlock()
	if hasTok {
		return nil
	}
	return c.loginWithCredentials(ctx)
}

func (c *dian115Client) signedRequestRaw(ctx context.Context, method, pathWithQuery, refererPath string, payload any, requireAuth bool) (int, []byte, http.Header, error) {
	if requireAuth {
		if err := c.ensureAuthToken(ctx); err != nil {
			return 0, nil, nil, err
		}
	}

	retriedProof := false
	retriedQuerySig := false
	retriedAuth := false
	hasQuery := strings.Contains(pathWithQuery, "?")

	for {
		if err := c.ensureBrowserSession(ctx); err != nil {
			return 0, nil, nil, err
		}

		c.authMu.Lock()
		tok := c.portalToken
		proof := c.browserProof
		browserCookie := c.browserCookie
		priv := c.privKey
		offsetMs := c.serverOffsetMs
		includeQuery := c.signWithQuery
		c.authMu.Unlock()

		var bodyReader io.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				return 0, nil, nil, err
			}
			bodyReader = bytes.NewReader(b)
		}

		req, err := http.NewRequestWithContext(ctx, method, c.baseURL+pathWithQuery, bodyReader)
		if err != nil {
			return 0, nil, nil, err
		}
		c.applyCommonHeaders(req, refererPath)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookieHeader := c.buildCookieHeader(tok, browserCookie); cookieHeader != "" {
			req.Header.Set("Cookie", cookieHeader)
		}

		tsMs := c.now().UnixMilli() + offsetMs
		nonce, err := randomNonceB64URL(24)
		if err != nil {
			return 0, nil, nil, err
		}
		sig, err := signPortalRequestWithQuery(priv, method, pathWithQuery, tsMs, nonce, includeQuery)
		if err != nil {
			return 0, nil, nil, err
		}
		req.Header.Set("X-Portal-Browser-Proof", proof)
		req.Header.Set("X-Portal-Browser-Ts", strconv.FormatInt(tsMs, 10))
		req.Header.Set("X-Portal-Browser-Nonce", nonce)
		req.Header.Set("X-Portal-Browser-Sig", sig)

		status, body, hdr, err := c.doRaw(ctx, req)
		if err != nil {
			return status, body, hdr, err
		}

		var envelope struct {
			Code string `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.Unmarshal(body, &envelope)
		codeLower := strings.ToLower(strings.TrimSpace(envelope.Code))

		if hasQuery && (codeLower == "browser_sig_invalid" || codeLower == "browser_proof_invalid") && !retriedQuerySig {
			retriedQuerySig = true
			c.authMu.Lock()
			c.signWithQuery = !includeQuery
			c.authMu.Unlock()
			continue
		}
		if isBrowserProofError(codeLower) && !retriedProof {
			retriedProof = true
			c.invalidateBrowserSession()
			continue
		}
		if requireAuth && (status == http.StatusUnauthorized || isAuthTokenError(codeLower)) {
			if !retriedAuth && c.email != "" && c.password != "" {
				retriedAuth = true
				c.authMu.Lock()
				c.portalToken = ""
				c.authMu.Unlock()
				if c.store != nil {
					c.store.ClearAuthToken()
				}
				if lErr := c.loginWithCredentials(ctx); lErr == nil {
					continue
				} else {
					return status, body, hdr, lErr
				}
			}
			return status, body, hdr, vfsplugin.NewError(vfsplugin.ErrCodeAuth, "颠影登录态已失效（%s），请检查邮箱密码或在高级设置更新 portal_token Cookie", firstNonEmpty(envelope.Msg, envelope.Code, fmt.Sprintf("HTTP %d", status)))
		}
		return status, body, hdr, nil
	}
}

func isBrowserProofError(code string) bool {
	switch code {
	case "browser_proof_required", "browser_proof_invalid", "browser_session_required", "browser_session_invalid", "browser_sig_invalid":
		return true
	default:
		return false
	}
}

func isAuthTokenError(code string) bool {
	switch code {
	case "no_token", "unauthorized", "invalid_token", "token_revoked", "token_expired":
		return true
	default:
		return false
	}
}

func (c *dian115Client) GetMe(ctx context.Context) (*portalMeResponse, error) {
	status, body, _, err := c.signedRequestRaw(ctx, http.MethodGet, "/api/portal/me", "/me", nil, true)
	if err != nil {
		return nil, err
	}
	var out portalMeResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析 /api/portal/me 失败: %v", err)
	}
	if status < 200 || status >= 300 || (out.Code != "" && out.Code != "ok") {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "获取颠影账号信息失败 (HTTP %d): %s", status, firstNonEmpty(out.Msg, out.Code))
	}
	c.setLastKnownPoints(out.User.Points)
	return &out, nil
}

func (c *dian115Client) GetResourceDetail(ctx context.Context, mediaType string, tmdbID int, season int) (*portalResourceDetailResponse, error) {
	mt := normalizeMediaType(mediaType)
	if mt != "tv" {
		season = 0
	} else if season <= 0 {
		season = 1
	}
	key := encodeResourceKey("tmdb", mt, int64(tmdbID), season)
	path := "/api/portal/resource-detail?key=" + neturl.QueryEscape(key)
	referer := "/r/" + key

	status, body, _, err := c.signedRequestRaw(ctx, http.MethodGet, path, referer, nil, true)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return &portalResourceDetailResponse{Code: "ok", Shares: nil}, nil
	}
	var out portalResourceDetailResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析 resource-detail 失败 (HTTP %d): %v（片段：%s）", status, err, truncateBodySnippet(body, 180))
	}
	// Support responses wrapped under {"code":"ok","data":{"resource":...,"shares":[...]}}.
	if out.Data != nil {
		if len(out.Shares) == 0 && len(out.Data.Shares) > 0 {
			out.Shares = out.Data.Shares
		}
		if out.Resource.ID == 0 && out.Data.Resource.ID != 0 {
			out.Resource = out.Data.Resource
		} else if out.Resource.Title == "" && out.Data.Resource.Title != "" {
			out.Resource = out.Data.Resource
		}
		if len(out.AvailableSeasons) == 0 && len(out.Data.AvailableSeasons) > 0 {
			out.AvailableSeasons = out.Data.AvailableSeasons
		}
	}
	codeStr := strings.TrimSpace(string(out.Code))
	msgStr := strings.TrimSpace(string(out.Msg))
	if strings.EqualFold(codeStr, "not_found") {
		return &portalResourceDetailResponse{Code: "ok", Shares: nil}, nil
	}
	if status < 200 || status >= 300 || (codeStr != "" && !strings.EqualFold(codeStr, "ok")) {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "查询颠影资源失败 (HTTP %d): %s", status, firstNonEmpty(msgStr, codeStr, truncateBodySnippet(body, 120)))
	}
	return &out, nil
}

func (c *dian115Client) UnlockShare(ctx context.Context, shareID, resourceID int64) (*portalUnlockResult, error) {
	if shareID <= 0 {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "无效的颠影 share_id")
	}
	if err := c.reserveUnlockSlot(); err != nil {
		return nil, err
	}
	reqBody := map[string]any{
		"share_id": shareID,
	}
	if resourceID > 0 {
		reqBody["resource_id"] = resourceID
	}
	status, body, _, err := c.signedRequestRaw(ctx, http.MethodPost, "/api/portal/unlock", sharePagePath(shareID), reqBody, true)
	if err != nil {
		return nil, err
	}

	var raw struct {
		Code    string `json:"code"`
		Msg     string `json:"msg"`
		Already bool   `json:"already"`
		Owner   bool   `json:"owner"`
		Payload struct {
			URL115      string `json:"url_115"`
			URL         string `json:"url"`
			ShareCode   string `json:"share_code"`
			ReceiveCode string `json:"receive_code"`
			ShareKind   string `json:"share_kind"`
			OfflineType string `json:"offline_type"`
			Magnet      string `json:"magnet"`
			ED2K        string `json:"ed2k"`
		} `json:"payload"`
		Unlock struct {
			CostPoints int  `json:"cost_points"`
			Already    bool `json:"already"`
			Owner      bool `json:"owner"`
			IsUnlocked bool `json:"is_unlocked"`
		} `json:"unlock"`
		// Fallback top-level fields in case server flattens payload
		URL115      string `json:"url_115"`
		URL         string `json:"url"`
		ShareCode   string `json:"share_code"`
		ReceiveCode string `json:"receive_code"`
		CostPoints  int    `json:"cost_points"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析颠影解锁响应失败: %v", err)
	}
	if status < 200 || status >= 300 || (raw.Code != "" && raw.Code != "ok") {
		codeLower := strings.ToLower(strings.TrimSpace(raw.Code))
		if strings.Contains(codeLower, "point") || strings.Contains(codeLower, "balance") {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "颠影积分不足: %s", firstNonEmpty(raw.Msg, raw.Code))
		}
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "颠影解锁失败 (HTTP %d): %s", status, firstNonEmpty(raw.Msg, raw.Code))
	}

	resolvedURL, receiveCode := normalizeUnlockedLink(
		firstNonEmpty(raw.Payload.URL115, raw.Payload.URL, raw.Payload.Magnet, raw.Payload.ED2K, raw.URL115, raw.URL),
		firstNonEmpty(raw.Payload.ShareCode, raw.ShareCode),
		firstNonEmpty(raw.Payload.ReceiveCode, raw.ReceiveCode),
	)
	if resolvedURL == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "颠影解锁成功但未返回有效分享/离线链接")
	}

	already := raw.Already || raw.Owner || raw.Unlock.Already || raw.Unlock.Owner || raw.Unlock.IsUnlocked
	cost := raw.Unlock.CostPoints
	if cost == 0 {
		cost = raw.CostPoints
	}
	if already && cost < 0 {
		cost = 0
	}
	if cost > 0 {
		c.adjustLastKnownPoints(-cost)
	}

	return &portalUnlockResult{
		URL:         resolvedURL,
		ReceiveCode: receiveCode,
		ShareKind:   strings.ToLower(strings.TrimSpace(raw.Payload.ShareKind)),
		OfflineType: strings.ToLower(strings.TrimSpace(raw.Payload.OfflineType)),
		CostPoints:  cost,
		Already:     already,
		Owner:       raw.Owner || raw.Unlock.Owner,
	}, nil
}

func (c *dian115Client) Signin(ctx context.Context, mode string) (*portalSigninResult, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "lucky" {
		mode = "normal"
	}
	status, body, _, err := c.signedRequestRaw(ctx, http.MethodPost, "/api/portal/signin", "/me/signin", map[string]any{
		"mode": mode,
	}, true)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Code              string `json:"code"`
		Msg               string `json:"msg"`
		Points            int    `json:"points"`
		Reward            int    `json:"reward"`
		PointsDelta       int    `json:"points_delta"`
		Balance           int    `json:"balance"`
		PointsBalance     int    `json:"points_balance"`
		ConsecutiveSignin int    `json:"consecutive_signin"`
		Streak            int    `json:"streak"`
		User              *struct {
			Points            int `json:"points"`
			ConsecutiveSignin int `json:"consecutive_signin"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析颠影签到响应失败: %v", err)
	}
	codeLower := strings.ToLower(strings.TrimSpace(resp.Code))
	if codeLower == "already_signed" || strings.Contains(resp.Msg, "已签到") {
		return &portalSigninResult{
			AlreadySigned: true,
			Message:       firstNonEmpty(resp.Msg, "今日已签到"),
		}, nil
	}
	if status < 200 || status >= 300 || (resp.Code != "" && resp.Code != "ok") {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "颠影签到失败 (HTTP %d): %s", status, firstNonEmpty(resp.Msg, resp.Code))
	}

	delta := resp.PointsDelta
	if delta == 0 {
		delta = resp.Reward
	}
	if delta == 0 && resp.User != nil {
		delta = resp.Points
	}
	balance := resp.PointsBalance
	if balance == 0 {
		balance = resp.Balance
	}
	if balance == 0 && resp.User != nil {
		balance = resp.User.Points
	}
	streak := resp.ConsecutiveSignin
	if streak == 0 {
		streak = resp.Streak
	}
	if streak == 0 && resp.User != nil {
		streak = resp.User.ConsecutiveSignin
	}
	if balance > 0 {
		c.setLastKnownPoints(balance)
	} else if delta > 0 {
		c.adjustLastKnownPoints(delta)
	}

	msg := firstNonEmpty(resp.Msg, "签到成功")
	if delta > 0 {
		msg = fmt.Sprintf("签到成功（+%d 积分）", delta)
	}
	return &portalSigninResult{
		AlreadySigned:     false,
		PointsDelta:       delta,
		PointsBalance:     balance,
		ConsecutiveSignin: streak,
		Message:           msg,
	}, nil
}

func normalizeUnlockedLink(rawURL, shareCode, receiveCode string) (string, string) {
	u := strings.TrimSpace(rawURL)
	rc := strings.TrimSpace(receiveCode)
	sc := strings.TrimSpace(shareCode)

	if u == "" && sc != "" {
		u = "https://115cdn.com/s/" + sc
		if rc != "" {
			u += "?password=" + neturl.QueryEscape(rc)
		}
		return u, rc
	}
	if u != "" && rc == "" {
		if parsed, err := neturl.Parse(u); err == nil && parsed != nil {
			q := parsed.Query()
			rc = firstNonEmpty(q.Get("password"), q.Get("pwd"), q.Get("receive_code"))
		}
	}
	if u != "" && rc != "" && (strings.Contains(u, "115.com/s/") || strings.Contains(u, "115cdn.com/s/") || strings.Contains(u, "anxia.com/s/")) {
		if !strings.Contains(strings.ToLower(u), "password=") {
			sep := "?"
			if strings.Contains(u, "?") {
				sep = "&"
			}
			u = u + sep + "password=" + neturl.QueryEscape(rc)
		}
	}
	return u, rc
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
