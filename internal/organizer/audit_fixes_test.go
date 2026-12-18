package organizer

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestValidateLockedPlanTreeAllowsSeason2WithoutExplicitSeasonMarker(t *testing.T) {
	mediaExts := map[string]bool{".mkv": true, ".mp4": true}
	season2 := 2
	ctx := MediaContext{
		Version:      1,
		Mode:         MediaIdentityLocked,
		MediaType:    "tv",
		TMDBID:       1399,
		SeasonNumber: &season2,
	}

	// Unmarked episode filename (e.g. EP01.mkv) defaults Season=1, SeasonExplicit=false.
	// It must NOT be rejected when locked to Season 2, and applySeasonFallback must fill Season=2.
	root := buildTreeFromPaths("/待整理", []string{
		"/待整理/DemoShow/EP01.mkv",
		"/待整理/DemoShow/EP02.mkv",
	}, mediaExts)
	if err := validateLockedPlanTree(root, mediaExts, ctx); err != nil {
		t.Fatalf("expected unmarked EP files to pass Season 2 locked validation, got: %v", err)
	}
	videos := collectVideoNodes(root, mediaExts)
	if len(videos) != 2 {
		t.Fatalf("expected 2 videos, got %d", len(videos))
	}
	fb := applySeasonFallback(videos[0], ParseMediaName(videos[0].Name), ctx)
	if fb.Season != 2 {
		t.Fatalf("expected applySeasonFallback to populate Season=2, got %d", fb.Season)
	}

	// Explicit S01E01.mkv MUST still be rejected when locked to Season 2.
	conflictRoot := buildTreeFromPaths("/待整理", []string{
		"/待整理/DemoShow/DemoShow.S01E01.mkv",
	}, mediaExts)
	if err := validateLockedPlanTree(conflictRoot, mediaExts, ctx); err == nil {
		t.Fatalf("expected explicit S01E01 to be rejected when locked to Season 2")
	}
}

func TestPlanDirectTargetsAppliesSeasonHintForSeason2(t *testing.T) {
	season2 := 2
	plan, err := PlanDirectTargets(context.Background(), DirectTargetInput{
		Task: gcfg.OrganizerTask{
			TVDestPath: "/媒体库/剧集",
		},
		MediaType:  "tv",
		TMDBID:     95479,
		Title:      "咒术回战",
		Year:       2020,
		SeasonHint: &season2,
		Match: &TMDBMatch{
			ID:    95479,
			Type:  "tv",
			Title: "咒术回战",
			Year:  2020,
		},
		Files: []string{
			"/downloads/JJK/EP01.mkv",
			"/downloads/JJK/EP02.mkv",
		},
	})
	if err != nil {
		t.Fatalf("PlanDirectTargets failed: %v", err)
	}
	if len(plan.Files) != 2 {
		t.Fatalf("expected 2 planned files, got %d", len(plan.Files))
	}
	for _, f := range plan.Files {
		if f.Season != 2 {
			t.Fatalf("expected Season=2 for %s, got %d", f.SourcePath, f.Season)
		}
		if !strings.Contains(f.RemoteTargetPath, "Season 2") || !strings.Contains(f.RemoteFileName, "S02E") {
			t.Fatalf("expected Season 2 path and S02E filename, got target=%s name=%s", f.RemoteTargetPath, f.RemoteFileName)
		}
	}
}

func TestPlanLockedTVDirectoryIgnoresExtrasAndSamples(t *testing.T) {
	mediaExts := map[string]bool{".mkv": true, ".mp4": true}
	root := buildTreeFromPaths("/待整理", []string{
		"/待整理/MyShow/MyShow.S01E01.mkv",
		"/待整理/MyShow/MyShow.S01E02.mkv",
		"/待整理/MyShow/trailer.mp4",
		"/待整理/MyShow/NCOP01.mkv",
	}, mediaExts)
	dir := root.Children[0]
	videos := collectVideoNodes(dir, mediaExts)
	primary := filterPrimaryTVVideos(videos)
	if len(primary) != 2 {
		t.Fatalf("expected 2 primary TV videos after filtering extras, got %d", len(primary))
	}
	if !shouldPlanTVDirectoryResource(dir, primary, mediaExts) {
		t.Fatalf("expected locked TV directory with extras to pass shouldPlanTVDirectoryResource")
	}
}

func TestExcludeProtectedPipelineTopLevelsReleasesFailedJobSnapshots(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "snap.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&database.MediaPipelineJob{}, &database.ShareTransferSnapshot{}, &database.SystemLog{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store := &database.Store{
		DB:                db,
		MediaPipelineJobs: database.NewMediaPipelineJobStore(),
		ShareTransfers:    database.NewShareTransferSnapshotStore(),
		SystemLogs:        database.NewSystemLogStore(),
	}

	failedJob := &database.MediaPipelineJob{
		CorrelationID: "corr-failed",
		IdentityMode:  "locked",
		MediaType:     "movie",
		TMDBID:        550,
		Stage:         database.MediaPipelineStageOrganize,
		Status:        database.MediaPipelineStatusFailed,
	}
	if err := store.CreateMediaPipelineJob(failedJob); err != nil {
		t.Fatalf("create failed job: %v", err)
	}
	topJSON, _ := json.Marshal([]string{"Season 1"})
	snap := &database.ShareTransferSnapshot{
		TaskIndex:     0,
		SavePath:      "待整理",
		PipelineJobID: failedJob.ID,
		TopLevelJSON:  string(topJSON),
		Status:        "pending",
	}
	if err := store.CreateShareTransferSnapshot(snap); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}

	svc := NewService("", nil, store)
	mediaExts := map[string]bool{".mkv": true}
	root := buildTreeFromPaths("/待整理", []string{"/待整理/Season 1/S01E01.mkv"}, mediaExts)

	excluded := svc.excludeProtectedPipelineTopLevels(context.Background(), "待整理", 0, root)
	if excluded != 0 {
		t.Fatalf("failed pipeline job snapshot must NOT permanently block folder, excluded=%d", excluded)
	}
	reloaded, err := store.GetShareTransferSnapshot(snap.ID)
	if err != nil {
		t.Fatalf("reload snapshot: %v", err)
	}
	if reloaded.Status != "failed" {
		t.Fatalf("expected stale failed-job snapshot to be released to status=failed, got %q", reloaded.Status)
	}
}
