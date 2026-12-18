package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"

	"github.com/Qoo-330ml/Hexgate/internal/pluginhost"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

func TestExtract115SourceFromStringParsesStorageSTRM(t *testing.T) {
	got := extract115SourceFromString("http://127.0.0.1:2083/strm/api/302?storage=quark-box&path=%2FMovies%2FDune.mkv", "127.0.0.1:2083")
	name, p, ok := embyStorageFromCacheValue(got)
	if !ok || name != "quark-box" || p != "/Movies/Dune.mkv" {
		t.Fatalf("unexpected extracted storage source: got=%q name=%q path=%q ok=%v", got, name, p, ok)
	}
	if _, isPlainPath := embyPathFromCacheValue(got); isPlainPath {
		t.Fatalf("storage cache value should not be treated as plain 115 path: %q", got)
	}
}

func TestRedir302ServeStorageWebDAVProxyProtectsAuth(t *testing.T) {
	var seenAuth string
	var seenRange string
	davSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		switch r.Method {
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/dav/Media/Show.mkv</D:href>
    <D:propstat><D:prop><D:getcontentlength>10</D:getcontentlength><D:resourcetype/></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
  </D:response>
</D:multistatus>`)
		case http.MethodGet:
			seenRange = r.Header.Get("Range")
			w.Header().Set("Content-Length", "10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "0123456789")
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer davSrv.Close()

	drv, err := pluginhost.NewRemoteVFSDriver(pluginhost.Default(), vfsplugin.InstanceConfig{
		ID:       "dav-cloud",
		Name:     "dav-cloud",
		Type:     "webdav",
		Enabled:  true,
		BaseURL:  davSrv.URL + "/dav",
		RootPath: "/Media",
		Username: "alice",
		Password: "secret",
	})
	if err != nil {
		t.Fatalf("NewRemoteVFSDriver failed: %v", err)
	}

	r := &Redir302{
		logger:           zap.NewNop(),
		StandardSTRMHost: "127.0.0.1:2083",
		storageEntries: []*driverEntry{
			{
				vfsDriver:  drv,
				name:       "dav-cloud",
				configName: "dav-cloud",
			},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:2083/strm/api/302?storage=dav-cloud&path=%2FShow.mkv", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Range", "bytes=0-9")
	rec := httptest.NewRecorder()
	nextCalled := false
	next := caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error {
		nextCalled = true
		return nil
	})

	if err := r.ServeHTTP(rec, req, next); err != nil {
		t.Fatalf("ServeHTTP error: %v", err)
	}
	if nextCalled {
		t.Fatal("expected redir302 to handle storage request instead of passing to next")
	}
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "0123456789" {
		t.Fatalf("expected proxied 206 WebDAV stream, got code=%d body=%q", rec.Code, rec.Body.String())
	}
	if seenAuth == "" || seenRange != "bytes=0-9" {
		t.Fatalf("expected proxied WebDAV auth & range forwarding, auth=%q range=%q", seenAuth, seenRange)
	}
	if rec.Header().Get("Location") != "" {
		t.Fatalf("WebDAV proxy should not redirect Location, got %q", rec.Header().Get("Location"))
	}
}

func TestRedir302ServeStorageOpenListRedirectsCleanly(t *testing.T) {
	openSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 200,
			"data": map[string]any{
				"name":    "Movie.mkv",
				"size":    4096,
				"is_dir":  false,
				"raw_url": "https://cdn.example.com/signed/Movie.mkv",
			},
		})
	}))
	defer openSrv.Close()

	drv, err := pluginhost.NewRemoteVFSDriver(pluginhost.Default(), vfsplugin.InstanceConfig{
		ID:      "quark-ol",
		Name:    "quark-ol",
		Type:    "openlist",
		Enabled: true,
		BaseURL: openSrv.URL,
		Token:   "tok",
	})
	if err != nil {
		t.Fatalf("NewRemoteVFSDriver failed: %v", err)
	}

	r := &Redir302{
		logger:           zap.NewNop(),
		StandardSTRMHost: "127.0.0.1:2083",
		storageEntries: []*driverEntry{
			{
				vfsDriver:  drv,
				name:       "quark-ol",
				configName: "quark-ol",
			},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:2083/strm/api/302?storage=quark-ol&path=%2FMovie.mkv", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error {
		t.Fatal("should not fall through to next")
		return nil
	})); err != nil {
		t.Fatalf("ServeHTTP error: %v", err)
	}
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://cdn.example.com/signed/Movie.mkv" {
		t.Fatalf("expected 302 to OpenList raw_url, got code=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestResolvePlaybackInfoDirectURLAndPrewarmForStorage(t *testing.T) {
	openHits := 0
	openSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openHits++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 200,
			"data": map[string]any{
				"name":    "Movie.mkv",
				"size":    4096,
				"is_dir":  false,
				"raw_url": "https://cdn.example.com/signed/Movie.mkv",
			},
		})
	}))
	defer openSrv.Close()

	openDrv, err := pluginhost.NewRemoteVFSDriver(pluginhost.Default(), vfsplugin.InstanceConfig{
		ID:      "quark-ol",
		Name:    "quark-ol",
		Type:    "openlist",
		Enabled: true,
		BaseURL: openSrv.URL,
		Token:   "tok",
	})
	if err != nil {
		t.Fatalf("NewRemoteVFSDriver(openlist) failed: %v", err)
	}

	davSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PROPFIND" {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/dav/Show.mkv</D:href>
    <D:propstat><D:prop><D:getcontentlength>10</D:getcontentlength><D:resourcetype/></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
  </D:response>
</D:multistatus>`)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer davSrv.Close()

	davDrv, err := pluginhost.NewRemoteVFSDriver(pluginhost.Default(), vfsplugin.InstanceConfig{
		ID:       "dav-cloud",
		Name:     "dav-cloud",
		Type:     "webdav",
		Enabled:  true,
		BaseURL:  davSrv.URL + "/dav",
		Username: "alice",
		Password: "secret",
	})
	if err != nil {
		t.Fatalf("NewRemoteVFSDriver(webdav) failed: %v", err)
	}

	r := &Redir302{
		logger:           zap.NewNop(),
		StandardSTRMHost: "127.0.0.1:2083",
		storageEntries: []*driverEntry{
			{vfsDriver: openDrv, name: "quark-ol", configName: "quark-ol"},
			{vfsDriver: davDrv, name: "dav-cloud", configName: "dav-cloud"},
		},
	}

	directURL, fileName, trace := r.resolvePlaybackInfoDirectURL(
		context.Background(),
		embyStorageCacheValue("quark-ol", "/Movie.mkv"),
		nil,
		"127.0.0.1",
		"",
		"Infuse/8",
		false,
	)
	if directURL != "https://cdn.example.com/signed/Movie.mkv" || fileName != "Movie.mkv" || trace != "openlist" {
		t.Fatalf("unexpected openlist direct URL result: url=%q file=%q trace=%q", directURL, fileName, trace)
	}

	proxyURL, proxyFile, proxyTrace := r.resolvePlaybackInfoDirectURL(
		context.Background(),
		embyStorageCacheValue("dav-cloud", "/Show.mkv"),
		nil,
		"127.0.0.1",
		"",
		"Infuse/8",
		false,
	)
	if proxyURL != "" || proxyFile != "Show.mkv" || proxyTrace != "storage_proxy" {
		t.Fatalf("expected webdav proxy mode to preserve STRM URL, got url=%q file=%q trace=%q", proxyURL, proxyFile, proxyTrace)
	}

	beforeHits := openHits
	r.runPrewarmEmbyRedirectURL(
		context.Background(),
		"item-openlist-1",
		embyStorageCacheValue("quark-ol", "/Movie.mkv"),
		nil,
		"127.0.0.1",
		"",
		"Infuse/8",
	)
	if openHits != beforeHits+1 {
		t.Fatalf("expected prewarm to hit OpenList storage directly once, delta=%d", openHits-beforeHits)
	}
}

func TestRedir302StorageEntryHostPolicyEmbyBinding(t *testing.T) {
	r := &Redir302{
		storageEntries: []*driverEntry{
			{name: "ol-default", priority: 1},
			{name: "ol-alice", priority: 5, boundEmbyUsers: []string{"user-alice"}},
		},
	}

	if got := r.findStorageEntryForUser("", "user-alice"); got == nil || got.name != "ol-alice" {
		t.Fatalf("expected bound Emby user to select ol-alice, got %+v", got)
	}
	if got := r.findStorageEntryForUser("ol-default", "user-alice"); got == nil || got.name != "ol-default" {
		t.Fatalf("expected explicit storage name to override Emby binding, got %+v", got)
	}
	if got := r.findStorageEntryForUser("", "user-bob"); got == nil || got.name != "ol-alice" {
		t.Fatalf("expected highest priority fallback when unbound, got %+v", got)
	}
}

type mockExternalPoolPlugin struct {
	mu          syncBoolMock
	lastReq     vfsplugin.StreamRequest
	invalidated []vfsplugin.StreamInvalidateRequest
	leases      []vfsplugin.StreamLeaseRequest
	version     int
}

type syncBoolMock struct {
	ch chan struct{}
}

func (m *mockExternalPoolPlugin) Manifest() vfsplugin.Manifest {
	return vfsplugin.Manifest{ID: "115", DisplayName: "115", APIVersion: vfsplugin.APIVersion}
}

func (m *mockExternalPoolPlugin) BuildInstance(context.Context, vfsplugin.InstanceConfig) (vfsplugin.Instance, error) {
	return nil, nil
}

func (m *mockExternalPoolPlugin) SyncStreamPool(context.Context, vfsplugin.StreamPoolConfig) error {
	return nil
}

func (m *mockExternalPoolPlugin) ResolvePoolStream(_ context.Context, req vfsplugin.StreamRequest) (*vfsplugin.StreamResolution, error) {
	m.lastReq = req
	m.version++
	return &vfsplugin.StreamResolution{
		URL:        fmt.Sprintf("https://cdn.example.test/%s?v=%d&uk=%s", req.PickCode, m.version, req.UserKey),
		FileName:   "pool-video.mkv",
		Ref:        req.PickCode,
		Mode:       vfsplugin.StreamModeRedirect,
		Account:    "main-pool-1",
		DriverType: "instant_transfer",
		Header:     http.Header{"User-Agent": []string{req.UserAgent}},
	}, nil
}

func (m *mockExternalPoolPlugin) InvalidateStreamCache(_ context.Context, req vfsplugin.StreamInvalidateRequest) (*vfsplugin.StreamInvalidateResponse, error) {
	m.invalidated = append(m.invalidated, req)
	return &vfsplugin.StreamInvalidateResponse{Removed: 1, Status: "ok"}, nil
}

func (m *mockExternalPoolPlugin) TouchStreamLease(_ context.Context, req vfsplugin.StreamLeaseRequest) (*vfsplugin.StreamLeaseResponse, error) {
	m.leases = append(m.leases, req)
	return &vfsplugin.StreamLeaseResponse{OK: true, Account: req.Account}, nil
}

func TestRedir302ExternalPoolUDSResolveAndInvalidate(t *testing.T) {
	sock := filepath.Join("/tmp", fmt.Sprintf("hg-r302-uds-%d.sock", time.Now().UnixNano()))
	t.Cleanup(func() { _ = os.Remove(sock) })

	plug := &mockExternalPoolPlugin{}
	ln, srv, err := vfsplugin.StartUDS(sock, plug)
	if err != nil {
		t.Fatalf("StartUDS failed: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	client := vfsplugin.NewClient(sock)
	r := &Redir302{
		logger:           zap.NewNop(),
		StandardSTRMHost: "127.0.0.1:2083",
		CacheTTL:         1800,
		poolResolver:     client,
		userKeyMap: map[string]string{
			"emby-u-7": "uk_opaque_7",
		},
	}

	signedURL := r.signSTRMURL("http://127.0.0.1:2083/strm/api/302?pickcode=pc777&UserId=emby-u-7", "emby-u-7")
	req := httptest.NewRequest(http.MethodGet, signedURL, nil)
	req.Header.Set("User-Agent", "Infuse/8")
	req.RemoteAddr = "203.0.113.55:1234"
	rec := httptest.NewRecorder()
	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error {
		t.Fatal("should not fall through to next")
		return nil
	})); err != nil {
		t.Fatalf("ServeHTTP failed: %v", err)
	}
	if rec.Code != http.StatusFound || !strings.Contains(rec.Header().Get("Location"), "v=1&uk=uk_opaque_7") {
		t.Fatalf("unexpected 302 response: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	if plug.lastReq.UserKey != "uk_opaque_7" || plug.lastReq.ClientIP != "203.0.113.55" {
		t.Fatalf("expected opaque userKey and clientIP forwarded, got %+v", plug.lastReq)
	}

	invReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:2083/admin/cache/invalidate", strings.NewReader(`{"pickcode":"pc777"}`))
	invReq.RemoteAddr = "127.0.0.1:1234"
	invRec := httptest.NewRecorder()
	if err := r.ServeHTTP(invRec, invReq, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error { return nil })); err != nil {
		t.Fatalf("invalidate ServeHTTP failed: %v", err)
	}
	if invRec.Code != http.StatusOK || len(plug.invalidated) != 1 || plug.invalidated[0].PickCode != "pc777" {
		t.Fatalf("expected plugin cache invalidation via UDS, code=%d inv=%+v", invRec.Code, plug.invalidated)
	}
}

func TestRedir302StorageStreamCachingAndRelativePathNormalization(t *testing.T) {
	var calls int
	var seenRefs []string
	r := &Redir302{
		logger:           zap.NewNop(),
		StandardSTRMHost: "127.0.0.1:2083",
		storageEntries: []*driverEntry{
			{
				name:       "alipan-main",
				configName: "alipan-main",
				resolveStreamFunc: func(_ context.Context, req vfsplugin.StreamRequest) (*vfsplugin.StreamResolution, error) {
					calls++
					seenRefs = append(seenRefs, req.Ref)
					return &vfsplugin.StreamResolution{
						URL:         fmt.Sprintf("https://oss.alipan.example/movie.mkv?v=%d", calls),
						FileName:    "Dune.mkv",
						Mode:        vfsplugin.StreamModeRedirect,
						CacheTTLSec: 600,
						Account:     "alipan-main",
						DriverType:  "alipan",
					}, nil
				},
			},
		},
	}

	// First request uses a relative path without leading "/" (legacy incremental STRM format).
	req1 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:2083/strm/api/302?storage=alipan-main&path=Movies%2FDune.mkv", nil)
	req1.RemoteAddr = "127.0.0.1:1234"
	req1.Header.Set("User-Agent", "Infuse/8")
	req1.Header.Set("Range", "bytes=0-1023")
	rec1 := httptest.NewRecorder()
	if err := r.ServeHTTP(rec1, req1, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error {
		t.Fatal("should not fall through to next")
		return nil
	})); err != nil {
		t.Fatalf("first ServeHTTP failed: %v", err)
	}
	if rec1.Code != http.StatusFound || rec1.Header().Get("Location") != "https://oss.alipan.example/movie.mkv?v=1" {
		t.Fatalf("unexpected first 302: code=%d loc=%q", rec1.Code, rec1.Header().Get("Location"))
	}
	if !strings.Contains(rec1.Header().Get("Content-Disposition"), "Dune.mkv") {
		t.Fatalf("expected Content-Disposition with Dune.mkv, got %q", rec1.Header().Get("Content-Disposition"))
	}

	// Second request with leading "/" and next Range should hit cache without re-calling upstream.
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:2083/strm/api/302?storage=alipan-main&path=%2FMovies%2FDune.mkv", nil)
	req2.RemoteAddr = "127.0.0.1:1234"
	req2.Header.Set("User-Agent", "Infuse/8")
	req2.Header.Set("Range", "bytes=1024-2047")
	rec2 := httptest.NewRecorder()
	if err := r.ServeHTTP(rec2, req2, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error {
		t.Fatal("should not fall through to next")
		return nil
	})); err != nil {
		t.Fatalf("second ServeHTTP failed: %v", err)
	}
	if rec2.Code != http.StatusFound || rec2.Header().Get("Location") != "https://oss.alipan.example/movie.mkv?v=1" {
		t.Fatalf("unexpected second 302: code=%d loc=%q", rec2.Code, rec2.Header().Get("Location"))
	}
	if calls != 1 {
		t.Fatalf("expected cached storage stream to call upstream once, got %d", calls)
	}
	if len(seenRefs) != 1 || seenRefs[0] != "/Movies/Dune.mkv" {
		t.Fatalf("expected normalized ref /Movies/Dune.mkv, got %v", seenRefs)
	}

	items := r.listDirectCacheEntries(time.Now())
	if len(items) != 1 || items[0].DriverType != "alipan" || items[0].FileName != "Dune.mkv" {
		t.Fatalf("expected storage direct cache entry visible in admin list, got %+v", items)
	}
}

func TestRedir302StorageProxyDoesNotInject115Headers(t *testing.T) {
	var seenUA, seenReferer, seenRange string
	ossSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA = r.Header.Get("User-Agent")
		seenReferer = r.Header.Get("Referer")
		seenRange = r.Header.Get("Range")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "oss-bytes")
	}))
	defer ossSrv.Close()

	r := &Redir302{
		logger:           zap.NewNop(),
		StandardSTRMHost: "127.0.0.1:2083",
		cdnClient:        ossSrv.Client(),
		storageEntries: []*driverEntry{
			{
				name:       "alipan-proxy",
				configName: "alipan-proxy",
				resolveStreamFunc: func(_ context.Context, _ vfsplugin.StreamRequest) (*vfsplugin.StreamResolution, error) {
					return &vfsplugin.StreamResolution{
						URL:         ossSrv.URL + "/video.mkv",
						FileName:    "video.mkv",
						Mode:        vfsplugin.StreamModeProxy,
						CacheTTLSec: 600,
						Account:     "alipan-proxy",
						DriverType:  "alipan",
					}, nil
				},
			},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:2083/strm/api/302?storage=alipan-proxy&path=%2Fvideo.mkv", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("User-Agent", "Mozilla/5.0 EmbyWeb")
	req.Header.Set("Range", "bytes=0-8")
	rec := httptest.NewRecorder()
	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error {
		t.Fatal("should not fall through to next")
		return nil
	})); err != nil {
		t.Fatalf("ServeHTTP failed: %v", err)
	}
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "oss-bytes" {
		t.Fatalf("unexpected proxied response: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if seenReferer != "" {
		t.Fatalf("non-115 storage proxy must not inject 115 Referer, got %q", seenReferer)
	}
	if strings.Contains(seenUA, "115disk") || seenUA != "Mozilla/5.0 EmbyWeb" {
		t.Fatalf("expected client UA forwarded without 115disk UA, got %q", seenUA)
	}
	if seenRange != "bytes=0-8" {
		t.Fatalf("expected Range forwarded, got %q", seenRange)
	}
}
