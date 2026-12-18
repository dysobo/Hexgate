package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
)

func TestShareAPITokenLifecycleAndInstancesSanitized(t *testing.T) {
	oldConfigPath := configPath
	defer func() { configPath = oldConfigPath }()

	configPath = filepath.Join(t.TempDir(), "config.yaml")
	seedCfg := &gcfg.Config{
		Cookies: gcfg.CookiesConfig{
			MainCookies: []gcfg.CookieEntry{
				{Name: "main-115", Enabled: true, Cookie: "UID=123456_A1_999; CID=secret-cid-value; SEID=secret-seid-value"},
			},
			GuestCookies: []gcfg.CookieEntry{
				{Name: "guest-wife", Enabled: true, Cookie: "UID=654321_A1_999; CID=secret-guest-cid; SEID=secret-guest-seid"},
			},
		},
		Plugins: gcfg.PluginsConfig{
			Instances: []gcfg.PluginInstance{
				{
					ID:       "dav-1",
					Name:     "MusicDAV",
					Type:     "webdav",
					Enabled:  true,
					BaseURL:  "https://dav.example.test",
					Username: "dav-user",
					Password: "super-secret-password",
					Token:    "super-secret-token",
				},
			},
		},
	}
	if err := gcfg.Save(configPath, seedCfg); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/api/system/share-token/rotate", rotateShareAPIToken)
	r.DELETE("/api/system/share-token", revokeShareAPIToken)
	ext := r.Group("/api/ext/storage")
	ext.Use(shareAPIAuthMiddleware())
	ext.GET("/instances", handleExtStorageInstances)
	ext.POST("/stream/resolve", handleExtStorageStreamResolve)

	// 1. Before token exists, requests must be rejected with 401.
	unauthRec := httptest.NewRecorder()
	r.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/ext/storage/instances", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 before token generated, got %d", unauthRec.Code)
	}

	// 2. Rotate token.
	rotRec := httptest.NewRecorder()
	r.ServeHTTP(rotRec, httptest.NewRequest(http.MethodPost, "/api/system/share-token/rotate", nil))
	if rotRec.Code != http.StatusOK {
		t.Fatalf("rotate status = %d, body=%s", rotRec.Code, rotRec.Body.String())
	}
	var rotResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rotRec.Body.Bytes(), &rotResp); err != nil || rotResp.Token == "" {
		t.Fatalf("invalid rotate resp: %s", rotRec.Body.String())
	}

	// 3. Valid token returns sanitized instances with zero secret leakage.
	instReq := httptest.NewRequest(http.MethodGet, "/api/ext/storage/instances", nil)
	instReq.Header.Set("X-Hexgate-Token", rotResp.Token)
	instRec := httptest.NewRecorder()
	r.ServeHTTP(instRec, instReq)
	if instRec.Code != http.StatusOK {
		t.Fatalf("instances status = %d, body=%s", instRec.Code, instRec.Body.String())
	}
	bodyStr := instRec.Body.String()
	for _, secret := range []string{"secret-cid-value", "secret-seid-value", "secret-guest-cid", "super-secret-password", "super-secret-token"} {
		if strings.Contains(bodyStr, secret) {
			t.Fatalf("instances response leaked secret %q: %s", secret, bodyStr)
		}
	}
	var instResp struct {
		Instances []shareInstanceSummary `json:"instances"`
	}
	if err := json.Unmarshal(instRec.Body.Bytes(), &instResp); err != nil {
		t.Fatalf("decode instances: %v", err)
	}
	if len(instResp.Instances) < 3 {
		t.Fatalf("expected at least 3 instances (main 115, guest 115, webdav), got %+v", instResp.Instances)
	}

	// 4. Revoke token invalidates subsequent calls.
	revRec := httptest.NewRecorder()
	r.ServeHTTP(revRec, httptest.NewRequest(http.MethodDelete, "/api/system/share-token", nil))
	if revRec.Code != http.StatusOK {
		t.Fatalf("revoke status = %d", revRec.Code)
	}
	afterReq := httptest.NewRequest(http.MethodGet, "/api/ext/storage/instances", nil)
	afterReq.Header.Set("Authorization", "Bearer "+rotResp.Token)
	afterRec := httptest.NewRecorder()
	r.ServeHTTP(afterRec, afterReq)
	if afterRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after revoke, got %d", afterRec.Code)
	}
}

func TestShareAPIStreamResolveWhitelistAndForwarding(t *testing.T) {
	oldConfigPath := configPath
	defer func() { configPath = oldConfigPath }()

	configPath = filepath.Join(t.TempDir(), "config.yaml")
	if err := gcfg.Save(configPath, &gcfg.Config{
		System: gcfg.SystemConfig{
			ShareAPIToken:     "test-share-token",
			ShareAllowedPaths: []string{"/Music", "/HiRes"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var forwardedBody []byte
	mockRedir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/admin/stream/resolve" {
			http.NotFound(w, req)
			return
		}
		forwardedBody, _ = io.ReadAll(req.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"url":"https://cdn.115.test/music.flac","account":"guest-1","driver_type":"instant_transfer","cache_ttl_sec":1800}`))
	}))
	defer mockRedir.Close()
	defer setRedir302AdminEndpointsForTest([]string{mockRedir.URL})()

	gin.SetMode(gin.TestMode)
	r := gin.New()
	ext := r.Group("/api/ext/storage")
	ext.Use(shareAPIAuthMiddleware())
	ext.POST("/stream/resolve", handleExtStorageStreamResolve)

	doResolve := func(payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/ext/storage/stream/resolve", bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hexgate-Token", "test-share-token")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. Missing path while whitelist enabled -> 403.
	if rec := doResolve(`{"pick_code":"pc_movie"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("missing path under whitelist status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}

	// 2. Sibling private path -> 403.
	if rec := doResolve(`{"path":"/Movies/secret.mkv"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("disallowed path status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}

	// 3. Prefix collision (/MusicPrivate vs /Music) -> 403.
	if rec := doResolve(`{"path":"/MusicPrivate/a.flac"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("prefix collision path status = %d, want 403", rec.Code)
	}

	// 4. Path traversal -> 403 or 400 (must never succeed).
	if rec := doResolve(`{"path":"/Music/../Movies/a.mkv"}`); rec.Code == http.StatusOK {
		t.Fatalf("path traversal must be blocked, got 200")
	}

	// 5. Allowed path succeeds and strips pick_code under whitelist mode to prevent mismatch bypass.
	rec := doResolve(`{"path":"/Music/Album/01.flac","pick_code":"pc_ignored_under_whitelist","user_key":"dyzero:wife","user_agent":"DyZero/0.2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("allowed path status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var forwarded shareStreamResolveRequest
	if err := json.Unmarshal(forwardedBody, &forwarded); err != nil {
		t.Fatalf("decode forwarded payload: %v", err)
	}
	if forwarded.Path != "/Music/Album/01.flac" || forwarded.PickCode != "" || forwarded.UserKey != "dyzero:wife" {
		t.Fatalf("unexpected forwarded payload: %+v", forwarded)
	}
	if !strings.Contains(rec.Body.String(), `"https://cdn.115.test/music.flac"`) {
		t.Fatalf("unexpected response body: %s", rec.Body.String())
	}
}
