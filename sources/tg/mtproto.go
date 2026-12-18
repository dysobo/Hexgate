package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"golang.org/x/net/proxy"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type channelTargetKind string

const (
	channelKindPublic channelTargetKind = "public"
	channelKindInvite channelTargetKind = "invite"
	channelKindID     channelTargetKind = "id"
)

type channelTarget struct {
	Raw       string
	Kind      channelTargetKind
	Username  string // for public channels
	Invite    string // for +hash / joinchat/hash
	ChannelID int64  // bare MTProto channel ID (without -100 prefix)
	Display   string // human-readable label for logs/subtitles/checks
	CanonKey  string // deduplication key
}

func (t channelTarget) RequiresLogin() bool {
	return t.Kind != channelKindPublic
}

func parseChannelTargets(raw string) []channelTarget {
	parts := splitCSV(raw)
	seen := make(map[string]struct{}, len(parts))
	out := make([]channelTarget, 0, len(parts))
	for _, item := range parts {
		target, ok := parseSingleChannelTarget(item)
		if !ok {
			continue
		}
		if _, dup := seen[target.CanonKey]; dup {
			continue
		}
		seen[target.CanonKey] = struct{}{}
		out = append(out, target)
	}
	return out
}

func parseSingleChannelTarget(raw string) (channelTarget, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return channelTarget{}, false
	}

	// Normalize t.me / telegram.me URLs.
	lower := strings.ToLower(s)
	if idx := strings.Index(lower, "t.me/"); idx >= 0 {
		s = s[idx+len("t.me/"):]
	} else if idx := strings.Index(lower, "telegram.me/"); idx >= 0 {
		s = s[idx+len("telegram.me/"):]
	}
	if qIdx := strings.IndexByte(s, '?'); qIdx >= 0 {
		s = s[:qIdx]
	}
	s = strings.Trim(s, "/ ")
	if s == "" {
		return channelTarget{}, false
	}

	// Private channel message link: t.me/c/<channel_id>[/<msg_id>]
	if strings.HasPrefix(strings.ToLower(s), "c/") {
		rest := s[2:]
		seg := strings.SplitN(rest, "/", 2)[0]
		if id, err := strconv.ParseInt(strings.TrimSpace(seg), 10, 64); err == nil && id > 0 {
			disp := fmt.Sprintf("-100%d", id)
			return channelTarget{
				Raw:       raw,
				Kind:      channelKindID,
				ChannelID: id,
				Display:   disp,
				CanonKey:  "id:" + strconv.FormatInt(id, 10),
			}, true
		}
	}

	// Private invite link: +<hash> or joinchat/<hash>
	if strings.HasPrefix(s, "+") {
		hash := strings.TrimSpace(strings.SplitN(strings.TrimPrefix(s, "+"), "/", 2)[0])
		if hash != "" {
			return channelTarget{
				Raw:      raw,
				Kind:     channelKindInvite,
				Invite:   hash,
				Display:  "+" + hash,
				CanonKey: "invite:" + hash,
			}, true
		}
	}
	if strings.HasPrefix(strings.ToLower(s), "joinchat/") {
		hash := strings.TrimSpace(strings.SplitN(s[len("joinchat/"):], "/", 2)[0])
		if hash != "" {
			return channelTarget{
				Raw:      raw,
				Kind:     channelKindInvite,
				Invite:   hash,
				Display:  "+" + hash,
				CanonKey: "invite:" + hash,
			}, true
		}
	}

	// Numeric channel ID: -1001234567890 or id:1234567890
	if strings.HasPrefix(strings.ToLower(s), "id:") {
		numStr := strings.TrimSpace(s[3:])
		if id, ok := normalizeChannelID(numStr); ok {
			disp := fmt.Sprintf("-100%d", id)
			return channelTarget{
				Raw:       raw,
				Kind:      channelKindID,
				ChannelID: id,
				Display:   disp,
				CanonKey:  "id:" + strconv.FormatInt(id, 10),
			}, true
		}
	}
	if id, ok := normalizeChannelID(s); ok {
		disp := fmt.Sprintf("-100%d", id)
		return channelTarget{
			Raw:       raw,
			Kind:      channelKindID,
			ChannelID: id,
			Display:   disp,
			CanonKey:  "id:" + strconv.FormatInt(id, 10),
		}, true
	}

	// Public channel username: @name, s/name, name/123
	s = strings.TrimPrefix(s, "@")
	if strings.HasPrefix(strings.ToLower(s), "s/") {
		s = s[2:]
	}
	s = strings.SplitN(s, "/", 2)[0]
	s = strings.Trim(s, "/ @")
	if s == "" {
		return channelTarget{}, false
	}
	return channelTarget{
		Raw:      raw,
		Kind:     channelKindPublic,
		Username: s,
		Display:  s,
		CanonKey: "public:" + strings.ToLower(s),
	}, true
}

func normalizeChannelID(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if strings.HasPrefix(s, "-100") && len(s) > 4 {
		id, err := strconv.ParseInt(s[4:], 10, 64)
		return id, err == nil && id > 0
	}
	if strings.HasPrefix(s, "-") && len(s) > 1 {
		id, err := strconv.ParseInt(s[1:], 10, 64)
		return id, err == nil && id > 0
	}
	// Bare numeric ID (at least 6 digits so short numeric usernames don't get misclassified)
	if len(s) >= 6 {
		id, err := strconv.ParseInt(s, 10, 64)
		return id, err == nil && id > 0
	}
	return 0, false
}

func encodeSessionToken(data []byte) string {
	return base64.StdEncoding.EncodeToString(data)
}

func decodeSessionToken(token string) ([]byte, error) {
	s := strings.TrimSpace(token)
	if s == "" {
		return nil, errors.New("empty session token")
	}
	if strings.HasPrefix(s, "{") {
		return []byte(s), nil
	}
	s = strings.TrimPrefix(s, "tg1:")
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil && len(b) > 0 {
			return b, nil
		}
	}
	return nil, errors.New("invalid telegram session encoding")
}

type resolvedProxy struct {
	raw        string
	directOnly bool
	source     string // "system" | "instance" | "direct" | "env" | ""
	url        *neturl.URL
}

func isDirectProxyKeyword(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "direct", "none", "off":
		return true
	default:
		return false
	}
}

func parseProxyConfig(proxyRaw, proxySource string) (resolvedProxy, error) {
	p := strings.TrimSpace(proxyRaw)
	src := strings.ToLower(strings.TrimSpace(proxySource))
	if isDirectProxyKeyword(p) {
		return resolvedProxy{raw: p, directOnly: true, source: "direct"}, nil
	}
	if p == "" {
		if hasEnvProxy() {
			return resolvedProxy{source: "env"}, nil
		}
		return resolvedProxy{}, nil
	}
	u, err := neturl.Parse(p)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return resolvedProxy{}, fmt.Errorf("代理地址格式无效（%q），请填写完整地址如 http://127.0.0.1:7890 或 socks5://127.0.0.1:7891（留空默认跟随系统代理，填 direct 强制直连）", p)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return resolvedProxy{}, fmt.Errorf("不支持的代理协议 %q（支持 http / https / socks5 / socks5h）", u.Scheme)
	}
	if src == "" {
		src = "instance"
	}
	return resolvedProxy{
		raw:    p,
		source: src,
		url:    u,
	}, nil
}

func hasEnvProxy() bool {
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return true
		}
	}
	return false
}

func (rp resolvedProxy) MaskedURL() string {
	if rp.url == nil {
		return ""
	}
	return fmt.Sprintf("%s://%s", strings.ToLower(rp.url.Scheme), rp.url.Host)
}

func (rp resolvedProxy) Summary() string {
	switch {
	case rp.directOnly:
		return "强制直连"
	case rp.url != nil && rp.source == "system":
		return "系统代理 " + rp.MaskedURL()
	case rp.url != nil:
		return "独立代理 " + rp.MaskedURL()
	case rp.source == "env":
		return "环境代理"
	default:
		return "直连（未配置系统或独立代理）"
	}
}

func newSOCKS5DialFunc(u *neturl.URL) (dcs.DialFunc, error) {
	socksURL := *u
	// x/net/proxy registers "socks5" (which sends target hostnames for remote DNS resolution, equivalent to socks5h).
	socksURL.Scheme = "socks5"
	dialer, err := proxy.FromURL(&socksURL, proxy.Direct)
	if err != nil {
		return nil, fmt.Errorf("SOCKS5 代理初始化失败: %w", err)
	}
	if cd, ok := dialer.(proxy.ContextDialer); ok {
		return cd.DialContext, nil
	}
	return func(_ context.Context, network, addr string) (net.Conn, error) {
		return dialer.Dial(network, addr)
	}, nil
}

func applyProxyToTransport(tr *http.Transport, rp resolvedProxy) error {
	if tr == nil {
		return nil
	}
	if rp.directOnly {
		tr.Proxy = nil
		return nil
	}
	if rp.url == nil {
		return nil
	}
	switch strings.ToLower(rp.url.Scheme) {
	case "http", "https":
		tr.Proxy = http.ProxyURL(rp.url)
		return nil
	case "socks5", "socks5h":
		dialFn, err := newSOCKS5DialFunc(rp.url)
		if err != nil {
			return err
		}
		tr.Proxy = nil
		tr.DialContext = dialFn
		return nil
	default:
		return fmt.Errorf("不支持的代理协议 %q", rp.url.Scheme)
	}
}

func buildMTProtoDialer(proxyRaw string) (dcs.DialFunc, error) {
	rp, err := parseProxyConfig(proxyRaw, "")
	if err != nil {
		return nil, err
	}
	if rp.directOnly || rp.url == nil {
		return nil, nil
	}
	switch strings.ToLower(rp.url.Scheme) {
	case "socks5", "socks5h":
		return newSOCKS5DialFunc(rp.url)
	case "http", "https":
		return newHTTPConnectDialer(rp.url), nil
	default:
		return nil, fmt.Errorf("不支持的代理协议 %q（支持 http / socks5）", rp.url.Scheme)
	}
}

func newHTTPConnectDialer(proxyURL *neturl.URL) dcs.DialFunc {
	proxyAddr := proxyURL.Host
	if proxyURL.Port() == "" {
		if strings.EqualFold(proxyURL.Scheme, "https") {
			proxyAddr = net.JoinHostPort(proxyURL.Hostname(), "443")
		} else {
			proxyAddr = net.JoinHostPort(proxyURL.Hostname(), "80")
		}
	}
	var authHeader string
	if proxyURL.User != nil {
		user := proxyURL.User.Username()
		pass, _ := proxyURL.User.Password()
		authHeader = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	}
	baseDialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := baseDialer.DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, fmt.Errorf("连接 HTTP 代理失败: %w", err)
		}
		if deadline, ok := ctx.Deadline(); ok {
			_ = conn.SetDeadline(deadline)
		}
		req := &http.Request{
			Method: http.MethodConnect,
			URL:    &neturl.URL{Opaque: addr},
			Host:   addr,
			Header: make(http.Header),
		}
		if authHeader != "" {
			req.Header.Set("Proxy-Authorization", authHeader)
		}
		if err := req.Write(conn); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("发送代理 CONNECT 请求失败: %w", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("读取代理 CONNECT 响应失败: %w", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			_ = conn.Close()
			return nil, fmt.Errorf("HTTP 代理 CONNECT 被拒绝: %s", resp.Status)
		}
		_ = conn.SetDeadline(time.Time{})
		return conn, nil
	}
}

const (
	mtprotoRetryMaxAttempts     = 3
	mtprotoRetryBaseDelay       = 600 * time.Millisecond
	mtprotoRetryMaxDelay        = 5 * time.Second
	mtprotoMaxShortFloodWait    = 5 * time.Second
	joinedChannelsDefaultLimit  = 50
	joinedChannelsFallbackLimit = 20
	joinedChannelsMaxPages      = 10
)

func isMTProtoServer5xx(err error) bool {
	if err == nil {
		return false
	}
	if rpcErr, ok := tgerr.As(err); ok {
		return rpcErr.Code >= 500
	}
	return false
}

func newMTProtoRetryMiddleware(maxRetries int, baseDelay time.Duration) telegram.Middleware {
	if maxRetries < 0 {
		maxRetries = 0
	}
	if baseDelay <= 0 {
		baseDelay = mtprotoRetryBaseDelay
	}
	return telegram.MiddlewareFunc(func(next tg.Invoker) telegram.InvokeFunc {
		return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
			var lastErr error
			delay := baseDelay
			for attempt := 0; attempt <= maxRetries; attempt++ {
				err := next.Invoke(ctx, input, output)
				if err == nil {
					return nil
				}
				lastErr = err
				if attempt == maxRetries || ctx.Err() != nil {
					return err
				}

				var wait time.Duration
				switch {
				case isMTProtoServer5xx(err):
					wait = delay
					delay = min(delay*2, mtprotoRetryMaxDelay)
				default:
					if floodWait, ok := tgerr.AsFloodWait(err); ok && floodWait > 0 && floodWait <= mtprotoMaxShortFloodWait {
						wait = floodWait
					} else {
						return err
					}
				}

				log.Printf("[tg/mtproto] transient RPC error (%v), retrying %d/%d after %v", err, attempt+1, maxRetries, wait)
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
			}
			return lastErr
		}
	})
}

func newGotdClient(apiID int, apiHash string, store session.Storage, proxyRaw string, handler telegram.UpdateHandler) (*telegram.Client, error) {
	opts := telegram.Options{
		SessionStorage: store,
		UpdateHandler:  handler,
		NoUpdates:      handler == nil,
		Middlewares: []telegram.Middleware{
			newMTProtoRetryMiddleware(mtprotoRetryMaxAttempts, mtprotoRetryBaseDelay),
		},
	}
	dialFn, err := buildMTProtoDialer(proxyRaw)
	if err != nil {
		return nil, err
	}
	if dialFn != nil {
		opts.Resolver = dcs.Plain(dcs.PlainOptions{Dial: dialFn})
	}
	return telegram.NewClient(apiID, apiHash, opts), nil
}

type resolvedPeer struct {
	peer       tg.InputPeerClass
	channelID  int64
	accessHash int64
	pts        int
	username   string
	title      string
}

type joinedChannelInfo struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Username  string `json:"username,omitempty"`
	Target    string `json:"target"`
	Private   bool   `json:"private"`
	Broadcast bool   `json:"broadcast"`
}

type mtprotoManager struct {
	apiID    int
	apiHash  string
	proxyURL string
	store    *session.StorageMemory
	timeout  time.Duration

	realtime        *realtimeMonitor
	realtimeTargets []channelTarget

	connectMu sync.Mutex
	mu        sync.Mutex
	api       *tg.Client
	runCancel context.CancelFunc
	doneCh    chan struct{}

	cacheMu       sync.RWMutex
	peerCache     map[string]resolvedPeer
	dialogsByID   map[int64]resolvedPeer
	dialogsLoaded time.Time
}

func newMTProtoManager(apiID int, apiHash, sessionToken, proxyURL string, timeout time.Duration) (*mtprotoManager, error) {
	rawSession, err := decodeSessionToken(sessionToken)
	if err != nil {
		return nil, fmt.Errorf("Telegram Session 无效: %w", err)
	}
	store := &session.StorageMemory{}
	if err := store.StoreSession(context.Background(), rawSession); err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &mtprotoManager{
		apiID:       apiID,
		apiHash:     apiHash,
		proxyURL:    proxyURL,
		store:       store,
		timeout:     timeout,
		peerCache:   make(map[string]resolvedPeer),
		dialogsByID: make(map[int64]resolvedPeer),
	}, nil
}

func (m *mtprotoManager) AttachRealtime(rm *realtimeMonitor, targets []channelTarget) {
	if m == nil {
		return
	}
	m.realtime = rm
	m.realtimeTargets = append([]channelTarget(nil), targets...)
}

func (m *mtprotoManager) currentDoneCh() chan struct{} {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.doneCh
}

func (m *mtprotoManager) lookupPeerByID(channelID int64) (resolvedPeer, bool) {
	if m == nil || channelID <= 0 {
		return resolvedPeer{}, false
	}
	m.cacheMu.RLock()
	defer m.cacheMu.RUnlock()
	if rp, ok := m.dialogsByID[channelID]; ok {
		return rp, true
	}
	for _, rp := range m.peerCache {
		if rp.channelID == channelID {
			return rp, true
		}
	}
	return resolvedPeer{}, false
}

func (m *mtprotoManager) Close() {
	m.mu.Lock()
	cancel := m.runCancel
	done := m.doneCh
	m.runCancel = nil
	m.api = nil
	m.doneCh = nil
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

func (m *mtprotoManager) EnsureAPI(ctx context.Context) (*tg.Client, error) {
	m.mu.Lock()
	if m.api != nil && m.doneCh != nil {
		select {
		case <-m.doneCh:
			m.api = nil
			m.runCancel = nil
			m.doneCh = nil
		default:
			api := m.api
			m.mu.Unlock()
			return api, nil
		}
	}
	m.mu.Unlock()

	m.connectMu.Lock()
	defer m.connectMu.Unlock()

	// Re-check after acquiring connectMu in case a concurrent caller just established the session.
	m.mu.Lock()
	if m.api != nil && m.doneCh != nil {
		select {
		case <-m.doneCh:
			m.api = nil
			m.runCancel = nil
			m.doneCh = nil
		default:
			api := m.api
			m.mu.Unlock()
			return api, nil
		}
	}
	m.mu.Unlock()

	var gaps *updates.Manager
	var updateHandler telegram.UpdateHandler
	if m.realtime != nil && m.realtime.enabled {
		dispatcher := tg.NewUpdateDispatcher()
		dispatcher.OnNewChannelMessage(func(uCtx context.Context, e tg.Entities, u *tg.UpdateNewChannelMessage) error {
			if msg, ok := u.Message.(*tg.Message); ok {
				m.realtime.HandleTGMessage(uCtx, e, msg, false, m.lookupPeerByID)
			}
			return nil
		})
		dispatcher.OnEditChannelMessage(func(uCtx context.Context, e tg.Entities, u *tg.UpdateEditChannelMessage) error {
			if msg, ok := u.Message.(*tg.Message); ok {
				m.realtime.HandleTGMessage(uCtx, e, msg, true, m.lookupPeerByID)
			}
			return nil
		})
		dispatcher.OnNewMessage(func(uCtx context.Context, e tg.Entities, u *tg.UpdateNewMessage) error {
			if msg, ok := u.Message.(*tg.Message); ok {
				m.realtime.HandleTGMessage(uCtx, e, msg, false, m.lookupPeerByID)
			}
			return nil
		})
		gaps = updates.New(updates.Config{
			Handler:                         dispatcher,
			MaxChannelDifferenceConcurrency: 4,
		})
		updateHandler = gaps
	}

	client, err := newGotdClient(m.apiID, m.apiHash, m.store, m.proxyURL, updateHandler)
	if err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	readyCh := make(chan *tg.Client, 1)
	errCh := make(chan error, 1)
	doneCh := make(chan struct{})

	go func() {
		defer close(doneCh)
		runErr := client.Run(runCtx, func(cctx context.Context) error {
			status, authErr := client.Auth().Status(cctx)
			if authErr != nil {
				return fmt.Errorf("校验 Telegram 会话失败: %w", authErr)
			}
			if !status.Authorized {
				return errors.New("Telegram 登录会话已失效，请重新扫码登录")
			}
			readyCh <- client.API()
			if gaps != nil && status.User != nil {
				return gaps.Run(cctx, client.API(), status.User.ID, updates.AuthOptions{
					Forget: true,
					OnStart: func(sctx context.Context) {
						go m.primeRealtimeChannels(sctx, client.API(), gaps)
					},
				})
			}
			<-cctx.Done()
			return nil
		})
		if runErr != nil {
			select {
			case errCh <- runErr:
			default:
			}
		}
		m.mu.Lock()
		if m.doneCh == doneCh {
			m.api = nil
			m.runCancel = nil
			m.doneCh = nil
		}
		m.mu.Unlock()
	}()

	m.mu.Lock()
	m.runCancel = cancel
	m.doneCh = doneCh
	m.mu.Unlock()

	waitTimeout := m.timeout
	if waitTimeout < 15*time.Second {
		waitTimeout = 15 * time.Second
	}
	timer := time.NewTimer(waitTimeout)
	defer timer.Stop()

	select {
	case api := <-readyCh:
		m.mu.Lock()
		if m.doneCh == doneCh {
			m.api = api
		}
		m.mu.Unlock()
		return api, nil
	case runErr := <-errCh:
		cancel()
		return nil, runErr
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	case <-timer.C:
		cancel()
		return nil, fmt.Errorf("连接 Telegram MTProto 超时（%v），请检查代理设置", waitTimeout)
	}
}

// primeRealtimeChannels resolves configured & joined channels and registers them with
// gotd's updates.Manager so broadcast/private channels reliably push new messages.
func (m *mtprotoManager) primeRealtimeChannels(ctx context.Context, api *tg.Client, gaps *updates.Manager) {
	if m == nil || api == nil || gaps == nil || m.realtime == nil {
		return
	}
	primeCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	_, byID, err := fetchJoinedChannels(primeCtx, api)
	if err == nil && len(byID) > 0 {
		m.cacheMu.Lock()
		m.dialogsByID = byID
		m.dialogsLoaded = time.Now()
		m.cacheMu.Unlock()
	}

	tracked := make(map[int64]struct{})
	trackPeer := func(rp resolvedPeer) {
		if rp.channelID <= 0 || rp.accessHash == 0 {
			return
		}
		if _, dup := tracked[rp.channelID]; dup {
			return
		}
		pts := rp.pts
		if pts <= 0 {
			pts = 1
		}
		if tErr := gaps.TrackChannel(primeCtx, rp.channelID, rp.accessHash, pts); tErr == nil {
			tracked[rp.channelID] = struct{}{}
		}
	}

	if m.realtime.scope == realtimeScopeAllJoined {
		m.cacheMu.RLock()
		peers := make([]resolvedPeer, 0, len(m.dialogsByID))
		for _, rp := range m.dialogsByID {
			peers = append(peers, rp)
		}
		m.cacheMu.RUnlock()
		for _, rp := range peers {
			if primeCtx.Err() != nil {
				break
			}
			trackPeer(rp)
		}
	}

	// Always resolve explicitly configured targets so invite links & usernames map to channel IDs.
	for _, target := range m.realtimeTargets {
		if primeCtx.Err() != nil {
			break
		}
		rp, rErr := m.resolveTarget(primeCtx, api, target)
		if rErr != nil {
			continue
		}
		m.realtime.RegisterResolvedPeer(rp)
		if rp.pts <= 0 {
			m.cacheMu.RLock()
			if d, ok := m.dialogsByID[rp.channelID]; ok && d.pts > 0 {
				rp.pts = d.pts
			}
			m.cacheMu.RUnlock()
		}
		trackPeer(rp)
	}
	m.realtime.setTrackedCount(len(tracked))
}

type channelPageResult struct {
	items         []vfsplugin.SourceItem
	messageBlocks int
	minMsgID      int
	maxMsgID      int
	nextBeforeID  int
	via           string
}

type globalSearchHit struct {
	channelKey   string
	channelLabel string
	items        []vfsplugin.SourceItem
}

func (m *mtprotoManager) FetchChannel(ctx context.Context, target channelTarget, query string, limit int) ([]vfsplugin.SourceItem, int, error) {
	page, err := m.FetchChannelPage(ctx, target, query, 0, limit)
	if err != nil {
		return nil, 0, err
	}
	return page.items, page.messageBlocks, nil
}

func (m *mtprotoManager) FetchChannelPage(ctx context.Context, target channelTarget, query string, offsetID, limit int) (channelPageResult, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	callCtx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()

	api, err := m.EnsureAPI(callCtx)
	if err != nil {
		return channelPageResult{}, err
	}
	peer, err := m.resolveTarget(callCtx, api, target)
	if err != nil {
		return channelPageResult{}, err
	}

	var msgsClass tg.MessagesMessagesClass
	q := strings.TrimSpace(query)
	if q != "" {
		msgsClass, err = api.MessagesSearch(callCtx, &tg.MessagesSearchRequest{
			Peer:     peer.peer,
			Q:        q,
			Filter:   &tg.InputMessagesFilterEmpty{},
			OffsetID: offsetID,
			Limit:    limit,
		})
	} else {
		msgsClass, err = api.MessagesGetHistory(callCtx, &tg.MessagesGetHistoryRequest{
			Peer:     peer.peer,
			OffsetID: offsetID,
			Limit:    limit,
		})
	}
	if err != nil {
		return channelPageResult{}, fmt.Errorf("MTProto 拉取消息失败: %w", err)
	}

	msgs := extractTGMessages(msgsClass)
	minID, maxID := minMaxTGMsgID(msgs)
	label := target.Display
	if peer.username != "" {
		label = peer.username
	} else if peer.title != "" {
		label = peer.title
	}
	items := parseMTProtoMessages(label, peer.username, peer.channelID, msgs)
	nextBefore := 0
	if len(msgs) > 0 && minID > 1 {
		nextBefore = minID
	}
	return channelPageResult{
		items:         items,
		messageBlocks: len(msgs),
		minMsgID:      minID,
		maxMsgID:      maxID,
		nextBeforeID:  nextBefore,
		via:           "mtproto",
	}, nil
}

func (m *mtprotoManager) FetchChannelPages(ctx context.Context, target channelTarget, query string, maxPages, perPage int) ([]vfsplugin.SourceItem, int, error) {
	if maxPages <= 1 {
		return m.FetchChannel(ctx, target, query, perPage)
	}
	if perPage <= 0 {
		perPage = 40
	}
	seen := make(map[string]struct{})
	var all []vfsplugin.SourceItem
	totalBlocks := 0
	offsetID := 0

	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			if len(all) > 0 {
				return all, totalBlocks, nil
			}
			return nil, totalBlocks, err
		}
		res, err := m.FetchChannelPage(ctx, target, query, offsetID, perPage)
		if err != nil {
			if page > 0 && len(all) > 0 {
				return all, totalBlocks, nil
			}
			return nil, totalBlocks, err
		}
		totalBlocks += res.messageBlocks
		for _, it := range res.items {
			if _, dup := seen[it.ExternalID]; dup {
				continue
			}
			seen[it.ExternalID] = struct{}{}
			all = append(all, it)
		}
		if res.messageBlocks == 0 || res.nextBeforeID <= 0 || (offsetID > 0 && res.nextBeforeID >= offsetID) {
			break
		}
		offsetID = res.nextBeforeID
	}
	return all, totalBlocks, nil
}

func (m *mtprotoManager) SearchGlobal(ctx context.Context, query string, maxPages, perPage int) ([]globalSearchHit, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if maxPages <= 0 {
		maxPages = 1
	}
	if maxPages > 3 {
		maxPages = 3
	}
	if perPage <= 0 {
		perPage = 40
	}
	if perPage > 80 {
		perPage = 80
	}

	callCtx, cancel := context.WithTimeout(ctx, max(m.timeout*time.Duration(maxPages), 30*time.Second))
	defer cancel()

	api, err := m.EnsureAPI(callCtx)
	if err != nil {
		return nil, err
	}

	var offsetRate int
	var offsetID int
	var offsetPeer tg.InputPeerClass = &tg.InputPeerEmpty{}

	byChannel := make(map[string]*globalSearchHit)
	seenItem := make(map[string]struct{})

	for page := 0; page < maxPages; page++ {
		if err := callCtx.Err(); err != nil {
			break
		}
		res, sErr := api.MessagesSearchGlobal(callCtx, &tg.MessagesSearchGlobalRequest{
			Q:          q,
			Filter:     &tg.InputMessagesFilterEmpty{},
			OffsetRate: offsetRate,
			OffsetPeer: offsetPeer,
			OffsetID:   offsetID,
			Limit:      perPage,
		})
		if sErr != nil {
			if page > 0 && len(byChannel) > 0 {
				break
			}
			return nil, fmt.Errorf("MTProto 全局搜索失败: %w", sErr)
		}

		msgs, chats, nextRate := extractTGMessagesAndChats(res)
		if len(msgs) == 0 {
			break
		}
		chatMap := make(map[int64]resolvedPeer, len(chats))
		for _, c := range chats {
			if rp, ok := peerFromChatClass(c); ok {
				chatMap[rp.channelID] = rp
			}
		}

		for _, msg := range msgs {
			rp, ck, ok := peerInfoForMessage(msg, chatMap)
			if !ok {
				// Skip private 1-on-1 user chats; only index/search channels and groups.
				continue
			}
			label := rp.username
			if label == "" {
				label = rp.title
			}
			if label == "" {
				label = ck
			}
			parsed := parseMTProtoMessages(label, rp.username, rp.channelID, []*tg.Message{msg})
			if len(parsed) == 0 {
				continue
			}
			bucket, exists := byChannel[ck]
			if !exists {
				bucket = &globalSearchHit{
					channelKey:   ck,
					channelLabel: label,
				}
				byChannel[ck] = bucket
			}
			for _, it := range parsed {
				if _, dup := seenItem[it.ExternalID]; dup {
					continue
				}
				seenItem[it.ExternalID] = struct{}{}
				bucket.items = append(bucket.items, it)
			}
		}

		if len(msgs) < perPage {
			break
		}
		lastMsg := msgs[len(msgs)-1]
		lastPeer, _, ok := peerInfoForMessage(lastMsg, chatMap)
		if !ok || lastPeer.peer == nil {
			break
		}
		if nextRate > 0 {
			offsetRate = nextRate
		} else {
			offsetRate = lastMsg.Date
		}
		offsetID = lastMsg.ID
		offsetPeer = lastPeer.peer
	}

	out := make([]globalSearchHit, 0, len(byChannel))
	for _, h := range byChannel {
		if len(h.items) > 0 {
			out = append(out, *h)
		}
	}
	return out, nil
}

func (m *mtprotoManager) ListJoinedChannels(ctx context.Context) ([]joinedChannelInfo, error) {
	callCtx, cancel := context.WithTimeout(ctx, max(m.timeout, 45*time.Second))
	defer cancel()

	api, err := m.EnsureAPI(callCtx)
	if err != nil {
		return nil, err
	}
	channels, byID, err := fetchJoinedChannels(callCtx, api)
	if err != nil {
		log.Printf("[tg/mtproto] ListJoinedChannels failed: %v", err)
		return nil, err
	}
	m.cacheMu.Lock()
	m.dialogsByID = byID
	m.dialogsLoaded = time.Now()
	m.cacheMu.Unlock()
	return channels, nil
}

func (m *mtprotoManager) resolveTarget(ctx context.Context, api *tg.Client, target channelTarget) (resolvedPeer, error) {
	m.cacheMu.RLock()
	if cached, ok := m.peerCache[target.CanonKey]; ok {
		m.cacheMu.RUnlock()
		return cached, nil
	}
	m.cacheMu.RUnlock()

	var resolved resolvedPeer
	switch target.Kind {
	case channelKindPublic:
		res, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{
			Username: target.Username,
		})
		if err != nil {
			return resolvedPeer{}, fmt.Errorf("解析频道 @%s 失败: %w", target.Username, err)
		}
		p, ok := findPeerFromChats(res.Chats, res.Peer)
		if !ok {
			return resolvedPeer{}, fmt.Errorf("@%s 不是有效的频道或群组", target.Username)
		}
		resolved = p

	case channelKindID:
		m.cacheMu.RLock()
		cached, ok := m.dialogsByID[target.ChannelID]
		fresh := time.Since(m.dialogsLoaded) < 5*time.Minute
		m.cacheMu.RUnlock()
		if ok {
			resolved = cached
		} else if !fresh || !ok {
			_, byID, err := fetchJoinedChannels(ctx, api)
			if err != nil {
				return resolvedPeer{}, fmt.Errorf("拉取已加入对话失败: %w", err)
			}
			m.cacheMu.Lock()
			m.dialogsByID = byID
			m.dialogsLoaded = time.Now()
			m.cacheMu.Unlock()
			found, exists := byID[target.ChannelID]
			if !exists {
				return resolvedPeer{}, fmt.Errorf("未在已加入对话中找到频道 %s，请确认当前账号已加入", target.Display)
			}
			resolved = found
		}

	case channelKindInvite:
		inv, err := api.MessagesCheckChatInvite(ctx, target.Invite)
		if err != nil {
			return resolvedPeer{}, fmt.Errorf("校验邀请链接 %s 失败: %w", target.Display, err)
		}
		switch v := inv.(type) {
		case *tg.ChatInviteAlready:
			p, ok := peerFromChatClass(v.Chat)
			if !ok {
				return resolvedPeer{}, fmt.Errorf("邀请链接 %s 对应的对话不受支持", target.Display)
			}
			resolved = p
		case *tg.ChatInvitePeek:
			p, ok := peerFromChatClass(v.Chat)
			if !ok {
				return resolvedPeer{}, fmt.Errorf("邀请链接 %s 对应的对话不受支持", target.Display)
			}
			resolved = p
		case *tg.ChatInvite:
			if v.RequestNeeded {
				return resolvedPeer{}, fmt.Errorf("邀请链接 %s（%s）需要管理员审批，请先在 Telegram 客户端申请加入", target.Display, v.Title)
			}
			upd, importErr := api.MessagesImportChatInvite(ctx, target.Invite)
			if importErr != nil {
				if tgerr.Is(importErr, "USER_ALREADY_PARTICIPANT") {
					recheck, reErr := api.MessagesCheckChatInvite(ctx, target.Invite)
					if reErr == nil {
						if already, ok := recheck.(*tg.ChatInviteAlready); ok {
							if p, ok := peerFromChatClass(already.Chat); ok {
								resolved = p
								break
							}
						}
					}
				}
				return resolvedPeer{}, fmt.Errorf("加入私密频道 %s 失败: %w", target.Display, importErr)
			}
			var p resolvedPeer
			var ok bool
			if joinOk, isOk := upd.(*tg.MessagesChatInviteJoinResultOk); isOk {
				p, ok = peerFromUpdates(joinOk.Updates)
			}
			if !ok {
				return resolvedPeer{}, fmt.Errorf("已加入 %s，但未能提取频道句柄，请重试或改用数字 ID", v.Title)
			}
			resolved = p
		default:
			return resolvedPeer{}, fmt.Errorf("无法识别邀请链接 %s 的返回类型", target.Display)
		}
	default:
		return resolvedPeer{}, fmt.Errorf("不支持的频道目标: %s", target.Raw)
	}

	m.cacheMu.Lock()
	m.peerCache[target.CanonKey] = resolved
	m.cacheMu.Unlock()
	return resolved, nil
}

func dialogPeerKey(peer tg.PeerClass) string {
	switch p := peer.(type) {
	case *tg.PeerChannel:
		return fmt.Sprintf("ch:%d", p.ChannelID)
	case *tg.PeerChat:
		return fmt.Sprintf("chat:%d", p.ChatID)
	case *tg.PeerUser:
		return fmt.Sprintf("user:%d", p.UserID)
	default:
		return ""
	}
}

func extractMessagePeerDate(mc tg.MessageClass) (peerKey string, msgID int, date int, ok bool) {
	switch msg := mc.(type) {
	case *tg.Message:
		return dialogPeerKey(msg.PeerID), msg.ID, msg.Date, true
	case *tg.MessageService:
		return dialogPeerKey(msg.PeerID), msg.ID, msg.Date, true
	default:
		return "", 0, 0, false
	}
}

func inputPeerForDialog(peer tg.PeerClass, chatMap map[int64]tg.ChatClass, userMap map[int64]*tg.User) (tg.InputPeerClass, bool) {
	switch p := peer.(type) {
	case *tg.PeerChannel:
		if c, ok := chatMap[p.ChannelID].(*tg.Channel); ok {
			return &tg.InputPeerChannel{ChannelID: c.ID, AccessHash: c.AccessHash}, true
		}
	case *tg.PeerChat:
		return &tg.InputPeerChat{ChatID: p.ChatID}, true
	case *tg.PeerUser:
		if u, ok := userMap[p.UserID]; ok {
			return &tg.InputPeerUser{UserID: u.ID, AccessHash: u.AccessHash}, true
		}
	}
	return nil, false
}

func fetchDialogsPageWithFallback(
	ctx context.Context,
	api *tg.Client,
	folderID int,
	offsetDate int,
	offsetID int,
	offsetPeer tg.InputPeerClass,
	limit int,
	allowExcludePinnedFallback bool,
) (tg.MessagesDialogsClass, int, error) {
	if limit <= 0 {
		limit = joinedChannelsDefaultLimit
	}
	call := func(reqLimit int, excludePinned bool) (tg.MessagesDialogsClass, error) {
		req := &tg.MessagesGetDialogsRequest{
			ExcludePinned: excludePinned,
			OffsetDate:    offsetDate,
			OffsetID:      offsetID,
			OffsetPeer:    offsetPeer,
			Limit:         reqLimit,
		}
		req.SetFolderID(folderID)
		return api.MessagesGetDialogs(ctx, req)
	}

	res, err := call(limit, false)
	if err == nil {
		return res, limit, nil
	}
	if !isMTProtoServer5xx(err) || ctx.Err() != nil {
		return nil, limit, err
	}

	if limit > joinedChannelsFallbackLimit {
		log.Printf("[tg/mtproto] MessagesGetDialogs folder=%d limit=%d failed with 5xx (%v), degrading limit to %d", folderID, limit, err, joinedChannelsFallbackLimit)
		if res2, err2 := call(joinedChannelsFallbackLimit, false); err2 == nil {
			return res2, joinedChannelsFallbackLimit, nil
		} else {
			err = err2
			if !isMTProtoServer5xx(err) || ctx.Err() != nil {
				return nil, joinedChannelsFallbackLimit, err
			}
		}
	}

	if allowExcludePinnedFallback {
		log.Printf("[tg/mtproto] MessagesGetDialogs folder=%d still 5xx (%v), retrying with exclude_pinned=true limit=%d", folderID, err, joinedChannelsFallbackLimit)
		if res3, err3 := call(joinedChannelsFallbackLimit, true); err3 == nil {
			return res3, joinedChannelsFallbackLimit, nil
		} else {
			err = err3
		}
	}

	return nil, joinedChannelsFallbackLimit, err
}

func fetchJoinedChannels(ctx context.Context, api *tg.Client) ([]joinedChannelInfo, map[int64]resolvedPeer, error) {
	byID := make(map[int64]resolvedPeer)
	seen := make(map[int64]struct{})
	out := make([]joinedChannelInfo, 0, 32)

	// Query both main dialog list (folder 0) and archived dialogs (folder 1).
	folders := []int{0, 1}
	for _, folderID := range folders {
		var offsetDate int
		var offsetID int
		var offsetPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
		var prevCursorKey string
		pageLimit := joinedChannelsDefaultLimit
		fetchedInFolder := 0

		for page := 0; page < joinedChannelsMaxPages; page++ {
			res, usedLimit, err := fetchDialogsPageWithFallback(
				ctx,
				api,
				folderID,
				offsetDate,
				offsetID,
				offsetPeer,
				pageLimit,
				page == 0,
			)
			if err != nil {
				if folderID > 0 || len(out) > 0 {
					log.Printf("[tg/mtproto] fetchJoinedChannels partial stop at folder=%d page=%d (collected=%d): %v", folderID, page, len(out), err)
					break
				}
				return nil, nil, err
			}
			if usedLimit < pageLimit {
				pageLimit = usedLimit
			}

			var dialogs []tg.DialogClass
			var chats []tg.ChatClass
			var users []tg.UserClass
			var messages []tg.MessageClass
			var isFullDialogs bool
			var totalCount int
			switch v := res.(type) {
			case *tg.MessagesDialogs:
				dialogs, chats, users, messages = v.Dialogs, v.Chats, v.Users, v.Messages
				isFullDialogs = true
			case *tg.MessagesDialogsSlice:
				dialogs, chats, users, messages = v.Dialogs, v.Chats, v.Users, v.Messages
				totalCount = v.Count
			default:
				dialogs = nil
			}
			if len(dialogs) == 0 {
				break
			}
			fetchedInFolder += len(dialogs)

			chatMap := make(map[int64]tg.ChatClass, len(chats))
			for _, c := range chats {
				switch ch := c.(type) {
				case *tg.Channel:
					chatMap[ch.ID] = ch
				case *tg.Chat:
					chatMap[ch.ID] = ch
				}
			}
			userMap := make(map[int64]*tg.User, len(users))
			for _, u := range users {
				if usr, ok := u.(*tg.User); ok {
					userMap[usr.ID] = usr
				}
			}

			// Key message timestamps by (peer, msgID) so colliding channel message IDs never overwrite each other.
			msgDateByPeer := make(map[string]int, len(messages))
			msgDateByID := make(map[int]int, len(messages))
			for _, mc := range messages {
				pk, mid, dt, ok := extractMessagePeerDate(mc)
				if !ok || dt <= 0 {
					continue
				}
				if pk != "" {
					msgDateByPeer[pk+":"+strconv.Itoa(mid)] = dt
				}
				if _, exists := msgDateByID[mid]; !exists {
					msgDateByID[mid] = dt
				}
			}

			for _, dc := range dialogs {
				d, ok := dc.(*tg.Dialog)
				if !ok {
					continue
				}
				switch peer := d.Peer.(type) {
				case *tg.PeerChannel:
					c, exists := chatMap[peer.ChannelID]
					if !exists {
						continue
					}
					ch, ok := c.(*tg.Channel)
					if !ok || ch.Left {
						continue
					}
					if _, dup := seen[ch.ID]; dup {
						continue
					}
					seen[ch.ID] = struct{}{}
					rp := resolvedPeer{
						peer:       &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash},
						channelID:  ch.ID,
						accessHash: ch.AccessHash,
						pts:        d.Pts,
						username:   ch.Username,
						title:      ch.Title,
					}
					byID[ch.ID] = rp
					idStr := fmt.Sprintf("-100%d", ch.ID)
					target := idStr
					if ch.Username != "" {
						target = ch.Username
					}
					out = append(out, joinedChannelInfo{
						ID:        idStr,
						Title:     ch.Title,
						Username:  ch.Username,
						Target:    target,
						Private:   ch.Username == "",
						Broadcast: ch.Broadcast,
					})
				case *tg.PeerChat:
					c, exists := chatMap[peer.ChatID]
					if !exists {
						continue
					}
					cg, ok := c.(*tg.Chat)
					if !ok || cg.Left || cg.Deactivated {
						continue
					}
					if _, dup := seen[cg.ID]; dup {
						continue
					}
					seen[cg.ID] = struct{}{}
					rp := resolvedPeer{
						peer:      &tg.InputPeerChat{ChatID: cg.ID},
						channelID: cg.ID,
						title:     cg.Title,
					}
					byID[cg.ID] = rp
					idStr := fmt.Sprintf("-%d", cg.ID)
					out = append(out, joinedChannelInfo{
						ID:        idStr,
						Title:     cg.Title,
						Target:    idStr,
						Private:   true,
						Broadcast: false,
					})
				}
			}

			if isFullDialogs || len(dialogs) < usedLimit || (totalCount > 0 && fetchedInFolder >= totalCount) {
				break
			}

			// Walk backwards to find the last non-pinned dialog with a valid pagination cursor.
			var nextPeer tg.InputPeerClass
			var nextPeerKey string
			var nextID int
			var nextDate int
			for idx := len(dialogs) - 1; idx >= 0; idx-- {
				d, ok := dialogs[idx].(*tg.Dialog)
				if !ok || d.Pinned {
					continue
				}
				ip, ok := inputPeerForDialog(d.Peer, chatMap, userMap)
				if !ok {
					continue
				}
				pk := dialogPeerKey(d.Peer)
				dt := msgDateByPeer[pk+":"+strconv.Itoa(d.TopMessage)]
				if dt == 0 {
					dt = msgDateByID[d.TopMessage]
				}
				if dt <= 0 {
					continue
				}
				nextPeer = ip
				nextPeerKey = pk
				nextID = d.TopMessage
				nextDate = dt
				break
			}
			if nextPeer == nil || nextDate <= 0 {
				break
			}
			cursorKey := fmt.Sprintf("%s:%d:%d", nextPeerKey, nextID, nextDate)
			if cursorKey == prevCursorKey {
				break
			}
			prevCursorKey = cursorKey
			offsetPeer = nextPeer
			offsetID = nextID
			offsetDate = nextDate
		}
	}
	return out, byID, nil
}

func findPeerFromChats(chats []tg.ChatClass, targetPeer tg.PeerClass) (resolvedPeer, bool) {
	var wantChannelID, wantChatID int64
	switch p := targetPeer.(type) {
	case *tg.PeerChannel:
		wantChannelID = p.ChannelID
	case *tg.PeerChat:
		wantChatID = p.ChatID
	}
	for _, c := range chats {
		switch ch := c.(type) {
		case *tg.Channel:
			if wantChannelID == 0 || ch.ID == wantChannelID {
				return resolvedPeer{
					peer:       &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash},
					channelID:  ch.ID,
					accessHash: ch.AccessHash,
					username:   ch.Username,
					title:      ch.Title,
				}, true
			}
		case *tg.Chat:
			if wantChatID == 0 || ch.ID == wantChatID {
				return resolvedPeer{
					peer:      &tg.InputPeerChat{ChatID: ch.ID},
					channelID: ch.ID,
					title:     ch.Title,
				}, true
			}
		}
	}
	return resolvedPeer{}, false
}

func peerFromChatClass(c tg.ChatClass) (resolvedPeer, bool) {
	switch ch := c.(type) {
	case *tg.Channel:
		return resolvedPeer{
			peer:       &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash},
			channelID:  ch.ID,
			accessHash: ch.AccessHash,
			username:   ch.Username,
			title:      ch.Title,
		}, true
	case *tg.Chat:
		return resolvedPeer{
			peer:      &tg.InputPeerChat{ChatID: ch.ID},
			channelID: ch.ID,
			title:     ch.Title,
		}, true
	default:
		return resolvedPeer{}, false
	}
}

func peerFromUpdates(upd tg.UpdatesClass) (resolvedPeer, bool) {
	switch u := upd.(type) {
	case *tg.Updates:
		return findPeerFromChats(u.Chats, nil)
	case *tg.UpdatesCombined:
		return findPeerFromChats(u.Chats, nil)
	default:
		return resolvedPeer{}, false
	}
}

func extractTGMessages(mc tg.MessagesMessagesClass) []*tg.Message {
	msgs, _, _ := extractTGMessagesAndChats(mc)
	return msgs
}

func extractTGMessagesAndChats(mc tg.MessagesMessagesClass) ([]*tg.Message, []tg.ChatClass, int) {
	var raw []tg.MessageClass
	var chats []tg.ChatClass
	var nextRate int
	switch v := mc.(type) {
	case *tg.MessagesMessages:
		raw = v.Messages
		chats = v.Chats
	case *tg.MessagesMessagesSlice:
		raw = v.Messages
		chats = v.Chats
		nextRate = v.NextRate
	case *tg.MessagesChannelMessages:
		raw = v.Messages
		chats = v.Chats
	default:
		return nil, nil, 0
	}
	out := make([]*tg.Message, 0, len(raw))
	for _, item := range raw {
		if msg, ok := item.(*tg.Message); ok {
			out = append(out, msg)
		}
	}
	return out, chats, nextRate
}

func minMaxTGMsgID(msgs []*tg.Message) (minID, maxID int) {
	for _, msg := range msgs {
		if msg == nil || msg.ID <= 0 {
			continue
		}
		if minID == 0 || msg.ID < minID {
			minID = msg.ID
		}
		if msg.ID > maxID {
			maxID = msg.ID
		}
	}
	return minID, maxID
}

func peerInfoForMessage(msg *tg.Message, chatMap map[int64]resolvedPeer) (resolvedPeer, string, bool) {
	if msg == nil || msg.PeerID == nil {
		return resolvedPeer{}, "", false
	}
	switch p := msg.PeerID.(type) {
	case *tg.PeerChannel:
		rp, ok := chatMap[p.ChannelID]
		if !ok {
			return resolvedPeer{channelID: p.ChannelID}, fmt.Sprintf("id:%d", p.ChannelID), true
		}
		if rp.username != "" {
			return rp, "public:" + strings.ToLower(rp.username), true
		}
		return rp, fmt.Sprintf("id:%d", p.ChannelID), true
	case *tg.PeerChat:
		rp, ok := chatMap[p.ChatID]
		if !ok {
			return resolvedPeer{channelID: p.ChatID}, fmt.Sprintf("id:%d", p.ChatID), true
		}
		return rp, fmt.Sprintf("id:%d", p.ChatID), true
	default:
		return resolvedPeer{}, "", false
	}
}

func parseMTProtoMessages(channelLabel, username string, channelID int64, msgs []*tg.Message) []vfsplugin.SourceItem {
	var out []vfsplugin.SourceItem
	for _, msg := range msgs {
		if msg == nil {
			continue
		}
		plainText := strings.TrimSpace(msg.Message)
		urlSet := make(map[string]struct{})
		var rawURLs []string
		addURL := func(u string) {
			u = strings.TrimSpace(u)
			u = strings.TrimRight(u, ".,;)>]】）")
			if u == "" {
				return
			}
			if _, dup := urlSet[u]; dup {
				return
			}
			urlSet[u] = struct{}{}
			rawURLs = append(rawURLs, u)
		}

		// 1. Text URL entities (e.g. [夸克网盘](https://pan.quark.cn/s/...))
		for _, ent := range msg.Entities {
			if tu, ok := ent.(*tg.MessageEntityTextURL); ok && tu.URL != "" {
				addURL(tu.URL)
			}
		}
		// 2. Inline keyboard button URLs (common in private pan channels)
		if rm, ok := msg.ReplyMarkup.(*tg.ReplyInlineMarkup); ok {
			for _, row := range rm.Rows {
				for _, btn := range row.Buttons {
					if uBtn, ok := btn.Type.(*tg.InlineButtonTypeURL); ok && uBtn.URL != "" {
						addURL(uBtn.URL)
					}
				}
			}
		}
		// 3. WebPage preview URL if attached
		if wpMedia, ok := msg.Media.(*tg.MessageMediaWebPage); ok {
			if wp, ok := wpMedia.Webpage.(*tg.WebPage); ok && wp.URL != "" {
				addURL(wp.URL)
			}
		}
		// 4. Plain text URLs / magnets / ed2k
		for _, u := range plainURLRE.FindAllString(plainText, -1) {
			addURL(u)
		}
		if len(rawURLs) == 0 {
			continue
		}

		title, subtitle := extractTitleAndSubtitle(plainText)
		if title == "" {
			continue
		}
		imdbID := firstSubmatch(imdbRE, plainText)
		doubanID := firstSubmatch(doubanRE, plainText)
		tmdbID, _ := strconv.Atoi(firstSubmatch(tmdbRE, plainText))

		postID := fmt.Sprintf("%s/%d", channelLabel, msg.ID)
		detailURL := ""
		if username != "" && msg.ID > 0 {
			detailURL = fmt.Sprintf("https://t.me/%s/%d", username, msg.ID)
		} else if channelID > 0 && msg.ID > 0 {
			detailURL = fmt.Sprintf("https://t.me/c/%d/%d", channelID, msg.ID)
		}

		for _, u := range rawURLs {
			provider, kind := classifyLink(u)
			if provider == "" {
				continue
			}
			code := extractReceiveCode(u, plainText)
			extID := hashKey(channelLabel, postID, provider, u)
			item := vfsplugin.SourceItem{
				ExternalID:  extID,
				SourceKind:  kind,
				Provider:    provider,
				Title:       title,
				Subtitle:    appendChannelSubtitle(subtitle, channelLabel),
				DetailURL:   detailURL,
				DownloadURL: u,
				ReceiveCode: code,
				IMDbID:      imdbID,
				DoubanID:    doubanID,
				TMDBID:      tmdbID,
				PublishedAt: int64(msg.Date),
			}
			if strings.HasPrefix(strings.ToLower(u), "ed2k://") {
				item.ED2K = u
			}
			if hash := vfsplugin.ExtractMagnetInfoHash(u); hash != "" {
				item.InfoHash = hash
			}
			out = append(out, item)
		}
	}
	return out
}
