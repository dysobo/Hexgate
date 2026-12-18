package gcfg

import "testing"

func TestExtract115CookieUID(t *testing.T) {
	cases := []struct {
		cookie string
		want   string
	}{
		{"UID=89231102_R1_1760012; CID=abc; SEID=def", "89231102"},
		{"CID=abc; uid=4012988_A1_999; SEID=def", "4012988"},
		{"UID=admin", "admin"},
		{"CID=abc; SEID=def", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := Extract115CookieUID(tc.cookie); got != tc.want {
			t.Errorf("Extract115CookieUID(%q) = %q, want %q", tc.cookie, got, tc.want)
		}
	}
}

func TestStrip115CookieAppSuffix(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Qoo 微信小程序", "Qoo"},
		{"Qoo 网页版", "Qoo"},
		{"Qoo 115 iOS", "Qoo"},
		{"Qoo 115 Android", "Qoo"},
		{"Qoo 115 iPad", "Qoo"},
		{"主号 QAndroid", "主号"},
		{"小号A TV", "小号A"},
		{"微信小程序", "微信小程序"},
		{"MyTV", "MyTV"},
		{"115主号", "115主号"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := Strip115CookieAppSuffix(tc.in); got != tc.want {
			t.Errorf("Strip115CookieAppSuffix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLogical115AccountsDeduplicatesSameUIDAndResolvesAliases(t *testing.T) {
	cfg := &Config{
		Cookies: CookiesConfig{
			MainCookies: []CookieEntry{
				{Name: "Qoo 微信小程序", Enabled: true, Cookie: "UID=89231102_R1_1; CID=1"},
				{Name: "Qoo 网页版", Enabled: true, Cookie: "UID=89231102_A1_2; CID=2"},
				{Name: "Qoo 115 iOS", Enabled: false, Cookie: "UID=89231102_D1_3; CID=3"},
			},
			GuestCookies: []CookieEntry{
				{Name: "小号A QAndroid", Enabled: true, Cookie: "UID=4012988_Q1_1; CID=4"},
				{Name: "小号A TV", Enabled: true, Cookie: "UID=4012988_T1_2; CID=5"},
				// Same UID as admin should not duplicate as a separate guest account.
				{Name: "Qoo 访客重复", Enabled: true, Cookie: "UID=89231102_H1_4; CID=6"},
			},
		},
	}

	mainAccounts := cfg.LogicalMain115Accounts()
	if len(mainAccounts) != 1 {
		t.Fatalf("LogicalMain115Accounts = %d, want 1: %+v", len(mainAccounts), mainAccounts)
	}
	if mainAccounts[0].Name != "Qoo" || mainAccounts[0].CookieCount != 2 || mainAccounts[0].UID != "89231102" {
		t.Fatalf("unexpected main account: %+v", mainAccounts[0])
	}

	allAccounts := cfg.LogicalAll115Accounts()
	if len(allAccounts) != 2 {
		t.Fatalf("LogicalAll115Accounts = %d, want 2: %+v", len(allAccounts), allAccounts)
	}
	if allAccounts[0].Name != "Qoo" || allAccounts[0].Role != "admin" {
		t.Fatalf("unexpected allAccounts[0]: %+v", allAccounts[0])
	}
	if allAccounts[1].Name != "小号A" || allAccounts[1].Role != "guest" || allAccounts[1].CookieCount != 2 {
		t.Fatalf("unexpected allAccounts[1]: %+v", allAccounts[1])
	}

	// Clean name, active sibling cookie name, disabled sibling cookie name, legacy index, and UID all resolve.
	for _, key := range []string{"Qoo", "Qoo 微信小程序", "Qoo 网页版", "Qoo 115 iOS", "cookie:0", "cookie:1", "uid:89231102", "cookie:uid:89231102"} {
		acc := cfg.FindLogicalMain115Account(key)
		if acc == nil || acc.UID != "89231102" {
			t.Fatalf("FindLogicalMain115Account(%q) = %+v, want UID 89231102", key, acc)
		}
	}

	// FindDualDriverByName and FindIdleDualDriverByName support clean account name and prefer same-UID idle sibling.
	ref := cfg.FindDualDriverByName("Qoo")
	if ref == nil || ref.Cookie == nil || ref.Cookie.Cookie != "UID=89231102_R1_1; CID=1" {
		t.Fatalf("FindDualDriverByName(Qoo) = %+v", ref)
	}
	idleRef := cfg.FindIdleDualDriverByName("Qoo", func(name string) bool { return name == "Qoo 微信小程序" })
	if idleRef == nil || idleRef.Cookie == nil || idleRef.Cookie.Name != "Qoo 网页版" {
		t.Fatalf("FindIdleDualDriverByName(Qoo) = %+v, want Qoo 网页版", idleRef)
	}

	if !cfg.SameLogical115Account("Qoo 微信小程序", "Qoo 网页版") {
		t.Fatal("expected same-UID sibling cookies to be recognized as the same logical 115 account")
	}
	if cfg.SameLogical115Account("Qoo", "小号A") {
		t.Fatal("expected different-UID accounts not to be considered the same account")
	}
}

func TestLogical115AccountsKeepsDistinctUIDsAndDisambiguatesNameCollision(t *testing.T) {
	cfg := &Config{
		Cookies: CookiesConfig{
			MainCookies: []CookieEntry{
				{Name: "Qoo 微信小程序", Enabled: true, Cookie: "UID=1001_R1_1; CID=1"},
				{Name: "Qoo 网页版", Enabled: true, Cookie: "UID=2002_A1_2; CID=2"},
				{Name: "无UID一号", Enabled: true, Cookie: "CID=3; SEID=4"},
				{Name: "无UID二号", Enabled: true, Cookie: "CID=5; SEID=6"},
			},
		},
	}

	accounts := cfg.LogicalMain115Accounts()
	if len(accounts) != 4 {
		t.Fatalf("expected 4 distinct accounts, got %d: %+v", len(accounts), accounts)
	}
	if accounts[0].Name == accounts[1].Name {
		t.Fatalf("distinct UID accounts should not collide on display name: %q vs %q", accounts[0].Name, accounts[1].Name)
	}
}
