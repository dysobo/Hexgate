package p115

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	sdkdriver "github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/sdk"
	"github.com/go-resty/resty/v2"
)

const maxJSONAuthSniffBytes = 64 * 1024

type apiEventLogger struct {
	driverType  string
	accountName string
	quotaKey    string
}

var cookieFailureHandler struct {
	sync.RWMutex
	fn func(accountName, reason string)
}

func SetCookieFailureHandler(fn func(accountName, reason string)) {
	cookieFailureHandler.Lock()
	defer cookieFailureHandler.Unlock()
	cookieFailureHandler.fn = fn
}

func newApiEventLogger(driverType, accountName, quotaKey string) *apiEventLogger {
	quotaKey = strings.TrimSpace(quotaKey)
	if quotaKey == "" {
		quotaKey = strings.TrimSpace(accountName)
	}
	return &apiEventLogger{
		driverType:  driverType,
		accountName: accountName,
		quotaKey:    quotaKey,
	}
}

func (l *apiEventLogger) restyBeforeRequest(_ *resty.Client, _ *resty.Request) error {
	// NOTE: Never mutate shared resty.Client headers here; concurrent requests share c.Header
	// without locking and would trigger fatal "concurrent map writes".
	return nil
}

func (l *apiEventLogger) restyAfterResponse(c *resty.Client, resp *resty.Response) error {
	if resp == nil || resp.Request == nil {
		return nil
	}
	statusCode := resp.StatusCode()
	if statusCode == http.StatusOK {
		if errCode, ok := detect115JSONKickout(resp.Body()); ok {
			notifyCookieFailure(l.accountName, fmt.Sprintf("115 登录失效 (errno=%d)", errCode))
		}
		return nil
	}
	if statusCode < 400 {
		return nil
	}
	body := string(resp.Body())
	if len(body) > 500 {
		body = body[:500]
	}
	if statusCode == http.StatusMethodNotAllowed || statusCode == http.StatusTooManyRequests {
		_ = RecordAccountRateLimited(l.quotaKey)
	}
	if shouldDisableCookieResponse(statusCode, body) {
		notifyCookieFailure(l.accountName, fmt.Sprintf("HTTP %d %s", statusCode, shortBlockReason(body)))
	}
	return nil
}

// detect115JSONKickout 轻量嗅探 HTTP 200 JSON 响应体中的 115 登录失效 / 踢下线错误码
// （99 / 990001 / 40101035），避免死 Cookie 在池内反复空转。
func detect115JSONKickout(raw []byte) (int, bool) {
	if len(raw) == 0 || len(raw) > maxJSONAuthSniffBytes {
		return 0, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return 0, false
	}
	// 快速字节预检，绝大多数正常响应直接跳过反序列化。
	if !bytes.Contains(trimmed, []byte("false")) && !bytes.Contains(trimmed, []byte(`"990001"`)) &&
		!bytes.Contains(trimmed, []byte("990001")) && !bytes.Contains(trimmed, []byte("40101035")) {
		return 0, false
	}
	if !bytes.Contains(trimmed, []byte("errno")) && !bytes.Contains(trimmed, []byte("errNo")) && !bytes.Contains(trimmed, []byte("code")) {
		return 0, false
	}

	var probe struct {
		State  *bool           `json:"state"`
		ErrNo  json.RawMessage `json:"errno"`
		ErrNo2 json.RawMessage `json:"errNo"`
		Code   json.RawMessage `json:"code"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return 0, false
	}
	if probe.State != nil && *probe.State {
		return 0, false
	}
	for _, rawCode := range []json.RawMessage{probe.ErrNo, probe.ErrNo2, probe.Code} {
		if code, ok := parseJSONIntCode(rawCode); ok && is115KickoutErrno(code) {
			return code, true
		}
	}
	return 0, false
}

func parseJSONIntCode(raw json.RawMessage) (int, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false
	}
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, false
	}
	return n, true
}

func is115KickoutErrno(code int) bool {
	switch code {
	case 99, 990001, 40101035:
		return true
	default:
		return false
	}
}

// IsRiskBlockDisableReason 判断禁用原因是否属于临时风控/安全阻断（405 等），
// 用于唯一主 Cookie 保底保护：风控时仅触发冷却，不永久禁用唯一主 Cookie。
func IsRiskBlockDisableReason(reason string) bool {
	lower := strings.ToLower(strings.TrimSpace(reason))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "http 405") ||
		strings.Contains(lower, "阿里云阻断") ||
		strings.Contains(lower, "errors.aliyun.com") ||
		strings.Contains(lower, "风控") ||
		strings.Contains(lower, "安全威胁") ||
		strings.Contains(lower, "访问被阻断")
}

func notifyCookieFailure(accountName, reason string) {
	accountName = strings.TrimSpace(accountName)
	if accountName == "" {
		return
	}
	cookieFailureHandler.RLock()
	fn := cookieFailureHandler.fn
	cookieFailureHandler.RUnlock()
	if fn != nil {
		fn(accountName, reason)
	}
}

func shouldDisableCookieResponse(statusCode int, body string) bool {
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		return true
	}
	return statusCode == http.StatusMethodNotAllowed && strings.Contains(body, "errors.aliyun.com")
}

func shortBlockReason(body string) string {
	if strings.Contains(body, "errors.aliyun.com") {
		return "阿里云阻断页"
	}
	return "认证失败"
}

func attachRestyMiddleware(client *sdkdriver.Pan115Client, accountName, quotaKey string) {
	logger := newApiEventLogger("cookie", accountName, quotaKey)
	client.Client.OnBeforeRequest(logger.restyBeforeRequest)
	client.Client.OnAfterResponse(logger.restyAfterResponse)
}

func logDirectHTTPEvent(_, _, _, _ string, _ int, _ time.Duration, _ bool, _, _ string) {}
