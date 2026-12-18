package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"
	"golang.org/x/time/rate"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/pluginhost"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

func configurePluginHostForConfigFile(configFile string) {
	if testing.Testing() || strings.TrimSpace(configFile) == "" {
		return
	}
	if strings.TrimSpace(os.Getenv("HEXGATE_PLUGIN_RUN_DIR")) != "" ||
		strings.TrimSpace(os.Getenv("HEXGATE_PLUGIN_SOCKETS_FILE")) != "" {
		return
	}
	cfgDir := filepath.Dir(configFile)
	pluginhost.Default().Configure(pluginhost.Options{
		RunDir:      filepath.Join(cfgDir, "run", "plugins"),
		StateDir:    filepath.Join(cfgDir, "plugins", "state"),
		SocketsFile: filepath.Join(cfgDir, "run", "plugin_sockets.json"),
	})
}

func (r *Redir302) loadConfigFromFile(force bool) (*gcfg.Config, error) {
	if r.ConfigFile == "" {
		return nil, nil
	}

	stat, err := os.Stat(r.ConfigFile)
	if err != nil {
		return nil, err
	}

	r.configMu.Lock()
	if !force && !r.configModTime.IsZero() && !stat.ModTime().After(r.configModTime) {
		r.configMu.Unlock()
		return nil, nil
	}
	r.configMu.Unlock()

	cfg, err := gcfg.Load(r.ConfigFile)
	if err != nil {
		return nil, err
	}

	r.configMu.Lock()
	r.configModTime = stat.ModTime()
	previousDrivers := r.snapshotDriverEntries()
	previousPoolCfg := r.poolCfg
	r.applyConfigValues(cfg)
	r.rebuildDriversFromConfig(cfg)
	if purged := r.purgeCachesForConfigCookieChanges(cfg, previousDrivers, previousPoolCfg); purged > 0 && r.logger != nil {
		r.logger.Info("配置重载后已清理失效直链缓存", zap.Int("entries", purged))
	}
	r.configMu.Unlock()

	return cfg, nil
}

func (r *Redir302) applyConfigValues(cfg *gcfg.Config) {
	if cfg == nil {
		return
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if !r.LockEmbyConfig {
		r.EmbyURL = strings.TrimSpace(cfg.Emby.URL)
		r.EmbyAPIKey = strings.TrimSpace(cfg.Emby.APIKey)
	}
	r.PlaybackPreheat = cfg.Emby.IsPlaybackPreheatEnabled()
	r.DetailPreheat = cfg.Emby.IsDetailPreheatEnabled()
	r.DetailPreheatDelayMs = cfg.Emby.EffectiveDetailPreheatDelayMs()
	segEnabled := cfg.Emby.MediaSegments.IsEnabled()
	r.MediaSegmentsEnabled = &segEnabled
	r.MediaSegmentsMergeChapters = cfg.Emby.MediaSegments.MergeChapters
	if !r.LockStandardSTRMHost {
		r.StandardSTRMHost = standardSTRMHost(cfg.System.Host)
	}
	if r.CacheTTL <= 0 {
		r.CacheTTL = cfg.Cookies.CacheTTL
	}
	if r.StickyTTL <= 0 {
		r.StickyTTL = cfg.Cookies.StickyTTL
	}
	r.CoPlayCopy = cfg.Cookies.CoPlayCopyEnabled
	if strings.TrimSpace(cfg.Cookies.CoPlayCopyDir) != "" {
		r.CoPlayCopyDir = cfg.Cookies.CoPlayCopyDir
	} else if r.CoPlayCopyDir == "" {
		r.CoPlayCopyDir = defaultCoPlayCopyDir
	}
	if cfg.Cookies.CoPlaySessionTTL > 0 {
		r.CoPlaySessionTTL = cfg.Cookies.CoPlaySessionTTL
	} else if r.CoPlaySessionTTL <= 0 {
		r.CoPlaySessionTTL = r.StickyTTL
	}
	r.TransferMode = strings.TrimSpace(cfg.Cookies.TransferMode)
	if r.TransferMode == "" {
		r.TransferMode = "on"
	}
	r.ensureReadSlotGuard().SetMaxSlots(cfg.Cookies.MaxReadSlots)
	r.InstantTransferDir = strings.TrimSpace(cfg.Cookies.InstantTransferDir)
	if r.InstantTransferDir == "" {
		r.InstantTransferDir = "/Hexgate"
	}
}

func opaqueUserKey(userID string) string {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("hexgate-user:" + userID))
	return "uk_" + hex.EncodeToString(sum[:8])
}

func instanceDownloadLimiter(policyQPS, fallbackQPS float64) *rate.Limiter {
	qps := policyQPS
	if qps <= 0 {
		qps = fallbackQPS
	}
	if qps <= 0 {
		return nil
	}
	return rate.NewLimiter(rate.Limit(qps), 1)
}

func toPluginInstanceConfig(inst gcfg.PluginInstance) vfsplugin.InstanceConfig {
	return vfsplugin.InstanceConfig{
		ID:          inst.ID,
		Name:        inst.Name,
		Type:        pluginhost.NormalizePluginType(inst.Type),
		Enabled:     inst.Enabled,
		BaseURL:     inst.BaseURL,
		RootPath:    inst.RootPath,
		Username:    inst.Username,
		Password:    inst.Password,
		Token:       inst.Token,
		StreamMode:  inst.StreamMode,
		InsecureTLS: inst.InsecureTLS,
		Extra:       inst.Extra,
	}
}

func boundUserIDs(bound []gcfg.BoundEmbyUser) []string {
	out := make([]string, 0, len(bound))
	for _, b := range bound {
		if id := strings.TrimSpace(b.ID); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func (r *Redir302) rebuildDriversFromConfig(cfg *gcfg.Config) bool {
	if cfg == nil {
		return false
	}

	downloadQPS := cfg.Cookies.DownloadQPS
	var (
		driverEntries     []*driverEntry
		storageEntries    []*driverEntry
		poolInstances     []vfsplugin.InstanceConfig
		seenPoolNames     = make(map[string]struct{})
		userKeyMap        = make(map[string]string)   // embyUserID -> opaque userKey
		poolUserKeyMap    = make(map[string]string)   // opaque userKey -> primary target instance ID (legacy compat)
		poolUserKeyGroups = make(map[string][]string) // opaque userKey -> all sibling target instance IDs
	)

	addPoolUserKeyTarget := func(uk, targetID string) {
		if uk == "" || targetID == "" {
			return
		}
		if poolUserKeyMap[uk] == "" {
			poolUserKeyMap[uk] = targetID
		}
		for _, existing := range poolUserKeyGroups[uk] {
			if existing == targetID {
				return
			}
		}
		poolUserKeyGroups[uk] = append(poolUserKeyGroups[uk], targetID)
	}

	// 1. Unified Plugins.Instances (115 + custom webdav/openlist/etc.)
	for _, inst := range cfg.ActivePluginInstances() {
		ptype := gcfg.NormalizePluginStorageType(inst.Type)
		if ptype == "115" {
			role := strings.ToLower(strings.TrimSpace(inst.HostPolicy.Role))
			if role == "" && inst.Extra != nil {
				role, _ = inst.Extra["role"].(string)
				role = strings.ToLower(strings.TrimSpace(role))
			}
			poolCfg := toPluginInstanceConfig(inst)
			if poolCfg.Extra == nil {
				poolCfg.Extra = map[string]any{}
			}
			if role != "" {
				poolCfg.Extra["role"] = role
			}
			poolInstances = append(poolInstances, poolCfg)
			seenPoolNames[strings.TrimSpace(inst.Name)] = struct{}{}

			if role == "personal" {
				for _, uid := range boundUserIDs(inst.HostPolicy.BoundEmbyUsers) {
					uk := opaqueUserKey(uid)
					userKeyMap[uid] = uk
					addPoolUserKeyTarget(uk, inst.ID)
				}
				continue
			}
			if role == "guest" {
				continue
			}

			driverEntries = append(driverEntries, &driverEntry{
				instanceID:      inst.ID,
				name:            strings.TrimSpace(inst.Name),
				configName:      strings.TrimSpace(inst.Name),
				cookie:          firstNonEmptyString(inst.Token, stringFromMap(inst.Extra, "cookie")),
				downloadLimiter: instanceDownloadLimiter(inst.HostPolicy.DownloadQPS, downloadQPS),
				boundEmbyUsers:  boundUserIDs(inst.HostPolicy.BoundEmbyUsers),
				loadBalance:     inst.HostPolicy.LoadBalanceEnabled,
				priority:        inst.HostPolicy.Priority,
			})
			continue
		}

		drv, err := pluginhost.NewRemoteVFSDriverWithPolicy(pluginhost.Default(), toPluginInstanceConfig(inst), pluginhost.HostPolicy{
			APIQPS:        inst.HostPolicy.QPS,
			DownloadQPS:   inst.HostPolicy.DownloadQPS,
			MaxConcurrent: inst.HostPolicy.MaxConcurrent,
		})
		if err != nil {
			if r.logger != nil {
				r.logger.Warn("初始化自定义网盘存储驱动失败", zap.String("name", inst.Name), zap.String("type", inst.Type), zap.Error(err))
			}
			continue
		}
		storageEntries = append(storageEntries, &driverEntry{
			vfsDriver:       drv,
			instanceID:      inst.ID,
			name:            strings.TrimSpace(inst.Name),
			configName:      strings.TrimSpace(inst.Name),
			downloadLimiter: instanceDownloadLimiter(inst.HostPolicy.DownloadQPS, downloadQPS),
			boundEmbyUsers:  boundUserIDs(inst.HostPolicy.BoundEmbyUsers),
			loadBalance:     inst.HostPolicy.LoadBalanceEnabled,
			priority:        inst.HostPolicy.Priority,
		})
		if r.logger != nil {
			r.logger.Info("已加载自定义网盘存储驱动", zap.String("name", inst.Name), zap.String("type", inst.Type))
		}
	}

	// 2. Legacy 115 MainCookies / GuestCookies / PersonalGuestCookies
	// 使用配置原始下标 i 与统一默认前缀，保证 loadConfig 与 disableInstanceRefs 100% 对齐，
	// 并对重名 Cookie 自动消重入池而非静默丢弃。
	for i := range cfg.Cookies.MainCookies {
		ce := cfg.Cookies.MainCookies[i]
		if !ce.Enabled || strings.TrimSpace(ce.Cookie) == "" {
			continue
		}
		baseName := cookieEntryDisplayName(ce.Name, defaultMainCookiePrefix, i)
		name := uniquePoolName(baseName, seenPoolNames, i)
		id := fmt.Sprintf("legacy-main-%d-%s", i, name)
		poolInstances = append(poolInstances, vfsplugin.InstanceConfig{
			ID:      id,
			Name:    name,
			Type:    "115",
			Enabled: true,
			Token:   ce.Cookie,
			Extra:   map[string]any{"role": "main"},
		})
		driverEntries = append(driverEntries, &driverEntry{
			instanceID:      id,
			name:            name,
			configName:      ce.Name,
			cookie:          ce.Cookie,
			downloadLimiter: instanceDownloadLimiter(0, downloadQPS),
			boundEmbyUsers:  boundUserIDs(ce.BoundEmbyUsers),
			loadBalance:     ce.LoadBalanceEnabled,
		})
	}

	for i := range cfg.Cookies.GuestCookies {
		ge := cfg.Cookies.GuestCookies[i]
		if !ge.Enabled || strings.TrimSpace(ge.Cookie) == "" || !ge.LoadBalanceEnabled {
			continue
		}
		baseName := cookieEntryDisplayName(ge.Name, defaultGuestCookiePrefix, i)
		name := uniquePoolName(baseName, seenPoolNames, i)
		id := fmt.Sprintf("legacy-guest-%d-%s", i, name)
		poolInstances = append(poolInstances, vfsplugin.InstanceConfig{
			ID:      id,
			Name:    name,
			Type:    "115",
			Enabled: true,
			Token:   ge.Cookie,
			Extra: map[string]any{
				"role":                  "guest",
				"guest_cleanup_enabled": ge.GuestCleanupEnabled,
				"guest_cleanup_low":     ge.GuestCleanupLow,
				"guest_cleanup_high":    ge.GuestCleanupHigh,
			},
		})
	}

	for i := range cfg.Cookies.GuestCookies {
		ge := cfg.Cookies.GuestCookies[i]
		if !ge.Enabled || strings.TrimSpace(ge.Cookie) == "" {
			continue
		}
		userIDs := ge.PersonalTransferUserIDs()
		if len(userIDs) == 0 {
			continue
		}
		baseName := cookieEntryDisplayName(ge.Name, defaultPersonalCookiePrefix, i)
		name := uniquePoolName(baseName, seenPoolNames, i)
		id := fmt.Sprintf("legacy-personal-%d-%s", i, name)
		poolInstances = append(poolInstances, vfsplugin.InstanceConfig{
			ID:      id,
			Name:    name,
			Type:    "115",
			Enabled: true,
			Token:   ge.Cookie,
			Extra: map[string]any{
				"role":                  "personal",
				"guest_cleanup_enabled": ge.GuestCleanupEnabled,
				"guest_cleanup_low":     ge.GuestCleanupLow,
				"guest_cleanup_high":    ge.GuestCleanupHigh,
			},
		})
		for _, userID := range userIDs {
			uk := opaqueUserKey(userID)
			userKeyMap[userID] = uk
			addPoolUserKeyTarget(uk, id)
		}
	}

	poolExtra := map[string]any{}
	if cfg.Cookies.DailyBudget > 0 {
		poolExtra["daily_budget"] = cfg.Cookies.DailyBudget
	}
	if cfg.Cookies.DownloadQPS > 0 {
		poolExtra["download_qps"] = cfg.Cookies.DownloadQPS
	}
	seedPickCodes := r.snapshotPickCodes(50000)

	poolCfg := &vfsplugin.StreamPoolConfig{
		Instances:          poolInstances,
		CacheTTLSec:        cfg.Cookies.CacheTTL,
		StickyTTLSec:       cfg.Cookies.StickyTTL,
		TransferMode:       cfg.Cookies.TransferMode,
		InstantTransferDir: cfg.Cookies.InstantTransferDir,
		CoPlayCopy:         cfg.Cookies.CoPlayCopyEnabled,
		CoPlayCopyDir:      cfg.Cookies.CoPlayCopyDir,
		CoPlaySessionTTL:   cfg.Cookies.CoPlaySessionTTL,
		UserKeyMap:         poolUserKeyMap,
		UserKeyGroups:      poolUserKeyGroups,
		SeedPickCodes:      seedPickCodes,
		Extra:              poolExtra,
	}

	var nextCDN *http.Client
	if len(driverEntries) > 0 && driverEntries[0].cookie != "" {
		nextCDN = newCDNHTTPClient(driverEntries[0].cookie, "")
	} else if len(storageEntries) > 0 && storageEntries[0].vfsDriver != nil {
		nextCDN = storageEntries[0].vfsDriver.CDNClient()
	}

	r.stateMu.Lock()
	oldCDN := r.cdnClient
	r.driverEntries = driverEntries
	r.storageEntries = storageEntries
	r.userKeyMap = userKeyMap
	r.userAccountsLoadedAt = time.Now()
	r.cdnClient = nextCDN
	r.stateMu.Unlock()
	if oldCDN != nil && oldCDN != nextCDN {
		closeClientIdleConnections(oldCDN)
	}

	r.poolCfg = poolCfg
	r.poolSyncMu.Lock()
	r.poolSynced = false
	r.poolSyncedSock = ""
	r.poolSyncedBootID = ""
	r.poolSyncMu.Unlock()

	r.clearStickyMap()
	return false
}

func (r *Redir302) clearStickyMap() {
	r.stickyMap.Range(func(k, _ any) bool {
		r.stickyMap.Delete(k)
		return true
	})
}

func (r *Redir302) snapshotDriverEntries() []*driverEntry {
	if r == nil {
		return nil
	}
	r.stateMu.RLock()
	out := r.driverEntries
	r.stateMu.RUnlock()
	return out
}

func (r *Redir302) snapshotStorageEntries() []*driverEntry {
	if r == nil {
		return nil
	}
	r.stateMu.RLock()
	out := r.storageEntries
	r.stateMu.RUnlock()
	return out
}

func (r *Redir302) snapshotPickCodes(limit int) map[string]string {
	if r == nil {
		return nil
	}
	out := make(map[string]string)
	r.pathPickCodeCache.Range(func(k, v any) bool {
		if limit > 0 && len(out) >= limit {
			return false
		}
		ks, ok1 := k.(string)
		vs, ok2 := v.(string)
		if ok1 && ok2 && ks != "" && vs != "" {
			out[ks] = vs
		}
		return true
	})
	if len(out) == 0 {
		return nil
	}
	return out
}

func stringFromMap(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func (r *Redir302) userKeyForEmbyUser(embyUserID string) string {
	embyUserID = strings.TrimSpace(embyUserID)
	if embyUserID == "" {
		return ""
	}
	r.stateMu.RLock()
	uk := ""
	if r.userKeyMap != nil {
		uk = r.userKeyMap[embyUserID]
	}
	r.stateMu.RUnlock()
	if uk != "" {
		return uk
	}
	return opaqueUserKey(embyUserID)
}

func (r *Redir302) userKeyForRequestOrSource(req *http.Request, source string) string {
	if userID := embyUserIDFromRequest(req); userID != "" {
		return r.userKeyForEmbyUser(userID)
	}
	clientIP := r.requestClientIP(req)
	if cachedUserID, ok := loadTimedString(&r.sourceUserCache, clientIP+"|"+source); ok {
		return r.userKeyForEmbyUser(cachedUserID)
	}
	return ""
}

// cookieAccount 是配置重载前后用于比较 Cookie 集合的账号快照。
type cookieAccount struct {
	fingerprint string
	accountName string
}

const (
	cookieScopeMain  = "main"
	cookieScopeGuest = "guest"
)

func cookieAccountFingerprint(scope, name, cookie string) string {
	return strings.Join([]string{scope, strings.TrimSpace(name), strings.TrimSpace(cookie)}, "\x00")
}

func driverCookieAccounts(entries []*driverEntry) []cookieAccount {
	out := make([]cookieAccount, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		out = append(out, cookieAccount{
			fingerprint: cookieAccountFingerprint(cookieScopeMain, entry.configName, entry.cookie),
			accountName: firstNonEmptyString(entry.name, entry.configName),
		})
	}
	return out
}

func cookieAccountFingerprints(accounts []cookieAccount) map[string]struct{} {
	out := make(map[string]struct{}, len(accounts))
	for _, account := range accounts {
		out[account.fingerprint] = struct{}{}
	}
	return out
}

func runtimeCookieFingerprints(drivers []*driverEntry, _ any) map[string]struct{} {
	return cookieAccountFingerprints(driverCookieAccounts(drivers))
}

func configCookieFingerprints(cfg *gcfg.Config) map[string]struct{} {
	out := make(map[string]struct{})
	if cfg == nil {
		return out
	}
	for _, entry := range cfg.ActiveCookies() {
		out[cookieAccountFingerprint(cookieScopeMain, entry.Name, entry.Cookie)] = struct{}{}
	}
	for _, entry := range cfg.ActiveGuestCookies() {
		out[cookieAccountFingerprint(cookieScopeGuest, entry.Name, entry.Cookie)] = struct{}{}
	}
	for _, entry := range cfg.ActivePersonalGuestCookies() {
		out[cookieAccountFingerprint(cookieScopeGuest, entry.Name, entry.Cookie)] = struct{}{}
	}
	for _, inst := range cfg.ActivePluginInstances("115") {
		cookie := firstNonEmptyString(inst.Token, stringFromMap(inst.Extra, "cookie"))
		out[cookieAccountFingerprint(cookieScopeMain, inst.Name, cookie)] = struct{}{}
	}
	return out
}

func cookieFingerprintSetsEqual(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for fingerprint := range a {
		if _, ok := b[fingerprint]; !ok {
			return false
		}
	}
	return true
}

func (r *Redir302) purgeCachesForConfigCookieChanges(cfg *gcfg.Config, previousDrivers []*driverEntry, previousPoolAny any) int {
	previousFingerprints := r.configCookieFingerprints
	if previousFingerprints == nil {
		previousFingerprints = runtimeCookieFingerprints(previousDrivers, nil)
	}
	currentFingerprints := configCookieFingerprints(cfg)
	r.configCookieFingerprints = currentFingerprints
	if cookieFingerprintSetsEqual(previousFingerprints, currentFingerprints) {
		return 0
	}

	oldAccounts := driverCookieAccounts(previousDrivers)
	if prevPool, ok := previousPoolAny.(*vfsplugin.StreamPoolConfig); ok && prevPool != nil {
		for _, inst := range prevPool.Instances {
			if tok := strings.TrimSpace(inst.Token); tok != "" {
				scope := cookieScopeMain
				if role, _ := inst.Extra["role"].(string); role == "guest" || role == "personal" {
					scope = cookieScopeGuest
				}
				oldAccounts = append(oldAccounts, cookieAccount{
					accountName: strings.TrimSpace(inst.Name),
					fingerprint: cookieAccountFingerprint(scope, inst.Name, tok),
				})
			}
		}
	}
	return r.purgeAccountsMissingFrom(oldAccounts, currentFingerprints)
}

func (r *Redir302) purgeAccountsMissingFrom(oldAccounts []cookieAccount, currentFingerprints map[string]struct{}) int {
	removed := 0
	purged := make(map[string]struct{})
	for _, old := range oldAccounts {
		if _, ok := currentFingerprints[old.fingerprint]; ok {
			continue
		}
		accountName := strings.TrimSpace(old.accountName)
		if accountName == "" {
			continue
		}
		if _, done := purged[accountName]; done {
			continue
		}
		purged[accountName] = struct{}{}
		removed += r.purgeDownloadCachesForAccount(accountName)
	}
	return removed
}

func disableCookieEntryInConfig(entries []gcfg.CookieEntry, name, cookie string) bool {
	name = strings.TrimSpace(name)
	cookie = strings.TrimSpace(cookie)
	for i := range entries {
		entryName := strings.TrimSpace(entries[i].Name)
		entryCookie := strings.TrimSpace(entries[i].Cookie)
		if cookie != "" {
			if entryCookie != cookie {
				continue
			}
		} else if name == "" || entryName != name {
			continue
		}
		if !entries[i].Enabled {
			return false
		}
		entries[i].Enabled = false
		return true
	}
	return false
}

func sameCookieEntry(entryName, entryCookie, name, cookie string) bool {
	entryName = strings.TrimSpace(entryName)
	entryCookie = strings.TrimSpace(entryCookie)
	name = strings.TrimSpace(name)
	cookie = strings.TrimSpace(cookie)
	if cookie != "" {
		return entryCookie == cookie
	}
	return name != "" && entryName == name
}

func is115SecurityBlockFailure(err error) bool {
	if err == nil {
		return false
	}
	var pe *vfsplugin.PluginError
	if errors.As(err, &pe) && pe != nil && pe.Code == vfsplugin.ErrCodeRiskBlocked {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "访问的URL可能对网站造成安全威胁") || strings.Contains(msg, "访问被阻断")
}

func cookieIssueMessage(action string, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return action + "超时，已停止尝试其他 Cookie"
	case errors.Is(err, context.Canceled):
		return action + "已取消，已停止尝试其他 Cookie"
	case is115SecurityBlockFailure(err):
		return action + "失败，Cookie 可能遇到风控"
	default:
		return action + "失败"
	}
}

func (r *Redir302) disableRuntimeCookie(entry *driverEntry, reason string, cause error) {
	if entry == nil {
		return
	}
	if !is115SecurityBlockFailure(cause) {
		if r.logger != nil {
			r.logger.Warn("非风控或安全封禁错误，跳过自动禁用 115 Cookie", zap.String("driver", entry.name), zap.String("reason", reason), zap.Error(cause))
		}
		return
	}
	r.disableInstanceRefs([]string{firstNonEmptyString(entry.instanceID, entry.name)}, entry.configName, entry.cookie, reason, cause)
}

func (r *Redir302) disablePluginInstances(disabledIDs []string, cause error) {
	if len(disabledIDs) == 0 {
		return
	}
	r.disableInstanceRefs(disabledIDs, "", "", "获取下载链接失败，遇到风控", cause)
}

const (
	defaultMainCookiePrefix     = "admin"
	defaultGuestCookiePrefix    = "guest"
	defaultPersonalCookiePrefix = "personal"
)

func uniquePoolName(base string, seen map[string]struct{}, idx int) string {
	base = strings.TrimSpace(base)
	if base == "" {
		base = fmt.Sprintf("cookie#%d", idx+1)
	}
	if _, dup := seen[base]; !dup {
		seen[base] = struct{}{}
		return base
	}
	candidate := fmt.Sprintf("%s#%d", base, idx+1)
	if _, dup := seen[candidate]; !dup {
		seen[candidate] = struct{}{}
		return candidate
	}
	for n := 2; ; n++ {
		candidate = fmt.Sprintf("%s#%d", base, n)
		if _, dup := seen[candidate]; !dup {
			seen[candidate] = struct{}{}
			return candidate
		}
	}
}

func is115RiskBlockDisable(reason string, cause error) bool {
	if is115SecurityBlockFailure(cause) {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(reason))
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "401") || strings.Contains(lower, "403") || strings.Contains(lower, "登录失效") || strings.Contains(lower, "认证失败") {
		return false
	}
	return strings.Contains(lower, "405") ||
		strings.Contains(lower, "阿里云阻断") ||
		strings.Contains(lower, "风控") ||
		strings.Contains(lower, "安全威胁") ||
		strings.Contains(lower, "访问被阻断")
}

func countActiveMain115InConfig(cfg *gcfg.Config) int {
	if cfg == nil {
		return 0
	}
	count := 0
	for _, mc := range cfg.Cookies.MainCookies {
		if mc.Enabled && strings.TrimSpace(mc.Cookie) != "" {
			count++
		}
	}
	for _, inst := range cfg.Plugins.Instances {
		if !inst.Enabled || !strings.EqualFold(strings.TrimSpace(inst.Type), "115") {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(stringFromMap(inst.Extra, "role")))
		if role == "guest" || role == "personal" {
			continue
		}
		if firstNonEmptyString(inst.Token, stringFromMap(inst.Extra, "cookie")) != "" {
			count++
		}
	}
	return count
}

func matchLegacyCookieRef(entry gcfg.CookieEntry, idx int, role, defaultPrefix, legacyFallbackPrefix, ref string) bool {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false
	}
	if sameCookieEntry(entry.Name, entry.Cookie, ref, "") {
		return true
	}
	entryName := cookieEntryDisplayName(entry.Name, defaultPrefix, idx)
	legacyPrefix := fmt.Sprintf("legacy-%s-%d-", role, idx)
	if strings.EqualFold(ref, entryName) ||
		strings.EqualFold(ref, legacyPrefix+entryName) ||
		strings.HasPrefix(strings.ToLower(ref), strings.ToLower(legacyPrefix)) {
		return true
	}
	if legacyFallbackPrefix != "" {
		altName := cookieEntryDisplayName(entry.Name, legacyFallbackPrefix, idx)
		if strings.EqualFold(ref, altName) || strings.EqualFold(ref, legacyPrefix+altName) {
			return true
		}
	}
	return false
}

func (r *Redir302) disableInstanceRefs(refs []string, configName, cookie, reason string, cause error) {
	r.configMu.Lock()
	defer r.configMu.Unlock()

	refSet := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		if ref = strings.TrimSpace(ref); ref != "" {
			refSet[ref] = struct{}{}
		}
	}

	isRiskBlock := is115RiskBlockDisable(reason, cause)
	changed := false
	skippedLastMain := false
	protectedRefs := make(map[string]struct{})
	if r.ConfigFile != "" {
		err := gcfg.Update(r.ConfigFile, func(cfg *gcfg.Config) error {
			activeMainCount := countActiveMain115InConfig(cfg)
			if configName != "" || cookie != "" {
				for i := range cfg.Cookies.MainCookies {
					mc := &cfg.Cookies.MainCookies[i]
					if !sameCookieEntry(mc.Name, mc.Cookie, configName, cookie) || !mc.Enabled {
						continue
					}
					if isRiskBlock && activeMainCount <= 1 {
						skippedLastMain = true
						for ref := range refSet {
							protectedRefs[ref] = struct{}{}
						}
						break
					}
					mc.Enabled = false
					activeMainCount--
					changed = true
					break
				}
			} else {
				for _, ref := range refs {
					for i := range cfg.Cookies.MainCookies {
						mc := &cfg.Cookies.MainCookies[i]
						if !matchLegacyCookieRef(*mc, i, "main", defaultMainCookiePrefix, "主账号", ref) {
							continue
						}
						if !mc.Enabled {
							continue
						}
						if isRiskBlock && activeMainCount <= 1 {
							skippedLastMain = true
							protectedRefs[strings.TrimSpace(ref)] = struct{}{}
							continue
						}
						mc.Enabled = false
						activeMainCount--
						changed = true
					}
					for i := range cfg.Cookies.GuestCookies {
						gc := &cfg.Cookies.GuestCookies[i]
						if !matchLegacyCookieRef(*gc, i, "guest", defaultGuestCookiePrefix, "客账号", ref) &&
							!matchLegacyCookieRef(*gc, i, "personal", defaultPersonalCookiePrefix, "客账号", ref) {
							continue
						}
						if gc.Enabled {
							gc.Enabled = false
							changed = true
						}
					}
				}
			}
			for _, ref := range refs {
				for i := range cfg.Plugins.Instances {
					inst := &cfg.Plugins.Instances[i]
					if strings.EqualFold(inst.ID, ref) || (cookie == "" && strings.EqualFold(inst.Name, ref)) {
						if !inst.Enabled {
							continue
						}
						role := strings.ToLower(strings.TrimSpace(stringFromMap(inst.Extra, "role")))
						isMain115 := strings.EqualFold(strings.TrimSpace(inst.Type), "115") && role != "guest" && role != "personal"
						if isMain115 && isRiskBlock && activeMainCount <= 1 {
							skippedLastMain = true
							protectedRefs[strings.TrimSpace(ref)] = struct{}{}
							protectedRefs[strings.TrimSpace(inst.ID)] = struct{}{}
							protectedRefs[strings.TrimSpace(inst.Name)] = struct{}{}
							continue
						}
						inst.Enabled = false
						if isMain115 {
							activeMainCount--
						}
						changed = true
					}
				}
			}
			return nil
		})
		if err != nil {
			if r.logger != nil {
				r.logger.Warn("禁用插件实例时保存配置文件失败", zap.Error(err))
			}
		} else if changed {
			if stat, err := os.Stat(r.ConfigFile); err == nil {
				r.configModTime = stat.ModTime()
			}
		}
	}

	// 运行时兜底：即便无 ConfigFile（或仅运行时内存态），遇到风控阻断时也不摘除最后 1 条主 Cookie。
	for ref := range protectedRefs {
		delete(refSet, ref)
	}

	removed := false
	if configName != "" || cookie != "" {
		if skippedLastMain {
			// 已受唯一主 Cookie 保底保护
		} else {
			r.stateMu.RLock()
			runtimeMainCount := len(r.driverEntries)
			r.stateMu.RUnlock()
			if isRiskBlock && runtimeMainCount <= 1 {
				skippedLastMain = true
			} else {
				removed = r.removeRuntimeCookieLocked(configName, cookie)
			}
		}
	} else if len(refSet) > 0 {
		r.stateMu.Lock()
		next := make([]*driverEntry, 0, len(r.driverEntries))
		matched := make([]*driverEntry, 0, len(r.driverEntries))
		for _, current := range r.driverEntries {
			if current == nil {
				continue
			}
			_, hitID := refSet[current.instanceID]
			_, hitName := refSet[current.name]
			if hitID || hitName {
				matched = append(matched, current)
				continue
			}
			next = append(next, current)
		}
		var removedNames []string
		if len(matched) > 0 {
			if isRiskBlock && len(next) == 0 {
				// 至少保留 1 条主 Cookie 在池内等待冷却恢复
				next = append(next, matched[0])
				protectedRefs[matched[0].instanceID] = struct{}{}
				protectedRefs[matched[0].name] = struct{}{}
				delete(refSet, matched[0].instanceID)
				delete(refSet, matched[0].name)
				skippedLastMain = true
				for _, m := range matched[1:] {
					removed = true
					removedNames = append(removedNames, m.name)
				}
			} else {
				removed = true
				for _, m := range matched {
					removedNames = append(removedNames, m.name)
				}
			}
		}
		if removed {
			r.driverEntries = next
		}
		r.stateMu.Unlock()
		if removed {
			r.clearStickyMap()
			for _, name := range removedNames {
				r.purgeDownloadCachesForAccount(name)
			}
		}
	}

	if (changed || removed) && r.poolCfg != nil {
		filtered := make([]vfsplugin.InstanceConfig, 0, len(r.poolCfg.Instances))
		for _, inst := range r.poolCfg.Instances {
			if _, protected := protectedRefs[strings.TrimSpace(inst.ID)]; protected {
				filtered = append(filtered, inst)
				continue
			}
			if _, protected := protectedRefs[strings.TrimSpace(inst.Name)]; protected {
				filtered = append(filtered, inst)
				continue
			}
			if _, hit := refSet[strings.TrimSpace(inst.ID)]; hit {
				continue
			}
			if _, hit := refSet[strings.TrimSpace(inst.Name)]; hit {
				continue
			}
			if configName != "" && !skippedLastMain && sameCookieEntry(inst.Name, inst.Token, configName, cookie) {
				continue
			}
			filtered = append(filtered, inst)
		}
		cp := *r.poolCfg
		cp.Instances = filtered
		r.poolCfg = &cp
		r.poolSyncMu.Lock()
		r.poolSynced = false
		r.poolSyncedBootID = ""
		r.poolSyncMu.Unlock()
	}

	if skippedLastMain && !changed && !removed {
		label := firstNonEmptyString(configName, strings.Join(refs, ","))
		detail := reason
		if cause != nil {
			detail += ": " + cause.Error()
		}
		if r.logger != nil {
			r.logger.Warn("唯一主 115 Cookie 遇到风控阻断，已跳过自动禁用并依赖冷却恢复",
				zap.String("account", label),
				zap.String("reason", detail))
		}
		if r.store != nil {
			acc := firstNonEmptyString(label, "未命名")
			hexlog.New("warn", "115", "115.cookie_auto_disable_skipped").
				Narrative("唯一主 115 账号「%s」遇到风控阻断，已跳过自动禁用并等待冷却恢复：%s", acc, detail).
				Group("账号", hexlog.F("角色", "管理员"), hexlog.F("名称", acc), hexlog.F("原因", detail)).
				Emit(r.store)
		}
	}

	if changed || removed {
		detail := reason
		if cause != nil {
			detail += ": " + cause.Error()
		}
		label := firstNonEmptyString(configName, strings.Join(refs, ","))
		if r.logger != nil {
			r.logger.Warn("115 账号已自动禁用", zap.String("account", label), zap.String("reason", detail))
		}
		if r.store != nil {
			acc := firstNonEmptyString(label, "未命名")
			hexlog.New("warn", "115", "115.cookie_auto_disabled").
				Narrative("管理员 115 账号「%s」因异常已被自动禁用：%s", acc, detail).
				Group("账号", hexlog.F("角色", "管理员"), hexlog.F("名称", acc), hexlog.F("禁用原因", detail)).
				Emit(r.store)
		}
	}
}

func (r *Redir302) removeRuntimeCookieLocked(name, cookie string) bool {
	removed := false
	removedAccounts := make([]string, 0, 1)

	r.stateMu.Lock()
	nextEntries := make([]*driverEntry, 0, len(r.driverEntries))
	for _, current := range r.driverEntries {
		if sameCookieEntry(current.configName, current.cookie, name, cookie) {
			removed = true
			if accountName := firstNonEmptyString(current.name, current.configName); accountName != "" {
				removedAccounts = append(removedAccounts, accountName)
			}
			continue
		}
		nextEntries = append(nextEntries, current)
	}
	if !removed {
		r.stateMu.Unlock()
		return false
	}
	r.driverEntries = nextEntries
	oldCDN := r.cdnClient
	if len(r.driverEntries) > 0 && r.driverEntries[0].cookie != "" {
		r.cdnClient = newCDNHTTPClient(r.driverEntries[0].cookie, "")
	} else {
		r.cdnClient = nil
	}
	r.stateMu.Unlock()
	if oldCDN != nil {
		closeClientIdleConnections(oldCDN)
	}

	r.clearStickyMap()
	for _, accountName := range removedAccounts {
		if purged := r.purgeDownloadCachesForAccount(accountName); purged > 0 && r.logger != nil {
			r.logger.Info("已清理移除账号关联的直链缓存",
				zap.String("account", accountName),
				zap.Int("entries", purged))
		}
	}
	return true
}

func (r *Redir302) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	for d.Next() {
		for nesting := d.Nesting(); d.NextBlock(nesting); {
			switch d.Val() {
			case "config_file":
				if !d.NextArg() {
					return d.Err("missing config file path")
				}
				r.ConfigFile = d.Val()
			case "cache_ttl":
				if !d.NextArg() {
					return d.Err("missing cache expire time")
				}
				ttl, err := strconv.Atoi(d.Val())
				if err != nil {
					return err
				}
				r.CacheTTL = ttl
			case "coplay_copy":
				r.CoPlayCopy = true
			case "coplay_copy_dir":
				if !d.NextArg() {
					return d.Err("missing coplay copy dir")
				}
				r.CoPlayCopyDir = d.Val()
			case "coplay_session_ttl":
				if !d.NextArg() {
					return d.Err("missing coplay session ttl")
				}
				ttl, err := strconv.Atoi(d.Val())
				if err != nil {
					return err
				}
				r.CoPlaySessionTTL = ttl
			case "emby_url":
				if !d.NextArg() {
					return d.Err("missing emby url")
				}
				r.EmbyURL = d.Val()
			case "emby_api_key":
				if !d.NextArg() {
					return d.Err("missing emby api key")
				}
				r.EmbyAPIKey = d.Val()
			case "lock_emby_config":
				r.LockEmbyConfig = true
			case "standard_strm_host":
				if !d.NextArg() {
					return d.Err("missing standard strm host")
				}
				r.StandardSTRMHost = strings.TrimSpace(d.Val())
				r.LockStandardSTRMHost = true
			case "no_redirect_policy":
				r.NoRedirectPolicy = true
			case "allowed_referer":
				r.AllowedReferer = d.RemainingArgs()
			}
		}
	}
	return nil
}

func parseCaddyfile(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	r := &Redir302{CacheTTL: 300}
	return r, r.UnmarshalCaddyfile(h.Dispenser)
}

func (r *Redir302) handleCacheDump(w http.ResponseWriter, _ *http.Request) error {
	type cacheEntry struct {
		Path     string `json:"path"`
		PickCode string `json:"pc"`
	}
	var entries []cacheEntry
	r.pathPickCodeCache.Range(func(key, value any) bool {
		entries = append(entries, cacheEntry{
			Path:     key.(string),
			PickCode: value.(string),
		})
		return true
	})

	if r.store != nil {
		dbEntries, err := r.store.PathPickCodes.ListAll(r.store.DB)
		if err == nil {
			memSet := make(map[string]bool, len(entries))
			for _, e := range entries {
				memSet[e.Path] = true
			}
			for _, e := range dbEntries {
				if !memSet[e.Path] {
					entries = append(entries, cacheEntry{Path: e.Path, PickCode: e.PickCode})
				}
			}
		}
	}

	resp := map[string]any{
		"count": len(entries),
		"files": entries,
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	return json.NewEncoder(w).Encode(resp)
}

func (r *Redir302) handleCacheLoad(w http.ResponseWriter, req *http.Request) error {
	body, err := readLimitedBody(req.Body, maxAdminCacheLoadBytes)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return nil
		}
		http.Error(w, "read body error", http.StatusBadRequest)
		return nil
	}
	defer req.Body.Close()

	var data struct {
		Files []struct {
			Path     string `json:"path"`
			PickCode string `json:"pc"`
		} `json:"files"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return nil
	}

	loaded := 0
	seedMap := make(map[string]string, len(data.Files))
	for _, f := range data.Files {
		if f.Path != "" && f.PickCode != "" {
			r.pathPickCodeCache.Store(f.Path, f.PickCode)
			seedMap[f.Path] = f.PickCode
			loaded++
		}
	}

	if r.store != nil && loaded > 0 {
		var dbEntries []database.PathPickCode
		for _, f := range data.Files {
			if f.Path != "" && f.PickCode != "" {
				dbEntries = append(dbEntries, database.PathPickCode{Path: f.Path, PickCode: f.PickCode})
			}
		}
		if len(dbEntries) > 0 {
			if err := r.store.BatchLoadPathPickCodes(dbEntries); err != nil {
				r.logger.Warn("持久化 PickCode 缓存到数据库失败", zap.Error(err))
			}
		}
	}
	if len(seedMap) > 0 {
		if pool, _, _ := r.activePoolResolver(req.Context()); pool != nil {
			r.configMu.Lock()
			var baseCfg vfsplugin.StreamPoolConfig
			if r.poolCfg != nil {
				baseCfg = *r.poolCfg
			}
			r.configMu.Unlock()
			baseCfg.SeedPickCodes = seedMap
			_ = pool.SyncStreamPool(req.Context(), baseCfg)
		}
	}

	resp := map[string]any{
		"loaded": loaded,
		"status": "ok",
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	return json.NewEncoder(w).Encode(resp)
}

func (r *Redir302) handleCacheInvalidate(w http.ResponseWriter, req *http.Request) error {
	if req == nil || req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil
	}
	body, err := readLimitedBody(req.Body, maxAdminCacheInvalidateBytes)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return nil
		}
		http.Error(w, "read body error", http.StatusBadRequest)
		return nil
	}
	defer req.Body.Close()

	var data struct {
		PickCode string `json:"pickcode"`
		Path     string `json:"path"`
		All      bool   `json:"all"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return nil
	}

	removed := 0
	var pluginReq *vfsplugin.StreamInvalidateRequest
	if data.All {
		removed = r.purgeAllDownloadCaches()
		pluginReq = &vfsplugin.StreamInvalidateRequest{All: true}
	} else {
		pickCode := strings.TrimSpace(data.PickCode)
		path := strings.TrimSpace(data.Path)
		if pickCode == "" && path == "" {
			http.Error(w, "pickcode or path or all is required", http.StatusBadRequest)
			return nil
		}
		if pickCode != "" {
			removed += r.purgeDownloadCachesForPickCode(pickCode)
		}
		if path != "" {
			removed += r.purgeDownloadCachesForPath(path)
		}
		pluginReq = &vfsplugin.StreamInvalidateRequest{
			PickCode: pickCode,
			Ref:      path,
		}
	}
	if pluginReq != nil {
		if pool, _, _ := r.activePoolResolver(req.Context()); pool != nil {
			if resp, pErr := pool.InvalidateStreamCache(req.Context(), *pluginReq); pErr == nil && resp != nil {
				removed += resp.Removed
			}
		}
	}

	resp := map[string]any{
		"removed": removed,
		"status":  "ok",
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	return json.NewEncoder(w).Encode(resp)
}

func (r *Redir302) loadCachesFromDB() {
	if r.store == nil {
		return
	}

	cache, err := r.store.LoadPathPickCodeCache()
	if err != nil {
		r.logger.Warn("从数据库加载 PickCode 缓存失败", zap.Error(err))
	} else {
		count := 0
		for path, pc := range cache {
			r.pathPickCodeCache.Store(path, pc)
			count++
		}
		r.logger.Info("已从数据库恢复 PickCode 缓存", zap.Int("count", count))
	}
}
