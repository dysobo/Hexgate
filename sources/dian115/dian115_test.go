package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type mockPortalServer struct {
	mu               sync.Mutex
	turnstileEnabled bool
	points           int
	signedInToday    bool
	unlockCalls      int
	detailCalls      int
	loginCalls       int
	lastLoginEmail   string
	forceStatus      int
	forceBody        string
	pubKey           *ecdsa.PublicKey
	proof            string
	browserCookie    string
	validToken       string
	validUsers       map[string]string // email -> password
}

func newMockPortalServer(t *testing.T) (*mockPortalServer, *httptest.Server) {
	t.Helper()
	m := &mockPortalServer{
		points:        999,
		proof:         "v2.mock-proof-token",
		browserCookie: "mock-browser-cookie-value",
		validToken:    "eyJhbGciOiJIUzI1NiJ9.eyJ1aWQiOjUwNDZ9.mock-sig",
		validUsers: map[string]string{
			"alice@example.com": "pass-alice",
			"bob@example.com":   "pass-bob",
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		forceStatus := m.forceStatus
		forceBody := m.forceBody
		m.mu.Unlock()
		if forceStatus != 0 {
			w.WriteHeader(forceStatus)
			_, _ = w.Write([]byte(forceBody))
			return
		}

		switch r.URL.Path {
		case "/api/portal/auth/browser-challenge":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":  "ok",
				"proof": m.proof,
				"ttl":   600,
			})
			return

		case "/api/portal/auth/browser-session":
			if r.Header.Get("X-Portal-Browser-Proof") != m.proof {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "browser_proof_invalid"})
				return
			}
			var body struct {
				PublicJWK ecPublicJWK `json:"public_jwk"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			xb, err1 := base64.RawURLEncoding.DecodeString(body.PublicJWK.X)
			yb, err2 := base64.RawURLEncoding.DecodeString(body.PublicJWK.Y)
			if err1 != nil || err2 != nil || len(xb) != 32 || len(yb) != 32 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			m.pubKey = &ecdsa.PublicKey{
				Curve: elliptic.P256(),
				X:     new(big.Int).SetBytes(xb),
				Y:     new(big.Int).SetBytes(yb),
			}
			m.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "__Host-portal_browser", Value: m.browserCookie, Path: "/"})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":           "ok",
				"server_time_ms": time.Now().UnixMilli(),
				"ttl":            1800,
			})
			return
		}

		// All other endpoints require valid ECDSA signature + browser cookie.
		if !m.verifySignedHeaders(r) {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "browser_proof_required", "msg": "browser proof required"})
			return
		}

		if r.URL.Path == "/api/portal/auth/policy" && r.Method == http.MethodGet {
			m.mu.Lock()
			ts := m.turnstileEnabled
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"turnstile_enabled":  ts,
				"turnstile_site_key": "",
			})
			return
		}

		if r.URL.Path == "/api/portal/auth/login" && r.Method == http.MethodPost {
			var body struct {
				Email    string `json:"email"`
				Password string `json:"password"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			wantPass, exists := m.validUsers[body.Email]
			tok := m.validToken
			if exists && wantPass == body.Password {
				m.loginCalls++
				m.lastLoginEmail = body.Email
			}
			m.mu.Unlock()
			if !exists || wantPass != body.Password {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "invalid_credentials", "msg": "邮箱或密码错误"})
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "__Host-portal_token", Value: tok, Path: "/"})
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "ok",
				"msg":  "登录成功",
			})
			return
		}

		m.mu.Lock()
		curValidTok := m.validToken
		m.mu.Unlock()
		if !strings.Contains(r.Header.Get("Cookie"), "portal_token="+curValidTok) {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "no_token", "msg": "缺少令牌"})
			return
		}

		switch r.URL.Path {
		case "/api/portal/me":
			m.mu.Lock()
			pts := m.points
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "ok",
				"user": map[string]any{
					"id":                 5046,
					"username":           "u_test",
					"nickname":           "TestUser",
					"points":             pts,
					"role":               "user",
					"vip":                false,
					"consecutive_signin": 3,
				},
				"unlock_count": 2,
			})

		case "/api/portal/resource-detail":
			m.mu.Lock()
			m.detailCalls++
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "ok",
				"resource": map[string]any{
					"id":         1001,
					"title":      "盗梦空间",
					"media_type": "movie",
					"tmdb_id":    27205,
					"imdb_id":    "tt1375666",
					"year":       2010,
				},
				"shares": []map[string]any{
					{
						"id":                   7001,
						"resource_id":          1001,
						"status":               "active",
						"share_kind":           "115",
						"unlock_cost":          8,
						"is_unlocked":          false,
						"total_size_bytes":     42949672960,
						"total_size_human":     "40.00 GB",
						"title_override":       "Inception.2010.2160p.UHD.BluRay.REMUX",
						"has_chinese_subtitle": true,
						"subtitle_label":       "特效中字",
						"file_list":            []string{"Inception.2010.2160p.REMUX.mkv"},
						"created_at":           "2026-12-01T10:00:00Z",
						"tag_decoded": map[string]any{
							"resolution":  "2160p",
							"source":      "REMUX",
							"video_codec": "HEVC",
							"hdr":         "HDR10",
							"chn_sub":     "中字",
						},
					},
					{
						"id":                   7002,
						"resource_id":          1001,
						"status":               "active",
						"share_kind":           "offline",
						"offline_type":         "magnet",
						"unlock_cost":          0,
						"is_unlocked":          false,
						"total_size_bytes":     16106127360,
						"total_size_human":     "15.00 GB",
						"offline_title":        "Inception.2010.1080p.BluRay.x264",
						"has_chinese_subtitle": false,
						"created_at":           "2026-12-02T10:00:00Z",
					},
					{
						"id":         7003,
						"status":     "expired",
						"share_kind": "115",
					},
				},
			})

		case "/api/portal/unlock":
			var body struct {
				ShareID    int64 `json:"share_id"`
				ResourceID int64 `json:"resource_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			m.mu.Lock()
			m.unlockCalls++
			cost := 8
			urlVal := "https://115cdn.com/s/sw3dian7001?password=abcd"
			shareKind := "115"
			offlineType := ""
			if body.ShareID == 7002 {
				cost = 0
				urlVal = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Inception"
				shareKind = "offline"
				offlineType = "magnet"
			}
			m.points -= cost
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "ok",
				"payload": map[string]any{
					"url_115":      urlVal,
					"receive_code": "abcd",
					"share_kind":   shareKind,
					"offline_type": offlineType,
				},
				"unlock": map[string]any{
					"cost_points": cost,
					"already":     false,
				},
			})

		case "/api/portal/signin":
			m.mu.Lock()
			already := m.signedInToday
			if !already {
				m.signedInToday = true
				m.points += 10
			}
			pts := m.points
			m.mu.Unlock()
			if already {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "already_signed",
					"msg":  "今日已签到",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":               "ok",
				"msg":                "签到成功",
				"points_delta":       10,
				"points_balance":     pts,
				"consecutive_signin": 4,
			})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return m, srv
}

func (m *mockPortalServer) verifySignedHeaders(r *http.Request) bool {
	m.mu.Lock()
	pub := m.pubKey
	proof := m.proof
	bc := m.browserCookie
	m.mu.Unlock()
	if pub == nil {
		return false
	}
	if r.Header.Get("X-Portal-Browser-Proof") != proof {
		return false
	}
	if !strings.Contains(r.Header.Get("Cookie"), "__Host-portal_browser="+bc) {
		return false
	}
	ts := r.Header.Get("X-Portal-Browser-Ts")
	nonce := r.Header.Get("X-Portal-Browser-Nonce")
	sigB64 := r.Header.Get("X-Portal-Browser-Sig")
	sigBytes, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil || len(sigBytes) != 64 {
		return false
	}
	payload := strings.Join([]string{
		"portal-browser-request/v1",
		strings.ToUpper(r.Method),
		r.URL.Path,
		ts,
		nonce,
	}, "\n")
	digest := sha256.Sum256([]byte(payload))
	rInt := new(big.Int).SetBytes(sigBytes[:32])
	sInt := new(big.Int).SetBytes(sigBytes[32:])
	return ecdsa.Verify(pub, digest[:], rInt, sInt)
}

func buildTestInstance(t *testing.T, srvURL, token string, extra map[string]any) *dian115Instance {
	t.Helper()
	p := &Dian115Plugin{}
	p.SetStateDir(t.TempDir())
	raw, err := p.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:      "dian115-test",
		Name:    "颠影测试",
		Type:    "dian115",
		BaseURL: srvURL,
		Token:   token,
		Extra:   extra,
	})
	if err != nil {
		t.Fatalf("BuildInstance failed: %v", err)
	}
	inst := raw.(*dian115Instance)
	// Remove throttle sleep in unit tests so tests complete in milliseconds.
	inst.client.minInterval = 0
	t.Cleanup(func() { _ = inst.Close() })
	return inst
}

func TestExtractPortalToken(t *testing.T) {
	const jwt = "eyJhbGciOiJIUzI1NiJ9.eyJ1aWQiOjF9.abc"
	cases := []string{
		jwt,
		"portal_token=" + jwt,
		"Cookie: portal_token=" + jwt + "; other=1",
		"foo=bar; __Host-portal_token=" + jwt + "; portal_token=old",
	}
	for _, tc := range cases {
		if got := extractPortalToken(tc); got != jwt {
			t.Fatalf("extractPortalToken(%q) = %q, want %q", tc, got, jwt)
		}
	}
}

func TestEncodeResourceKey(t *testing.T) {
	k := encodeResourceKey("tmdb", "movie", 27205, 0)
	raw, err := base64.RawURLEncoding.DecodeString(k)
	if err != nil {
		t.Fatalf("invalid base64url key %q: %v", k, err)
	}
	for i := range raw {
		raw[i] ^= resourceKeyMask[i%len(resourceKeyMask)]
	}
	if got := string(raw); got != "1|tmdb|movie|27205|0" {
		t.Fatalf("decoded key = %q, want 1|tmdb|movie|27205|0", got)
	}
}

func TestDian115SearchLazyUnlockCacheAndBudget(t *testing.T) {
	mock, srv := newMockPortalServer(t)
	defer srv.Close()

	inst := buildTestInstance(t, srv.URL, "portal_token="+mock.validToken, map[string]any{
		"auto_unlock_paid":         false,
		"max_unlock_cost_per_item": 10,
		"daily_point_budget":       30,
	})

	// 1. Diagnose verifies ECDSA signing & account points without unlocking.
	diag, err := inst.DiagnoseSource(context.Background())
	if err != nil || !diag.OK {
		t.Fatalf("DiagnoseSource failed: diag=%+v err=%v", diag, err)
	}
	if !strings.Contains(diag.Message, "999") {
		t.Fatalf("expected points 999 in diagnose message, got %q", diag.Message)
	}

	// 2. Search without TMDBID returns empty + warning and makes 0 API calls.
	emptyRes, err := inst.SearchSources(context.Background(), vfsplugin.SourceSearchRequest{Query: "盗梦空间"})
	if err != nil || len(emptyRes.Items) != 0 || len(emptyRes.Warnings) == 0 {
		t.Fatalf("expected warning for missing TMDBID, got %+v err=%v", emptyRes, err)
	}

	// 3. Search by TMDBID returns 2 active shares (expired share filtered out) with 0 unlock calls.
	res, err := inst.SearchSources(context.Background(), vfsplugin.SourceSearchRequest{
		TMDBID: 27205,
		Kind:   "movie",
	})
	if err != nil {
		t.Fatalf("SearchSources failed: %v", err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("expected 2 active items, got %d", len(res.Items))
	}
	if mock.unlockCalls != 0 {
		t.Fatalf("expected 0 unlock calls during search, got %d", mock.unlockCalls)
	}
	paid := res.Items[0]
	if !paid.RequiresUnlock || paid.UnlockCost != 8 || paid.DownloadURL != "" || paid.Provider != "115" {
		t.Fatalf("unexpected paid item metadata: %+v", paid)
	}

	// 4. Automatic unlock (AllowPaidUnlock=false) must be refused when auto_unlock_paid=false.
	if _, err := inst.FetchSourcePayload(context.Background(), vfsplugin.SourcePayloadRequest{
		ExternalID:      paid.ExternalID,
		AllowPaidUnlock: false,
	}); err == nil {
		t.Fatalf("expected auto paid unlock to be blocked when auto_unlock_paid=false")
	}
	if mock.unlockCalls != 0 {
		t.Fatalf("blocked auto unlock must not call /api/portal/unlock")
	}

	// 5. Manual unlock (AllowPaidUnlock=true) succeeds, caches locally, and never charges twice.
	p1, err := inst.FetchSourcePayload(context.Background(), vfsplugin.SourcePayloadRequest{
		ExternalID:      paid.ExternalID,
		AllowPaidUnlock: true,
	})
	if err != nil {
		t.Fatalf("manual FetchSourcePayload failed: %v", err)
	}
	if p1.Kind != "link" || !strings.Contains(p1.URL, "sw3dian7001") || p1.CostPoints != 8 {
		t.Fatalf("unexpected unlock payload: %+v", p1)
	}
	if mock.unlockCalls != 1 {
		t.Fatalf("expected exactly 1 unlock API call, got %d", mock.unlockCalls)
	}

	// Second call hits local cache -> 0 new API calls, 0 points.
	p2, err := inst.FetchSourcePayload(context.Background(), vfsplugin.SourcePayloadRequest{
		ExternalID:      paid.ExternalID,
		AllowPaidUnlock: false,
	})
	if err != nil || p2.URL != p1.URL || p2.CostPoints != 0 || !p2.AlreadyUnlocked {
		t.Fatalf("expected local cache hit, got %+v err=%v", p2, err)
	}
	if mock.unlockCalls != 1 {
		t.Fatalf("cached share must never call /api/portal/unlock again, got %d", mock.unlockCalls)
	}

	// Re-search now surfaces the cached DownloadURL with RequiresUnlock=false!
	res2, err := inst.SearchSources(context.Background(), vfsplugin.SourceSearchRequest{
		TMDBID: 27205,
		Kind:   "movie",
	})
	if err != nil {
		t.Fatalf("second SearchSources failed: %v", err)
	}
	if res2.Items[0].RequiresUnlock || !res2.Items[0].Unlocked || res2.Items[0].DownloadURL != p1.URL {
		t.Fatalf("expected cached item to be pre-unlocked on re-search, got %+v", res2.Items[0])
	}
}

func TestDian115AutoUnlockBudgetEnforcement(t *testing.T) {
	mock, srv := newMockPortalServer(t)
	defer srv.Close()

	inst := buildTestInstance(t, srv.URL, mock.validToken, map[string]any{
		"auto_unlock_paid":         true,
		"max_unlock_cost_per_item": 5, // share costs 8 -> must be blocked
		"daily_point_budget":       30,
	})
	res, err := inst.SearchSources(context.Background(), vfsplugin.SourceSearchRequest{TMDBID: 27205, Kind: "movie"})
	if err != nil || len(res.Items) == 0 {
		t.Fatalf("SearchSources failed: %v", err)
	}
	if _, err := inst.FetchSourcePayload(context.Background(), vfsplugin.SourcePayloadRequest{
		ExternalID:      res.Items[0].ExternalID,
		AllowPaidUnlock: false,
	}); err == nil || !strings.Contains(err.Error(), "单次自动解锁上限") {
		t.Fatalf("expected per-item cost cap error, got %v", err)
	}
	if mock.unlockCalls != 0 {
		t.Fatalf("expected 0 unlock calls when over cap, got %d", mock.unlockCalls)
	}
}

func TestDian115CheckinAndRiskCooldownAndTurnstile(t *testing.T) {
	mock, srv := newMockPortalServer(t)
	defer srv.Close()

	inst := buildTestInstance(t, srv.URL, mock.validToken, map[string]any{"signin_mode": "normal"})

	// First checkin awards points.
	act1, err := inst.ExecuteAction(context.Background(), "checkin", nil)
	if err != nil || !act1.OK {
		t.Fatalf("first checkin failed: %+v err=%v", act1, err)
	}
	if act1.Data["already_signed"] != false {
		t.Fatalf("expected already_signed=false on first checkin, got %+v", act1.Data)
	}

	// Second checkin handles already_signed gracefully as OK.
	act2, err := inst.ExecuteAction(context.Background(), "checkin", nil)
	if err != nil || !act2.OK || act2.Data["already_signed"] != true {
		t.Fatalf("expected already_signed=true OK on second checkin, got %+v err=%v", act2, err)
	}

	// HTTP 429 triggers risk cooldown.
	mock.mu.Lock()
	mock.forceStatus = http.StatusTooManyRequests
	mock.forceBody = `{"code":"rate_limited"}`
	mock.mu.Unlock()
	if _, err := inst.client.GetMe(context.Background()); !vfsplugin.IsRateLimited(err) {
		t.Fatalf("expected ErrCodeRateLimited on 429, got %v", err)
	}
	// Subsequent request during cooldown fails immediately without hitting server.
	mock.mu.Lock()
	mock.forceStatus = 0
	mock.mu.Unlock()
	if _, err := inst.client.GetMe(context.Background()); !vfsplugin.IsRateLimited(err) {
		t.Fatalf("expected cooldown to block immediate retry, got %v", err)
	}

	// Turnstile enabled must refuse email/password login cleanly (no bypass).
	mock.mu.Lock()
	mock.turnstileEnabled = true
	mock.mu.Unlock()
	p := &Dian115Plugin{}
	p.SetStateDir(t.TempDir())
	raw2, err := p.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:       "dian115-email",
		Name:     "EmailLogin",
		Type:     "dian115",
		BaseURL:  srv.URL,
		Username: "user@example.com",
		Password: "secret",
	})
	if err != nil {
		t.Fatalf("BuildInstance email failed: %v", err)
	}
	inst2 := raw2.(*dian115Instance)
	inst2.client.minInterval = 0
	defer inst2.Close()
	if err := inst2.LoginCheck(context.Background()); !vfsplugin.IsAuthExpired(err) || !strings.Contains(err.Error(), "Turnstile") {
		t.Fatalf("expected Turnstile fail-closed auth error, got %v", err)
	}
}

func TestDian115EmailPasswordLoginAutoReloginAndAccountSwitch(t *testing.T) {
	mock, srv := newMockPortalServer(t)
	defer srv.Close()

	stateDir := t.TempDir()
	buildEmailInst := func(email, password string) *dian115Instance {
		t.Helper()
		p := &Dian115Plugin{}
		p.SetStateDir(stateDir)
		raw, err := p.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
			ID:       "dian115-acct",
			Name:     "颠影邮箱登录",
			Type:     "dian115",
			BaseURL:  srv.URL,
			Username: email,
			Password: password,
		})
		if err != nil {
			t.Fatalf("BuildInstance(%s) failed: %v", email, err)
		}
		inst := raw.(*dian115Instance)
		inst.client.minInterval = 0
		t.Cleanup(func() { _ = inst.Close() })
		return inst
	}

	// 1. First login with email + password succeeds and reports email/password auth mode.
	inst1 := buildEmailInst("alice@example.com", "pass-alice")
	diag, err := inst1.DiagnoseSource(context.Background())
	if err != nil || !diag.OK {
		t.Fatalf("DiagnoseSource failed: diag=%+v err=%v", diag, err)
	}
	if mock.loginCalls != 1 || mock.lastLoginEmail != "alice@example.com" {
		t.Fatalf("expected 1 login call for alice, got calls=%d email=%q", mock.loginCalls, mock.lastLoginEmail)
	}
	foundAuthMode := false
	for _, chk := range diag.Checks {
		if chk.Name == "account" && strings.Contains(chk.Message, "邮箱密码自动登录") {
			foundAuthMode = true
		}
	}
	if !foundAuthMode {
		t.Fatalf("expected account check to mention 邮箱密码自动登录, got %+v", diag.Checks)
	}

	// 2. Restarting the same account reuses persisted token without calling /api/portal/auth/login again.
	inst2 := buildEmailInst("alice@example.com", "pass-alice")
	if err := inst2.LoginCheck(context.Background()); err != nil {
		t.Fatalf("cached token LoginCheck failed: %v", err)
	}
	if mock.loginCalls != 1 {
		t.Fatalf("expected persisted token reuse with 0 new login calls, got %d", mock.loginCalls)
	}

	// 3. When token expires server-side, client automatically re-logs in once and recovers.
	mock.mu.Lock()
	mock.validToken = "eyJhbGciOiJIUzI1NiJ9.eyJ1aWQiOjUwNDZ9.rotated-token"
	mock.mu.Unlock()
	if err := inst2.LoginCheck(context.Background()); err != nil {
		t.Fatalf("auto-relogin after token rotation failed: %v", err)
	}
	if mock.loginCalls != 2 {
		t.Fatalf("expected 2 total login calls after rotation, got %d", mock.loginCalls)
	}

	// 4. Switching instance email invalidates cached token for the previous account and logs in as Bob.
	inst3 := buildEmailInst("bob@example.com", "pass-bob")
	if err := inst3.LoginCheck(context.Background()); err != nil {
		t.Fatalf("account switch LoginCheck failed: %v", err)
	}
	if mock.loginCalls != 3 || mock.lastLoginEmail != "bob@example.com" {
		t.Fatalf("expected login as bob on account switch, got calls=%d email=%q", mock.loginCalls, mock.lastLoginEmail)
	}

	// 5. Explicit relogin action refreshes token on demand.
	act, err := inst3.ExecuteAction(context.Background(), "relogin", nil)
	if err != nil || !act.OK {
		t.Fatalf("relogin action failed: act=%+v err=%v", act, err)
	}
	if mock.loginCalls != 4 {
		t.Fatalf("expected 4 login calls after explicit relogin action, got %d", mock.loginCalls)
	}
}

func TestFlexibleResourceDetailDecodingAndQuerySigFallback(t *testing.T) {
	var requireQuerySig bool
	var mu sync.Mutex
	var pubKey *ecdsa.PublicKey
	const proof = "v2.flex-proof"
	const browserCookie = "flex-browser-cookie"
	const validTok = "eyJhbGciOiJIUzI1NiJ9.eyJ1aWQiOjF9.flex"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/portal/auth/browser-challenge":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "ok", "proof": proof, "ttl": 600})
			return
		case "/api/portal/auth/browser-session":
			var body struct {
				PublicJWK ecPublicJWK `json:"public_jwk"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			xb, _ := base64.RawURLEncoding.DecodeString(body.PublicJWK.X)
			yb, _ := base64.RawURLEncoding.DecodeString(body.PublicJWK.Y)
			mu.Lock()
			pubKey = &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(xb), Y: new(big.Int).SetBytes(yb)}
			mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "__Host-portal_browser", Value: browserCookie, Path: "/"})
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "ok", "server_time_ms": time.Now().UnixMilli(), "ttl": 1800})
			return
		case "/api/portal/resource-detail":
			mu.Lock()
			pk := pubKey
			needQ := requireQuerySig
			mu.Unlock()
			signedPath := r.URL.Path
			if needQ && r.URL.RawQuery != "" {
				signedPath = r.URL.Path + "?" + r.URL.RawQuery
			}
			payload := strings.Join([]string{
				"portal-browser-request/v1",
				strings.ToUpper(r.Method),
				signedPath,
				r.Header.Get("X-Portal-Browser-Ts"),
				r.Header.Get("X-Portal-Browser-Nonce"),
			}, "\n")
			sigBytes, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Portal-Browser-Sig"))
			digest := sha256.Sum256([]byte(payload))
			if pk == nil || len(sigBytes) != 64 || !ecdsa.Verify(pk, digest[:], new(big.Int).SetBytes(sigBytes[:32]), new(big.Int).SetBytes(sigBytes[32:])) {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "browser_sig_invalid", "msg": "signature mismatch"})
				return
			}
			// Return non-standard flexible JSON shapes wrapped under "data":
			// object file_list, stringified ints/bools, numeric frame_rate, empty-array tag_decoded on 2nd share.
			_, _ = w.Write([]byte(`{
				"code": "ok",
				"data": {
					"resource": {
						"id": "2001",
						"title": "广州风云",
						"media_type": "tv",
						"tmdb_id": "233970",
						"year": "2026"
					},
					"shares": [
						{
							"id": "8101",
							"resource_id": "2001",
							"status": "approved",
							"share_kind": "115",
							"unlock_cost": "8",
							"is_unlocked": 0,
							"total_size_bytes": "18135500000",
							"total_size_human": "16.89 GB",
							"file_name": "广州风云 1-4集",
							"season": "1",
							"seasons": ["1"],
							"episodes": "1,2,3,4",
							"episode_count": "4",
							"has_chinese_subtitle": "1",
							"file_list": [
								{"name": "广州风云.S01E01.4K.mkv", "size": 4500000000},
								{"file_name": "广州风云.S01E02.4K.mkv"}
							],
							"tag_decoded": {
								"resolution": "4K",
								"video_codec": "H.265",
								"frame_rate": 24,
								"chn_sub": true
							}
						},
						{
							"id": 8102,
							"status": "active",
							"share_kind": "115",
							"unlock_cost": 5,
							"file_name": "广州风云 - S01E01 - 第01集.4K.HEVC.mkv etc 6 files",
							"episode_count": 6,
							"file_list": "[\"广州风云.S01E01.mkv\"]",
							"tag_decoded": []
						}
					]
				}
			}`))
			return
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Enable query-included signature requirement to verify automatic fallback recovery.
	requireQuerySig = true

	inst := buildTestInstance(t, srv.URL, validTok, nil)
	// Keep a realistic minInterval (2s) to verify cold-start handshake does NOT sleep 2s per handshake step.
	inst.client.minInterval = 2 * time.Second

	start := time.Now()
	res, err := inst.SearchSources(context.Background(), vfsplugin.SourceSearchRequest{
		Query:  "广州风云",
		TMDBID: 233970,
		Kind:   "tv",
		Season: 1,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("SearchSources failed on flexible JSON + query-sig fallback: %v", err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("expected 2 decoded shares, got %d: %+v", len(res.Items), res.Items)
	}
	if len(res.Items[0].FilesHint) != 2 || res.Items[0].FilesHint[0] != "广州风云.S01E01.4K.mkv" {
		t.Fatalf("unexpected decoded object file_list: %+v", res.Items[0].FilesHint)
	}
	if res.Items[0].SizeBytes != 18135500000 || res.Items[0].UnlockCost != 8 {
		t.Fatalf("unexpected decoded flex numbers: size=%d cost=%d", res.Items[0].SizeBytes, res.Items[0].UnlockCost)
	}
	if len(res.Items[1].FilesHint) != 1 || res.Items[1].FilesHint[0] != "广州风云.S01E01.mkv" {
		t.Fatalf("unexpected decoded stringified file_list: %+v", res.Items[1].FilesHint)
	}
	if strings.Contains(strings.ToLower(res.Items[0].Title), "true") || !strings.Contains(res.Items[0].Title, "中字") {
		t.Fatalf("expected boolean chn_sub to render as 中字 without literal true, got %q", res.Items[0].Title)
	}
	if !strings.Contains(res.Items[0].Title, "S01E01-E04") {
		t.Fatalf("expected multi-episode range S01E01-E04 in title, got %q", res.Items[0].Title)
	}
	if !strings.Contains(res.Items[1].Title, "S01E01-E06") {
		t.Fatalf("expected inferred range S01E01-E06 from episode_count=6 in title, got %q", res.Items[1].Title)
	}
	// Note: 1st resource-detail attempt fails sig, 2nd waits minInterval (~2s), while the 2 handshake calls do NOT wait 2s each.
	if elapsed > 4500*time.Millisecond {
		t.Fatalf("expected handshake pacing to stay well below stacked minInterval delays, took %v", elapsed)
	}
}
