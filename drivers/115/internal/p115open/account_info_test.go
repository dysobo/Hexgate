package p115open

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type openRoundTripFunc func(*http.Request) (*http.Response, error)

func (f openRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func openJSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestGetAccountInfoSingleCallNoRefresh(t *testing.T) {
	originalObtained := time.Now().Unix() - 120
	d := NewDriver115OpenWithExpiry("100195135", "rt-1", "at-1", 7200, originalObtained)

	userInfoCalls := 0
	refreshCalls := 0
	d.httpClient = &http.Client{
		Transport: openRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(req.URL.Path, "/open/user/info"):
				userInfoCalls++
				return openJSONResp(http.StatusOK, `{
					"state": true,
					"code": 0,
					"data": {
						"user_id": 888999,
						"user_name": "OpenUser",
						"user_face_m": "https://img.115.com/m.jpg",
						"vip_info": {"level_name": "年费 VIP", "expire": 1893456000},
						"rt_space_info": {
							"all_total": {"size": 2000},
							"all_use": {"size": 500}
						}
					}
				}`), nil
			case strings.Contains(req.URL.Path, "/open/refreshToken"):
				refreshCalls++
				return openJSONResp(http.StatusOK, `{"state":1,"code":0}`), nil
			default:
				t.Fatalf("unexpected request: %s", req.URL.String())
				return nil, nil
			}
		}),
	}

	info, err := d.GetAccountInfo(context.Background())
	if err != nil {
		t.Fatalf("GetAccountInfo failed: %v", err)
	}
	if userInfoCalls != 1 {
		t.Fatalf("expected 1 /open/user/info call, got %d", userInfoCalls)
	}
	if refreshCalls != 0 {
		t.Fatalf("expected 0 refresh calls, got %d", refreshCalls)
	}
	if d.TokenRefreshed() {
		t.Fatalf("expected TokenRefreshed() == false when token was valid")
	}
	if d.GetTokenObtainedAt() != originalObtained {
		t.Fatalf("expected TokenObtainedAt unchanged (%d), got %d", originalObtained, d.GetTokenObtainedAt())
	}
	if info.UserID != "888999" || info.UserName != "OpenUser" || info.TotalSize != 2000 || info.UsedSize != 500 {
		t.Fatalf("unexpected open account info: %+v", info)
	}
}

func TestGetAccountInfoRefreshesOnExpiredToken(t *testing.T) {
	oldObtained := time.Now().Unix() - 1000
	d := NewDriver115OpenWithExpiry("100195135", "rt-old", "at-expired", 7200, oldObtained)

	userInfoCalls := 0
	refreshCalls := 0
	d.httpClient = &http.Client{
		Transport: openRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(req.URL.Path, "/open/user/info"):
				userInfoCalls++
				if req.Header.Get("Authorization") == "Bearer at-expired" {
					return openJSONResp(http.StatusOK, `{"state":false,"code":40140125,"message":"token expired"}`), nil
				}
				return openJSONResp(http.StatusOK, `{
					"state": true,
					"code": 0,
					"data": {
						"user_id": 777666,
						"user_name": "RefreshedUser",
						"vip_info": {"level_name": "VIP", "expire": 1893456000},
						"rt_space_info": {"all_total": {"size": 4000}, "all_use": {"size": 1000}}
					}
				}`), nil
			case strings.Contains(req.URL.Path, "/open/refreshToken"):
				refreshCalls++
				return openJSONResp(http.StatusOK, `{
					"state": 1,
					"code": 0,
					"data": {
						"access_token": "at-new",
						"refresh_token": "rt-new",
						"expires_in": 7200
					}
				}`), nil
			default:
				t.Fatalf("unexpected request: %s", req.URL.String())
				return nil, nil
			}
		}),
	}

	info, err := d.GetAccountInfo(context.Background())
	if err != nil {
		t.Fatalf("GetAccountInfo failed: %v", err)
	}
	if refreshCalls != 1 || userInfoCalls != 2 {
		t.Fatalf("expected 1 refresh + 2 userinfo calls, got refresh=%d userinfo=%d", refreshCalls, userInfoCalls)
	}
	if !d.TokenRefreshed() {
		t.Fatalf("expected TokenRefreshed() == true after refresh")
	}
	if d.GetAccessToken() != "at-new" || d.GetRefreshToken() != "rt-new" {
		t.Fatalf("unexpected tokens: at=%q rt=%q", d.GetAccessToken(), d.GetRefreshToken())
	}
	if d.GetTokenObtainedAt() <= oldObtained {
		t.Fatalf("expected TokenObtainedAt updated past %d, got %d", oldObtained, d.GetTokenObtainedAt())
	}
	if info.UserID != "777666" || info.UserName != "RefreshedUser" {
		t.Fatalf("unexpected info: %+v", info)
	}
}
