package plugins

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const maxAdminStreamResolveBytes = 64 << 10

type adminStreamResolveRequest struct {
	InstanceID   string `json:"instance_id,omitempty"`
	Storage      string `json:"storage,omitempty"`
	PickCode     string `json:"pick_code,omitempty"`
	Path         string `json:"path,omitempty"`
	UserKey      string `json:"user_key,omitempty"`
	UserAgent    string `json:"user_agent,omitempty"`
	ClientIP     string `json:"client_ip,omitempty"`
	ForceRefresh bool   `json:"force_refresh,omitempty"`
}

type adminStreamResolveResponse struct {
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers,omitempty"`
	FileName    string            `json:"file_name,omitempty"`
	FileSize    int64             `json:"file_size,omitempty"`
	PickCode    string            `json:"pick_code,omitempty"`
	CacheTTLSec int               `json:"cache_ttl_sec,omitempty"`
	Account     string            `json:"account,omitempty"`
	DriverType  string            `json:"driver_type,omitempty"`
	CacheHit    bool              `json:"cache_hit,omitempty"`
	Trace       string            `json:"trace,omitempty"`
}

func flattenStreamHeaders(hdr http.Header) map[string]string {
	if len(hdr) == 0 {
		return nil
	}
	out := make(map[string]string, len(hdr))
	for k, vals := range hdr {
		if len(vals) == 0 {
			continue
		}
		v := strings.TrimSpace(vals[0])
		if v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func writeAdminJSON(w http.ResponseWriter, status int, payload any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(payload)
}

func (r *Redir302) resolveOpaqueShareUserKey(rawUserKey string) string {
	raw := strings.TrimSpace(rawUserKey)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "uk_") {
		return raw
	}
	return r.userKeyForEmbyUser(raw)
}

func (r *Redir302) handleAdminStreamResolve(w http.ResponseWriter, req *http.Request) error {
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		return writeAdminJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}

	var in adminStreamResolveRequest
	dec := json.NewDecoder(io.LimitReader(req.Body, maxAdminStreamResolveBytes))
	if err := dec.Decode(&in); err != nil {
		return writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json body"})
	}

	pickCode := strings.TrimSpace(in.PickCode)
	filePath := strings.TrimSpace(in.Path)
	if pickCode == "" && filePath == "" {
		return writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": "pick_code or path is required"})
	}

	rawUser := strings.TrimSpace(in.UserKey)
	userKey := r.resolveOpaqueShareUserKey(rawUser)
	userAgent := normalizeUserAgent(in.UserAgent)
	clientIP := strings.TrimSpace(in.ClientIP)
	instanceID := strings.TrimSpace(in.InstanceID)
	storageName := strings.TrimSpace(in.Storage)

	// Route non-115 custom storage plugins (WebDAV / OpenList / etc.) when requested.
	if storageName != "" {
		entry := r.findStorageEntryForUser(storageName, rawUser)
		if entry == nil || (entry.vfsDriver == nil && entry.resolveStreamFunc == nil) {
			return writeAdminJSON(w, http.StatusNotFound, map[string]any{"error": "storage instance not found"})
		}
		target := filePath
		if target == "" {
			target = pickCode
		}
		res, trace, resolvedType, err := r.resolveStorageStream(req.Context(), entry, target, clientIP, rawUser, userAgent, in.ForceRefresh)
		if err != nil || res == nil || strings.TrimSpace(res.URL) == "" {
			msg := "storage stream resolve failed"
			if err != nil {
				msg = err.Error()
			}
			return writeAdminJSON(w, http.StatusBadGateway, map[string]any{"error": msg})
		}
		ttlSec := res.CacheTTLSec
		if ttlSec <= 0 {
			if cached, ok := r.getDownloadCacheEntry(storageStreamCacheKey(entry.name, normalizeStorageStreamPath(target), userAgent)); ok {
				if rem := int(time.Until(cached.expiresAt).Seconds()); rem > 0 {
					ttlSec = rem
				}
			}
		}
		return writeAdminJSON(w, http.StatusOK, adminStreamResolveResponse{
			URL:         res.URL,
			Headers:     flattenStreamHeaders(res.Header),
			FileName:    res.FileName,
			FileSize:    res.FileSize,
			PickCode:    firstNonEmptyString(res.Ref, pickCode),
			CacheTTLSec: ttlSec,
			Account:     firstNonEmptyString(res.Account, entry.name),
			DriverType:  firstNonEmptyString(res.DriverType, resolvedType),
			CacheHit:    trace == "cache hit",
			Trace:       trace,
		})
	}

	// Default path: 115 multi-cookie stream pool (inherits personal/guest routing, CoPlayCopy, SWR cache, and singleflight).
	var preferred *driverEntry
	if instanceID != "" {
		preferred = r.findDriverEntry(instanceID)
	} else {
		preferred = r.pickDriverForEmbyUser(clientIP, rawUser)
	}

	var (
		cacheKey string
		groupKey string
		vfsReq   vfsplugin.StreamRequest
	)
	if pickCode != "" {
		cacheKey = pickCodeDownloadCacheKey(pickCode, userAgent)
		if userKey != "" {
			cacheKey += "|uk=" + userKey
		}
		if instanceID != "" {
			cacheKey += "|inst=" + instanceID
		}
		groupKey = "share:pickcode:" + cacheKey
		vfsReq = vfsplugin.StreamRequest{
			InstanceID:   instanceID,
			PickCode:     pickCode,
			Ref:          embyPickCodeCacheValue(pickCode),
			ClientIP:     clientIP,
			UserAgent:    userAgent,
			UserKey:      userKey,
			ForceRefresh: in.ForceRefresh,
		}
	} else {
		cacheKey = pathDownloadCacheKey(filePath, clientIP, userKey, userAgent, r.CoPlayCopy)
		if instanceID != "" {
			cacheKey += "|inst=" + instanceID
		}
		groupKey = "share:path:" + cacheKey
		vfsReq = vfsplugin.StreamRequest{
			InstanceID:   instanceID,
			Ref:          filePath,
			ClientIP:     clientIP,
			UserAgent:    userAgent,
			UserKey:      userKey,
			ForceRefresh: in.ForceRefresh,
		}
	}

	previousURL := ""
	if in.ForceRefresh {
		previousURL = r.previousDownloadURL(cacheKey)
		r.downloadCache.Delete(cacheKey)
		groupKey += "|force"
	} else if cached, ok := r.getDownloadCacheEntry(cacheKey); ok {
		ttlSec := int(time.Until(cached.expiresAt).Seconds())
		if ttlSec < 0 {
			ttlSec = 0
		}
		return writeAdminJSON(w, http.StatusOK, adminStreamResolveResponse{
			URL:         cached.url,
			Headers:     flattenStreamHeaders(cached.header),
			FileName:    cached.fileName,
			PickCode:    pickCode,
			CacheTTLSec: ttlSec,
			Account:     firstNonEmptyString(cached.accountName, cached.driverName),
			DriverType:  cached.driverType,
			CacheHit:    true,
			Trace:       "cache hit",
		})
	}

	resolved := r.resolveRedirectShared(req.Context(), groupKey, func(fetchCtx context.Context) *redirectResolveResult {
		return r.redirectStreamUncached(fetchCtx, preferred, vfsReq, cacheKey, in.ForceRefresh, previousURL)
	})
	if resolved == nil || strings.TrimSpace(resolved.url) == "" {
		reason := "stream resolve failed"
		if resolved != nil && strings.TrimSpace(resolved.trace) != "" {
			reason = resolved.trace
		}
		return writeAdminJSON(w, http.StatusBadGateway, map[string]any{"error": reason})
	}

	ttlSec := r.CacheTTL
	if cached, ok := r.getDownloadCacheEntry(cacheKey); ok {
		if rem := int(time.Until(cached.expiresAt).Seconds()); rem > 0 {
			ttlSec = rem
		}
	} else if ttl := r.downloadURLCacheTTL(cacheKey, resolved.url, time.Now()); ttl > 0 {
		ttlSec = int(ttl.Seconds())
	}

	return writeAdminJSON(w, http.StatusOK, adminStreamResolveResponse{
		URL:         resolved.url,
		Headers:     flattenStreamHeaders(resolved.header),
		FileName:    resolved.fileName,
		PickCode:    pickCode,
		CacheTTLSec: ttlSec,
		Account:     firstNonEmptyString(resolved.accountName, entryName(resolved.entry)),
		DriverType:  resolved.driverType,
		CacheHit:    resolved.trace == "cache hit",
		Trace:       resolved.trace,
	})
}
