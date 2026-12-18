package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

func TestDriverAlipanEndToEnd(t *testing.T) {
	var refreshCalls atomic.Int32
	var renamed string
	var moved bool
	var trashed bool
	var uploadedPart bool

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/oss-upload-part-1" {
			uploadedPart = true
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth/access_token":
			refreshCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "ali-access-1",
				"refresh_token": "ali-refresh-2",
			})

		case "/adrive/v1.0/user/getDriveInfo":
			if r.Header.Get("Authorization") != "Bearer ali-access-1" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "AccessTokenExpired", "message": "expired"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"user_id":           "uid-ali-1",
				"nick_name":         "阿里测试号",
				"default_drive_id":  "drv-def",
				"resource_drive_id": "drv-res",
				"backup_drive_id":   "drv-bak",
			})

		case "/adrive/v1.0/user/getSpaceInfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"personal_space_info": map[string]any{
					"total_size": 1099511627776,
					"used_size":  2048,
				},
			})

		case "/adrive/v1.0/openFile/list":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body["parent_file_id"] {
			case "root":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{
						{"file_id": "f-dir", "parent_file_id": "root", "name": "TV", "type": "folder"},
					},
				})
			case "f-dir":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{
						{"file_id": "f-vid", "parent_file_id": "f-dir", "name": "s01e01.mkv", "type": "file", "size": 4096, "content_hash": "SHA1DEMO"},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
			}

		case "/adrive/v1.0/openFile/get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"file_id":        "f-vid",
				"parent_file_id": "f-dir",
				"name":           "s01e01.mkv",
				"type":           "file",
				"size":           4096,
			})

		case "/adrive/v1.0/openFile/getDownloadUrl":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"url": "https://cdn.alipan.test/s01e01.mkv?x=1",
			})

		case "/adrive/v1.0/openFile/create":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["type"] == "folder" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"file_id":   "f-newdir",
					"file_name": body["name"],
					"type":      "folder",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"file_id":      "f-uploaded",
				"upload_id":    "up-1",
				"rapid_upload": false,
				"part_info_list": []map[string]any{
					{"part_number": 1, "upload_url": srv.URL + "/oss-upload-part-1"},
				},
			})

		case "/adrive/v1.0/openFile/complete":
			_ = json.NewEncoder(w).Encode(map[string]any{"file_id": "f-uploaded", "name": "up.mkv"})

		case "/adrive/v1.0/openFile/update":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			renamed, _ = body["name"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"file_id": "f-vid", "name": renamed})

		case "/adrive/v1.0/openFile/move":
			moved = true
			_ = json.NewEncoder(w).Encode(map[string]any{"file_id": "f-vid"})

		case "/adrive/v1.0/openFile/recyclebin/trash":
			trashed = true
			_ = json.NewEncoder(w).Encode(map[string]any{})

		case "/adrive/v1.0/openFile/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{"file_id": "f-vid", "name": "s01e01.mkv", "type": "file", "size": 4096}},
			})

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	drv, err := NewDriver(Config{
		ID:           "ali-1",
		Name:         "阿里资源盘",
		BaseURL:      srv.URL,
		RefreshToken: "ali-refresh-1",
		UseOnlineAPI: false,
		ClientID:     "cid",
		ClientSecret: "csec",
		DriveType:    "resource",
		StreamMode:   "redirect",
		StateDir:     stateDir,
	})
	if err != nil {
		t.Fatalf("NewDriver failed: %v", err)
	}

	ctx := context.Background()
	if err := drv.LoginCheck(ctx); err != nil {
		t.Fatalf("LoginCheck failed: %v", err)
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected 1 token refresh, got %d", refreshCalls.Load())
	}

	space, err := drv.GetSpaceInfo(ctx)
	if err != nil || space.TotalSize != 1099511627776 || space.UsedSize != 2048 {
		t.Fatalf("unexpected space: %+v err=%v", space, err)
	}

	entries, err := drv.List(ctx, "/")
	if err != nil || len(entries) != 1 || entries[0].Name != "TV" {
		t.Fatalf("unexpected list: %+v err=%v", entries, err)
	}

	st, err := drv.StatByPath(ctx, "/TV/s01e01.mkv")
	if err != nil || st.ID != "f-vid" || st.Size != 4096 {
		t.Fatalf("unexpected stat: %+v err=%v", st, err)
	}

	stByID, err := drv.StatByID(ctx, "f-vid")
	if err != nil || stByID.Name != "s01e01.mkv" {
		t.Fatalf("unexpected StatByID: %+v err=%v", stByID, err)
	}

	stream, err := drv.ResolveStream(ctx, "/TV/s01e01.mkv", "Emby")
	if err != nil || stream.Mode != vfsplugin.StreamModeRedirect || !strings.Contains(stream.URL, "cdn.alipan.test") || stream.FileName != "s01e01.mkv" {
		t.Fatalf("unexpected stream: %+v err=%v", stream, err)
	}
	relStream, err := drv.ResolveStream(ctx, "TV/s01e01.mkv", "Emby")
	if err != nil || relStream.FileName != "s01e01.mkv" || !strings.Contains(relStream.URL, "cdn.alipan.test") {
		t.Fatalf("unexpected relative-path stream: %+v err=%v", relStream, err)
	}

	tree, err := drv.ExportTreeEntries(ctx, "/", "/", 5*time.Second)
	if err != nil || len(tree) != 2 {
		t.Fatalf("unexpected tree: %+v err=%v", tree, err)
	}

	found, err := drv.Search(ctx, "s01e01", "/")
	if err != nil || len(found) != 1 {
		t.Fatalf("unexpected search: %+v err=%v", found, err)
	}

	mk, err := drv.MakeDir(ctx, "f-dir", "Season 2")
	if err != nil || mk.ID != "f-newdir" {
		t.Fatalf("MakeDir failed: %+v err=%v", mk, err)
	}
	if err := drv.Rename(ctx, "f-vid", "s01e01-new.mkv"); err != nil || renamed != "s01e01-new.mkv" {
		t.Fatalf("Rename failed: renamed=%q err=%v", renamed, err)
	}
	if err := drv.Move(ctx, "f-newdir", "f-vid"); err != nil || !moved {
		t.Fatalf("Move failed: err=%v", err)
	}
	if err := drv.Delete(ctx, "f-vid"); err != nil || !trashed {
		t.Fatalf("Delete failed: err=%v", err)
	}
	if err := drv.UploadStream(ctx, "f-dir", "up.mkv", 5, bytes.NewReader([]byte("hello"))); err != nil || !uploadedPart {
		t.Fatalf("UploadStream failed: uploadedPart=%v err=%v", uploadedPart, err)
	}

	acc, err := drv.ExecuteAction(ctx, "account_info", nil)
	if err != nil || !acc.OK || acc.Data["drive_id"] != "drv-res" {
		t.Fatalf("account_info failed: %+v err=%v", acc, err)
	}
}

func TestAlipanQRCodeAuthFlow(t *testing.T) {
	pollStep := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/oauth/authorize/qrcode":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["client_id"] != "cid-1" || body["client_secret"] != "csec-1" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "InvalidClient", "message": "bad client"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"qrCodeUrl": "https://www.alipan.com/o/oauth/authorize?sid=sid-abc",
				"sid":       "sid-abc",
			})
		case r.URL.Path == "/oauth/qrcode/sid-abc/status":
			pollStep++
			switch pollStep {
			case 1:
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "WaitLogin"})
			case 2:
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "ScanSuccess"})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "LoginSuccess", "authCode": "code-xyz"})
			}
		case r.URL.Path == "/oauth/access_token":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["grant_type"] != "authorization_code" || body["code"] != "code-xyz" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token_type":    "Bearer",
				"access_token":  "acc-new",
				"refresh_token": "ref-new",
				"expires_in":    7200,
			})
		case r.URL.Path == "/oauth/users/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "u1", "name": "AliceAli"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	plug := newAlipanPlugin()
	ctx := context.Background()

	// Missing client_id/client_secret returns helpful error.
	if _, err := plug.StartAuthFlow(ctx, "qrcode", map[string]any{}); err == nil {
		t.Fatal("expected error when client_id/client_secret missing")
	}

	start, err := plug.StartAuthFlow(ctx, "qrcode", map[string]any{
		"client_id":     "cid-1",
		"client_secret": "csec-1",
		"base_url":      srv.URL,
	})
	if err != nil {
		t.Fatalf("StartAuthFlow error: %v", err)
	}
	if start.SessionID == "" || !strings.Contains(start.QRCodeURL, "sid=sid-abc") {
		t.Fatalf("unexpected start response: %+v", start)
	}

	st1, err := plug.PollAuthFlow(ctx, "qrcode", start.SessionID)
	if err != nil || st1.Status != "pending" {
		t.Fatalf("expected pending, got %+v err=%v", st1, err)
	}
	st2, err := plug.PollAuthFlow(ctx, "qrcode", start.SessionID)
	if err != nil || st2.Status != "scanned" {
		t.Fatalf("expected scanned, got %+v err=%v", st2, err)
	}
	st3, err := plug.PollAuthFlow(ctx, "qrcode", start.SessionID)
	if err != nil || st3.Status != "completed" {
		t.Fatalf("expected completed, got %+v err=%v", st3, err)
	}
	if st3.Result["refresh_token"] != "ref-new" || st3.Result["token"] != "acc-new" || st3.Result["account_name"] != "AliceAli" || st3.Result["use_online_api"] != false {
		t.Fatalf("unexpected auth result: %+v", st3.Result)
	}
}
