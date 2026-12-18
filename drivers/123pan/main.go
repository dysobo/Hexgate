package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type pan123Plugin struct{}

func (pan123Plugin) Manifest() vfsplugin.Manifest {
	return vfsplugin.Manifest{
		ID:          "123pan",
		Category:    vfsplugin.CategoryStorage,
		DisplayName: "123云盘 (OpenAPI)",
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
			APIQPS:        8,
			DownloadQPS:   4,
			MaxConcurrent: 4,
		},
		SettingsSchema: &vfsplugin.SettingsSchema{
			Version: 1,
			Sections: []vfsplugin.SettingsSection{
				{
					ID:          "auth",
					Title:       "开放平台鉴权",
					Description: "在 123云盘开放平台 (123pan.com/developer) 获取 ClientID 与 ClientSecret，或直接填入 Access Token。",
					Fields: []vfsplugin.SchemaField{
						{Key: "client_id", Label: "Client ID", Type: "text", Placeholder: "开放平台应用 ClientID"},
						{Key: "client_secret", Label: "Client Secret", Type: "password", Secret: true, Placeholder: "开放平台应用 ClientSecret"},
						{Key: "token", Label: "Access Token（可选，优先于 ClientID）", Type: "password", Secret: true, Placeholder: "已有静态 Access Token 时可直填"},
						{Key: "base_url", Label: "自定义 API 地址（可选）", Type: "url", Placeholder: "https://open-api.123pan.com", Help: "留空使用官方开放平台地址"},
					},
				},
				{
					ID:    "storage",
					Title: "目录与播放",
					Fields: []vfsplugin.SchemaField{
						{Key: "root_path", Label: "远程根路径", Type: "text", Default: "/", Placeholder: "/"},
						{Key: "root_folder_id", Label: "根目录 ID（可选，优先于根路径）", Type: "text", Placeholder: "0", Help: "例如 0 表示网盘根目录；填具体目录 ID 可跳过路径逐级解析"},
						{Key: "use_direct_link", Label: "优先使用直链空间接口", Type: "boolean", Default: false, Help: "需开通 123 开发者直链权益并在目标目录启用直链空间，失败自动回退普通下载直链"},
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
				Description: "获取 123云盘 UID、昵称、会员状态、空间用量及剩余直链流量",
			},
			{
				ID:          "offline_download",
				Title:       "提交离线下载任务",
				Description: "通过 123 OpenAPI 提交 HTTP/HTTPS 离线下载任务",
				InputSchema: vfsplugin.SchemaForm{
					Fields: []vfsplugin.SchemaField{
						{Key: "url", Label: "下载链接", Type: "url", Required: true, Placeholder: "https://example.com/video.mkv"},
						{Key: "dir_id", Label: "目标目录 ID（可选）", Type: "text", Placeholder: "留空保存到默认离线目录"},
						{Key: "file_name", Label: "自定义文件名（可选）", Type: "text", Placeholder: "留空自动识别"},
					},
				},
			},
			{
				ID:          "offline_status",
				Title:       "查询离线任务进度",
				Description: "根据离线下载返回的 TaskID 查询当前下载进度与状态",
				InputSchema: vfsplugin.SchemaForm{
					Fields: []vfsplugin.SchemaField{
						{Key: "task_id", Label: "离线任务 ID", Type: "text", Required: true, Placeholder: "输入提交离线任务时返回的 task_id"},
					},
				},
			},
		},
	}
}

func (pan123Plugin) BuildInstance(_ context.Context, cfg vfsplugin.InstanceConfig) (vfsplugin.Instance, error) {
	return NewDriver(Config{
		ID:            cfg.ID,
		Name:          cfg.Name,
		BaseURL:       cfg.BaseURL,
		RootPath:      cfg.RootPath,
		Token:         cfg.Token,
		StreamMode:    cfg.StreamMode,
		InsecureTLS:   cfg.InsecureTLS,
		ClientID:      extraString(cfg.Extra, "client_id"),
		ClientSecret:  extraString(cfg.Extra, "client_secret"),
		RootFolderID:  extraString(cfg.Extra, "root_folder_id"),
		UseDirectLink: extraBool(cfg.Extra, "use_direct_link"),
	})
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

func extraBool(m map[string]any, key string) bool {
	if len(m) == 0 {
		return false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true") || strings.TrimSpace(x) == "1"
	case float64:
		return x != 0
	case int:
		return x != 0
	default:
		return false
	}
}

func main() {
	vfsplugin.ServeCLI(pan123Plugin{})
}
