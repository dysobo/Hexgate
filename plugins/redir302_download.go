package plugins

import (
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"go.uber.org/zap"
	"golang.org/x/time/rate"

	"github.com/Qoo-330ml/Hexgate/internal/database"
)

// outboundGuard 懒初始化 CDN 反代整流器：全局 QPS 与单链接并发槽都在这里。
func (r *Redir302) outboundGuard() *cdnOutboundGuard {
	r.cdnGuardOnce.Do(func() {
		r.cdnGuard = newCDNOutboundGuard(rate.Limit(cdnOutboundQPS), cdnOutboundBurst, cdnPerURLConcurrency)
	})
	return r.cdnGuard
}

func (r *Redir302) ensureReadSlotGuard() *deviceReadSlotGuard {
	r.readSlotGuardOnce.Do(func() {
		r.readSlotGuard = newDeviceReadSlotGuard(0, defaultReadSlotIdleTTL)
	})
	return r.readSlotGuard
}

func (r *Redir302) acquireReadSlot(accountName, sourceKey, clientIP, userAgent string) bool {
	if r == nil {
		return true
	}
	streamKey := strings.Join([]string{sourceKey, clientIP, userAgent}, "|")
	return r.ensureReadSlotGuard().Acquire(accountName, streamKey)
}

func (r *Redir302) relayHTTPClient() *http.Client {
	base := http.DefaultClient
	if r != nil {
		r.stateMu.RLock()
		cdn := r.cdnClient
		r.stateMu.RUnlock()
		if cdn != nil {
			base = cdn
		}
	}
	if base.CheckRedirect != nil {
		return base
	}
	cloned := *base
	cloned.CheckRedirect = stripCrossOriginCredentials
	return &cloned
}

// fetchCDNResponse 发一次上游 CDN 请求。403 时预读响应体用于归因（body 由调用方负责写出），
// 其余状态码保持流式，body 为 nil。
func (r *Redir302) fetchCDNResponse(cdnClient *http.Client, proxyReq *http.Request) (*http.Response, []byte, error) {
	resp, err := cdnClient.Do(proxyReq)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusForbidden {
		return resp, nil, nil
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, cdnFailureBodyPeek))
	resp.Body.Close()
	if readErr != nil {
		return nil, nil, readErr
	}
	return resp, body, nil
}

// proxyCDNWithClient 以 Hexgate 自身 IP 反代 CDN。
//
// 相比旧的直通实现，这里多了三件事，全部来自实测的 115 侧限制：
//  1. 出向整流：同 IP 突发多个 Range 请求会被判「115 pmt」403，先过全局令牌桶 + 单链接并发槽；
//  2. 自愈重试：403「115 pmt」短退避后重试同一链接；403 invalid signature / request expired
//     说明链接已失效，调用方提供 refresh 回调时先重新取链再重试一次；
//  3. 重试后仍是 403 时，把预读的响应体原样回给客户端，不吞错误信息。
func (r *Redir302) proxyCDNWithClient(w http.ResponseWriter, req *http.Request, cdnURL string, cdnClient *http.Client, dlHeader http.Header, fileName string, refresh ...cdnRefreshFunc) {
	start := time.Now()
	clientIP := r.requestClientIP(req)

	var refreshFn cdnRefreshFunc
	if len(refresh) > 0 {
		refreshFn = refresh[0]
	}

	releaseSlot, err := r.outboundGuard().acquire(req.Context(), cdnURL)
	if err != nil {
		if req.Context().Err() != nil {
			return
		}
		r.logger.Error("CDN 代理出站安全校验未通过", zap.Error(err))
		http.Error(w, "CDN proxy busy", http.StatusServiceUnavailable)
		return
	}
	defer func() {
		if releaseSlot != nil {
			releaseSlot()
		}
	}()

	refreshed := false
	var (
		resp       *http.Response
		peekedBody []byte
	)
	for attempt := 0; ; attempt++ {
		proxyReq, reqErr := http.NewRequestWithContext(req.Context(), req.Method, cdnURL, nil)
		if reqErr != nil {
			r.logger.Error("构造 CDN 代理请求失败", zap.Error(reqErr))
			database.LogApiEvent(database.EventCDNProxy, database.CategoryCDN, req.Method, truncateCDNURL(cdnURL), "", "", http.StatusInternalServerError, time.Since(start).Milliseconds(), false, reqErr.Error(), clientIP, nil)
			http.Error(w, "proxy request error", http.StatusInternalServerError)
			return
		}
		applyCDNRequestHeaders(proxyReq.Header, req, dlHeader, cdnURL)

		resp, peekedBody, err = r.fetchCDNResponse(cdnClient, proxyReq)
		if err != nil {
			r.logger.Error("请求上游 CDN 失败", zap.Error(err))
			database.LogApiEvent(database.EventCDNProxy, database.CategoryCDN, req.Method, truncateCDNURL(cdnURL), "", "", http.StatusBadGateway, time.Since(start).Milliseconds(), false, err.Error(), clientIP, nil)
			http.Error(w, "CDN proxy error", http.StatusBadGateway)
			return
		}

		decision := decideCDNRetry(classifyCDNFailure(resp.StatusCode, peekedBody), attempt, refreshFn != nil, refreshed)
		if !decision.retry {
			break
		}
		if decision.refresh {
			newURL, newHeader, ok := refreshFn(req.Context())
			if !ok || newURL == "" {
				// 刷新失败：保留原始 403，交给客户端与日志。
				break
			}
			cdnURL = newURL
			dlHeader = newHeader
			refreshed = true
			// 换链接后要重新占新链接的并发槽。
			releaseSlot()
			nextRelease, nextErr := r.outboundGuard().acquire(req.Context(), cdnURL)
			if nextErr != nil {
				releaseSlot = nil
				if req.Context().Err() != nil {
					return
				}
				http.Error(w, "CDN proxy busy", http.StatusServiceUnavailable)
				return
			}
			releaseSlot = nextRelease
		}
		if decision.delay > 0 {
			if sleepErr := sleepCtx(req.Context(), decision.delay); sleepErr != nil {
				// Keep releaseSlot non-nil so the defer releases the outbound guard slot cleanly.
				return
			}
		}
		r.logger.Warn("正在重试 CDN 代理请求",
			zap.Int("attempt", attempt+1),
			zap.Bool("refreshed", decision.refresh),
			zap.String("url", truncateCDNURL(cdnURL)))
	}
	defer resp.Body.Close()

	r.logger.Info("收到上游 CDN 代理响应",
		zap.Int("status", resp.StatusCode),
		zap.String("content_type", resp.Header.Get("Content-Type")),
		zap.String("content_length", resp.Header.Get("Content-Length")),
		zap.Bool("retried", refreshed))

	isSuccess := resp.StatusCode >= 200 && resp.StatusCode < 400
	database.LogApiEvent(database.EventCDNProxy, database.CategoryCDN, req.Method, truncateCDNURL(cdnURL), "", "", resp.StatusCode, time.Since(start).Milliseconds(), isSuccess, "", clientIP, map[string]any{
		"content_type":   resp.Header.Get("Content-Type"),
		"content_length": resp.Header.Get("Content-Length"),
		"range":          req.Header.Get("Range"),
		"link_refreshed": refreshed,
	})

	destHeader := w.Header()
	for k, vv := range resp.Header {
		if hopByHopHeaders[k] {
			continue
		}
		for _, v := range vv {
			destHeader.Add(k, v)
		}
	}
	destHeader.Set("Cache-Control", "no-store")

	if fileName != "" {
		destHeader.Set("Content-Disposition", buildContentDisposition(fileName))
	}

	w.WriteHeader(resp.StatusCode)
	if peekedBody != nil {
		_, _ = w.Write(peekedBody)
		return
	}
	_, _ = io.Copy(w, resp.Body)
}

func (r *Redir302) redirectCDN(w http.ResponseWriter, req *http.Request, cdnURL string, fileName string, dlHeader http.Header) {
	start := time.Now()
	clientIP := r.requestClientIP(req)

	if fileName != "" {
		w.Header().Set("Content-Disposition", buildContentDisposition(fileName))
	}
	// 115 直链严格按 User-Agent 签名：一旦被中间层（播放器自身的 URL 缓存、反代、浏览器缓存）
	// 按 URL 复用给另一个 UA 的客户端，对方只会拿到 403 invalid signature，而 Hexgate 侧完全看不到。
	// 因此这里显式禁止缓存，并声明该响应按 UA 区分。
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "User-Agent")
	w.Header().Set("Location", cdnURL)
	w.WriteHeader(http.StatusFound)

	meta := map[string]any{"range": req.Header.Get("Range")}
	// 直链剩余有效期：用于观察 115 下发的 TTL 分布（小文件约 15 分钟、大文件可到 30 小时以上），
	// 排查「链接刚下发就 403 request expired」这类问题时先看这个值。
	if expiry, ok := downloadURLExpiry(cdnURL, start); ok {
		meta["link_ttl_s"] = int64(expiry.Sub(start) / time.Second)
	}
	// 异步写日志：一次起播常伴随 3~8 个 Range 请求，同步写 SQLite 会直接叠加到 302 的耗时上。
	logCDNRedirectAsync(cdnRedirectLogEntry{
		method:   req.Method,
		cdnURL:   cdnURL,
		duration: time.Since(start).Milliseconds(),
		clientIP: clientIP,
		meta:     meta,
	})
}

func is115CDNURL(rawURL string) bool {
	u, err := neturl.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return false
	}
	return is115CookieHost(u.Hostname())
}

func applyCDNRequestHeaders(dest http.Header, req *http.Request, dlHeader http.Header, cdnURL string) {
	hasAuth := false
	if dlHeader != nil {
		for k, vv := range dlHeader {
			if strings.EqualFold(k, "Authorization") {
				hasAuth = true
			}
			for _, v := range vv {
				if strings.TrimSpace(v) != "" {
					dest.Set(k, v)
				}
			}
		}
	}

	if !hasAuth && is115CDNURL(cdnURL) {
		if dest.Get("User-Agent") == "" {
			dest.Set("User-Agent", "Mozilla/5.0 115disk/30.5.1")
		}
		if dest.Get("Referer") == "" {
			dest.Set("Referer", "https://115.com/")
		}
	} else if dest.Get("User-Agent") == "" && req != nil {
		if ua := strings.TrimSpace(req.Header.Get("User-Agent")); ua != "" {
			dest.Set("User-Agent", ua)
		}
	}
	if req != nil {
		if rangeHdr := req.Header.Get("Range"); rangeHdr != "" {
			dest.Set("Range", rangeHdr)
		}
	}
}

func shouldThrottleDownloadRedirect(trace string) bool {
	return trace != "cache hit"
}

func shouldThrottlePlaybackRedirect(r *Redir302, entry *driverEntry, trace, sourceKey, clientIP, userAgent string) bool {
	if !shouldThrottleDownloadRedirect(trace) {
		return false
	}
	if r == nil || entry == nil {
		return true
	}
	return !r.hasPlaybackLease(entry.name, sourceKey, clientIP, userAgent)
}

func (r *Redir302) shouldRefreshPlaybackCDN(clientIP, source, userAgent, method, rangeHeader string) bool {
	if clientIP == "" || source == "" || method != http.MethodGet {
		return false
	}
	rangeHeader = strings.TrimSpace(rangeHeader)
	if rangeHeader == "" || !strings.HasPrefix(strings.ToLower(rangeHeader), "bytes=") || strings.Contains(rangeHeader, ",") {
		return false
	}

	key := strings.Join([]string{source, userAgent}, "|")
	return r.shouldRefreshDownloadURL(key, rangeHeader, func() {
		if r.logger != nil {
			r.logger.Info("检测到同片段重复播放请求，刷新 115 直链缓存",
				zap.String("client_ip", clientIP),
				zap.String("source", source),
				zap.String("range", rangeHeader),
				zap.String("user_agent", userAgent),
			)
		}
	})
}

// isPlaybackReopenRequest 判断请求是否属于“重新打开播放”（非续播）：
// 没有 Range 头，或 Range 为 bytes=0-。续播/拖动（其他 Range）不算。
func isPlaybackReopenRequest(rangeHeader string) bool {
	rangeHeader = strings.TrimSpace(rangeHeader)
	if rangeHeader == "" {
		return true
	}
	if !strings.HasPrefix(strings.ToLower(rangeHeader), "bytes=") || strings.Contains(rangeHeader, ",") {
		return false
	}
	return strings.TrimSpace(rangeHeader[len("bytes="):]) == "0-"
}

func (r *Redir302) shouldRefreshOnPlaybackReopen(clientIP, source, userAgent, method, rangeHeader string) bool {
	return r.shouldRefreshOnPlaybackReopenAt(time.Now(), clientIP, source, userAgent, method, rangeHeader)
}

// shouldRefreshOnPlaybackReopenAt 统计同一客户端（clientIP+UA）对同一 source 的
// “重新打开播放”次数：30s 内达到 3 次触发一次强制刷新。
// 冷却按 (source, UA) 计算：两次强制刷新之间至少间隔 60s，保护账号不被刷新风暴拖垮。
func (r *Redir302) shouldRefreshOnPlaybackReopenAt(now time.Time, clientIP, source, userAgent, method, rangeHeader string) bool {
	if clientIP == "" || source == "" || method != http.MethodGet {
		return false
	}
	if !isPlaybackReopenRequest(rangeHeader) {
		return false
	}

	countKey := strings.Join([]string{"reopen-count", source, clientIP, userAgent}, "|")
	cooldownKey := strings.Join([]string{"reopen-cooldown", source, userAgent}, "|")

	r.downloadRefreshMu.Lock()
	defer r.downloadRefreshMu.Unlock()

	if raw, ok := r.downloadRefreshCache.Load(cooldownKey); ok {
		entry, _ := raw.(*downloadRefreshEntry)
		if entry != nil && now.Before(entry.expiresAt) {
			return false
		}
		r.downloadRefreshCache.Delete(cooldownKey)
	}

	if !r.bumpDownloadRefreshLocked(countKey, "reopen", now, playbackReopenRefreshWindow, playbackReopenRefreshCount) {
		return false
	}
	r.downloadRefreshCache.Store(cooldownKey, &downloadRefreshEntry{
		rangeHeader: "reopen-cooldown",
		expiresAt:   now.Add(playbackReopenRefreshCooldown),
	})
	if r.logger != nil {
		r.logger.Info("refresh 115 CDN for repeated playback reopen",
			zap.String("client_ip", clientIP),
			zap.String("source", source),
			zap.String("user_agent", userAgent),
		)
	}
	return true
}

// shouldForceRefreshPlayback 汇总播放期的强制刷新入口：
// 既保留原有“同一 Range 5s 内重复 3 次”，也新增“30s 内重新打开播放 3 次”。
// 两个计数器独立推进，互不影响原有触发节奏。
func (r *Redir302) shouldForceRefreshPlayback(clientIP, source, userAgent, method, rangeHeader string) bool {
	reopen := r.shouldRefreshOnPlaybackReopen(clientIP, source, userAgent, method, rangeHeader)
	repeatedRange := r.shouldRefreshPlaybackCDN(clientIP, source, userAgent, method, rangeHeader)
	return reopen || repeatedRange
}

func (r *Redir302) shouldRefreshPlaybackInfoCDN(clientIP, source, userAgent string) bool {
	if clientIP == "" || source == "" {
		return false
	}
	key := "playbackinfo:" + strings.Join([]string{source, userAgent}, "|")
	return r.shouldRefreshDownloadURL(key, "playbackinfo", func() {
		if r.logger != nil {
			r.logger.Info("检测到重复 PlaybackInfo 请求，刷新 115 直链缓存",
				zap.String("client_ip", clientIP),
				zap.String("source", source),
				zap.String("user_agent", userAgent),
			)
		}
	})
}
