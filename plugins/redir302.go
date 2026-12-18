package plugins

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/pluginhost"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type streamPoolResolver interface {
	SyncStreamPool(ctx context.Context, cfg vfsplugin.StreamPoolConfig) error
	ResolvePoolStream(ctx context.Context, req vfsplugin.StreamRequest) (*vfsplugin.StreamResolution, error)
	InvalidateStreamCache(ctx context.Context, req vfsplugin.StreamInvalidateRequest) (*vfsplugin.StreamInvalidateResponse, error)
	TouchStreamLease(ctx context.Context, req vfsplugin.StreamLeaseRequest) (*vfsplugin.StreamLeaseResponse, error)
}

func init() {
	caddy.RegisterModule(&Redir302{})
	httpcaddyfile.RegisterHandlerDirective("redir302", parseCaddyfile)
}

type driverEntry struct {
	vfsDriver       *pluginhost.RemoteVFSDriver
	instanceID      string
	name            string
	configName      string
	cookie          string
	downloadLimiter *rate.Limiter
	boundEmbyUsers  []string
	loadBalance     bool
	priority        int

	// resolveStreamFunc 仅用于测试注入假取链实现；生产路径保持 nil，走 UDS 插件。
	resolveStreamFunc func(ctx context.Context, req vfsplugin.StreamRequest) (*vfsplugin.StreamResolution, error)
}

type stickyEntry struct {
	entryIdx  int
	expiresAt time.Time
}

const (
	defaultCoPlayCopyDir      = "同播复制缓存"
	expiredNoticeDir          = "Hexgate"
	expiredNoticeFileName     = "账号过期提示.mp4"
	expiredNoticePath         = "/hexgate/expired-notice.mp4"
	embyPickCodeCachePrefix   = "pickcode:"
	playbackLogDedupeTTL      = 30 * time.Second
	playbackCDNRefreshTTL     = 5 * time.Second
	playbackCDNRefreshRepeats = 3
	// playbackReopenRefreshWindow / playbackReopenRefreshCount 定义“重新打开播放”的
	// 自动强刷阈值：同一客户端（IP+UA）对同一 source 在窗口内新开播放达到次数后触发一次。
	playbackReopenRefreshWindow = 30 * time.Second
	playbackReopenRefreshCount  = 3
	// playbackReopenRefreshCooldown 是同一 (source, UA) 两次自动强刷之间的最小间隔，
	// 避免播放器反复重开时形成刷新风暴、拖垮账号。
	playbackReopenRefreshCooldown = 60 * time.Second
	playbackLeaseTTL              = 8 * time.Second
	// redirectResolveTimeout 是共享取链（singleflight）一次执行的最长耗时。
	redirectResolveTimeout = 60 * time.Second
	// redirectRefreshUnchangedTTL 是“强制刷新后链接未变”结果的缓存时长。
	redirectRefreshUnchangedTTL = 5 * time.Second
	// redirectRefreshStaleWindow 是“链接已确认刷新未变”标记的保留时长。
	redirectRefreshStaleWindow = 60 * time.Second
	// downloadURLSafetyMargin 是直链安全余量的上限。
	downloadURLSafetyMargin        = time.Hour
	minDownloadURLSafetyMargin     = 30 * time.Second
	downloadURLSafetyMarginDivisor = 5
	shortDownloadCacheTTL          = 60 * time.Second
	maxDownloadCacheTTL            = 24 * time.Hour
	minDownloadCacheTTL            = 10 * time.Second
	downloadURLExpiryMaxFuture     = 30 * 24 * time.Hour
	downloadURLExpiryMaxPast       = 24 * time.Hour
	maxDownloadCacheEntries        = 4096
	downloadCacheCleanInterval     = 30 * time.Second
	downloadCacheCleanWriteBurst   = 256
	maxShortCacheEntries           = 4096
	maxAdminCacheLoadBytes         = 8 << 20
	maxAdminCacheInvalidateBytes   = 64 << 10
	maxEmbyAPIResponseBytes        = 16 << 20
	timedUserCacheTTL              = 6 * time.Hour
)

type Redir302 struct {
	ConfigFile                 string   `json:"config_file,omitempty"`
	CacheTTL                   int      `json:"cache_ttl,omitempty"`
	StickyTTL                  int      `json:"sticky_ttl,omitempty"`
	CoPlayCopy                 bool     `json:"coplay_copy,omitempty"`
	CoPlayCopyDir              string   `json:"coplay_copy_dir,omitempty"`
	CoPlaySessionTTL           int      `json:"coplay_session_ttl,omitempty"`
	TransferMode               string   `json:"transfer_mode,omitempty"`
	InstantTransferDir         string   `json:"instant_transfer_dir,omitempty"`
	AllowedReferer             []string `json:"allowed_referer,omitempty"`
	NoRedirectPolicy           bool     `json:"no_redirect_policy,omitempty"`
	PlaybackPreheat            bool     `json:"playback_preheat,omitempty"`
	DetailPreheat              bool     `json:"detail_preheat,omitempty"`
	DetailPreheatDelayMs       int      `json:"detail_preheat_delay_ms,omitempty"`
	MediaSegmentsEnabled       *bool    `json:"media_segments_enabled,omitempty"`
	MediaSegmentsMergeChapters bool     `json:"media_segments_merge_chapters,omitempty"`
	EmbyURL                    string   `json:"emby_url,omitempty"`
	EmbyAPIKey                 string   `json:"emby_api_key,omitempty"`
	LockEmbyConfig             bool     `json:"lock_emby_config,omitempty"`
	EmbyUserID                 string   `json:"emby_user_id,omitempty"`
	StandardSTRMHost           string   `json:"standard_strm_host,omitempty"`
	LockStandardSTRMHost       bool     `json:"lock_standard_strm_host,omitempty"`

	logger           *zap.Logger
	stateMu          sync.RWMutex
	driverEntries    []*driverEntry
	storageEntries   []*driverEntry
	userKeyMap       map[string]string // embyUserID -> opaque userKey passed to plugins
	poolResolver     streamPoolResolver
	poolCfg          *vfsplugin.StreamPoolConfig
	poolSyncMu       sync.Mutex
	poolSynced       bool
	poolSyncedSock   string
	poolSyncedBootID string
	stickyMap        sync.Map
	cdnClient        *http.Client
	cancelClean      context.CancelFunc
	store            *database.Store
	configMu         sync.Mutex
	proxyTransportMu sync.Mutex
	proxyTransport   *http.Transport
	configModTime    time.Time
	// configCookieFingerprints 是上一次配置重载时的 Cookie 集合快照。
	configCookieFingerprints map[string]struct{}
	userAccountsLoadedAt     time.Time

	downloadCache sync.Map
	// downloadCache 清理节流状态。
	downloadCacheLastClean atomic.Int64
	downloadCacheWrites    atomic.Int32
	downloadCacheCleaning  atomic.Bool
	lastIssuedURL          sync.Map
	embyPathCache          sync.Map
	pathPickCodeCache      sync.Map
	pathFailureCache       sync.Map
	embyCDNCache           sync.Map
	downloadRefreshCache   sync.Map
	downloadRefreshMu      sync.Mutex
	downloadGroup          singleflight.Group
	// cdnGuard 是 CDN 反代的上游整流器（全局 QPS + 单链接并发槽），懒初始化。
	cdnGuard          *cdnOutboundGuard
	cdnGuardOnce      sync.Once
	readSlotGuard     *deviceReadSlotGuard
	readSlotGuardOnce sync.Once
	// backgroundRefreshAt 记录每个 cacheKey 上次后台刷新的时间。
	backgroundRefreshAt sync.Map
	// embySourceCache 是「Emby item → 媒体源」的短时缓存。
	embySourceCache sync.Map
	// userExpiryCache 缓存「Emby 用户是否过期」。
	userExpiryCache        sync.Map
	embyItemUserCache      sync.Map
	sourceUserCache        sync.Map
	playbackLogCache       sync.Map
	embyTokenAuthCache     sync.Map
	strmSignKeyOnce        sync.Once
	strmSignSecret         []byte
	progressSemOnce        sync.Once
	progressSem            chan struct{}
	detailPreheatMu        sync.Mutex
	detailPreheatTimers    map[string]*time.Timer
	detailPreheatGroup     singleflight.Group
	detailPreheatMissCache sync.Map
	segmentItemMetaCache   sync.Map
	segmentMetaGroup       singleflight.Group
}

//go:embed expired_notice.mp4
var expiredNoticeVideo []byte

const standardSTRMPath = "/strm/api/302"

func (*Redir302) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.redir302",
		New: func() caddy.Module { return &Redir302{CacheTTL: 300, DetailPreheat: true, DetailPreheatDelayMs: 800} },
	}
}

func (r *Redir302) Provision(ctx caddy.Context) error {
	r.logger = ctx.Logger(r)

	store := database.GetStore()
	if store == nil && r.ConfigFile != "" {
		var initErr error
		store, initErr = database.InitStore(database.Config{DBPath: filepath.Join(filepath.Dir(r.ConfigFile), "hexgate.db")}, zap.NewNop().Sugar())
		if initErr != nil {
			return fmt.Errorf("redir302: failed to initialize database store: %w", initErr)
		}
	}
	if store != nil {
		r.store = store
		r.loadCachesFromDB()
		r.logger.Info("已连接数据库并恢复本地缓存")
	} else {
		r.logger.Warn("数据库未初始化，仅使用内存缓存")
	}

	if r.ConfigFile != "" {
		configurePluginHostForConfigFile(r.ConfigFile)
		_, err := r.loadConfigFromFile(true)
		if err != nil {
			return fmt.Errorf("redir302: failed to load config file %s: %w", r.ConfigFile, err)
		}
		r.logger.Info("已加载 302 播放配置文件",
			zap.String("file", r.ConfigFile),
			zap.String("emby_url", r.EmbyURL),
			zap.Int("driver_entries", len(r.driverEntries)))
	}

	if r.StickyTTL <= 0 {
		r.StickyTTL = 14400
	}
	if r.CoPlayCopyDir == "" {
		r.CoPlayCopyDir = defaultCoPlayCopyDir
	}
	if r.CoPlaySessionTTL <= 0 {
		r.CoPlaySessionTTL = r.StickyTTL
	}
	if r.TransferMode == "" {
		r.TransferMode = "on"
	}
	if r.InstantTransferDir == "" {
		r.InstantTransferDir = "/Hexgate"
	}

	cleanCtx, cancel := context.WithCancel(context.Background())
	r.cancelClean = cancel
	go r.stickyCleanupLoop(cleanCtx)

	if r.EmbyURL != "" && r.EmbyAPIKey != "" {
		r.fetchEmbyAdminUserID()
	}
	return nil
}

func (r *Redir302) Cleanup() error {
	if r.cancelClean != nil {
		r.cancelClean()
	}
	r.stopAllDetailPreheatTimers()
	r.proxyTransportMu.Lock()
	proxyTransport := r.proxyTransport
	r.proxyTransport = nil
	r.proxyTransportMu.Unlock()
	if proxyTransport != nil {
		proxyTransport.CloseIdleConnections()
	}
	r.stateMu.Lock()
	oldCDN := r.cdnClient
	r.cdnClient = nil
	r.stateMu.Unlock()
	closeClientIdleConnections(oldCDN)
	return nil
}

func (r *Redir302) ServeHTTP(w http.ResponseWriter, req *http.Request, next caddyhttp.Handler) error {
	if req.URL.Path == expiredNoticePath {
		http.ServeContent(w, req, expiredNoticeFileName, time.Time{}, bytes.NewReader(expiredNoticeVideo))
		return nil
	}
	if r.ConfigFile != "" {
		if _, err := r.loadConfigFromFile(false); err != nil {
			r.logger.Error("热刷新 302 配置文件失败", zap.String("file", r.ConfigFile), zap.Error(err))
		}
	}

	clientIP := r.requestClientIP(req)
	userAgent := normalizeUserAgent(req.UserAgent())

	if req.URL.Path == "/admin/strm-cache" || req.URL.Path == "/admin/strm-cache-load" || req.URL.Path == "/admin/cache/invalidate" || req.URL.Path == "/admin/direct-cache" || req.URL.Path == "/admin/stream/resolve" {
		if !isDirectLoopbackRequest(req) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return nil
		}
		if req.URL.Path == "/admin/strm-cache" {
			return r.handleCacheDump(w, req)
		}
		if req.URL.Path == "/admin/strm-cache-load" && req.Method == "POST" {
			return r.handleCacheLoad(w, req)
		}
		if req.URL.Path == "/admin/cache/invalidate" {
			return r.handleCacheInvalidate(w, req)
		}
		if req.URL.Path == "/admin/direct-cache" {
			return r.handleDirectCache(w, req)
		}
		if req.URL.Path == "/admin/stream/resolve" {
			return r.handleAdminStreamResolve(w, req)
		}
	}

	embyUserID := embyUserIDFromRequest(req)
	selected := r.pickDriverForEmbyUser(clientIP, embyUserID)
	stickyInfo := "none"
	if selected != nil {
		stickyInfo = selected.name
	}

	safeLogURL := redactURLForLog(req.URL)
	debugLogf("[hexgate·302] %s %s %s (client=%s, drivers=%d, sticky=%s, noRedirect=%v)\n",
		time.Now().Format("15:04:05"), req.Method, safeLogURL, clientIP,
		len(r.snapshotDriverEntries()), stickyInfo, r.NoRedirectPolicy)

	r.logger.Info("收到代理请求",
		zap.String("method", req.Method),
		zap.String("url", safeLogURL),
		zap.String("client_ip", clientIP),
		zap.String("sticky_account", stickyInfo),
	)

	if r.NoRedirectPolicy {
		debugLogf("[hexgate·302] %s 已启用直通策略，跳过重定向\n", time.Now().Format("15:04:05"))
		return r.proxyEmbyOrNext(w, req, next)
	}

	if isEmbyDanmuRequest(req.URL.Path) {
		r.respondEmptyDanmu(w, req)
		return nil
	}

	if r.isAsyncPlaybackProgressRequest(req) {
		if r.forwardPlaybackProgressAsync(w, req) {
			return nil
		}
	}

	if req.Method == http.MethodGet && r.getMediaSegmentsEnabled() {
		if itemID, ok := matchEmbyMediaSegmentsRequest(req.URL.Path); ok {
			if err := r.handleEmbyMediaSegments(w, req, itemID); err != nil {
				r.logger.Warn("处理 MediaSegments 注入失败，退回直通代理", zap.String("item", itemID), zap.Error(err))
				return r.proxyEmbyOrNext(w, req, next)
			}
			return nil
		}
	}

	if itemID, userID, ok := matchEmbyItemDetailRequest(req.URL.Path); ok {
		effectiveUID := firstNonEmptyString(userID, embyUserID)
		if effectiveUID != "" {
			storeTimedString(&r.embyItemUserCache, clientIP+"|"+itemID, effectiveUID, timedUserCacheTTL)
		}
		if req.Method == http.MethodGet && r.getPlaybackPreheat() && r.getDetailPreheat() {
			r.scheduleDetailPagePreheat(itemID, effectiveUID, selected, clientIP, userAgent)
		}
		if req.Method == http.MethodGet && r.getMediaSegmentsEnabled() {
			r.enqueueDetailViewSegmentBackfill(itemID)
			if r.getMediaSegmentsMergeChapters() {
				if handled, err := r.proxyEmbyDetailWithChapters(w, req, itemID); handled || err != nil {
					return err
				}
			}
		}
		return r.proxyEmbyOrNext(w, req, next)
	}

	if matches := embyItemRe.FindStringSubmatch(req.URL.Path); matches != nil {
		if embyUserID != "" {
			storeTimedString(&r.embyItemUserCache, clientIP+"|"+matches[1], embyUserID, timedUserCacheTTL)
		}
		if handled, err := r.rewriteEmbyPlaybackInfo(w, req, matches[1], selected, clientIP); handled || err != nil {
			return err
		}
	}

	if itemID, ok := matchEmbyVideoRequest(req.URL.Path); ok {
		debugLogf("[hexgate·302] %s 拦截 Emby 播放流 item=%s\n", time.Now().Format("15:04:05"), itemID)
		if r.getEmbyURL() != "" {
			authOK, verifiedUID := r.verifyEmbyRequestAuth(req.Context(), req)
			if !authOK {
				return r.proxyEmbyOrNext(w, req, next)
			}
			if verifiedUID != "" {
				embyUserID = verifiedUID
				selected = r.pickDriverForEmbyUser(clientIP, embyUserID)
			}
		}
		if embyUserID == "" {
			if cachedUserID, ok := loadTimedString(&r.embyItemUserCache, clientIP+"|"+itemID); ok {
				embyUserID = cachedUserID
				selected = r.pickDriverForEmbyUser(clientIP, embyUserID)
			}
		}
		if r.isEmbyUserExpired(embyUserID) {
			if targetURL, fileName, trace := r.resolveExpiredNoticeURL(req, selected); targetURL != "" {
				r.logPlaybackEvent("Emby expired", itemID, clientIP, entryName(selected), trace, "")
				r.redirectCDN(w, req, targetURL, fileName, nil)
				return nil
			}
			r.logger.Warn("到期提示视频重定向不可用，已拦截 Emby 播放",
				zap.String("user_id", embyUserID),
				zap.String("item_id", itemID))
			http.Error(w, "账号已到期，禁止播放", http.StatusForbidden)
			return nil
		}

		mediaSourceID := requestedEmbyMediaSourceID(req)
		source115 := ""
		if mediaSourceID == "" {
			source115 = r.lookupFreshEmbySource(itemID)
		}
		embyQueried := false
		if source115 == "" && r.canQueryEmbyItemSource() {
			embyQueried = true
			source115 = r.fetchEmbyItem115Source(req.Context(), itemID, mediaSourceID, true)
			if source115 != "" {
				r.storeEmbySource(itemID, source115)
			}
		}
		if source115 == "" && !embyQueried {
			source115 = r.lookupEmbyItem115Path(req.Context(), itemID)
		}
		if source115 == "" {
			debugLogf("[hexgate·302] %s Emby 媒体 %s 非标准 Hexgate STRM，直通代理\n", time.Now().Format("15:04:05"), itemID)
			return r.proxyEmbyOrNext(w, req, next)
		}
		if storageName, storagePath, ok := embyStorageFromCacheValue(source115); ok {
			return r.serveStorageStream(w, req, next, storageName, storagePath, clientIP, embyUserID, userAgent)
		}
		sourceKey := playbackSourceKey(source115)
		userKey := r.userKeyForEmbyUser(embyUserID)
		forceRefresh := !r.hasPlaybackLeaseForSource(sourceKey, clientIP, userAgent) && r.shouldForceRefreshPlayback(clientIP, source115, userAgent, req.Method, req.Header.Get("Range"))

		var (
			usedEntry                                                   *driverEntry
			targetURL, trace, fileName, resolvedDriverType, accountName string
			dlHeader                                                    http.Header
		)
		if pickCode, ok := embyPickCodeFromCacheValue(source115); ok {
			usedEntry, targetURL, dlHeader, trace, fileName, resolvedDriverType, accountName = r.redirectBy115PickCode(req.Context(), pickCode, selected, clientIP, userKey, userAgent, forceRefresh)
		} else {
			usedEntry, targetURL, dlHeader, trace, fileName, resolvedDriverType, accountName = r.redirectBy115Path(req.Context(), source115, selected, clientIP, userKey, userAgent, forceRefresh)
		}
		if targetURL != "" {
			dlEntry := usedEntry
			if dlEntry == nil {
				dlEntry = selected
			}
			leaseAccount := firstNonEmptyString(accountName, entryName(dlEntry))
			if leaseAccount != "" && !r.acquireReadSlot(leaseAccount, sourceKey, clientIP, userAgent) {
				http.Error(w, "网盘账号并发播放路数已达上限，请稍后再试", http.StatusServiceUnavailable)
				return nil
			}
			if dlEntry != nil && shouldThrottlePlaybackRedirect(r, dlEntry, trace, sourceKey, clientIP, userAgent) {
				if dlEntry.downloadLimiter != nil {
					if err := dlEntry.downloadLimiter.Wait(req.Context()); err != nil {
						return err
					}
				}
			}
			if leaseAccount != "" {
				r.markPlaybackLease(leaseAccount, sourceKey, clientIP, userAgent)
			}
			r.logPlaybackEvent("Emby direct", source115, clientIP, firstNonEmptyString(entryName(dlEntry), leaseAccount), resolvedDriverType, accountName)
			debugLogf("[hexgate·302] %s Emby 直链重定向 item=%s source=%s trace=%s -> %s\n",
				time.Now().Format("15:04:05"), itemID, source115, trace, safeCDNURLForLog(targetURL))
			r.logger.Info("Emby 播放已 302 重定向至直链", zap.String("item_id", itemID), zap.String("source", source115), zap.String("trace", trace))
			r.redirectCDN(w, req, targetURL, fileName, dlHeader)
			return nil
		}

		r.logger.Warn("Emby 直链解析失败，回退至 Emby 原生播放", zap.String("item_id", itemID), zap.String("source", source115), zap.String("reason", trace))
		return r.proxyEmbyOrNext(w, req, next)
	}

	if req.URL.Path == "/strm/api/resolve" {
		return r.proxyEmbyOrNext(w, req, next)
	}

	if !r.isStandardSTRMRequest(req) {
		if req.URL.Query().Get("pickcode") != "" || req.URL.Query().Get("path") != "" {
			debugLogf("[hexgate·302] %s 非标准 STRM 地址，直通代理 (host=%s path=%s, expected=%s%s)\n",
				time.Now().Format("15:04:05"), req.Host, req.URL.Path, r.getStandardSTRMHost(), standardSTRMPath)
		}
		return r.proxyEmbyOrNext(w, req, next)
	}

	strmAllowed, verifiedSTRMUID := r.authorizeSTRMRequest(req.Context(), req)
	if !strmAllowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil
	}
	if verifiedSTRMUID != "" {
		embyUserID = verifiedSTRMUID
		selected = r.pickDriverForEmbyUser(clientIP, embyUserID)
	}

	if storageName := strings.TrimSpace(req.URL.Query().Get("storage")); storageName != "" {
		filePath := strings.TrimSpace(req.URL.Query().Get("path"))
		if filePath != "" {
			storageSource := embyStorageCacheValue(storageName, filePath)
			expiredUID := ""
			if verifiedSTRMUID != "" {
				if r.isEmbyUserExpired(verifiedSTRMUID) {
					expiredUID = verifiedSTRMUID
				}
			} else {
				expiredUID = r.expiredUserIDForSource(req, storageSource)
			}
			if expiredUID != "" {
				if targetURL, fileName, trace := r.resolveExpiredNoticeURL(req, selected); targetURL != "" {
					r.logPlaybackEvent("STRM expired", "存储="+storageName+" 路径="+filePath, clientIP, storageName, trace, "")
					r.redirectCDN(w, req, targetURL, fileName, nil)
					return nil
				}
				r.logger.Warn("到期提示视频重定向不可用，已拦截自定义存储 STRM 播放",
					zap.String("user_id", expiredUID),
					zap.String("storage", storageName),
					zap.String("path", filePath))
				http.Error(w, "账号已到期，禁止播放", http.StatusForbidden)
				return nil
			}
			resolvedUserID := firstNonEmptyString(verifiedSTRMUID, embyUserIDFromRequest(req))
			if resolvedUserID == "" {
				if cachedUserID, ok := loadTimedString(&r.sourceUserCache, clientIP+"|"+storageSource); ok {
					resolvedUserID = cachedUserID
				}
			}
			return r.serveStorageStream(w, req, next, storageName, filePath, clientIP, resolvedUserID, userAgent)
		}
	}

	pickCode := req.URL.Query().Get("pickcode")
	if pickCode != "" {
		source := embyPickCodeCacheValue(pickCode)
		expiredUID := ""
		if verifiedSTRMUID != "" {
			if r.isEmbyUserExpired(verifiedSTRMUID) {
				expiredUID = verifiedSTRMUID
			}
		} else {
			expiredUID = r.expiredUserIDForSource(req, source)
		}
		if expiredUID != "" {
			if targetURL, fileName, trace := r.resolveExpiredNoticeURL(req, selected); targetURL != "" {
				r.logPlaybackEvent("STRM expired", "PickCode="+pickCode, clientIP, entryName(selected), trace, "")
				r.redirectCDN(w, req, targetURL, fileName, nil)
				return nil
			}
			r.logger.Warn("到期提示视频重定向不可用，已拦截 STRM 播放",
				zap.String("user_id", expiredUID),
				zap.String("pick_code", pickCode))
			http.Error(w, "账号已到期，禁止播放", http.StatusForbidden)
			return nil
		}
		sourceKey := embyPickCodeCacheValue(pickCode)
		forceRefresh := !r.hasPlaybackLeaseForSource(sourceKey, clientIP, userAgent) && r.shouldForceRefreshPlayback(clientIP, sourceKey, userAgent, req.Method, req.Header.Get("Range"))
		userKey := r.userKeyForRequestOrSource(req, source)
		if verifiedSTRMUID != "" {
			userKey = r.userKeyForEmbyUser(verifiedSTRMUID)
		}
		usedEntry, targetURL, dlHeader, trace, fileName, resolvedDriverType, accountName := r.redirectBy115PickCode(req.Context(), pickCode, selected, clientIP, userKey, userAgent, forceRefresh)
		if targetURL == "" {
			debugLogf("[hexgate·302] %s 未能重定向 pickcode=%s (%s)\n",
				time.Now().Format("15:04:05"), pickCode, trace)
			r.logger.Warn("未能生成 STRM 直链重定向", zap.String("pick_code", pickCode), zap.String("reason", trace))
			http.Error(w, "无法解析 115 播放直链", http.StatusBadGateway)
			return nil
		}
		debugLogf("[hexgate·302] %s STRM 直链重定向 pickcode=%s -> %s\n",
			time.Now().Format("15:04:05"), pickCode, safeCDNURLForLog(targetURL))
		r.logger.Info("STRM 播放已 302 重定向至直链", zap.String("pick_code", pickCode))
		dlEntry := usedEntry
		if dlEntry == nil {
			dlEntry = selected
		}
		leaseAccount := firstNonEmptyString(accountName, entryName(dlEntry))
		if leaseAccount != "" && !r.acquireReadSlot(leaseAccount, sourceKey, clientIP, userAgent) {
			http.Error(w, "网盘账号并发播放路数已达上限，请稍后再试", http.StatusServiceUnavailable)
			return nil
		}
		if dlEntry != nil && shouldThrottlePlaybackRedirect(r, dlEntry, trace, sourceKey, clientIP, userAgent) {
			if dlEntry.downloadLimiter != nil {
				if err := dlEntry.downloadLimiter.Wait(req.Context()); err != nil {
					return err
				}
			}
		}
		if leaseAccount != "" {
			r.markPlaybackLease(leaseAccount, sourceKey, clientIP, userAgent)
		}
		r.logPlaybackEvent("STRM", "PickCode="+pickCode, clientIP, firstNonEmptyString(entryName(dlEntry), leaseAccount), resolvedDriverType, accountName)
		r.redirectCDN(w, req, targetURL, fileName, dlHeader)
		return nil
	}

	filePath := req.URL.Query().Get("path")
	if filePath != "" {
		expiredUID := ""
		if verifiedSTRMUID != "" {
			if r.isEmbyUserExpired(verifiedSTRMUID) {
				expiredUID = verifiedSTRMUID
			}
		} else {
			expiredUID = r.expiredUserIDForSource(req, filePath)
		}
		if expiredUID != "" {
			if targetURL, fileName, trace := r.resolveExpiredNoticeURL(req, selected); targetURL != "" {
				r.logPlaybackEvent("STRM expired", "路径="+filePath, clientIP, entryName(selected), trace, "")
				r.redirectCDN(w, req, targetURL, fileName, nil)
				return nil
			}
			r.logger.Warn("到期提示视频重定向不可用，已拦截 STRM 播放",
				zap.String("user_id", expiredUID),
				zap.String("path", filePath))
			http.Error(w, "账号已到期，禁止播放", http.StatusForbidden)
			return nil
		}
		sourceKey := playbackSourceKey(filePath)
		forceRefresh := !r.hasPlaybackLeaseForSource(sourceKey, clientIP, userAgent) && r.shouldForceRefreshPlayback(clientIP, filePath, userAgent, req.Method, req.Header.Get("Range"))
		userKey := r.userKeyForRequestOrSource(req, filePath)
		if verifiedSTRMUID != "" {
			userKey = r.userKeyForEmbyUser(verifiedSTRMUID)
		}
		usedEntry, targetURL, dlHeader, trace, fileName, resolvedDriverType, accountName := r.redirectBy115Path(req.Context(), filePath, selected, clientIP, userKey, userAgent, forceRefresh)
		if targetURL == "" {
			debugLogf("[hexgate·302] %s 未能重定向 path=%s (%s)\n",
				time.Now().Format("15:04:05"), req.URL.Path, trace)
			r.logger.Warn("未能生成 STRM 直链重定向", zap.String("path", req.URL.Path), zap.String("reason", trace))
			http.Error(w, "无法解析 115 播放直链", http.StatusBadGateway)
			return nil
		}
		debugLogf("[hexgate·302] %s STRM 直链重定向 path=%s -> %s\n",
			time.Now().Format("15:04:05"), req.URL.Path, safeCDNURLForLog(targetURL))
		r.logger.Info("STRM 播放已 302 重定向至直链", zap.String("path", req.URL.Path))
		dlEntry := usedEntry
		if dlEntry == nil {
			dlEntry = selected
		}
		leaseAccount := firstNonEmptyString(accountName, entryName(dlEntry))
		if leaseAccount != "" && !r.acquireReadSlot(leaseAccount, sourceKey, clientIP, userAgent) {
			http.Error(w, "网盘账号并发播放路数已达上限，请稍后再试", http.StatusServiceUnavailable)
			return nil
		}
		if dlEntry != nil && shouldThrottlePlaybackRedirect(r, dlEntry, trace, sourceKey, clientIP, userAgent) {
			if dlEntry.downloadLimiter != nil {
				if err := dlEntry.downloadLimiter.Wait(req.Context()); err != nil {
					return err
				}
			}
		}
		if leaseAccount != "" {
			r.markPlaybackLease(leaseAccount, sourceKey, clientIP, userAgent)
		}
		r.logPlaybackEvent("STRM", "路径="+filePath, clientIP, firstNonEmptyString(entryName(dlEntry), leaseAccount), resolvedDriverType, accountName)
		r.redirectCDN(w, req, targetURL, fileName, dlHeader)
		return nil
	}

	return r.proxyEmbyOrNext(w, req, next)
}

var _ caddy.Module = (*Redir302)(nil)
var _ caddyhttp.MiddlewareHandler = (*Redir302)(nil)
var _ caddyfile.Unmarshaler = (*Redir302)(nil)
var _ caddy.Provisioner = (*Redir302)(nil)
var _ caddy.CleanerUpper = (*Redir302)(nil)
