package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type qrAuthSession struct {
	client     *http.Client
	lt         string
	reqID      string
	referer    string
	paramID    string
	uuid       string
	encryUUID  string
	userFinger string
	expiresAt  time.Time
}

type cloud189Plugin struct {
	authMu   sync.Mutex
	sessions map[string]*qrAuthSession
}

func newCloud189Plugin() *cloud189Plugin {
	return &cloud189Plugin{
		sessions: make(map[string]*qrAuthSession),
	}
}

func (p *cloud189Plugin) Manifest() vfsplugin.Manifest {
	return vfsplugin.Manifest{
		ID:          "cloud189",
		Category:    vfsplugin.CategoryStorage,
		DisplayName: "天翼云盘 (PC协议)",
		Version:     "0.1.0",
		APIVersion:  vfsplugin.APIVersion,
		Capabilities: []vfsplugin.Capability{
			vfsplugin.CapVFSRead,
			vfsplugin.CapVFSWrite,
			vfsplugin.CapTreeExport,
			vfsplugin.CapSearch,
			vfsplugin.CapUploadStream,
			vfsplugin.CapSpaceInfo,
			vfsplugin.CapStreamResolve,
		},
		DefaultPolicy: &vfsplugin.HostPolicyDefaults{
			APIQPS:        5,
			DownloadQPS:   3,
			MaxConcurrent: 4,
		},
		AuthFlows: []vfsplugin.AuthFlowSpec{
			{
				ID:    "qrcode",
				Title: "天翼云盘 App 扫码登录",
				Kind:  "qrcode",
			},
		},
		SettingsSchema: &vfsplugin.SettingsSchema{
			Version: 1,
			Sections: []vfsplugin.SettingsSection{
				{
					ID:          "auth",
					Title:       "账号授权",
					Description: "推荐点击「天翼云盘 App 扫码登录」自动回填 Access Token 与 Refresh Token，避免密码登录触发短信或图形验证码风控。",
					Fields: []vfsplugin.SchemaField{
						{Key: "refresh_token", Label: "Refresh Token（推荐，用于自动续期）", Type: "password", Secret: true, Placeholder: "扫码登录自动回填"},
						{Key: "access_token", Label: "Access Token（可选）", Type: "password", Secret: true, Placeholder: "扫码登录自动回填"},
					},
				},
				{
					ID:    "storage",
					Title: "个人云 / 家庭云与播放",
					Fields: []vfsplugin.SchemaField{
						{Key: "drive_type", Label: "云盘空间", Type: "select", Default: "personal", Options: []string{"personal", "family"}, Help: "personal=个人云，family=家庭云"},
						{Key: "family_id", Label: "家庭云 ID（仅家庭云，留空自动探测）", Type: "text", Placeholder: "留空自动获取第一个家庭云"},
						{Key: "root_path", Label: "远程根路径", Type: "text", Default: "/", Placeholder: "/"},
						{Key: "root_folder_id", Label: "根目录 ID（可选）", Type: "text", Placeholder: "个人云默认 -11，家庭云默认为空"},
						{Key: "stream_mode", Label: "播放模式", Type: "select", Default: "redirect", Options: []string{"auto", "redirect", "proxy"}},
						{Key: "insecure_tls", Label: "跳过 TLS 证书校验", Type: "boolean", Default: false},
					},
				},
			},
		},
		Actions: []vfsplugin.ActionSpec{
			{
				ID:          "account_info",
				Title:       "查询账号与容量信息",
				Description: "获取天翼云盘登录账号、个人云/家庭云容量及家庭云列表",
			},
		},
	}
}

func (p *cloud189Plugin) BuildInstance(_ context.Context, cfg vfsplugin.InstanceConfig) (vfsplugin.Instance, error) {
	accessTok := extraString(cfg.Extra, "access_token")
	if accessTok == "" {
		accessTok = strings.TrimSpace(cfg.Token)
	}
	return NewDriver(Config{
		ID:           cfg.ID,
		Name:         cfg.Name,
		RootPath:     cfg.RootPath,
		RootFolderID: extraString(cfg.Extra, "root_folder_id"),
		AccessToken:  accessTok,
		RefreshToken: extraString(cfg.Extra, "refresh_token"),
		DriveType:    extraString(cfg.Extra, "drive_type"),
		FamilyID:     extraString(cfg.Extra, "family_id"),
		StreamMode:   cfg.StreamMode,
		InsecureTLS:  cfg.InsecureTLS,
	})
}

func (p *cloud189Plugin) StartAuthFlow(ctx context.Context, flowID string, _ map[string]any) (*vfsplugin.AuthStartResponse, error) {
	if strings.TrimSpace(flowID) != "qrcode" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的认证流: %s", flowID)
	}
	jar, _ := cookiejar.New(nil)
	cli := &http.Client{Timeout: 20 * time.Second, Jar: jar}
	userFinger := fmt.Sprintf("%d", randomInt(9e9)+1e9)

	// Step 1: unifyLoginForPC to get lt/reqId/paramId (ported from OpenList drivers/189pc/utils.go).
	initURL, _ := addQueryParams(defaultCloud189WebURL+"/api/portal/unifyLoginForPC.action", map[string]string{
		"appId":      cloud189AppID,
		"clientType": cloud189ClientType,
		"returnURL":  cloud189ReturnURL,
		"timeStamp":  fmt.Sprintf("%d", time.Now().UnixMilli()),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, initURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/126.0.0.0 Safari/537.36")
	resp, err := cli.Do(req)
	if err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "初始化天翼扫码登录失败: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	lt, reqID, referer, paramID, err := extract189LoginBase(ctx, cli, resp.Request.URL, string(bodyBytes), userFinger)
	if err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析天翼登录参数失败: %v", err)
	}

	// Step 2: getUUID.do
	form := url.Values{"appId": {cloud189AppID}}
	qrReq, err := http.NewRequestWithContext(ctx, http.MethodPost, defaultCloud189AuthURL+"/api/logbox/oauth2/getUUID.do", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	qrReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	qrReq.Header.Set("REQID", reqID)
	qrReq.Header.Set("lt", lt)
	qrReq.Header.Set("user-finger", userFinger)
	qrReq.Header.Set("Referer", referer)

	qrResp, err := cli.Do(qrReq)
	if err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "获取天翼登录二维码失败: %v", err)
	}
	defer qrResp.Body.Close()
	var qrData struct {
		UUID       string `json:"uuid"`
		EncodeUUID string `json:"encodeuuid"`
		EncryUUID  string `json:"encryuuid"`
	}
	if err := json.NewDecoder(qrResp.Body).Decode(&qrData); err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析天翼二维码响应失败: %v", err)
	}
	if strings.TrimSpace(qrData.UUID) == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "天翼云盘未返回二维码 UUID")
	}

	sid := randomSessionID()
	p.authMu.Lock()
	now := time.Now()
	for k, s := range p.sessions {
		if now.After(s.expiresAt) {
			delete(p.sessions, k)
		}
	}
	p.sessions[sid] = &qrAuthSession{
		client:     cli,
		lt:         lt,
		reqID:      reqID,
		referer:    referer,
		paramID:    paramID,
		uuid:       qrData.UUID,
		encryUUID:  qrData.EncryUUID,
		userFinger: userFinger,
		expiresAt:  now.Add(5 * time.Minute),
	}
	p.authMu.Unlock()

	return &vfsplugin.AuthStartResponse{
		SessionID: sid,
		Status:    "pending",
		QRCodeURL: qrData.UUID,
		Message:   "请使用天翼云盘 App 扫描二维码确认登录",
	}, nil
}

func (p *cloud189Plugin) PollAuthFlow(ctx context.Context, flowID, sessionID string) (*vfsplugin.AuthStatusResponse, error) {
	if strings.TrimSpace(flowID) != "qrcode" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的认证流: %s", flowID)
	}
	p.authMu.Lock()
	sess, ok := p.sessions[strings.TrimSpace(sessionID)]
	p.authMu.Unlock()
	if !ok || time.Now().After(sess.expiresAt) {
		p.authMu.Lock()
		delete(p.sessions, sessionID)
		p.authMu.Unlock()
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "expired",
			Message:   "二维码已过期，请重新获取",
		}, nil
	}

	now := time.Now()
	form := url.Values{
		"appId":       {cloud189AppID},
		"clientType":  {cloud189QRClientType},
		"returnUrl":   {cloud189ReturnURL},
		"paramId":     {sess.paramID},
		"uuid":        {sess.uuid},
		"encryuuid":   {sess.encryUUID},
		"cb_SaveName": {"3"},
		"isOauth2":    {"false"},
		"state":       {""},
		"date":        {format189Date(now)},
		"timeStamp":   {fmt.Sprintf("%d", now.UnixMilli())},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, defaultCloud189AuthURL+"/api/logbox/oauth2/qrcodeLoginState.do", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("REQID", sess.reqID)
	req.Header.Set("lt", sess.lt)
	req.Header.Set("user-finger", sess.userFinger)
	req.Header.Set("Referer", sess.referer)

	resp, err := sess.client.Do(req)
	if err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "查询天翼扫码状态失败: %v", err)
	}
	defer resp.Body.Close()

	var state struct {
		Status      int    `json:"status"`
		RedirectURL string `json:"redirectUrl"`
		Msg         string `json:"msg"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析天翼扫码状态失败: %v", err)
	}

	switch state.Status {
	case -106:
		return &vfsplugin.AuthStatusResponse{SessionID: sessionID, Status: "pending", Message: "等待使用天翼云盘 App 扫码..."}, nil
	case -11002:
		return &vfsplugin.AuthStatusResponse{SessionID: sessionID, Status: "scanned", Message: "已扫码，请在手机端确认登录..."}, nil
	case -11001:
		p.authMu.Lock()
		delete(p.sessions, sessionID)
		p.authMu.Unlock()
		return &vfsplugin.AuthStatusResponse{SessionID: sessionID, Status: "expired", Message: "二维码已过期，请刷新重试"}, nil
	case 0:
		p.authMu.Lock()
		delete(p.sessions, sessionID)
		p.authMu.Unlock()

		// Exchange redirectUrl for accessToken + refreshToken via getSessionForPC.action.
		params := clientSuffix()
		params["returnType"] = "JSON"
		params["redirectURL"] = state.RedirectURL
		sessURL, _ := addQueryParams(defaultCloud189APIURL+"/getSessionForPC.action", params)
		sReq, err := http.NewRequestWithContext(ctx, http.MethodPost, sessURL, nil)
		if err != nil {
			return nil, err
		}
		sReq.Header.Set("Accept", "application/json;charset=UTF-8")
		sReq.Header.Set("X-Request-ID", newRequestID())
		sResp, err := sess.client.Do(sReq)
		if err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "换取天翼会话令牌失败: %v", err)
		}
		defer sResp.Body.Close()
		var tokResp appSessionResp
		if err := json.NewDecoder(sResp.Body).Decode(&tokResp); err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析天翼会话响应失败: %v", err)
		}
		if tokResp.ResCode != 0 || tokResp.AccessToken == "" {
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "failed",
				Message:   fmt.Sprintf("换取令牌失败: %s", firstNonEmpty(tokResp.ResMessage, "未返回 accessToken")),
			}, nil
		}
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "completed",
			Message:   "天翼云盘扫码登录成功",
			Result: map[string]any{
				"access_token":  tokResp.AccessToken,
				"refresh_token": tokResp.RefreshToken,
				"account_name":  tokResp.LoginName,
			},
		}, nil
	default:
		p.authMu.Lock()
		delete(p.sessions, sessionID)
		p.authMu.Unlock()
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "failed",
			Message:   fmt.Sprintf("扫码失败 (status=%d): %s", state.Status, state.Msg),
		}, nil
	}
}

func extract189LoginBase(ctx context.Context, cli *http.Client, finalURL *url.URL, body, userFinger string) (lt, reqID, referer, paramID string, err error) {
	if finalURL != nil {
		q := finalURL.Query()
		lt = q.Get("lt")
		reqID = q.Get("reqId")
		referer = finalURL.String()
	}
	if lt != "" && reqID != "" {
		form := url.Values{"version": {"2.0"}, "appKey": {cloud189AppID}}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, defaultCloud189AuthURL+"/api/logbox/oauth2/appConf.do", strings.NewReader(form.Encode()))
		if err != nil {
			return "", "", "", "", err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("REQID", reqID)
		req.Header.Set("lt", lt)
		req.Header.Set("user-finger", userFinger)
		req.Header.Set("Referer", referer)
		resp, err := cli.Do(req)
		if err != nil {
			return "", "", "", "", err
		}
		defer resp.Body.Close()
		var confResp struct {
			Msg  string `json:"msg"`
			Data struct {
				ParamID string `json:"paramId"`
			} `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&confResp); err != nil {
			return "", "", "", "", err
		}
		if confResp.Data.ParamID == "" {
			return "", "", "", "", fmt.Errorf("appConf 未返回 paramId: %s", confResp.Msg)
		}
		return lt, reqID, referer, confResp.Data.ParamID, nil
	}

	// Fallback to inline JS variables on legacy login pages.
	lt = matchFirst(body, `lt = "(.+?)"`)
	reqID = matchFirst(body, `reqId = "(.+?)"`)
	paramID = matchFirst(body, `paramId = "(.+?)"`)
	if lt == "" || reqID == "" || paramID == "" {
		return "", "", "", "", fmt.Errorf("无法提取天翼登录页 lt/reqId/paramId")
	}
	referer = defaultCloud189AuthURL + "/api/logbox/separate/web/index.html?appId=" + cloud189AppID + "&lt=" + url.QueryEscape(lt) + "&reqId=" + url.QueryEscape(reqID)
	return lt, reqID, referer, paramID, nil
}

func matchFirst(body, pattern string) string {
	m := regexp.MustCompile(pattern).FindStringSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func randomSessionID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func extraString(m map[string]any, key string) string {
	if len(m) == 0 {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func main() {
	vfsplugin.ServeCLI(newCloud189Plugin())
}
