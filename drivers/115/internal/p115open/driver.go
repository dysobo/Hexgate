package p115open

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/httpx"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

var log *zap.SugaredLogger

func init() {
	encCfg := zap.NewDevelopmentEncoderConfig()
	encCfg.EncodeTime = func(t time.Time, enc zapcore.PrimitiveArrayEncoder) {
		enc.AppendString(t.Local().Format("2006-01-02 15:04:05"))
	}
	encCfg.EncodeLevel = func(l zapcore.Level, enc zapcore.PrimitiveArrayEncoder) {
		enc.AppendString(fmt.Sprintf("%-5s", l.CapitalString()))
	}
	encCfg.ConsoleSeparator = "  "
	core := zapcore.NewCore(zapcore.NewConsoleEncoder(encCfg), zapcore.AddSync(os.Stderr), zap.NewAtomicLevelAt(zapcore.InfoLevel))
	log = zap.New(core, zap.AddCaller()).Named("p115open").Sugar()
}

func formatOpenExpiresIn(sec int64) string {
	if sec <= 0 {
		return "未知"
	}
	return (time.Duration(sec) * time.Second).String()
}

func formatOpenQRStatus(status int) string {
	switch status {
	case 0:
		return "等待扫码"
	case 1:
		return "已扫码待确认"
	case 2:
		return "已确认登录"
	case -2:
		return "已取消或过期"
	default:
		return fmt.Sprintf("未知状态(%d)", status)
	}
}

func formatOpenBytes(bytes int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
		tb = 1024 * gb
	)
	switch {
	case bytes >= tb:
		return fmt.Sprintf("%.2f TB", float64(bytes)/float64(tb))
	case bytes >= gb:
		return fmt.Sprintf("%.2f GB", float64(bytes)/float64(gb))
	case bytes >= mb:
		return fmt.Sprintf("%.1f MB", float64(bytes)/float64(mb))
	case bytes >= kb:
		return fmt.Sprintf("%.1f KB", float64(bytes)/float64(kb))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

func formatOpenUnixDate(ts int64) string {
	if ts <= 0 {
		return "无"
	}
	return time.Unix(ts, 0).Local().Format("2006-01-02")
}

func SetLogger(l *zap.SugaredLogger) { log = l }

func generateCodeVerifier() string {
	b := make([]byte, 64)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func deriveCodeChallenge(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.StdEncoding.EncodeToString(h[:])
}

const (
	apiBaseURL   = "https://proapi.115.com"
	apiAuthURL   = "https://passportapi.115.com"
	apiQRCodeURL = "https://qrcodeapi.115.com"

	defaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"

	apiAuthDeviceCode  = apiAuthURL + "/open/authDeviceCode"
	apiQRCodeStatus    = apiQRCodeURL + "/get/status/"
	apiCodeToToken     = apiAuthURL + "/open/deviceCodeToToken"
	apiRefreshToken    = apiAuthURL + "/open/refreshToken"
	apiAuthorize       = apiAuthURL + "/open/authorize"
	apiAuthCodeToToken = apiAuthURL + "/open/authCodeToToken"

	apiQRCodeAuthDeviceCode = apiQRCodeURL + "/open/authDeviceCode"
	apiQRCodePrompt         = apiQRCodeURL + "/api/2.0/prompt.php"
	apiQRCodeConfirm        = apiQRCodeURL + "/api/2.0/slogin.php"
	apiQRCodeCodeToToken    = apiQRCodeURL + "/open/deviceCodeToToken"

	apiUserInfo      = apiBaseURL + "/open/user/info"
	apiGetFiles      = apiBaseURL + "/open/ufile/files"
	apiGetFolderInfo = apiBaseURL + "/open/folder/get_info"
	apiMkdir         = apiBaseURL + "/open/folder/add"
	apiDownURL       = apiBaseURL + "/open/ufile/downurl"
	apiVideoPlay     = apiBaseURL + "/open/video/play"
	apiCopy          = apiBaseURL + "/open/ufile/copy"
	apiMove          = apiBaseURL + "/open/ufile/move"
	apiDelete        = apiBaseURL + "/open/ufile/delete"
	apiSearch        = apiBaseURL + "/open/ufile/search"
	apiUpdate        = apiBaseURL + "/open/ufile/update"
	apiUploadToken   = apiBaseURL + "/open/upload/get_token"
	apiUploadInit    = apiBaseURL + "/open/upload/init"
	apiUploadResume  = apiBaseURL + "/open/upload/resume"
)

type Driver115Open struct {
	clientID        string
	accessToken     string
	refreshToken    string
	expiresIn       int64
	tokenObtainedAt int64
	tokenRefreshed  bool
	userID          string
	userName        string
	accountName     string
	httpClient      *http.Client
	mu              sync.RWMutex
	refreshMu       sync.Mutex
	lastRefreshTime time.Time
	onTokenRefresh  func(accessToken, refreshToken string)
}

// apiRequestTimeout 是 115 Open API 单次请求的整体超时，保持既有 30s 语义。
const apiRequestTimeout = 30 * time.Second

// newAPIHTTPClient 构造 115 Open 专用 client：
// 复用 internal/httpx 的共享连接池（含 ResponseHeaderTimeout 等 transport 调优），
// 但保留本驱动原有的 30s 整体超时，避免请求时长语义发生变化。
func newAPIHTTPClient() *http.Client {
	return &http.Client{Transport: httpx.Default().Transport, Timeout: apiRequestTimeout}
}

func NewDriver115Open(clientID, refreshToken, accessToken string) *Driver115Open {
	d := &Driver115Open{
		clientID:     clientID,
		refreshToken: refreshToken,
		accessToken:  accessToken,
		httpClient:   newAPIHTTPClient(),
	}
	return d
}

func NewDriver115OpenWithExpiry(clientID, refreshToken, accessToken string, expiresIn int64, tokenObtainedAt int64) *Driver115Open {
	d := &Driver115Open{
		clientID:        clientID,
		refreshToken:    refreshToken,
		accessToken:     accessToken,
		expiresIn:       expiresIn,
		tokenObtainedAt: tokenObtainedAt,
		httpClient:      newAPIHTTPClient(),
	}
	return d
}

func (d *Driver115Open) SetOnTokenRefresh(fn func(accessToken, refreshToken string)) {
	d.onTokenRefresh = fn
}

func (d *Driver115Open) SetAccountName(name string) { d.accountName = name }

func (d *Driver115Open) GetAccountName() string { return d.accountName }

func (d *Driver115Open) InitClients(clientID, refreshToken, accessToken string) {
	d.clientID = clientID
	d.refreshToken = refreshToken
	d.accessToken = accessToken
}

func (d *Driver115Open) LoginCheck() error {
	d.mu.RLock()
	rt := d.refreshToken
	at := d.accessToken
	d.mu.RUnlock()
	if rt == "" {
		log.Warnf("115 开放平台登录校验失败：缺少 refresh_token")
		return fmt.Errorf("refresh_token is empty")
	}
	if at == "" {
		if err := d.refreshAccessToken(context.Background()); err != nil {
			log.Errorf("115 开放平台刷新访问令牌失败：%v", err)
			return fmt.Errorf("refresh access token failed: %w", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	info, err := d.getUserInfo(ctx)
	if err != nil {
		log.Warnf("115 开放平台当前令牌校验失败，尝试刷新令牌：%v", err)
		if refreshErr := d.refreshAccessToken(context.Background()); refreshErr != nil {
			log.Errorf("115 开放平台刷新访问令牌失败：%v", refreshErr)
			return fmt.Errorf("get user info failed: %w (refresh also failed: %v)", err, refreshErr)
		}
		ctx2, cancel2 := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel2()
		info, err = d.getUserInfo(ctx2)
		if err != nil {
			log.Errorf("115 开放平台刷新令牌后获取用户信息失败：%v", err)
			return fmt.Errorf("get user info failed after refresh: %w", err)
		}
	}
	d.mu.Lock()
	d.userID = fmt.Sprintf("%d", info.Data.UserID)
	d.userName = info.Data.UserName
	uid := d.userID
	uname := d.userName
	d.mu.Unlock()
	log.Infof("115 开放平台登录校验通过：用户「%s」（ID %s）", uname, uid)
	return nil
}

func (d *Driver115Open) GetUserID() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.userID
}

func (d *Driver115Open) GetUserName() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.userName
}

func (d *Driver115Open) GetRefreshToken() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.refreshToken
}

func (d *Driver115Open) GetAccessToken() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.accessToken
}

func (d *Driver115Open) GetTokenObtainedAt() int64 {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.tokenObtainedAt
}

// TokenRefreshed reports whether this driver instance refreshed its OAuth token via /open/refreshToken.
func (d *Driver115Open) TokenRefreshed() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.tokenRefreshed
}

func (d *Driver115Open) Close() error {
	if d == nil || d.httpClient == nil {
		return nil
	}
	if tr, ok := d.httpClient.Transport.(*http.Transport); ok && tr != nil {
		tr.CloseIdleConnections()
	}
	return nil
}

func (d *Driver115Open) GetExpiresIn() int64 {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.expiresIn
}

func (d *Driver115Open) isTokenExpiringSoon() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.tokenObtainedAt <= 0 || d.expiresIn <= 0 {
		return false
	}
	elapsed := time.Now().Unix() - d.tokenObtainedAt
	remaining := d.expiresIn - elapsed
	return remaining < 300
}

func (d *Driver115Open) authRequest(ctx context.Context, method, urlStr string, body io.Reader) ([]byte, error) {
	var bodyBytes []byte
	if body != nil {
		// 请求体整份读入内存后重试，同样需要有界读取。
		var err error
		bodyBytes, err = httpx.ReadAllLimited(body, httpx.MaxResponseBytes)
		if err != nil {
			return nil, err
		}
	}
	return d.authRequestWithRetry(ctx, method, urlStr, bodyBytes, 1)
}

func (d *Driver115Open) authRequestWithRetry(ctx context.Context, method, urlStr string, bodyBytes []byte, maxRetry int) ([]byte, error) {
	start := time.Now()

	d.mu.RLock()
	emptyToken := strings.TrimSpace(d.accessToken) == ""
	hasRefresh := strings.TrimSpace(d.refreshToken) != ""
	d.mu.RUnlock()

	if emptyToken {
		if !hasRefresh {
			return nil, fmt.Errorf("refresh_token is empty")
		}
		if err := d.refreshAccessToken(ctx); err != nil {
			return nil, fmt.Errorf("refresh access token failed: %w", err)
		}
	} else if d.isTokenExpiringSoon() {
		if err := d.refreshAccessToken(ctx); err != nil {
			log.Warnf("115 开放平台账号「%s」主动刷新令牌失败：%v", d.accountName, err)
		}
	}

	d.mu.RLock()
	token := d.accessToken
	d.mu.RUnlock()

	var body io.Reader
	if bodyBytes != nil {
		body = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(ctx, method, urlStr, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", defaultUserAgent)

	log.Debugf("115 开放平台请求 %s %s（账号 %s）", method, truncateLogURL(urlStr), d.accountName)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		logOpenAPIEvent(method, urlStr, 0, time.Since(start), false, err.Error(), d.accountName)
		log.Errorf("115 开放平台请求失败 %s %s（账号 %s）：%v", method, truncateLogURL(urlStr), d.accountName, err)
		return nil, err
	}
	defer resp.Body.Close()

	data, err := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	if err != nil {
		logOpenAPIEvent(method, urlStr, resp.StatusCode, time.Since(start), false, err.Error(), d.accountName)
		log.Errorf("115 开放平台读取响应失败 %s %s（账号 %s）：%v", method, truncateLogURL(urlStr), d.accountName, err)
		return nil, err
	}

	var apiR apiResp
	if err := json.Unmarshal(data, &apiR); err == nil {
		if isTokenExpired(&apiR) {
			log.Warnf("115 开放平台访问令牌已过期，刷新后重试 %s %s（code=%d，账号 %s）", method, truncateLogURL(urlStr), apiR.Code, d.accountName)
			if maxRetry <= 0 {
				logOpenAPIEvent(method, urlStr, resp.StatusCode, time.Since(start), false, "token expired, max retry exceeded", d.accountName)
				return nil, fmt.Errorf("token expired, max retry exceeded")
			}
			if refreshErr := d.refreshAccessToken(ctx); refreshErr != nil {
				logOpenAPIEvent(method, urlStr, resp.StatusCode, time.Since(start), false, "token expired and refresh failed: "+refreshErr.Error(), d.accountName)
				return nil, fmt.Errorf("token expired and refresh failed: %w", refreshErr)
			}
			log.Infof("115 开放平台刷新令牌后重试 %s %s（账号 %s）", method, truncateLogURL(urlStr), d.accountName)
			return d.authRequestWithRetry(ctx, method, urlStr, bodyBytes, maxRetry-1)
		}
	}

	isSuccess := resp.StatusCode >= 200 && resp.StatusCode < 400
	errMsg := ""
	if !isSuccess {
		errMsg = string(data)
		if len(errMsg) > 500 {
			errMsg = errMsg[:500]
		}
		log.Warnf("115 开放平台接口异常 %s %s（HTTP %d，账号 %s）：%s", method, truncateLogURL(urlStr), resp.StatusCode, d.accountName, errMsg)
	} else {
		log.Debugf("115 开放平台请求完成 %s %s（HTTP %d，账号 %s）", method, truncateLogURL(urlStr), resp.StatusCode, d.accountName)
	}
	logOpenAPIEvent(method, urlStr, resp.StatusCode, time.Since(start), isSuccess, errMsg, d.accountName)

	return data, nil
}

func buildMultipartForm(form map[string]string) ([]byte, string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range form {
		if err := writer.WriteField(key, value); err != nil {
			return nil, "", err
		}
	}
	contentType := writer.FormDataContentType()
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), contentType, nil
}

func (d *Driver115Open) authRequestForm(ctx context.Context, method, urlStr string, form map[string]string) ([]byte, error) {
	return d.authRequestFormWithUA(ctx, method, urlStr, form, "", 1)
}

func (d *Driver115Open) authRequestFormWithUA(ctx context.Context, method, urlStr string, form map[string]string, userAgent string, maxRetry int) ([]byte, error) {
	start := time.Now()
	if userAgent == "" {
		userAgent = defaultUserAgent
	}

	if d.isTokenExpiringSoon() {
		if err := d.refreshAccessToken(ctx); err != nil {
			log.Warnf("115 开放平台账号「%s」主动刷新令牌失败：%v", d.accountName, err)
		}
	}

	d.mu.RLock()
	token := d.accessToken
	d.mu.RUnlock()

	formBody, contentType, err := buildMultipartForm(form)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, method, urlStr, bytes.NewReader(formBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", userAgent)

	log.Debugf("115 开放平台表单请求 %s %s（账号 %s）", method, truncateLogURL(urlStr), d.accountName)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		logOpenAPIEvent(method, urlStr, 0, time.Since(start), false, err.Error(), d.accountName)
		log.Errorf("115 开放平台表单请求失败 %s %s（账号 %s）：%v", method, truncateLogURL(urlStr), d.accountName, err)
		return nil, err
	}
	defer resp.Body.Close()

	data, err := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	if err != nil {
		logOpenAPIEvent(method, urlStr, resp.StatusCode, time.Since(start), false, err.Error(), d.accountName)
		log.Errorf("115 开放平台表单读取响应失败 %s %s（账号 %s）：%v", method, truncateLogURL(urlStr), d.accountName, err)
		return nil, err
	}

	var apiR apiResp
	if err := json.Unmarshal(data, &apiR); err == nil {
		if isTokenExpired(&apiR) {
			log.Warnf("115 开放平台表单令牌已过期，刷新后重试 %s %s（code=%d，账号 %s）", method, truncateLogURL(urlStr), apiR.Code, d.accountName)
			if maxRetry <= 0 {
				logOpenAPIEvent(method, urlStr, resp.StatusCode, time.Since(start), false, "token expired, max retry exceeded", d.accountName)
				return nil, fmt.Errorf("token expired, max retry exceeded")
			}
			if refreshErr := d.refreshAccessToken(ctx); refreshErr != nil {
				logOpenAPIEvent(method, urlStr, resp.StatusCode, time.Since(start), false, "token expired and refresh failed: "+refreshErr.Error(), d.accountName)
				return nil, fmt.Errorf("token expired and refresh failed: %w", refreshErr)
			}
			log.Infof("115 开放平台刷新令牌后重试表单 %s %s（账号 %s）", method, truncateLogURL(urlStr), d.accountName)
			return d.authRequestFormWithUA(ctx, method, urlStr, form, userAgent, maxRetry-1)
		}
	}

	isSuccess := resp.StatusCode >= 200 && resp.StatusCode < 400
	errMsg := ""
	if !isSuccess {
		errMsg = string(data)
		if len(errMsg) > 500 {
			errMsg = errMsg[:500]
		}
		log.Warnf("115 开放平台表单请求异常 %s %s（HTTP %d，账号 %s）：%s", method, truncateLogURL(urlStr), resp.StatusCode, d.accountName, errMsg)
	} else {
		log.Debugf("115 开放平台表单请求完成 %s %s（HTTP %d，账号 %s）", method, truncateLogURL(urlStr), resp.StatusCode, d.accountName)
	}
	logOpenAPIEvent(method, urlStr, resp.StatusCode, time.Since(start), isSuccess, errMsg, d.accountName)

	return data, nil
}

func (d *Driver115Open) noAuthRequest(ctx context.Context, method, urlStr string, body io.Reader) ([]byte, error) {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, method, urlStr, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", defaultUserAgent)

	log.Debugf("115 开放平台无鉴权请求 %s %s（账号 %s）", method, truncateLogURL(urlStr), d.accountName)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		logOpenAPIEvent(method, urlStr, 0, time.Since(start), false, err.Error(), d.accountName)
		log.Errorf("115 开放平台无鉴权请求失败 %s %s（账号 %s）：%v", method, truncateLogURL(urlStr), d.accountName, err)
		return nil, err
	}
	defer resp.Body.Close()

	data, err := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	isSuccess := err == nil && resp.StatusCode >= 200 && resp.StatusCode < 400
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
		log.Errorf("115 开放平台无鉴权读取响应失败 %s %s（账号 %s）：%v", method, truncateLogURL(urlStr), d.accountName, err)
	} else if !isSuccess {
		errMsg = string(data)
		if len(errMsg) > 500 {
			errMsg = errMsg[:500]
		}
		log.Warnf("115 开放平台无鉴权请求异常 %s %s（HTTP %d，账号 %s）：%s", method, truncateLogURL(urlStr), resp.StatusCode, d.accountName, errMsg)
	} else {
		log.Debugf("115 开放平台无鉴权请求完成 %s %s（HTTP %d，账号 %s）", method, truncateLogURL(urlStr), resp.StatusCode, d.accountName)
	}
	logOpenAPIEvent(method, urlStr, resp.StatusCode, time.Since(start), isSuccess, errMsg, d.accountName)

	return data, err
}

func isTokenExpired(r *apiResp) bool {
	if r.Code == int64(401) || r.Code == int64(99) {
		return true
	}
	if r.Code >= 40100 && r.Code < 40200 {
		return true
	}
	return r.Code >= 40100000 && r.Code < 40200000
}

func (d *Driver115Open) refreshAccessToken(ctx context.Context) error {
	d.refreshMu.Lock()
	defer d.refreshMu.Unlock()

	d.mu.RLock()
	lastRefresh := d.lastRefreshTime
	rt := d.refreshToken
	cid := d.clientID
	d.mu.RUnlock()

	if !lastRefresh.IsZero() && time.Since(lastRefresh) < 30*time.Second {
		log.Infof("115 开放平台账号「%s」跳过令牌刷新（距上次刷新仅 %v，最小间隔 30s）", d.accountName, time.Since(lastRefresh).Round(time.Second))
		return nil
	}

	if rt == "" {
		log.Errorf("115 开放平台账号「%s」刷新令牌失败：缺少 refresh_token", d.accountName)
		return fmt.Errorf("refresh_token is empty")
	}

	start := time.Now()
	log.Infof("115 开放平台账号「%s」开始刷新访问令牌", d.accountName)

	formData := url.Values{}
	formData.Set("refresh_token", rt)
	if cid != "" {
		formData.Set("client_id", cid)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", apiRefreshToken, strings.NewReader(formData.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		logOpenAPIEvent("POST", apiRefreshToken, 0, time.Since(start), false, err.Error(), d.accountName)
		log.Errorf("115 开放平台账号「%s」刷新令牌请求失败：%v", d.accountName, err)
		return fmt.Errorf("refresh token request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	if err != nil {
		logOpenAPIEvent("POST", apiRefreshToken, resp.StatusCode, time.Since(start), false, err.Error(), d.accountName)
		log.Errorf("115 开放平台账号「%s」读取令牌响应失败：%v", d.accountName, err)
		return fmt.Errorf("read refresh token response failed: %w", err)
	}

	var result refreshTokenResp
	if err := json.Unmarshal(body, &result); err != nil {
		logOpenAPIEvent("POST", apiRefreshToken, resp.StatusCode, time.Since(start), false, "parse failed: "+err.Error(), d.accountName)
		log.Errorf("115 开放平台账号「%s」解析令牌响应失败：%v", d.accountName, err)
		return fmt.Errorf("parse refresh token response failed: %w", err)
	}

	if !result.IsOk() {
		logOpenAPIEvent("POST", apiRefreshToken, resp.StatusCode, time.Since(start), false, fmt.Sprintf("code=%d, msg=%s", result.Code, result.GetMsg()), d.accountName)
		log.Warnf("115 开放平台账号「%s」刷新令牌被拒绝（code=%d）：%s", d.accountName, result.Code, result.GetMsg())
		return fmt.Errorf("refresh token failed: code=%d, msg=%s", result.Code, result.GetMsg())
	}
	if strings.TrimSpace(result.Data.AccessToken) == "" {
		logOpenAPIEvent("POST", apiRefreshToken, resp.StatusCode, time.Since(start), false, "empty access_token in refresh response", d.accountName)
		log.Warnf("115 开放平台账号「%s」刷新令牌返回空 access_token", d.accountName)
		return fmt.Errorf("refresh token failed: empty access_token")
	}

	logOpenAPIEvent("POST", apiRefreshToken, resp.StatusCode, time.Since(start), true, "", d.accountName)
	log.Infof("115 开放平台账号「%s」访问令牌已刷新（有效期 %s）", d.accountName, formatOpenExpiresIn(result.Data.ExpiresIn))

	d.mu.Lock()
	d.accessToken = result.Data.AccessToken
	d.expiresIn = result.Data.ExpiresIn
	d.tokenObtainedAt = time.Now().Unix()
	d.tokenRefreshed = true
	if strings.TrimSpace(result.Data.RefreshToken) != "" {
		d.refreshToken = result.Data.RefreshToken
	}
	effectiveRT := d.refreshToken
	d.lastRefreshTime = time.Now()
	d.mu.Unlock()

	if d.onTokenRefresh != nil {
		d.onTokenRefresh(result.Data.AccessToken, effectiveRT)
	}

	return nil
}

func (d *Driver115Open) AuthDeviceCode(ctx context.Context) (*authDeviceCodeResp, error) {
	clientID := d.clientID
	if clientID == "" {
		clientID = "100195135"
	}

	codeVerifier := generateCodeVerifier()
	codeChallenge := deriveCodeChallenge(codeVerifier)

	formData := url.Values{}
	formData.Set("client_id", clientID)
	formData.Set("code_challenge", codeChallenge)
	formData.Set("code_challenge_method", "sha256")

	start := time.Now()
	log.Infof("115 开放平台账号「%s」正在申请扫码设备码", d.accountName)

	req, err := http.NewRequestWithContext(ctx, "POST", apiAuthDeviceCode, strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		logOpenAPIEvent("POST", apiAuthDeviceCode, 0, time.Since(start), false, err.Error(), d.accountName)
		log.Errorf("115 开放平台账号「%s」申请扫码设备码失败：%v", d.accountName, err)
		return nil, fmt.Errorf("auth device code request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	if err != nil {
		logOpenAPIEvent("POST", apiAuthDeviceCode, resp.StatusCode, time.Since(start), false, err.Error(), d.accountName)
		return nil, err
	}

	var result authDeviceCodeResp
	if err := json.Unmarshal(body, &result); err != nil {
		logOpenAPIEvent("POST", apiAuthDeviceCode, resp.StatusCode, time.Since(start), false, "parse failed: "+err.Error(), d.accountName)
		log.Errorf("115 开放平台账号「%s」解析扫码设备码响应失败：%v", d.accountName, err)
		return nil, fmt.Errorf("parse auth device code response failed: %w", err)
	}

	if !result.IsOk() {
		logOpenAPIEvent("POST", apiAuthDeviceCode, resp.StatusCode, time.Since(start), false, fmt.Sprintf("code=%d, msg=%s", result.Code, result.GetMsg()), d.accountName)
		log.Errorf("115 开放平台账号「%s」申请扫码设备码被拒绝（code=%d）：%s", d.accountName, result.Code, result.GetMsg())
		return nil, fmt.Errorf("auth device code failed: code=%d, msg=%s", result.Code, result.GetMsg())
	}

	logOpenAPIEvent("POST", apiAuthDeviceCode, resp.StatusCode, time.Since(start), true, "", d.accountName)
	result.CodeVerifier = codeVerifier
	log.Infof("115 开放平台账号「%s」已获取扫码设备码（UID %s）", d.accountName, result.Data.UID)

	return &result, nil
}

func defaultCookieCodeVerifier() string {
	return strings.Repeat("0", 64)
}

func defaultCookieCodeChallenge() string {
	sum := md5.Sum([]byte(defaultCookieCodeVerifier()))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func (d *Driver115Open) noAuthFormRequest(ctx context.Context, urlStr string, form url.Values) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", urlStr, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	body, err := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

func (d *Driver115Open) cookieGetRequest(ctx context.Context, urlStr, cookie string, query url.Values) ([]byte, int, error) {
	if len(query) > 0 {
		if strings.Contains(urlStr, "?") {
			urlStr += "&" + query.Encode()
		} else {
			urlStr += "?" + query.Encode()
		}
	}

	req, err := http.NewRequestWithContext(ctx, "GET", urlStr, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", defaultUserAgent)
	req.Header.Set("Cookie", cookie)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	body, err := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

func (d *Driver115Open) LoginWithCookie(ctx context.Context, cookie string) (*codeToTokenResp, error) {
	if strings.TrimSpace(cookie) == "" {
		return nil, fmt.Errorf("cookie is empty")
	}

	clientID := d.clientID
	if clientID == "" {
		clientID = "100195125"
	}

	codeVerifier := defaultCookieCodeVerifier()
	authForm := url.Values{}
	authForm.Set("client_id", clientID)
	authForm.Set("code_challenge", defaultCookieCodeChallenge())
	authForm.Set("code_challenge_method", "md5")

	start := time.Now()
	log.Infof("115 开放平台账号「%s」通过 Cookie 申请扫码设备码", d.accountName)

	body, statusCode, err := d.noAuthFormRequest(ctx, apiQRCodeAuthDeviceCode, authForm)
	if err != nil {
		logOpenAPIEvent("POST", apiQRCodeAuthDeviceCode, statusCode, time.Since(start), false, err.Error(), d.accountName)
		return nil, fmt.Errorf("cookie auth device code request failed: %w", err)
	}

	var authResult cookieAuthDeviceCodeResp
	if err := json.Unmarshal(body, &authResult); err != nil {
		logOpenAPIEvent("POST", apiQRCodeAuthDeviceCode, statusCode, time.Since(start), false, "parse failed: "+err.Error(), d.accountName)
		return nil, fmt.Errorf("parse cookie auth device code response failed: %w", err)
	}
	if !authResult.IsOk() || authResult.Data.UID == "" {
		msg := authResult.GetMsg()
		logOpenAPIEvent("POST", apiQRCodeAuthDeviceCode, statusCode, time.Since(start), false, fmt.Sprintf("code=%d, msg=%s", authResult.Code, msg), d.accountName)
		return nil, fmt.Errorf("cookie auth device code failed: code=%d, msg=%s", authResult.Code, msg)
	}
	logOpenAPIEvent("POST", apiQRCodeAuthDeviceCode, statusCode, time.Since(start), true, "", d.accountName)

	if err := d.cookieQRCodeAction(ctx, "GET", apiQRCodePrompt, cookie, authResult.Data.UID); err != nil {
		return nil, err
	}
	if err := d.cookieQRCodeAction(ctx, "GET", apiQRCodeConfirm, cookie, authResult.Data.UID); err != nil {
		return nil, err
	}

	tokenForm := url.Values{}
	tokenForm.Set("uid", authResult.Data.UID)
	tokenForm.Set("code_verifier", codeVerifier)

	start = time.Now()
	log.Infof("115 开放平台账号「%s」通过 Cookie 换取访问令牌", d.accountName)
	body, statusCode, err = d.noAuthFormRequest(ctx, apiQRCodeCodeToToken, tokenForm)
	if err != nil {
		logOpenAPIEvent("POST", apiQRCodeCodeToToken, statusCode, time.Since(start), false, err.Error(), d.accountName)
		return nil, fmt.Errorf("cookie code to token request failed: %w", err)
	}

	var result codeToTokenResp
	if err := json.Unmarshal(body, &result); err != nil {
		logOpenAPIEvent("POST", apiQRCodeCodeToToken, statusCode, time.Since(start), false, "parse failed: "+err.Error(), d.accountName)
		return nil, fmt.Errorf("parse cookie code to token response failed: %w", err)
	}
	if !result.IsOk() || result.Data.AccessToken == "" {
		msg := result.GetMsg()
		logOpenAPIEvent("POST", apiQRCodeCodeToToken, statusCode, time.Since(start), false, fmt.Sprintf("code=%d, msg=%s", result.Code, msg), d.accountName)
		return nil, fmt.Errorf("cookie code to token failed: code=%d, msg=%s", result.Code, msg)
	}

	logOpenAPIEvent("POST", apiQRCodeCodeToToken, statusCode, time.Since(start), true, "", d.accountName)
	log.Infof("115 开放平台账号「%s」通过 Cookie 获取令牌成功（有效期 %s）", d.accountName, formatOpenExpiresIn(result.Data.ExpiresIn))

	d.mu.Lock()
	d.accessToken = result.Data.AccessToken
	d.refreshToken = result.Data.RefreshToken
	d.expiresIn = result.Data.ExpiresIn
	d.tokenObtainedAt = time.Now().Unix()
	d.mu.Unlock()

	if d.onTokenRefresh != nil {
		d.onTokenRefresh(result.Data.AccessToken, result.Data.RefreshToken)
	}

	return &result, nil
}

func (d *Driver115Open) cookieQRCodeAction(ctx context.Context, method, urlStr, cookie, uid string) error {
	start := time.Now()

	query := url.Values{}
	query.Set("uid", uid)

	body, statusCode, err := d.cookieGetRequest(ctx, urlStr, cookie, query)
	if err != nil {
		logOpenAPIEvent(method, urlStr, statusCode, time.Since(start), false, err.Error(), d.accountName)
		return fmt.Errorf("cookie qr code action request failed: %w", err)
	}

	var result cookieQRCodeActionResp
	if err := json.Unmarshal(body, &result); err != nil {
		logOpenAPIEvent(method, urlStr, statusCode, time.Since(start), false, "parse failed: "+err.Error(), d.accountName)
		return fmt.Errorf("parse cookie qr code action response failed: %w", err)
	}
	if !result.IsOk() {
		msg := result.GetMsg()
		logOpenAPIEvent(method, urlStr, statusCode, time.Since(start), false, fmt.Sprintf("code=%d, msg=%s", result.Code, msg), d.accountName)
		return fmt.Errorf("cookie qr code action failed: code=%d, msg=%s", result.Code, msg)
	}

	logOpenAPIEvent(method, urlStr, statusCode, time.Since(start), true, "", d.accountName)
	return nil
}

func (d *Driver115Open) QRCodeStatus(ctx context.Context, uid, timeStr, sign string) (*qrCodeStatusResp, error) {
	statusURL := fmt.Sprintf("%s%s/%s/%s", apiQRCodeStatus, uid, timeStr, sign)

	start := time.Now()

	req, err := http.NewRequestWithContext(ctx, "GET", statusURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		log.Warnf("115 开放平台账号「%s」查询扫码状态失败：%v", d.accountName, err)
		return nil, fmt.Errorf("qr code status request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	if err != nil {
		return nil, err
	}

	var result qrCodeStatusResp
	if err := json.Unmarshal(body, &result); err != nil {
		log.Warnf("115 开放平台账号「%s」解析扫码状态失败：%v", d.accountName, err)
		return nil, fmt.Errorf("parse qr code status response failed: %w", err)
	}

	log.Infof("115 开放平台账号「%s」扫码状态：%s（UID %s，%dms）", d.accountName, formatOpenQRStatus(result.Data.Status), uid, time.Since(start).Milliseconds())

	return &result, nil
}

func (d *Driver115Open) CodeToToken(ctx context.Context, uid, codeVerifier string) (*codeToTokenResp, error) {
	formData := url.Values{}
	formData.Set("uid", uid)
	formData.Set("code_verifier", codeVerifier)

	start := time.Now()
	log.Infof("115 开放平台账号「%s」正在以设备码换取访问令牌", d.accountName)

	req, err := http.NewRequestWithContext(ctx, "POST", apiCodeToToken, strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		logOpenAPIEvent("POST", apiCodeToToken, 0, time.Since(start), false, err.Error(), d.accountName)
		log.Errorf("115 开放平台账号「%s」设备码换取令牌失败：%v", d.accountName, err)
		return nil, fmt.Errorf("code to token request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	if err != nil {
		return nil, err
	}

	var result codeToTokenResp
	if err := json.Unmarshal(body, &result); err != nil {
		logOpenAPIEvent("POST", apiCodeToToken, resp.StatusCode, time.Since(start), false, "parse failed: "+err.Error(), d.accountName)
		log.Errorf("115 开放平台账号「%s」解析设备码换取响应失败：%v", d.accountName, err)
		return nil, fmt.Errorf("parse code to token response failed: %w", err)
	}

	if result.Data.AccessToken != "" {
		logOpenAPIEvent("POST", apiCodeToToken, resp.StatusCode, time.Since(start), true, "", d.accountName)
		d.mu.Lock()
		d.accessToken = result.Data.AccessToken
		d.refreshToken = result.Data.RefreshToken
		d.expiresIn = result.Data.ExpiresIn
		d.tokenObtainedAt = time.Now().Unix()
		d.mu.Unlock()

		log.Infof("115 开放平台账号「%s」已获取访问令牌（有效期 %s）", d.accountName, formatOpenExpiresIn(result.Data.ExpiresIn))

		if d.onTokenRefresh != nil {
			d.onTokenRefresh(result.Data.AccessToken, result.Data.RefreshToken)
		}
	} else {
		logOpenAPIEvent("POST", apiCodeToToken, resp.StatusCode, time.Since(start), false, fmt.Sprintf("code=%d, msg=%s", result.Code, result.GetMsg()), d.accountName)
		log.Warnf("115 开放平台账号「%s」设备码换取令牌返回空 access_token（code=%d）：%s", d.accountName, result.Code, result.GetMsg())
	}

	return &result, nil
}

func (d *Driver115Open) GetAuthorizeURL(clientID, redirectURI, state string) string {
	params := url.Values{}
	params.Set("client_id", clientID)
	params.Set("redirect_uri", redirectURI)
	params.Set("response_type", "code")
	if state != "" {
		params.Set("state", state)
	}
	return apiAuthorize + "?" + params.Encode()
}

func (d *Driver115Open) AuthCodeToToken(ctx context.Context, clientID, clientSecret, code, redirectURI string) (*authCodeToTokenResp, error) {
	formData := url.Values{}
	formData.Set("client_id", clientID)
	formData.Set("client_secret", clientSecret)
	formData.Set("code", code)
	formData.Set("redirect_uri", redirectURI)
	formData.Set("grant_type", "authorization_code")

	start := time.Now()
	log.Infof("115 开放平台账号「%s」正在以 OAuth 授权码换取令牌", d.accountName)

	req, err := http.NewRequestWithContext(ctx, "POST", apiAuthCodeToToken, strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", defaultUserAgent)

	resp, err := d.httpClient.Do(req)
	if err != nil {
		logOpenAPIEvent("POST", apiAuthCodeToToken, 0, time.Since(start), false, err.Error(), d.accountName)
		log.Errorf("115 开放平台账号「%s」OAuth 授权码换取令牌失败：%v", d.accountName, err)
		return nil, fmt.Errorf("auth code to token request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	if err != nil {
		return nil, err
	}

	var result authCodeToTokenResp
	if err := json.Unmarshal(body, &result); err != nil {
		logOpenAPIEvent("POST", apiAuthCodeToToken, resp.StatusCode, time.Since(start), false, "parse failed: "+err.Error(), d.accountName)
		log.Errorf("115 开放平台账号「%s」解析 OAuth 换取响应失败：%v", d.accountName, err)
		return nil, fmt.Errorf("parse auth code to token response failed: %w", err)
	}

	if !result.IsOk() {
		logOpenAPIEvent("POST", apiAuthCodeToToken, resp.StatusCode, time.Since(start), false, fmt.Sprintf("code=%d, msg=%s", result.Code, result.GetMsg()), d.accountName)
		log.Errorf("115 开放平台账号「%s」OAuth 换取令牌被拒绝（code=%d）：%s", d.accountName, result.Code, result.GetMsg())
		return nil, fmt.Errorf("auth code to token failed: code=%d, msg=%s", result.Code, result.GetMsg())
	}

	logOpenAPIEvent("POST", apiAuthCodeToToken, resp.StatusCode, time.Since(start), true, "", d.accountName)
	log.Infof("115 开放平台账号「%s」OAuth 令牌获取成功（有效期 %s）", d.accountName, formatOpenExpiresIn(result.Data.ExpiresIn))

	d.mu.Lock()
	d.accessToken = result.Data.AccessToken
	d.refreshToken = result.Data.RefreshToken
	d.expiresIn = result.Data.ExpiresIn
	d.tokenObtainedAt = time.Now().Unix()
	d.mu.Unlock()

	if d.onTokenRefresh != nil {
		d.onTokenRefresh(result.Data.AccessToken, result.Data.RefreshToken)
	}

	return &result, nil
}

func (d *Driver115Open) QRCodeLogin(ctx context.Context) error {
	authResp, err := d.AuthDeviceCode(ctx)
	if err != nil {
		return fmt.Errorf("get device code failed: %w", err)
	}

	log.Infof("115 开放平台等待扫码登录（UID %s）", authResp.Data.UID)
	fmt.Printf("请使用115 APP扫描二维码登录: %s\n", authResp.Data.QRCode)

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	timeout := time.After(5 * time.Minute)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout:
			return fmt.Errorf("QR code login timeout")
		case <-ticker.C:
			status, err := d.QRCodeStatus(ctx, authResp.Data.UID, fmt.Sprintf("%d", authResp.Data.Time), authResp.Data.Sign)
			if err != nil {
				log.Warnf("115 开放平台轮询扫码状态失败：%v", err)
				continue
			}
			switch status.Data.Status {
			case 0:
				continue
			case 1:
				continue
			case 2:
				tokenResp, err := d.CodeToToken(ctx, authResp.Data.UID, authResp.CodeVerifier)
				if err != nil {
					return fmt.Errorf("exchange token failed: %w", err)
				}
				d.userID = tokenResp.Data.OpenID
				log.Infof("115 开放平台扫码登录成功（用户 ID %s）", d.userID)
				return nil
			default:
				return fmt.Errorf("QR code login failed, status=%d", status.Data.Status)
			}
		}
	}
}

func (d *Driver115Open) getUserInfo(ctx context.Context) (*userInfoResp, error) {
	data, err := d.authRequest(ctx, "GET", apiUserInfo, nil)
	if err != nil {
		log.Errorf("请求 115 开放平台用户信息失败：%v", err)
		return nil, err
	}

	var result userInfoResp
	if err := json.Unmarshal(data, &result); err != nil {
		var resultArr userInfoRespArray
		if err2 := json.Unmarshal(data, &resultArr); err2 != nil {
			log.Errorf("解析 115 开放平台用户信息响应失败（对象=%v，数组=%v）", err, err2)
			return nil, fmt.Errorf("parse user info response failed: %w", err)
		}
		result.State = resultArr.State
		result.Code = resultArr.Code
		result.Message = resultArr.Message
		if len(resultArr.Data) > 0 {
			result.Data = resultArr.Data[0]
		}
	}

	if !result.IsOk() {
		log.Errorf("获取 115 开放平台用户信息被拒绝（code=%d）：%s", result.Code, result.GetMsg())
		return nil, fmt.Errorf("get user info failed: code=%d, msg=%s", result.Code, result.GetMsg())
	}

	log.Infof("已获取 115 开放平台用户信息：「%s」（ID %d，%s，到期 %s，空间 %s / %s）",
		result.Data.UserName, result.Data.UserID, result.Data.VipInfo.LevelName,
		formatOpenUnixDate(result.Data.VipInfo.Expire),
		formatOpenBytes(result.Data.RtSpaceInfo.AllUse.Size),
		formatOpenBytes(result.Data.RtSpaceInfo.AllTotal.Size))
	return &result, nil
}

type AccountInfoResponse struct {
	UserID    string `json:"user_id"`
	UserName  string `json:"user_name"`
	Face      string `json:"face"`
	LevelName string `json:"level_name"`
	Expire    int64  `json:"expire"`
	TotalSize int64  `json:"total_size"`
	UsedSize  int64  `json:"used_size"`
}

func (d *Driver115Open) GetAccountInfo(ctx context.Context) (*AccountInfoResponse, error) {
	info, err := d.getUserInfo(ctx)
	if err != nil {
		return nil, err
	}
	userID := ""
	if info.Data.UserID > 0 {
		userID = fmt.Sprintf("%d", info.Data.UserID)
	}
	d.mu.Lock()
	if userID != "" {
		d.userID = userID
	}
	if info.Data.UserName != "" {
		d.userName = info.Data.UserName
	}
	d.mu.Unlock()
	face := info.Data.FaceM
	if face == "" {
		face = info.Data.FaceS
	}
	return &AccountInfoResponse{
		UserID:    userID,
		UserName:  info.Data.UserName,
		Face:      face,
		LevelName: info.Data.VipInfo.LevelName,
		Expire:    info.Data.VipInfo.Expire,
		TotalSize: info.Data.RtSpaceInfo.AllTotal.Size,
		UsedSize:  info.Data.RtSpaceInfo.AllUse.Size,
	}, nil
}

var _ json.Marshaler = (*Driver115Open)(nil)
var _ json.Unmarshaler = (*Driver115Open)(nil)

func (d *Driver115Open) MarshalJSON() ([]byte, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return json.Marshal(map[string]interface{}{
		"client_id":         d.clientID,
		"access_token":      d.accessToken,
		"refresh_token":     d.refreshToken,
		"expires_in":        d.expiresIn,
		"token_obtained_at": d.tokenObtainedAt,
		"user_id":           d.userID,
		"user_name":         d.userName,
	})
}

func (d *Driver115Open) UnmarshalJSON(data []byte) error {
	var m map[string]interface{}
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.clientID = toString(m["client_id"])
	d.accessToken = toString(m["access_token"])
	d.refreshToken = toString(m["refresh_token"])
	d.userID = toString(m["user_id"])
	d.userName = toString(m["user_name"])
	if v, ok := m["expires_in"]; ok {
		d.expiresIn = toInt64(v)
	}
	if v, ok := m["token_obtained_at"]; ok {
		d.tokenObtainedAt = toInt64(v)
	}
	return nil
}

func toString(v interface{}) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case float64:
		return fmt.Sprintf("%.0f", val)
	default:
		return fmt.Sprintf("%v", val)
	}
}

func toInt64(v interface{}) int64 {
	if v == nil {
		return 0
	}
	switch val := v.(type) {
	case float64:
		return int64(val)
	case int64:
		return val
	case string:
		var n int64
		fmt.Sscanf(val, "%d", &n)
		return n
	default:
		return 0
	}
}

func (d *Driver115Open) FromJSON(data []byte) error {
	return d.UnmarshalJSON(data)
}

func (d *Driver115Open) ToJSON() []byte {
	b, _ := d.MarshalJSON()
	return b
}
