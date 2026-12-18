package upload

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
)

func TestGetUploadDriverSkipsUnsupportedOpen115Accounts(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")

	// 场景 1：仅配置 Open115 时，应返回清晰的中文提示而非初始化 Open115 并在深层报 ErrCodeUnsupported
	if err := gcfg.Save(cfgPath, &gcfg.Config{
		Open115: gcfg.Open115Config{
			Accounts: []gcfg.Open115Entry{
				{Name: "开放平台主号", Enabled: true, RefreshToken: "rt-1", AccessToken: "at-1"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	u := &Uploader{configPath: cfgPath}
	if _, err := u.getDriverForTask(0); err == nil || !strings.Contains(err.Error(), "暂不支持文件上传") {
		t.Fatalf("expected friendly Chinese unsupported upload error for Open115-only config, got: %v", err)
	}

	// 场景 2：显式指定 Open115 驱动名时，同样返回清晰中文提示
	if err := gcfg.Save(cfgPath, &gcfg.Config{
		Open115: gcfg.Open115Config{
			Accounts: []gcfg.Open115Entry{
				{Name: "开放平台主号", Enabled: true, RefreshToken: "rt-1", AccessToken: "at-1"},
			},
		},
		Upload: gcfg.UploadConfig{
			Tasks: []gcfg.UploadTask{{DriverName: "开放平台主号"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := u.getDriverForTask(0); err == nil || !strings.Contains(err.Error(), "暂不支持文件上传") {
		t.Fatalf("expected friendly Chinese error when explicitly requesting Open115 driver, got: %v", err)
	}
}
