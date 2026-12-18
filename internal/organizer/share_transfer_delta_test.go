package organizer

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/database"
)

func TestExtractShareTransferFilesUsesTopLevelNames(t *testing.T) {
	mediaExts := map[string]bool{".mkv": true, ".mp4": true}
	root := buildTreeFromPaths("video/待整理", []string{
		"ShareA/S01E01.mkv",
		"ShareA/Sub/S01E02.mp4",
		"ShareA/readme.txt",
		"Other/S01E03.mkv",
	}, mediaExts)

	got := extractShareTransferFiles(root, []string{"ShareA"}, mediaExts)
	want := []string{
		"video/待整理/ShareA/S01E01.mkv",
		"video/待整理/ShareA/Sub/S01E02.mp4",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i].Path != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if got[0].Name != "S01E01.mkv" || got[1].Name != "S01E02.mp4" {
		t.Fatalf("unexpected original names: %v", got)
	}
}

func TestPruneTreePathsRemovesSkippedFilesAndEmptyDirs(t *testing.T) {
	mediaExts := map[string]bool{".mkv": true}
	root := buildTreeFromPaths("video/待整理", []string{
		"ShareA/S01E01.mkv",
		"ShareA/S01E02.mkv",
	}, mediaExts)

	skipped := pruneTreePaths(root, map[string]bool{
		"video/待整理/ShareA/S01E01.mkv": true,
	})
	if skipped != 1 {
		t.Fatalf("skipped=%d, want 1", skipped)
	}
	files := extractShareTransferFiles(root, []string{"ShareA"}, mediaExts)
	if len(files) != 1 || files[0].Path != "video/待整理/ShareA/S01E02.mkv" {
		t.Fatalf("remaining files=%v", files)
	}
}

func TestRetainShareTransferTopLevelRemovesOtherSnapshots(t *testing.T) {
	mediaExts := map[string]bool{".mkv": true}
	root := buildTreeFromPaths("video/待整理", []string{
		"ShareA/S01E01.mkv",
		"ShareB/S01E01.mkv",
	}, mediaExts)

	if kept := retainShareTransferTopLevel(root, []string{"ShareA"}); kept != 1 {
		t.Fatalf("kept=%d, want 1", kept)
	}
	files := extractShareTransferFiles(root, []string{"ShareA", "ShareB"}, mediaExts)
	if len(files) != 1 || files[0].Path != "video/待整理/ShareA/S01E01.mkv" {
		t.Fatalf("remaining files=%v", files)
	}
}

func TestLockedSnapshotValidationIgnoresOtherTopLevelResources(t *testing.T) {
	mediaExts := map[string]bool{".mkv": true}
	root := buildTreeFromPaths("video/待整理", []string{
		"Subscribed/Expected.Show.S01E01.mkv",
		"Unrelated/Upon.Entry.2023.mkv",
	}, mediaExts)
	if kept := retainShareTransferTopLevel(root, []string{"Subscribed"}); kept != 1 {
		t.Fatalf("kept=%d, want 1", kept)
	}
	if err := validateLockedPlanTree(root, mediaExts, MediaContext{
		Mode:           MediaIdentityLocked,
		Origin:         MediaOriginSubscription,
		MediaType:      "tv",
		TMDBID:         20,
		CanonicalTitle: "订阅剧名",
	}); err != nil {
		t.Fatalf("isolated locked snapshot was rejected because of another resource: %v", err)
	}
}

func TestExcludeProtectedPipelineTopLevelsPreventsUnhintedStealing(t *testing.T) {
	store := newLocalTaskTestStore(t)
	if err := store.DB.AutoMigrate(&database.MediaPipelineJob{}, &database.ShareTransferSnapshot{}, &database.SystemLog{}); err != nil {
		t.Fatal(err)
	}
	store.MediaPipelineJobs = database.NewMediaPipelineJobStore()
	store.ShareTransfers = database.NewShareTransferSnapshotStore()

	pendingJob := database.MediaPipelineJob{
		CorrelationID: "pending-job",
		IdentityMode:  "locked",
		MediaType:     "tv",
		TMDBID:        20,
		Stage:         database.MediaPipelineStageOrganize,
		Status:        database.MediaPipelineStatusPending,
	}
	reviewJob := database.MediaPipelineJob{
		CorrelationID: "review-job",
		IdentityMode:  "locked",
		MediaType:     "tv",
		TMDBID:        21,
		Stage:         database.MediaPipelineStageOrganize,
		Status:        database.MediaPipelineStatusNeedsReview,
	}
	doneJob := database.MediaPipelineJob{
		CorrelationID: "done-job",
		IdentityMode:  "locked",
		MediaType:     "tv",
		TMDBID:        22,
		Stage:         database.MediaPipelineStageCompleted,
		Status:        database.MediaPipelineStatusSucceeded,
	}
	for _, j := range []*database.MediaPipelineJob{&pendingJob, &reviewJob, &doneJob} {
		if err := store.CreateMediaPipelineJob(j); err != nil {
			t.Fatal(err)
		}
	}
	mustJSON := func(v []string) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	snaps := []database.ShareTransferSnapshot{
		{PipelineJobID: pendingJob.ID, ShareCode: "s1", SavePath: "video/待整理", TaskIndex: 1, Status: "pending", TopLevelJSON: mustJSON([]string{"LockedPendingShow"})},
		{PipelineJobID: reviewJob.ID, ShareCode: "s2", SavePath: "video/待整理", TaskIndex: 1, Status: "processing", TopLevelJSON: mustJSON([]string{"LockedReviewShow"})},
		{PipelineJobID: doneJob.ID, ShareCode: "s3", SavePath: "video/待整理", TaskIndex: 1, Status: "pending", TopLevelJSON: mustJSON([]string{"SucceededLeftover"})},
	}
	for i := range snaps {
		if err := store.CreateShareTransferSnapshot(&snaps[i]); err != nil {
			t.Fatal(err)
		}
	}

	mediaExts := map[string]bool{".mkv": true}
	root := buildTreeFromPaths("video/待整理", []string{
		"LockedPendingShow/S01E01.mkv",
		"LockedReviewShow/S01E01.mkv",
		"SucceededLeftover/S01E01.mkv",
		"ManualUpload/Movie.2024.mkv",
	}, mediaExts)

	svc := &Service{store: store}
	excluded := svc.excludeProtectedPipelineTopLevels(context.Background(), "video/待整理", 1, root)
	if excluded != 2 {
		t.Fatalf("excluded = %d, want 2", excluded)
	}
	if len(root.Children) != 2 {
		t.Fatalf("remaining children = %d, want 2", len(root.Children))
	}
	names := map[string]bool{}
	for _, c := range root.Children {
		names[c.Name] = true
	}
	if names["LockedPendingShow"] || names["LockedReviewShow"] {
		t.Fatalf("protected locked pipeline entries were not excluded: %v", names)
	}
	if !names["ManualUpload"] || !names["SucceededLeftover"] {
		t.Fatalf("expected unprotected entries to remain, got %v", names)
	}
}

func TestValidateLockedPlanTreeIgnoresMovieSamplesAndTVExtras(t *testing.T) {
	mediaExts := map[string]bool{".mkv": true, ".mp4": true}

	movieWithSample := buildTreeFromPaths("video/待整理", []string{
		"Dune.Part.Two.2024/Dune.Part.Two.2024.2160p.mkv",
		"Dune.Part.Two.2024/Dune.Part.Two.2024.sample.mkv",
		"Dune.Part.Two.2024/Official.Trailer.mp4",
	}, mediaExts)
	if err := validateLockedPlanTree(movieWithSample, mediaExts, MediaContext{
		Mode:      MediaIdentityLocked,
		MediaType: "movie",
		TMDBID:    693134,
	}); err != nil {
		t.Fatalf("movie with sample/trailer should pass locked validation: %v", err)
	}

	twoMainMovies := buildTreeFromPaths("video/待整理", []string{
		"Pack/MovieA.2024.mkv",
		"Pack/MovieB.2024.mkv",
	}, mediaExts)
	if err := validateLockedPlanTree(twoMainMovies, mediaExts, MediaContext{
		Mode:      MediaIdentityLocked,
		MediaType: "movie",
		TMDBID:    693134,
	}); err == nil {
		t.Fatal("movie snapshot with two main videos must still be rejected")
	}

	tvWithExtras := buildTreeFromPaths("video/待整理", []string{
		"Show/Show.S01E01.1080p.mkv",
		"Show/Show.NCOP01.mkv",
		"Show/Trailer.mp4",
	}, mediaExts)
	if err := validateLockedPlanTree(tvWithExtras, mediaExts, MediaContext{
		Mode:      MediaIdentityLocked,
		MediaType: "tv",
		TMDBID:    20,
	}); err != nil {
		t.Fatalf("tv with NCOP/trailer extras should pass locked validation: %v", err)
	}
}

func TestLookupDownloadHistoryHintUsesPipelineSnapshotsAndSubscriptionAttempts(t *testing.T) {
	store := newLocalTaskTestStore(t)
	if err := store.DB.AutoMigrate(
		&database.MediaPipelineJob{},
		&database.ShareTransferSnapshot{},
		&database.MediaItem{},
		&database.Subscription{},
		&database.ResourceCandidate{},
		&database.SubscriptionAttempt{},
	); err != nil {
		t.Fatal(err)
	}
	svc := &Service{store: store}

	// Case 1: Match from MediaPipelineJob + ShareTransferSnapshot
	job := database.MediaPipelineJob{
		CorrelationID: "hist-snap",
		IdentityMode:  "locked",
		MediaType:     "tv",
		TMDBID:        106449,
		Stage:         database.MediaPipelineStageOrganize,
		Status:        database.MediaPipelineStatusFailed,
	}
	if err := store.DB.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	snap := database.ShareTransferSnapshot{
		PipelineJobID: job.ID,
		ShareCode:     "sc-hist",
		SavePath:      "video/待整理",
		TaskIndex:     0,
		Status:        "pending",
		TopLevelJSON:  `["Mysterious.Release.S01E05.mkv"]`,
	}
	if err := store.DB.Create(&snap).Error; err != nil {
		t.Fatal(err)
	}
	gotSnap := svc.lookupDownloadHistoryHint("Mysterious.Release.S01E05.mkv", "tv")
	if gotSnap == nil || gotSnap.TMDBID != 106449 || gotSnap.MediaType != "tv" {
		t.Fatalf("expected snapshot history hint TMDB #106449, got %+v", gotSnap)
	}

	// Case 2: Match from SubscriptionAttempt + ResourceCandidate + MediaItem
	media := database.MediaItem{Kind: "movie", TMDBID: 693134, Title: "沙丘2", Year: 2024}
	if err := store.DB.Create(&media).Error; err != nil {
		t.Fatal(err)
	}
	sub := database.Subscription{MediaItemID: media.ID, Status: database.SubscriptionStatusActive}
	if err := store.DB.Create(&sub).Error; err != nil {
		t.Fatal(err)
	}
	cand := database.ResourceCandidate{
		Fingerprint:      "fp-dune2",
		SourceInstanceID: "s1",
		SourceKind:       "magnet",
		Title:            "Dune.Part.Two.2024.2160p.WEB-DL",
	}
	if err := store.DB.Create(&cand).Error; err != nil {
		t.Fatal(err)
	}
	att := database.SubscriptionAttempt{
		SubscriptionID: sub.ID,
		CandidateID:    &cand.ID,
		DeliveryMethod: "cloud_offline",
		Status:         database.AttemptStatusImported,
	}
	if err := store.DB.Create(&att).Error; err != nil {
		t.Fatal(err)
	}
	gotAtt := svc.lookupDownloadHistoryHint("Dune.Part.Two.2024.2160p.WEB-DL.mkv", "movie")
	if gotAtt == nil || gotAtt.TMDBID != 693134 || gotAtt.MediaType != "movie" {
		t.Fatalf("expected subscription attempt history hint TMDB #693134, got %+v", gotAtt)
	}
}
