package hexpool

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
	"github.com/Qoo-330ml/Hexgate/pkg/hexpoolproto"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openTestHexgateStore(t *testing.T) *database.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&database.HexPoolPublishedFile{},
		&database.HexPoolTransferLog{},
		&database.OrganizerRecord{},
		&database.RemoteFileCache{},
		&database.UploadRecord{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return &database.Store{
		DB:      db,
		HexPool: database.NewHexPoolStore(),
	}
}

type fakeRapidDriver struct {
	mu                  sync.Mutex
	cdnURL              string
	fileMissing         bool
	requireRange        bool
	expectedSignKey     string
	expectedSignChk     string
	expectedSignVal     string
	downloadCalls       int
	rapidUploadCalls    int
	getByPathFreshCalls int
	listFilesCalls      int
	offlineAddedURLs    []string
	bgPrioritySeen      bool
	dirs                map[string]*vfs.File
	children            map[string][]vfs.File
}

func newFakeRapidDriver(cdnURL string) *fakeRapidDriver {
	return &fakeRapidDriver{
		cdnURL: cdnURL,
		dirs: map[string]*vfs.File{
			"/":           {ID: "0", Name: "/", IsDirFlag: 1},
			"/HexPool收件箱": {ID: "dir_rx", Name: "HexPool收件箱", IsDirFlag: 1},
		},
		children: map[string][]vfs.File{},
	}
}

func (f *fakeRapidDriver) GetFileInfo(_ context.Context, fileID string) (*vfs.File, error) {
	return &vfs.File{ID: fileID, Name: "sample.mkv", Size: 524288}, nil
}

func (f *fakeRapidDriver) GetFileByPathFresh(ctx context.Context, p string) (*vfs.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getByPathFreshCalls++
	if vfs.IsBackgroundPriority(ctx) {
		f.bgPrioritySeen = true
	}
	if d, ok := f.dirs[p]; ok {
		return d, nil
	}
	return nil, fmt.Errorf("not found")
}

func (f *fakeRapidDriver) ListFiles(ctx context.Context, cid string) ([]vfs.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listFilesCalls++
	if vfs.IsBackgroundPriority(ctx) {
		f.bgPrioritySeen = true
	}
	return f.children[cid], nil
}

func (f *fakeRapidDriver) MakeDir(_ context.Context, parentID, dirName string) (*vfs.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := &vfs.File{ID: "dir_" + dirName, CID: parentID, Name: dirName, IsDirFlag: 1}
	f.dirs["/"+dirName] = d
	return d, nil
}

func (f *fakeRapidDriver) RapidUploadBySHA1(_ context.Context, dirID, fileName string, fileSize int64, sha1Value, rangeSignKey, rangeSignValue string) (*vfs.File, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rapidUploadCalls++
	if f.requireRange && (rangeSignKey == "" || rangeSignValue == "") {
		return nil, &vfs.RapidUploadRangeRequiredError{
			SignKey:   f.expectedSignKey,
			SignCheck: f.expectedSignChk,
		}
	}
	if f.requireRange {
		if rangeSignKey != f.expectedSignKey || !strings.EqualFold(rangeSignValue, f.expectedSignVal) {
			return nil, fmt.Errorf("range sign mismatch: got %s/%s", rangeSignKey, rangeSignValue)
		}
	}
	return &vfs.File{ID: "fid_created_1", CID: dirID, Name: fileName, Size: fileSize, Sha1: sha1Value}, nil
}

func (f *fakeRapidDriver) DownloadInfoWithUA(ctx context.Context, pickCode, _ string) (*vfs.DownloadInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.downloadCalls++
	if vfs.IsBackgroundPriority(ctx) {
		f.bgPrioritySeen = true
	}
	if f.fileMissing {
		return nil, &vfsplugin.PluginError{Code: vfsplugin.ErrCodeNotFound, Message: "file not found"}
	}
	return &vfs.DownloadInfo{
		URL:    f.cdnURL + "/" + pickCode,
		Header: http.Header{"User-Agent": []string{ua115Disk}},
	}, nil
}

func (f *fakeRapidDriver) ExecuteAction(_ context.Context, actionID string, params map[string]any) (*vfsplugin.ActionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if actionID == "offline_add" {
		if u, ok := params["url"].(string); ok {
			f.offlineAddedURLs = append(f.offlineAddedURLs, u)
		}
		return &vfsplugin.ActionResponse{OK: true}, nil
	}
	return nil, fmt.Errorf("unsupported action %s", actionID)
}

func TestHexPoolEndToEndStatus7ChallengeAndSecurityInvariants(t *testing.T) {
	// 1. Prepare deterministic 512KB media payload served by fake local CDN supporting Range requests.
	payload := bytes.Repeat([]byte("HEXGATE-MEDIA-BLOCK-"), 26215) // 524,300 bytes
	fullSum := sha1.Sum(payload)
	fullSHA1 := strings.ToUpper(hex.EncodeToString(fullSum[:]))

	const rangeStart, rangeEnd = 65536, 196607 // 128KB
	rangeSpec := fmt.Sprintf("%d-%d", rangeStart, rangeEnd)
	expectedRangeSum := sha1.Sum(payload[rangeStart : rangeEnd+1])
	expectedSignVal := strings.ToUpper(hex.EncodeToString(expectedRangeSum[:]))

	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var s, e int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &s, &e); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[s : e+1])
	}))
	defer cdnSrv.Close()

	// 2. Start fake HexPool Gateway server.
	gw := newFakeHexPoolGateway(t)
	gwSrvURL := gw.URL()

	// Issue invite code from gateway admin API.
	req, _ := http.NewRequest(http.MethodPost, gwSrvURL+"/hexpool/admin/api/invites", strings.NewReader(`{"max_uses":5}`))
	req.Header.Set("X-Admin-Token", "gw-admin")
	req.Header.Set("Content-Type", "application/json")
	invResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create invite: %v", err)
	}
	var inv struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(invResp.Body).Decode(&inv)
	invResp.Body.Close()

	// Register Source Node A and Target Node B.
	srcReg, err := NewGatewayClient(gwSrvURL, "", nil).RegisterNode(context.Background(), hexpoolproto.RegisterNodeRequest{
		InviteCode: inv.Code,
		NodeName:   "Source-NAS-A",
	})
	if err != nil {
		t.Fatalf("register source: %v", err)
	}
	dstReg, err := NewGatewayClient(gwSrvURL, "", nil).RegisterNode(context.Background(), hexpoolproto.RegisterNodeRequest{
		InviteCode: inv.Code,
		NodeName:   "Target-NAS-B",
	})
	if err != nil {
		t.Fatalf("register target: %v", err)
	}

	// 3. Configure Source Manager A with a 115 STRM task covering /电影.
	srcStore := openTestHexgateStore(t)
	srcDriver := newFakeRapidDriver(cdnSrv.URL)
	srcDriver.dirs["/电影"] = &vfs.File{ID: "cid_movies", Name: "电影", IsDirFlag: 1}
	srcDriver.children["cid_movies"] = []vfs.File{
		{
			ID:       "f_interstellar",
			Name:     "Interstellar.2014.2160p.mkv",
			Size:     int64(len(payload)),
			PickCode: "pc_secret_12345",
			Sha1:     fullSHA1,
		},
	}
	srcCfg := &gcfg.Config{
		Strm: gcfg.StrmConfig{
			Tasks: []gcfg.StrmTask{
				{Name: "movie-strm", Enabled: true, Path: "/电影", DriverName: "115主盘"},
			},
		},
		HexPool: gcfg.HexPoolConfig{
			Enabled:              true,
			PoolURL:              gwSrvURL,
			NodeID:               srcReg.NodeID,
			NodeToken:            srcReg.NodeToken,
			AssistEnabled:        true,
			AssistMaxQPS:         10,
			AssistMaxPerHour:     10,
			AssistMaxPerDay:      20,
			AssistMaxConcurrency: 2,
		},
	}
	srcMgr := NewManager(ManagerOptions{
		Store:        srcStore,
		ConfigLoader: func() *gcfg.Config { return srcCfg },
		DriverProvider: func(driverName string) (RapidDriver, string, error) {
			return srcDriver, driverName, nil
		},
		CDNHTTPClient: cdnSrv.Client(),
	})
	srcMgr.Start()
	defer srcMgr.Stop()

	// Wait for Source WS connection.
	deadline := time.Now().Add(3 * time.Second)
	for !srcMgr.Status().WSConnected && time.Now().Before(deadline) {
		time.Sleep(30 * time.Millisecond)
	}
	if !srcMgr.Status().WSConnected {
		t.Fatal("source manager failed to establish WS connection")
	}

	// Sync local OrganizerRecord -> local allowlist + Gateway index.
	syncRes, err := srcMgr.SyncPublished(context.Background())
	if err != nil {
		t.Fatalf("sync published failed: %v", err)
	}
	if syncRes.Scanned != 1 || syncRes.Upserted != 1 {
		t.Fatalf("unexpected sync summary: %+v", syncRes)
	}

	// 4. Configure Target Manager B (fake 115 requires status=7 Range verification).
	dstStore := openTestHexgateStore(t)
	dstDriver := newFakeRapidDriver(cdnSrv.URL)
	dstDriver.requireRange = true
	dstDriver.expectedSignKey = "sk_115_once"
	dstDriver.expectedSignChk = rangeSpec
	dstDriver.expectedSignVal = expectedSignVal

	dstCfg := &gcfg.Config{
		HexPool: gcfg.HexPoolConfig{
			Enabled:       true,
			PoolURL:       gwSrvURL,
			NodeID:        dstReg.NodeID,
			NodeToken:     dstReg.NodeToken,
			ReceiveDriver: "115接收盘",
			ReceiveDir:    "/HexPool收件箱",
		},
	}
	dstMgr := NewManager(ManagerOptions{
		Store:        dstStore,
		ConfigLoader: func() *gcfg.Config { return dstCfg },
		DriverProvider: func(driverName string) (RapidDriver, string, error) {
			return dstDriver, driverName, nil
		},
	})

	// E2E Test: Target triggers RapidUploadBySHA1 -> status=7 -> Gateway WS -> Source Range SHA1 -> Target 2nd submit succeeds!
	rxRes := dstMgr.ReceiveFile(context.Background(), ReceiveItemRequest{
		SHA1:     fullSHA1,
		FileName: "Interstellar.2014.2160p.mkv",
		FileSize: int64(len(payload)),
	})
	if !rxRes.OK || rxRes.Method != "rapid" || rxRes.HolderAlias != "Source-NAS-A" {
		t.Fatalf("expected e2e rapid transfer success via Source-NAS-A, got %+v", rxRes)
	}
	if dstDriver.rapidUploadCalls != 2 {
		t.Fatalf("expected 2 rapid upload calls (initial + signed), got %d", dstDriver.rapidUploadCalls)
	}
	if !srcDriver.bgPrioritySeen {
		t.Fatal("expected source DownloadInfoWithUA to carry BackgroundPriority")
	}

	// Verify DownloadURL short cache: second direct challenge for same file reuses cached URL (downloadCalls stays 1).
	time.Sleep(120 * time.Millisecond)
	ch2 := srcMgr.HandleChallenge(context.Background(), hexpoolproto.ChallengeRequest{
		RequestID: "req_cache_hit",
		SHA1:      fullSHA1,
		SignCheck: "0-4095",
	})
	if !ch2.OK || srcDriver.downloadCalls != 1 {
		t.Fatalf("expected cached download URL reuse (downloadCalls=1), got ok=%v calls=%d err=%s", ch2.OK, srcDriver.downloadCalls, ch2.ErrorMsg)
	}

	// 5. Security Negative Tests on Source Node:
	// (a) Unshared SHA1 -> NOT_SHARED
	negUnshared := srcMgr.HandleChallenge(context.Background(), hexpoolproto.ChallengeRequest{
		RequestID: "req_neg_unshared",
		SHA1:      "1111111111111111111111111111111111111111",
		SignCheck: "0-1023",
	})
	if negUnshared.OK || negUnshared.ErrorCode != hexpoolproto.ErrCodeNotShared {
		t.Fatalf("expected NOT_SHARED for unshared sha1, got %+v", negUnshared)
	}

	// (b) Span > 256KB -> INVALID_RANGE
	negTooBig := srcMgr.HandleChallenge(context.Background(), hexpoolproto.ChallengeRequest{
		RequestID: "req_neg_big",
		SHA1:      fullSHA1,
		SignCheck: "0-300000",
	})
	if negTooBig.OK || negTooBig.ErrorCode != hexpoolproto.ErrCodeInvalidRange {
		t.Fatalf("expected INVALID_RANGE for >256KB span, got %+v", negTooBig)
	}

	// (c) End >= file_size -> INVALID_RANGE
	negOutOfBounds := srcMgr.HandleChallenge(context.Background(), hexpoolproto.ChallengeRequest{
		RequestID: "req_neg_oob",
		SHA1:      fullSHA1,
		SignCheck: fmt.Sprintf("%d-%d", len(payload)-10, len(payload)+10),
	})
	if negOutOfBounds.OK || negOutOfBounds.ErrorCode != hexpoolproto.ErrCodeInvalidRange {
		t.Fatalf("expected INVALID_RANGE for end >= file_size, got %+v", negOutOfBounds)
	}

	// (d) Expired deadline -> DEADLINE_EXCEEDED
	negExpired := srcMgr.HandleChallenge(context.Background(), hexpoolproto.ChallengeRequest{
		RequestID:    "req_neg_expired",
		SHA1:         fullSHA1,
		SignCheck:    "0-1023",
		DeadlineUnix: time.Now().Add(-5 * time.Second).Unix(),
	})
	if negExpired.OK || negExpired.ErrorCode != hexpoolproto.ErrCodeDeadlineExceeded {
		t.Fatalf("expected DEADLINE_EXCEEDED, got %+v", negExpired)
	}

	// (e) Rate limit exceeded -> RATE_LIMITED
	srcCfg.HexPool.AssistMaxPerHour = 1
	srcMgr.limiter.Reconfigure(10, 1, 1, 2)
	// First call uses quota (already >1 events in limiter from earlier tests -> immediate RATE_LIMITED)
	negRate := srcMgr.HandleChallenge(context.Background(), hexpoolproto.ChallengeRequest{
		RequestID: "req_neg_rate",
		SHA1:      fullSHA1,
		SignCheck: "0-1023",
	})
	if negRate.OK || negRate.ErrorCode != hexpoolproto.ErrCodeRateLimited {
		t.Fatalf("expected RATE_LIMITED, got %+v", negRate)
	}

	// (f) Source goes offline -> Target fails cleanly with NO_ONLINE_HOLDER without submitting offline tasks.
	srcMgr.Stop()
	time.Sleep(150 * time.Millisecond)

	rxOffline := dstMgr.ReceiveFile(context.Background(), ReceiveItemRequest{
		SHA1:     fullSHA1,
		FileName: "Interstellar.2014.2160p.mkv",
		FileSize: int64(len(payload)),
	})
	if rxOffline.OK || rxOffline.Method != "failed" || rxOffline.ErrorCode != hexpoolproto.ErrCodeNoOnlineHolder {
		t.Fatalf("expected clean NO_ONLINE_HOLDER failure when holder offline, got %+v", rxOffline)
	}
	if len(dstDriver.offlineAddedURLs) != 0 {
		t.Fatalf("expected no offline_add calls, got %+v", dstDriver.offlineAddedURLs)
	}

	// (g) HOLDER_FILE_MISSING auto-disables stale local allowlist entry.
	srcMgr.limiter.Reconfigure(10, 100, 100, 2)
	srcMgr.urlCache.Delete("115主盘", "pc_secret_12345", ua115Disk)
	srcDriver.fileMissing = true
	negMissing := srcMgr.HandleChallenge(context.Background(), hexpoolproto.ChallengeRequest{
		RequestID: "req_neg_missing",
		SHA1:      fullSHA1,
		SignCheck: "0-1023",
	})
	if negMissing.OK || negMissing.ErrorCode != hexpoolproto.ErrCodeHolderFileMissing {
		t.Fatalf("expected HOLDER_FILE_MISSING, got %+v", negMissing)
	}
	if cnt := srcStore.HexPool.CountEnabledPublished(srcStore.DB); cnt != 0 {
		t.Fatalf("expected stale allowlist entry auto-disabled, still enabled=%d", cnt)
	}
}

func TestStartReceiveBatchReusesDirAndListCache(t *testing.T) {
	store := openTestHexgateStore(t)
	drv := newFakeRapidDriver("")
	drv.children["dir_rx"] = []vfs.File{
		{ID: "existing_1", Name: "Ep01.mkv", Size: 1024, Sha1: "1111111111111111111111111111111111111111"},
	}
	cfg := &gcfg.Config{
		HexPool: gcfg.HexPoolConfig{
			Enabled:       true,
			ReceiveDriver: "115接收盘",
			ReceiveDir:    "/HexPool收件箱",
		},
	}
	mgr := NewManager(ManagerOptions{
		Store:        store,
		ConfigLoader: func() *gcfg.Config { return cfg },
		DriverProvider: func(driverName string) (RapidDriver, string, error) {
			return drv, driverName, nil
		},
	})
	mgr.batchPace = time.Millisecond

	snap := mgr.StartReceiveBatch([]ReceiveItemRequest{
		{SHA1: "1111111111111111111111111111111111111111", FileName: "Ep01.mkv", FileSize: 1024},
		{SHA1: "2222222222222222222222222222222222222222", FileName: "Ep02.mkv", FileSize: 2048},
		{SHA1: "2222222222222222222222222222222222222222", FileName: "Ep02_dup.mkv", FileSize: 2048},
		{SHA1: "3333333333333333333333333333333333333333", FileName: "Ep03.mkv", FileSize: 3072},
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok := mgr.GetReceiveTask(snap.TaskID)
		if ok && !cur.Running {
			if cur.Succeeded != 4 || cur.Failed != 0 {
				t.Fatalf("expected 4 succeeded, got %+v", cur)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	drv.mu.Lock()
	defer drv.mu.Unlock()
	if drv.getByPathFreshCalls != 1 {
		t.Fatalf("expected GetFileByPathFresh called once across 4 batch items, got %d", drv.getByPathFreshCalls)
	}
	if drv.listFilesCalls != 1 {
		t.Fatalf("expected ListFiles called once across 4 batch items, got %d", drv.listFilesCalls)
	}
	if drv.rapidUploadCalls != 2 {
		t.Fatalf("expected 2 rapid upload calls (Ep02 + Ep03), got %d", drv.rapidUploadCalls)
	}
}
