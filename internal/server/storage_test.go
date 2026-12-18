package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"gopkg.in/yaml.v3"
)

func TestResolveServerDualDriverAndStorageEndpoints(t *testing.T) {
	openSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/fs/get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]any{"name": "/", "is_dir": true},
			})
		case "/api/fs/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200,
				"data": map[string]any{
					"content": []map[string]any{
						{"name": "Movies", "is_dir": true},
						{"name": "readme.txt", "is_dir": false},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 404, "message": "not found"})
		}
	}))
	defer openSrv.Close()

	cfg := &gcfg.Config{
		Plugins: gcfg.PluginsConfig{
			Instances: []gcfg.PluginInstance{
				{
					ID:       "openlist-quark-ol",
					Name:     "quark-ol",
					Type:     "openlist",
					Category: "storage",
					Enabled:  true,
					BaseURL:  openSrv.URL,
					Token:    "secret-token",
				},
			},
		},
	}

	resolved, err := resolveServerDualDriver(cfg, "")
	if err != nil {
		t.Fatalf("resolveServerDualDriver failed: %v", err)
	}
	if resolved.StorageType != "openlist" || resolved.Name != "quark-ol" {
		t.Fatalf("unexpected resolved driver: %+v", resolved)
	}

	prevCfgPath := configPath
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	raw, _ := yaml.Marshal(cfg)
	if err := os.WriteFile(cfgPath, raw, 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	configPath = cfgPath
	defer func() { configPath = prevCfgPath }()

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/storages", listConfiguredStorages)
	r.POST("/api/storages/test", testConfiguredStorage)
	r.GET("/api/storages/folders", listStorageFolders)

	// 1. List storages redacts password/token
	req := httptest.NewRequest(http.MethodGet, "/api/storages", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/storages status=%d body=%s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("secret-token")) {
		t.Fatalf("storage summary leaked token: %s", rec.Body.String())
	}

	// 2. Test storage connection
	payload, _ := json.Marshal(cfg.Plugins.Instances[0])
	req2 := httptest.NewRequest(http.MethodPost, "/api/storages/test", bytes.NewReader(payload))
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !bytes.Contains(rec2.Body.Bytes(), []byte(`"ok":true`)) {
		t.Fatalf("POST /api/storages/test failed: status=%d body=%s", rec2.Code, rec2.Body.String())
	}

	// 3. List storage folders
	req3 := httptest.NewRequest(http.MethodGet, "/api/storages/folders?driver_name=quark-ol", nil)
	rec3 := httptest.NewRecorder()
	r.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || !bytes.Contains(rec3.Body.Bytes(), []byte(`"Movies"`)) {
		t.Fatalf("GET /api/storages/folders failed: status=%d body=%s", rec3.Code, rec3.Body.String())
	}
}

func TestListConfiguredStoragesAccountMetadataAndDefault(t *testing.T) {
	cfg := &gcfg.Config{
		Subscription: gcfg.SubscriptionConfig{
			DefaultStorageID: "主力115 微信小程序",
		},
		Plugins: gcfg.PluginsConfig{
			Instances: []gcfg.PluginInstance{
				{
					ID:       "ol-home",
					Name:     "家里NAS",
					Type:     "openlist",
					Category: "storage",
					Enabled:  true,
					BaseURL:  "http://192.168.1.2:5244",
					Username: "admin",
				},
			},
		},
		Cookies: gcfg.CookiesConfig{
			MainCookies: []gcfg.CookieEntry{
				{
					Name:    "主力115 微信小程序",
					Enabled: true,
					Cookie:  "UID=89231102_R1_1760012; CID=abc; SEID=def",
				},
				{
					Name:    "主力115 115 iOS",
					Enabled: true,
					Cookie:  "UID=89231102_R2_1760013; CID=xyz; SEID=uvw",
				},
			},
		},
	}

	prevCfgPath := configPath
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	raw, _ := yaml.Marshal(cfg)
	if err := os.WriteFile(cfgPath, raw, 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	configPath = cfgPath
	defer func() { configPath = prevCfgPath }()

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/storages", listConfiguredStorages)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/storages", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/storages status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Storages []struct {
			ID           string   `json:"id"`
			Name         string   `json:"name"`
			Type         string   `json:"type"`
			Username     string   `json:"username"`
			UID          string   `json:"uid"`
			CookieCount  int      `json:"cookie_count"`
			AccountLabel string   `json:"account_label"`
			IsDefault    bool     `json:"is_default"`
			Aliases      []string `json:"aliases"`
		} `json:"storages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Storages) != 2 {
		t.Fatalf("expected 2 storages, got %+v", resp.Storages)
	}

	ol := resp.Storages[0]
	if ol.AccountLabel != "admin @ 192.168.1.2:5244" || ol.IsDefault {
		t.Fatalf("unexpected OpenList storage metadata: %+v", ol)
	}

	acc115 := resp.Storages[1]
	if acc115.Name != "主力115" || acc115.UID != "89231102" || acc115.CookieCount != 2 || !acc115.IsDefault {
		t.Fatalf("unexpected 115 storage metadata: %+v", acc115)
	}
	if acc115.AccountLabel != "UID 89231102 · 2终端" {
		t.Fatalf("unexpected 115 account_label = %q", acc115.AccountLabel)
	}
}
