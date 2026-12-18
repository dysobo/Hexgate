package organizer

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestShouldSkipLocalEntryUsesSuccessfulRecordAndExistingTarget(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "source", "movie.mkv")
	dst := filepath.Join(root, "target", "movie.mkv")
	if err := os.MkdirAll(filepath.Dir(src), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("source"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("target"), 0644); err != nil {
		t.Fatal(err)
	}

	store := newLocalTaskTestStore(t)
	if err := store.CreateOrganizerRecord(&database.OrganizerRecord{
		TaskIndex:    1,
		Status:       "success",
		OriginalPath: filepath.Clean(src),
		TargetPath:   filepath.Clean(dst),
		Message:      "硬链接",
	}); err != nil {
		t.Fatal(err)
	}

	service := &Service{store: store}
	if !service.shouldSkipLocalEntry(1, localFileEntry{Path: src}) {
		t.Fatal("expected local entry to be skipped")
	}
}

func TestLoadLocalSkipIndexUsesLatestSuccessfulRecord(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "source", "episode.mkv")
	oldDst := filepath.Join(root, "target", "old.mkv")
	newDst := filepath.Join(root, "target", "new.mkv")
	if err := os.MkdirAll(filepath.Dir(src), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(newDst), 0755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{src, oldDst, newDst} {
		if err := os.WriteFile(path, []byte(path), 0644); err != nil {
			t.Fatal(err)
		}
	}

	store := newLocalTaskTestStore(t)
	for _, record := range []*database.OrganizerRecord{
		{TaskIndex: 1, Status: "success", OriginalPath: src, TargetPath: oldDst, Message: "硬链接"},
		{TaskIndex: 1, Status: "success", OriginalPath: src, TargetPath: newDst, Message: "硬链接"},
		{TaskIndex: 1, Status: "success", OriginalPath: filepath.Join(root, "dry-run.mkv"), TargetPath: newDst, Message: "dry-run"},
	} {
		if err := store.CreateOrganizerRecord(record); err != nil {
			t.Fatal(err)
		}
	}

	service := &Service{store: store}
	index, err := service.loadLocalSkipIndex(1)
	if err != nil {
		t.Fatal(err)
	}
	if !index.shouldSkip(localFileEntry{Path: src}) {
		t.Fatal("expected preloaded local entry to be skipped")
	}
	if len(index.targetDirs) != 1 {
		t.Fatalf("target directories loaded = %d, want 1", len(index.targetDirs))
	}
	if got := index.targetPath(src); got != newDst {
		t.Fatalf("target path = %q, want latest target %q", got, newDst)
	}
}

func TestCreateOrganizerRecordPreservesLocalAbsolutePaths(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "source.mkv")
	dst := filepath.Join(root, "target.mkv")
	store := newLocalTaskTestStore(t)
	service := &Service{store: store}

	id := service.createOrganizerRecord(0, gcfg.OrganizerTask{TaskType: "local"}, "movie", "source.mkv", src, ParsedName{}, nil, "target.mkv", dst, "success", "硬链接")
	record, err := store.GetOrganizerRecord(id)
	if err != nil {
		t.Fatal(err)
	}
	if record.OriginalPath != src || record.TargetPath != dst {
		t.Fatalf("paths were not preserved: original=%q target=%q", record.OriginalPath, record.TargetPath)
	}
}

func TestReorganizeRecordSupportsLocalTask(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "downloads", "The.Eternal.Love.S03E30.2021.2160p.WEB-DL.H265.AAC-HHWEB.mp4")
	if err := os.MkdirAll(filepath.Dir(src), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("video"), 0644); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(root, "config.yaml")
	cfg := &gcfg.Config{}
	cfg.Organizer.TMDBAPIKey = "api-key"
	cfg.Organizer.Language = "zh-CN"
	cfg.Organizer.Region = "CN"
	cfg.Organizer.Tasks = []gcfg.OrganizerTask{{
		Name:       "local",
		TaskType:   "local",
		LocalMode:  "copy",
		SourcePath: filepath.Join(root, "downloads"),
		TVDestPath: filepath.Join(root, "tv"),
		TVNamingFields: []string{"quality", "source", "video_codec", "audio_codec",
			"release_group"},
	}}
	cfg.TV = gcfg.CategoryPolicy{{Name: "国产剧", OriginCountry: "CN,TW,HK"}}
	if err := gcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	store := newLocalTaskTestStore(t)
	record := &database.OrganizerRecord{
		TaskIndex:    0,
		TaskName:     "local",
		MediaType:    "tv",
		Status:       "failed",
		OriginalName: filepath.Base(src),
		OriginalPath: src,
		CurrentPath:  src,
		Season:       3,
		Episode:      30,
		Message:      `tmdb no tv match for "双世宠妃3"`,
	}
	if err := store.CreateOrganizerRecord(record); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/3/tv/72922" {
			t.Fatalf("unexpected TMDB path: %s", req.URL.Path)
		}
		_, _ = io.WriteString(w, `{"id":72922,"name":"双世宠妃","first_air_date":"2017-07-10","genres":[],"origin_country":["CN"]}`)
	}))
	oldHosts := tmdbAPIHosts
	tmdbAPIHosts = []string{server.URL}
	defer func() {
		tmdbAPIHosts = oldHosts
		server.Close()
	}()

	service := &Service{configPath: cfgPath, store: store}
	got, err := service.ReorganizeRecord(context.Background(), record.ID, ManualReorganizeRequest{
		MediaType: "tv",
		TMDBID:    72922,
		Season:    3,
		Episode:   30,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(root, "tv", "国产剧", "双世宠妃 (2017)", "Season 3", "双世宠妃 - S03E30 - 2160p - WEB-DL - HEVC - AAC - HHWEB.mp4")
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("target file missing: %v", err)
	}
	if got.Status != "success" || got.TargetPath != wantPath || got.TMDBID != 72922 || !got.ManualOverride {
		t.Fatalf("unexpected record: %+v", got)
	}
}

func newLocalTaskTestStore(t *testing.T) *database.Store {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.OrganizerRecord{}); err != nil {
		t.Fatal(err)
	}
	return &database.Store{DB: db, OrganizerRecords: database.NewOrganizerRecordStore()}
}

func TestLocalOpHardlinkExistingSameFileSucceeds(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src.mkv")
	dst := filepath.Join(root, "dst.mkv")
	if err := os.WriteFile(src, []byte("video"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(src, dst); err != nil {
		t.Fatal(err)
	}

	if err := localOpHardlink(src, dst); err != nil {
		t.Fatal(err)
	}
}

func TestLocalOpHardlinkReplacesExistingTargetFile(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src.mkv")
	dst := filepath.Join(root, "dst.mkv")
	if err := os.WriteFile(src, []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := localOpHardlink(src, dst); err != nil {
		t.Fatal(err)
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	dstInfo, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(srcInfo, dstInfo) {
		t.Fatal("destination is not linked to source")
	}
}

func TestProcessLocalDirRecursesIntoCategoryDirectories(t *testing.T) {
	root := t.TempDir()
	categoryDir := filepath.Join(root, "电影")
	movieDir := filepath.Join(categoryDir, "Test Movie 2024")
	videoPath := filepath.Join(movieDir, "Test.Movie.2024.mkv")
	if err := os.MkdirAll(movieDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(videoPath, []byte("video"), 0644); err != nil {
		t.Fatal(err)
	}

	tmdb := newLocalTaskTestTMDB(t)
	task := gcfg.OrganizerTask{
		Name:          "local",
		MovieDestPath: filepath.Join(root, "movies"),
		LocalMode:     "copy",
	}
	stats := &localRunStats{}
	var moved []string

	(&Service{}).processLocalDir(context.Background(), tmdb, &task, map[string]bool{".mkv": true}, func(src, dst string) error {
		moved = append(moved, src+" -> "+dst)
		return nil
	}, localFileEntry{Name: "电影", Path: categoryDir, IsDir: true}, 0, stats, nil, nil)

	if len(moved) != 1 {
		t.Fatalf("got %d moves, want 1: %#v", len(moved), moved)
	}
	if !strings.HasPrefix(moved[0], videoPath+" -> "+task.MovieDestPath) {
		t.Fatalf("unexpected move: %s", moved[0])
	}
	if stats.success != 1 || stats.movieCount != 1 || stats.skipped != 0 || stats.failed != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestProcessLocalDirTreatsSeasonOnlyDirectoryAsTV(t *testing.T) {
	root := t.TempDir()
	showDir := filepath.Join(root, "Test Show")
	seasonDir := filepath.Join(showDir, "Season 01")
	videoPath := filepath.Join(seasonDir, "Test.Show.S01E01.mkv")
	if err := os.MkdirAll(seasonDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(videoPath, []byte("video"), 0644); err != nil {
		t.Fatal(err)
	}

	tmdb := newLocalTaskTestTMDB(t)
	task := gcfg.OrganizerTask{
		Name:       "local",
		TVDestPath: filepath.Join(root, "tv"),
		LocalMode:  "copy",
	}
	stats := &localRunStats{}
	var moved []string

	(&Service{}).processLocalDir(context.Background(), tmdb, &task, map[string]bool{".mkv": true}, func(src, dst string) error {
		moved = append(moved, src+" -> "+dst)
		return nil
	}, localFileEntry{Name: "Test Show", Path: showDir, IsDir: true}, 0, stats, nil, nil)

	if len(moved) != 1 {
		t.Fatalf("got %d moves, want 1: %#v", len(moved), moved)
	}
	wantDestination := filepath.Join(task.TVDestPath, "测试剧 (2024)", "Season 1", "测试剧 - S01E01.mkv")
	if moved[0] != videoPath+" -> "+wantDestination {
		t.Fatalf("unexpected move: %s", moved[0])
	}
	if stats.success != 1 || stats.tvCount != 1 || stats.skipped != 0 || stats.failed != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestIsLocalSeriesDirDoesNotTreatShowDirectoriesAsSeasonDirectories(t *testing.T) {
	subDirs := []localFileEntry{
		{Name: "仙逆.Renegade.Immortal.S01.2023.2160p.WEB-DL.H265.DDP2.0-ADWeb", IsDir: true},
		{Name: "The.Doll.S01.2026.1080p.NF.WEB-DL.H.264.DDP5.1.Atmos-HHWEB", IsDir: true},
		{Name: "生逢其时.In.My.Prime.S01.2026.2160p.WEB-DL.H265.DDP5.1-ADWeb", IsDir: true},
	}

	if isLocalSeriesDir(subDirs, nil) {
		t.Fatal("show directories containing season markers must not make their parent a TV season directory")
	}
}

func newLocalTaskTestTMDB(t *testing.T) *TMDBClient {
	t.Helper()
	client := NewTMDBClient("api-key", "zh-CN", "CN")
	client.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `{}`
		switch req.URL.Path {
		case "/3/search/movie":
			body = `{"results":[{"id":10,"title":"Test Movie","release_date":"2024-01-02","vote_average":8,"popularity":9}]}`
		case "/3/movie/10":
			body = `{"id":10,"title":"测试电影","original_language":"en","release_date":"2024-01-02","genres":[]}`
		case "/3/search/tv":
			body = `{"results":[{"id":20,"name":"Test Show","first_air_date":"2024-01-02","vote_average":8,"popularity":9}]}`
		case "/3/tv/20":
			body = `{"id":20,"name":"测试剧","original_language":"en","first_air_date":"2024-01-02","genres":[],"origin_country":["US"]}`
		default:
			t.Fatalf("unexpected path: %s", req.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})
	return client
}

func TestExtractSeasonNumberKeepsSpecialSeason(t *testing.T) {
	cases := map[string]int{
		"Season 0":    0,
		"Season 08":   8,
		"第0季":         0,
		"第2季":         2,
		"Saison 4":    4,
		"Unknown Dir": 1,
	}
	for name, want := range cases {
		if got := extractSeasonNumber(name); got != want {
			t.Errorf("extractSeasonNumber(%q) = %d, want %d", name, got, want)
		}
	}
}

func TestProcessLocalDirOrganizesSeasonZeroSpecials(t *testing.T) {
	root := t.TempDir()
	showDir := filepath.Join(root, "花儿与少年 (2014)")
	seasonDir := filepath.Join(showDir, "Season 0")
	videoPath := filepath.Join(seasonDir, "花儿与少年.S00E13.2014.2160P.WEB-DL.AAC2.H.265-Cxuan.mp4")
	if err := os.MkdirAll(seasonDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(videoPath, []byte("video"), 0644); err != nil {
		t.Fatal(err)
	}

	tmdb := newLocalTaskTestTMDB(t)
	task := gcfg.OrganizerTask{
		Name:       "local",
		TVDestPath: filepath.Join(root, "tv"),
		LocalMode:  "copy",
	}
	stats := &localRunStats{}
	var moved []string

	(&Service{}).processLocalDir(context.Background(), tmdb, &task, map[string]bool{".mp4": true}, func(src, dst string) error {
		moved = append(moved, src+" -> "+dst)
		return nil
	}, localFileEntry{Name: "花儿与少年 (2014)", Path: showDir, IsDir: true}, 0, stats, nil, nil)

	wantDestination := filepath.Join(task.TVDestPath, "测试剧 (2024)", "Season 0", "测试剧 - S00E13.mp4")
	if len(moved) != 1 || moved[0] != videoPath+" -> "+wantDestination {
		t.Fatalf("got %#v, want one move to %q", moved, wantDestination)
	}
	if stats.success != 1 || stats.tvCount != 1 || stats.skipped != 0 || stats.failed != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestProcessLocalDirDoesNotQueryContainerDirNameAsMediaTitle(t *testing.T) {
	root := t.TempDir()
	movieDir := filepath.Join(root, "movie")
	tvDir := filepath.Join(root, "tv")
	movieFile := filepath.Join(movieDir, "The Two Lives of Li Ermao 2019 1080p H264 AAC-AL.mkv")
	tvFile := filepath.Join(tvDir, "Signal.2016.S02E01.1080p.HMAX.WEB-DL.DDP2.0.H.264-CMCAV.mkv")
	for _, p := range []string{movieFile, tvFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("video"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	var movieQueries []string
	var tvQueries []string
	tmdb := NewTMDBClient("api-key", "zh-CN", "CN")
	tmdb.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query().Get("query")
		var body string
		switch req.URL.Path {
		case "/3/search/movie":
			movieQueries = append(movieQueries, q)
			if strings.EqualFold(q, "movie") {
				t.Fatalf("must not query generic container dir name %q as movie title", q)
			}
			body = `{"results":[{"id":101,"title":"李二毛的双重生活","original_title":"The Two Lives of Li Ermao","release_date":"2019-10-05","vote_average":8,"popularity":10}]}`
		case "/3/movie/101":
			body = `{"id":101,"title":"李二毛的双重生活","original_title":"The Two Lives of Li Ermao","original_language":"zh","release_date":"2019-10-05","genres":[]}`
		case "/3/search/tv":
			tvQueries = append(tvQueries, q)
			if strings.EqualFold(q, "tv") {
				t.Fatalf("must not query generic container dir name %q as tv title", q)
			}
			body = `{"results":[{"id":202,"name":"信号","original_name":"시그널","first_air_date":"2016-01-22","vote_average":9,"popularity":20}]}`
		case "/3/tv/202":
			body = `{"id":202,"name":"信号","original_name":"시그널","original_language":"ko","first_air_date":"2016-01-22","genres":[],"origin_country":["KR"]}`
		default:
			t.Fatalf("unexpected TMDB path: %s", req.URL.Path)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})

	task := gcfg.OrganizerTask{
		Name:          "local",
		MovieDestPath: filepath.Join(root, "dest", "movie"),
		TVDestPath:    filepath.Join(root, "dest", "tv"),
		LocalMode:     "copy",
	}
	stats := &localRunStats{}
	var moved []string
	op := func(src, dst string) error {
		moved = append(moved, src+" -> "+dst)
		return nil
	}

	svc := &Service{}
	svc.processLocalDir(context.Background(), tmdb, &task, map[string]bool{".mkv": true}, op, localFileEntry{Name: "movie", Path: movieDir, IsDir: true}, 0, stats, nil, nil)
	svc.processLocalDir(context.Background(), tmdb, &task, map[string]bool{".mkv": true}, op, localFileEntry{Name: "tv", Path: tvDir, IsDir: true}, 0, stats, nil, nil)

	if len(movieQueries) == 0 || !strings.Contains(movieQueries[0], "Li Ermao") {
		t.Fatalf("unexpected movie queries: %#v", movieQueries)
	}
	if len(tvQueries) == 0 || !strings.EqualFold(tvQueries[0], "Signal") {
		t.Fatalf("unexpected tv queries: %#v", tvQueries)
	}
	wantMovie := movieFile + " -> " + filepath.Join(task.MovieDestPath, "李二毛的双重生活 (2019)", "李二毛的双重生活 (2019).mkv")
	wantTV := tvFile + " -> " + filepath.Join(task.TVDestPath, "信号 (2016)", "Season 2", "信号 - S02E01.mkv")
	if len(moved) != 2 || moved[0] != wantMovie || moved[1] != wantTV {
		t.Fatalf("moved = %#v\nwant: [%q, %q]", moved, wantMovie, wantTV)
	}
	if stats.success != 2 || stats.movieCount != 1 || stats.tvCount != 1 || stats.failed != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestReadLocalDirSkipsHiddenAndSystemEntries(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{".hexgate-staging", "@eaDir", "#recycle", "NormalShow"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{".DS_Store", ".abc123.parts", "Thumbs.db", "Movie.2024.mkv"} {
		if err := os.WriteFile(filepath.Join(root, file), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	entries, err := readLocalDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name != "Movie.2024.mkv" || entries[1].Name != "NormalShow" {
		t.Fatalf("entries = %#v, want only [Movie.2024.mkv, NormalShow]", entries)
	}
}

func TestProcessLocalStandaloneVideoRoutesEpisodesToTVDest(t *testing.T) {
	root := t.TempDir()
	epPath := filepath.Join(root, "Test.Show.S03E13.1080p.WEB-DL.mkv")
	if err := os.WriteFile(epPath, []byte("video"), 0644); err != nil {
		t.Fatal(err)
	}

	tmdb := newLocalTaskTestTMDB(t)
	task := gcfg.OrganizerTask{
		Name:          "local",
		MovieDestPath: filepath.Join(root, "dest", "movie"),
		TVDestPath:    filepath.Join(root, "dest", "tv"),
		LocalMode:     "copy",
	}
	stats := &localRunStats{}
	var moved []string

	(&Service{}).processLocalStandaloneVideo(context.Background(), tmdb, &task, func(src, dst string) error {
		moved = append(moved, src+" -> "+dst)
		return nil
	}, localFileEntry{Name: filepath.Base(epPath), Path: epPath, Size: 5}, 0, stats, nil, nil)

	want := epPath + " -> " + filepath.Join(task.TVDestPath, "测试剧 (2024)", "Season 3", "测试剧 - S03E13.mkv")
	if len(moved) != 1 || moved[0] != want {
		t.Fatalf("moved = %#v, want [%q]", moved, want)
	}
	if stats.tvCount != 1 || stats.movieCount != 0 || stats.success != 1 || stats.failed != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestLocalTaskForwardsLockedMediaHintToResolveMatch(t *testing.T) {
	root := t.TempDir()
	epPath := filepath.Join(root, "Completely.Wrong.Name.S01E02.1080p.WEB-DL.mkv")
	if err := os.WriteFile(epPath, []byte("video"), 0644); err != nil {
		t.Fatal(err)
	}

	tmdb := newLocalTaskTestTMDB(t)
	task := gcfg.OrganizerTask{
		Name:          "local-locked",
		MovieDestPath: filepath.Join(root, "dest", "movie"),
		TVDestPath:    filepath.Join(root, "dest", "tv"),
		LocalMode:     "copy",
	}
	stats := &localRunStats{}
	var moved []string

	lockedCtx := withLocalMediaHint(context.Background(), &MediaHint{
		Context: MediaContext{
			Mode:           MediaIdentityLocked,
			Origin:         MediaOriginSubscription,
			MediaType:      "tv",
			TMDBID:         20,
			CanonicalTitle: "订阅剧名",
			Year:           2020,
		},
	})
	(&Service{}).processLocalStandaloneVideo(lockedCtx, tmdb, &task, func(src, dst string) error {
		moved = append(moved, dst)
		return nil
	}, localFileEntry{Name: filepath.Base(epPath), Path: epPath, Size: 5}, 0, stats, nil, nil)

	want := filepath.Join(task.TVDestPath, "订阅剧名 (2020)", "Season 1", "订阅剧名 - S01E02.mkv")
	if len(moved) != 1 || moved[0] != want {
		t.Fatalf("locked local task moved = %#v, want [%q]", moved, want)
	}
}
