package strm

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

func TestGenerateForEntriesCrossStoragePrefixRemapAndIncrementalFlag(t *testing.T) {
	outDir := t.TempDir()
	cfg := GenConfig{
		RedirectHost: "http://127.0.0.1:2083",
		MediaExtMap:  map[string]bool{".mkv": true},
	}
	task := TaskConfig{
		Name:        "OpenList-TV",
		Path:        "/115/媒体库/剧集",
		Mode:        "overwrite",
		StrmFormat:  "path",
		StorageName: "openlist-main",
		StorageType: "openlist",
	}
	// Organizer ran on 115 and produced "媒体库/剧集/某剧/Season 1/S01E01.mkv" without the "/115" mount prefix.
	entries := []MediaEntry{
		{Path: "媒体库/剧集/某剧/Season 1/S01E01.mkv"},
	}
	stats, err := GenerateForEntries(context.Background(), nil, task.Path, outDir, entries, task, cfg, func(string, ...interface{}) {})
	if err != nil {
		t.Fatalf("GenerateForEntries failed: %v", err)
	}
	if !stats.Incremental {
		t.Fatalf("expected stats.Incremental=true for GenerateForEntries")
	}
	if stats.Created != 1 || stats.MediaTotal != 1 {
		t.Fatalf("expected 1 created STRM after cross-storage prefix remap, got created=%d total=%d", stats.Created, stats.MediaTotal)
	}
	if len(stats.Written) != 1 {
		t.Fatalf("expected 1 written record, got %d", len(stats.Written))
	}
	strmFile := filepath.Join(outDir, filepath.FromSlash(stats.Written[0].StrmRelPath))
	if _, err := os.Stat(strmFile); err != nil {
		t.Fatalf("expected generated strm file at %s: %v", strmFile, err)
	}
}

func TestIncrementalTrackerSiblingTasksDoNotSwallowEachOthersEvents(t *testing.T) {
	tracker := NewIncrementalTracker(DefaultFullSyncFallbackInterval)
	persist := newFakeLifePersistence()
	tracker.SetPersistence(persist)

	movieOut := t.TempDir()
	tvOut := t.TempDir()

	tracker.RecordFullSyncBaselineWithGeneration("main-115", "/Movies", movieOut, "100", 1, &GenerateStats{
		RootCID: "cid_movies",
		DirMap:  map[string]string{"cid_movies": "Movies"},
		FileMap: map[string]string{},
	})
	tracker.RecordFullSyncBaselineWithGeneration("main-115", "/TV", tvOut, "100", 1, &GenerateStats{
		RootCID: "cid_tv",
		DirMap:  map[string]string{"cid_tv": "TV"},
		FileMap: map[string]string{},
	})

	// Shared 115 life event batch contains 1 movie event and 1 TV event.
	drv := &fakeIncrementalStrmDriver{
		nextPage: &vfs.ChangePage{
			Cursor: "200",
			Changes: []vfs.Change{
				{EventID: 201, Kind: vfs.ChangeAdded, RemoteID: "f_m1", ParentID: "cid_movies", Name: "Inception.mkv", PickCode: "pc_m1"},
				{EventID: 202, Kind: vfs.ChangeAdded, RemoteID: "f_t1", ParentID: "cid_tv", Name: "Show.S01E01.mkv", PickCode: "pc_t1"},
			},
		},
	}
	cfg := GenConfig{
		RedirectHost: "http://127.0.0.1:2083",
		MediaExtMap:  map[string]bool{".mkv": true},
	}

	movieStats, handledM, err := tracker.TryIncrementalSyncWithGeneration(
		context.Background(), drv, "main-115", "/Movies", movieOut, true, 1,
		TaskConfig{Name: "Movies", Path: "/Movies", Mode: "skip", StrmFormat: "pickcode"}, cfg, nil,
	)
	if err != nil || !handledM || movieStats.Created != 1 {
		t.Fatalf("expected movie task created=1, got handled=%v stats=%+v err=%v", handledM, movieStats, err)
	}
	// Event 202 belongs to /TV, so movie task must NOT mark 202 as processed.
	if persist.seen["main-115:202"] {
		t.Fatalf("movie task must not swallow sibling TV event 202")
	}

	tvStats, handledT, err := tracker.TryIncrementalSyncWithGeneration(
		context.Background(), drv, "main-115", "/TV", tvOut, true, 1,
		TaskConfig{Name: "TV", Path: "/TV", Mode: "skip", StrmFormat: "pickcode"}, cfg, nil,
	)
	if err != nil || !handledT || tvStats.Created != 1 {
		t.Fatalf("expected TV task created=1 (not starved by movie task), got handled=%v stats=%+v err=%v", handledT, tvStats, err)
	}
}
