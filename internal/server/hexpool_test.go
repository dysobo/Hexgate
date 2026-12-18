package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
)

func TestHexPoolManualShareEndpointsForbidden(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.POST("/api/hexpool/publish/paths", postHexPoolPublishPathsHandler)
	r.PUT("/api/hexpool/published/:id", toggleHexPoolPublishedHandler)
	r.DELETE("/api/hexpool/published/:id", deleteHexPoolPublishedHandler)

	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/hexpool/publish/paths", `{"driver_name":"115主号","paths":["/video"]}`},
		{http.MethodPut, "/api/hexpool/published/1", `{"enabled":false}`},
		{http.MethodDelete, "/api/hexpool/published/1", ""},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s %s: expected 403 Forbidden, got %d (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func TestPutHexPoolConfigStripsManualPublishScopeFields(t *testing.T) {
	gin.SetMode(gin.TestMode)

	origPath := configPath
	origCfg := config
	defer func() {
		configPath = origPath
		config = origCfg
	}()

	tmpCfgPath := filepath.Join(t.TempDir(), "config.yaml")
	initial := &gcfg.Config{
		Strm: gcfg.StrmConfig{
			Tasks: []gcfg.StrmTask{
				{Name: "电影", Enabled: false, Path: "/video/电影"},
			},
		},
	}
	if err := gcfg.Save(tmpCfgPath, initial); err != nil {
		t.Fatalf("save initial config: %v", err)
	}
	configPath = tmpCfgPath
	config = initial

	r := gin.New()
	r.PUT("/api/hexpool/config", putHexPoolConfigHandler)

	body := `{
		"enabled": false,
		"publish_mode": "manual",
		"publish_driver": "custom-115",
		"publish_dirs": ["/custom/dir"],
		"auto_sync_interval_min": 60,
		"assist_enabled": true
	}`
	req := httptest.NewRequest(http.MethodPut, "/api/hexpool/config", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", w.Code, w.Body.String())
	}

	var resp struct {
		Config gcfg.HexPoolConfig `json:"config"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Config.PublishMode != "" || resp.Config.PublishDriver != "" || len(resp.Config.PublishDirs) != 0 {
		t.Fatalf("expected manual publish scope fields stripped, got %+v", resp.Config)
	}
	saved, err := gcfg.Load(tmpCfgPath)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	if saved.HexPool.PublishMode != "" || saved.HexPool.PublishDriver != "" || len(saved.HexPool.PublishDirs) != 0 {
		t.Fatalf("expected manual publish scope fields stripped in saved yaml, got %+v", saved.HexPool)
	}
}
