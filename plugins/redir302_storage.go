package plugins

import (
	"context"
	"fmt"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const embyStorageCachePrefix = "storage:"

func embyStorageCacheValue(storageName, storagePath string) string {
	name := strings.TrimSpace(storageName)
	path := strings.TrimSpace(storagePath)
	if name == "" || path == "" {
		return ""
	}
	return embyStorageCachePrefix + neturl.QueryEscape(name) + "\x00" + path
}

func embyStorageFromCacheValue(value string) (storageName, storagePath string, ok bool) {
	rest, matched := strings.CutPrefix(value, embyStorageCachePrefix)
	if !matched {
		return "", "", false
	}
	encodedName, path, found := strings.Cut(rest, "\x00")
	if !found || encodedName == "" || path == "" {
		return "", "", false
	}
	name, err := neturl.QueryUnescape(encodedName)
	if err != nil || strings.TrimSpace(name) == "" {
		return "", "", false
	}
	return name, path, true
}

func normalizeStorageStreamPath(filePath string) string {
	p := strings.TrimSpace(filePath)
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "id:") || strings.HasPrefix(p, "/") {
		return p
	}
	return "/" + p
}

func storageStreamCacheKey(storageName, normalizedPath, userAgent string) string {
	return "storage:" + strings.TrimSpace(storageName) + ":" + normalizedPath + "|ua=" + strings.TrimSpace(userAgent)
}

func storageCacheTTL(res *vfsplugin.StreamResolution) time.Duration {
	if res == nil || res.CacheTTLSec <= 0 {
		return 0
	}
	raw := time.Duration(res.CacheTTLSec) * time.Second
	ttl := raw - downloadURLSafetyMarginFor(raw)
	if ttl < minDownloadCacheTTL {
		if raw <= minDownloadCacheTTL {
			return 0
		}
		ttl = minDownloadCacheTTL
	}
	if ttl > maxDownloadCacheTTL {
		ttl = maxDownloadCacheTTL
	}
	return ttl
}

func cloneHTTPHeader(src http.Header) http.Header {
	if len(src) == 0 {
		return nil
	}
	return src.Clone()
}

func storageEntryKind(entry *driverEntry) string {
	if entry == nil {
		return ""
	}
	if entry.vfsDriver != nil {
		return string(entry.vfsDriver.Kind())
	}
	return "storage"
}

func (r *Redir302) findStorageEntry(name string) *driverEntry {
	return r.findStorageEntryForUser(name, "")
}

func (r *Redir302) findStorageEntryForUser(name, embyUserID string) *driverEntry {
	if r == nil {
		return nil
	}
	entries := r.snapshotStorageEntries()
	target := strings.TrimSpace(name)
	userID := strings.TrimSpace(embyUserID)

	if target != "" {
		for _, entry := range entries {
			if entry == nil {
				continue
			}
			if strings.EqualFold(entry.name, target) || strings.EqualFold(entry.configName, target) {
				return entry
			}
		}
		return nil
	}

	if userID != "" {
		for _, entry := range entries {
			if entry == nil {
				continue
			}
			for _, boundID := range entry.boundEmbyUsers {
				if strings.EqualFold(boundID, userID) {
					return entry
				}
			}
		}
	}

	var best *driverEntry
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		if best == nil || entry.priority > best.priority {
			best = entry
		}
	}
	return best
}

func hasNonUAStreamHeaders(hdr http.Header) bool {
	for k := range hdr {
		if !strings.EqualFold(k, "User-Agent") {
			return true
		}
	}
	return false
}

type storageResolveOutcome struct {
	res        *vfsplugin.StreamResolution
	storageTyp string
}

func (r *Redir302) resolveStorageStream(ctx context.Context, entry *driverEntry, filePath, clientIP, embyUserID, userAgent string, forceRefresh bool) (*vfsplugin.StreamResolution, string, string, error) {
	if entry == nil || (entry.vfsDriver == nil && entry.resolveStreamFunc == nil) {
		return nil, "storage_missing", "", fmt.Errorf("存储实例不可用")
	}
	normPath := normalizeStorageStreamPath(filePath)
	storageType := storageEntryKind(entry)
	cacheKey := storageStreamCacheKey(entry.name, normPath, userAgent)

	if !forceRefresh {
		if cached, ok := r.getDownloadCacheEntry(cacheKey); ok {
			mode := cached.streamMode
			if mode == "" {
				mode = vfsplugin.StreamModeRedirect
			}
			resolvedType := firstNonEmptyString(cached.driverType, storageType)
			return &vfsplugin.StreamResolution{
				URL:        cached.url,
				FileName:   cached.fileName,
				Header:     cloneHTTPHeader(cached.header),
				Mode:       mode,
				Account:    firstNonEmptyString(cached.accountName, entry.name),
				DriverType: resolvedType,
			}, "cache hit", resolvedType, nil
		}
	}

	sfKey := cacheKey
	if forceRefresh {
		sfKey += "|refresh"
	}
	req := vfsplugin.StreamRequest{
		Ref:          normPath,
		ClientIP:     clientIP,
		UserAgent:    userAgent,
		UserKey:      r.userKeyForEmbyUser(embyUserID),
		ForceRefresh: forceRefresh,
	}

	val, err, _ := r.downloadGroup.Do(sfKey, func() (any, error) {
		resolveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), redirectResolveTimeout)
		defer cancel()

		// Rate limiting and concurrency are enforced uniformly inside entry.vfsDriver's HostPolicy;
		// do not double-limit with entry.downloadLimiter here.
		var (
			res        *vfsplugin.StreamResolution
			resolveErr error
		)
		if entry.resolveStreamFunc != nil {
			res, resolveErr = entry.resolveStreamFunc(resolveCtx, req)
		} else {
			res, resolveErr = entry.vfsDriver.ResolveStreamWithContext(resolveCtx, req)
		}
		if resolveErr != nil {
			return nil, resolveErr
		}
		if res == nil || strings.TrimSpace(res.URL) == "" {
			return nil, fmt.Errorf("存储驱动返回空直链")
		}
		resolvedType := firstNonEmptyString(res.DriverType, storageType)
		mode := res.Mode
		if mode == "" {
			mode = vfsplugin.StreamModeRedirect
		}
		cloned := *res
		cloned.Mode = mode
		cloned.DriverType = resolvedType
		cloned.Header = cloneHTTPHeader(res.Header)

		if ttl := storageCacheTTL(&cloned); ttl > 0 {
			now := time.Now()
			r.storeDownloadCacheEntry(cacheKey, &downloadURLCacheEntry{
				url:         cloned.URL,
				createdAt:   now,
				expiresAt:   now.Add(ttl),
				header:      cloneHTTPHeader(cloned.Header),
				streamMode:  cloned.Mode,
				fileName:    cloned.FileName,
				driverName:  entry.name,
				driverType:  resolvedType,
				accountName: firstNonEmptyString(cloned.Account, entry.name),
			})
		}
		return &storageResolveOutcome{res: &cloned, storageTyp: resolvedType}, nil
	})
	if err != nil {
		return nil, "storage_resolve_failed", storageType, err
	}
	outcome := val.(*storageResolveOutcome)
	resCopy := *outcome.res
	resCopy.Header = cloneHTTPHeader(outcome.res.Header)
	return &resCopy, outcome.storageTyp, outcome.storageTyp, nil
}

func (r *Redir302) resolveStoragePlaybackStream(ctx context.Context, storageName, filePath, clientIP, embyUserID, userAgent string, forceRefresh bool) (directURL, fileName, trace, storageType, resolvedName string) {
	entry := r.findStorageEntryForUser(storageName, embyUserID)
	if entry == nil || (entry.vfsDriver == nil && entry.resolveStreamFunc == nil) {
		return "", "", "storage_missing", "", ""
	}
	res, resolveTrace, resolvedType, err := r.resolveStorageStream(ctx, entry, filePath, clientIP, embyUserID, userAgent, forceRefresh)
	if err != nil || res == nil || strings.TrimSpace(res.URL) == "" {
		return "", "", "storage_resolve_failed", resolvedType, entry.name
	}
	sourceKey := playbackSourceKey(storageName + ":" + normalizeStorageStreamPath(filePath))
	r.markPlaybackLease(entry.name, sourceKey, clientIP, userAgent)
	if res.Mode == vfsplugin.StreamModeRedirect && !hasNonUAStreamHeaders(res.Header) {
		return res.URL, res.FileName, resolveTrace, resolvedType, entry.name
	}
	return "", res.FileName, "storage_proxy", resolvedType, entry.name
}

func (r *Redir302) serveStorageStream(w http.ResponseWriter, req *http.Request, next caddyhttp.Handler, storageName, filePath, clientIP, embyUserID, userAgent string) error {
	if strings.TrimSpace(embyUserID) == "" {
		embyUserID = embyUserIDFromRequest(req)
	}
	if strings.TrimSpace(embyUserID) == "" {
		if cachedUserID, ok := loadTimedString(&r.sourceUserCache, clientIP+"|"+embyStorageCacheValue(storageName, filePath)); ok {
			embyUserID = cachedUserID
		}
	}
	entry := r.findStorageEntryForUser(storageName, embyUserID)
	if entry == nil || (entry.vfsDriver == nil && entry.resolveStreamFunc == nil) {
		if r.logger != nil {
			r.logger.Warn("未找到对应的自定义网盘存储配置", zap.String("storage", storageName), zap.String("path", filePath))
		}
		http.Error(w, "未找到对应的存储实例", http.StatusNotFound)
		return nil
	}

	normPath := normalizeStorageStreamPath(filePath)
	sourceKey := playbackSourceKey(storageName + ":" + normPath)
	forceRefresh := !r.hasPlaybackLeaseForSource(sourceKey, clientIP, userAgent) && r.shouldForceRefreshPlayback(clientIP, sourceKey, userAgent, req.Method, req.Header.Get("Range"))
	res, _, storageType, err := r.resolveStorageStream(req.Context(), entry, normPath, clientIP, embyUserID, userAgent, forceRefresh)
	if err != nil || res == nil || strings.TrimSpace(res.URL) == "" {
		if r.logger != nil {
			r.logger.Warn("解析自定义网盘播放直链失败",
				zap.String("storage", storageName),
				zap.String("path", normPath),
				zap.Error(err))
		}
		http.Error(w, "解析存储播放直链失败", http.StatusBadGateway)
		return nil
	}

	if !r.acquireReadSlot(entry.name, sourceKey, clientIP, userAgent) {
		http.Error(w, "网盘并发播放路数已达上限，请稍后再试", http.StatusServiceUnavailable)
		return nil
	}
	r.markPlaybackLease(entry.name, sourceKey, clientIP, userAgent)

	r.logPlaybackEvent("STRM", "存储="+storageName+" 路径="+normPath, clientIP, entry.name, storageType, entry.name)

	if res.Mode == vfsplugin.StreamModeProxy {
		client := r.relayHTTPClient()
		if entry.vfsDriver != nil {
			if customClient := entry.vfsDriver.CDNClient(); customClient != nil {
				cloned := *customClient
				cloned.CheckRedirect = stripCrossOriginCredentials
				client = &cloned
			}
		}
		refresh := func(refreshCtx context.Context) (string, http.Header, bool) {
			refreshedRes, _, _, rErr := r.resolveStorageStream(refreshCtx, entry, normPath, clientIP, embyUserID, userAgent, true)
			if rErr != nil || refreshedRes == nil || strings.TrimSpace(refreshedRes.URL) == "" {
				return "", nil, false
			}
			return refreshedRes.URL, refreshedRes.Header, true
		}
		r.proxyCDNWithClient(w, req, res.URL, client, res.Header, res.FileName, refresh)
		return nil
	}

	r.redirectCDN(w, req, res.URL, res.FileName, res.Header)
	return nil
}
