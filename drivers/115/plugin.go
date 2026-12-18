package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115"
	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/models"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"
)

type poolDriverEntry struct {
	instanceID             string
	name                   string
	configName             string
	uid                    string
	cookie                 string
	driver                 *p115.Driver115
	cdnClient              *http.Client
	downloadInfoWithUAFunc func(ctx context.Context, pickCode, userAgent string) (*models.DownloadInfo, error)
}

func (e *poolDriverEntry) accountKey() string {
	if e == nil {
		return ""
	}
	if uid := strings.TrimSpace(e.uid); uid != "" {
		return "uid:" + uid
	}
	return strings.TrimSpace(e.name)
}

type poolGuestEntry struct {
	instanceID     string
	name           string
	configName     string
	uid            string
	cookie         string
	driver         *p115.Driver115
	cdnClient      *http.Client
	targetDirID    string
	cleanupEnabled bool
	cleanupLow     int
	cleanupHigh    int
}

func (g *poolGuestEntry) accountKey() string {
	if g == nil {
		return ""
	}
	if uid := strings.TrimSpace(g.uid); uid != "" {
		return "uid:" + uid
	}
	return strings.TrimSpace(g.name)
}

type Plugin115 struct {
	logger *zap.Logger
	state  *stateStore

	poolMu           sync.RWMutex
	driverEntries    []*poolDriverEntry
	guestEntries     []*poolGuestEntry
	personalGuests   map[string][]*poolGuestEntry // opaque UserKey -> sibling personal guest entries
	poolFingerprints map[string]struct{}
	pendingDisabled  []string

	cacheTTL           int
	stickyTTL          int
	transferMode       string
	instantTransferDir string
	coPlayCopy         bool
	coPlayCopyDir      string
	coPlaySessionTTL   int

	stickyMu        sync.RWMutex
	stickyMap       map[string]*stickyEntry
	accountLeaseMap sync.Map
	guestUseMu      sync.Mutex
	guestLastUsed   map[string]time.Time

	downloadCache          sync.Map
	downloadCacheLastClean atomic.Int64
	downloadCacheWrites    atomic.Int32
	downloadCacheCleaning  atomic.Bool
	lastIssuedURL          sync.Map
	pathFailureCache       sync.Map
	backgroundRefreshAt    sync.Map
	coPlayDirCache         sync.Map
	guestDirCache          sync.Map
	instantRedirectCache   sync.Map
	instantSourceCache     sync.Map
	instantSourceDLCache   sync.Map

	downloadGroup        singleflight.Group
	instantTransferGroup singleflight.Group

	coPlayMu       sync.Mutex
	guestCleanupMu sync.Mutex
	coPlaySessions map[string]*coPlaySession
	coPlayCopies   map[string]*coPlayCopyExpiry

	authMu       sync.Mutex
	authSessions map[string]*authFlowSession

	bgMu     sync.Mutex
	bgCtx    context.Context
	bgCancel context.CancelFunc
}

func NewPlugin115(stateDir string, logger *zap.Logger) *Plugin115 {
	if logger == nil {
		logger = zap.NewNop()
	}
	p := &Plugin115{
		logger:             logger,
		state:              newStateStore(stateDir),
		personalGuests:     make(map[string][]*poolGuestEntry),
		stickyMap:          make(map[string]*stickyEntry),
		guestLastUsed:      make(map[string]time.Time),
		coPlaySessions:     make(map[string]*coPlaySession),
		coPlayCopies:       make(map[string]*coPlayCopyExpiry),
		authSessions:       make(map[string]*authFlowSession),
		cacheTTL:           300,
		stickyTTL:          14400,
		transferMode:       "on",
		instantTransferDir: "/Hexgate",
		coPlayCopyDir:      defaultCoPlayCopyDir,
	}
	p115.SetCookieFailureHandler(func(accountName, reason string) {
		p.disableRuntimeCookieByAccount(accountName, reason)
	})
	p.startBackgroundLoop()
	return p
}

func (p *Plugin115) clearStickyMap() {
	p.stickyMu.Lock()
	p.stickyMap = make(map[string]*stickyEntry)
	p.stickyMu.Unlock()
}

func (p *Plugin115) backgroundContext() context.Context {
	p.bgMu.Lock()
	ctx := p.bgCtx
	p.bgMu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (p *Plugin115) SetStateDir(dir string) {
	if p.state != nil {
		p.state.SetStateDir(dir)
	}
}

func (p *Plugin115) Close() error {
	p.bgMu.Lock()
	cancel := p.bgCancel
	p.bgCancel = nil
	p.bgMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if p.state != nil {
		p.state.Flush()
	}
	return nil
}

func (p *Plugin115) startBackgroundLoop() {
	p.bgMu.Lock()
	if p.bgCancel != nil {
		p.bgMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.bgCtx = ctx
	p.bgCancel = cancel
	p.bgMu.Unlock()

	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				now := time.Now()
				p.cleanExpiredSticky()
				p.cleanDownloadCache(now)
				p.cleanLastIssuedDownloadURLs(now)
				p.cleanPathFailureCache(now)
				p.cleanExpiredCoPlayCopies(ctx)
				p.cleanGuestPoolBySpace(ctx)
				if p.state != nil {
					p.state.Flush()
				}
			}
		}
	}()
}

func (p *Plugin115) Manifest() vfsplugin.Manifest {
	return vfsplugin.Manifest{
		ID:          string(vfsplugin.Kind115),
		Category:    vfsplugin.CategoryStorage,
		DisplayName: "115 网盘",
		Version:     "0.1.0",
		APIVersion:  vfsplugin.APIVersion,
		Capabilities: []vfsplugin.Capability{
			vfsplugin.CapVFSRead,
			vfsplugin.CapVFSWrite,
			vfsplugin.CapTreeExport,
			vfsplugin.CapSearch,
			vfsplugin.CapUploadStream,
			vfsplugin.CapSpaceInfo,
			vfsplugin.CapStreamResolve,
			vfsplugin.CapRapidUpload,
			vfsplugin.CapShareTransfer,
			vfsplugin.CapOfflineDownload,
			vfsplugin.CapPlaybackLease,
			vfsplugin.CapPickCodeLookup,
		},
		AuthFlows: []vfsplugin.AuthFlowSpec{
			{ID: "cookie_qrcode", Title: "115 App 扫码登录", Kind: "qrcode"},
			{ID: "open_qrcode", Title: "115 开放平台扫码登录", Kind: "qrcode"},
			{ID: "open_oauth", Title: "115 开放平台 OAuth 授权", Kind: "oauth"},
		},
		Actions: []vfsplugin.ActionSpec{
			{ID: "signin", Title: "每日签到", Description: "执行当前 115 Cookie 账号每日签到"},
			{ID: "account_info", Title: "查询账号信息", Description: "查询 115 账号 VIP 到期与容量信息"},
			{
				ID:          "share_list",
				Title:       "115 分享目录列表",
				Description: "递归读取 115 分享链接中的文件清单供精准选集转存",
				InputSchema: vfsplugin.SchemaForm{
					Fields: []vfsplugin.SchemaField{
						{Key: "link", Label: "分享链接", Type: "text", Required: true, Placeholder: "https://115.com/s/xxxx?password=yyyy"},
					},
				},
			},
			{
				ID:          "share_transfer",
				Title:       "115 分享链接转存",
				Description: "解析 115 分享链接并转存至指定网盘目录",
				InputSchema: vfsplugin.SchemaForm{
					Fields: []vfsplugin.SchemaField{
						{Key: "link", Label: "分享链接", Type: "text", Required: true, Placeholder: "https://115.com/s/xxxx?password=yyyy"},
						{Key: "save_path", Label: "保存路径", Type: "text", Required: true, Placeholder: "/待整理"},
					},
				},
			},
			{
				ID:          "offline_add",
				Title:       "添加离线下载",
				Description: "向当前 115 账号提交磁力或 HTTP 离线任务",
				InputSchema: vfsplugin.SchemaForm{
					Fields: []vfsplugin.SchemaField{
						{Key: "urls", Label: "下载链接", Type: "text", Required: true, Placeholder: "支持换行分隔多个链接"},
						{Key: "dir_id", Label: "目标目录 ID", Type: "text", Default: "0"},
					},
				},
			},
		},
		DefaultPolicy: &vfsplugin.HostPolicyDefaults{
			APIQPS:        1,
			DownloadQPS:   1,
			MaxConcurrent: 3,
		},
		ConfigSchema: vfsplugin.SchemaForm{
			Fields: []vfsplugin.SchemaField{
				{
					Key:     "auth_mode",
					Label:   "认证方式",
					Type:    "select",
					Default: "cookie",
					Options: []string{"cookie", "open115"},
					Help:    "cookie=115 App Cookie，open115=115 开放平台 OAuth/扫码",
				},
				{
					Key:     "role",
					Label:   "账号角色",
					Type:    "select",
					Default: "main",
					Options: []string{"main", "guest", "personal"},
					Help:    "main=主号池, guest=公共游客秒传池, personal=个人专属小号",
				},
				{
					Key:         "cookie",
					Label:       "115 Cookie",
					Type:        "password",
					Placeholder: "UID=...; CID=...; SEID=...; KID=...",
				},
				{
					Key:         "refresh_token",
					Label:       "开放平台 Refresh Token（open115 模式）",
					Type:        "password",
					Placeholder: "开放平台 OAuth 授权后自动回填",
				},
				{
					Key:         "proxy",
					Label:       "网络代理（可选）",
					Type:        "text",
					Placeholder: "http://127.0.0.1:7890",
				},
			},
		},
	}
}

func (p *Plugin115) BuildInstance(_ context.Context, cfg vfsplugin.InstanceConfig) (vfsplugin.Instance, error) {
	return newInstance115(p, cfg)
}

func poolAccountFingerprint(scope, name, cookie string) string {
	return strings.Join([]string{scope, strings.TrimSpace(name), strings.TrimSpace(cookie)}, "\x00")
}

func (p *Plugin115) SyncStreamPool(_ context.Context, cfg vfsplugin.StreamPoolConfig) error {
	var (
		newDrivers       []*poolDriverEntry
		newGuests        []*poolGuestEntry
		personalByInst   = make(map[string]*poolGuestEntry)
		newPersonal      = make(map[string][]*poolGuestEntry)
		nextFingerprints = make(map[string]struct{})
		disabledDetected []string
		skipLoginCheck   = false
	)
	if cfg.Extra != nil {
		skipLoginCheck, _ = cfg.Extra["skip_login_check"].(bool)
	}
	poolDailyBudget := extraInt(cfg.Extra, "daily_budget")

	if len(cfg.SeedPickCodes) > 0 && p.state != nil {
		p.state.SeedPickCodes(cfg.SeedPickCodes)
	}

	for _, instCfg := range cfg.Instances {
		if !instCfg.Enabled {
			continue
		}
		cookie := extractCookie(instCfg)
		if cookie == "" {
			continue
		}
		role := extractRole(instCfg)
		name := strings.TrimSpace(instCfg.Name)
		if name == "" {
			name = instCfg.ID
		}
		d := &p115.Driver115{}
		d.SetAccountName(name)
		if proxy := extraString(instCfg.Extra, "proxy"); proxy != "" {
			d.SetProxy(proxy)
		}
		quotaKey := p115.QuotaKeyForCookie(cookie, name)
		if budget := extraInt(instCfg.Extra, "daily_budget"); budget > 0 {
			p115.SetAccountDailyBudget(quotaKey, budget)
		} else if poolDailyBudget > 0 {
			p115.SetAccountDailyBudget(quotaKey, poolDailyBudget)
		}
		if qps := extraFloat(instCfg.Extra, "download_qps"); qps > 0 {
			d.SetQPS(qps)
		} else if qps := extraFloat(instCfg.Extra, "qps"); qps > 0 {
			d.SetQPS(qps)
		} else if poolQPS := extraFloat(cfg.Extra, "download_qps"); poolQPS > 0 {
			d.SetQPS(poolQPS)
		}
		raw, _ := json.Marshal(map[string]string{"cookie": cookie})
		if err := d.FromJSON(raw); err != nil {
			if is115SecurityBlockFailure(err) {
				disabledDetected = append(disabledDetected, firstNonEmptyString(instCfg.ID, name))
			}
			continue
		}
		if skipLoginCheck || extraBool(instCfg.Extra, "skip_login_check") {
			d.InitClients(cookie)
		} else {
			if err := d.LoginCheck(); err != nil {
				if is115SecurityBlockFailure(err) {
					disabledDetected = append(disabledDetected, firstNonEmptyString(instCfg.ID, name))
				}
				continue
			}
		}

		entryUID := p115.NormalizeCookieUID(cookie)
		if entryUID == "" {
			entryUID = p115.NormalizeCookieUID(d.GetUserID())
		}
		cdnCli := newCDNHTTPClient(cookie, extraString(instCfg.Extra, "proxy"))
		switch role {
		case "guest":
			fp := poolAccountFingerprint("guest", name, cookie)
			nextFingerprints[fp] = struct{}{}
			newGuests = append(newGuests, &poolGuestEntry{
				instanceID:     instCfg.ID,
				name:           name,
				configName:     instCfg.Name,
				uid:            entryUID,
				cookie:         cookie,
				driver:         d,
				cdnClient:      cdnCli,
				targetDirID:    "0",
				cleanupEnabled: extraBool(instCfg.Extra, "guest_cleanup_enabled"),
				cleanupLow:     extraInt(instCfg.Extra, "guest_cleanup_low"),
				cleanupHigh:    extraInt(instCfg.Extra, "guest_cleanup_high"),
			})
		case "personal":
			fp := poolAccountFingerprint("personal", name, cookie)
			nextFingerprints[fp] = struct{}{}
			g := &poolGuestEntry{
				instanceID:     instCfg.ID,
				name:           "personal:" + name,
				configName:     instCfg.Name,
				uid:            entryUID,
				cookie:         cookie,
				driver:         d,
				cdnClient:      cdnCli,
				targetDirID:    "0",
				cleanupEnabled: extraBool(instCfg.Extra, "guest_cleanup_enabled"),
				cleanupLow:     extraInt(instCfg.Extra, "guest_cleanup_low"),
				cleanupHigh:    extraInt(instCfg.Extra, "guest_cleanup_high"),
			}
			if instCfg.ID != "" {
				personalByInst[instCfg.ID] = g
			}
			if name != "" {
				personalByInst[name] = g
			}
		default:
			fp := poolAccountFingerprint("main", name, cookie)
			nextFingerprints[fp] = struct{}{}
			entryName := d.GetAccountName()
			if entryName == "" {
				entryName = name
			}
			newDrivers = append(newDrivers, &poolDriverEntry{
				instanceID: instCfg.ID,
				name:       entryName,
				configName: instCfg.Name,
				uid:        entryUID,
				cookie:     cookie,
				driver:     d,
				cdnClient:  cdnCli,
			})
		}
	}

	appendPersonalTarget := func(userKey, targetInst string) {
		userKey = strings.TrimSpace(userKey)
		targetInst = strings.TrimSpace(targetInst)
		if userKey == "" || targetInst == "" {
			return
		}
		g := personalByInst[targetInst]
		if g == nil {
			return
		}
		for _, existing := range newPersonal[userKey] {
			if existing == g {
				return
			}
		}
		newPersonal[userKey] = append(newPersonal[userKey], g)
	}
	for userKey, targets := range cfg.UserKeyGroups {
		for _, targetInst := range targets {
			appendPersonalTarget(userKey, targetInst)
		}
	}
	for userKey, targetInst := range cfg.UserKeyMap {
		appendPersonalTarget(userKey, targetInst)
	}

	p.poolMu.Lock()
	oldDrivers := p.driverEntries
	oldGuests := p.guestEntries
	oldPersonal := p.personalGuests
	oldFingerprints := p.poolFingerprints

	p.driverEntries = newDrivers
	p.guestEntries = newGuests
	p.personalGuests = newPersonal
	p.poolFingerprints = nextFingerprints

	if cfg.CacheTTLSec > 0 {
		p.cacheTTL = cfg.CacheTTLSec
	} else if p.cacheTTL <= 0 {
		p.cacheTTL = 300
	}
	if cfg.StickyTTLSec > 0 {
		p.stickyTTL = cfg.StickyTTLSec
	} else if p.stickyTTL <= 0 {
		p.stickyTTL = 14400
	}
	if mode := strings.TrimSpace(cfg.TransferMode); mode != "" {
		p.transferMode = mode
	} else if p.transferMode == "" {
		p.transferMode = "on"
	}
	if dir := strings.TrimSpace(cfg.InstantTransferDir); dir != "" {
		p.instantTransferDir = dir
	} else if p.instantTransferDir == "" {
		p.instantTransferDir = "/Hexgate"
	}
	p.coPlayCopy = cfg.CoPlayCopy
	if dir := strings.TrimSpace(cfg.CoPlayCopyDir); dir != "" {
		p.coPlayCopyDir = dir
	} else if p.coPlayCopyDir == "" {
		p.coPlayCopyDir = defaultCoPlayCopyDir
	}
	if cfg.CoPlaySessionTTL > 0 {
		p.coPlaySessionTTL = cfg.CoPlaySessionTTL
	} else if p.coPlaySessionTTL <= 0 {
		p.coPlaySessionTTL = p.stickyTTL
	}
	for _, id := range disabledDetected {
		p.recordDisabledLocked(id)
	}
	p.poolMu.Unlock()

	p.guestUseMu.Lock()
	p.guestLastUsed = make(map[string]time.Time)
	p.guestUseMu.Unlock()
	p.clearStickyMap()

	if oldFingerprints != nil {
		for _, old := range oldDrivers {
			if old == nil {
				continue
			}
			fp := poolAccountFingerprint("main", firstNonEmptyString(old.configName, old.name), old.cookie)
			if _, ok := nextFingerprints[fp]; !ok {
				p.purgeDownloadCachesForAccount(old.name)
			}
		}
		for _, old := range oldGuests {
			if old == nil {
				continue
			}
			fp := poolAccountFingerprint("guest", firstNonEmptyString(old.configName, old.name), old.cookie)
			if _, ok := nextFingerprints[fp]; !ok {
				p.purgeDownloadCachesForAccount(old.name)
			}
		}
		seenOldPersonal := make(map[*poolGuestEntry]struct{}, len(oldPersonal))
		for _, group := range oldPersonal {
			for _, old := range group {
				if old == nil {
					continue
				}
				if _, dup := seenOldPersonal[old]; dup {
					continue
				}
				seenOldPersonal[old] = struct{}{}
				fp := poolAccountFingerprint("personal", firstNonEmptyString(old.configName, old.name), old.cookie)
				if _, ok := nextFingerprints[fp]; !ok {
					p.purgeDownloadCachesForAccount(old.name)
				}
			}
		}
	}
	closePoolEntries(oldDrivers, oldGuests, oldPersonal)
	return nil
}

func closeHTTPClientIdle(c *http.Client) {
	if c == nil {
		return
	}
	if tr, ok := c.Transport.(*http.Transport); ok && tr != nil {
		tr.CloseIdleConnections()
	}
}

func closePoolEntries(drivers []*poolDriverEntry, guests []*poolGuestEntry, personal map[string][]*poolGuestEntry) {
	for _, d := range drivers {
		if d == nil {
			continue
		}
		if d.driver != nil {
			_ = d.driver.Close()
		}
		closeHTTPClientIdle(d.cdnClient)
	}
	for _, g := range guests {
		if g == nil {
			continue
		}
		if g.driver != nil {
			_ = g.driver.Close()
		}
		closeHTTPClientIdle(g.cdnClient)
	}
	seen := make(map[*poolGuestEntry]struct{}, len(personal))
	for _, group := range personal {
		for _, g := range group {
			if g == nil {
				continue
			}
			if _, dup := seen[g]; dup {
				continue
			}
			seen[g] = struct{}{}
			if g.driver != nil {
				_ = g.driver.Close()
			}
			closeHTTPClientIdle(g.cdnClient)
		}
	}
}

func (p *Plugin115) ResolvePoolStream(ctx context.Context, req vfsplugin.StreamRequest) (*vfsplugin.StreamResolution, error) {
	selected := p.findDriverEntry(req.InstanceID)
	if selected == nil {
		selected = p.pickDriverByIP(req.ClientIP)
	}
	personalGuests := p.pickGuestsForUserKey(req.UserKey)
	userAgent := normalizeUserAgent(req.UserAgent)

	pickCode := strings.TrimSpace(req.PickCode)
	sourceRef := strings.TrimSpace(req.Ref)
	if pickCode == "" {
		if pc, ok := cutPickCodeRef(sourceRef); ok {
			pickCode = pc
		}
	}
	if pickCode != "" && sourceRef == "" {
		sourceRef = pickCodeRefPrefix + pickCode
	}

	if p.shouldUseInstantTransfer() && selected != nil {
		targetGuests := p.instantTransferTargetGuests(personalGuests...)
		if len(targetGuests) > 0 {
			adapterSource := sourceRef
			filename := filepathBaseForTransfer(adapterSource)
			if pickCode != "" {
				adapterSource = pickCodeRefPrefix + pickCode
				filename = ""
			}
			res, itErr := p.getRedirectUrlByInstantTransfer(ctx, selected.name, targetGuests, adapterSource, filename, userAgent, req.ForceRefresh)
			if itErr == nil && res != nil && res.targetURL != "" {
				return &vfsplugin.StreamResolution{
					URL:               res.targetURL,
					FileName:          res.fileName,
					Ref:               firstNonEmptyString(pickCode, clean115Path(sourceRef)),
					Header:            res.header,
					Mode:              vfsplugin.StreamModeRedirect,
					Account:           res.accountName,
					DriverType:        "instant_transfer",
					CacheHit:          res.cacheHit,
					Trace:             res.trace,
					DisabledInstances: p.drainDisabledInstances(),
				}, nil
			}
			if itErr != nil {
				log.Printf("[hexgate·115] 访客秒传至主池失败，改用主账号「%s」直链（来源 %s）：%v", selected.name, adapterSource, itErr)
			}
		}
	}

	var resolved *redirectResolveResult
	if pickCode != "" {
		resolved = p.redirectBy115PickCode(ctx, pickCode, selected, userAgent, req.ForceRefresh)
	} else {
		cleanPath := clean115Path(sourceRef)
		resolved = p.redirectBy115Path(ctx, cleanPath, selected, req.ClientIP, userAgent, req.ForceRefresh)
	}

	disabled := p.drainDisabledInstances()
	if resolved == nil || resolved.url == "" {
		trace := "not found in 115"
		if resolved != nil && resolved.trace != "" {
			trace = resolved.trace
		}
		if len(disabled) > 0 {
			pe := vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "115 resolve stream failed (%s)", trace)
			pe.Details = map[string]any{"disabled_instances": disabled}
			return nil, pe
		}
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "115 resolve stream failed (%s)", trace)
	}

	ttlSec := int(p.downloadCacheTTL(resolved.url, time.Now()).Seconds())
	return &vfsplugin.StreamResolution{
		URL:               resolved.url,
		FileName:          resolved.fileName,
		Ref:               firstNonEmptyString(pickCode, resolved.pickCode, clean115Path(sourceRef)),
		Header:            resolved.header,
		Mode:              vfsplugin.StreamModeRedirect,
		CacheTTLSec:       ttlSec,
		Account:           firstNonEmptyString(resolved.accountName, entryNameOf(resolved.entry), entryNameOf(selected)),
		DriverType:        firstNonEmptyString(resolved.driverType, "cookie"),
		CacheHit:          resolved.cacheHit,
		Trace:             resolved.trace,
		DisabledInstances: disabled,
	}, nil
}

func (p *Plugin115) InvalidateStreamCache(_ context.Context, req vfsplugin.StreamInvalidateRequest) (*vfsplugin.StreamInvalidateResponse, error) {
	removed := 0
	switch {
	case req.All:
		removed = p.purgeAllDownloadCaches()
	case strings.TrimSpace(req.AccountName) != "":
		removed = p.purgeDownloadCachesForAccount(req.AccountName)
	default:
		if pc := strings.TrimSpace(req.PickCode); pc != "" {
			removed += p.purgeDownloadCachesForPickCode(pc)
		}
		if ref := strings.TrimSpace(req.Ref); ref != "" {
			removed += p.purgeDownloadCachesForPath(ref)
		}
		if removed == 0 && strings.TrimSpace(req.PickCode) == "" && strings.TrimSpace(req.Ref) == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "pickcode, ref, account_name or all is required")
		}
	}
	return &vfsplugin.StreamInvalidateResponse{
		Removed: removed,
		Status:  "ok",
	}, nil
}

func (p *Plugin115) TouchStreamLease(_ context.Context, req vfsplugin.StreamLeaseRequest) (*vfsplugin.StreamLeaseResponse, error) {
	ttl := time.Duration(req.TTLSec) * time.Second
	if ttl <= 0 {
		ttl = playbackLeaseTTL
	}
	exp := p.markPlaybackLease(req.Account, req.SourceKey, req.ClientIP, req.UserAgent, ttl)
	var expUnix int64
	if !exp.IsZero() {
		expUnix = exp.Unix()
	}
	return &vfsplugin.StreamLeaseResponse{
		OK:        true,
		ExpiresAt: expUnix,
		Account:   req.Account,
	}, nil
}

func filepathBaseForTransfer(source string) string {
	if _, ok := cutPickCodeRef(source); ok {
		return ""
	}
	idx := strings.LastIndex(source, "/")
	if idx >= 0 {
		return source[idx+1:]
	}
	return source
}

func entryNameOf(e *poolDriverEntry) string {
	if e == nil {
		return ""
	}
	return e.name
}

var (
	_ vfsplugin.Plugin               = (*Plugin115)(nil)
	_ vfsplugin.StreamPoolPlugin     = (*Plugin115)(nil)
	_ vfsplugin.AuthFlowProvider     = (*Plugin115)(nil)
	_ vfsplugin.PluginActionExecutor = (*Plugin115)(nil)
)
