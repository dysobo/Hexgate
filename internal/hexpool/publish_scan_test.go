package hexpool

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
	"github.com/Qoo-330ml/Hexgate/pkg/hexpoolproto"
)

func TestInferVideoMetaFromPath(t *testing.T) {
	tv := inferVideoMetaFromPath("/video/每日更新/此刻的生活/Season 01/此刻的生活.S01E09.2026.2160p.WEB-DL.HEVC.mkv", "此刻的生活.S01E09.2026.2160p.WEB-DL.HEVC.mkv")
	if tv.MediaType != "tv" || tv.Season != 1 || tv.Episode != 9 || tv.Year != 2026 || tv.Quality != "2160P" || tv.VideoCodec != "HEVC" {
		t.Fatalf("unexpected tv meta: %+v", tv)
	}
	if tv.Title != "此刻的生活" {
		t.Fatalf("expected title 此刻的生活, got %q", tv.Title)
	}

	mov := inferVideoMetaFromPath("/video/电影/Dune.Part.Two.2024.4K.Remux.H265.mkv", "Dune.Part.Two.2024.4K.Remux.H265.mkv")
	if mov.MediaType != "movie" || mov.Year != 2024 || mov.Quality != "4K" || mov.Source != "REMUX" || mov.VideoCodec != "HEVC" {
		t.Fatalf("unexpected movie meta: %+v", mov)
	}
}

func TestResolveStrmShareScopesIncludesDisabledAndSkipsNon115(t *testing.T) {
	cfg := &gcfg.Config{
		Cookies: gcfg.CookiesConfig{
			MainCookies: []gcfg.CookieEntry{
				{Name: "115主号", Enabled: true, Cookie: "UID=1; CID=2; SEID=3"},
				{Name: "115副号", Enabled: true, Cookie: "UID=4; CID=5; SEID=6"},
			},
		},
		Plugins: gcfg.PluginsConfig{
			Instances: []gcfg.PluginInstance{
				{ID: "alist-1", Name: "OpenList-A", Type: "openlist", Enabled: true},
				{ID: "dav-1", Name: "WebDAV-Disabled", Type: "webdav", Enabled: false},
			},
		},
		Strm: gcfg.StrmConfig{
			Tasks: []gcfg.StrmTask{
				{Name: "默认主号电影", Enabled: true, Path: "video/电影", DriverName: ""},
				{Name: "暂停的115剧集", Enabled: false, Path: "/video/剧集", DriverName: "cookie:1"},
				{Name: "OpenList任务", Enabled: true, Path: "/openlist/movies", DriverName: "OpenList-A"},
				{Name: "WebDAV前缀任务", Enabled: true, Path: "/dav/movies", DriverName: "storage:alist-1"},
				{Name: "已禁用WebDAV插件", Enabled: true, Path: "/dav/old", DriverName: "WebDAV-Disabled"},
				{Name: "空路径任务", Enabled: true, Path: "   ", DriverName: "115主号"},
			},
		},
	}

	scopes := ResolveStrmShareScopes(cfg)
	if len(scopes) != 2 {
		t.Fatalf("expected 2 115 STRM scopes (enabled + disabled), got %d: %+v", len(scopes), scopes)
	}
	if scopes[0].Path != "/video/电影" || scopes[0].DriverName != "115主号" || !scopes[0].TaskEnabled {
		t.Fatalf("unexpected scope[0]: %+v", scopes[0])
	}
	if scopes[1].Path != "/video/剧集" || scopes[1].DriverName != "115副号" || scopes[1].TaskEnabled {
		t.Fatalf("unexpected scope[1]: %+v", scopes[1])
	}

	collapsed := collapseNestedPaths([]string{"/video/电影/4K", "/video/电影", "/video/剧集", "/video/电影/"})
	if len(collapsed) != 2 || collapsed[0] != "/video/剧集" || collapsed[1] != "/video/电影" {
		t.Fatalf("unexpected collapsed paths: %+v", collapsed)
	}
}

func TestLiveStrmScopeScanMultiAccountAndDisabledTasks(t *testing.T) {
	gw := newFakeHexPoolGateway(t)
	gwURL := gw.URL()

	cli := NewGatewayClient(gwURL, "", nil)
	applyResp, err := cli.ApplyNode(context.Background(), hexpoolproto.ApplyNodeRequest{NodeName: "NAS-A"})
	if err != nil {
		t.Fatalf("ApplyNode: %v", err)
	}
	approveReq, _ := http.NewRequest(http.MethodPost, gwURL+"/hexpool/admin/api/nodes/"+applyResp.NodeID+"/approve", nil)
	approveReq.Header.Set("X-Admin-Token", "adm")
	approveResp, err := http.DefaultClient.Do(approveReq)
	if err != nil || approveResp.StatusCode != http.StatusOK {
		t.Fatalf("approve node failed: err=%v resp=%v", err, approveResp)
	}
	approveResp.Body.Close()

	statusResp, err := cli.CheckApplyStatus(context.Background(), hexpoolproto.ApplyStatusRequest{
		NodeID:      applyResp.NodeID,
		ApplySecret: applyResp.ApplySecret,
	})
	if err != nil || statusResp.NodeToken == "" {
		t.Fatalf("CheckApplyStatus failed: %v %+v", err, statusResp)
	}

	store := openTestHexgateStore(t)

	sha1Bytes := sha1.Sum([]byte("video-content-1"))
	sha1Hex := strings.ToUpper(hex.EncodeToString(sha1Bytes[:]))
	sha2Bytes := sha1.Sum([]byte("video-content-2"))
	sha2Hex := strings.ToUpper(hex.EncodeToString(sha2Bytes[:]))

	drvMain := newFakeRapidDriver("")
	drvMain.dirs["/video/每日更新"] = &vfs.File{ID: "cid_root", Name: "每日更新", IsDirFlag: 1}
	drvMain.children["cid_root"] = []vfs.File{
		{ID: "cid_sub", Name: "好剧", IsDirFlag: 1},
		{ID: "f_nfo", Name: "readme.txt", Size: 100, PickCode: "pc_txt", Sha1: sha1Hex},
	}
	drvMain.children["cid_sub"] = []vfs.File{
		{ID: "f_ep1", Name: "好剧.S01E01.2026.2160p.WEB-DL.HEVC.mkv", Size: 4096, PickCode: "pc_ep1", Sha1: sha1Hex},
	}

	drvBackup := newFakeRapidDriver("")
	drvBackup.dirs["/backup/归档电影"] = &vfs.File{ID: "cid_bak", Name: "归档电影", IsDirFlag: 1}
	drvBackup.children["cid_bak"] = []vfs.File{
		{ID: "f_mov", Name: "孤单电影.2025.1080p.mkv", Size: 2048, PickCode: "pc_single", Sha1: sha2Hex},
	}

	cfg := &gcfg.Config{
		Plugins: gcfg.PluginsConfig{
			Instances: []gcfg.PluginInstance{
				{ID: "dav-1", Name: "WebDAV盘", Type: "webdav", Enabled: true},
			},
		},
		Strm: gcfg.StrmConfig{
			Tasks: []gcfg.StrmTask{
				{Name: "每日更新", Enabled: true, Path: "video/每日更新", DriverName: "115主号"},
				// Nested child path under same driver should be collapsed and not double-scanned.
				{Name: "嵌套子目录", Enabled: true, Path: "/video/每日更新/好剧", DriverName: "115主号"},
				// Disabled 115 STRM task must STILL be included in sharing scope.
				{Name: "已暂停归档", Enabled: false, Path: "/backup/归档电影", DriverName: "115副号"},
				// Non-115 STRM task must be skipped.
				{Name: "WebDAV影视", Enabled: true, Path: "/dav/video", DriverName: "WebDAV盘"},
			},
		},
		HexPool: gcfg.HexPoolConfig{
			Enabled:       true,
			PoolURL:       gwURL,
			NodeID:        applyResp.NodeID,
			NodeToken:     statusResp.NodeToken,
			PublishMode:   "manual", // legacy user setting must be ignored
			PublishDirs:   []string{"/should/be/ignored"},
			AssistEnabled: true,
		},
	}

	mgr := NewManager(ManagerOptions{
		Store:        store,
		ConfigLoader: func() *gcfg.Config { return cfg },
		DriverProvider: func(name string) (RapidDriver, string, error) {
			switch name {
			case "115副号":
				return drvBackup, "115副号", nil
			default:
				return drvMain, "115主号", nil
			}
		},
	})

	sum, err := mgr.SyncPublished(context.Background())
	if err != nil {
		t.Fatalf("SyncPublished STRM scope: %v", err)
	}
	if sum.Scanned != 2 || sum.LocalEnabled != 2 || sum.Upserted != 2 {
		t.Fatalf("expected 2 videos scanned & upserted across both 115 accounts, got %+v", sum)
	}
	if !drvMain.bgPrioritySeen || !drvBackup.bgPrioritySeen {
		t.Fatalf("expected scans to run with BackgroundPriority")
	}
	if drvMain.getByPathFreshCalls != 1 {
		t.Fatalf("expected nested STRM path collapsed to 1 root lookup, got %d", drvMain.getByPathFreshCalls)
	}

	st := mgr.Status()
	if len(st.ShareScopes) != 3 {
		t.Fatalf("expected 3 115 STRM share scopes reported in status, got %+v", st.ShareScopes)
	}
	if st.AutoSyncIntervalMin != 360 {
		t.Fatalf("expected default auto_sync_interval_min=360, got %d", st.AutoSyncIntervalMin)
	}

	gwCli := NewGatewayClient(gwURL, statusResp.NodeToken, nil)
	resList, err := gwCli.BrowseResources(context.Background(), BrowseQuery{Page: 1, PageSize: 20})
	if err != nil || resList.Total != 2 {
		t.Fatalf("gateway BrowseResources: err=%v total=%d", err, resList.Total)
	}
}

func TestStrmSyncReconcilePrunesLegacyManualAndRemovedDrivers(t *testing.T) {
	gw := newFakeHexPoolGateway(t)
	gwURL := gw.URL()

	cli := NewGatewayClient(gwURL, "", nil)
	applyResp, err := cli.ApplyNode(context.Background(), hexpoolproto.ApplyNodeRequest{NodeName: "NAS-Reconcile"})
	if err != nil {
		t.Fatalf("ApplyNode: %v", err)
	}
	approveReq, _ := http.NewRequest(http.MethodPost, gwURL+"/hexpool/admin/api/nodes/"+applyResp.NodeID+"/approve", nil)
	approveReq.Header.Set("X-Admin-Token", "adm")
	approveResp, err := http.DefaultClient.Do(approveReq)
	if err != nil || approveResp.StatusCode != http.StatusOK {
		t.Fatalf("approve failed: %v", err)
	}
	approveResp.Body.Close()

	statusResp, err := cli.CheckApplyStatus(context.Background(), hexpoolproto.ApplyStatusRequest{
		NodeID:      applyResp.NodeID,
		ApplySecret: applyResp.ApplySecret,
	})
	if err != nil || statusResp.NodeToken == "" {
		t.Fatalf("CheckApplyStatus failed: %v %+v", err, statusResp)
	}

	store := openTestHexgateStore(t)

	h1 := sha1.Sum([]byte("file-keep-moved"))
	shaKeep := strings.ToUpper(hex.EncodeToString(h1[:]))
	h2 := sha1.Sum([]byte("file-will-delete"))
	shaDelete := strings.ToUpper(hex.EncodeToString(h2[:]))
	h3 := sha1.Sum([]byte("file-legacy-manual"))
	shaLegacyManual := strings.ToUpper(hex.EncodeToString(h3[:]))
	h4 := sha1.Sum([]byte("file-removed-account"))
	shaRemovedAcc := strings.ToUpper(hex.EncodeToString(h4[:]))

	// Pre-seed legacy manual share and a share from another 115 account that no longer has STRM tasks.
	now := time.Now().UTC()
	_ = store.HexPool.UpsertPublished(store.DB, &database.HexPoolPublishedFile{
		DriverName:    "Qoo 微信小程序",
		SHA1:          shaLegacyManual,
		FileSize:      3000,
		FileName:      "LegacyManual.2025.1080p.mkv",
		FilePath:      "/video/手动单选/LegacyManual.2025.1080p.mkv",
		PickCode:      "pc_manual",
		PublishOrigin: "manual",
		PublishedAt:   now,
		Enabled:       true,
	})
	_ = store.HexPool.UpsertPublished(store.DB, &database.HexPoolPublishedFile{
		DriverName:    "旧115账号",
		SHA1:          shaRemovedAcc,
		FileSize:      6000,
		FileName:      "RemovedAccount.2025.1080p.mkv",
		FilePath:      "/old/RemovedAccount.2025.1080p.mkv",
		PickCode:      "pc_old_acc",
		PublishOrigin: "strm",
		PublishedAt:   now,
		Enabled:       true,
	})

	drv := newFakeRapidDriver("")
	drv.dirs["/video/共享"] = &vfs.File{ID: "cid_share", Name: "共享", IsDirFlag: 1}
	drv.children["cid_share"] = []vfs.File{
		{ID: "f_keep", Name: "OldName.2024.1080p.mkv", Size: 4000, PickCode: "pc_keep", Sha1: shaKeep},
		{ID: "f_del", Name: "ToDelete.2024.1080p.mkv", Size: 5000, PickCode: "pc_del", Sha1: shaDelete},
	}

	cfg := &gcfg.Config{
		Strm: gcfg.StrmConfig{
			Tasks: []gcfg.StrmTask{
				{Name: "主库 STRM", Enabled: true, Path: "/video/共享", DriverName: "Qoo 微信小程序"},
			},
		},
		HexPool: gcfg.HexPoolConfig{
			Enabled:             true,
			PoolURL:             gwURL,
			NodeID:              applyResp.NodeID,
			NodeToken:           statusResp.NodeToken,
			AutoSyncIntervalMin: 360,
			AssistEnabled:       true,
		},
	}

	mgr := NewManager(ManagerOptions{
		Store:        store,
		ConfigLoader: func() *gcfg.Config { return cfg },
		DriverProvider: func(name string) (RapidDriver, string, error) {
			return drv, "Qoo 微信小程序", nil
		},
	})

	// 1. Initial sync publishes 2 STRM files AND prunes both legacy manual row & removed-account row!
	sum1, err := mgr.SyncPublished(context.Background())
	if err != nil {
		t.Fatalf("initial SyncPublished: %v", err)
	}
	if sum1.Scanned != 2 || sum1.Pruned != 2 || sum1.LocalEnabled != 2 || sum1.Upserted != 2 {
		t.Fatalf("unexpected sum1: %+v", sum1)
	}
	if ok, _ := store.HexPool.HasEnabledSHA1(store.DB, shaLegacyManual); ok {
		t.Fatalf("expected legacy manual share outside STRM scope to be pruned")
	}
	if ok, _ := store.HexPool.HasEnabledSHA1(store.DB, shaRemovedAcc); ok {
		t.Fatalf("expected removed 115 account share to be pruned")
	}

	// 2. Simulate: f_keep moved into subfolder & renamed; f_del deleted from 115!
	drv.children["cid_share"] = []vfs.File{
		{ID: "cid_moved", Name: "子目录", IsDirFlag: 1},
	}
	drv.children["cid_moved"] = []vfs.File{
		{ID: "f_keep", Name: "NewName.2024.2160p.mkv", Size: 4000, PickCode: "pc_keep", Sha1: shaKeep},
	}

	sum2, err := mgr.SyncPublished(context.Background())
	if err != nil {
		t.Fatalf("reconcile SyncPublished: %v", err)
	}
	if sum2.Scanned != 1 || sum2.Pruned != 1 || sum2.RemovedFromGateway != 1 || sum2.LocalEnabled != 1 {
		t.Fatalf("unexpected reconcile sum2: %+v", sum2)
	}

	movedRec, err := store.HexPool.FindEnabledBySHA1(store.DB, shaKeep)
	if err != nil || movedRec.FileName != "NewName.2024.2160p.mkv" || movedRec.FilePath != "/video/共享/子目录/NewName.2024.2160p.mkv" {
		t.Fatalf("expected moved file metadata refreshed, got %+v err=%v", movedRec, err)
	}

	// 3. Removing all STRM tasks clears remaining shared files locally and on gateway.
	cfg.Strm.Tasks = nil
	sum3, err := mgr.SyncPublished(context.Background())
	if err != nil {
		t.Fatalf("empty STRM tasks SyncPublished: %v", err)
	}
	if sum3.Pruned != 1 || sum3.RemovedFromGateway != 1 || sum3.LocalEnabled != 0 {
		t.Fatalf("expected remaining shared file pruned when STRM tasks removed, got %+v", sum3)
	}

	gwCli := NewGatewayClient(gwURL, statusResp.NodeToken, nil)
	resList, err := gwCli.BrowseResources(context.Background(), BrowseQuery{Page: 1, PageSize: 20})
	if err != nil || resList.Total != 0 {
		t.Fatalf("expected 0 resources remaining on gateway, got err=%v total=%d", err, resList.Total)
	}
}

type flatCapableFakeDriver struct {
	*fakeRapidDriver
	flatFiles     []vfs.File
	flatTruncated bool
	flatErr       error
	flatCalls     int
	listCalls     int
	flatBgSeen    bool
	flatExtsSeen  []string
}

func (f *flatCapableFakeDriver) ListFiles(ctx context.Context, cid string) ([]vfs.File, error) {
	f.listCalls++
	return f.fakeRapidDriver.ListFiles(ctx, cid)
}

func (f *flatCapableFakeDriver) ListFlatFilesWithPaths(ctx context.Context, dirID, rootPath string, maxFiles int, extensions []string) ([]vfs.File, bool, error) {
	f.flatCalls++
	if vfs.IsBackgroundPriority(ctx) {
		f.flatBgSeen = true
	}
	f.flatExtsSeen = append([]string(nil), extensions...)
	if f.flatErr != nil {
		return nil, false, f.flatErr
	}
	return f.flatFiles, f.flatTruncated, nil
}

func TestFlatDirScanFastPathAndBFSHallback(t *testing.T) {
	store := openTestHexgateStore(t)

	h1 := sha1.Sum([]byte("flat-ep1"))
	sha1Hex := strings.ToUpper(hex.EncodeToString(h1[:]))
	h2 := sha1.Sum([]byte("bfs-fallback-ep2"))
	sha2Hex := strings.ToUpper(hex.EncodeToString(h2[:]))

	baseDrv := newFakeRapidDriver("")
	baseDrv.dirs["/video/剧集"] = &vfs.File{ID: "cid_tv", Name: "剧集", IsDirFlag: 1}
	baseDrv.children["cid_tv"] = []vfs.File{
		{ID: "cid_sub", Name: "大明王朝 (2007)", IsDirFlag: 1},
	}
	baseDrv.children["cid_sub"] = []vfs.File{
		{ID: "f_bfs", Name: "大明王朝.S01E02.1080p.mkv", Size: 8192, PickCode: "pc_bfs", Sha1: sha2Hex},
	}

	drv := &flatCapableFakeDriver{
		fakeRapidDriver: baseDrv,
		flatFiles: []vfs.File{
			{
				ID:       "f_flat",
				CID:      "cid_s1",
				Name:     "S01E01.2160p.WEB-DL.HEVC.mkv",
				Path:     "video/剧集/此刻的生活 (2026)/Season 01/S01E01.2160p.WEB-DL.HEVC.mkv",
				Size:     4096,
				PickCode: "pc_flat",
				Sha1:     sha1Hex,
			},
		},
	}

	cfg := &gcfg.Config{
		Strm: gcfg.StrmConfig{
			Tasks: []gcfg.StrmTask{
				{Name: "剧集 STRM", Enabled: true, Path: "/video/剧集", DriverName: "Qoo 微信小程序"},
			},
		},
		HexPool: gcfg.HexPoolConfig{
			Enabled: false,
		},
	}
	mgr := NewManager(ManagerOptions{
		Store:        store,
		ConfigLoader: func() *gcfg.Config { return cfg },
		DriverProvider: func(name string) (RapidDriver, string, error) {
			return drv, "Qoo 微信小程序", nil
		},
	})

	// 1. Flat scan fast path: 0 per-directory ListFiles calls, reconstructs TV title/year/season from folder path
	sum1, err := mgr.SyncPublished(context.Background())
	if err != nil {
		t.Fatalf("SyncPublished flat path: %v", err)
	}
	if sum1.Scanned != 1 || drv.flatCalls != 1 || drv.listCalls != 0 {
		t.Fatalf("expected 1 flat call and 0 ListFiles calls, got sum=%+v flat=%d list=%d", sum1, drv.flatCalls, drv.listCalls)
	}
	if !drv.flatBgSeen || len(drv.flatExtsSeen) == 0 {
		t.Fatalf("expected BackgroundPriority and video extensions passed to flat scanner")
	}
	rec, err := store.HexPool.FindEnabledBySHA1(store.DB, sha1Hex)
	if err != nil {
		t.Fatalf("FindEnabledBySHA1: %v", err)
	}
	if rec.MediaType != "tv" || rec.TMDBTitle != "此刻的生活" || rec.TMDBYear != 2026 || rec.Season != 1 || rec.Episode != 1 {
		t.Fatalf("unexpected inferred metadata from flat path: %+v", rec)
	}
	if rec.FilePath != "/video/剧集/此刻的生活 (2026)/Season 01/S01E01.2160p.WEB-DL.HEVC.mkv" {
		t.Fatalf("unexpected normalized FilePath: %q", rec.FilePath)
	}

	// 2. When flat scan returns an error, fail fast instead of falling back to per-directory BFS ListFiles.
	drv.flatErr = fmt.Errorf("downfolders temporarily unavailable")
	if _, err := mgr.SyncPublished(context.Background()); err == nil {
		t.Fatalf("expected SyncPublished to return flat scan error without BFS fallback")
	}
	if drv.listCalls != 0 {
		t.Fatalf("expected 0 BFS ListFiles calls when flat scan fails, got listCalls=%d", drv.listCalls)
	}
	if ok, err := store.HexPool.HasEnabledSHA1(store.DB, sha2Hex); err != nil || ok {
		t.Fatalf("expected BFS fallback video NOT to be published, ok=%v err=%v", ok, err)
	}
}
