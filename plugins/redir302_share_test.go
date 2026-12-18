package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type stubSharePoolResolver struct {
	mu      sync.Mutex
	calls   int
	lastReq vfsplugin.StreamRequest
}

func (s *stubSharePoolResolver) SyncStreamPool(context.Context, vfsplugin.StreamPoolConfig) error {
	return nil
}

func (s *stubSharePoolResolver) ResolvePoolStream(_ context.Context, req vfsplugin.StreamRequest) (*vfsplugin.StreamResolution, error) {
	s.mu.Lock()
	s.calls++
	v := s.calls
	s.lastReq = req
	s.mu.Unlock()
	return &vfsplugin.StreamResolution{
		URL:         fmt.Sprintf("https://cdn.example.test/audio/%s?v=%d&uk=%s", req.PickCode, v, req.UserKey),
		FileName:    "01.flac",
		FileSize:    42_000_000,
		Ref:         req.PickCode,
		Mode:        vfsplugin.StreamModeRedirect,
		CacheTTLSec: 1800,
		Account:     "guest-family-1",
		DriverType:  "instant_transfer",
		Header:      http.Header{"User-Agent": []string{req.UserAgent}},
	}, nil
}

func (s *stubSharePoolResolver) InvalidateStreamCache(context.Context, vfsplugin.StreamInvalidateRequest) (*vfsplugin.StreamInvalidateResponse, error) {
	return &vfsplugin.StreamInvalidateResponse{Removed: 0, Status: "ok"}, nil
}

func (s *stubSharePoolResolver) TouchStreamLease(context.Context, vfsplugin.StreamLeaseRequest) (*vfsplugin.StreamLeaseResponse, error) {
	return &vfsplugin.StreamLeaseResponse{OK: true}, nil
}

func TestHandleAdminStreamResolveLoopbackAndPoolCache(t *testing.T) {
	stub := &stubSharePoolResolver{}
	r := &Redir302{
		logger:       zap.NewNop(),
		CacheTTL:     1800,
		poolResolver: stub,
		userKeyMap: map[string]string{
			"emby-wife": "uk_wife_bound",
		},
	}

	next := caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error {
		t.Fatal("admin stream resolve should not fall through")
		return nil
	})

	// 1. Non-loopback caller must be forbidden.
	nonLoopReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:2083/admin/stream/resolve", strings.NewReader(`{"pick_code":"pc1"}`))
	nonLoopReq.RemoteAddr = "198.51.100.50:5555"
	nonLoopRec := httptest.NewRecorder()
	if err := r.ServeHTTP(nonLoopRec, nonLoopReq, next); err != nil {
		t.Fatalf("ServeHTTP non-loopback: %v", err)
	}
	if nonLoopRec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback status = %d, want 403", nonLoopRec.Code)
	}

	// 2. Method guard & missing target validation.
	getReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:2083/admin/stream/resolve", nil)
	getReq.RemoteAddr = "127.0.0.1:5555"
	getRec := httptest.NewRecorder()
	_ = r.ServeHTTP(getRec, getReq, next)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", getRec.Code)
	}

	emptyReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:2083/admin/stream/resolve", strings.NewReader(`{}`))
	emptyReq.RemoteAddr = "127.0.0.1:5555"
	emptyRec := httptest.NewRecorder()
	_ = r.ServeHTTP(emptyRec, emptyReq, next)
	if emptyRec.Code != http.StatusBadRequest {
		t.Fatalf("empty body status = %d, want 400", emptyRec.Code)
	}

	// 3. First resolve hits stub pool and forwards mapped opaque user_key.
	body := `{"pick_code":"pc_hi_res","user_key":"emby-wife","user_agent":"DyZero/0.2","client_ip":"192.0.2.36"}`
	req1 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:2083/admin/stream/resolve", strings.NewReader(body))
	req1.RemoteAddr = "127.0.0.1:5555"
	rec1 := httptest.NewRecorder()
	if err := r.ServeHTTP(rec1, req1, next); err != nil {
		t.Fatalf("ServeHTTP req1: %v", err)
	}
	if rec1.Code != http.StatusOK {
		t.Fatalf("req1 status = %d, body=%s", rec1.Code, rec1.Body.String())
	}
	var resp1 adminStreamResolveResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("decode resp1: %v", err)
	}
	if !strings.Contains(resp1.URL, "v=1&uk=uk_wife_bound") || resp1.Account != "guest-family-1" || resp1.CacheHit {
		t.Fatalf("unexpected resp1: %+v", resp1)
	}
	if resp1.Headers["User-Agent"] != "DyZero/0.2" {
		t.Fatalf("expected UA header forwarded, got %+v", resp1.Headers)
	}

	// 4. Second identical resolve hits Redir302 cache without invoking plugin again.
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:2083/admin/stream/resolve", strings.NewReader(body))
	req2.RemoteAddr = "127.0.0.1:5556"
	rec2 := httptest.NewRecorder()
	if err := r.ServeHTTP(rec2, req2, next); err != nil {
		t.Fatalf("ServeHTTP req2: %v", err)
	}
	var resp2 adminStreamResolveResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode resp2: %v", err)
	}
	if !resp2.CacheHit || resp2.URL != resp1.URL {
		t.Fatalf("expected cache hit on req2, got %+v", resp2)
	}
	if stub.calls != 1 {
		t.Fatalf("expected 1 pool call, got %d", stub.calls)
	}

	// 5. ForceRefresh bypasses cache and gets v=2.
	forceBody := `{"pick_code":"pc_hi_res","user_key":"emby-wife","user_agent":"DyZero/0.2","client_ip":"192.0.2.36","force_refresh":true}`
	req3 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:2083/admin/stream/resolve", strings.NewReader(forceBody))
	req3.RemoteAddr = "127.0.0.1:5557"
	rec3 := httptest.NewRecorder()
	if err := r.ServeHTTP(rec3, req3, next); err != nil {
		t.Fatalf("ServeHTTP req3: %v", err)
	}
	var resp3 adminStreamResolveResponse
	if err := json.Unmarshal(rec3.Body.Bytes(), &resp3); err != nil {
		t.Fatalf("decode resp3: %v", err)
	}
	if !strings.Contains(resp3.URL, "v=2&uk=uk_wife_bound") || resp3.CacheHit {
		t.Fatalf("expected refreshed v=2 link, got %+v", resp3)
	}
	if stub.calls != 2 {
		t.Fatalf("expected 2 pool calls after force refresh, got %d", stub.calls)
	}
}

func TestHandleAdminStreamResolveCustomStorage(t *testing.T) {
	r := &Redir302{
		logger:   zap.NewNop(),
		CacheTTL: 600,
		storageEntries: []*driverEntry{
			{
				name:       "nas-webdav",
				configName: "nas-webdav",
				resolveStreamFunc: func(_ context.Context, req vfsplugin.StreamRequest) (*vfsplugin.StreamResolution, error) {
					return &vfsplugin.StreamResolution{
						URL:         "https://dav.example.test" + req.Ref,
						FileName:    "track.dsf",
						FileSize:    128_000_000,
						Mode:        vfsplugin.StreamModeRedirect,
						CacheTTLSec: 600,
						Account:     "nas-webdav",
						DriverType:  "webdav",
					}, nil
				},
			},
		},
	}

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:2083/admin/stream/resolve",
		strings.NewReader(`{"storage":"nas-webdav","path":"/Music/Album/track.dsf","user_agent":"DyZero/0.2"}`))
	req.RemoteAddr = "127.0.0.1:5558"
	rec := httptest.NewRecorder()
	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error { return nil })); err != nil {
		t.Fatalf("ServeHTTP custom storage: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp adminStreamResolveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.URL != "https://dav.example.test/Music/Album/track.dsf" || resp.DriverType != "webdav" {
		t.Fatalf("unexpected custom storage resp: %+v", resp)
	}
}
