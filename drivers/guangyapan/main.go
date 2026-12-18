package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	guangyaclient "github.com/BugGeeker/guangyaclient-go"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type guangyaAuthSession struct {
	client     *guangyaclient.Client
	deviceCode string
	deviceID   string
	expiresAt  time.Time
}

type guangyaPlugin struct {
	authMu   sync.Mutex
	sessions map[string]*guangyaAuthSession
}

func newGuangyaPlugin() *guangyaPlugin {
	return &guangyaPlugin{
		sessions: make(map[string]*guangyaAuthSession),
	}
}

func (p *guangyaPlugin) Manifest() vfsplugin.Manifest {
	return vfsplugin.Manifest{
		ID:          "guangyapan",
		Category:    vfsplugin.CategoryStorage,
		DisplayName: "光鸭云盘 (迅雷)",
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
			vfsplugin.CapOfflineDownload,
		},
		DefaultPolicy: &vfsplugin.HostPolicyDefaults{
			APIQPS:        4,
			DownloadQPS:   3,
			MaxConcurrent: 4,
		},
		AuthFlows: []vfsplugin.AuthFlowSpec{
			{
				ID:    "device_oauth",
				Title: "光鸭云盘扫码授权",
				Kind:  "qrcode",
			},
		},
		SettingsSchema: &vfsplugin.SettingsSchema{
			Version: 1,
			Sections: []vfsplugin.SettingsSection{
				{
					ID:          "auth",
					Title:       "账号凭证",
					Description: "推荐点击「光鸭云盘扫码授权」自动获取并回填凭证；也可手动填写 Access Token / Refresh Token。",
					Fields: []vfsplugin.SchemaField{
						{Key: "refresh_token", Label: "Refresh Token（推荐，用于自动续期）", Type: "password", Secret: true, Placeholder: "扫码授权自动回填"},
						{Key: "access_token", Label: "Access Token（可选）", Type: "password", Secret: true, Placeholder: "已有短期令牌时可填写"},
						{Key: "device_id", Label: "Device ID（可选）", Type: "text", Placeholder: "留空自动生成 32 位十六进制设备标识"},
					},
				},
				{
					ID:    "storage",
					Title: "目录与播放",
					Fields: []vfsplugin.SchemaField{
						{Key: "root_path", Label: "远程根路径", Type: "text", Default: "/", Placeholder: "/"},
						{Key: "root_folder_id", Label: "根目录 ID（可选，优先于根路径）", Type: "text", Placeholder: "留空为云盘根目录"},
						{Key: "stream_mode", Label: "播放模式", Type: "select", Default: "redirect", Options: []string{"auto", "redirect", "proxy"}},
						{Key: "insecure_tls", Label: "跳过 TLS 证书校验", Type: "boolean", Default: false},
					},
				},
			},
		},
		Actions: []vfsplugin.ActionSpec{
			{
				ID:          "account_info",
				Title:       "查询账号与空间资产",
				Description: "获取光鸭云盘用户信息、VIP 状态、总/已用空间及剩余直链流量",
			},
			{
				ID:          "offline_download",
				Title:       "提交云添加离线任务",
				Description: "支持磁力链接 (magnet)、ed2k、迅雷链与 HTTP/HTTPS 链接云添加",
				InputSchema: vfsplugin.SchemaForm{
					Fields: []vfsplugin.SchemaField{
						{Key: "url", Label: "资源链接", Type: "text", Required: true, Placeholder: "magnet:?xt=urn:btih:..."},
						{Key: "parent_id", Label: "目标目录 ID（可选）", Type: "text", Placeholder: "留空保存到当前根目录"},
						{Key: "new_name", Label: "自定义名称（可选）", Type: "text", Placeholder: "留空使用默认名称"},
					},
				},
			},
			{
				ID:          "offline_tasks",
				Title:       "查询离线任务列表",
				Description: "查看最近的光鸭云添加离线任务状态，或按指定 TaskID 筛选",
				InputSchema: vfsplugin.SchemaForm{
					Fields: []vfsplugin.SchemaField{
						{Key: "task_id", Label: "指定任务 ID（可选）", Type: "text", Placeholder: "留空列出最近的离线任务"},
						{Key: "limit", Label: "返回条数", Type: "number", Default: 20, Placeholder: "20"},
					},
				},
			},
		},
	}
}

func (p *guangyaPlugin) BuildInstance(_ context.Context, cfg vfsplugin.InstanceConfig) (vfsplugin.Instance, error) {
	accessToken := extraString(cfg.Extra, "access_token")
	if accessToken == "" {
		accessToken = strings.TrimSpace(cfg.Token)
	}
	return NewDriver(Config{
		ID:           cfg.ID,
		Name:         cfg.Name,
		RootPath:     cfg.RootPath,
		RootFolderID: extraString(cfg.Extra, "root_folder_id"),
		AccessToken:  accessToken,
		RefreshToken: extraString(cfg.Extra, "refresh_token"),
		DeviceID:     extraString(cfg.Extra, "device_id"),
		StreamMode:   cfg.StreamMode,
		InsecureTLS:  cfg.InsecureTLS,
	})
}

func (p *guangyaPlugin) StartAuthFlow(_ context.Context, flowID string, params map[string]any) (*vfsplugin.AuthStartResponse, error) {
	if strings.TrimSpace(flowID) != "device_oauth" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的认证流: %s", flowID)
	}
	deviceID := extraString(params, "device_id")
	if deviceID == "" {
		deviceID = guangyaclient.GenerateDID()
	}
	cli := guangyaclient.NewClient("", "", deviceID)
	cli.HTTP.Timeout = 20 * time.Second
	resp, err := cli.DeviceCode("user")
	if err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "获取光鸭扫码授权失败: %v", err)
	}
	if strings.TrimSpace(resp.DeviceCode) == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "光鸭设备授权未返回 device_code")
	}

	verifyURL := strings.TrimSpace(resp.VerificationURIComplete)
	if verifyURL == "" {
		verifyURL = strings.TrimSpace(resp.VerificationURL)
	}
	ttl := time.Duration(resp.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}

	sid := randomSessionID()
	p.authMu.Lock()
	p.cleanupExpiredLocked()
	p.sessions[sid] = &guangyaAuthSession{
		client:     cli,
		deviceCode: resp.DeviceCode,
		deviceID:   deviceID,
		expiresAt:  time.Now().Add(ttl),
	}
	p.authMu.Unlock()

	msg := "请使用光鸭云盘 App 扫码或在浏览器打开授权链接确认登录"
	if resp.UserCode != "" {
		msg = fmt.Sprintf("请扫码或打开链接确认登录（授权码: %s）", resp.UserCode)
	}
	return &vfsplugin.AuthStartResponse{
		SessionID: sid,
		Status:    "pending",
		QRCodeURL: verifyURL,
		AuthURL:   verifyURL,
		Message:   msg,
	}, nil
}

func (p *guangyaPlugin) PollAuthFlow(_ context.Context, flowID, sessionID string) (*vfsplugin.AuthStatusResponse, error) {
	if strings.TrimSpace(flowID) != "device_oauth" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的认证流: %s", flowID)
	}
	p.authMu.Lock()
	sess, ok := p.sessions[strings.TrimSpace(sessionID)]
	p.authMu.Unlock()
	if !ok {
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "expired",
			Message:   "授权会话不存在或已过期，请重新生成二维码",
		}, nil
	}
	if time.Now().After(sess.expiresAt) {
		p.authMu.Lock()
		delete(p.sessions, sessionID)
		p.authMu.Unlock()
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "expired",
			Message:   "二维码已过期，请刷新重试",
		}, nil
	}

	tok, err := sess.client.DeviceToken(sess.deviceCode)
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "authorization_pending") || strings.Contains(lower, "slow_down") || strings.Contains(lower, "pending") {
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "pending",
				Message:   "等待用户扫码确认授权...",
			}, nil
		}
		if strings.Contains(lower, "expired") {
			p.authMu.Lock()
			delete(p.sessions, sessionID)
			p.authMu.Unlock()
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "expired",
				Message:   "授权码已过期，请刷新重试",
			}, nil
		}
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "failed",
			Message:   fmt.Sprintf("授权失败: %v", err),
		}, nil
	}

	p.authMu.Lock()
	delete(p.sessions, sessionID)
	p.authMu.Unlock()

	accountName := ""
	if info, uErr := sess.client.UserInfo(); uErr == nil {
		accountName = strings.TrimSpace(info.Name)
		if accountName == "" {
			accountName = strings.TrimSpace(info.PhoneNumber)
		}
	}
	return &vfsplugin.AuthStatusResponse{
		SessionID: sessionID,
		Status:    "completed",
		Message:   "光鸭云盘授权成功",
		Result: map[string]any{
			"access_token":  tok.AccessToken,
			"refresh_token": tok.RefreshToken,
			"device_id":     sess.deviceID,
			"account_name":  accountName,
		},
	}, nil
}

func (p *guangyaPlugin) cleanupExpiredLocked() {
	now := time.Now()
	for k, s := range p.sessions {
		if now.After(s.expiresAt) {
			delete(p.sessions, k)
		}
	}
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
	vfsplugin.ServeCLI(newGuangyaPlugin())
}
