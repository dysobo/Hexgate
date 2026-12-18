package p115

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	sdkdriver "github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/sdk"
)

func TestNormalizeCookieUIDAndSSOEnt(t *testing.T) {
	cookie := "UID=12345678_A1_1710000000; CID=cid1; SEID=seid1; KID=kid1"
	if got := NormalizeCookieUID(cookie); got != "12345678" {
		t.Fatalf("NormalizeCookieUID = %q, want 12345678", got)
	}
	if got := ExtractCookieSSOEnt(cookie); got != "A1" {
		t.Fatalf("ExtractCookieSSOEnt = %q, want A1", got)
	}
	if got := QuotaKeyForCookie(cookie, "main-web"); got != "uid:12345678" {
		t.Fatalf("QuotaKeyForCookie = %q, want uid:12345678", got)
	}
	if got := QuotaKeyForCookie("", "fallback-slot"); got != "fallback-slot" {
		t.Fatalf("QuotaKeyForCookie fallback = %q, want fallback-slot", got)
	}
}

func TestAppVersionsSafeParse(t *testing.T) {
	vers := sdkdriver.Versions{
		"android": {"version_code": "35.1.0"},
		"broken":  {"version_code": 12345},
		"empty":   nil,
	}
	got := vers.GetAppVersions()
	if len(got) != 1 {
		t.Fatalf("GetAppVersions len = %d, want 1 (got %+v)", len(got), got)
	}
	if got[0].AppName != "android" || got[0].Version != "35.1.0" {
		t.Fatalf("GetAppVersions[0] = %+v, want android/35.1.0", got[0])
	}
}

func TestQuotaAndCooldownSharedAcrossSiblingCookies(t *testing.T) {
	uid := "99887766"
	cookieWeb := "UID=" + uid + "_A1_1700000001; CID=c1; SEID=s1; KID=k1"
	cookieTV := "UID=" + uid + "_I1_1700000002; CID=c2; SEID=s2; KID=k2"

	dWeb := &Driver115{cookie: cookieWeb, accountName: "main-web-test"}
	dTV := &Driver115{cookie: cookieTV, accountName: "main-tv-test"}

	if dWeb.GetQuotaKey() != "uid:"+uid || dTV.GetQuotaKey() != "uid:"+uid {
		t.Fatalf("expected identical quota keys, got %q and %q", dWeb.GetQuotaKey(), dTV.GetQuotaKey())
	}

	dWeb.SetQPS(2.5)
	dTV.SetQPS(2.5)
	if dWeb.apiLimiter == nil || dWeb.apiLimiter != dTV.apiLimiter {
		t.Fatalf("expected sibling cookies of same UID to share the exact same apiLimiter instance")
	}

	RegisterAccountQuotaAlias(dWeb.accountName, dWeb.GetQuotaKey())
	RegisterAccountQuotaAlias(dTV.accountName, dTV.GetQuotaKey())
	SetAccountDailyBudget(dWeb.accountName, 100)

	// Trigger rate-limit cooldown via slot 1's quota key; slot 2 must immediately be blocked for background calls.
	d := RecordAccountRateLimited(dWeb.GetQuotaKey())
	if d <= 0 {
		t.Fatalf("expected positive cooldown duration, got %v", d)
	}
	snapTV := GetAccountBudgetSnapshot(dTV.accountName)
	if snapTV.UID != uid || !snapTV.BackgroundBlocked || snapTV.RateLimitStrikes < 1 {
		t.Fatalf("expected sibling slot to observe shared UID cooldown, got %+v", snapTV)
	}
	if snapTV.DailyBudget != 100 {
		t.Fatalf("expected custom daily budget 100 on shared UID bucket, got %d", snapTV.DailyBudget)
	}

	// Reset cooldown so subsequent tests in this package are unaffected.
	st := getOrCreateAccountBudget(dWeb.GetQuotaKey())
	st.mu.Lock()
	st.cooldownUntil = time.Time{}
	st.rateLimitStrikes = 0
	st.used = 0
	st.dailyBudget = DefaultDailyBudget
	st.mu.Unlock()
}

func TestGetAccountInfoNativeEndpointsOnly(t *testing.T) {
	cookie := "UID=55667788_F1_1710000000; CID=cid1; SEID=seid1; KID=kid1"
	var cr sdkdriver.Credential
	if err := cr.FromCookie(cookie); err != nil {
		t.Fatalf("FromCookie failed: %v", err)
	}

	var requestedURLs []string
	mockHTTP := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			requestedURLs = append(requestedURLs, req.URL.String())
			switch {
			case strings.Contains(req.URL.Host, "my.115.com") && req.URL.Query().Get("ac") == "nav":
				return jsonHTTPResponse(`{
					"state": true,
					"data": {
						"user_id": 55667788,
						"user_name": "Alice115",
						"face": "https://img.115.com/face.jpg",
						"vip": 1,
						"expire": 1893456000,
						"forever": 0,
						"is_privilege": true,
						"privilege": {"state": true, "expire": 1893456000}
					}
				}`), nil
			case strings.Contains(req.URL.Host, "webapi.115.com") && strings.Contains(req.URL.Path, "/files/index_info"):
				return jsonHTTPResponse(`{
					"state": true,
					"data": {
						"space_info": {
							"all_total": {"size": 1099511627776},
							"all_use": {"size": 219902325555},
							"all_remain": {"size": 879609302221}
						},
						"login_devices_info": {
							"list": [
								{"is_current": 1, "ssoent": "F1", "device": "android", "name": "115 Android", "ip": "1.2.3.4", "is_unusual": 0}
							]
						}
					}
				}`), nil
			default:
				t.Errorf("unexpected external request URL: %s", req.URL.String())
				return jsonHTTPResponse(`{"state":false}`), nil
			}
		}),
	}

	cli := sdkdriver.New(sdkdriver.WithClient(mockHTTP)).ImportCredential(&cr)
	d := &Driver115{
		client:      cli,
		cookie:      cookie,
		accountName: "native-info-test",
	}

	info, err := d.GetAccountInfo(context.Background())
	if err != nil {
		t.Fatalf("GetAccountInfo failed: %v", err)
	}
	if len(requestedURLs) != 2 {
		t.Fatalf("expected exactly 2 native API requests, got %d: %v", len(requestedURLs), requestedURLs)
	}
	if info.UserID != "55667788" || info.UserName != "Alice115" || info.Face != "https://img.115.com/face.jpg" {
		t.Fatalf("unexpected profile info: %+v", info)
	}
	if info.LevelName != "超级 VIP" || info.Expire != 1893456000 {
		t.Fatalf("unexpected vip mapping: %+v", info)
	}
	if info.TotalSize != 1099511627776 || info.UsedSize != 219902325555 {
		t.Fatalf("unexpected space info: %+v", info)
	}
	if info.SSOEnt != "F1" || len(info.LoginDevices) != 1 || info.LoginDevices[0].Ssoent != "F1" {
		t.Fatalf("unexpected device info: %+v", info)
	}
}
