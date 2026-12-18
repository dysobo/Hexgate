package plugins

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/playbackstate"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestApplyConfigValuesRespectsLockedEmbyConfig(t *testing.T) {
	r := &Redir302{
		EmbyURL:        "http://extra.emby",
		EmbyAPIKey:     "extra-key",
		LockEmbyConfig: true,
	}

	r.applyConfigValues(&gcfg.Config{
		System: gcfg.SystemConfig{Host: "127.0.0.1"},
		Emby: gcfg.EmbyConfig{
			URL:    "http://main.emby",
			APIKey: "main-key",
		},
	})

	if r.EmbyURL != "http://extra.emby" {
		t.Fatalf("EmbyURL = %q, want locked extra URL", r.EmbyURL)
	}
	if r.EmbyAPIKey != "extra-key" {
		t.Fatalf("EmbyAPIKey = %q, want locked extra key", r.EmbyAPIKey)
	}
	if r.StandardSTRMHost != "127.0.0.1:2083" {
		t.Fatalf("StandardSTRMHost = %q, want 127.0.0.1:2083", r.StandardSTRMHost)
	}
}

func TestApplyConfigValuesRespectsLockedStandardSTRMHost(t *testing.T) {
	r := &Redir302{
		StandardSTRMHost:     "127.0.0.1:2077",
		LockStandardSTRMHost: true,
	}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var restored Redir302
	if err := json.Unmarshal(body, &restored); err != nil {
		t.Fatal(err)
	}

	restored.applyConfigValues(&gcfg.Config{
		System: gcfg.SystemConfig{Host: "127.0.0.1"},
	})

	if restored.StandardSTRMHost != "127.0.0.1:2077" {
		t.Fatalf("StandardSTRMHost = %q, want locked 127.0.0.1:2077", restored.StandardSTRMHost)
	}
}

func TestExpiredUserIDForSourceUsesCachedSourceUser(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.EmbyUserAccount{}); err != nil {
		t.Fatal(err)
	}
	expiredAt := time.Now().AddDate(0, 0, -1)
	if err := db.Create(&database.EmbyUserAccount{
		EmbyUserID:   "user-expired",
		EmbyUserName: "Expired",
		Enabled:      true,
		ExpiresAt:    &expiredAt,
	}).Error; err != nil {
		t.Fatal(err)
	}

	r := &Redir302{
		store: &database.Store{
			DB:               db,
			EmbyUserAccounts: database.NewEmbyUserAccountStore(),
		},
	}
	storeTimedString(&r.sourceUserCache, "192.0.2.1|/movie.mkv", "user-expired", time.Hour)

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/strm/api/302?path=/movie.mkv", nil)
	if got := r.expiredUserIDForSource(req, "/movie.mkv"); got != "user-expired" {
		t.Fatalf("expiredUserIDForSource = %q, want user-expired", got)
	}
	otherReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/strm/api/302?path=/movie.mkv", nil)
	otherReq.RemoteAddr = "198.51.100.2:1234"
	if got := r.expiredUserIDForSource(otherReq, "/movie.mkv"); got != "" {
		t.Fatalf("other clientIP must not inherit cached user, got %q", got)
	}
}

func TestResolveExpiredNoticeURLFallsBackToLocalVideo(t *testing.T) {
	r := &Redir302{logger: zap.NewNop()}
	req := httptest.NewRequest(http.MethodGet, "https://hexgate.local/emby/videos/1/stream", nil)

	targetURL, fileName, trace := r.resolveExpiredNoticeURL(req, nil)

	if targetURL != "https://hexgate.local"+expiredNoticePath {
		t.Fatalf("targetURL = %q", targetURL)
	}
	if fileName != expiredNoticeFileName || trace != "expired_notice:local" {
		t.Fatalf("fileName = %q, trace = %q", fileName, trace)
	}
}

func TestServeHTTPServesLocalExpiredNoticeVideo(t *testing.T) {
	r := &Redir302{logger: zap.NewNop()}
	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local"+expiredNoticePath, nil)
	req.Header.Set("Range", "bytes=0-0")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error {
		t.Fatal("local notice request reached next handler")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.Len() != 1 || rec.Body.Bytes()[0] != expiredNoticeVideo[0] {
		t.Fatalf("body length = %d", rec.Body.Len())
	}
}

func TestProxyEmbyRefreshesConfigFile(t *testing.T) {
	upstream1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("one:" + r.URL.RequestURI()))
	}))
	defer upstream1.Close()
	upstream2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("two:" + r.URL.RequestURI()))
	}))
	defer upstream2.Close()

	configPath := filepath.Join(t.TempDir(), "config.yaml")
	writeRedir302TestConfig(t, configPath, upstream1.URL)

	r := &Redir302{
		ConfigFile: configPath,
		logger:     zap.NewNop(),
	}
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called when emby.url is configured")
		return nil
	})

	body := requestThroughEmbyProxy(t, r, next)
	if !strings.Contains(body, "one:/emby/System/Info/Public?x=1") {
		t.Fatalf("expected first upstream response, got %q", body)
	}

	writeRedir302TestConfig(t, configPath, upstream2.URL)
	nextMTime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(configPath, nextMTime, nextMTime); err != nil {
		t.Fatal(err)
	}

	body = requestThroughEmbyProxy(t, r, next)
	if !strings.Contains(body, "two:/emby/System/Info/Public?x=1") {
		t.Fatalf("expected refreshed upstream response, got %q", body)
	}
}

func TestProxyEmbyReturnsBadGatewayWhenConfigMissingEmbyURL(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	writeRedir302TestConfig(t, configPath, "")

	r := &Redir302{
		ConfigFile: configPath,
		logger:     zap.NewNop(),
	}
	nextCalled := false
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		nextCalled = true
		return nil
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/System/Info/Public", nil)
	rec := httptest.NewRecorder()
	if err := r.proxyEmbyOrNext(rec, req, next); err != nil {
		t.Fatal(err)
	}

	if nextCalled {
		t.Fatal("next handler should not be called when config_file is set but emby.url is missing")
	}
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", rec.Code)
	}
}

func TestProxyEmbyReusesUpstreamConnectionAcrossRequests(t *testing.T) {
	var connMu sync.Mutex
	newConnections := 0
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state != http.StateNew {
			return
		}
		connMu.Lock()
		newConnections++
		connMu.Unlock()
	}
	upstream.Start()
	defer upstream.Close()

	r := &Redir302{
		EmbyURL: upstream.URL,
		logger:  zap.NewNop(),
	}
	defer func() {
		if err := r.Cleanup(); err != nil {
			t.Errorf("cleanup proxy: %v", err)
		}
	}()
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) error {
		t.Fatal("next handler should not be called when emby.url is configured")
		return nil
	})

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/System/Info/Public", nil)
		rec := httptest.NewRecorder()
		if err := r.proxyEmbyOrNext(rec, req, next); err != nil {
			t.Fatalf("proxy emby request %d: %v", i+1, err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200", i+1, rec.Code)
		}
	}

	connMu.Lock()
	gotConnections := newConnections
	connMu.Unlock()
	if gotConnections != 1 {
		t.Fatalf("upstream TCP connections = %d, want one reused connection", gotConnections)
	}
}

func TestProxyEmbyCleanupClosesIdleUpstreamConnections(t *testing.T) {
	closedConnections := make(chan struct{}, 1)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	upstream.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closedConnections <- struct{}{}:
			default:
			}
		}
	}
	upstream.Start()
	defer upstream.Close()

	r := &Redir302{
		EmbyURL: upstream.URL,
		logger:  zap.NewNop(),
	}
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) error {
		t.Fatal("next handler should not be called when emby.url is configured")
		return nil
	})
	if body := requestThroughEmbyProxy(t, r, next); body != "ok" {
		t.Fatalf("upstream response = %q, want ok", body)
	}

	if err := r.Cleanup(); err != nil {
		t.Fatalf("cleanup proxy: %v", err)
	}
	select {
	case <-closedConnections:
	case <-time.After(time.Second):
		t.Fatal("cleanup did not close the idle upstream connection")
	}
}

func TestProxyEmbyPreservesUpstreamRedirect(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "web/index.html", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("unexpected follow"))
	}))
	defer upstream.Close()

	r := &Redir302{
		EmbyURL: upstream.URL,
		logger:  zap.NewNop(),
	}
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called when emby.url is configured")
		return nil
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/", nil)
	rec := httptest.NewRecorder()
	if err := r.proxyEmbyOrNext(rec, req, next); err != nil {
		t.Fatal(err)
	}

	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d body=%q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != "/web/index.html" {
		t.Fatalf("expected upstream redirect to be preserved, got %q", got)
	}
	if strings.Contains(rec.Body.String(), "unexpected follow") {
		t.Fatal("proxy followed upstream redirect instead of returning it")
	}
}

func TestProxyEmbySupportsWebSocketUpgrade(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "missing websocket upgrade", http.StatusBadRequest)
			return
		}
		origin, err := neturl.Parse(r.Header.Get("Origin"))
		if err != nil || !strings.EqualFold(origin.Host, r.Host) {
			http.Error(w, "origin-mismatch", http.StatusBadRequest)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("upstream response writer does not support hijacking")
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack upstream connection: %v", err)
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: test\r\n\r\n")
		_ = rw.Flush()
		line, err := rw.ReadString('\n')
		if err != nil {
			t.Errorf("read upgraded client payload: %v", err)
			return
		}
		_, _ = rw.WriteString("echo:" + line)
		_ = rw.Flush()
	}))
	defer upstream.Close()

	r := &Redir302{
		EmbyURL: upstream.URL,
		logger:  zap.NewNop(),
	}
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			t.Fatal("next handler should not be called when emby.url is configured")
			return nil
		})
		if err := r.proxyEmbyOrNext(w, req, next); err != nil {
			t.Errorf("proxy emby websocket: %v", err)
		}
	}))
	defer proxyServer.Close()

	// 同源握手应保留原始 Host 并成功建立双向流
	conn, err := net.Dial("tcp", strings.TrimPrefix(proxyServer.URL, "http://"))
	if err != nil {
		t.Fatalf("dial proxy server: %v", err)
	}
	defer conn.Close()
	_, _ = fmt.Fprintf(conn, "GET /api/v1/ws HTTP/1.1\r\nHost: media.example.com\r\nOrigin: https://media.example.com\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read websocket status line: %v", err)
	}
	if !strings.Contains(statusLine, "101 Switching Protocols") {
		t.Fatalf("expected websocket upgrade response, got %q", statusLine)
	}
	for {
		hdrLine, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read websocket response headers: %v", err)
		}
		if hdrLine == "\r\n" {
			break
		}
	}
	if _, err := conn.Write([]byte("ping\n")); err != nil {
		t.Fatalf("write upgraded payload: %v", err)
	}
	echoLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read upgraded echo payload: %v", err)
	}
	if echoLine != "echo:ping\n" {
		t.Fatalf("echo payload = %q, want %q", echoLine, "echo:ping\n")
	}

	// 跨源握手应仍被下游严格拦截返回 400
	crossConn, err := net.Dial("tcp", strings.TrimPrefix(proxyServer.URL, "http://"))
	if err != nil {
		t.Fatalf("dial proxy server for cross-origin test: %v", err)
	}
	defer crossConn.Close()
	_, _ = fmt.Fprintf(crossConn, "GET /api/v1/ws HTTP/1.1\r\nHost: media.example.com\r\nOrigin: https://evil.example.com\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	_ = crossConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	crossResp, err := bufio.NewReader(crossConn).ReadString('\n')
	if err != nil {
		t.Fatalf("read cross-origin websocket response: %v", err)
	}
	if !strings.Contains(crossResp, "400 Bad Request") {
		t.Fatalf("expected cross-origin websocket rejection 400, got %q", crossResp)
	}
}

func TestProxyEmbyPreservesOriginalHostAndUpstreamTLSSNI(t *testing.T) {
	t.Run("http preserves client host", func(t *testing.T) {
		var gotHost string
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHost = r.Host
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		r := &Redir302{
			EmbyURL: upstream.URL,
			logger:  zap.NewNop(),
		}
		req := httptest.NewRequest(http.MethodGet, "http://media.example.com:2083/emby/System/Info/Public", nil)
		rec := httptest.NewRecorder()
		if err := r.proxyEmby(rec, req); err != nil {
			t.Fatalf("proxyEmby: %v", err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if gotHost != "media.example.com:2083" {
			t.Fatalf("upstream received Host = %q, want %q", gotHost, "media.example.com:2083")
		}
	})

	t.Run("https internal upstream preserves client host while keeping upstream SNI", func(t *testing.T) {
		var (
			gotHost string
			gotSNI  string
		)
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHost = r.Host
			if r.TLS != nil {
				gotSNI = r.TLS.ServerName
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		upstreamAddr := upstream.Listener.Addr().String()
		r := &Redir302{
			EmbyURL: "https://upstream.example.internal",
			logger:  zap.NewNop(),
			proxyTransport: &http.Transport{
				DisableCompression: true,
				TLSClientConfig:    &tls.Config{InsecureSkipVerify: true},
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, network, upstreamAddr)
				},
			},
		}

		req := httptest.NewRequest(http.MethodGet, "https://media.example.com/emby/System/Info/Public", nil)
		rec := httptest.NewRecorder()
		if err := r.proxyEmby(rec, req); err != nil {
			t.Fatalf("proxyEmby https: %v", err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if gotHost != "media.example.com" {
			t.Fatalf("upstream received Host = %q, want %q", gotHost, "media.example.com")
		}
		if gotSNI != "upstream.example.internal" {
			t.Fatalf("upstream TLS SNI = %q, want %q", gotSNI, "upstream.example.internal")
		}
	})

	t.Run("public https upstream uses upstream host for normal http and client host for websocket", func(t *testing.T) {
		var (
			gotHost string
			gotSNI  string
		)
		upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHost = r.Host
			if r.TLS != nil {
				gotSNI = r.TLS.ServerName
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		upstreamAddr := upstream.Listener.Addr().String()
		r := &Redir302{
			EmbyURL: "https://remote-emby.example.org",
			logger:  zap.NewNop(),
			proxyTransport: &http.Transport{
				DisableCompression: true,
				TLSClientConfig:    &tls.Config{InsecureSkipVerify: true},
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, network, upstreamAddr)
				},
			},
		}

		// 普通 HTTP 请求发往公网 HTTPS 域名：Host 应为上游域名以兼容 CF / Nginx 虚拟主机
		httpReq := httptest.NewRequest(http.MethodGet, "https://media.example.com/emby/System/Info/Public", nil)
		httpRec := httptest.NewRecorder()
		if err := r.proxyEmby(httpRec, httpReq); err != nil {
			t.Fatalf("proxyEmby public https: %v", err)
		}
		if httpRec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", httpRec.Code)
		}
		if gotHost != "remote-emby.example.org" {
			t.Fatalf("public https normal request Host = %q, want %q", gotHost, "remote-emby.example.org")
		}
		if gotSNI != "remote-emby.example.org" {
			t.Fatalf("public https TLS SNI = %q, want %q", gotSNI, "remote-emby.example.org")
		}

		// WebSocket 握手请求发往公网 HTTPS 域名：仍保留客户端原始 Host
		wsReq := httptest.NewRequest(http.MethodGet, "https://media.example.com/api/v1/ws", nil)
		wsReq.Header.Set("Connection", "keep-alive, Upgrade")
		wsReq.Header.Set("Upgrade", "websocket")
		wsRec := httptest.NewRecorder()
		if err := r.proxyEmby(wsRec, wsReq); err != nil {
			t.Fatalf("proxyEmby public https ws: %v", err)
		}
		if gotHost != "media.example.com" {
			t.Fatalf("public https websocket Host = %q, want %q", gotHost, "media.example.com")
		}
		if gotSNI != "remote-emby.example.org" {
			t.Fatalf("public https websocket TLS SNI = %q, want %q", gotSNI, "remote-emby.example.org")
		}
	})
}

func TestResolveEmbyProxyHost(t *testing.T) {
	tests := []struct {
		name       string
		upstream   string
		clientHost string
		ws         bool
		want       string
	}{
		{
			name:       "http lan ip preserves client host",
			upstream:   "http://192.168.1.10:8097",
			clientHost: "media.example.com",
			want:       "media.example.com",
		},
		{
			name:       "http docker hostname preserves client host",
			upstream:   "http://lux:8097",
			clientHost: "media.example.com",
			want:       "media.example.com",
		},
		{
			name:       "http public domain preserves client host",
			upstream:   "http://emby.example.org:8096",
			clientHost: "media.example.com",
			want:       "media.example.com",
		},
		{
			name:       "https lan ip preserves client host",
			upstream:   "https://192.168.1.10:8920",
			clientHost: "media.example.com",
			want:       "media.example.com",
		},
		{
			name:       "https ipv6 loopback preserves client host",
			upstream:   "https://[::1]:8920",
			clientHost: "media.example.com",
			want:       "media.example.com",
		},
		{
			name:       "https localhost preserves client host",
			upstream:   "https://localhost:8920",
			clientHost: "media.example.com",
			want:       "media.example.com",
		},
		{
			name:       "https container hostname preserves client host",
			upstream:   "https://emby:8920",
			clientHost: "media.example.com",
			want:       "media.example.com",
		},
		{
			name:       "https internal suffix preserves client host",
			upstream:   "https://lux.lan",
			clientHost: "media.example.com",
			want:       "media.example.com",
		},
		{
			name:       "https public domain normal http uses upstream host",
			upstream:   "https://emby.example.org:443",
			clientHost: "media.example.com",
			want:       "emby.example.org:443",
		},
		{
			name:       "https public domain websocket preserves client host",
			upstream:   "https://emby.example.org",
			clientHost: "media.example.com",
			ws:         true,
			want:       "media.example.com",
		},
		{
			name:       "empty client host falls back to upstream host",
			upstream:   "http://192.168.1.10:8097",
			clientHost: "",
			want:       "192.168.1.10:8097",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u, err := neturl.Parse(tc.upstream)
			if err != nil {
				t.Fatalf("parse upstream %q: %v", tc.upstream, err)
			}
			req := httptest.NewRequest(http.MethodGet, "http://placeholder/", nil)
			req.Host = tc.clientHost
			if tc.ws {
				req.Header.Set("Connection", "keep-alive, Upgrade")
				req.Header.Set("Upgrade", "WebSocket")
			}
			if got := resolveEmbyProxyHost(req, u); got != tc.want {
				t.Fatalf("resolveEmbyProxyHost() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestServeHTTPReturnsEmptyDanmuWithoutUpstream(t *testing.T) {
	r := &Redir302{logger: zap.NewNop()}
	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/api/danmu/368382/raw", nil)
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called for danmu placeholder")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("expected raw text content type, got %q", got)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("expected empty raw danmu body, got %q", rec.Body.String())
	}
}

func TestServeHTTPReturnsEmptyJsonDanmuWithoutUpstream(t *testing.T) {
	r := &Redir302{logger: zap.NewNop()}
	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/api/danmu/368382?option=GetJsonById", nil)
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called for danmu placeholder")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("expected json content type, got %q", got)
	}
	if got := rec.Body.String(); got != "[]" {
		t.Fatalf("expected empty json array, got %q", got)
	}
}

func TestServeHTTPFastReturnsPlaybackProgressAndForwardsAsync(t *testing.T) {
	received := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/emby/Sessions/Playing/Progress" {
			t.Errorf("unexpected upstream path %q", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		received <- string(body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	r := &Redir302{
		EmbyURL: upstream.URL,
		logger:  zap.NewNop(),
	}
	req := httptest.NewRequest(http.MethodPost, "http://hexgate.local/emby/Sessions/Playing/Progress?api_key=test", strings.NewReader(`{"PositionTicks":123}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called for async progress")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 fast return, got %d", rec.Code)
	}

	select {
	case got := <-received:
		if got != `{"PositionTicks":123}` {
			t.Fatalf("expected forwarded body, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async progress forward")
	}
}

func TestEmbyVideoRedirectsDirectlyToCachedCDN(t *testing.T) {
	path115 := "ms-media/已整理/电视剧/国产剧/佳偶天成 (2026)/Season 1/佳偶天成 - S01E01 - 第1集.mkv"
	cdnURL := "https://cdn.example.test/video.mkv?t=1"

	r := &Redir302{
		CacheTTL: 1800,
		logger:   zap.NewNop(),
	}
	r.embyPathCache.Store("emby:333662", path115)
	r.downloadCache.Store(path115+"|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       cdnURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "video.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/videos/333662/stream.mkv?api_key=test-key", nil)
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called for cached Emby video redirect")
		return nil
	})

	if err := r.ServeHTTP(rec, req, next); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != cdnURL {
		t.Fatalf("expected direct CDN redirect %q, got %q", cdnURL, got)
	}
	if strings.Contains(rec.Header().Get("Location"), "/strm/api/resolve") {
		t.Fatalf("expected direct CDN redirect, got local resolver %q", rec.Header().Get("Location"))
	}
}

func TestEmbyItemDownloadRedirectsDirectlyToCachedCDN(t *testing.T) {
	path115 := "ms-media/movie.mkv"
	cdnURL := "https://cdn.example.test/movie.mkv?t=1"

	r := &Redir302{
		CacheTTL: 1800,
		logger:   zap.NewNop(),
	}
	r.embyPathCache.Store("emby:333662", path115)
	r.downloadCache.Store(path115+"|ua=Emby/4.9", &downloadURLCacheEntry{
		url:       cdnURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "movie.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/Items/333662/Download", nil)
	req.Header.Set("User-Agent", "Emby/4.9")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called for Emby item download")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != cdnURL {
		t.Fatalf("expected direct CDN redirect %q, got %q", cdnURL, got)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "movie.mkv") {
		t.Fatalf("expected download filename, got %q", got)
	}
}

func TestEmbyMediaSourceVideoRedirectsDirectlyToCachedCDN(t *testing.T) {
	pickCode := "abp8xiutrroz0hjao"
	cdnURL := "https://cdn.example.test/hills-video.mkv?t=1"

	r := &Redir302{
		CacheTTL: 1800,
		logger:   zap.NewNop(),
	}
	r.embyPathCache.Store("emby:368300", "pickcode:"+pickCode)
	r.downloadCache.Store(pickCodeDownloadCacheKey(pickCode, "Hills/1.4.4 (android; 11)"), &downloadURLCacheEntry{
		url:       cdnURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "hills-video.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/Videos/mediasource_368300/stream.mp4?Static=true&mediaSourceId=mediasource_368300", nil)
	req.Header.Set("User-Agent", "Hills/1.4.4 (android; 11)")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called for mediasource Emby video redirect")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != cdnURL {
		t.Fatalf("expected direct CDN redirect %q, got %q", cdnURL, got)
	}
}

func TestShouldRefreshPlaybackCDNAfterThreeRepeatedRanges(t *testing.T) {
	r := &Redir302{}
	if r.shouldRefreshPlaybackCDN("1.2.3.4", "pickcode:abc", "SenPlayer", http.MethodGet, "") {
		t.Fatal("empty range should not refresh")
	}
	if r.shouldRefreshPlaybackCDN("1.2.3.4", "pickcode:abc", "SenPlayer", http.MethodHead, "bytes=0-") {
		t.Fatal("HEAD should not refresh")
	}
	if r.shouldRefreshPlaybackCDN("1.2.3.4", "pickcode:abc", "SenPlayer", http.MethodGet, "bytes=0-") {
		t.Fatal("first range should only be observed")
	}
	if r.shouldRefreshPlaybackCDN("1.2.3.4", "pickcode:abc", "SenPlayer", http.MethodGet, "bytes=0-") {
		t.Fatal("second range should not refresh")
	}
	if !r.shouldRefreshPlaybackCDN("1.2.3.4", "pickcode:abc", "SenPlayer", http.MethodGet, "bytes=0-") {
		t.Fatal("third range should refresh")
	}
	if r.shouldRefreshPlaybackCDN("1.2.3.4", "pickcode:abc", "SenPlayer", http.MethodGet, "bytes=0-,1024-") {
		t.Fatal("multi-range request should not refresh")
	}
}

func TestShouldRefreshPlaybackCDNSharesStateAcrossClients(t *testing.T) {
	r := &Redir302{}
	if r.shouldRefreshPlaybackCDN("1.2.3.4", "pickcode:abc", "SenPlayer", http.MethodGet, "bytes=2048-") {
		t.Fatal("first range should only be observed")
	}
	if r.shouldRefreshPlaybackCDN("5.6.7.8", "pickcode:abc", "SenPlayer", http.MethodGet, "bytes=2048-") {
		t.Fatal("second shared range should not refresh")
	}
	if !r.shouldRefreshPlaybackCDN("5.6.7.8", "pickcode:abc", "SenPlayer", http.MethodGet, "bytes=2048-") {
		t.Fatal("third shared range should refresh")
	}
}

func TestOrderedDriverEntriesRotatesAfterPreferredForRefresh(t *testing.T) {
	a := &driverEntry{name: "a"}
	b := &driverEntry{name: "b"}
	c := &driverEntry{name: "c"}

	got := orderedDriverEntries([]*driverEntry{a, b, c}, b, true)
	if got[0] != c || got[1] != a || got[2] != b {
		t.Fatalf("unexpected refresh order: %s, %s, %s", got[0].name, got[1].name, got[2].name)
	}
	got = orderedDriverEntries([]*driverEntry{a, b, c}, b, false)
	if got[0] != b || got[1] != a || got[2] != c {
		t.Fatalf("unexpected normal order: %s, %s, %s", got[0].name, got[1].name, got[2].name)
	}
}

func TestPickDriverByIPAvoidsActivePlaybackCookie(t *testing.T) {
	playbackstate.ResetForTest()
	t.Cleanup(playbackstate.ResetForTest)
	a := &driverEntry{name: "a"}
	b := &driverEntry{name: "b"}
	r := &Redir302{
		StickyTTL:     14400,
		driverEntries: []*driverEntry{a, b},
	}
	r.stickyMap.Store("203.0.113.10", &stickyEntry{entryIdx: 0, expiresAt: time.Now().Add(time.Hour)})
	r.markPlaybackLease("a", "path:movie.mkv", "203.0.113.10", "Player/1.0")

	if got := r.pickDriverByIP("203.0.113.10"); got != b {
		t.Fatalf("pickDriverByIP = %v, want b", entryName(got))
	}
}

func TestPlaybackLeaseSkipsDownloadThrottleForShortRangeBurst(t *testing.T) {
	playbackstate.ResetForTest()
	t.Cleanup(playbackstate.ResetForTest)
	r := &Redir302{}
	r.markPlaybackLease("a", "pickcode:abc123", "203.0.113.10", "Player/1.0")

	if !r.hasPlaybackLease("a", "pickcode:abc123", "203.0.113.10", "Player/1.0") {
		t.Fatal("expected active playback lease")
	}
	if shouldThrottlePlaybackRedirect(r, &driverEntry{name: "a"}, "ok", "pickcode:abc123", "203.0.113.10", "Player/1.0") {
		t.Fatal("expected short playback burst to skip redirect throttle")
	}
}

func TestCookieIssueMessageClassifiesContextErrors(t *testing.T) {
	if got := cookieIssueMessage("获取下载链接", context.DeadlineExceeded); got != "获取下载链接超时，已停止尝试其他 Cookie" {
		t.Fatalf("deadline message = %q", got)
	}
	if got := cookieIssueMessage("获取下载链接", context.Canceled); got != "获取下载链接已取消，已停止尝试其他 Cookie" {
		t.Fatalf("canceled message = %q", got)
	}
}

func TestEmbyTransferOnFallsBackToCachedRedirect(t *testing.T) {
	path115 := "ms-media/movie.mkv"
	cdnURL := "https://cdn.example.test/legacy.mkv?t=1"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/Items/333662") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"MediaSources":[{"Path":"http://hexgate.local:2083/strm/api/302?path=ms-media%2Fmovie.mkv"}]}`)
			return
		}
		http.NotFound(w, req)
	}))
	defer upstream.Close()

	r := &Redir302{
		CacheTTL:         1800,
		TransferMode:     "on",
		EmbyURL:          upstream.URL,
		EmbyAPIKey:       "test-key",
		EmbyUserID:       "admin-user",
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.embyPathCache.Store("emby:333662", path115)
	r.downloadCache.Store(path115+"|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       cdnURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "movie.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/videos/333662/stream.mkv?api_key=test-key", nil)
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called when transfer fallback cache exists")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != cdnURL {
		t.Fatalf("expected fallback CDN redirect %q, got %q", cdnURL, got)
	}
}

func TestEmbyTransferOnIgnoresCachedSourceWhenCurrentMediaSourceIsNotHexgateSTRM(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/Items/333662") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"MediaSources":[{"Path":"http://other.local/movie.mkv"}]}`)
			return
		}
		_, _ = w.Write([]byte("emby fallback"))
	}))
	defer upstream.Close()

	r := &Redir302{
		CacheTTL:         1800,
		TransferMode:     "on",
		EmbyURL:          upstream.URL,
		EmbyAPIKey:       "test-key",
		EmbyUserID:       "admin-user",
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.embyPathCache.Store("emby:333662", "ms-media/stale.mkv")
	r.downloadCache.Store("ms-media/stale.mkv|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       "https://cdn.example.test/stale.mkv?t=1",
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "stale.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/videos/333662/stream.mkv?api_key=test-key", nil)
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called when emby.url is configured")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected Emby fallback status 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("expected no CDN redirect for non-Hexgate current media source, got %q", got)
	}
	if got := rec.Body.String(); got != "emby fallback" {
		t.Fatalf("expected Emby fallback body, got %q", got)
	}
}

func TestEmbyMediaSourceTransferOnIgnoresCachedSourceWhenCurrentMediaSourceIsNotHexgateSTRM(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/Items/368300") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"MediaSources":[{"Path":"http://other.local/hills-video.mkv"}]}`)
			return
		}
		_, _ = w.Write([]byte("emby fallback"))
	}))
	defer upstream.Close()

	r := &Redir302{
		CacheTTL:         1800,
		TransferMode:     "on",
		EmbyURL:          upstream.URL,
		EmbyAPIKey:       "test-key",
		EmbyUserID:       "admin-user",
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.embyPathCache.Store("emby:368300", "pickcode:stale-pickcode")
	r.downloadCache.Store("__pickcode:stale-pickcode", &downloadURLCacheEntry{
		url:       "https://cdn.example.test/stale.mkv?t=1",
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "stale.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/Videos/mediasource_368300/stream.mp4?Static=true&mediaSourceId=mediasource_368300", nil)
	req.Header.Set("User-Agent", "Hills/1.4.4 (android; 11)")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called when emby.url is configured")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected Emby fallback status 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("expected no CDN redirect for non-Hexgate current media source, got %q", got)
	}
	if got := rec.Body.String(); got != "emby fallback" {
		t.Fatalf("expected Emby fallback body, got %q", got)
	}
}

func TestEmbyTransferOnChecksRequestedMediaSourceIDBeforeUsingCachedSource(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/Items/333662") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"MediaSources":[{"Id":"ms-a","Path":"http://hexgate.local:2083/strm/api/302?path=ms-media%2Fold.mkv"},{"Id":"ms-b","Path":"http://other.local/new.mkv"}]}`)
			return
		}
		_, _ = w.Write([]byte("emby fallback"))
	}))
	defer upstream.Close()

	r := &Redir302{
		CacheTTL:         1800,
		TransferMode:     "on",
		EmbyURL:          upstream.URL,
		EmbyAPIKey:       "test-key",
		EmbyUserID:       "admin-user",
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.embyPathCache.Store("emby:333662", "ms-media/stale.mkv")
	r.downloadCache.Store("ms-media/old.mkv|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       "https://cdn.example.test/old.mkv?t=1",
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "old.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/videos/333662/stream.mkv?mediaSourceId=ms-b", nil)
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called when emby.url is configured")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected Emby fallback status 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("expected no CDN redirect for requested non-Hexgate media source, got %q", got)
	}
	if got := rec.Body.String(); got != "emby fallback" {
		t.Fatalf("expected Emby fallback body, got %q", got)
	}
}

func TestEmbyTransferOffUsesCachedRedirect(t *testing.T) {
	r := &Redir302{
		CacheTTL:     1800,
		TransferMode: "off",
		logger:       zap.NewNop(),
	}
	r.embyPathCache.Store("emby:333662", "ms-media/movie.mkv")
	r.downloadCache.Store("ms-media/movie.mkv|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       "https://cdn.example.test/direct.mkv?t=1",
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "movie.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/videos/333662/stream.mkv?api_key=test-key", nil)
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called when transfer is off and cache exists")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "https://cdn.example.test/direct.mkv?t=1" {
		t.Fatalf("expected cached CDN redirect, got %q", got)
	}
}

func TestEmbyTransferOffWithEmbyAPIBypassesCachedSourceWhenCurrentMediaSourceIsNotHexgateSTRM(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/Items/333662") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"MediaSources":[{"Id":"ms-a","Path":"http://other.local/movie.mkv"}]}`)
			return
		}
		_, _ = w.Write([]byte("emby fallback"))
	}))
	defer upstream.Close()

	r := &Redir302{
		CacheTTL:         1800,
		TransferMode:     "off",
		EmbyURL:          upstream.URL,
		EmbyAPIKey:       "test-key",
		EmbyUserID:       "admin-user",
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.embyPathCache.Store("emby:333662", "ms-media/stale.mkv")
	r.downloadCache.Store("ms-media/stale.mkv|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       "https://cdn.example.test/stale.mkv?t=1",
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "stale.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/videos/333662/stream.mkv?mediaSourceId=ms-a", nil)
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called when emby.url is configured")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected Emby fallback status 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("expected no CDN redirect for non-Hexgate current media source, got %q", got)
	}
	if got := rec.Body.String(); got != "emby fallback" {
		t.Fatalf("expected Emby fallback body, got %q", got)
	}
}

func TestEmbyTransferOffWithEmbyAPIBypassesCacheWhenMediaSourceIDIsMissingAndItemHasMultipleSources(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/Items/333662") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"MediaSources":[{"Id":"ms-a","Path":"http://hexgate.local:2083/strm/api/302?path=ms-media%2Fold.mkv"},{"Id":"ms-b","Path":"http://other.local/movie.mkv"}]}`)
			return
		}
		if req.URL.Path != "/emby/videos/333662/stream.mkv" {
			t.Fatalf("unexpected fallback path %q", req.URL.Path)
		}
		if req.URL.RawQuery != "Static=true" {
			t.Fatalf("unexpected fallback query %q", req.URL.RawQuery)
		}
		_, _ = w.Write([]byte("emby fallback"))
	}))
	defer upstream.Close()

	r := &Redir302{
		CacheTTL:         1800,
		TransferMode:     "off",
		EmbyURL:          upstream.URL,
		EmbyAPIKey:       "test-key",
		EmbyUserID:       "admin-user",
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.embyPathCache.Store("emby:333662", "ms-media/stale.mkv")
	r.downloadCache.Store("ms-media/old.mkv|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       "https://cdn.example.test/old.mkv?t=1",
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "old.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/videos/333662/stream.mkv?Static=true", nil)
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called when emby.url is configured")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected Emby fallback status 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("expected no CDN redirect when requested media source is ambiguous, got %q", got)
	}
	if got := rec.Body.String(); got != "emby fallback" {
		t.Fatalf("expected Emby fallback body, got %q", got)
	}
}

func TestResolveEndpointIsNotHandled(t *testing.T) {
	path115 := "ms-media/movie.mkv"
	cdnURL := "https://cdn.example.test/movie.mkv?t=1"

	r := &Redir302{
		CacheTTL: 1800,
		logger:   zap.NewNop(),
	}
	r.downloadCache.Store(path115+"|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       cdnURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "movie.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/strm/api/resolve?path="+path115, nil)
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()
	nextCalled := false
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		nextCalled = true
		w.WriteHeader(http.StatusTeapot)
		return nil
	})

	if err := r.ServeHTTP(rec, req, next); err != nil {
		t.Fatal(err)
	}
	if !nextCalled {
		t.Fatal("next handler should be called for removed resolve endpoint")
	}
	if rec.Code != http.StatusTeapot {
		t.Fatalf("expected next handler status, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("expected no redirect from removed resolve endpoint, got %q", got)
	}
}

func TestStandardSTRMPathRedirects(t *testing.T) {
	path115 := "ms-media/movie.mkv"
	cdnURL := "https://cdn.example.test/movie.mkv?t=1"

	r := &Redir302{
		CacheTTL:         1800,
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.downloadCache.Store(path115+"|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       cdnURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "movie.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local:2083/strm/api/302?path="+path115, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called for standard STRM URL")
		return nil
	})

	if err := r.ServeHTTP(rec, req, next); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != cdnURL {
		t.Fatalf("expected CDN redirect %q, got %q", cdnURL, got)
	}
}

func TestStandardSTRMPrefersPickCodeWhenPathAlsoPresent(t *testing.T) {
	pickCode := "abc123"
	path115 := "ms-media/movie.mkv"
	pickCodeCDNURL := "https://cdn.example.test/by-pickcode.mkv?t=1"
	pathCDNURL := "https://cdn.example.test/by-path.mkv?t=1"

	r := &Redir302{
		CacheTTL:         1800,
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.downloadCache.Store(pickCodeDownloadCacheKey(pickCode, "SenPlayer/6.0.3"), &downloadURLCacheEntry{
		url:       pickCodeCDNURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "by-pickcode.mkv",
	})
	r.downloadCache.Store(path115+"|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       pathCDNURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "by-path.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local:2083/strm/api/302?pickcode="+pickCode+"&path="+path115, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		t.Fatal("next handler should not be called for cached standard STRM URL")
		return nil
	})

	if err := r.ServeHTTP(rec, req, next); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != pickCodeCDNURL {
		t.Fatalf("expected pickcode CDN redirect %q, got %q", pickCodeCDNURL, got)
	}
}

func TestStandardSTRMPickCodeRedirectCacheUsesUserAgent(t *testing.T) {
	pickCode := "abc123"
	cdnURL := "https://cdn.example.test/movie.mkv?t=1"

	r := &Redir302{
		CacheTTL:         1800,
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.downloadCache.Store(pickCodeDownloadCacheKey(pickCode, "VidHub/2.3.1"), &downloadURLCacheEntry{
		url:       cdnURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "movie.mkv",
	})

	req := httptest.NewRequest(http.MethodHead, "http://hexgate.local:2083/strm/api/302?pickcode="+pickCode, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("User-Agent", "SenPlayer/6.0.6")
	rec := httptest.NewRecorder()
	nextCalled := false
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		nextCalled = true
		w.WriteHeader(http.StatusNoContent)
		return nil
	})

	if err := r.ServeHTTP(rec, req, next); err != nil {
		t.Fatal(err)
	}
	if nextCalled {
		t.Fatal("expected /strm/api/302 miss not to proxy to Emby")
	}
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on unresolved STRM pickcode, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("expected different user agent to miss cached STRM pickcode, got redirect %q", got)
	}
}

func TestOpaqueUserKeyPreservesPerUserAffinity(t *testing.T) {
	r := &Redir302{
		userKeyMap: map[string]string{
			"emby-user": "uk_personal_a",
		},
		logger: zap.NewNop(),
	}
	if got := r.userKeyForEmbyUser("emby-user"); got != "uk_personal_a" {
		t.Fatalf("expected mapped opaque user key, got %q", got)
	}
	if got := r.userKeyForEmbyUser("other-emby-user"); got == "" || got == "other-emby-user" {
		t.Fatalf("expected hashed opaque user key instead of raw emby ID, got %q", got)
	}
	if got := r.userKeyForEmbyUser(""); got != "" {
		t.Fatalf("expected empty user key for empty user ID, got %q", got)
	}
}

func TestRequestClientIPPrefersProxyHeaders(t *testing.T) {
	r := &Redir302{}

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/Videos/1/Stream", nil)
	req.RemoteAddr = "192.168.10.6:12345"
	req.Header.Set("X-Real-Ip", "104.224.157.218")
	req.Header.Set("X-Forwarded-For", "180.164.8.134, 192.168.10.6")
	if got := r.requestClientIP(req); got != "104.224.157.218" {
		t.Fatalf("expected X-Real-Ip, got %q", got)
	}

	req.Header.Del("X-Real-Ip")
	if got := r.requestClientIP(req); got != "180.164.8.134" {
		t.Fatalf("expected first X-Forwarded-For IP, got %q", got)
	}

	req.Header.Del("X-Forwarded-For")
	if got := r.requestClientIP(req); got != "192.168.10.6" {
		t.Fatalf("expected RemoteAddr fallback, got %q", got)
	}
}

func TestNonStandardSTRMHostFallsThrough(t *testing.T) {
	path115 := "ms-media/movie.mkv"
	cdnURL := "https://cdn.example.test/movie.mkv?t=1"

	r := &Redir302{
		CacheTTL:         1800,
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.downloadCache.Store(path115+"|ua=SenPlayer/6.0.3", &downloadURLCacheEntry{
		url:       cdnURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "movie.mkv",
	})

	req := httptest.NewRequest(http.MethodGet, "http://other.local:9999/strm/api/302?path="+path115, nil)
	req.Header.Set("User-Agent", "SenPlayer/6.0.3")
	rec := httptest.NewRecorder()
	nextCalled := false
	next := caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		nextCalled = true
		w.WriteHeader(http.StatusTeapot)
		return nil
	})

	if err := r.ServeHTTP(rec, req, next); err != nil {
		t.Fatal(err)
	}
	if !nextCalled {
		t.Fatal("next handler should be called for non-standard STRM URL")
	}
	if rec.Code != http.StatusTeapot {
		t.Fatalf("expected next handler status, got %d", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "" {
		t.Fatalf("expected no redirect for non-standard STRM URL, got %q", got)
	}
}

func TestPlaybackLogDedupe(t *testing.T) {
	r := &Redir302{}
	now := time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)

	if !r.shouldLogPlaybackEvent("Emby prepare", "video/a.mkv", "192.168.10.6", now) {
		t.Fatal("expected first playback log to be written")
	}
	if r.shouldLogPlaybackEvent("Emby prepare", "video/a.mkv", "192.168.10.6", now.Add(5*time.Second)) {
		t.Fatal("expected duplicate playback log to be suppressed")
	}
	if !r.shouldLogPlaybackEvent("Emby direct", "video/a.mkv", "192.168.10.6", now.Add(5*time.Second)) {
		t.Fatal("expected different playback stage to be written")
	}
	if !r.shouldLogPlaybackEvent("Emby prepare", "video/a.mkv", "192.168.10.6", now.Add(playbackLogDedupeTTL+time.Second)) {
		t.Fatal("expected playback log after dedupe TTL to be written")
	}
}

func TestAdminPlaybackPreheatIsVisibleInPlaybackLogs(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.SystemLog{}); err != nil {
		t.Fatal(err)
	}

	r := &Redir302{
		store: &database.Store{
			DB:         db,
			SystemLogs: database.NewSystemLogStore(),
		},
	}
	r.logPlaybackEvent("Emby prepare", "video/movie.mkv", "192.168.10.6", "管理员账号", "cookie", "管理员账号")

	var got database.SystemLog
	if err := db.First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Category != "playback" {
		t.Fatalf("preheat log category = %q, want playback", got.Category)
	}
	if !strings.Contains(got.Message, "预热播放直链") {
		t.Fatalf("preheat log message = %q, want visible preheat label", got.Message)
	}
	if !strings.Contains(got.Metadata, "hexgate.log.v1") {
		t.Fatalf("preheat log metadata = %q, want hexgate.log.v1", got.Metadata)
	}
}

func TestPlayback115AccountName(t *testing.T) {
	if got := playback115AccountName("源账号", "实际账号"); got != "实际账号" {
		t.Fatalf("account name = %q, want actual account", got)
	}
	if got := playback115AccountName("源账号", " "); got != "源账号" {
		t.Fatalf("account name = %q, want driver fallback", got)
	}
}

func TestMemoryCacheCleanupRemovesExpiredEntries(t *testing.T) {
	r := &Redir302{}
	now := time.Now()
	r.downloadCache.Store("expired-download", &downloadURLCacheEntry{expiresAt: now.Add(-time.Second)})
	r.downloadCache.Store("valid-download", &downloadURLCacheEntry{expiresAt: now.Add(time.Minute)})
	r.pathFailureCache.Store("expired-failure", &pathFailureCacheEntry{err: fmt.Errorf("boom"), expiresAt: now.Add(-time.Second)})
	r.pathFailureCache.Store("valid-failure", &pathFailureCacheEntry{err: fmt.Errorf("boom"), expiresAt: now.Add(time.Minute)})
	r.embyItemUserCache.Store("expired-user", &timedStringEntry{value: "u1", expiresAt: now.Add(-time.Second)})
	r.embyItemUserCache.Store("valid-user", &timedStringEntry{value: "u2", expiresAt: now.Add(time.Minute)})

	r.cleanMemoryCaches(now)

	if _, ok := r.downloadCache.Load("expired-download"); ok {
		t.Fatal("expected expired download cache entry to be removed")
	}
	if _, ok := r.pathFailureCache.Load("expired-failure"); ok {
		t.Fatal("expected expired failure cache entry to be removed")
	}
	if _, ok := r.embyItemUserCache.Load("expired-user"); ok {
		t.Fatal("expected expired user cache entry to be removed")
	}
	if _, ok := r.downloadCache.Load("valid-download"); !ok {
		t.Fatal("expected valid download cache entry to remain")
	}
	if _, ok := r.pathFailureCache.Load("valid-failure"); !ok {
		t.Fatal("expected valid failure cache entry to remain")
	}
	if got, ok := loadTimedString(&r.embyItemUserCache, "valid-user"); !ok || got != "u2" {
		t.Fatalf("expected valid user cache entry, got %q ok=%v", got, ok)
	}
}

func TestMemoryCacheCleanupCapsEntries(t *testing.T) {
	r := &Redir302{}
	now := time.Now()
	for i := range maxDownloadCacheEntries + 10 {
		r.downloadCache.Store(fmt.Sprintf("download-%d", i), &downloadURLCacheEntry{expiresAt: now.Add(time.Minute)})
	}
	for i := range maxShortCacheEntries + 10 {
		r.pathFailureCache.Store(fmt.Sprintf("failure-%d", i), &pathFailureCacheEntry{err: fmt.Errorf("boom"), expiresAt: now.Add(time.Minute)})
	}

	r.cleanMemoryCaches(now)

	if got := syncMapLen(&r.downloadCache); got > maxDownloadCacheEntries {
		t.Fatalf("expected download cache to be capped at %d, got %d", maxDownloadCacheEntries, got)
	}
	if got := syncMapLen(&r.pathFailureCache); got > maxShortCacheEntries {
		t.Fatalf("expected failure cache to be capped at %d, got %d", maxShortCacheEntries, got)
	}
}

func TestHandleCacheLoadRejectsOversizedBody(t *testing.T) {
	r := &Redir302{logger: zap.NewNop()}
	body := bytes.NewReader(bytes.Repeat([]byte("x"), maxAdminCacheLoadBytes+1))
	req := httptest.NewRequest(http.MethodPost, "http://hexgate.local/admin/strm-cache-load", body)
	rec := httptest.NewRecorder()

	if err := r.handleCacheLoad(rec, req); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", rec.Code)
	}
}

func TestApplyConfigValuesEnablesCoPlayCopyFromConfig(t *testing.T) {
	cfg := &gcfg.Config{}
	cfg.Cookies.CoPlayCopyEnabled = true
	cfg.Cookies.CoPlayCopyDir = "同播复制缓存"
	cfg.Cookies.StickyTTL = 14400

	r := &Redir302{}
	r.applyConfigValues(cfg)
	if !r.CoPlayCopy {
		t.Fatal("coplay copy should be enabled when configured")
	}

	cfg.Cookies.CoPlayCopyEnabled = false
	r.applyConfigValues(cfg)
	if r.CoPlayCopy {
		t.Fatal("coplay copy should be disabled when configured off")
	}
}

func syncMapLen(m *sync.Map) int {
	count := 0
	m.Range(func(_, _ any) bool {
		count++
		return true
	})
	return count
}

func TestExtractPlaybackInfo115Path(t *testing.T) {
	body := []byte(`{
		"MediaSources": [{
			"Path": "http://hexgate.local:2083/strm/api/302?path=ms-media%2Fmovie.mkv",
			"DirectStreamUrl": "/emby/videos/1/stream.mkv"
		}]
	}`)

	got := extractPlaybackInfo115Path(body, "hexgate.local:2083")
	if got != "ms-media/movie.mkv" {
		t.Fatalf("expected extracted path, got %q", got)
	}
}

func TestExtractPlaybackInfo115SourcePickCode(t *testing.T) {
	body := []byte(`{
		"MediaSources": [{
			"Path": "http://hexgate.local:2083/strm/api/302?pickcode=ds4rt82pp2zspxy8i",
			"DirectStreamUrl": "/emby/videos/1/stream.mkv"
		}]
	}`)

	got := extractPlaybackInfo115Source(body, "hexgate.local:2083")
	if got != "pickcode:ds4rt82pp2zspxy8i" {
		t.Fatalf("expected extracted pickcode source, got %q", got)
	}
}

func TestRewritePlaybackInfoSTRMURLToDirectURL(t *testing.T) {
	body := []byte(`{
		"MediaSources": [{
			"Path": "http://hexgate.local:2083/strm/api/302?pickcode=ds4rt82pp2zspxy8i",
			"DirectStreamUrl": "/emby/videos/1/stream.mkv"
		}]
	}`)
	cdnURL := "https://cdn.example.test/video.mp4?t=1"

	rewritten, changed := rewritePlaybackInfoSTRMURLsToDirectURL(body, "hexgate.local:2083", cdnURL)

	if !changed {
		t.Fatal("expected STRM URL to be rewritten")
	}
	if strings.Contains(string(rewritten), "hexgate.local:2083/strm/api/302") {
		t.Fatalf("expected standard STRM URL to be removed, got %s", string(rewritten))
	}
	if !strings.Contains(string(rewritten), cdnURL) {
		t.Fatalf("expected direct CDN URL, got %s", string(rewritten))
	}
}

func TestIsEmbyPlaybackRequest(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want bool
	}{
		{name: "playback", url: "http://hexgate.local/emby/Items/1/PlaybackInfo?IsPlayback=true", want: true},
		{name: "playback case insensitive", url: "http://hexgate.local/emby/Items/1/PlaybackInfo?IsPlayback=TRUE", want: true},
		{name: "media info", url: "http://hexgate.local/emby/Items/1/PlaybackInfo?IsPlayback=false", want: false},
		{name: "missing", url: "http://hexgate.local/emby/Items/1/PlaybackInfo", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tt.url, nil)
			if got := isEmbyPlaybackRequest(req); got != tt.want {
				t.Fatalf("expected %v, got %v", tt.want, got)
			}
		})
	}
}

func TestPlaybackRequestsSkipSynchronousAccountRefresh(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want bool
	}{
		{name: "metadata", url: "http://hexgate.local/emby/Users/user-1/Items/1", want: true},
		{name: "playback info", url: "http://hexgate.local/emby/Items/1/PlaybackInfo?IsPlayback=true", want: false},
		{name: "stream", url: "http://hexgate.local/emby/videos/1/stream.mkv", want: false},
		{name: "playing event", url: "http://hexgate.local/emby/Sessions/Playing", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.url, nil)
			if got := shouldRefreshUserAccountsSynchronously(req); got != tt.want {
				t.Fatalf("shouldRefreshUserAccountsSynchronously() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEmbyItemDetailDoesNotStartPlaybackPreheat(t *testing.T) {
	prewarmRequested := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("Fields") == "MediaSources,UserData" {
			prewarmRequested <- struct{}{}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Id":"1"}`))
	}))
	defer upstream.Close()

	r := &Redir302{
		EmbyURL:         upstream.URL,
		EmbyAPIKey:      "test-key",
		PlaybackPreheat: true,
		logger:          zap.NewNop(),
	}
	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/Users/user-1/Items/1", nil)
	rec := httptest.NewRecorder()

	if err := r.ServeHTTP(rec, req, caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error {
		t.Fatal("Emby item detail request reached next handler")
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if userID, ok := loadTimedString(&r.embyItemUserCache, "192.0.2.1|1"); !ok || userID != "user-1" {
		t.Fatalf("cached user = %q, %v; want user-1, true", userID, ok)
	}

	select {
	case <-prewarmRequested:
		t.Fatal("item detail request started a playback preheat")
	case <-time.After(150 * time.Millisecond):
	}
}

func TestPlaybackInfoOnlyExposesDirectURLForPlayback(t *testing.T) {
	const (
		itemID   = "370051"
		pickCode = "cs9huxqlkugludzoy"
		strmURL  = "http://hexgate.local:2083/strm/api/302?pickcode=cs9huxqlkugludzoy"
		cdnURL   = "https://cdn.example.test/video.mkv?t=1"
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"MediaSources":[{"Path":%q}]}`, strmURL)
	}))
	defer upstream.Close()

	r := &Redir302{
		CacheTTL:         1800,
		EmbyURL:          upstream.URL,
		StandardSTRMHost: "hexgate.local:2083",
		logger:           zap.NewNop(),
	}
	r.downloadCache.Store(pickCodeDownloadCacheKey(pickCode, ""), &downloadURLCacheEntry{
		url:       cdnURL,
		expiresAt: time.Now().Add(time.Minute),
		fileName:  "video.mkv",
	})

	tests := []struct {
		name       string
		isPlayback string
		wantPath   string
	}{
		{name: "media info keeps STRM", isPlayback: "false", wantPath: strmURL},
		{name: "playback exposes CDN", isPlayback: "true", wantPath: cdnURL},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://hexgate.local:2083/emby/Items/"+itemID+"/PlaybackInfo?IsPlayback="+tt.isPlayback, nil)
			rec := httptest.NewRecorder()

			handled, err := r.rewriteEmbyPlaybackInfo(rec, req, itemID, nil, "127.0.0.1")
			if err != nil {
				t.Fatal(err)
			}
			if !handled {
				t.Fatal("expected PlaybackInfo request to be handled")
			}

			var response struct {
				MediaSources []struct {
					Path string `json:"Path"`
				} `json:"MediaSources"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if len(response.MediaSources) != 1 || response.MediaSources[0].Path != tt.wantPath {
				t.Fatalf("expected path %q, got %#v", tt.wantPath, response.MediaSources)
			}
			if source, ok := r.embyPathCache.Load("emby:" + itemID); !ok || source != "pickcode:"+pickCode {
				t.Fatalf("expected extracted source to be cached, got %q", source)
			}
		})
	}
}

func TestRepeatedPlaybackInfoRefreshesCDNOnThirdRequest(t *testing.T) {
	r := &Redir302{logger: zap.NewNop()}
	source := "video/tv/国产剧/白日提灯 (2026)/Season 1/白日提灯 - S01E06.mkv"
	clientIP := "127.0.0.1"
	userAgent := "VidHub/3.0.0"

	if r.shouldRefreshPlaybackInfoCDN(clientIP, source, userAgent) {
		t.Fatal("first PlaybackInfo request should not refresh")
	}
	if r.shouldRefreshPlaybackInfoCDN(clientIP, source, userAgent) {
		t.Fatal("second PlaybackInfo request should not refresh")
	}
	if !r.shouldRefreshPlaybackInfoCDN(clientIP, source, userAgent) {
		t.Fatal("third PlaybackInfo request should refresh")
	}
	if r.shouldRefreshPlaybackInfoCDN(clientIP, source, userAgent) {
		t.Fatal("refresh counter should reset after forced refresh")
	}
}

func TestRewriteNonStandardPlaybackInfoSTRMToEmby(t *testing.T) {
	body := []byte(`{
		"MediaSources": [{
			"Path": "https://openani.an-i.workers.dev/video.mp4",
			"DirectStreamUrl": "/emby/videos/1/stream.mkv"
		}]
	}`)

	rewritten, changed := rewriteNonStandardPlaybackInfoSTRMToEmby(body, "hexgate.local:2083")

	if !changed {
		t.Fatal("expected non-standard STRM URL to be rewritten")
	}
	if strings.Contains(string(rewritten), "openani.an-i.workers.dev") {
		t.Fatalf("expected external URL to be removed, got %s", string(rewritten))
	}
	if !strings.Contains(string(rewritten), `"/emby/videos/1/stream.mkv"`) {
		t.Fatalf("expected Emby stream fallback URL, got %s", string(rewritten))
	}
}

func TestRewriteNonStandardPlaybackInfoSTRMLeavesStandardHexgateURL(t *testing.T) {
	body := []byte(`{
		"MediaSources": [{
			"Path": "http://hexgate.local:2083/strm/api/302?pickcode=ds4rt82pp2zspxy8i",
			"DirectStreamUrl": "/emby/videos/1/stream.mkv"
		}]
	}`)

	rewritten, changed := rewriteNonStandardPlaybackInfoSTRMToEmby(body, "hexgate.local:2083")

	if changed {
		t.Fatalf("expected standard Hexgate STRM URL to be preserved, got %s", string(rewritten))
	}
}

func TestRewriteNonStandardPlaybackInfoSTRMWithoutEmbyURLIsUnchanged(t *testing.T) {
	body := []byte(`{
		"MediaSources": [{
			"Path": "https://example.test/video.mp4"
		}]
	}`)

	rewritten, changed := rewriteNonStandardPlaybackInfoSTRMToEmby(body, "hexgate.local:2083")

	if changed {
		t.Fatalf("expected source without Emby fallback URL to be preserved, got %s", string(rewritten))
	}
}

func TestExtractPlaybackInfoIgnoresNonStandardHost(t *testing.T) {
	body := []byte(`{
		"MediaSources": [{
			"Path": "http://other.local:9999/strm/api/302?path=ms-media%2Fmovie.mkv",
			"DirectStreamUrl": "/emby/videos/1/stream.mkv"
		}]
	}`)

	got := extractPlaybackInfo115Source(body, "hexgate.local:2083")
	if got != "" {
		t.Fatalf("expected non-standard host to be ignored, got %q", got)
	}
}

func TestExtractPlaybackInfoIgnoresExternalStrmUrl(t *testing.T) {
	body := []byte(`{
		"MediaSources": [{
			"Path": "https://openani.an-i.workers.dev/2026-4/%5BANi%5D%20Re%EF%BC%9A%E5%BE%9E%E9%9B%B6%E9%96%8B%E5%A7%8B%E7%9A%84%E7%95%B0%E4%B8%96%E7%95%8C%E7%94%9F%E6%B4%BB%20%E7%AC%AC%E5%9B%9B%E5%AD%A3%20-%2008%20%5B1080P%5D%5BBaha%5D%5BWEB-DL%5D%5BAAC%20AVC%5D%5BAHC%5D.mp4",
			"DirectStreamUrl": "/emby/videos/1/stream.mkv"
		}]
	}`)

	got := extractPlaybackInfo115Source(body, "hexgate.local:2083")
	if got != "" {
		t.Fatalf("expected external STRM url to be ignored, got %q", got)
	}
}

func TestEmbyUserIDFromAuthorizationHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/strm/api/302?pickcode=abc", nil)
	req.Header.Set("X-Emby-Authorization", `Emby UserId=\"0c37cb10f13648b7aad9ec7c0a586f62\"\, Client=\"VidHub\"`)

	if got := embyUserIDFromRequest(req); got != "0c37cb10f13648b7aad9ec7c0a586f62" {
		t.Fatalf("expected user id from authorization header, got %q", got)
	}
}

func TestDisableRuntimeCookieSkipsNonSecurityBlockFailure(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	content := `cookies:
  main_cookies:
    - name: bad
      enabled: true
      cookie: "UID=bad; CID=bad; SEID=bad"
    - name: good
      enabled: true
      cookie: "UID=good; CID=good; SEID=good"
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	r := &Redir302{
		ConfigFile: configPath,
		logger:     zap.NewNop(),
		driverEntries: []*driverEntry{
			{
				name:       "bad",
				configName: "bad",
				cookie:     "UID=bad; CID=bad; SEID=bad",
			},
			{
				name:       "good",
				configName: "good",
				cookie:     "UID=good; CID=good; SEID=good",
			},
		},
	}

	r.disableRuntimeCookie(r.driverEntries[0], "获取下载链接失败，可能已失效或遇到风控", fmt.Errorf("cookie expired"))

	cfg, err := gcfg.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Cookies.MainCookies[0].Enabled {
		t.Fatal("expected bad cookie to remain enabled for non-security-block failure")
	}
	if !cfg.Cookies.MainCookies[1].Enabled {
		t.Fatal("expected good cookie to remain enabled")
	}
	if len(r.driverEntries) != 2 {
		t.Fatalf("expected runtime drivers to remain, got %#v", r.driverEntries)
	}
}

func TestDisableRuntimeCookieSkipsTransientContextFailure(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	content := `cookies:
  main_cookies:
    - name: maybe-good
      enabled: true
      cookie: "UID=maybe-good; CID=maybe-good; SEID=maybe-good"
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	r := &Redir302{
		ConfigFile: configPath,
		logger:     zap.NewNop(),
		driverEntries: []*driverEntry{
			{
				name:       "maybe-good",
				configName: "maybe-good",
				cookie:     "UID=maybe-good; CID=maybe-good; SEID=maybe-good",
			},
		},
	}

	err := fmt.Errorf("API 限速等待失败: %w", context.Canceled)
	r.disableRuntimeCookie(r.driverEntries[0], "获取下载链接失败，可能已失效或遇到风控", err)

	cfg, err := gcfg.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Cookies.MainCookies[0].Enabled {
		t.Fatal("expected cookie to remain enabled for context cancellation")
	}
	if len(r.driverEntries) != 1 || r.driverEntries[0].name != "maybe-good" {
		t.Fatalf("expected runtime driver to remain, got %#v", r.driverEntries)
	}
}

func TestRedirectStopsTryingCookiesWhenContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	r := &Redir302{driverEntries: []*driverEntry{{
		name: "must-not-be-called",
		resolveStreamFunc: func(context.Context, vfsplugin.StreamRequest) (*vfsplugin.StreamResolution, error) {
			t.Fatal("must-not-be-called should not be invoked when ctx is done")
			return nil, nil
		},
	}}}
	if got := r.redirectStreamUncached(ctx, nil, vfsplugin.StreamRequest{PickCode: "pick-code"}, "cache-key", false); !strings.Contains(got.trace, "canceled") {
		t.Fatalf("unexpected pick-code trace: %q", got.trace)
	}
}

func TestDisableRuntimeCookieDisables115SecurityBlock(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	content := `cookies:
  main_cookies:
    - name: blocked
      enabled: true
      cookie: "UID=blocked; CID=blocked; SEID=blocked"
    - name: backup
      enabled: true
      cookie: "UID=backup; CID=backup; SEID=backup"
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	r := &Redir302{
		ConfigFile: configPath,
		logger:     zap.NewNop(),
		driverEntries: []*driverEntry{
			{
				name:       "blocked",
				configName: "blocked",
				cookie:     "UID=blocked; CID=blocked; SEID=blocked",
			},
			{
				name:       "backup",
				configName: "backup",
				cookie:     "UID=backup; CID=backup; SEID=backup",
			},
		},
	}

	err := fmt.Errorf("get download info failed: 由于你访问的URL可能对网站造成安全威胁，您的访问被阻断")
	r.disableRuntimeCookie(r.driverEntries[0], "获取下载链接失败，可能已失效或遇到风控", err)

	cfg, err := gcfg.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cookies.MainCookies[0].Enabled {
		t.Fatal("expected cookie to be disabled for 115 security block")
	}
	if !cfg.Cookies.MainCookies[1].Enabled {
		t.Fatal("expected backup cookie to stay enabled")
	}
	if len(r.driverEntries) != 1 || r.driverEntries[0].name != "backup" {
		t.Fatalf("expected runtime driver to keep backup only, got %#v", r.driverEntries)
	}
}

func TestDisableRuntimeCookieKeepsOtherCookiesWithSameName(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	content := `cookies:
  main_cookies:
    - name: same-account
      enabled: true
      cookie: "UID=blocked; CID=blocked; SEID=blocked"
    - name: same-account
      enabled: true
      cookie: "UID=good; CID=good; SEID=good"
`
	if err := os.WriteFile(configPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	r := &Redir302{
		ConfigFile: configPath,
		logger:     zap.NewNop(),
		driverEntries: []*driverEntry{
			{
				name:       "same-account",
				configName: "same-account",
				cookie:     "UID=blocked; CID=blocked; SEID=blocked",
			},
			{
				name:       "same-account",
				configName: "same-account",
				cookie:     "UID=good; CID=good; SEID=good",
			},
		},
	}

	err := fmt.Errorf("get download info failed: 由于你访问的URL可能对网站造成安全威胁，您的访问被阻断")
	r.disableRuntimeCookie(r.driverEntries[0], "获取下载链接失败，可能已失效或遇到风控", err)

	cfg, err := gcfg.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cookies.MainCookies[0].Enabled {
		t.Fatal("expected blocked cookie to be disabled")
	}
	if !cfg.Cookies.MainCookies[1].Enabled {
		t.Fatal("expected other cookie with same name to remain enabled")
	}
	if len(r.driverEntries) != 1 || r.driverEntries[0].cookie != "UID=good; CID=good; SEID=good" {
		t.Fatalf("expected only blocked runtime driver to be removed, got %#v", r.driverEntries)
	}
}

func requestThroughEmbyProxy(t *testing.T, r *Redir302, next caddyhttp.Handler) string {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "http://hexgate.local/emby/System/Info/Public?x=1", nil)
	rec := httptest.NewRecorder()
	if err := r.proxyEmbyOrNext(rec, req, next); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%q", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func writeRedir302TestConfig(t *testing.T, path, embyURL string) {
	t.Helper()

	content := fmt.Sprintf(`emby:
  url: %q
  api_key: test-key
cookies:
  cache_ttl: 1800
  sticky_ttl: 14400
  qps: 0.8
  download_qps: 1
`, embyURL)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}
