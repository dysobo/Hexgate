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

func TestDriverCloud189EndToEnd(t *testing.T) {
	var refreshTokenCalls atomic.Int32
	var renamed string
	var batchTypes []string
	var putUploaded bool

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/upload-slice-1" {
			putUploaded = true
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/redirect-hop" {
			w.Header().Set("Location", "https://cdn.cloud189.test/real-video.mkv?exp=999")
			w.WriteHeader(http.StatusFound)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/oauth2/refreshToken.do":
			refreshTokenCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result":       0,
				"accessToken":  "189-at-1",
				"refreshToken": "189-rt-2",
				"expiresIn":    3600,
			})

		case "/getSessionForPC.action":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"res_code":            0,
				"loginName":           "13900001111",
				"sessionKey":          "sess-key-1",
				"sessionSecret":       "0123456789abcdef0123456789abcdef",
				"familySessionKey":    "fam-key-1",
				"familySessionSecret": "fedcba9876543210fedcba9876543210",
			})

		case "/portal/getUserSizeInfo.action":
			if r.Header.Get("SessionKey") != "sess-key-1" || r.Header.Get("Signature") == "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"res_code": 0,
				"account":  "13900001111",
				"cloudCapacityInfo": map[string]any{
					"totalSize": 4398046511104,
					"usedSize":  65536,
				},
				"familyCapacityInfo": map[string]any{
					"totalSize": 8796093022208,
					"usedSize":  1024,
				},
			})

		case "/listFiles.action":
			switch r.URL.Query().Get("folderId") {
			case "-11":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"fileListAO": map[string]any{
						"count": 1,
						"folderList": []map[string]any{
							{"id": "1001", "parentId": "-11", "name": "Movies", "lastOpTime": "2026-05-01 10:00:00"},
						},
						"fileList": []any{},
					},
				})
			case "1001":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"fileListAO": map[string]any{
						"count":      1,
						"folderList": []any{},
						"fileList": []map[string]any{
							{"id": "2002", "name": "4k.mkv", "size": 123456, "md5": "ABCD", "lastOpTime": "2026-05-02 11:00:00"},
						},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"fileListAO": map[string]any{"count": 0, "folderList": []any{}, "fileList": []any{}},
				})
			}

		case "/getFileDownloadUrl.action":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fileDownloadUrl": srv.URL + "/redirect-hop",
			})

		case "/createFolder.action":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       "3003",
				"parentId": "1001",
				"name":     r.URL.Query().Get("folderName"),
			})

		case "/renameFile.action":
			renamed = r.URL.Query().Get("destFileName")
			_ = json.NewEncoder(w).Encode(map[string]any{"res_code": 0})

		case "/batch/createBatchTask.action":
			_ = r.ParseForm()
			batchTypes = append(batchTypes, r.FormValue("type"))
			_ = json.NewEncoder(w).Encode(map[string]any{"taskId": "bt-1"})

		case "/batch/checkBatchTask.action":
			_ = json.NewEncoder(w).Encode(map[string]any{"taskId": "bt-1", "taskStatus": 4})

		case "/searchFiles.action":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fileListAO": map[string]any{
					"count": 1,
					"fileList": []map[string]any{
						{"id": "2002", "name": "4k.mkv", "size": 123456},
					},
				},
			})

		case "/person/initMultiUpload":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"uploadFileId": "uf-1", "fileDataExists": 0},
			})

		case "/person/getMultiUploadUrls":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"uploadUrls": map[string]any{
					"partNumber_1": map[string]any{
						"requestURL":    srv.URL + "/upload-slice-1",
						"requestHeader": "X-Test=1",
					},
				},
			})

		case "/person/commitMultiUploadFile":
			_ = json.NewEncoder(w).Encode(map[string]any{"res_code": 0})

		case "/family/manage/getFamilyList.action":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"familyInfoResp": []map[string]any{
					{"familyId": 990011, "remarkName": "我的家庭云", "userRole": 1},
				},
			})

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	drv, err := NewDriver(Config{
		ID:           "189-main",
		Name:         "天翼个人云",
		RefreshToken: "189-rt-init",
		DriveType:    "personal",
		StreamMode:   "redirect",
		StateDir:     t.TempDir(),
		APIURL:       srv.URL,
		AuthURL:      srv.URL,
		UploadURL:    srv.URL,
	})
	if err != nil {
		t.Fatalf("NewDriver failed: %v", err)
	}

	ctx := context.Background()
	if err := drv.LoginCheck(ctx); err != nil {
		t.Fatalf("LoginCheck failed: %v", err)
	}
	if refreshTokenCalls.Load() != 1 {
		t.Fatalf("expected 1 refreshToken call, got %d", refreshTokenCalls.Load())
	}

	space, err := drv.GetSpaceInfo(ctx)
	if err != nil || space.TotalSize != 4398046511104 || space.UsedSize != 65536 {
		t.Fatalf("unexpected space: %+v err=%v", space, err)
	}

	entries, err := drv.List(ctx, "/")
	if err != nil || len(entries) != 1 || entries[0].ID != "1001" || !entries[0].IsDir {
		t.Fatalf("unexpected root entries: %+v err=%v", entries, err)
	}

	st, err := drv.StatByPath(ctx, "/Movies/4k.mkv")
	if err != nil || st.ID != "2002" || st.Size != 123456 {
		t.Fatalf("unexpected StatByPath: %+v err=%v", st, err)
	}

	// Verify 302 first-hop resolution returns final CDN Location.
	stream, err := drv.ResolveStream(ctx, "/Movies/4k.mkv", "Infuse")
	if err != nil || stream.Mode != vfsplugin.StreamModeRedirect || !strings.Contains(stream.URL, "cdn.cloud189.test/real-video.mkv") || stream.FileName != "4k.mkv" {
		t.Fatalf("unexpected ResolveStream: %+v err=%v", stream, err)
	}
	relStream, err := drv.ResolveStream(ctx, "Movies/4k.mkv", "Infuse")
	if err != nil || relStream.FileName != "4k.mkv" || !strings.Contains(relStream.URL, "cdn.cloud189.test/real-video.mkv") {
		t.Fatalf("unexpected relative-path ResolveStream: %+v err=%v", relStream, err)
	}

	tree, err := drv.ExportTreeEntries(ctx, "/", "/", 5*time.Second)
	if err != nil || len(tree) != 2 {
		t.Fatalf("unexpected tree: %+v err=%v", tree, err)
	}

	found, err := drv.Search(ctx, "4k", "/")
	if err != nil || len(found) != 1 {
		t.Fatalf("unexpected search: %+v err=%v", found, err)
	}

	mk, err := drv.MakeDir(ctx, "1001", "Action")
	if err != nil || mk.ID != "3003" {
		t.Fatalf("MakeDir failed: %+v err=%v", mk, err)
	}
	if err := drv.Rename(ctx, "2002", "4k-hdr.mkv"); err != nil || renamed != "4k-hdr.mkv" {
		t.Fatalf("Rename failed: renamed=%q err=%v", renamed, err)
	}
	if err := drv.Move(ctx, "3003", "2002"); err != nil {
		t.Fatalf("Move failed: %v", err)
	}
	if err := drv.Delete(ctx, "2002"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if len(batchTypes) != 2 || batchTypes[0] != "MOVE" || batchTypes[1] != "DELETE" {
		t.Fatalf("unexpected batch task types: %v", batchTypes)
	}

	if err := drv.UploadStream(ctx, "1001", "up.mkv", 5, bytes.NewReader([]byte("hello"))); err != nil || !putUploaded {
		t.Fatalf("UploadStream failed: putUploaded=%v err=%v", putUploaded, err)
	}

	acc, err := drv.ExecuteAction(ctx, "account_info", nil)
	if err != nil || !acc.OK || acc.Data["login_name"] != "13900001111" || acc.Data["recommended_family_id"] != "990011" {
		t.Fatalf("account_info failed: %+v err=%v", acc, err)
	}
}
