package hexpool

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"golang.org/x/net/websocket"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/filemanager"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/httpx"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
	"github.com/Qoo-330ml/Hexgate/pkg/hexpoolproto"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const ua115Disk = "Mozilla/5.0 115disk/30.5.1"

// RapidDriver abstracts the cloud storage capabilities needed by HexPool without importing any concrete drive SDK.
type RapidDriver interface {
	filemanager.RapidTransferDriver
	MakeDir(ctx context.Context, parentID, dirName string) (*vfs.File, error)
	ExecuteAction(ctx context.Context, actionID string, params map[string]any) (*vfsplugin.ActionResponse, error)
}

// DriverProvider resolves a configured cloud storage name/ID to a RapidDriver instance.
type DriverProvider func(driverName string) (RapidDriver, string, error)

// ReceivePipelineHook is optionally called after a HexPool file lands in cloud storage when auto_pipeline is enabled.
type ReceivePipelineHook func(ctx context.Context, driverName, remoteDir, fileName string, item ReceiveItemRequest)

type ManagerOptions struct {
	Store          *database.Store
	ConfigLoader   func() *gcfg.Config
	DriverProvider DriverProvider
	CDNHTTPClient  *http.Client
	GWHTTPClient   *http.Client
	PipelineHook   ReceivePipelineHook
	Logger         *zap.SugaredLogger
	BatchPace      time.Duration
}

type Manager struct {
	store          *database.Store
	configLoader   func() *gcfg.Config
	driverProvider DriverProvider
	cdnClient      *http.Client
	gwHTTPClient   *http.Client
	pipelineHook   ReceivePipelineHook
	logger         *zap.SugaredLogger
	batchPace      time.Duration

	limiter   *AssistLimiter
	urlCache  *DownloadURLCache
	recvCache *receiveDirCache

	urlFlightMu sync.Mutex
	urlFlights  map[string]*downloadURLFlight

	wsMu             sync.Mutex
	wsCancel         context.CancelFunc
	wsConnected      atomic.Bool
	wsLastError      string
	wsLastPingAt     time.Time
	wsConnectedAt    time.Time
	autoSyncCancel   context.CancelFunc
	lastScopeKey     string
	scopeInitialized bool

	syncMu                sync.Mutex
	syncInProgress        atomic.Bool
	syncStatMu            sync.RWMutex
	lastSyncAt            time.Time
	lastSyncError         string
	lastSyncSummary       *PublishSyncSummary
	dirSync               map[string]*hexpoolDirSyncState
	fullReconcileInterval time.Duration

	tasksMu sync.RWMutex
	tasks   map[string]*ReceiveTaskStatus
}

func NewManager(opts ManagerOptions) *Manager {
	var fullCfg *gcfg.Config
	cfg := gcfg.HexPoolConfig{}
	if opts.ConfigLoader != nil {
		if full := opts.ConfigLoader(); full != nil {
			fullCfg = full
			cfg = full.HexPool
		}
	}
	cdnCli := opts.CDNHTTPClient
	if cdnCli == nil {
		cdnCli = httpx.Default()
	}
	pace := opts.BatchPace
	if pace <= 0 {
		pace = 1500 * time.Millisecond
	}
	return &Manager{
		store:          opts.Store,
		configLoader:   opts.ConfigLoader,
		driverProvider: opts.DriverProvider,
		cdnClient:      cdnCli,
		gwHTTPClient:   opts.GWHTTPClient,
		pipelineHook:   opts.PipelineHook,
		logger:         opts.Logger,
		batchPace:      pace,
		limiter: NewAssistLimiter(
			cfg.EffectiveAssistMaxQPS(),
			cfg.EffectiveAssistMaxPerHour(),
			cfg.EffectiveAssistMaxPerDay(),
			cfg.EffectiveAssistMaxConcurrency(),
		),
		urlCache:         NewDownloadURLCache(120 * time.Second),
		recvCache:        newReceiveDirCache(60 * time.Second),
		urlFlights:       make(map[string]*downloadURLFlight),
		tasks:            make(map[string]*ReceiveTaskStatus),
		lastScopeKey:     ShareScopesKey(fullCfg),
		scopeInitialized: fullCfg != nil,
	}
}

func (m *Manager) currentFullConfig() *gcfg.Config {
	if m.configLoader == nil {
		return nil
	}
	return m.configLoader()
}

func (m *Manager) currentConfig() gcfg.HexPoolConfig {
	if full := m.currentFullConfig(); full != nil {
		return full.HexPool
	}
	return gcfg.HexPoolConfig{}
}

func (m *Manager) GatewayClient() *GatewayClient {
	cfg := m.currentConfig()
	return NewGatewayClient(cfg.PoolURL, cfg.NodeToken, m.gwHTTPClient)
}

func (m *Manager) Start() {
	m.Reload()
}

func (m *Manager) Stop() {
	m.wsMu.Lock()
	if m.wsCancel != nil {
		m.wsCancel()
		m.wsCancel = nil
	}
	if m.autoSyncCancel != nil {
		m.autoSyncCancel()
		m.autoSyncCancel = nil
	}
	m.wsConnected.Store(false)
	m.wsMu.Unlock()
}

func (m *Manager) Reload() {
	fullCfg := m.currentFullConfig()
	cfg := gcfg.HexPoolConfig{}
	if fullCfg != nil {
		cfg = fullCfg.HexPool
	}
	m.limiter.Reconfigure(
		cfg.EffectiveAssistMaxQPS(),
		cfg.EffectiveAssistMaxPerHour(),
		cfg.EffectiveAssistMaxPerDay(),
		cfg.EffectiveAssistMaxConcurrency(),
	)

	newScopeKey := ShareScopesKey(fullCfg)
	m.wsMu.Lock()
	scopeChanged := m.scopeInitialized && newScopeKey != m.lastScopeKey
	m.lastScopeKey = newScopeKey
	m.scopeInitialized = true
	if m.wsCancel != nil {
		m.wsCancel()
		m.wsCancel = nil
	}
	if m.autoSyncCancel != nil {
		m.autoSyncCancel()
		m.autoSyncCancel = nil
	}
	m.wsConnected.Store(false)
	m.wsLastError = ""
	if !cfg.Enabled || strings.TrimSpace(cfg.PoolURL) == "" || strings.TrimSpace(cfg.NodeToken) == "" {
		m.wsMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.wsCancel = cancel

	var syncCtx context.Context
	intervalMin := cfg.EffectiveAutoSyncIntervalMin()
	if intervalMin > 0 {
		var syncCancel context.CancelFunc
		syncCtx, syncCancel = context.WithCancel(context.Background())
		m.autoSyncCancel = syncCancel
	}
	m.wsMu.Unlock()

	go m.runWSLoop(ctx, strings.TrimSpace(cfg.PoolURL), strings.TrimSpace(cfg.NodeToken))
	if syncCtx != nil {
		go m.runAutoSyncLoop(syncCtx, time.Duration(intervalMin)*time.Minute)
	}
	if scopeChanged {
		m.TriggerAsyncSync()
	}
}

func (m *Manager) runAutoSyncLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !m.syncInProgress.Load() {
				syncCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
				summary, err := m.SyncPublishedIncremental(syncCtx)
				cancel()
				if m.logger != nil {
					if err != nil {
						m.logger.Warnf("[HexPool] 定时目录对账同步失败: %v", err)
					} else if summary != nil {
						modeTag := "全量"
						if summary.Incremental {
							modeTag = "增量"
						}
						m.logger.Infof("[HexPool] 定时目录对账同步完成(%s): 扫描=%d 下架失效=%d 上报网关=%d 网关移除=%d",
							modeTag, summary.Scanned, summary.Pruned, summary.Upserted, summary.RemovedFromGateway)
					}
				}
			}
		}
	}
}

type StatusSnapshot struct {
	Enabled             bool                `json:"enabled"`
	PoolURL             string              `json:"pool_url"`
	NodeID              string              `json:"node_id"`
	NodeName            string              `json:"node_name"`
	ApprovalStatus      string              `json:"approval_status"`
	WSConnected         bool                `json:"ws_connected"`
	WSLastError         string              `json:"ws_last_error,omitempty"`
	WSConnectedAt       *time.Time          `json:"ws_connected_at,omitempty"`
	PublishedCount      int64               `json:"published_count"`
	PoolTotalResources  *int64              `json:"pool_total_resources,omitempty"`
	PoolOnlineResources *int64              `json:"pool_online_resources,omitempty"`
	TodayAssists        int64               `json:"today_assists"`
	AssistEnabled       bool                `json:"assist_enabled"`
	AssistQuota         AssistQuotaSnapshot `json:"assist_quota"`
	AutoSyncIntervalMin int                 `json:"auto_sync_interval_min"`
	ShareScopes         []ShareScope        `json:"share_scopes"`
	SyncRunning         bool                `json:"sync_running"`
	LastSyncAt          *time.Time          `json:"last_sync_at,omitempty"`
	LastSyncError       string              `json:"last_sync_error,omitempty"`
	LastSyncSummary     *PublishSyncSummary `json:"last_sync_summary,omitempty"`
}

func (m *Manager) Status() StatusSnapshot {
	cfg := m.currentConfig()
	m.wsMu.Lock()
	lastErr := m.wsLastError
	var connAt *time.Time
	if !m.wsConnectedAt.IsZero() && m.wsConnected.Load() {
		t := m.wsConnectedAt
		connAt = &t
	}
	m.wsMu.Unlock()

	m.syncStatMu.RLock()
	var lastSyncAt *time.Time
	if !m.lastSyncAt.IsZero() {
		t := m.lastSyncAt
		lastSyncAt = &t
	}
	lastSyncErr := m.lastSyncError
	var lastSyncSummary *PublishSyncSummary
	if m.lastSyncSummary != nil {
		cp := *m.lastSyncSummary
		lastSyncSummary = &cp
	}
	m.syncStatMu.RUnlock()

	var pubCount, todayAssists int64
	if m.store != nil && m.store.DB != nil && m.store.HexPool != nil {
		pubCount = m.store.HexPool.CountEnabledPublished(m.store.DB)
		now := time.Now()
		dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		todayAssists = m.store.HexPool.CountAssistsSince(m.store.DB, dayStart)
	}
	fullCfg := m.currentFullConfig()
	scopes := ResolveStrmShareScopes(fullCfg)
	if scopes == nil {
		scopes = []ShareScope{}
	}
	return StatusSnapshot{
		Enabled:             cfg.Enabled,
		PoolURL:             cfg.PoolURL,
		NodeID:              cfg.NodeID,
		NodeName:            cfg.NodeName,
		ApprovalStatus:      cfg.ApprovalStatus,
		WSConnected:         m.wsConnected.Load(),
		WSLastError:         lastErr,
		WSConnectedAt:       connAt,
		PublishedCount:      pubCount,
		TodayAssists:        todayAssists,
		AssistEnabled:       cfg.AssistEnabled,
		AssistQuota:         m.limiter.Snapshot(),
		AutoSyncIntervalMin: cfg.EffectiveAutoSyncIntervalMin(),
		ShareScopes:         scopes,
		SyncRunning:         m.syncInProgress.Load(),
		LastSyncAt:          lastSyncAt,
		LastSyncError:       lastSyncErr,
		LastSyncSummary:     lastSyncSummary,
	}
}

// FetchPoolResourceCounts queries the gateway with a short timeout to get total and online resource counts.
// Failures degrade gracefully to nil without blocking status responses.
func (m *Manager) FetchPoolResourceCounts(ctx context.Context) (*int64, *int64) {
	cfg := m.currentConfig()
	if !cfg.Enabled || strings.TrimSpace(cfg.PoolURL) == "" || strings.TrimSpace(cfg.NodeToken) == "" {
		return nil, nil
	}
	gw := m.GatewayClient()
	reqCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	var total, online *int64
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if resp, err := gw.BrowseResources(reqCtx, BrowseQuery{Page: 1, PageSize: 1}); err == nil && resp != nil {
			v := resp.Total
			total = &v
		}
	}()
	go func() {
		defer wg.Done()
		if resp, err := gw.BrowseResources(reqCtx, BrowseQuery{OnlineOnly: true, Page: 1, PageSize: 1}); err == nil && resp != nil {
			v := resp.Total
			online = &v
		}
	}()
	wg.Wait()
	return total, online
}

// ---- WebSocket Reverse Tunnel Loop ----

func (m *Manager) runWSLoop(ctx context.Context, poolURL, nodeToken string) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := m.connectAndServeWS(ctx, poolURL, nodeToken)
		if ctx.Err() != nil {
			return
		}
		m.wsConnected.Store(false)
		if err != nil {
			m.wsMu.Lock()
			m.wsLastError = err.Error()
			m.wsMu.Unlock()
			if m.logger != nil {
				m.logger.Warnf("[HexPool] WS 连接中断，%v 后重连: %v", backoff, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

func buildWSURL(poolURL string) (string, string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(poolURL), "/")
	if strings.HasPrefix(trimmed, "https://") {
		return "wss://" + strings.TrimPrefix(trimmed, "https://") + "/hexpool/v1/ws", trimmed, nil
	}
	if strings.HasPrefix(trimmed, "http://") {
		return "ws://" + strings.TrimPrefix(trimmed, "http://") + "/hexpool/v1/ws", trimmed, nil
	}
	return "", "", fmt.Errorf("invalid pool_url scheme: %s", poolURL)
}

func (m *Manager) connectAndServeWS(ctx context.Context, poolURL, nodeToken string) error {
	wsURL, origin, err := buildWSURL(poolURL)
	if err != nil {
		return err
	}
	wsCfg, err := websocket.NewConfig(wsURL, origin)
	if err != nil {
		return err
	}
	wsCfg.Header.Set("Authorization", "Bearer "+nodeToken)
	conn, err := websocket.DialConfig(wsCfg)
	if err != nil {
		return err
	}
	defer conn.Close()

	m.wsMu.Lock()
	m.wsLastError = ""
	m.wsConnectedAt = time.Now().UTC()
	m.wsMu.Unlock()
	m.wsConnected.Store(true)

	var writeMu sync.Mutex
	sendJSON := func(msg hexpoolproto.WSMessage) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
		return websocket.JSON.Send(conn, msg)
	}

	// Close conn on context cancellation
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	// 25s heartbeat ping loop
	go func() {
		ticker := time.NewTicker(hexpoolproto.DefaultWSPingSec * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-ticker.C:
				if err := sendJSON(hexpoolproto.WSMessage{
					Type: hexpoolproto.WSTypePing,
					TS:   time.Now().Unix(),
				}); err != nil {
					_ = conn.Close()
					return
				}
			}
		}
	}()

	const wsClientReadIdleTimeout = 90 * time.Second
	for {
		_ = conn.SetReadDeadline(time.Now().Add(wsClientReadIdleTimeout))
		var msg hexpoolproto.WSMessage
		if err := websocket.JSON.Receive(conn, &msg); err != nil {
			return err
		}
		switch msg.Type {
		case hexpoolproto.WSTypePing:
			_ = sendJSON(hexpoolproto.WSMessage{Type: hexpoolproto.WSTypePong, TS: time.Now().Unix()})
		case hexpoolproto.WSTypePong:
			m.wsMu.Lock()
			m.wsLastPingAt = time.Now().UTC()
			m.wsMu.Unlock()
		case hexpoolproto.WSTypeChallengeReq:
			req := hexpoolproto.ChallengeRequest{
				RequestID:    msg.RequestID,
				SHA1:         msg.SHA1,
				SignCheck:    msg.SignCheck,
				DeadlineUnix: msg.DeadlineUnix,
			}
			go func() {
				resp := m.HandleChallenge(ctx, req)
				_ = sendJSON(hexpoolproto.WSMessage{
					Type:      hexpoolproto.WSTypeChallengeResp,
					RequestID: req.RequestID,
					OK:        resp.OK,
					SignVal:   resp.SignVal,
					ErrorCode: resp.ErrorCode,
					ErrorMsg:  resp.ErrorMsg,
				})
			}()
		}
	}
}

// ---- Source Node Challenge Executor (Core Security Boundary) ----

// HandleChallenge verifies local allowlist, range bounds, deadline, and rate limits,
// then computes the 40-char uppercase Range SHA1 locally using BackgroundPriority.
// It NEVER returns Cookie, PickCode, CDN URL, headers, or raw file bytes.
func (m *Manager) HandleChallenge(ctx context.Context, req hexpoolproto.ChallengeRequest) hexpoolproto.ChallengeResponse {
	startTime := time.Now()
	cfg := m.currentConfig()
	resp := hexpoolproto.ChallengeResponse{RequestID: req.RequestID}

	record := func(status, sha, fileName, errMsg string) {
		if m.store != nil && m.store.DB != nil && m.store.HexPool != nil {
			_ = m.store.HexPool.RecordLog(m.store.DB, &database.HexPoolTransferLog{
				Direction:    "assist",
				SHA1:         sha,
				FileName:     fileName,
				Status:       status,
				FallbackUsed: "rapid",
				LatencyMs:    time.Since(startTime).Milliseconds(),
				ErrorMessage: errMsg,
			})
		}
	}

	if !cfg.Enabled || !cfg.AssistEnabled {
		resp.ErrorCode = hexpoolproto.ErrCodeAssistDisabled
		resp.ErrorMsg = "node assist is disabled"
		return resp
	}

	if req.DeadlineUnix > 0 && time.Now().Unix() > req.DeadlineUnix {
		resp.ErrorCode = hexpoolproto.ErrCodeDeadlineExceeded
		resp.ErrorMsg = "challenge deadline already exceeded"
		return resp
	}

	sha1Norm, err := hexpoolproto.ValidateSHA1(req.SHA1)
	if err != nil {
		resp.ErrorCode = hexpoolproto.ErrCodeInvalidRange
		resp.ErrorMsg = err.Error()
		return resp
	}
	if _, _, err := hexpoolproto.ValidateSignCheck(req.SignCheck, 0); err != nil {
		resp.ErrorCode = hexpoolproto.ErrCodeInvalidRange
		resp.ErrorMsg = err.Error()
		return resp
	}

	// Invariant #3: Local explicit allowlist lookup (NEVER compute range for unshared files).
	if m.store == nil || m.store.DB == nil || m.store.HexPool == nil {
		resp.ErrorCode = hexpoolproto.ErrCodeInternal
		resp.ErrorMsg = "store unavailable"
		return resp
	}
	published, err := m.store.HexPool.FindEnabledBySHA1(m.store.DB, sha1Norm)
	if err != nil || published == nil || strings.TrimSpace(published.PickCode) == "" {
		resp.ErrorCode = hexpoolproto.ErrCodeNotShared
		resp.ErrorMsg = "file is not in local shared allowlist"
		record("failed", sha1Norm, "", resp.ErrorMsg)
		return resp
	}

	// Invariant #4: Range bounds + file_size upper bound check.
	start, end, err := hexpoolproto.ValidateSignCheck(req.SignCheck, published.FileSize)
	if err != nil {
		resp.ErrorCode = hexpoolproto.ErrCodeInvalidRange
		resp.ErrorMsg = err.Error()
		record("failed", sha1Norm, published.FileName, resp.ErrorMsg)
		return resp
	}

	// Invariant #5: Independent QPS / hourly / daily / concurrency rate limiter.
	release, ok, reason := m.limiter.Acquire()
	if !ok {
		resp.ErrorCode = hexpoolproto.ErrCodeRateLimited
		resp.ErrorMsg = reason
		record("failed", sha1Norm, published.FileName, reason)
		return resp
	}
	defer release()

	if m.driverProvider == nil {
		resp.ErrorCode = hexpoolproto.ErrCodeInternal
		resp.ErrorMsg = "driver provider unavailable"
		record("failed", sha1Norm, published.FileName, resp.ErrorMsg)
		return resp
	}
	driverName := strings.TrimSpace(published.DriverName)
	drv, resolvedName, err := m.driverProvider(driverName)
	if err != nil || drv == nil {
		resp.ErrorCode = hexpoolproto.ErrCodeInternal
		resp.ErrorMsg = fmt.Sprintf("acquire driver failed: %v", err)
		record("failed", sha1Norm, published.FileName, resp.ErrorMsg)
		return resp
	}

	signVal, err := m.computeRangeSHA1WithCache(ctx, resolvedName, drv, published.PickCode, start, end)
	if err != nil {
		if isSourceFileMissingError(err) {
			// Auto-disable stale local allowlist entry and notify gateway to prune holder immediately.
			_, _ = m.store.HexPool.SetPublishedEnabled(m.store.DB, published.ID, false)
			resp.ErrorCode = hexpoolproto.ErrCodeHolderFileMissing
			resp.ErrorMsg = "source file no longer exists in cloud storage"
		} else {
			resp.ErrorCode = hexpoolproto.ErrCodeInternal
			resp.ErrorMsg = err.Error()
		}
		record("failed", sha1Norm, published.FileName, resp.ErrorMsg)
		return resp
	}

	resp.OK = true
	resp.SignVal = signVal
	record("success", sha1Norm, published.FileName, "")
	return resp
}

func isSourceFileMissingError(err error) bool {
	if err == nil {
		return false
	}
	var pe *vfsplugin.PluginError
	if errors.As(err, &pe) && pe != nil && pe.Code == vfsplugin.ErrCodeNotFound {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") ||
		strings.Contains(msg, "不存在") ||
		strings.Contains(msg, "deleted") ||
		strings.Contains(msg, "990002") ||
		strings.Contains(msg, "status 404")
}

type downloadURLFlight struct {
	done chan struct{}
	info *vfs.DownloadInfo
	err  error
}

func (m *Manager) resolveDownloadInfoShared(ctx context.Context, driverName string, drv RapidDriver, pickCode string) (*vfs.DownloadInfo, error) {
	if info, ok := m.urlCache.Get(driverName, pickCode, ua115Disk); ok {
		return info, nil
	}

	flightKey := driverName + "\x00" + pickCode + "\x00" + ua115Disk
	m.urlFlightMu.Lock()
	if m.urlFlights == nil {
		m.urlFlights = make(map[string]*downloadURLFlight)
	}
	if existing, ok := m.urlFlights[flightKey]; ok {
		m.urlFlightMu.Unlock()
		select {
		case <-existing.done:
			return existing.info, existing.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	flight := &downloadURLFlight{done: make(chan struct{})}
	m.urlFlights[flightKey] = flight
	m.urlFlightMu.Unlock()

	// Always mark assist link resolution as low-priority background work.
	info, err := drv.DownloadInfoWithUA(vfs.WithBackgroundPriority(ctx), pickCode, ua115Disk)
	if err == nil && (info == nil || strings.TrimSpace(info.URL) == "") {
		err = fmt.Errorf("empty download url")
	}
	if err == nil && info != nil {
		m.urlCache.Set(driverName, pickCode, ua115Disk, info)
	}

	flight.info = info
	flight.err = err
	close(flight.done)

	m.urlFlightMu.Lock()
	delete(m.urlFlights, flightKey)
	m.urlFlightMu.Unlock()

	return info, err
}

func (m *Manager) computeRangeSHA1WithCache(ctx context.Context, driverName string, drv RapidDriver, pickCode string, start, end int64) (string, error) {
	if info, ok := m.urlCache.Get(driverName, pickCode, ua115Disk); ok {
		if signVal, err := fetchRangeSHA1FromInfo(ctx, info, start, end, m.cdnClient); err == nil {
			return signVal, nil
		}
		m.urlCache.Delete(driverName, pickCode, ua115Disk)
	}

	info, err := m.resolveDownloadInfoShared(ctx, driverName, drv, pickCode)
	if err != nil {
		return "", err
	}
	signVal, err := fetchRangeSHA1FromInfo(ctx, info, start, end, m.cdnClient)
	if err != nil {
		m.urlCache.Delete(driverName, pickCode, ua115Disk)
		return "", err
	}
	return signVal, nil
}

func fetchRangeSHA1FromInfo(ctx context.Context, info *vfs.DownloadInfo, start, end int64, client *http.Client) (string, error) {
	if client == nil {
		client = httpx.Default()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL, nil)
	if err != nil {
		return "", err
	}
	for _, key := range []string{"User-Agent", "Cookie", "Referer"} {
		if value := info.Header.Get(key); value != "" {
			req.Header.Set(key, value)
		}
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", ua115Disk)
	}
	if req.Header.Get("Referer") == "" {
		req.Header.Set("Referer", "https://115.com/")
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return "", fmt.Errorf("range request status %d", resp.StatusCode)
	}
	h := sha1.New()
	if _, err := io.CopyN(h, resp.Body, end-start+1); err != nil {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), nil
}

// ---- Local Allowlist Scan & Gateway Index Sync ----

type PublishSyncSummary struct {
	Scanned            int  `json:"scanned"`
	LocalEnabled       int  `json:"local_enabled"`
	Upserted           int  `json:"upserted"`
	Skipped            int  `json:"skipped"`
	Pruned             int  `json:"pruned"`
	RemovedFromGateway int  `json:"removed_from_gateway"`
	Truncated          bool `json:"truncated,omitempty"`
	Incremental        bool `json:"incremental,omitempty"`
}

func (m *Manager) pushEnabledToGateway(ctx context.Context, cfg gcfg.HexPoolConfig, summary *PublishSyncSummary) error {
	enabledList, err := m.store.HexPool.ListAllEnabledPublished(m.store.DB)
	if err != nil {
		return err
	}
	summary.LocalEnabled = len(enabledList)

	// Push enabled items to gateway in chunks of <= 200 (never sending PickCode!).
	if cfg.Enabled && strings.TrimSpace(cfg.PoolURL) != "" && strings.TrimSpace(cfg.NodeToken) != "" && len(enabledList) > 0 {
		gw := m.GatewayClient()
		for i := 0; i < len(enabledList); i += hexpoolproto.MaxBatchSize {
			end := i + hexpoolproto.MaxBatchSize
			if end > len(enabledList) {
				end = len(enabledList)
			}
			batch := make([]hexpoolproto.ResourceMetadata, 0, end-i)
			for _, p := range enabledList[i:end] {
				batch = append(batch, hexpoolproto.ResourceMetadata{
					SHA1:       p.SHA1,
					FileSize:   p.FileSize,
					FileName:   p.FileName,
					MediaType:  p.MediaType,
					TMDBID:     p.TMDBID,
					TMDBTitle:  p.TMDBTitle,
					TMDBYear:   p.TMDBYear,
					Season:     p.Season,
					Episode:    p.Episode,
					Quality:    p.Quality,
					Source:     p.Source,
					VideoCodec: p.VideoCodec,
				})
			}
			res, err := gw.BatchUpsert(ctx, batch)
			if err != nil {
				return err
			}
			summary.Upserted += res.Upserted
			summary.Skipped += res.Skipped
		}
	}
	return nil
}

func (m *Manager) prunePublishedRows(
	ctx context.Context,
	cfg gcfg.HexPoolConfig,
	rows []database.HexPoolPublishedFile,
	keepSHA1s map[string]struct{},
	summary *PublishSyncSummary,
) error {
	if m.store == nil || m.store.DB == nil || m.store.HexPool == nil || len(rows) == 0 {
		return nil
	}
	prunedSHA1s := make([]string, 0)
	prunedSet := make(map[string]struct{})
	for _, row := range rows {
		shaNorm := strings.ToUpper(strings.TrimSpace(row.SHA1))
		if keepSHA1s != nil {
			if _, alive := keepSHA1s[shaNorm]; alive {
				continue
			}
		}
		if _, err := m.store.HexPool.SetPublishedEnabled(m.store.DB, row.ID, false); err != nil {
			continue
		}
		summary.Pruned++
		// Only remove from gateway if no other enabled allowlist row on this node still holds the same SHA1.
		if hasOther, hErr := m.store.HexPool.HasEnabledSHA1(m.store.DB, shaNorm); hErr == nil && !hasOther {
			if _, dup := prunedSet[shaNorm]; !dup {
				prunedSet[shaNorm] = struct{}{}
				prunedSHA1s = append(prunedSHA1s, shaNorm)
			}
		}
	}

	if len(prunedSHA1s) > 0 && cfg.Enabled && strings.TrimSpace(cfg.PoolURL) != "" && strings.TrimSpace(cfg.NodeToken) != "" {
		gw := m.GatewayClient()
		for i := 0; i < len(prunedSHA1s); i += hexpoolproto.MaxBatchSize {
			end := i + hexpoolproto.MaxBatchSize
			if end > len(prunedSHA1s) {
				end = len(prunedSHA1s)
			}
			delRes, delErr := gw.BatchDelete(ctx, prunedSHA1s[i:end])
			if delErr != nil {
				return delErr
			}
			if delRes != nil {
				summary.RemovedFromGateway += delRes.Deleted
			}
		}
	}
	return nil
}

func (m *Manager) reconcileStalePublished(
	ctx context.Context,
	cfg gcfg.HexPoolConfig,
	driverScope string,
	origins []string,
	seenSHA1s map[string]struct{},
	summary *PublishSyncSummary,
) error {
	if m.store == nil || m.store.DB == nil || m.store.HexPool == nil {
		return nil
	}
	existing, err := m.store.HexPool.ListEnabledPublishedByOrigins(m.store.DB, driverScope, origins)
	if err != nil {
		return err
	}
	return m.prunePublishedRows(ctx, cfg, existing, seenSHA1s, summary)
}

func (m *Manager) reconcileRemovedDrivers(
	ctx context.Context,
	cfg gcfg.HexPoolConfig,
	keepDrivers []string,
	summary *PublishSyncSummary,
) error {
	if m.store == nil || m.store.DB == nil || m.store.HexPool == nil {
		return nil
	}
	staleRows, err := m.store.HexPool.ListEnabledPublishedExcludingDrivers(m.store.DB, keepDrivers)
	if err != nil {
		return err
	}
	if err := m.prunePublishedRows(ctx, cfg, staleRows, nil, summary); err != nil {
		return err
	}
	if m.dirSync != nil {
		keepSet := make(map[string]struct{}, len(keepDrivers))
		for _, dn := range keepDrivers {
			keepSet[dn] = struct{}{}
		}
		for dn := range m.dirSync {
			if _, ok := keepSet[dn]; !ok {
				delete(m.dirSync, dn)
			}
		}
	}
	return nil
}

// TriggerAsyncSync schedules a non-blocking incremental publish sync in the background
// when HexPool is enabled and connected to a gateway.
func (m *Manager) TriggerAsyncSync() {
	cfg := m.currentConfig()
	if !cfg.Enabled || strings.TrimSpace(cfg.PoolURL) == "" || strings.TrimSpace(cfg.NodeToken) == "" {
		return
	}
	if m.syncInProgress.Load() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		summary, err := m.SyncPublishedIncremental(ctx)
		if m.logger != nil {
			if err != nil {
				m.logger.Warnf("[HexPool] STRM 联动同步失败: %v", err)
			} else if summary != nil {
				modeTag := "全量"
				if summary.Incremental {
					modeTag = "增量"
				}
				m.logger.Infof("[HexPool] STRM 联动同步完成(%s): 扫描=%d 下架失效=%d 上报网关=%d 网关移除=%d",
					modeTag, summary.Scanned, summary.Pruned, summary.Upserted, summary.RemovedFromGateway)
			}
		}
	}()
}

func (m *Manager) recordSyncStatus(summary *PublishSyncSummary, err error) {
	m.syncStatMu.Lock()
	defer m.syncStatMu.Unlock()
	m.lastSyncAt = time.Now().UTC()
	if err != nil {
		m.lastSyncError = err.Error()
	} else {
		m.lastSyncError = ""
	}
	if summary != nil {
		cp := *summary
		m.lastSyncSummary = &cp
	}
}

func (m *Manager) SyncPublished(ctx context.Context) (summary *PublishSyncSummary, retErr error) {
	return m.syncPublished(ctx, false)
}

// SyncPublishedIncremental attempts a 1-request incremental poll via 115 /behavior/detail
// per active 115 STRM driver when a recent full scan baseline exists, falling back to full flat scan when needed.
func (m *Manager) SyncPublishedIncremental(ctx context.Context) (summary *PublishSyncSummary, retErr error) {
	return m.syncPublished(ctx, true)
}

func (m *Manager) syncPublished(ctx context.Context, allowIncremental bool) (summary *PublishSyncSummary, retErr error) {
	if m.store == nil || m.store.DB == nil || m.store.HexPool == nil {
		return nil, fmt.Errorf("store unavailable")
	}
	m.syncMu.Lock()
	m.syncInProgress.Store(true)
	defer func() {
		m.syncInProgress.Store(false)
		m.recordSyncStatus(summary, retErr)
		m.syncMu.Unlock()
	}()

	fullCfg := m.currentFullConfig()
	cfg := gcfg.HexPoolConfig{}
	if fullCfg != nil {
		cfg = fullCfg.HexPool
	}
	summary = &PublishSyncSummary{}
	now := time.Now().UTC()

	scopes := ResolveStrmShareScopes(fullCfg)
	if len(scopes) == 0 {
		m.resetDirSyncState()
		if err := m.reconcileStalePublished(ctx, cfg, "", nil, map[string]struct{}{}, summary); err != nil {
			return summary, err
		}
		summary.LocalEnabled = int(m.store.HexPool.CountEnabledPublished(m.store.DB))
		return summary, nil
	}

	if m.driverProvider == nil {
		return summary, fmt.Errorf("未配置 115 驱动提供器，无法扫描 STRM 共享目录")
	}

	type driverGroup struct {
		resolvedName string
		drv          RapidDriver
		paths        []string
	}
	type cachedDriver struct {
		drv          RapidDriver
		resolvedName string
	}
	reqCache := make(map[string]cachedDriver)
	groupsByName := make(map[string]*driverGroup)

	for _, sc := range scopes {
		reqKey := sc.requestDriver
		cached, ok := reqCache[reqKey]
		if !ok {
			drv, resolvedName, err := m.driverProvider(reqKey)
			if err != nil {
				return summary, fmt.Errorf("获取 115 驱动失败 (%s): %w", firstNonEmpty(sc.DriverName, "默认主 115 账号"), err)
			}
			if drv == nil {
				return summary, fmt.Errorf("获取 115 驱动失败 (%s): 返回空驱动实例", firstNonEmpty(sc.DriverName, "默认主 115 账号"))
			}
			resolvedName = strings.TrimSpace(resolvedName)
			if resolvedName == "" {
				resolvedName = strings.TrimSpace(sc.DriverName)
			}
			cached = cachedDriver{drv: drv, resolvedName: resolvedName}
			reqCache[reqKey] = cached
		}
		grp, exists := groupsByName[cached.resolvedName]
		if !exists {
			grp = &driverGroup{
				resolvedName: cached.resolvedName,
				drv:          cached.drv,
			}
			groupsByName[cached.resolvedName] = grp
		}
		grp.paths = append(grp.paths, sc.Path)
	}

	driverNames := make([]string, 0, len(groupsByName))
	for dn := range groupsByName {
		driverNames = append(driverNames, dn)
	}
	sort.Strings(driverNames)

	allIncremental := len(driverNames) > 0
	anyFullScan := false

	for _, resolvedName := range driverNames {
		grp := groupsByName[resolvedName]
		validDirs := collapseNestedPaths(grp.paths)
		if len(validDirs) == 0 {
			continue
		}

		if allowIncremental {
			handled, incErr := m.tryIncrementalDirsSync(ctx, cfg, grp.drv, resolvedName, validDirs, now, summary)
			if handled {
				if incErr != nil {
					return summary, incErr
				}
				continue
			}
		}

		allIncremental = false
		anyFullScan = true

		// Record the latest behavior cursor BEFORE scanning so concurrent mutations during
		// the full scan are replayed on the next incremental tick instead of being lost.
		var startCursor string
		if poller, ok := grp.drv.(ChangePoller); ok {
			if page, perr := poller.ListChanges(vfs.WithBackgroundPriority(ctx), ""); perr == nil && page != nil {
				startCursor = strings.TrimSpace(page.Cursor)
			}
		}
		knownDirs := make(map[string]string)
		seenSHA1s := make(map[string]struct{})
		driverSummary := &PublishSyncSummary{}
		driverTruncated := false

		for _, dirPath := range validDirs {
			trunc, serr := m.scan115PathRecursive(ctx, grp.drv, resolvedName, dirPath, "strm", now, driverSummary, seenSHA1s, knownDirs)
			if serr != nil {
				summary.Scanned += driverSummary.Scanned
				summary.Skipped += driverSummary.Skipped
				return summary, serr
			}
			if trunc {
				driverTruncated = true
			}
		}
		summary.Scanned += driverSummary.Scanned
		summary.Skipped += driverSummary.Skipped
		if driverTruncated {
			summary.Truncated = true
		}

		// Safety guard: only reconcile & prune stale entries when the full directory scan completed without truncation.
		if !driverTruncated {
			if err := m.reconcileStalePublished(ctx, cfg, resolvedName, nil, seenSHA1s, summary); err != nil {
				return summary, err
			}
			if startCursor != "" && len(knownDirs) > 0 {
				m.setDirSyncState(resolvedName, &hexpoolDirSyncState{
					driverName:     resolvedName,
					dirsKey:        buildPublishDirsKey(validDirs),
					cursor:         startCursor,
					lastFullSyncAt: now,
					knownDirs:      knownDirs,
				})
			}
		} else {
			m.deleteDirSyncState(resolvedName)
		}
	}

	// Prune any enabled published entries belonging to 115 drivers that no longer have any STRM task.
	if err := m.reconcileRemovedDrivers(ctx, cfg, driverNames, summary); err != nil {
		return summary, err
	}

	if anyFullScan {
		if err := m.pushEnabledToGateway(ctx, cfg, summary); err != nil {
			return summary, err
		}
	} else {
		summary.Incremental = allIncremental
		summary.LocalEnabled = int(m.store.HexPool.CountEnabledPublished(m.store.DB))
	}
	return summary, nil
}

// ---- Target Node Receive Rapid-Transfer Flow ----

type ReceiveItemRequest struct {
	SHA1               string `json:"sha1"`
	FileName           string `json:"file_name"`
	FileSize           int64  `json:"file_size"`
	ReceiveDriver      string `json:"receive_driver,omitempty"`
	ReceiveDir         string `json:"receive_dir,omitempty"`
	SubscriptionID     uint   `json:"subscription_id,omitempty"`
	MediaType          string `json:"media_type,omitempty"`
	TMDBID             int    `json:"tmdb_id,omitempty"`
	TMDBTitle          string `json:"tmdb_title,omitempty"`
	OriginalTitle      string `json:"original_title,omitempty"`
	TMDBYear           int    `json:"tmdb_year,omitempty"`
	Season             int    `json:"season,omitempty"`
	Episode            int    `json:"episode,omitempty"`
	Origin             string `json:"origin,omitempty"`
	OrganizerTaskIndex *int   `json:"organizer_task_index,omitempty"`
	StrmTaskIndexes    []int  `json:"strm_task_indexes,omitempty"`
	PlaybackStorageID  string `json:"playback_storage_id,omitempty"`
	OverwriteExisting  bool   `json:"overwrite_existing,omitempty"`
	SkipAutoPipeline   bool   `json:"-"`
}

type ReceiveResult struct {
	OK           bool   `json:"ok"`
	Existed      bool   `json:"existed,omitempty"`
	Method       string `json:"method"` // "rapid" | "existed" | "failed"
	RemoteDir    string `json:"remote_dir"`
	FileName     string `json:"file_name"`
	FileID       string `json:"file_id,omitempty"`
	HolderAlias  string `json:"holder_alias,omitempty"`
	ErrorCode    string `json:"error_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
}

type ReceiveTaskStatus struct {
	TaskID    string          `json:"task_id"`
	Running   bool            `json:"running"`
	Total     int             `json:"total"`
	Completed int             `json:"completed"`
	Succeeded int             `json:"succeeded"`
	Failed    int             `json:"failed"`
	Results   []ReceiveResult `json:"results"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   *time.Time      `json:"ended_at,omitempty"`
}

func (m *Manager) StartReceiveBatch(items []ReceiveItemRequest) *ReceiveTaskStatus {
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	taskID := "hp_rx_" + hex.EncodeToString(buf)
	st := &ReceiveTaskStatus{
		TaskID:    taskID,
		Running:   true,
		Total:     len(items),
		Results:   make([]ReceiveResult, 0, len(items)),
		StartedAt: time.Now().UTC(),
	}
	m.tasksMu.Lock()
	if len(m.tasks) >= 100 {
		for id, existing := range m.tasks {
			if existing != nil && !existing.Running {
				delete(m.tasks, id)
				if len(m.tasks) < 80 {
					break
				}
			}
		}
	}
	m.tasks[taskID] = st
	snapshot := *st
	snapshot.Results = append([]ReceiveResult(nil), st.Results...)
	m.tasksMu.Unlock()

	go func() {
		batchCache := newReceiveBatchCache()
		for idx, item := range items {
			if idx > 0 {
				time.Sleep(m.batchPace)
			}
			res := m.receiveFile(context.Background(), item, batchCache)
			m.tasksMu.Lock()
			st.Completed++
			if res.OK {
				st.Succeeded++
			} else {
				st.Failed++
			}
			st.Results = append(st.Results, res)
			m.tasksMu.Unlock()
		}
		now := time.Now().UTC()
		m.tasksMu.Lock()
		st.Running = false
		st.EndedAt = &now
		m.tasksMu.Unlock()
	}()
	return &snapshot
}

func (m *Manager) GetReceiveTask(taskID string) (*ReceiveTaskStatus, bool) {
	m.tasksMu.RLock()
	defer m.tasksMu.RUnlock()
	st, ok := m.tasks[taskID]
	if !ok {
		return nil, false
	}
	cp := *st
	cp.Results = append([]ReceiveResult(nil), st.Results...)
	return &cp, true
}

type receiveBatchCache struct {
	dirs     map[string]*vfs.File
	existing map[string]map[string]string
}

func newReceiveBatchCache() *receiveBatchCache {
	return &receiveBatchCache{
		dirs:     make(map[string]*vfs.File),
		existing: make(map[string]map[string]string),
	}
}

func (m *Manager) ReceiveFile(ctx context.Context, req ReceiveItemRequest) ReceiveResult {
	return m.receiveFile(ctx, req, nil)
}

func (m *Manager) receiveFile(ctx context.Context, req ReceiveItemRequest, batchCache *receiveBatchCache) ReceiveResult {
	startTime := time.Now()
	cfg := m.currentConfig()
	shaNorm, err := hexpoolproto.ValidateSHA1(req.SHA1)
	if err != nil {
		return ReceiveResult{OK: false, Method: "failed", ErrorCode: hexpoolproto.ErrCodeInvalidRange, ErrorMessage: err.Error()}
	}
	fileName := strings.TrimSpace(req.FileName)
	if fileName == "" || req.FileSize <= 0 {
		return ReceiveResult{OK: false, Method: "failed", ErrorMessage: "file_name and file_size are required"}
	}
	driverName := firstNonEmpty(req.ReceiveDriver, cfg.ReceiveDriver)
	receiveDir := firstNonEmpty(req.ReceiveDir, cfg.EffectiveReceiveDir())

	res := ReceiveResult{
		FileName:  fileName,
		RemoteDir: receiveDir,
	}

	record := func(status, method, peer, errMsg string) {
		if m.store != nil && m.store.DB != nil && m.store.HexPool != nil {
			_ = m.store.HexPool.RecordLog(m.store.DB, &database.HexPoolTransferLog{
				Direction:    "receive",
				SHA1:         shaNorm,
				FileName:     fileName,
				PeerNodeID:   peer,
				Status:       status,
				FallbackUsed: method,
				LatencyMs:    time.Since(startTime).Milliseconds(),
				ErrorMessage: errMsg,
			})
		}
	}

	if m.driverProvider == nil {
		res.Method = "failed"
		res.ErrorMessage = "driver provider unavailable"
		record("failed", "rapid", "", res.ErrorMessage)
		return res
	}
	drv, resolvedDriver, err := m.driverProvider(driverName)
	if err != nil || drv == nil {
		res.Method = "failed"
		res.ErrorMessage = fmt.Sprintf("获取接收网盘驱动失败: %v", err)
		record("failed", "rapid", "", res.ErrorMessage)
		return res
	}

	cleanReceiveDir := path.Clean("/" + strings.TrimSpace(receiveDir))
	dirCacheKey := resolvedDriver + "\x00" + cleanReceiveDir
	var targetDir *vfs.File
	if batchCache != nil {
		targetDir = batchCache.dirs[dirCacheKey]
	}
	if targetDir == nil && m.recvCache != nil {
		if cachedDir, ok := m.recvCache.GetDir(dirCacheKey); ok {
			targetDir = cachedDir
		}
	}
	if targetDir == nil {
		targetDir, err = ensureRemoteDir(ctx, drv, receiveDir)
		if err != nil {
			res.Method = "failed"
			res.ErrorMessage = fmt.Sprintf("准备接收目录失败: %v", err)
			record("failed", "rapid", "", res.ErrorMessage)
			return res
		}
		if batchCache != nil && targetDir != nil {
			batchCache.dirs[dirCacheKey] = targetDir
		}
		if m.recvCache != nil && targetDir != nil {
			m.recvCache.SetDir(dirCacheKey, targetDir)
		}
	}

	// Idempotency check: skip if identical SHA1 already exists in target directory.
	// Reuse the target directory's SHA1 index across batch items and short-lived consecutive single receives.
	listCacheKey := resolvedDriver + "\x00" + targetDir.ID
	var shaMap map[string]string
	var hasSHAMap bool
	if batchCache != nil {
		shaMap, hasSHAMap = batchCache.existing[listCacheKey]
	}
	if !hasSHAMap && m.recvCache != nil {
		if existingID, found, cached := m.recvCache.LookupSHA1(listCacheKey, shaNorm); cached {
			if found {
				res.OK = true
				res.Existed = true
				res.Method = "existed"
				res.FileID = existingID
				record("skipped", "rapid", "", "目标目录已存在同 SHA1 文件")
				return res
			}
			hasSHAMap = true
		}
	}
	if !hasSHAMap {
		if children, listErr := drv.ListFiles(ctx, targetDir.ID); listErr == nil {
			shaMap = make(map[string]string, len(children))
			for _, ch := range children {
				if !ch.IsDir() {
					if s := strings.ToUpper(strings.TrimSpace(ch.Sha1)); s != "" {
						shaMap[s] = ch.ID
					}
				}
			}
			if batchCache != nil {
				batchCache.existing[listCacheKey] = shaMap
			}
			if m.recvCache != nil {
				m.recvCache.SetSHA1Map(listCacheKey, shaMap)
			}
		}
	}
	if shaMap != nil {
		if existingID, found := shaMap[shaNorm]; found {
			res.OK = true
			res.Existed = true
			res.Method = "existed"
			res.FileID = existingID
			record("skipped", "rapid", "", "目标目录已存在同 SHA1 文件")
			return res
		}
	}

	markCachedSHA1 := func(fileID string) {
		if batchCache != nil {
			mMap := batchCache.existing[listCacheKey]
			if mMap == nil {
				mMap = make(map[string]string)
				batchCache.existing[listCacheKey] = mMap
			}
			mMap[shaNorm] = fileID
		}
	}

	// Step 1: First rapid upload attempt without sign_key/sign_val.
	created, err := drv.RapidUploadBySHA1(ctx, targetDir.ID, fileName, req.FileSize, shaNorm, "", "")
	if err == nil && created != nil {
		res.OK = true
		res.Method = "rapid"
		res.FileID = created.ID
		markCachedSHA1(created.ID)
		record("success", "rapid", "direct", "")
		if cfg.AutoPipeline && !req.SkipAutoPipeline && m.pipelineHook != nil {
			m.pipelineHook(ctx, resolvedDriver, receiveDir, fileName, req)
		}
		return res
	}

	// Step 2: Handle 115 status=7 Range challenge via HexPool Gateway.
	var rangeErr *vfs.RapidUploadRangeRequiredError
	if errors.As(err, &rangeErr) && rangeErr.SignKey != "" && rangeErr.SignCheck != "" {
		buf := make([]byte, 8)
		_, _ = rand.Read(buf)
		chResp, gwErr := m.GatewayClient().RequestChallenge(ctx, hexpoolproto.ChallengeRequest{
			RequestID: "req_" + hex.EncodeToString(buf),
			SHA1:      shaNorm,
			SignCheck: rangeErr.SignCheck,
		})
		if gwErr == nil && chResp != nil {
			if chResp.OK && chResp.SignVal != "" {
				created, err = drv.RapidUploadBySHA1(ctx, targetDir.ID, fileName, req.FileSize, shaNorm, rangeErr.SignKey, chResp.SignVal)
				if err == nil && created != nil {
					res.OK = true
					res.Method = "rapid"
					res.FileID = created.ID
					res.HolderAlias = chResp.HolderNodeAlias
					markCachedSHA1(created.ID)
					record("success", "rapid", chResp.HolderNodeAlias, "")
					if cfg.AutoPipeline && !req.SkipAutoPipeline && m.pipelineHook != nil {
						m.pipelineHook(ctx, resolvedDriver, receiveDir, fileName, req)
					}
					return res
				}
			} else {
				res.ErrorCode = chResp.ErrorCode
				res.ErrorMessage = firstNonEmpty(chResp.ErrorMsg, chResp.ErrorCode)
			}
		} else if gwErr != nil {
			res.ErrorCode = hexpoolproto.ErrCodeInternal
			res.ErrorMessage = gwErr.Error()
		}
	} else if err != nil {
		res.ErrorMessage = err.Error()
	}

	res.OK = false
	res.Method = "failed"
	if res.ErrorMessage == "" && err != nil {
		res.ErrorMessage = err.Error()
	}
	record("failed", "rapid", "", res.ErrorMessage)
	return res
}

type dirOnlyResolver interface {
	GetDirByPath(ctx context.Context, path string) (*vfs.File, error)
}

func resolveDirOnly(ctx context.Context, drv RapidDriver, remotePath string) (*vfs.File, error) {
	if resolver, ok := drv.(dirOnlyResolver); ok {
		return resolver.GetDirByPath(ctx, remotePath)
	}
	return drv.GetFileByPathFresh(ctx, remotePath)
}

func ensureRemoteDir(ctx context.Context, drv RapidDriver, remotePath string) (*vfs.File, error) {
	cleaned := path.Clean("/" + strings.TrimSpace(remotePath))
	if f, err := resolveDirOnly(ctx, drv, cleaned); err == nil && f != nil && f.IsDir() {
		return f, nil
	}
	if cleaned == "/" {
		return &vfs.File{ID: "0", Name: "/", IsDirFlag: 1}, nil
	}
	parts := strings.Split(strings.Trim(cleaned, "/"), "/")
	curID := "0"
	curPath := ""
	var curDir *vfs.File
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		curPath += "/" + seg
		if existing, err := resolveDirOnly(ctx, drv, curPath); err == nil && existing != nil && existing.IsDir() {
			curID = existing.ID
			curDir = existing
			continue
		}
		created, err := drv.MakeDir(ctx, curID, seg)
		if err != nil {
			return nil, err
		}
		curID = created.ID
		curDir = created
	}
	if curDir == nil {
		return nil, fmt.Errorf("failed to resolve directory %s", cleaned)
	}
	return curDir, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
