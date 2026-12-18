package server

import (
	"path/filepath"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
)

func TestFolderBrowserUsesStablePrimaryAndUIDCacheKey(t *testing.T) {
	cfg := &gcfg.Config{
		Cookies: gcfg.CookiesConfig{
			MainCookies: []gcfg.CookieEntry{
				{Name: "主号 Web", Enabled: true, Cookie: "UID=888111_A1_1; CID=c1; SEID=s1"},
				{Name: "主号 iOS", Enabled: true, Cookie: "UID=888111_D1_2; CID=c2; SEID=s2"},
			},
		},
	}

	ref1 := findFolderBrowserDriverRef(cfg, "")
	ref2 := findFolderBrowserDriverRef(cfg, "")
	if ref1 == nil || ref2 == nil {
		t.Fatal("expected non-nil driver refs")
	}
	if ref1.Name != "主号 Web" || ref2.Name != "主号 Web" {
		t.Fatalf("folder browser should stick to primary main cookie instead of rotating, got %q and %q", ref1.Name, ref2.Name)
	}

	refs := findFolderBrowserDriverRefs(cfg, "")
	if len(refs) != 2 {
		t.Fatalf("expected 2 failover refs, got %d", len(refs))
	}
	k1 := folderBrowserCacheKey(refs[0])
	k2 := folderBrowserCacheKey(refs[1])
	if k1 != "uid:888111" || k2 != "uid:888111" {
		t.Fatalf("expected shared UID cache key uid:888111, got %q and %q", k1, k2)
	}
}

func TestActiveAllGuestCookiesIncludesPersonalNonPoolGuests(t *testing.T) {
	cfg := &gcfg.Config{
		Cookies: gcfg.CookiesConfig{
			GuestCookies: []gcfg.CookieEntry{
				{Name: "公用小号", Enabled: true, Cookie: "UID=1_A1_1; CID=1", LoadBalanceEnabled: true},
				{Name: "个人小号", Enabled: true, Cookie: "UID=2_A1_1; CID=2", LoadBalanceEnabled: false, BoundEmbyUsers: []gcfg.BoundEmbyUser{{ID: "u1"}}},
				{Name: "禁用小号", Enabled: false, Cookie: "UID=3_A1_1; CID=3", LoadBalanceEnabled: true},
			},
		},
	}

	poolOnly := cfg.ActiveGuestCookies()
	if len(poolOnly) != 1 || poolOnly[0].Name != "公用小号" {
		t.Fatalf("ActiveGuestCookies should stay public-pool scoped, got %+v", poolOnly)
	}

	allGuests := cfg.ActiveAllGuestCookies()
	if len(allGuests) != 2 {
		t.Fatalf("ActiveAllGuestCookies should include both public and personal guests, got %+v", allGuests)
	}
}

func TestDisable115CookieSoleMainRiskProtectionAndKickout(t *testing.T) {
	oldConfigPath := configPath
	configPath = filepath.Join(t.TempDir(), "config.yaml")
	t.Cleanup(func() { configPath = oldConfigPath })

	if err := gcfg.Save(configPath, &gcfg.Config{
		Cookies: gcfg.CookiesConfig{
			MainCookies: []gcfg.CookieEntry{
				{Name: "", Enabled: true, Cookie: "UID=1001_A1_1; CID=2; SEID=3"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 风控原因不禁用唯一主 Cookie
	disable115Cookie("admin#1", "HTTP 405 阿里云阻断页")
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Cookies.MainCookies[0].Enabled {
		t.Fatal("sole main cookie should stay enabled on 405 risk block")
	}

	// 明确踢下线原因允许禁用
	disable115Cookie("legacy-main-0-admin#1", "115 登录失效 (errno=990001)")
	cfg, err = gcfg.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cookies.MainCookies[0].Enabled {
		t.Fatal("sole main cookie should be disabled on explicit kickout")
	}
}
