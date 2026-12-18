package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type alipanAuthSession struct {
	client       *http.Client
	baseURL      string
	clientID     string
	clientSecret string
	sid          string
	expiresAt    time.Time
}

type alipanPlugin struct {
	authMu   sync.Mutex
	sessions map[string]*alipanAuthSession
}

func newAlipanPlugin() *alipanPlugin {
	return &alipanPlugin{
		sessions: make(map[string]*alipanAuthSession),
	}
}

func (p *alipanPlugin) Manifest() vfsplugin.Manifest {
	return vfsplugin.Manifest{
		ID:          "alipan",
		Category:    vfsplugin.CategoryStorage,
		DisplayName: "阿里云盘 (OpenAPI)",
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
			APIQPS:        3,
			DownloadQPS:   1,
			MaxConcurrent: 3,
		},
		AuthFlows: []vfsplugin.AuthFlowSpec{
			{
				ID:    "qrcode",
				Title: "阿里云盘 App 扫码授权（自有应用）",
				Kind:  "qrcode",
			},
		},
		SettingsSchema: &vfsplugin.SettingsSchema{
			Version: 1,
			Sections: []vfsplugin.SettingsSection{
				{
					ID:          "auth",
					Title:       "OpenAPI 鉴权",
					Description: "兼容 OpenList aliyundrive_open 刷新方式：填写自有 ClientID/Secret 后可点击上方按钮直接扫码拿 Token；也可启用在线刷新 API 或直接粘贴 Refresh Token。",
					Fields: []vfsplugin.SchemaField{
						{Key: "refresh_token", Label: "Refresh Token", Type: "password", Secret: true, Placeholder: "阿里云盘 OpenAPI refresh_token（扫码可自动回填）"},
						{Key: "use_online_api", Label: "使用在线刷新 API", Type: "boolean", Default: true, Help: "未填写自有 ClientID/Secret 时通过在线 API 刷新令牌；使用自有应用扫码后会自动关闭此项"},
						{Key: "api_url_address", Label: "在线刷新 API 地址", Type: "url", Default: "https://api.oplist.org/alicloud/renewapi", Placeholder: "https://api.oplist.org/alicloud/renewapi"},
						{Key: "alipan_type", Label: "在线刷新凭证类型", Type: "select", Default: "default", Options: []string{"default", "alipanTV"}},
						{Key: "client_id", Label: "自有 Client ID（可选）", Type: "text", Placeholder: "自有应用扫码或本地刷新时必填"},
						{Key: "client_secret", Label: "自有 Client Secret（可选）", Type: "password", Secret: true, Placeholder: "自有应用扫码或本地刷新时必填"},
						{Key: "token", Label: "静态 Access Token（可选）", Type: "password", Secret: true, Placeholder: "仅当手动维护短期令牌时填写"},
						{Key: "base_url", Label: "自定义 OpenAPI 域名（可选）", Type: "url", Placeholder: "https://openapi.alipan.com"},
					},
				},
				{
					ID:    "storage",
					Title: "网盘空间与播放",
					Fields: []vfsplugin.SchemaField{
						{Key: "drive_type", Label: "空间类型", Type: "select", Default: "resource", Options: []string{"resource", "backup", "default"}, Help: "resource=资源库，backup=备份盘"},
						{Key: "root_path", Label: "远程根路径", Type: "text", Default: "/", Placeholder: "/"},
						{Key: "root_folder_id", Label: "根目录 ID（可选，默认 root）", Type: "text", Placeholder: "root"},
						{Key: "remove_way", Label: "删除方式", Type: "select", Default: "trash", Options: []string{"trash", "delete"}},
						{Key: "rapid_upload", Label: "启用秒传检测", Type: "boolean", Default: true},
						{Key: "stream_mode", Label: "播放模式", Type: "select", Default: "redirect", Options: []string{"auto", "redirect", "proxy"}},
						{Key: "insecure_tls", Label: "跳过 TLS 证书校验", Type: "boolean", Default: false},
					},
				},
			},
		},
		Actions: []vfsplugin.ActionSpec{
			{
				ID:          "account_info",
				Title:       "查询账号与空间信息",
				Description: "获取阿里云盘用户 ID、当前 Drive ID 与总/已用空间",
			},
		},
	}
}

func (p *alipanPlugin) BuildInstance(_ context.Context, cfg vfsplugin.InstanceConfig) (vfsplugin.Instance, error) {
	return NewDriver(Config{
		ID:            cfg.ID,
		Name:          cfg.Name,
		BaseURL:       cfg.BaseURL,
		RootPath:      cfg.RootPath,
		RootFolderID:  extraString(cfg.Extra, "root_folder_id"),
		AccessToken:   strings.TrimSpace(cfg.Token),
		RefreshToken:  extraString(cfg.Extra, "refresh_token"),
		UseOnlineAPI:  extraBoolDefault(cfg.Extra, "use_online_api", true),
		APIURLAddress: extraString(cfg.Extra, "api_url_address"),
		AlipanType:    extraString(cfg.Extra, "alipan_type"),
		ClientID:      extraString(cfg.Extra, "client_id"),
		ClientSecret:  extraString(cfg.Extra, "client_secret"),
		DriveType:     extraString(cfg.Extra, "drive_type"),
		RemoveWay:     extraString(cfg.Extra, "remove_way"),
		RapidUpload:   extraBoolDefault(cfg.Extra, "rapid_upload", true),
		StreamMode:    cfg.StreamMode,
		InsecureTLS:   cfg.InsecureTLS,
	})
}

func (p *alipanPlugin) StartAuthFlow(ctx context.Context, flowID string, params map[string]any) (*vfsplugin.AuthStartResponse, error) {
	if strings.TrimSpace(flowID) != "qrcode" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的认证流: %s", flowID)
	}
	clientID := extraString(params, "client_id")
	clientSecret := extraString(params, "client_secret")
	if clientID == "" || clientSecret == "" {
		return nil, vfsplugin.NewError(
			vfsplugin.ErrCodeBadRequest,
			"扫码授权需先在下方填写阿里云盘开放平台自有 Client ID 与 Client Secret；如使用在线刷新 API，请先通过 OpenList 授权工具获取 refresh_token 并粘贴",
		)
	}
	baseURL := strings.TrimRight(extraString(params, "base_url"), "/")
	if baseURL == "" {
		baseURL = defaultAlipanBaseURL
	}
	insecureTLS := extraBoolDefault(params, "insecure_tls", false)
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if insecureTLS {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	cli := &http.Client{Timeout: 20 * time.Second, Transport: tr}

	payload, _ := json.Marshal(map[string]any{
		"client_id":     clientID,
		"client_secret": clientSecret,
		"scopes":        []string{"user:base", "file:all:read", "file:all:write"},
		"width":         280,
		"height":        280,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/oauth/authorize/qrcode", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := cli.Do(req)
	if err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "请求阿里云盘扫码二维码失败: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode >= 400 {
		var apiErr alipanErrResp
		_ = json.Unmarshal(body, &apiErr)
		if apiErr.Message != "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeAuth, "获取阿里云盘扫码二维码失败: %s (%s)", apiErr.Message, apiErr.Code)
		}
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "获取阿里云盘扫码二维码失败: HTTP %d", resp.StatusCode)
	}

	var qrResp struct {
		QRCodeURL string `json:"qrCodeUrl"`
		SID       string `json:"sid"`
	}
	if err := json.Unmarshal(body, &qrResp); err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析阿里云盘二维码响应失败: %v", err)
	}
	if strings.TrimSpace(qrResp.SID) == "" || strings.TrimSpace(qrResp.QRCodeURL) == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "阿里云盘开放平台未返回有效二维码链接或 sid")
	}

	localSID := randomAlipanSessionID()
	now := time.Now()
	p.authMu.Lock()
	for k, s := range p.sessions {
		if now.After(s.expiresAt) {
			delete(p.sessions, k)
		}
	}
	p.sessions[localSID] = &alipanAuthSession{
		client:       cli,
		baseURL:      baseURL,
		clientID:     clientID,
		clientSecret: clientSecret,
		sid:          qrResp.SID,
		expiresAt:    now.Add(5 * time.Minute),
	}
	p.authMu.Unlock()

	return &vfsplugin.AuthStartResponse{
		SessionID: localSID,
		Status:    "pending",
		QRCodeURL: qrResp.QRCodeURL,
		AuthURL:   qrResp.QRCodeURL,
		Message:   "请使用阿里云盘 App 扫描二维码并点击确认授权",
	}, nil
}

func (p *alipanPlugin) PollAuthFlow(ctx context.Context, flowID, sessionID string) (*vfsplugin.AuthStatusResponse, error) {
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
			Message:   "二维码已过期，请点击重试重新生成",
		}, nil
	}

	statusURL := fmt.Sprintf("%s/oauth/qrcode/%s/status", sess.baseURL, url.PathEscape(sess.sid))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, statusURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := sess.client.Do(req)
	if err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "轮询阿里云盘扫码状态失败: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode >= 400 {
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "failed",
			Message:   fmt.Sprintf("查询扫码状态失败: HTTP %d", resp.StatusCode),
		}, nil
	}

	var st struct {
		Status   string `json:"status"`
		AuthCode string `json:"authCode"`
	}
	if err := json.Unmarshal(body, &st); err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析扫码状态响应失败: %v", err)
	}

	switch st.Status {
	case "", "WaitLogin":
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "pending",
			Message:   "等待阿里云盘 App 扫码...",
		}, nil
	case "ScanSuccess":
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "scanned",
			Message:   "已扫码，请在阿里云盘 App 中点击确认授权",
		}, nil
	case "QRCodeExpired":
		p.authMu.Lock()
		delete(p.sessions, sessionID)
		p.authMu.Unlock()
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "expired",
			Message:   "二维码已过期，请点击重试重新生成",
		}, nil
	case "LoginSuccess":
		if strings.TrimSpace(st.AuthCode) == "" {
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "failed",
				Message:   "授权成功但未返回 authCode",
			}, nil
		}
		tokPayload, _ := json.Marshal(map[string]string{
			"client_id":     sess.clientID,
			"client_secret": sess.clientSecret,
			"grant_type":    "authorization_code",
			"code":          st.AuthCode,
		})
		tokReq, err := http.NewRequestWithContext(ctx, http.MethodPost, sess.baseURL+"/oauth/access_token", bytes.NewReader(tokPayload))
		if err != nil {
			return nil, err
		}
		tokReq.Header.Set("Content-Type", "application/json")
		tokResp, err := sess.client.Do(tokReq)
		if err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "换取阿里云盘令牌失败: %v", err)
		}
		tokBody, _ := io.ReadAll(tokResp.Body)
		_ = tokResp.Body.Close()

		if tokResp.StatusCode >= 400 {
			var apiErr alipanErrResp
			_ = json.Unmarshal(tokBody, &apiErr)
			msg := firstNonEmpty(apiErr.Message, fmt.Sprintf("HTTP %d", tokResp.StatusCode))
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "failed",
				Message:   "换取令牌失败: " + msg,
			}, nil
		}
		var tokData struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		}
		if err := json.Unmarshal(tokBody, &tokData); err != nil || strings.TrimSpace(tokData.RefreshToken) == "" {
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "failed",
				Message:   "阿里云盘未返回有效 refresh_token",
			}, nil
		}

		accountName := ""
		if strings.TrimSpace(tokData.AccessToken) != "" {
			userReq, uErr := http.NewRequestWithContext(ctx, http.MethodGet, sess.baseURL+"/oauth/users/info", nil)
			if uErr == nil {
				userReq.Header.Set("Authorization", "Bearer "+tokData.AccessToken)
				if uResp, err := sess.client.Do(userReq); err == nil {
					var uInfo struct {
						Name string `json:"name"`
						ID   string `json:"id"`
					}
					_ = json.NewDecoder(uResp.Body).Decode(&uInfo)
					_ = uResp.Body.Close()
					accountName = firstNonEmpty(uInfo.Name, uInfo.ID)
				}
			}
		}

		p.authMu.Lock()
		delete(p.sessions, sessionID)
		p.authMu.Unlock()

		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "completed",
			Message:   "阿里云盘扫码授权成功",
			Result: map[string]any{
				"token":          tokData.AccessToken,
				"access_token":   tokData.AccessToken,
				"refresh_token":  tokData.RefreshToken,
				"use_online_api": false,
				"account_name":   accountName,
			},
		}, nil
	default:
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "pending",
			Message:   fmt.Sprintf("当前状态: %s", st.Status),
		}, nil
	}
}

func randomAlipanSessionID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "ali-" + hex.EncodeToString(b[:])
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

func extraBoolDefault(m map[string]any, key string, def bool) bool {
	if len(m) == 0 {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return def
		}
		return strings.EqualFold(s, "true") || s == "1"
	case float64:
		return x != 0
	case int:
		return x != 0
	default:
		return def
	}
}

func main() {
	vfsplugin.ServeCLI(newAlipanPlugin())
}
