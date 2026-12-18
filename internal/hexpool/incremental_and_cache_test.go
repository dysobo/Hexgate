package hexpool

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

func TestDownloadURLCacheDynamicExpiryFromQueryT(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)

	// 1. 115 URL with t = now + 2h -> capped at 45m
	expLong := computeDownloadURLExpiry(fmt.Sprintf("https://cdn.115.com/file?t=%d", now.Add(2*time.Hour).Unix()), now, 120*time.Second)
	if got := expLong.Sub(now); got != maxDynamicDownloadURLTTL {
		t.Fatalf("expected capped TTL %v, got %v", maxDynamicDownloadURLTTL, got)
	}

	// 2. 115 URL with t = now + 20m -> 20m - 5m safety gap = 15m
	expMid := computeDownloadURLExpiry(fmt.Sprintf("https://cdn.115.com/file?t=%d", now.Add(20*time.Minute).Unix()), now, 120*time.Second)
	if got := expMid.Sub(now); got != 15*time.Minute {
		t.Fatalf("expected 15m TTL, got %v", got)
	}

	// 3. URL without t param -> fallback 120s
	expFallback := computeDownloadURLExpiry("https://cdn.115.com/file?plain=1", now, 120*time.Second)
	if got := expFallback.Sub(now); got != 120*time.Second {
		t.Fatalf("expected fallback 120s TTL, got %v", got)
	}
}

type slowDownloadDriver struct {
	*fakeRapidDriver
	downloadCalls atomic.Int32
	cdnURL        string
}

func (d *slowDownloadDriver) DownloadInfoWithUA(_ context.Context, pickCode, _ string) (*vfs.DownloadInfo, error) {
	d.downloadCalls.Add(1)
	time.Sleep(40 * time.Millisecond)
	return &vfs.DownloadInfo{
		URL:      d.cdnURL,
		PickCode: pickCode,
		Header:   http.Header{},
	}, nil
}

func TestAssistSingleflightCoalescesConcurrentDownloadInfo(t *testing.T) {
	payload := []byte("0123456789abcdef0123456789abcdef")
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[:8])
	}))
	defer cdn.Close()

	drv := &slowDownloadDriver{
		fakeRapidDriver: newFakeRapidDriver(""),
		cdnURL:          fmt.Sprintf("%s/file?t=%d", cdn.URL, time.Now().Add(time.Hour).Unix()),
	}
	mgr := NewManager(ManagerOptions{
		CDNHTTPClient: cdn.Client(),
	})

	wantSum := sha1.Sum(payload[:8])
	wantHex := strings.ToUpper(hex.EncodeToString(wantSum[:]))

	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := mgr.computeRangeSHA1WithCache(context.Background(), "115-main", drv, "pc_hot", 0, 7)
			if err != nil {
				errs <- err
				return
			}
			if got != wantHex {
				errs <- fmt.Errorf("got %s want %s", got, wantHex)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent assist failed: %v", err)
	}
	if calls := drv.downloadCalls.Load(); calls != 1 {
		t.Fatalf("expected singleflight to coalesce 5 concurrent requests into 1 DownloadInfoWithUA call, got %d", calls)
	}
}

func TestConsecutiveSingleReceiveReusesShortTTLCache(t *testing.T) {
	store := openTestHexgateStore(t)
	drv := newFakeRapidDriver("")
	drv.dirs["/HexPool"] = &vfs.File{ID: "dir_hp", Name: "HexPool", IsDirFlag: 1}
	drv.children["dir_hp"] = []vfs.File{}

	cfg := &gcfg.Config{
		HexPool: gcfg.HexPoolConfig{
			Enabled:    true,
			ReceiveDir: "/HexPool",
		},
	}
	mgr := NewManager(ManagerOptions{
		Store:        store,
		ConfigLoader: func() *gcfg.Config { return cfg },
		DriverProvider: func(string) (RapidDriver, string, error) {
			return drv, "115-main", nil
		},
	})

	for i := 1; i <= 3; i++ {
		sha := strings.Repeat(fmt.Sprintf("%d", i), 40)
		res := mgr.ReceiveFile(context.Background(), ReceiveItemRequest{
			SHA1:       sha,
			FileSize:   1024,
			FileName:   fmt.Sprintf("Movie.%d.mkv", i),
			ReceiveDir: "/HexPool",
		})
		if !res.OK {
			t.Fatalf("receive #%d failed: %+v", i, res)
		}
	}
	if drv.getByPathFreshCalls != 1 {
		t.Fatalf("expected 1 directory resolve across 3 consecutive single receives, got %d", drv.getByPathFreshCalls)
	}
	if drv.listFilesCalls != 1 {
		t.Fatalf("expected 1 ListFiles across 3 consecutive single receives, got %d", drv.listFilesCalls)
	}
}

type incrementalFakeDriver struct {
	*fakeRapidDriver
	typedScanCalls int
	lastFileType   int
	changesCalls   int
	getInfoCalls   int
	flatFiles      []vfs.File
	nextPage       *vfs.ChangePage
	infoByID       map[string]*vfs.File
}

func (f *incrementalFakeDriver) GetDirByPath(_ context.Context, p string) (*vfs.File, error) {
	if d, ok := f.dirs[p]; ok {
		cp := *d
		return &cp, nil
	}
	return nil, fmt.Errorf("dir not found: %s", p)
}

func (f *incrementalFakeDriver) ListFlatFilesWithPathsWithType(_ context.Context, _, _ string, _ int, fileType int, _ []string) ([]vfs.File, bool, error) {
	f.typedScanCalls++
	f.lastFileType = fileType
	return f.flatFiles, false, nil
}

func (f *incrementalFakeDriver) ListChanges(_ context.Context, cursor string) (*vfs.ChangePage, error) {
	f.changesCalls++
	if cursor == "" {
		return &vfs.ChangePage{Cursor: "100"}, nil
	}
	if f.nextPage != nil {
		return f.nextPage, nil
	}
	return &vfs.ChangePage{Cursor: cursor}, nil
}

func (f *incrementalFakeDriver) GetFileInfo(_ context.Context, fileID string) (*vfs.File, error) {
	f.getInfoCalls++
	if info, ok := f.infoByID[fileID]; ok {
		cp := *info
		return &cp, nil
	}
	return nil, fmt.Errorf("not found: %s", fileID)
}

func TestHexPoolIncrementalBehaviorSync(t *testing.T) {
	store := openTestHexgateStore(t)
	shaOld := strings.Repeat("A", 40)
	shaNew := strings.Repeat("B", 40)

	drv := &incrementalFakeDriver{
		fakeRapidDriver: newFakeRapidDriver(""),
		flatFiles: []vfs.File{
			{
				ID:       "f_old",
				CID:      "cid_root",
				Name:     "Old.Movie.2024.1080p.mkv",
				Path:     "/Movies/Old.Movie.2024.1080p.mkv",
				Size:     2048,
				PickCode: "pc_old",
				Sha1:     shaOld,
			},
		},
		infoByID: map[string]*vfs.File{
			"f_new": {
				ID:       "f_new",
				CID:      "cid_sub",
				Name:     "Show.S01E01.2160p.mkv",
				Size:     4096,
				PickCode: "pc_new",
				Sha1:     shaNew,
			},
		},
	}
	drv.dirs["/Movies"] = &vfs.File{ID: "cid_root", Name: "Movies", IsDirFlag: 1}

	cfg := &gcfg.Config{
		Strm: gcfg.StrmConfig{
			Tasks: []gcfg.StrmTask{
				{Name: "电影 STRM", Enabled: true, Path: "/Movies"},
			},
		},
		HexPool: gcfg.HexPoolConfig{
			Enabled: false,
		},
	}
	mgr := NewManager(ManagerOptions{
		Store:        store,
		ConfigLoader: func() *gcfg.Config { return cfg },
		DriverProvider: func(string) (RapidDriver, string, error) {
			return drv, "115-main", nil
		},
	})

	// 1. Initial sync does full typed flat scan (type=4) and captures baseline cursor.
	sum1, err := mgr.SyncPublishedIncremental(context.Background())
	if err != nil {
		t.Fatalf("initial sync failed: %v", err)
	}
	if sum1.Incremental || sum1.Scanned != 1 || drv.typedScanCalls != 1 || drv.lastFileType != 4 {
		t.Fatalf("unexpected initial sync: sum=%+v scans=%d fileType=%d", sum1, drv.typedScanCalls, drv.lastFileType)
	}

	// 2. Second incremental sync with no changes -> 1 ListChanges call, 0 scans, 0 GetFileInfo.
	drv.nextPage = &vfs.ChangePage{Cursor: "100"}
	sum2, err := mgr.SyncPublishedIncremental(context.Background())
	if err != nil {
		t.Fatalf("noop incremental sync failed: %v", err)
	}
	if !sum2.Incremental || drv.typedScanCalls != 1 || drv.getInfoCalls != 0 {
		t.Fatalf("expected 1-request incremental noop, got sum=%+v scans=%d getInfo=%d", sum2, drv.typedScanCalls, drv.getInfoCalls)
	}

	// 3. Unrelated directory changes -> still 0 scans, 0 GetFileInfo.
	drv.nextPage = &vfs.ChangePage{
		Cursor: "105",
		Changes: []vfs.Change{
			{EventID: 105, Kind: vfs.ChangeAdded, RemoteID: "f_other", ParentID: "cid_unrelated", Name: "Other.mkv", Sha1: strings.Repeat("C", 40)},
		},
	}
	sum3, err := mgr.SyncPublishedIncremental(context.Background())
	if err != nil {
		t.Fatalf("unrelated incremental sync failed: %v", err)
	}
	if !sum3.Incremental || drv.typedScanCalls != 1 || drv.getInfoCalls != 0 {
		t.Fatalf("expected unrelated event ignored without scans, got sum=%+v scans=%d getInfo=%d", sum3, drv.typedScanCalls, drv.getInfoCalls)
	}

	// 4. New subdir created inside /Movies + new video uploaded -> 1 GetFileInfo, 0 full scans.
	drv.nextPage = &vfs.ChangePage{
		Cursor: "110",
		Changes: []vfs.Change{
			{EventID: 108, Kind: vfs.ChangeDirCreated, RemoteID: "cid_sub", ParentID: "cid_root", Name: "Season 01", IsDir: true},
			{EventID: 110, Kind: vfs.ChangeAdded, RemoteID: "f_new", ParentID: "cid_sub", Name: "Show.S01E01.2160p.mkv", PickCode: "pc_new", Sha1: shaNew},
		},
	}
	sum4, err := mgr.SyncPublishedIncremental(context.Background())
	if err != nil {
		t.Fatalf("incremental add sync failed: %v", err)
	}
	if !sum4.Incremental || sum4.Scanned != 1 || drv.typedScanCalls != 1 || drv.getInfoCalls != 1 {
		t.Fatalf("expected incremental upsert with 1 GetFileInfo, got sum=%+v scans=%d getInfo=%d", sum4, drv.typedScanCalls, drv.getInfoCalls)
	}
	pubNew, err := store.HexPool.FindEnabledBySHA1(store.DB, shaNew)
	if err != nil || pubNew == nil || pubNew.FilePath != "/Movies/Season 01/Show.S01E01.2160p.mkv" {
		t.Fatalf("expected incremental published file stored, got pub=%+v err=%v", pubNew, err)
	}

	// 5. Video removed -> pruned incrementally without full scan.
	drv.nextPage = &vfs.ChangePage{
		Cursor: "115",
		Changes: []vfs.Change{
			{EventID: 115, Kind: vfs.ChangeRemoved, RemoteID: "f_old", ParentID: "cid_root", Name: "Old.Movie.2024.1080p.mkv", Sha1: shaOld},
		},
	}
	sum5, err := mgr.SyncPublishedIncremental(context.Background())
	if err != nil {
		t.Fatalf("incremental remove sync failed: %v", err)
	}
	if !sum5.Incremental || sum5.Pruned != 1 || drv.typedScanCalls != 1 {
		t.Fatalf("expected incremental prune without rescan, got sum=%+v scans=%d", sum5, drv.typedScanCalls)
	}

	// 6. Directory rename inside shared tree -> falls back safely to full scan.
	drv.nextPage = &vfs.ChangePage{
		Cursor: "120",
		Changes: []vfs.Change{
			{EventID: 120, Kind: vfs.ChangeRenamed, RemoteID: "cid_sub", ParentID: "cid_root", Name: "Season 02", IsDir: true},
		},
	}
	sum6, err := mgr.SyncPublishedIncremental(context.Background())
	if err != nil {
		t.Fatalf("fallback rescan failed: %v", err)
	}
	if sum6.Incremental || drv.typedScanCalls != 2 {
		t.Fatalf("expected full scan fallback on dir rename, got sum=%+v scans=%d", sum6, drv.typedScanCalls)
	}
}
