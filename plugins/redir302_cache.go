package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	neturl "net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/Qoo-330ml/Hexgate/internal/playbackstate"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type pathFailureCacheEntry struct {
	err       error
	expiresAt time.Time
}

type downloadRefreshEntry struct {
	rangeHeader string
	count       int
	expiresAt   time.Time
}

type timedStringEntry struct {
	value     string
	expiresAt time.Time
}

func (r *Redir302) stickyCleanupLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.cleanExpiredSticky()
			r.cleanMemoryCaches(time.Now())
		}
	}
}

func (r *Redir302) cleanExpiredSticky() {
	now := time.Now()
	count := 0
	r.stickyMap.Range(func(key, value any) bool {
		se := value.(*stickyEntry)
		if now.After(se.expiresAt) {
			r.stickyMap.Delete(key)
			count++
		}
		return true
	})
	if count > 0 && r.logger != nil {
		r.logger.Info("已清理过期播放粘性会话缓存", zap.Int("count", count))
	}
}

func (r *Redir302) cleanMemoryCaches(now time.Time) {
	r.cleanDownloadCache(now)
	r.cleanLastIssuedDownloadURLs(now)
	r.cleanPathFailureCache(now)
	r.cleanDownloadRefreshCache(now)
	r.cleanTimedStringCache(&r.embyItemUserCache, now)
	r.cleanTimedStringCache(&r.sourceUserCache, now)
}

func (r *Redir302) cleanDownloadCache(now time.Time) {
	r.downloadCacheLastClean.Store(now.UnixNano())
	r.downloadCacheWrites.Store(0)
	type kv struct {
		key       any
		value     any
		expiresAt time.Time
	}
	live := make([]kv, 0, 64)
	r.downloadCache.Range(func(k, v any) bool {
		entry, ok := v.(*downloadURLCacheEntry)
		if !ok || entry == nil || now.After(entry.expiresAt) {
			r.downloadCache.CompareAndDelete(k, v)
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
		r.downloadCache.CompareAndDelete(item.key, item.value)
	}
}

func (r *Redir302) maybeCleanDownloadCache(now time.Time) {
	writes := r.downloadCacheWrites.Add(1)
	last := r.downloadCacheLastClean.Load()
	if writes < downloadCacheCleanWriteBurst && now.UnixNano()-last < int64(downloadCacheCleanInterval) {
		return
	}
	if !r.downloadCacheCleaning.CompareAndSwap(false, true) {
		return
	}
	defer r.downloadCacheCleaning.Store(false)
	r.cleanDownloadCache(now)
}

func (r *Redir302) getDownloadCacheEntry(cacheKey string) (*downloadURLCacheEntry, bool) {
	if cached, ok := r.downloadCache.Load(cacheKey); ok {
		entry, _ := cached.(*downloadURLCacheEntry)
		if entry != nil && time.Now().Before(entry.expiresAt) {
			return entry, true
		}
		r.downloadCache.Delete(cacheKey)
	}
	return nil, false
}

func (r *Redir302) storeDownloadCacheEntry(cacheKey string, entry *downloadURLCacheEntry) {
	if entry == nil || entry.url == "" {
		return
	}
	now := time.Now()
	if entry.createdAt.IsZero() {
		entry.createdAt = now
	}
	r.downloadCache.Store(cacheKey, entry)
	r.recordLastIssuedDownloadURLForAccount(firstNonEmptyString(entry.accountName, entry.driverName), cacheKey, entry.url, now, false)
	r.maybeCleanDownloadCache(now)
}

func (r *Redir302) cleanLastIssuedDownloadURLs(now time.Time) {
	count := 0
	r.lastIssuedURL.Range(func(k, v any) bool {
		record, ok := v.(*downloadURLLastIssued)
		if !ok || record == nil || record.url == "" || now.After(record.expiresAt) {
			r.lastIssuedURL.Delete(k)
			return true
		}
		count++
		if count > maxDownloadCacheEntries {
			r.lastIssuedURL.Delete(k)
		}
		return true
	})
}

func (r *Redir302) lastIssuedRetention(rawURL string, now time.Time) time.Duration {
	retention := r.downloadCacheTTL(rawURL, now)
	if retention < redirectRefreshStaleWindow {
		retention = redirectRefreshStaleWindow
	}
	return retention
}

func (r *Redir302) recordLastIssuedDownloadURL(cacheKey, rawURL string, now time.Time, markStale bool) {
	r.recordLastIssuedDownloadURLForAccount("", cacheKey, rawURL, now, markStale)
}

func (r *Redir302) recordLastIssuedDownloadURLForAccount(accountName, cacheKey, rawURL string, now time.Time, markStale bool) {
	if cacheKey == "" || rawURL == "" {
		return
	}
	accountName = strings.TrimSpace(accountName)
	expiresAt := now.Add(r.lastIssuedRetention(rawURL, now))
	staleUntil := time.Time{}
	if markStale {
		staleUntil = now.Add(redirectRefreshStaleWindow)
	}
	for {
		next := &downloadURLLastIssued{url: rawURL, expiresAt: expiresAt, staleUntil: staleUntil, accountName: accountName}
		current, ok := r.lastIssuedURL.Load(cacheKey)
		if !ok {
			if _, loaded := r.lastIssuedURL.LoadOrStore(cacheKey, next); !loaded {
				r.cleanLastIssuedDownloadURLs(now)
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
		if r.lastIssuedURL.CompareAndSwap(cacheKey, current, next) {
			r.cleanLastIssuedDownloadURLs(now)
			return
		}
	}
}

func (r *Redir302) getLastIssuedDownloadURL(cacheKey string, now time.Time) (*downloadURLLastIssued, bool) {
	if cacheKey == "" {
		return nil, false
	}
	current, ok := r.lastIssuedURL.Load(cacheKey)
	if !ok {
		return nil, false
	}
	record, _ := current.(*downloadURLLastIssued)
	if record == nil || record.url == "" || now.After(record.expiresAt) {
		r.lastIssuedURL.CompareAndDelete(cacheKey, current)
		return nil, false
	}
	return record, true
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

func (r *Redir302) downloadCacheTTL(rawURL string, now time.Time) time.Duration {
	fallback := time.Duration(r.CacheTTL) * time.Second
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

func (r *Redir302) downloadURLCacheTTL(cacheKey, rawURL string, now time.Time) time.Duration {
	if record, ok := r.getLastIssuedDownloadURL(cacheKey, now); ok && record.url == rawURL && now.Before(record.staleUntil) {
		return redirectRefreshUnchangedTTL
	}
	return r.downloadCacheTTL(rawURL, now)
}

func (r *Redir302) previousDownloadURL(cacheKey string) string {
	if entry, ok := r.getDownloadCacheEntry(cacheKey); ok {
		return entry.url
	}
	if record, ok := r.getLastIssuedDownloadURL(cacheKey, time.Now()); ok {
		return record.url
	}
	return ""
}

func (r *Redir302) markPlaybackLease(accountName, sourceKey, clientIP, userAgent string) {
	playbackstate.Mark(accountName, sourceKey, clientIP, userAgent, playbackLeaseTTL)
	if accountName == "" {
		return
	}
	resolver := r.poolResolver
	has115Pool := len(r.snapshotDriverEntries()) > 0
	if resolver == nil && !has115Pool {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		target := resolver
		if target == nil {
			var err error
			target, _, err = r.activePoolResolver(ctx)
			if err != nil || target == nil {
				return
			}
		}
		_, _ = target.TouchStreamLease(ctx, vfsplugin.StreamLeaseRequest{
			Account:   accountName,
			SourceKey: sourceKey,
			ClientIP:  clientIP,
			UserAgent: userAgent,
			TTLSec:    int(playbackLeaseTTL.Seconds()),
		})
	}()
}

func (r *Redir302) hasPlaybackLease(accountName, sourceKey, clientIP, userAgent string) bool {
	return playbackstate.HasLease(accountName, sourceKey, clientIP, userAgent)
}

func (r *Redir302) hasPlaybackLeaseForSource(sourceKey, clientIP, userAgent string) bool {
	return playbackstate.HasLeaseForSource(sourceKey, clientIP, userAgent)
}

func (r *Redir302) hasActivePlaybackForAccount(accountName string) bool {
	return playbackstate.HasActiveAccount(accountName)
}

func playbackSourceKey(source string) string {
	source = strings.TrimSpace(source)
	if source == "" || strings.HasPrefix(source, embyPickCodeCachePrefix) {
		return source
	}
	return "path:" + source
}

func (r *Redir302) cleanPathFailureCache(now time.Time) {
	count := 0
	r.pathFailureCache.Range(func(k, v any) bool {
		entry, ok := v.(*pathFailureCacheEntry)
		if !ok || entry == nil || now.After(entry.expiresAt) {
			r.pathFailureCache.Delete(k)
			return true
		}
		count++
		if count > maxShortCacheEntries {
			r.pathFailureCache.Delete(k)
		}
		return true
	})
}

func (r *Redir302) cleanDownloadRefreshCache(now time.Time) {
	count := 0
	r.downloadRefreshMu.Lock()
	defer r.downloadRefreshMu.Unlock()
	r.downloadRefreshCache.Range(func(k, v any) bool {
		entry, ok := v.(*downloadRefreshEntry)
		if !ok || entry == nil || now.After(entry.expiresAt) {
			r.downloadRefreshCache.Delete(k)
			return true
		}
		count++
		if count > maxShortCacheEntries {
			r.downloadRefreshCache.Delete(k)
		}
		return true
	})
}

func (r *Redir302) cleanTimedStringCache(cache *sync.Map, now time.Time) {
	count := 0
	cache.Range(func(k, v any) bool {
		entry, ok := v.(*timedStringEntry)
		if !ok || entry == nil || now.After(entry.expiresAt) {
			cache.Delete(k)
			return true
		}
		count++
		if count > maxShortCacheEntries {
			cache.Delete(k)
		}
		return true
	})
}

func storeTimedString(cache *sync.Map, key, value string, ttl time.Duration) {
	if key == "" || value == "" {
		return
	}
	cache.Store(key, &timedStringEntry{
		value:     value,
		expiresAt: time.Now().Add(ttl),
	})
}

func loadTimedString(cache *sync.Map, key string) (string, bool) {
	if key == "" {
		return "", false
	}
	raw, ok := cache.Load(key)
	if !ok {
		return "", false
	}
	entry, ok := raw.(*timedStringEntry)
	if !ok || entry == nil || time.Now().After(entry.expiresAt) {
		cache.Delete(key)
		return "", false
	}
	return entry.value, true
}

type downloadURLCacheEntry struct {
	url         string
	createdAt   time.Time
	expiresAt   time.Time
	header      http.Header
	streamMode  vfsplugin.StreamMode
	fileName    string
	driverName  string
	driverType  string
	accountName string
}

// DirectCacheItem 描述一条活跃 302 直链缓存的可视化摘要（脱敏，不暴露完整签名直链）。
type DirectCacheItem struct {
	Key             string    `json:"key"`
	FileName        string    `json:"file_name"`
	Source          string    `json:"source"`
	PickCode        string    `json:"pick_code,omitempty"`
	UserAgent       string    `json:"user_agent,omitempty"`
	DriverName      string    `json:"driver_name"`
	DriverType      string    `json:"driver_type"`
	AccountName     string    `json:"account_name"`
	CDNHost         string    `json:"cdn_host,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	ExpiresAt       time.Time `json:"expires_at"`
	TTLRemainingSec int64     `json:"ttl_remaining_sec"`
}

func parseDirectCacheKeyMetadata(cacheKey string) (source, pickCode, userAgent string) {
	parts := strings.Split(cacheKey, "|")
	if len(parts) == 0 {
		return cacheKey, "", ""
	}
	head := parts[0]
	if strings.HasPrefix(head, "__pickcode:") {
		pickCode = strings.TrimPrefix(head, "__pickcode:")
		source = "pickcode:" + pickCode
	} else {
		source = head
	}
	for _, seg := range parts[1:] {
		if strings.HasPrefix(seg, "ua=") {
			userAgent = strings.TrimPrefix(seg, "ua=")
		}
	}
	return source, pickCode, userAgent
}

func (r *Redir302) listDirectCacheEntries(now time.Time) []DirectCacheItem {
	items := make([]DirectCacheItem, 0, 32)
	r.downloadCache.Range(func(k, v any) bool {
		cacheKey, ok := k.(string)
		if !ok || cacheKey == "" {
			return true
		}
		entry, ok := v.(*downloadURLCacheEntry)
		if !ok || entry == nil || !now.Before(entry.expiresAt) {
			return true
		}
		source, pickCode, ua := parseDirectCacheKeyMetadata(cacheKey)
		cdnHost := ""
		if u, err := neturl.Parse(entry.url); err == nil {
			cdnHost = u.Host
		}
		createdAt := entry.createdAt
		if createdAt.IsZero() {
			createdAt = now
		}
		ttlRem := int64(entry.expiresAt.Sub(now).Seconds())
		if ttlRem < 0 {
			ttlRem = 0
		}
		items = append(items, DirectCacheItem{
			Key:             cacheKey,
			FileName:        entry.fileName,
			Source:          source,
			PickCode:        pickCode,
			UserAgent:       ua,
			DriverName:      entry.driverName,
			DriverType:      entry.driverType,
			AccountName:     firstNonEmptyString(entry.accountName, entry.driverName),
			CDNHost:         cdnHost,
			CreatedAt:       createdAt,
			ExpiresAt:       entry.expiresAt,
			TTLRemainingSec: ttlRem,
		})
		return true
	})
	sort.Slice(items, func(i, j int) bool {
		if !items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].CreatedAt.After(items[j].CreatedAt)
		}
		return items[i].Key < items[j].Key
	})
	return items
}

func (r *Redir302) deleteDirectCacheEntry(cacheKey string) bool {
	cacheKey = strings.TrimSpace(cacheKey)
	if cacheKey == "" {
		return false
	}
	_, loadedDL := r.downloadCache.LoadAndDelete(cacheKey)
	_, loadedLast := r.lastIssuedURL.LoadAndDelete(cacheKey)
	return loadedDL || loadedLast
}

func (r *Redir302) handleDirectCache(w http.ResponseWriter, req *http.Request) error {
	switch req.Method {
	case http.MethodGet:
		now := time.Now()
		items := r.listDirectCacheEntries(now)
		resp := map[string]any{
			"count":                   len(items),
			"items":                   items,
			"cache_ttl":               r.CacheTTL,
			"playback_preheat":        r.getPlaybackPreheat(),
			"detail_preheat_enabled":  r.getDetailPreheat(),
			"detail_preheat_delay_ms": int(r.getDetailPreheatDelay().Milliseconds()),
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		return json.NewEncoder(w).Encode(resp)

	case http.MethodDelete:
		key := strings.TrimSpace(req.URL.Query().Get("key"))
		removed := 0
		var pluginReq *vfsplugin.StreamInvalidateRequest
		if key != "" {
			if r.deleteDirectCacheEntry(key) {
				removed = 1
			}
			source, pickCode, _ := parseDirectCacheKeyMetadata(key)
			if pickCode != "" {
				pluginReq = &vfsplugin.StreamInvalidateRequest{PickCode: pickCode}
			} else if source != "" {
				pluginReq = &vfsplugin.StreamInvalidateRequest{Ref: source}
			}
		} else {
			removed = r.purgeAllDownloadCaches()
			pluginReq = &vfsplugin.StreamInvalidateRequest{All: true}
		}
		if pluginReq != nil {
			if pool, _, _ := r.activePoolResolver(req.Context()); pool != nil {
				if pResp, pErr := pool.InvalidateStreamCache(req.Context(), *pluginReq); pErr == nil && pResp != nil {
					removed += pResp.Removed
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		return json.NewEncoder(w).Encode(map[string]any{
			"status":  "ok",
			"removed": removed,
		})

	default:
		w.Header().Set("Allow", "GET, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil
	}
}

type downloadURLLastIssued struct {
	url         string
	expiresAt   time.Time
	staleUntil  time.Time
	accountName string
}

func (r *Redir302) purgeDownloadCachesForAccount(accountName string) int {
	accountName = strings.TrimSpace(accountName)
	if accountName == "" {
		return 0
	}

	removed := 0
	removedKeys := make(map[string]struct{})
	r.downloadCache.Range(func(key, value any) bool {
		entry, _ := value.(*downloadURLCacheEntry)
		if entry == nil || (entry.accountName != accountName && entry.driverName != accountName) {
			return true
		}
		if r.downloadCache.CompareAndDelete(key, value) {
			removed++
		}
		if cacheKey, ok := key.(string); ok {
			removedKeys[cacheKey] = struct{}{}
		}
		return true
	})

	r.lastIssuedURL.Range(func(key, value any) bool {
		record, _ := value.(*downloadURLLastIssued)
		if record == nil {
			return true
		}
		cacheKey, _ := key.(string)
		_, linkedToRemovedEntry := removedKeys[cacheKey]
		if record.accountName != accountName && !linkedToRemovedEntry {
			return true
		}
		if r.lastIssuedURL.CompareAndDelete(key, value) {
			removed++
		}
		return true
	})

	return removed
}

func (r *Redir302) purgeAllDownloadCaches() int {
	removed := 0
	for _, cache := range []*sync.Map{
		&r.downloadCache,
		&r.lastIssuedURL,
	} {
		cache.Range(func(key, _ any) bool {
			cache.Delete(key)
			removed++
			return true
		})
	}
	return removed
}

func (r *Redir302) purgeDownloadCachesByKeyMatch(match func(cacheKey string) bool) int {
	removed := 0
	for _, cache := range []*sync.Map{&r.downloadCache, &r.lastIssuedURL} {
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

func (r *Redir302) purgeDownloadCachesForPickCode(pickCode string) int {
	pickCode = strings.TrimSpace(pickCode)
	if pickCode == "" {
		return 0
	}
	base := "__pickcode:" + pickCode
	return r.purgeDownloadCachesByKeyMatch(func(cacheKey string) bool {
		return cacheKey == base || strings.HasPrefix(cacheKey, base+"|")
	})
}

func (r *Redir302) purgeDownloadCachesForPath(path string) int {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0
	}
	return r.purgeDownloadCachesByKeyMatch(func(cacheKey string) bool {
		if cacheKey == path {
			return true
		}
		if !strings.HasPrefix(cacheKey, path+"|") {
			return false
		}
		rest := cacheKey[len(path)+1:]
		return strings.HasPrefix(rest, "ua=") || strings.HasPrefix(rest, "ip=") || strings.HasPrefix(rest, "uk=")
	})
}
