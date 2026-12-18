package main

import (
	"context"
	"errors"
	"math/rand"
	"net/http"
	neturl "net/url"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115"
	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/models"
	"go.uber.org/zap"
)

const (
	defaultCoPlayCopyDir           = "同播复制缓存"
	coPlayCopyTTL                  = 24 * time.Hour
	swrRefreshInterval             = 60 * time.Second
	swrMinRemaining                = 60 * time.Second
	playbackLeaseTTL               = 8 * time.Second
	redirectResolveTimeout         = 60 * time.Second
	redirectRefreshUnchangedTTL    = 5 * time.Second
	redirectRefreshStaleWindow     = 60 * time.Second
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
)

type downloadURLCacheEntry struct {
	url         string
	expiresAt   time.Time
	header      http.Header
	fileName    string
	driverName  string
	driverType  string
	accountName string
}

type downloadURLLastIssued struct {
	url         string
	expiresAt   time.Time
	staleUntil  time.Time
	accountName string
}

type pathFailureCacheEntry struct {
	err       error
	expiresAt time.Time
}

type stickyEntry struct {
	entryIdx  int
	expiresAt time.Time
}

type redirectResolveResult struct {
	entry       *poolDriverEntry
	url         string
	header      http.Header
	trace       string
	fileName    string
	driverType  string
	accountName string
	pickCode    string
	cacheHit    bool
}

func (e *poolDriverEntry) downloadInfoWithUA(ctx context.Context, pickCode, userAgent string) (*models.DownloadInfo, error) {
	if e == nil {
		return nil, errors.New("driver entry is nil")
	}
	userAgent = normalizeUserAgent(userAgent)
	if e.downloadInfoWithUAFunc != nil {
		return e.downloadInfoWithUAFunc(ctx, pickCode, userAgent)
	}
	if e.driver == nil {
		return nil, errors.New("driver entry has no 115 driver")
	}
	return e.driver.DownloadInfoWithUA(ctx, pickCode, userAgent)
}

func (p *Plugin115) pickDriverByIP(clientIP string) *poolDriverEntry {
	p.poolMu.RLock()
	entries := append([]*poolDriverEntry(nil), p.driverEntries...)
	stickyTTL := p.stickyTTL
	p.poolMu.RUnlock()

	if len(entries) == 0 {
		return nil
	}
	if len(entries) == 1 {
		return entries[0]
	}

	now := time.Now()
	if clientIP != "" {
		p.stickyMu.RLock()
		se := p.stickyMap[clientIP]
		p.stickyMu.RUnlock()
		if se != nil {
			if now.Before(se.expiresAt) && se.entryIdx < len(entries) {
				selected := entries[se.entryIdx]
				if fallback := p.driverWithoutActivePlayback(entries, selected); fallback != nil {
					return fallback
				}
				return selected
			}
			p.stickyMu.Lock()
			if p.stickyMap[clientIP] == se {
				delete(p.stickyMap, clientIP)
			}
			p.stickyMu.Unlock()
		}
	}

	idx := rand.Intn(len(entries))
	for i := range entries {
		candidateIdx := (idx + i) % len(entries)
		if !p.hasActivePlaybackForAccount(entries[candidateIdx].name) {
			idx = candidateIdx
			break
		}
	}
	if stickyTTL <= 0 {
		stickyTTL = 14400
	}
	if clientIP != "" {
		p.stickyMu.Lock()
		if p.stickyMap == nil {
			p.stickyMap = make(map[string]*stickyEntry)
		}
		p.stickyMap[clientIP] = &stickyEntry{
			entryIdx:  idx,
			expiresAt: now.Add(time.Duration(stickyTTL) * time.Second),
		}
		p.stickyMu.Unlock()
	}
	return entries[idx]
}

func (p *Plugin115) driverWithoutActivePlayback(entries []*poolDriverEntry, selected *poolDriverEntry) *poolDriverEntry {
	if selected == nil || !p.hasActivePlaybackForAccount(selected.name) {
		return nil
	}
	for _, entry := range entries {
		if entry != selected && !p.hasActivePlaybackForAccount(entry.name) {
			return entry
		}
	}
	return nil
}

func orderedDriverEntries(entries []*poolDriverEntry, preferred *poolDriverEntry, forceRefresh bool) []*poolDriverEntry {
	if len(entries) < 2 || preferred == nil {
		return entries
	}
	if !forceRefresh {
		ordered := []*poolDriverEntry{preferred}
		for _, entry := range entries {
			if entry != preferred {
				ordered = append(ordered, entry)
			}
		}
		return ordered
	}
	start := -1
	for i, entry := range entries {
		if entry == preferred {
			start = i
			break
		}
	}
	if start < 0 {
		return entries
	}
	start = (start + 1) % len(entries)
	ordered := make([]*poolDriverEntry, 0, len(entries))
	for i := range entries {
		ordered = append(ordered, entries[(start+i)%len(entries)])
	}
	return ordered
}

func (p *Plugin115) pickGuestsOrderedByLRU() []*poolGuestEntry {
	p.poolMu.RLock()
	guests := append([]*poolGuestEntry(nil), p.guestEntries...)
	p.poolMu.RUnlock()

	if len(guests) == 0 {
		return nil
	}
	p.guestUseMu.Lock()
	defer p.guestUseMu.Unlock()
	if p.guestLastUsed == nil {
		p.guestLastUsed = make(map[string]time.Time)
	}
	sort.SliceStable(guests, func(i, j int) bool {
		return p.guestLastUsed[guests[i].name].Before(p.guestLastUsed[guests[j].name])
	})
	p.guestLastUsed[guests[0].name] = time.Now()
	return guests
}

func (p *Plugin115) pickLeastRecentlyUsedGuest() *poolGuestEntry {
	ordered := p.pickGuestsOrderedByLRU()
	if len(ordered) == 0 {
		return nil
	}
	return ordered[0]
}

func (p *Plugin115) pickGuestsForUserKey(userKey string) []*poolGuestEntry {
	userKey = strings.TrimSpace(userKey)
	if userKey == "" {
		return nil
	}
	p.poolMu.RLock()
	group := append([]*poolGuestEntry(nil), p.personalGuests[userKey]...)
	p.poolMu.RUnlock()
	if len(group) <= 1 {
		if len(group) == 1 && group[0] != nil {
			p.guestUseMu.Lock()
			p.guestLastUsed[group[0].name] = time.Now()
			p.guestUseMu.Unlock()
		}
		return group
	}
	p.guestUseMu.Lock()
	defer p.guestUseMu.Unlock()
	sort.SliceStable(group, func(i, j int) bool {
		busyI := p.hasActivePlaybackForAccount(group[i].name)
		busyJ := p.hasActivePlaybackForAccount(group[j].name)
		if busyI != busyJ {
			return !busyI
		}
		return p.guestLastUsed[group[i].name].Before(p.guestLastUsed[group[j].name])
	})
	if group[0] != nil {
		p.guestLastUsed[group[0].name] = time.Now()
	}
	return group
}

func (p *Plugin115) pickGuestForUserKey(userKey string) *poolGuestEntry {
	group := p.pickGuestsForUserKey(userKey)
	if len(group) == 0 {
		return nil
	}
	return group[0]
}

func (p *Plugin115) findDriverEntry(name string) *poolDriverEntry {
	if name == "" {
		return nil
	}
	p.poolMu.RLock()
	defer p.poolMu.RUnlock()
	for _, entry := range p.driverEntries {
		if entry != nil && (entry.name == name || entry.configName == name || entry.instanceID == name) {
			return entry
		}
	}
	return nil
}

func (p *Plugin115) markPlaybackLease(accountName, sourceKey, clientIP, userAgent string, ttl time.Duration) time.Time {
	if accountName == "" && sourceKey == "" {
		return time.Time{}
	}
	if ttl <= 0 {
		ttl = playbackLeaseTTL
	}
	exp := time.Now().Add(ttl)
	if accountName != "" {
		p.accountLeaseMap.Store(accountName, exp)
	}
	return exp
}

func (p *Plugin115) hasActivePlaybackForAccount(accountName string) bool {
	if accountName == "" {
		return false
	}
	raw, ok := p.accountLeaseMap.Load(accountName)
	if !ok {
		return false
	}
	exp, _ := raw.(time.Time)
	if time.Now().Before(exp) {
		return true
	}
	p.accountLeaseMap.Delete(accountName)
	return false
}

func (p *Plugin115) resolveRedirectShared(ctx context.Context, groupKey string, fetch func(context.Context) *redirectResolveResult) *redirectResolveResult {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return &redirectResolveResult{trace: "canceled"}
	}
	ch := p.downloadGroup.DoChan(groupKey, func() (result any, err error) {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), redirectResolveTimeout)
		defer cancel()
		defer func() {
			if recovered := recover(); recovered != nil {
				if p.logger != nil {
					p.logger.Error("115 共享直链解析发生异常",
						zap.Any("panic", recovered),
						zap.ByteString("stack", debug.Stack()))
				}
				result, err = &redirectResolveResult{trace: "panic"}, nil
			}
		}()
		return fetch(fetchCtx), nil
	})
	select {
	case res := <-ch:
		resolved, _ := res.Val.(*redirectResolveResult)
		return resolved
	case <-ctx.Done():
		return &redirectResolveResult{trace: "canceled"}
	}
}

func (p *Plugin115) redirectBy115PickCode(ctx context.Context, pickCode string, preferred *poolDriverEntry, userAgent string, forceRefresh ...bool) *redirectResolveResult {
	userAgent = normalizeUserAgent(userAgent)
	cacheKey := pickCodeDownloadCacheKey(pickCode, userAgent)
	force := len(forceRefresh) > 0 && forceRefresh[0]
	previousURL := ""
	var swrEntry *downloadURLCacheEntry
	if force {
		previousURL = p.previousDownloadURL(cacheKey)
		if entry, ok := p.getDownloadCacheEntry(cacheKey); ok && staleWhileRevalidate(entry, time.Now()) {
			swrEntry = entry
		}
		if swrEntry == nil {
			p.downloadCache.Delete(cacheKey)
		}
	} else if entry, ok := p.getDownloadCacheEntry(cacheKey); ok {
		return &redirectResolveResult{
			entry:       p.findDriverEntry(entry.driverName),
			url:         entry.url,
			header:      entry.header,
			trace:       "cache hit",
			fileName:    entry.fileName,
			driverType:  entry.driverType,
			accountName: firstNonEmptyString(entry.accountName, entry.driverName),
			cacheHit:    true,
		}
	}
	if swrEntry != nil {
		if p.claimBackgroundRefresh(cacheKey, time.Now()) {
			swrGroupKey := "pickcode:" + cacheKey + "|swr"
			p.spawnBackgroundRefresh(swrGroupKey, func(fetchCtx context.Context) *redirectResolveResult {
				return p.redirectBy115PickCodeUncached(fetchCtx, pickCode, preferred, userAgent, cacheKey, true, previousURL)
			})
		}
		return &redirectResolveResult{
			entry:       p.findDriverEntry(swrEntry.driverName),
			url:         swrEntry.url,
			header:      swrEntry.header,
			trace:       "cache hit",
			fileName:    swrEntry.fileName,
			driverType:  swrEntry.driverType,
			accountName: firstNonEmptyString(swrEntry.accountName, swrEntry.driverName),
			cacheHit:    true,
		}
	}

	groupKey := "pickcode:" + cacheKey
	if force {
		groupKey += "|force"
	}
	return p.resolveRedirectShared(ctx, groupKey, func(fetchCtx context.Context) *redirectResolveResult {
		return p.redirectBy115PickCodeUncached(fetchCtx, pickCode, preferred, userAgent, cacheKey, force, previousURL)
	})
}

func (p *Plugin115) redirectBy115PickCodeUncached(ctx context.Context, pickCode string, preferred *poolDriverEntry, userAgent string, cacheKey string, forceRefresh bool, previousURL ...string) *redirectResolveResult {
	if cached, ok := p.downloadCache.Load(cacheKey); ok && !forceRefresh {
		entry := cached.(*downloadURLCacheEntry)
		if time.Now().Before(entry.expiresAt) {
			return &redirectResolveResult{
				entry:       p.findDriverEntry(entry.driverName),
				url:         entry.url,
				header:      entry.header,
				trace:       "cache hit",
				fileName:    entry.fileName,
				driverType:  entry.driverType,
				accountName: firstNonEmptyString(entry.accountName, entry.driverName),
				cacheHit:    true,
			}
		}
		p.downloadCache.Delete(cacheKey)
	}

	p.poolMu.RLock()
	ordered := orderedDriverEntries(append([]*poolDriverEntry(nil), p.driverEntries...), preferred, forceRefresh)
	p.poolMu.RUnlock()

	oldURL := firstNonEmptyString(previousURL...)
	for i, e := range ordered {
		if ctx.Err() != nil {
			break
		}
		dlInfo, err := e.downloadInfoWithUA(ctx, pickCode, userAgent)
		if err != nil {
			if p.logger != nil {
				p.logger.Warn("获取 115 文件下载直链失败", zap.String("pick_code", pickCode), zap.String("driver", e.name), zap.Error(err))
			}
			p.disableRuntimeCookie(e, err)
			continue
		}
		driverType := "cookie"
		unchanged := forceRefresh && oldURL != "" && dlInfo.URL == oldURL
		if unchanged && i < len(ordered)-1 {
			continue
		}
		now := time.Now()
		cacheTTL := p.downloadURLCacheTTL(cacheKey, dlInfo.URL, now)
		if unchanged {
			cacheTTL = redirectRefreshUnchangedTTL
		}
		p.downloadCache.Store(cacheKey, &downloadURLCacheEntry{
			url:         dlInfo.URL,
			expiresAt:   now.Add(cacheTTL),
			header:      dlInfo.Header,
			fileName:    dlInfo.FileName,
			driverName:  e.name,
			driverType:  driverType,
			accountName: e.name,
		})
		p.recordLastIssuedDownloadURLForAccount(e.name, cacheKey, dlInfo.URL, now, unchanged)
		p.maybeCleanDownloadCache(now)
		trace := "ok"
		if forceRefresh {
			trace = "refresh ok"
			if unchanged {
				trace = "refresh unchanged"
			}
		}
		return &redirectResolveResult{
			entry:       e,
			url:         dlInfo.URL,
			header:      dlInfo.Header,
			trace:       trace,
			fileName:    dlInfo.FileName,
			driverType:  driverType,
			accountName: e.name,
			pickCode:    pickCode,
		}
	}
	trace := "not found by pickCode"
	if forceRefresh {
		trace = "refresh failed by pickCode"
	}
	return &redirectResolveResult{trace: trace}
}

func (p *Plugin115) redirectBy115Path(ctx context.Context, path115 string, preferred *poolDriverEntry, clientIP string, userAgent string, forceRefresh ...bool) *redirectResolveResult {
	userAgent = normalizeUserAgent(userAgent)

	p.poolMu.RLock()
	coPlayEnabled := p.coPlayCopy
	p.poolMu.RUnlock()

	cacheKey := path115
	if userAgent != "" {
		cacheKey += "|ua=" + userAgent
	}
	if coPlayEnabled {
		cacheKey = path115 + "|ip=" + clientIP
		if userAgent != "" {
			cacheKey += "|ua=" + userAgent
		}
	}
	force := len(forceRefresh) > 0 && forceRefresh[0]
	previousURL := ""
	var swrEntry *downloadURLCacheEntry
	if force {
		previousURL = p.previousDownloadURL(cacheKey)
		if entry, ok := p.getDownloadCacheEntry(cacheKey); ok && staleWhileRevalidate(entry, time.Now()) {
			swrEntry = entry
		}
		if swrEntry == nil {
			p.downloadCache.Delete(cacheKey)
		}
	} else if entry, ok := p.getDownloadCacheEntry(cacheKey); ok {
		return &redirectResolveResult{
			entry:       p.findDriverEntry(entry.driverName),
			url:         entry.url,
			header:      entry.header,
			trace:       "cache hit",
			fileName:    entry.fileName,
			driverType:  entry.driverType,
			accountName: firstNonEmptyString(entry.accountName, entry.driverName),
			cacheHit:    true,
		}
	}
	if swrEntry != nil {
		if p.claimBackgroundRefresh(cacheKey, time.Now()) {
			swrGroupKey := "path:" + cacheKey + "|swr"
			p.spawnBackgroundRefresh(swrGroupKey, func(fetchCtx context.Context) *redirectResolveResult {
				return p.redirectBy115PathUncached(fetchCtx, path115, preferred, clientIP, userAgent, cacheKey, true, previousURL)
			})
		}
		return &redirectResolveResult{
			entry:       p.findDriverEntry(swrEntry.driverName),
			url:         swrEntry.url,
			header:      swrEntry.header,
			trace:       "cache hit",
			fileName:    swrEntry.fileName,
			driverType:  swrEntry.driverType,
			accountName: firstNonEmptyString(swrEntry.accountName, swrEntry.driverName),
			cacheHit:    true,
		}
	}

	groupKey := "path:" + cacheKey
	if force {
		groupKey += "|force"
	}
	return p.resolveRedirectShared(ctx, groupKey, func(fetchCtx context.Context) *redirectResolveResult {
		return p.redirectBy115PathUncached(fetchCtx, path115, preferred, clientIP, userAgent, cacheKey, force, previousURL)
	})
}

func (p *Plugin115) redirectBy115PathUncached(ctx context.Context, path115 string, preferred *poolDriverEntry, clientIP string, userAgent string, cacheKey string, forceRefresh bool, previousURL ...string) *redirectResolveResult {
	if cached, ok := p.downloadCache.Load(cacheKey); ok && !forceRefresh {
		entry := cached.(*downloadURLCacheEntry)
		if time.Now().Before(entry.expiresAt) {
			return &redirectResolveResult{
				entry:       p.findDriverEntry(entry.driverName),
				url:         entry.url,
				header:      entry.header,
				trace:       "cache hit",
				fileName:    entry.fileName,
				driverType:  entry.driverType,
				accountName: firstNonEmptyString(entry.accountName, entry.driverName),
				cacheHit:    true,
			}
		}
		p.downloadCache.Delete(cacheKey)
	}

	p.poolMu.RLock()
	ordered := orderedDriverEntries(append([]*poolDriverEntry(nil), p.driverEntries...), preferred, forceRefresh)
	coPlayEnabled := p.coPlayCopy
	p.poolMu.RUnlock()

	oldURL := firstNonEmptyString(previousURL...)
	for i, e := range ordered {
		if ctx.Err() != nil {
			break
		}
		var pickCode string
		var file *models.File
		fromPickCodeCache := false

		if pc, ok := p.getCachedPickCode(path115); ok {
			pickCode = pc
			fromPickCodeCache = true
		}

		if pickCode == "" {
			failureKey := pathFailureCacheKey(e.name, path115)
			if _, ok := p.getCachedPathFailure(failureKey); ok {
				continue
			}
			resolvedFile, err := e.driver.GetFileByPath(ctx, path115)
			if err != nil {
				p.disableRuntimeCookie(e, err)
				p.cachePathFailure(failureKey, err)
				continue
			}
			file = resolvedFile
			if file == nil || file.PickCode == "" {
				return &redirectResolveResult{trace: "PickCode empty"}
			}
			pickCode = file.PickCode
			p.setCachedPickCode(path115, pickCode)
		}

		effectivePickCode := pickCode
		effectiveFileName := ""
		if coPlayEnabled && e.driver != nil {
			if file == nil {
				resolvedFile, err := e.driver.GetFileByPath(ctx, path115)
				if err == nil && resolvedFile != nil {
					file = resolvedFile
					if file.PickCode != "" {
						pickCode = file.PickCode
						effectivePickCode = file.PickCode
					}
				}
			}
			if file != nil && file.ID != "" {
				session, err := p.assignCoPlaySession(ctx, e, path115, clientIP, file)
				if err != nil {
					if ctx.Err() != nil {
						break
					}
					if p.logger != nil {
						p.logger.Warn("分配同播临时副本失败，回退使用原文件直链",
							zap.String("path", path115),
							zap.String("client_ip", clientIP),
							zap.String("driver", e.name),
							zap.Error(err))
					}
				} else if session != nil && session.Slot > 0 && session.PickCode != "" {
					effectivePickCode = session.PickCode
					effectiveFileName = session.FileName
				}
			}
		}

		dlInfo, err := e.downloadInfoWithUA(ctx, effectivePickCode, userAgent)
		if err != nil && fromPickCodeCache && effectivePickCode == pickCode && e.driver != nil {
			// Cached pickcode may be stale (file moved/replaced or belongs to another account); evict and re-resolve once.
			if p.state != nil {
				p.state.DeletePickCode(path115)
			}
			if resolvedFile, statErr := e.driver.GetFileByPath(ctx, path115); statErr == nil && resolvedFile != nil && resolvedFile.PickCode != "" && resolvedFile.PickCode != pickCode {
				file = resolvedFile
				pickCode = resolvedFile.PickCode
				effectivePickCode = pickCode
				p.setCachedPickCode(path115, pickCode)
				dlInfo, err = e.downloadInfoWithUA(ctx, effectivePickCode, userAgent)
			}
		}
		if err != nil {
			p.disableRuntimeCookie(e, err)
			continue
		}
		driverType := "cookie"
		cdURL := dlInfo.URL
		unchanged := forceRefresh && oldURL != "" && cdURL == oldURL
		if unchanged && i < len(ordered)-1 {
			continue
		}
		now := time.Now()
		cacheTTL := p.downloadURLCacheTTL(cacheKey, cdURL, now)
		if unchanged {
			cacheTTL = redirectRefreshUnchangedTTL
		}
		if effectiveFileName != "" {
			dlInfo.FileName = effectiveFileName
		} else if dlInfo.FileName == "" && file != nil {
			dlInfo.FileName = file.Name
		}
		p.downloadCache.Store(cacheKey, &downloadURLCacheEntry{
			url:         cdURL,
			expiresAt:   now.Add(cacheTTL),
			header:      dlInfo.Header,
			fileName:    dlInfo.FileName,
			driverName:  e.name,
			driverType:  driverType,
			accountName: e.name,
		})
		p.recordLastIssuedDownloadURLForAccount(e.name, cacheKey, cdURL, now, unchanged)
		p.maybeCleanDownloadCache(now)
		trace := "ok"
		if forceRefresh {
			trace = "refresh ok"
			if unchanged {
				trace = "refresh unchanged"
			}
		}
		return &redirectResolveResult{
			entry:       e,
			url:         cdURL,
			header:      dlInfo.Header,
			trace:       trace,
			fileName:    dlInfo.FileName,
			driverType:  driverType,
			accountName: e.name,
			pickCode:    effectivePickCode,
		}
	}
	trace := "not found in 115"
	if forceRefresh {
		trace = "refresh failed in 115"
	}
	return &redirectResolveResult{trace: trace}
}

func (p *Plugin115) disableRuntimeCookie(entry *poolDriverEntry, cause error) {
	if entry == nil || !is115SecurityBlockFailure(cause) {
		return
	}
	p.poolMu.Lock()
	if len(p.driverEntries) <= 1 {
		p.poolMu.Unlock()
		if p.logger != nil {
			p.logger.Warn("唯一主 115 Cookie 遇到风控阻断，保留运行并依赖 UID 冷却恢复",
				zap.String("account", entry.name),
				zap.Error(cause))
		}
		return
	}
	removed := false
	next := make([]*poolDriverEntry, 0, len(p.driverEntries))
	for _, current := range p.driverEntries {
		if current == entry || (current != nil && current.name == entry.name && current.cookie == entry.cookie) {
			removed = true
			continue
		}
		next = append(next, current)
	}
	if removed && len(next) == 0 {
		p.poolMu.Unlock()
		if p.logger != nil {
			p.logger.Warn("唯一主 115 Cookie 遇到风控阻断，保留运行并依赖 UID 冷却恢复",
				zap.String("account", entry.name),
				zap.Error(cause))
		}
		return
	}
	if removed {
		p.driverEntries = next
		p.recordDisabledLocked(firstNonEmptyString(entry.instanceID, entry.name))
	}
	p.poolMu.Unlock()
	if removed {
		p.clearStickyMap()
		p.purgeDownloadCachesForAccount(entry.name)
	}
}

func (p *Plugin115) disableRuntimeCookieByAccount(accountName, reason string) {
	accountName = strings.TrimSpace(accountName)
	if accountName == "" {
		return
	}
	isRiskBlock := p115.IsRiskBlockDisableReason(reason)
	p.poolMu.Lock()
	removed := false
	skippedLastMain := false
	next := make([]*poolDriverEntry, 0, len(p.driverEntries))
	matchedMain := make([]*poolDriverEntry, 0, 1)
	for _, current := range p.driverEntries {
		if current != nil && (current.name == accountName || current.configName == accountName || current.instanceID == accountName) {
			matchedMain = append(matchedMain, current)
			continue
		}
		next = append(next, current)
	}
	if len(matchedMain) > 0 {
		if isRiskBlock && len(next) == 0 {
			// 唯一主 Cookie 遇到风控阻断（如 HTTP 405）时仅触发 UID 冷却，不永久摘除。
			skippedLastMain = true
		} else {
			p.driverEntries = next
			for _, m := range matchedMain {
				p.recordDisabledLocked(firstNonEmptyString(m.instanceID, m.name))
			}
			removed = true
		}
	}
	nextGuests := make([]*poolGuestEntry, 0, len(p.guestEntries))
	guestRemoved := false
	for _, g := range p.guestEntries {
		if g != nil && (g.name == accountName || g.configName == accountName || g.instanceID == accountName) {
			guestRemoved = true
			p.recordDisabledLocked(firstNonEmptyString(g.instanceID, g.name))
			continue
		}
		nextGuests = append(nextGuests, g)
	}
	if guestRemoved {
		p.guestEntries = nextGuests
		removed = true
	}
	for userKey, group := range p.personalGuests {
		nextGroup := make([]*poolGuestEntry, 0, len(group))
		groupChanged := false
		for _, g := range group {
			if g != nil && (g.name == accountName || g.configName == accountName || g.instanceID == accountName) {
				p.recordDisabledLocked(firstNonEmptyString(g.instanceID, g.name))
				groupChanged = true
				removed = true
				continue
			}
			nextGroup = append(nextGroup, g)
		}
		if groupChanged {
			if len(nextGroup) == 0 {
				delete(p.personalGuests, userKey)
			} else {
				p.personalGuests[userKey] = nextGroup
			}
		}
	}
	p.poolMu.Unlock()
	if skippedLastMain && p.logger != nil {
		p.logger.Warn("唯一主 115 Cookie 遇到风控阻断，已跳过自动禁用并依赖冷却恢复",
			zap.String("account", accountName),
			zap.String("reason", reason))
	}
	if removed {
		if p.logger != nil {
			p.logger.Warn("115 账号因风控或 Cookie 失效已自动禁用", zap.String("account", accountName), zap.String("reason", reason))
		}
		p.clearStickyMap()
		p.purgeDownloadCachesForAccount(accountName)
	}
}

func (p *Plugin115) recordDisabledLocked(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	for _, existing := range p.pendingDisabled {
		if existing == id {
			return
		}
	}
	p.pendingDisabled = append(p.pendingDisabled, id)
}

func (p *Plugin115) drainDisabledInstances() []string {
	p.poolMu.Lock()
	defer p.poolMu.Unlock()
	if len(p.pendingDisabled) == 0 {
		return nil
	}
	out := append([]string(nil), p.pendingDisabled...)
	p.pendingDisabled = nil
	return out
}

func (p *Plugin115) getCachedPickCode(path string) (string, bool) {
	if p.state != nil {
		return p.state.GetPickCode(path)
	}
	return "", false
}

func (p *Plugin115) setCachedPickCode(path, pickCode string) {
	if p.state != nil {
		p.state.SetPickCode(path, pickCode)
	}
}

func pickCodeDownloadCacheKey(pickCode, userAgent string) string {
	key := "__pickcode:" + pickCode
	if userAgent = normalizeUserAgent(userAgent); userAgent != "" {
		key += "|ua=" + userAgent
	}
	return key
}

func staleWhileRevalidate(entry *downloadURLCacheEntry, now time.Time) bool {
	if entry == nil || entry.url == "" || !now.Before(entry.expiresAt) {
		return false
	}
	if expiry, ok := downloadURLExpiry(entry.url, now); ok {
		return expiry.Sub(now) > swrMinRemaining
	}
	if expiry, ok := rawDownloadURLExpiry(entry.url); ok && !expiry.After(now.Add(swrMinRemaining)) {
		return false
	}
	return true
}

func rawDownloadURLExpiry(rawURL string) (time.Time, bool) {
	u, err := neturl.Parse(rawURL)
	if err != nil || u.Host == "" {
		return time.Time{}, false
	}
	raw := strings.TrimSpace(u.Query().Get("t"))
	if raw == "" {
		return time.Time{}, false
	}
	seconds, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seconds <= 0 {
		return time.Time{}, false
	}
	return time.Unix(seconds, 0), true
}

func downloadURLExpiry(rawURL string, now time.Time) (time.Time, bool) {
	if rawURL == "" {
		return time.Time{}, false
	}
	u, err := neturl.Parse(rawURL)
	if err != nil || u.Host == "" {
		return time.Time{}, false
	}
	raw := strings.TrimSpace(u.Query().Get("t"))
	if raw == "" {
		return time.Time{}, false
	}
	seconds, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seconds <= 0 {
		return time.Time{}, false
	}
	expiry := time.Unix(seconds, 0)
	if !expiry.After(now.Add(-downloadURLExpiryMaxPast)) || !expiry.Before(now.Add(downloadURLExpiryMaxFuture)) {
		return time.Time{}, false
	}
	return expiry, true
}

func downloadURLSafetyMarginFor(remaining time.Duration) time.Duration {
	if remaining <= 0 {
		return minDownloadURLSafetyMargin
	}
	margin := remaining / downloadURLSafetyMarginDivisor
	if margin < minDownloadURLSafetyMargin {
		margin = minDownloadURLSafetyMargin
	}
	if margin > downloadURLSafetyMargin {
		margin = downloadURLSafetyMargin
	}
	return margin
}

func (p *Plugin115) downloadCacheTTL(rawURL string, now time.Time) time.Duration {
	p.poolMu.RLock()
	ttlSec := p.cacheTTL
	p.poolMu.RUnlock()
	fallback := time.Duration(ttlSec) * time.Second
	ttl := fallback
	cappedByExpiry := false
	var remaining time.Duration
	if expiry, ok := downloadURLExpiry(rawURL, now); ok {
		remaining = expiry.Sub(now)
		if remaining <= 0 {
			ttl = fallback
			if ttl > shortDownloadCacheTTL {
				ttl = shortDownloadCacheTTL
			}
		} else {
			cappedByExpiry = true
			if margin := downloadURLSafetyMarginFor(remaining); remaining > margin {
				ttl = remaining - margin
			} else {
				ttl = remaining / 2
			}
			if ttl > maxDownloadCacheTTL {
				ttl = maxDownloadCacheTTL
			}
		}
	}
	if ttl < minDownloadCacheTTL {
		ttl = minDownloadCacheTTL
	}
	if cappedByExpiry && ttl > remaining {
		ttl = remaining
	}
	return ttl
}

func (p *Plugin115) downloadURLCacheTTL(cacheKey, rawURL string, now time.Time) time.Duration {
	if record, ok := p.getLastIssuedDownloadURL(cacheKey, now); ok && record.url == rawURL && now.Before(record.staleUntil) {
		return redirectRefreshUnchangedTTL
	}
	return p.downloadCacheTTL(rawURL, now)
}

func (p *Plugin115) lastIssuedRetention(rawURL string, now time.Time) time.Duration {
	retention := p.downloadCacheTTL(rawURL, now)
	if retention < redirectRefreshStaleWindow {
		retention = redirectRefreshStaleWindow
	}
	return retention
}

func (p *Plugin115) recordLastIssuedDownloadURLForAccount(accountName, cacheKey, rawURL string, now time.Time, markStale bool) {
	if cacheKey == "" || rawURL == "" {
		return
	}
	accountName = strings.TrimSpace(accountName)
	expiresAt := now.Add(p.lastIssuedRetention(rawURL, now))
	staleUntil := time.Time{}
	if markStale {
		staleUntil = now.Add(redirectRefreshStaleWindow)
	}
	for {
		next := &downloadURLLastIssued{url: rawURL, expiresAt: expiresAt, staleUntil: staleUntil, accountName: accountName}
		current, ok := p.lastIssuedURL.Load(cacheKey)
		if !ok {
			if _, loaded := p.lastIssuedURL.LoadOrStore(cacheKey, next); !loaded {
				p.cleanLastIssuedDownloadURLs(now)
				return
			}
			continue
		}
		previous, _ := current.(*downloadURLLastIssued)
		if previous != nil {
			if next.accountName == "" {
				next.accountName = previous.accountName
			}
			if !markStale && previous.url == rawURL && now.Before(previous.staleUntil) {
				next.staleUntil = previous.staleUntil
			}
		}
		if p.lastIssuedURL.CompareAndSwap(cacheKey, current, next) {
			p.cleanLastIssuedDownloadURLs(now)
			return
		}
	}
}

func (p *Plugin115) getLastIssuedDownloadURL(cacheKey string, now time.Time) (*downloadURLLastIssued, bool) {
	if cacheKey == "" {
		return nil, false
	}
	current, ok := p.lastIssuedURL.Load(cacheKey)
	if !ok {
		return nil, false
	}
	record, _ := current.(*downloadURLLastIssued)
	if record == nil || record.url == "" || now.After(record.expiresAt) {
		p.lastIssuedURL.CompareAndDelete(cacheKey, current)
		return nil, false
	}
	return record, true
}

func (p *Plugin115) previousDownloadURL(cacheKey string) string {
	if entry, ok := p.getDownloadCacheEntry(cacheKey); ok {
		return entry.url
	}
	if record, ok := p.getLastIssuedDownloadURL(cacheKey, time.Now()); ok {
		return record.url
	}
	return ""
}

func (p *Plugin115) getDownloadCacheEntry(cacheKey string) (*downloadURLCacheEntry, bool) {
	if cached, ok := p.downloadCache.Load(cacheKey); ok {
		entry, _ := cached.(*downloadURLCacheEntry)
		if entry != nil && time.Now().Before(entry.expiresAt) {
			return entry, true
		}
		p.downloadCache.Delete(cacheKey)
	}
	return nil, false
}

func (p *Plugin115) storeDownloadCacheEntry(cacheKey string, entry *downloadURLCacheEntry) {
	if entry == nil || entry.url == "" {
		return
	}
	now := time.Now()
	p.downloadCache.Store(cacheKey, entry)
	p.recordLastIssuedDownloadURLForAccount(firstNonEmptyString(entry.accountName, entry.driverName), cacheKey, entry.url, now, false)
	p.maybeCleanDownloadCache(now)
}

func (p *Plugin115) claimBackgroundRefresh(cacheKey string, now time.Time) bool {
	if cacheKey == "" {
		return false
	}
	if cached, ok := p.backgroundRefreshAt.Load(cacheKey); ok {
		if at, _ := cached.(time.Time); !at.IsZero() && now.Sub(at) < swrRefreshInterval {
			return false
		}
	}
	p.backgroundRefreshAt.Store(cacheKey, now)
	p.backgroundRefreshAt.Range(func(k, v any) bool {
		if at, _ := v.(time.Time); !at.IsZero() && now.Sub(at) > 2*swrRefreshInterval {
			p.backgroundRefreshAt.Delete(k)
		}
		return true
	})
	return true
}

func (p *Plugin115) spawnBackgroundRefresh(groupKey string, fetch func(context.Context) *redirectResolveResult) {
	parentCtx := p.backgroundContext()
	go func() {
		defer func() {
			if rec := recover(); rec != nil && p.logger != nil {
				p.logger.Error("后台异步刷新 115 直链缓存发生异常", zap.Any("panic", rec))
			}
		}()
		ch := p.downloadGroup.DoChan(groupKey, func() (any, error) {
			ctx, cancel := context.WithTimeout(parentCtx, redirectResolveTimeout)
			defer cancel()
			return fetch(ctx), nil
		})
		select {
		case <-ch:
		case <-parentCtx.Done():
		case <-time.After(redirectResolveTimeout):
		}
	}()
}

func (p *Plugin115) cleanDownloadCache(now time.Time) {
	p.downloadCacheLastClean.Store(now.UnixNano())
	p.downloadCacheWrites.Store(0)
	type kv struct {
		key       any
		value     any
		expiresAt time.Time
	}
	live := make([]kv, 0, 64)
	p.downloadCache.Range(func(k, v any) bool {
		entry, ok := v.(*downloadURLCacheEntry)
		if !ok || entry == nil || now.After(entry.expiresAt) {
			p.downloadCache.CompareAndDelete(k, v)
			return true
		}
		live = append(live, kv{key: k, value: v, expiresAt: entry.expiresAt})
		return true
	})
	if len(live) <= maxDownloadCacheEntries {
		return
	}
	sort.Slice(live, func(i, j int) bool { return live[i].expiresAt.Before(live[j].expiresAt) })
	for _, item := range live[:len(live)-maxDownloadCacheEntries] {
		p.downloadCache.CompareAndDelete(item.key, item.value)
	}
}

func (p *Plugin115) maybeCleanDownloadCache(now time.Time) {
	writes := p.downloadCacheWrites.Add(1)
	last := p.downloadCacheLastClean.Load()
	if writes < downloadCacheCleanWriteBurst && now.UnixNano()-last < int64(downloadCacheCleanInterval) {
		return
	}
	if !p.downloadCacheCleaning.CompareAndSwap(false, true) {
		return
	}
	defer p.downloadCacheCleaning.Store(false)
	p.cleanDownloadCache(now)
}

func (p *Plugin115) cleanLastIssuedDownloadURLs(now time.Time) {
	count := 0
	p.lastIssuedURL.Range(func(k, v any) bool {
		record, ok := v.(*downloadURLLastIssued)
		if !ok || record == nil || record.url == "" || now.After(record.expiresAt) {
			p.lastIssuedURL.Delete(k)
			return true
		}
		count++
		if count > maxDownloadCacheEntries {
			p.lastIssuedURL.Delete(k)
		}
		return true
	})
}

func pathFailureCacheKey(driverName, path115 string) string {
	return driverName + "|" + clean115Path(path115)
}

func (p *Plugin115) getCachedPathFailure(cacheKey string) (error, bool) {
	if cached, ok := p.pathFailureCache.Load(cacheKey); ok {
		entry := cached.(*pathFailureCacheEntry)
		if time.Now().Before(entry.expiresAt) {
			return entry.err, true
		}
		p.pathFailureCache.Delete(cacheKey)
	}
	return nil, false
}

func (p *Plugin115) cachePathFailure(cacheKey string, err error) {
	if err == nil {
		return
	}
	p.pathFailureCache.Store(cacheKey, &pathFailureCacheEntry{
		err:       err,
		expiresAt: time.Now().Add(30 * time.Second),
	})
	p.cleanPathFailureCache(time.Now())
}

func (p *Plugin115) cleanPathFailureCache(now time.Time) {
	count := 0
	p.pathFailureCache.Range(func(k, v any) bool {
		entry, ok := v.(*pathFailureCacheEntry)
		if !ok || entry == nil || now.After(entry.expiresAt) {
			p.pathFailureCache.Delete(k)
			return true
		}
		count++
		if count > maxShortCacheEntries {
			p.pathFailureCache.Delete(k)
		}
		return true
	})
}

func (p *Plugin115) cleanExpiredSticky() {
	now := time.Now()
	p.stickyMu.Lock()
	for key, se := range p.stickyMap {
		if se == nil || now.After(se.expiresAt) {
			delete(p.stickyMap, key)
		}
	}
	p.stickyMu.Unlock()
	p.coPlayMu.Lock()
	for key, session := range p.coPlaySessions {
		if now.After(session.ExpiresAt) {
			delete(p.coPlaySessions, key)
		}
	}
	p.coPlayMu.Unlock()
}

func (p *Plugin115) purgeDownloadCachesForAccount(accountName string) int {
	accountName = strings.TrimSpace(accountName)
	if accountName == "" {
		return 0
	}
	removed := 0
	removedKeys := make(map[string]struct{})
	p.downloadCache.Range(func(key, value any) bool {
		entry, _ := value.(*downloadURLCacheEntry)
		if entry == nil || (entry.accountName != accountName && entry.driverName != accountName) {
			return true
		}
		if p.downloadCache.CompareAndDelete(key, value) {
			removed++
		}
		if cacheKey, ok := key.(string); ok {
			removedKeys[cacheKey] = struct{}{}
		}
		return true
	})
	p.lastIssuedURL.Range(func(key, value any) bool {
		record, _ := value.(*downloadURLLastIssued)
		if record == nil {
			return true
		}
		cacheKey, _ := key.(string)
		_, linked := removedKeys[cacheKey]
		if record.accountName != accountName && !linked {
			return true
		}
		if p.lastIssuedURL.CompareAndDelete(key, value) {
			removed++
		}
		return true
	})
	p.instantRedirectCache.Range(func(key, value any) bool {
		entry, _ := value.(*instantRedirectCacheEntry)
		if entry == nil || entry.targetAccount != accountName {
			return true
		}
		if p.instantRedirectCache.CompareAndDelete(key, value) {
			removed++
		}
		return true
	})
	sourceDLCachePrefix := accountName + "|"
	p.instantSourceDLCache.Range(func(key, _ any) bool {
		cacheKey, ok := key.(string)
		if !ok || !strings.HasPrefix(cacheKey, sourceDLCachePrefix) {
			return true
		}
		p.instantSourceDLCache.Delete(key)
		removed++
		return true
	})
	sourceCachePrefix := "source|" + accountName + "|"
	p.instantSourceCache.Range(func(key, _ any) bool {
		cacheKey, ok := key.(string)
		if !ok || !strings.HasPrefix(cacheKey, sourceCachePrefix) {
			return true
		}
		p.instantSourceCache.Delete(key)
		removed++
		return true
	})
	return removed
}

func (p *Plugin115) purgeAllDownloadCaches() int {
	removed := 0
	for _, cache := range []*sync.Map{
		&p.downloadCache,
		&p.lastIssuedURL,
		&p.instantRedirectCache,
		&p.instantSourceCache,
		&p.instantSourceDLCache,
	} {
		cache.Range(func(key, _ any) bool {
			cache.Delete(key)
			removed++
			return true
		})
	}
	return removed
}

func (p *Plugin115) purgeDownloadCachesByKeyMatch(match func(cacheKey string) bool) int {
	removed := 0
	for _, cache := range []*sync.Map{&p.downloadCache, &p.lastIssuedURL} {
		cache.Range(func(key, value any) bool {
			cacheKey, ok := key.(string)
			if !ok || match == nil || !match(cacheKey) {
				return true
			}
			if cache.CompareAndDelete(key, value) {
				removed++
			}
			return true
		})
	}
	return removed
}

func (p *Plugin115) purgeDownloadCachesForPickCode(pickCode string) int {
	pickCode = strings.TrimSpace(pickCode)
	if pickCode == "" {
		return 0
	}
	base := "__pickcode:" + pickCode
	removed := p.purgeDownloadCachesByKeyMatch(func(cacheKey string) bool {
		return cacheKey == base || strings.HasPrefix(cacheKey, base+"|")
	})
	p.instantRedirectCache.Range(func(key, value any) bool {
		entry, _ := value.(*instantRedirectCacheEntry)
		if entry != nil && entry.pickCode == pickCode {
			if p.instantRedirectCache.CompareAndDelete(key, value) {
				removed++
			}
		}
		return true
	})
	return removed
}

func (p *Plugin115) purgeDownloadCachesForPath(path string) int {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0
	}
	cleanTarget := clean115Path(path)
	matchesTarget := func(cacheKey, target string) bool {
		if target == "" {
			return false
		}
		if cacheKey == target {
			return true
		}
		if !strings.HasPrefix(cacheKey, target+"|") {
			return false
		}
		rest := cacheKey[len(target)+1:]
		return strings.HasPrefix(rest, "ua=") || strings.HasPrefix(rest, "ip=")
	}
	removed := p.purgeDownloadCachesByKeyMatch(func(cacheKey string) bool {
		return matchesTarget(cacheKey, path) || (cleanTarget != path && matchesTarget(cacheKey, cleanTarget))
	})
	p.instantRedirectCache.Range(func(key, _ any) bool {
		cacheKey, ok := key.(string)
		if ok && strings.HasPrefix(cacheKey, "instant|"+cleanTarget+"|") {
			p.instantRedirectCache.Delete(key)
			removed++
		}
		return true
	})
	return removed
}
