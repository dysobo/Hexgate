package server

import (
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
)

func TestNormalizeGuestCookieBindingsAllowsSameUIDSiblings(t *testing.T) {
	cfg := &gcfg.Config{}
	cfg.Cookies.GuestCookies = []gcfg.CookieEntry{
		{
			Name:                    "小号A-Web",
			Cookie:                  "UID=111222_A1_1700000001; CID=c1; SEID=s1",
			Enabled:                 true,
			PersonalTransferEnabled: true,
			BoundEmbyUsers:          []gcfg.BoundEmbyUser{{ID: "emby-u1", Name: "Alice"}},
		},
		{
			Name:                    "小号A-TV",
			Cookie:                  "UID=111222_I1_1700000002; CID=c2; SEID=s2",
			Enabled:                 true,
			PersonalTransferEnabled: true,
			BoundEmbyUsers:          []gcfg.BoundEmbyUser{{ID: "emby-u1", Name: "Alice"}},
		},
		{
			Name:                    "小号B-Web",
			Cookie:                  "UID=333444_A1_1700000003; CID=c3; SEID=s3",
			Enabled:                 true,
			PersonalTransferEnabled: true,
			BoundEmbyUsers:          []gcfg.BoundEmbyUser{{ID: "emby-u1", Name: "Alice"}, {ID: "emby-u2", Name: "Bob"}},
		},
	}

	changed := normalizeGuestCookieBindings(cfg)
	if !changed {
		t.Fatalf("expected cross-UID duplicate binding on 小号B to be stripped")
	}

	// Same UID siblings must both retain emby-u1 and PersonalTransferEnabled=true.
	if len(cfg.Cookies.GuestCookies[0].BoundEmbyUsers) != 1 || cfg.Cookies.GuestCookies[0].BoundEmbyUsers[0].ID != "emby-u1" {
		t.Fatalf("slot 0 lost binding: %+v", cfg.Cookies.GuestCookies[0].BoundEmbyUsers)
	}
	if len(cfg.Cookies.GuestCookies[1].BoundEmbyUsers) != 1 || cfg.Cookies.GuestCookies[1].BoundEmbyUsers[0].ID != "emby-u1" {
		t.Fatalf("sibling slot 1 of same UID 111222 should retain binding emby-u1, got %+v", cfg.Cookies.GuestCookies[1].BoundEmbyUsers)
	}
	if !cfg.Cookies.GuestCookies[1].PersonalTransferEnabled {
		t.Fatalf("sibling slot 1 should remain PersonalTransferEnabled=true")
	}

	// Distinct UID 333444 must have emby-u1 stripped while keeping emby-u2.
	if len(cfg.Cookies.GuestCookies[2].BoundEmbyUsers) != 1 || cfg.Cookies.GuestCookies[2].BoundEmbyUsers[0].ID != "emby-u2" {
		t.Fatalf("distinct UID slot 2 should only keep emby-u2, got %+v", cfg.Cookies.GuestCookies[2].BoundEmbyUsers)
	}
}
