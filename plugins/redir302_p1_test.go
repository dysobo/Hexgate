package plugins

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

func TestLoadConfigDeduplicatesPoolNamesInsteadOfDropping(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	cfg := &gcfg.Config{
		Cookies: gcfg.CookiesConfig{
			MainCookies: []gcfg.CookieEntry{
				{Name: "主号", Enabled: true, Cookie: "UID=1001_A1_1; CID=c1; SEID=s1"},
				{Name: "主号", Enabled: true, Cookie: "UID=1001_D1_2; CID=c2; SEID=s2"},
			},
			GuestCookies: []gcfg.CookieEntry{
				{
					Name:               "小号",
					Enabled:            true,
					Cookie:             "UID=2002_A1_1; CID=g1; SEID=gs1",
					LoadBalanceEnabled: true,
					BoundEmbyUsers:     []gcfg.BoundEmbyUser{{ID: "emby-u1", Name: "Alice"}},
				},
				{
					Name:               "小号",
					Enabled:            true,
					Cookie:             "UID=2002_D1_2; CID=g2; SEID=gs2",
					LoadBalanceEnabled: true,
					BoundEmbyUsers:     []gcfg.BoundEmbyUser{{ID: "emby-u1", Name: "Alice"}},
				},
			},
		},
	}
	if err := gcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	r := &Redir302{ConfigFile: cfgPath}
	r.rebuildDriversFromConfig(cfg)

	if r.poolCfg == nil {
		t.Fatal("expected poolCfg to be built")
	}
	// 2 main + 2 public guest + 2 personal guest = 6 instances, none dropped
	if len(r.poolCfg.Instances) != 6 {
		t.Fatalf("expected 6 pool instances after dedup, got %d: %+v", len(r.poolCfg.Instances), r.poolCfg.Instances)
	}
	seenNames := map[string]bool{}
	for _, inst := range r.poolCfg.Instances {
		if seenNames[inst.Name] {
			t.Fatalf("duplicate pool instance name %q", inst.Name)
		}
		seenNames[inst.Name] = true
	}
	if len(r.driverEntries) != 2 {
		t.Fatalf("expected 2 main driver entries, got %d", len(r.driverEntries))
	}
}

func TestDisableInstanceRefsProtectsSoleMainCookieOnRiskBlock(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	cfg := &gcfg.Config{
		Cookies: gcfg.CookiesConfig{
			MainCookies: []gcfg.CookieEntry{
				{Name: "", Enabled: true, Cookie: "UID=1001_A1_1; CID=c1; SEID=s1"},
			},
			GuestCookies: []gcfg.CookieEntry{
				{Name: "", Enabled: true, Cookie: "UID=2002_A1_1; CID=g1; SEID=gs1", LoadBalanceEnabled: true},
			},
		},
	}
	if err := gcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	r := &Redir302{ConfigFile: cfgPath}
	r.rebuildDriversFromConfig(cfg)

	mainID := r.driverEntries[0].instanceID
	if !strings.HasPrefix(mainID, "legacy-main-0-admin#1") {
		t.Fatalf("unexpected unnamed main id: %q", mainID)
	}

	// 1. 唯一主 Cookie 遇风控阻断（405/RiskBlocked）时，应跳过禁用以保底
	riskErr := &vfsplugin.PluginError{Code: vfsplugin.ErrCodeRiskBlocked, Message: "访问被阻断"}
	r.disableInstanceRefs([]string{mainID}, "", "", "获取下载链接失败，遇到风控", riskErr)

	loaded, err := gcfg.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Cookies.MainCookies[0].Enabled {
		t.Fatal("sole main cookie should NOT be permanently disabled on 405/risk block")
	}
	if len(r.driverEntries) != 1 {
		t.Fatalf("sole main driverEntry should remain active on risk block, got %d", len(r.driverEntries))
	}

	// 2. 无名客账号应能通过统一前缀 legacy-guest-0-guest#1 精准禁用
	r.disableInstanceRefs([]string{"legacy-guest-0-guest#1"}, "", "", "HTTP 405 阿里云阻断页", riskErr)
	loaded, err = gcfg.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Cookies.GuestCookies[0].Enabled {
		t.Fatal("unnamed guest cookie should be disabled via legacy-guest-0-guest#1")
	}

	// 3. 明确登录失效（401/踢下线）允许禁用唯一主 Cookie
	r.disableInstanceRefs([]string{mainID}, "", "", "115 登录失效 (errno=990001)", errors.New("not logged in"))
	loaded, err = gcfg.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Cookies.MainCookies[0].Enabled {
		t.Fatal("sole main cookie should be disabled on explicit login expiration")
	}
}
