package p115

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-resty/resty/v2"
)

func TestDetect115JSONKickout(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantCode int
		wantHit  bool
	}{
		{"numeric 990001", `{"state":false,"errno":990001,"error":"请重新登录"}`, 990001, true},
		{"string 99", `{"state":false,"errNo":"99","message":"登录已过期"}`, 99, true},
		{"code 40101035", `{"state":false,"code":40101035,"msg":"账号已在其他设备登录"}`, 40101035, true},
		{"state true ignored", `{"state":true,"errno":990001}`, 0, false},
		{"unrelated error ignored", `{"state":false,"errno":20004,"error":"目录已存在"}`, 0, false},
		{"normal response ignored", `{"state":true,"data":{"count":12}}`, 0, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, hit := detect115JSONKickout([]byte(tc.body))
			if hit != tc.wantHit || code != tc.wantCode {
				t.Fatalf("got (%d, %v), want (%d, %v)", code, hit, tc.wantCode, tc.wantHit)
			}
		})
	}
}

func TestApiEventLoggerTriggersFailureOnHTTP200Kickout(t *testing.T) {
	var gotAccount, gotReason string
	SetCookieFailureHandler(func(accountName, reason string) {
		gotAccount = accountName
		gotReason = reason
	})
	t.Cleanup(func() { SetCookieFailureHandler(nil) })

	client := resty.New()
	client.GetClient().Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonHTTPResponse(`{"state":false,"errno":990001,"error":"请重新登录"}`), nil
	})
	logger := newApiEventLogger("cookie", "slot-web", "uid:1001")
	client.OnAfterResponse(logger.restyAfterResponse)

	if _, err := client.R().Get("https://webapi.115.com/files/index_info"); err != nil {
		t.Fatalf("unexpected request error: %v", err)
	}
	if gotAccount != "slot-web" {
		t.Fatalf("expected account slot-web, got %q", gotAccount)
	}
	if !strings.Contains(gotReason, "990001") {
		t.Fatalf("expected errno 990001 in reason, got %q", gotReason)
	}
	if IsRiskBlockDisableReason(gotReason) {
		t.Fatalf("kickout reason should not be classified as risk block: %q", gotReason)
	}
	if !IsRiskBlockDisableReason("HTTP 405 阿里云阻断页") {
		t.Fatal("expected HTTP 405 block to be classified as risk block")
	}
}
