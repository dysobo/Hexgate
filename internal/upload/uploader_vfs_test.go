package upload

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
)

func newMockOpenListUploadServer(t *testing.T) (*httptest.Server, *map[string][]byte, *map[string]bool) {
	t.Helper()
	var mu sync.Mutex
	dirs := map[string]bool{
		"/":       true,
		"/Movies": true,
	}
	files := map[string][]byte{
		"/Movies/existing.txt": []byte("same"),
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/fs/list":
			var req struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			dirPath := path.Clean("/" + strings.Trim(req.Path, "/"))
			mu.Lock()
			defer mu.Unlock()
			if !dirs[dirPath] {
				_, _ = io.WriteString(w, `{"code":500,"message":"dir not found"}`)
				return
			}
			var content []map[string]any
			for d := range dirs {
				if d == dirPath {
					continue
				}
				if path.Dir(d) == dirPath {
					content = append(content, map[string]any{
						"name":     path.Base(d),
						"is_dir":   true,
						"modified": "2026-01-01T00:00:00Z",
					})
				}
			}
			for f, data := range files {
				if path.Dir(f) == dirPath {
					content = append(content, map[string]any{
						"name":     path.Base(f),
						"is_dir":   false,
						"size":     len(data),
						"modified": "2026-01-01T00:00:00Z",
					})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    200,
				"message": "success",
				"data": map[string]any{
					"content":  content,
					"total":    len(content),
					"provider": "Local",
				},
			})
		case "/api/fs/get":
			var req struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			clean := path.Clean("/" + strings.Trim(req.Path, "/"))
			mu.Lock()
			defer mu.Unlock()
			if dirs[clean] {
				name := path.Base(clean)
				if clean == "/" {
					name = "/"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    200,
					"message": "success",
					"data": map[string]any{
						"name":     name,
						"is_dir":   true,
						"modified": "2026-01-01T00:00:00Z",
					},
				})
				return
			}
			if data, ok := files[clean]; ok {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    200,
					"message": "success",
					"data": map[string]any{
						"name":     path.Base(clean),
						"is_dir":   false,
						"size":     len(data),
						"modified": "2026-01-01T00:00:00Z",
					},
				})
				return
			}
			_, _ = io.WriteString(w, `{"code":500,"message":"not found"}`)
		case "/api/fs/mkdir":
			var req struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			clean := path.Clean("/" + strings.Trim(req.Path, "/"))
			mu.Lock()
			dirs[clean] = true
			mu.Unlock()
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{}}`)
		case "/api/fs/put":
			rawPath := r.Header.Get("File-Path")
			decoded, err := url.QueryUnescape(rawPath)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			clean := path.Clean("/" + strings.Trim(decoded, "/"))
			mu.Lock()
			dirs[path.Dir(clean)] = true
			files[clean] = body
			mu.Unlock()
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{}}`)
		case "/api/fs/remove":
			var req struct {
				Dir   string   `json:"dir"`
				Names []string `json:"names"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			dirPath := path.Clean("/" + strings.Trim(req.Dir, "/"))
			mu.Lock()
			for _, name := range req.Names {
				delete(files, path.Join(dirPath, name))
			}
			mu.Unlock()
			_, _ = io.WriteString(w, `{"code":200,"message":"success","data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	return srv, &files, &dirs
}

func TestGetDriverForTaskResolvesNamedOpenListAndFallback(t *testing.T) {
	srv, _, _ := newMockOpenListUploadServer(t)
	defer srv.Close()

	configPath := filepath.Join(t.TempDir(), "config.yaml")
	cfg := fmt.Sprintf(`
plugins:
  instances:
    - id: openlist-my-openlist
      name: my-openlist
      type: openlist
      category: storage
      enabled: true
      base_url: %s
      token: test-token
upload:
  tasks:
    - name: named-task
      enabled: true
      driver_name: my-openlist
    - name: fallback-task
      enabled: true
    - name: missing-task
      enabled: true
      driver_name: nonexistent
`, srv.URL)
	if err := os.WriteFile(configPath, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}

	u := NewUploader(configPath, zap.NewNop().Sugar())

	drv0, err := u.getDriverForTask(0)
	if err != nil {
		t.Fatalf("getDriverForTask(0) failed: %v", err)
	}
	name0, kind0 := driverStorageMeta(drv0)
	if name0 != "my-openlist" || kind0 != "openlist" {
		t.Fatalf("unexpected driver meta: name=%q kind=%q", name0, kind0)
	}
	if supportsRapidUpload(drv0) {
		t.Fatal("openlist driver must not report SupportsRapidUpload=true")
	}

	drv1, err := u.getDriverForTask(1)
	if err != nil {
		t.Fatalf("getDriverForTask(1) fallback failed: %v", err)
	}
	name1, kind1 := driverStorageMeta(drv1)
	if name1 != "my-openlist" || kind1 != "openlist" {
		t.Fatalf("unexpected fallback driver meta: name=%q kind=%q", name1, kind1)
	}

	if _, err := u.getDriverForTask(2); err == nil {
		t.Fatal("expected error for unknown driver_name")
	}
}

func TestRunTaskUploadsToOpenListAndGeneratesStorageStrm(t *testing.T) {
	srv, filesPtr, _ := newMockOpenListUploadServer(t)
	defer srv.Close()

	tmpDir := t.TempDir()
	localDir := filepath.Join(tmpDir, "local")
	strmOutDir := filepath.Join(tmpDir, "strm")
	subDir := filepath.Join(localDir, "SciFi")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "Dune.mkv"), []byte("dune-video-bytes"), 0644); err != nil {
		t.Fatal(err)
	}

	configPath := filepath.Join(tmpDir, "config.yaml")
	cfg := fmt.Sprintf(`
system:
  host: http://127.0.0.1:2083
plugins:
  instances:
    - id: openlist-my-openlist
      name: my-openlist
      type: openlist
      category: storage
      enabled: true
      base_url: %s
      token: test-token
strm:
  strm_exts: [".mkv"]
  output_dir: %s
  tasks:
    - name: openlist-movies
      enabled: true
      driver_name: my-openlist
      path: Movies
      mode: overwrite
      strm_format: pickcode
      output_dir: %s
    - name: unrelated-115-movies
      enabled: true
      driver_name: cookie-115
      path: Movies
      mode: overwrite
      strm_format: pickcode
      output_dir: %s
upload:
  tasks:
    - name: openlist-upload
      enabled: true
      driver_name: my-openlist
      local_path: %s
      remote_path: Movies
      conflict_mode: skip
      rapid_upload: true
      generate_strm: true
      strm_task_index: 0
`, srv.URL, strmOutDir, strmOutDir, filepath.Join(tmpDir, "other-strm"), localDir)
	if err := os.WriteFile(configPath, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}

	u := NewUploader(configPath, zap.NewNop().Sugar())
	if err := u.RunTask(0); err != nil {
		t.Fatalf("RunTask failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !u.IsRunning(0) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if u.IsRunning(0) {
		t.Fatal("upload task did not complete in time")
	}

	progress := u.GetProgress(0)
	if progress == nil || progress.Completed != 1 || progress.Failed != 0 {
		t.Fatalf("unexpected upload progress: %+v", progress)
	}

	gotBytes, ok := (*filesPtr)["/Movies/SciFi/Dune.mkv"]
	if !ok || string(gotBytes) != "dune-video-bytes" {
		t.Fatalf("expected uploaded file on OpenList, got ok=%v data=%q", ok, string(gotBytes))
	}

	strmBytes, err := os.ReadFile(filepath.Join(strmOutDir, "SciFi", "Dune.strm"))
	if err != nil {
		t.Fatalf("expected generated STRM file: %v", err)
	}
	wantStrm := "http://127.0.0.1:2083/strm/api/302?storage=my-openlist&path=%2FMovies%2FSciFi%2FDune.mkv"
	if string(strmBytes) != wantStrm {
		t.Fatalf("STRM mismatch:\n got: %s\nwant: %s", string(strmBytes), wantStrm)
	}

	if _, err := os.Stat(filepath.Join(tmpDir, "other-strm", "SciFi", "Dune.strm")); err == nil {
		t.Fatal("unrelated 115 STRM task should not be triggered for OpenList upload")
	}
}

func TestMatchingUploadStrmTasksForDriverFiltersConflictingDriver(t *testing.T) {
	cfg := &gcfg.Config{
		Strm: gcfg.StrmConfig{
			Tasks: []gcfg.StrmTask{
				{Name: "default-task", Enabled: true, Path: "Movies"},
				{Name: "openlist-task", Enabled: true, DriverName: "my-openlist", Path: "Movies"},
				{Name: "other-task", Enabled: true, DriverName: "my-webdav", Path: "Movies"},
			},
		},
	}

	matches := matchingUploadStrmTasksForDriver(cfg, "Movies/A.mkv", gcfg.UploadTask{DriverName: "my-openlist"}, "my-openlist", "openlist")
	if len(matches) != 2 {
		t.Fatalf("expected 2 compatible STRM tasks, got %d: %#v", len(matches), matches)
	}
	if matches[0].Task.Name != "default-task" || matches[1].Task.Name != "openlist-task" {
		t.Fatalf("unexpected matches: %#v", matches)
	}

	ctx := context.Background()
	_ = ctx
}
