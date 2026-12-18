package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type rewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	clone.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func TestDriverGuangyaPanEndToEnd(t *testing.T) {
	var refreshed bool
	var renamed string
	var moved bool
	var recycled bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/auth/token":
			refreshed = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "gy-access-new",
				"refresh_token": "gy-refresh-new",
				"expires_in":    7200,
			})

		case "/v1/user/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sub":          "u-100",
				"name":         "光鸭用户",
				"phone_number": "13800138000",
			})

		case "/assets/v1/get_assets":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"totalSpaceSize":        2199023255552,
					"usedSpaceSize":         1073741824,
					"vipStatus":             1,
					"freeDirectLinkTraffic": 5368709120,
				},
			})

		case "/userres/v1/file/get_file_list":
			var body struct {
				ParentID string `json:"parentId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body.ParentID {
			case "":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"total": 1,
						"list": []map[string]any{
							{"fileId": "dir-1", "fileName": "Anime", "resType": 2, "utime": 1700000000},
						},
					},
				})
			case "dir-1":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"total": 1,
						"list": []map[string]any{
							{"fileId": "file-1", "parentId": "dir-1", "fileName": "ep01.mkv", "fileSize": 8888, "resType": 1, "md5": "deadbeef", "utime": 1700000001},
						},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{"total": 0, "list": []any{}},
				})
			}

		case "/userres/v1/file/get_file_detail":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"fileInfo": map[string]any{
						"fileId":   "file-1",
						"parentId": "dir-1",
						"fileName": "ep01.mkv",
						"fileSize": 8888,
						"resType":  1,
					},
				},
			})

		case "/userres/v1/get_res_download_url":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"signedURL":   "https://cdn.guangyapan.test/ep01.mkv?auth=ok",
					"urlDuration": 900,
				},
			})

		case "/userres/v1/file/create_dir":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"fileId": "dir-2", "fileName": "Sub", "parentId": "dir-1", "resType": 2},
			})

		case "/userres/v1/file/rename":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			renamed = body["newName"]
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})

		case "/userres/v1/file/move_file":
			moved = true
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"taskId": "t-mv"}})

		case "/userres/v1/file/recycle_file":
			recycled = true
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})

		case "/userres/v1/file/search_files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"total": 1,
					"list":  []map[string]any{{"fileId": "file-1", "fileName": "ep01.mkv", "resType": 1, "fileSize": 8888}},
				},
			})

		case "/userres/v2/get_res_center_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"taskId": "up-task-1"},
			})

		case "/userres/v1/check_can_flash_upload":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"canFlashUpload": true},
			})

		case "/userres/v1/file/get_info_by_task_id":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"fileId": "file-up-1", "fileName": "flash.mkv"},
			})

		case "/cloudcollection/v1/create_task":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"taskId": "cloud-task-9"},
			})

		case "/cloudcollection/v1/list_task":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"total": 1,
					"list": []map[string]any{
						{"taskId": "cloud-task-9", "fileName": "movie.mkv", "status": 1, "totalSize": 102400},
					},
				},
			})

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	parsed, _ := url.Parse(srv.URL)
	httpCli := &http.Client{
		Transport: &rewriteTransport{target: parsed, base: srv.Client().Transport},
		Timeout:   10 * time.Second,
	}

	drv, err := NewDriver(Config{
		ID:           "gy-main",
		Name:         "光鸭主盘",
		RefreshToken: "gy-refresh-init",
		StreamMode:   "redirect",
		StateDir:     t.TempDir(),
		HTTPClient:   httpCli,
	})
	if err != nil {
		t.Fatalf("NewDriver failed: %v", err)
	}

	ctx := context.Background()
	if err := drv.LoginCheck(ctx); err != nil {
		t.Fatalf("LoginCheck failed: %v", err)
	}
	if !refreshed {
		t.Fatalf("expected refresh token flow when access token is initially empty")
	}

	space, err := drv.GetSpaceInfo(ctx)
	if err != nil || space.TotalSize != 2199023255552 || space.UsedSize != 1073741824 {
		t.Fatalf("unexpected space: %+v err=%v", space, err)
	}

	entries, err := drv.List(ctx, "/")
	if err != nil || len(entries) != 1 || entries[0].ID != "dir-1" || !entries[0].IsDir {
		t.Fatalf("unexpected list: %+v err=%v", entries, err)
	}

	st, err := drv.StatByPath(ctx, "/Anime/ep01.mkv")
	if err != nil || st.ID != "file-1" || st.Size != 8888 {
		t.Fatalf("unexpected StatByPath: %+v err=%v", st, err)
	}

	stID, err := drv.StatByID(ctx, "file-1")
	if err != nil || stID.Name != "ep01.mkv" {
		t.Fatalf("unexpected StatByID: %+v err=%v", stID, err)
	}

	stream, err := drv.ResolveStream(ctx, "/Anime/ep01.mkv", "Infuse/8")
	if err != nil || stream.Mode != vfsplugin.StreamModeRedirect || !strings.Contains(stream.URL, "cdn.guangyapan.test") || stream.CacheTTLSec != 900 || stream.FileName != "ep01.mkv" {
		t.Fatalf("unexpected stream: %+v err=%v", stream, err)
	}
	relStream, err := drv.ResolveStream(ctx, "Anime/ep01.mkv", "Infuse/8")
	if err != nil || relStream.FileName != "ep01.mkv" || !strings.Contains(relStream.URL, "cdn.guangyapan.test") {
		t.Fatalf("unexpected relative-path stream: %+v err=%v", relStream, err)
	}

	tree, err := drv.ExportTreeEntries(ctx, "/", "/", 5*time.Second)
	if err != nil || len(tree) != 2 {
		t.Fatalf("unexpected tree: %+v err=%v", tree, err)
	}

	found, err := drv.Search(ctx, "ep01", "/")
	if err != nil || len(found) != 1 {
		t.Fatalf("unexpected search: %+v err=%v", found, err)
	}

	mk, err := drv.MakeDir(ctx, "dir-1", "Sub")
	if err != nil || mk.ID != "dir-2" {
		t.Fatalf("MakeDir failed: %+v err=%v", mk, err)
	}
	if err := drv.Rename(ctx, "file-1", "ep01-new.mkv"); err != nil || renamed != "ep01-new.mkv" {
		t.Fatalf("Rename failed: renamed=%q err=%v", renamed, err)
	}
	if err := drv.Move(ctx, "dir-2", "file-1"); err != nil || !moved {
		t.Fatalf("Move failed: err=%v", err)
	}
	if err := drv.Delete(ctx, "file-1"); err != nil || !recycled {
		t.Fatalf("Delete failed: err=%v", err)
	}
	if err := drv.UploadStream(ctx, "dir-1", "flash.mkv", 5, bytes.NewReader([]byte("12345"))); err != nil {
		t.Fatalf("UploadStream failed: %v", err)
	}

	acc, err := drv.ExecuteAction(ctx, "account_info", nil)
	if err != nil || !acc.OK || acc.Data["name"] != "光鸭用户" {
		t.Fatalf("account_info failed: %+v err=%v", acc, err)
	}
	off, err := drv.ExecuteAction(ctx, "offline_download", map[string]any{"url": "magnet:?xt=urn:btih:123"})
	if err != nil || !off.OK || off.TaskID != "cloud-task-9" {
		t.Fatalf("offline_download failed: %+v err=%v", off, err)
	}
	listResp, err := drv.ExecuteAction(ctx, "offline_tasks", map[string]any{"task_id": "cloud-task-9"})
	if err != nil || !listResp.OK || listResp.Data["total"] != 1 {
		t.Fatalf("offline_tasks failed: %+v err=%v", listResp, err)
	}
}
