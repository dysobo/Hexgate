package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

func TestDriver123PanEndToEnd(t *testing.T) {
	var tokenCalls atomic.Int32
	var renamedTo string
	var movedTo int64
	var trashedIDs []int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/access_token":
			tokenCalls.Add(1)
			exp := time.Now().Add(24 * time.Hour).Format(time.RFC3339)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    0,
				"message": "ok",
				"data": map[string]any{
					"accessToken": "tok-123-abc",
					"expiredAt":   exp,
				},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/user/info":
			if r.Header.Get("Authorization") != "Bearer tok-123-abc" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 401, "message": "unauthorized"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"uid":            10001,
					"nickname":       "tester123",
					"spaceUsed":      1024,
					"spacePermanent": 4096,
					"spaceTemp":      1024,
					"vip":            true,
					"directTraffic":  999999,
				},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/file/list":
			parent := r.URL.Query().Get("parentFileId")
			search := r.URL.Query().Get("searchData")
			if search != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"lastFileId": -1,
						"fileList": []map[string]any{
							{"fileId": 202, "filename": "demo.mkv", "type": 0, "size": 5000, "parentFileId": 101, "etag": "abc123", "trashed": 0},
						},
					},
				})
				return
			}
			switch parent {
			case "0":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"lastFileId": -1,
						"fileList": []map[string]any{
							{"fileId": 101, "filename": "Movies", "type": 1, "size": 0, "parentFileId": 0, "trashed": 0},
							{"fileId": 109, "filename": "Deleted.mkv", "type": 0, "size": 10, "parentFileId": 0, "trashed": 1},
						},
					},
				})
			case "101":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"lastFileId": -1,
						"fileList": []map[string]any{
							{"fileId": 202, "filename": "demo.mkv", "type": 0, "size": 5000, "parentFileId": 101, "etag": "abc123", "trashed": 0, "updateAt": "2026-06-01 12:00:00"},
						},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{"lastFileId": -1, "fileList": []any{}},
				})
			}

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/file/detail":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"fileID":       202,
					"filename":     "demo.mkv",
					"type":         0,
					"size":         5000,
					"etag":         "abc123",
					"parentFileID": 101,
					"trashed":      0,
				},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/file/download_info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"downloadUrl": "https://cdn.123pan.test/demo.mkv?sig=1",
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/upload/v1/file/mkdir":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"dirID": 303},
			})

		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/file/name":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			renamedTo, _ = body["fileName"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/file/move":
			var body struct {
				ToParentFileID int64 `json:"toParentFileID"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			movedTo = body.ToParentFileID
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/file/trash":
			var body struct {
				FileIDs []int64 `json:"fileIDs"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			trashedIDs = body.FileIDs
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})

		case r.Method == http.MethodPost && r.URL.Path == "/upload/v2/file/create":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"fileID": 404,
					"reuse":  true,
				},
			})

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/offline/download":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"taskID": 888},
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/offline/download/process":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"process": 100.0, "status": 2},
			})

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	drv, err := NewDriver(Config{
		ID:           "123-main",
		Name:         "123主盘",
		BaseURL:      srv.URL,
		ClientID:     "cid-test",
		ClientSecret: "csec-test",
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

	space, err := drv.GetSpaceInfo(ctx)
	if err != nil {
		t.Fatalf("GetSpaceInfo failed: %v", err)
	}
	if space.TotalSize != 5120 || space.UsedSize != 1024 {
		t.Fatalf("unexpected space: %+v", space)
	}

	// Verify token was persisted to stateDir and reused by a second driver instance.
	drv2, err := NewDriver(Config{
		ID:           "123-main",
		Name:         "123主盘",
		BaseURL:      srv.URL,
		ClientID:     "cid-test",
		ClientSecret: "csec-test",
		StateDir:     stateDir,
	})
	if err != nil {
		t.Fatalf("NewDriver #2 failed: %v", err)
	}
	if err := drv2.LoginCheck(ctx); err != nil {
		t.Fatalf("drv2.LoginCheck failed: %v", err)
	}
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("expected persisted token to avoid second /access_token call, got %d", got)
	}

	// List root & StatByPath
	entries, err := drv.List(ctx, "/")
	if err != nil || len(entries) != 1 || entries[0].Name != "Movies" || !entries[0].IsDir {
		t.Fatalf("unexpected root entries: %+v err=%v", entries, err)
	}

	st, err := drv.StatByPath(ctx, "/Movies/demo.mkv")
	if err != nil || st.ID != "202" || st.Size != 5000 {
		t.Fatalf("unexpected StatByPath: %+v err=%v", st, err)
	}

	stByID, err := drv.StatByID(ctx, "202")
	if err != nil || stByID.Name != "demo.mkv" {
		t.Fatalf("unexpected StatByID: %+v err=%v", stByID, err)
	}

	// ResolveStream 302 (both leading-slash and relative path)
	stream, err := drv.ResolveStream(ctx, "/Movies/demo.mkv", "Infuse/8")
	if err != nil || stream.Mode != vfsplugin.StreamModeRedirect || !strings.Contains(stream.URL, "cdn.123pan.test") || stream.FileName != "demo.mkv" {
		t.Fatalf("unexpected ResolveStream: %+v err=%v", stream, err)
	}
	relStream, err := drv.ResolveStream(ctx, "Movies/demo.mkv", "Infuse/8")
	if err != nil || relStream.FileName != "demo.mkv" || !strings.Contains(relStream.URL, "cdn.123pan.test") {
		t.Fatalf("unexpected relative-path ResolveStream: %+v err=%v", relStream, err)
	}

	// ExportTreeEntries
	tree, err := drv.ExportTreeEntries(ctx, "/", "/", 5*time.Second)
	if err != nil || len(tree) != 2 {
		t.Fatalf("unexpected ExportTreeEntries: %+v err=%v", tree, err)
	}

	// Search
	found, err := drv.Search(ctx, "demo", "/")
	if err != nil || len(found) != 1 || found[0].ID != "202" {
		t.Fatalf("unexpected Search: %+v err=%v", found, err)
	}

	// MakeDir / Rename / Move / Delete
	mk, err := drv.MakeDir(ctx, "/Movies", "NewDir")
	if err != nil || mk.ID != "303" {
		t.Fatalf("MakeDir failed: %+v err=%v", mk, err)
	}
	if err := drv.Rename(ctx, "202", "demo-renamed.mkv"); err != nil || renamedTo != "demo-renamed.mkv" {
		t.Fatalf("Rename failed: renamedTo=%q err=%v", renamedTo, err)
	}
	if err := drv.Move(ctx, "303", "202"); err != nil || movedTo != 303 {
		t.Fatalf("Move failed: movedTo=%d err=%v", movedTo, err)
	}
	if err := drv.Delete(ctx, "202"); err != nil || len(trashedIDs) != 1 || trashedIDs[0] != 202 {
		t.Fatalf("Delete failed: trashed=%v err=%v", trashedIDs, err)
	}

	// Rapid upload via stream
	if err := drv.UploadStream(ctx, "101", "rapid.mkv", 5, bytes.NewReader([]byte("hello"))); err != nil {
		t.Fatalf("UploadStream failed: %v", err)
	}

	// Actions
	accResp, err := drv.ExecuteAction(ctx, "account_info", nil)
	if err != nil || !accResp.OK || accResp.Data["nickname"] != "tester123" {
		t.Fatalf("account_info failed: %+v err=%v", accResp, err)
	}
	offResp, err := drv.ExecuteAction(ctx, "offline_download", map[string]any{"url": "https://example.com/a.mkv", "dir_id": "101"})
	if err != nil || !offResp.OK || offResp.TaskID != "888" {
		t.Fatalf("offline_download failed: %+v err=%v", offResp, err)
	}
	stResp, err := drv.ExecuteAction(ctx, "offline_status", map[string]any{"task_id": "888"})
	if err != nil || !stResp.OK || stResp.Data["status_label"] != "已完成" {
		t.Fatalf("offline_status failed: %+v err=%v", stResp, err)
	}

	// Confirm state file exists inside temp dir.
	matches, _ := filepath.Glob(filepath.Join(stateDir, "123pan", "*.json"))
	if len(matches) == 0 {
		t.Fatalf("expected persisted token state file under %s", stateDir)
	}
	_ = os.RemoveAll(stateDir)
}
