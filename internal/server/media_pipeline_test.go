package server

import (
	"context"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexpool"
	"github.com/Qoo-330ml/Hexgate/internal/subscription"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestAdvanceCompletedOrganizerPipelineResumesAtSTRM(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.MediaPipelineJob{}, &database.ShareTransferSnapshot{}); err != nil {
		t.Fatal(err)
	}
	originalStore := store
	defer func() { store = originalStore }()
	store = &database.Store{
		DB:                db,
		MediaPipelineJobs: database.NewMediaPipelineJobStore(),
		ShareTransfers:    database.NewShareTransferSnapshotStore(),
	}
	job := database.MediaPipelineJob{
		CorrelationID:    "restart-window",
		Stage:            database.MediaPipelineStageOrganize,
		Status:           database.MediaPipelineStatusRunning,
		AutoGenerateSTRM: true,
	}
	if err := store.CreateMediaPipelineJob(&job); err != nil {
		t.Fatal(err)
	}
	snapshot := database.ShareTransferSnapshot{PipelineJobID: job.ID, Status: "completed"}
	if err := store.CreateShareTransferSnapshot(&snapshot); err != nil {
		t.Fatal(err)
	}
	job.SnapshotID = snapshot.ID
	if err := store.UpdateMediaPipelineJob(job.ID, map[string]any{"snapshot_id": snapshot.ID}); err != nil {
		t.Fatal(err)
	}

	if stop := advanceCompletedOrganizerPipeline(&job); stop {
		t.Fatal("completed organizer pipeline should continue with STRM")
	}
	got, err := store.GetMediaPipelineJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Stage != database.MediaPipelineStageSTRM || got.Status != database.MediaPipelineStatusPending {
		t.Fatalf("pipeline state = %s/%s, want strm/pending", got.Stage, got.Status)
	}
}

func TestSTRMEntriesForMediaPipelineRetainLockedIdentity(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.OrganizerRecord{}); err != nil {
		t.Fatal(err)
	}
	originalStore := store
	defer func() { store = originalStore }()
	store = &database.Store{DB: db, OrganizerRecords: database.NewOrganizerRecordStore()}
	if err := store.CreateOrganizerRecord(&database.OrganizerRecord{
		PipelineJobID: 77,
		Status:        "success",
		CurrentPath:   "video/剧集/订阅剧名 (2020)/Season 1/订阅剧名 - S01E02.mkv",
	}); err != nil {
		t.Fatal(err)
	}

	entries, err := strmEntriesForMediaPipeline(77, "tv", 106449)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].MediaType != "tv" || entries[0].TMDBID != 106449 || entries[0].PipelineJobID != 77 {
		t.Fatalf("typed STRM entries = %+v", entries)
	}
}

func TestEnqueueHexPoolPipelineJobCreatesLockedPipelineAndSnapshot(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.MediaPipelineJob{}, &database.ShareTransferSnapshot{}, &database.SystemLog{}); err != nil {
		t.Fatal(err)
	}
	originalStore := store
	defer func() { store = originalStore }()
	store = &database.Store{
		DB:                db,
		MediaPipelineJobs: database.NewMediaPipelineJobStore(),
		ShareTransfers:    database.NewShareTransferSnapshotStore(),
		SystemLogs:        database.NewSystemLogStore(),
	}

	var enqueued []postShareTransferJob
	origQueue := shareTransferPostQueue
	shareTransferPostQueueMu.Lock()
	shareTransferPostQueue = newPostShareTransferQueue(func(job postShareTransferJob) {
		enqueued = append(enqueued, job)
	})
	shareTransferPostQueueMu.Unlock()
	defer func() {
		shareTransferPostQueueMu.Lock()
		shareTransferPostQueue = origQueue
		shareTransferPostQueueMu.Unlock()
	}()

	cfg := &gcfg.Config{
		Organizer: gcfg.OrganizerConfig{
			Tasks: []gcfg.OrganizerTask{{
				Name:       "云整理",
				Enabled:    true,
				DriverName: "115-main",
				SourcePath: "/待整理",
			}},
		},
	}

	jobID, ok := enqueueHexPoolPipelineJob(cfg, "115-main", "/待整理", "Weird.Name.S01E03.mkv", hexpool.ReceiveItemRequest{
		SHA1:      "ABCDEF1234567890ABCDEF1234567890ABCDEF12",
		FileName:  "Weird.Name.S01E03.mkv",
		FileSize:  1024,
		MediaType: "tv",
		TMDBID:    106449,
		TMDBTitle: "凡人修仙传",
		TMDBYear:  2020,
		Season:    1,
		Origin:    "subscription",
	})
	if !ok || jobID == 0 {
		t.Fatalf("expected locked HexPool pipeline job created, ok=%v jobID=%d", ok, jobID)
	}
	job, err := store.GetMediaPipelineJob(jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.IdentityMode != "locked" || job.TMDBID != 106449 || job.MediaType != "tv" || job.SnapshotID == 0 {
		t.Fatalf("unexpected pipeline job: %+v", job)
	}
	snap, err := store.GetShareTransferSnapshot(job.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.PipelineJobID != job.ID || snap.TopLevelJSON != `["Weird.Name.S01E03.mkv"]` {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	_ = enqueued
}

func TestCompleteCloudOfflinePipelineCreatesLockedJobAndMatchesMagnetHash(t *testing.T) {
	if got := extractMagnetInfoHash("magnet:?xt=urn:btih:ABCDEF0123456789&tr=http://tracker"); got != "abcdef0123456789" {
		t.Fatalf("extractMagnetInfoHash = %q, want abcdef0123456789", got)
	}

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.MediaPipelineJob{}, &database.ShareTransferSnapshot{}, &database.SystemLog{}); err != nil {
		t.Fatal(err)
	}
	originalStore := store
	defer func() { store = originalStore }()
	store = &database.Store{
		DB:                db,
		MediaPipelineJobs: database.NewMediaPipelineJobStore(),
		ShareTransfers:    database.NewShareTransferSnapshotStore(),
		SystemLogs:        database.NewSystemLogStore(),
	}

	origQueue := shareTransferPostQueue
	shareTransferPostQueueMu.Lock()
	shareTransferPostQueue = newPostShareTransferQueue(func(job postShareTransferJob) {})
	shareTransferPostQueueMu.Unlock()
	defer func() {
		shareTransferPostQueueMu.Lock()
		shareTransferPostQueue = origQueue
		shareTransferPostQueueMu.Unlock()
	}()

	taskIdx := 0
	cfg := &gcfg.Config{
		Organizer: gcfg.OrganizerConfig{
			ShareTransfer: gcfg.OrganizerShareTransferConfig{
				SavePath:     "/待整理",
				AutoOrganize: true,
			},
			Tasks: []gcfg.OrganizerTask{{
				Name:       "云整理",
				Enabled:    true,
				DriverName: "115-main",
				SourcePath: "/待整理",
			}},
		},
	}
	backend := &serverDeliveryBackend{cfg: cfg}
	jobID, err := backend.CompleteCloudOfflinePipeline(context.Background(), subscription.CloudOfflineCompleteRequest{
		StorageID: "115-main",
		TaskID:    "off-1",
		ItemName:  "Dune.Part.Two.2024.2160p",
		PipelineHint: subscription.MediaPipelineHint{
			MediaType:          "movie",
			TMDBID:             693134,
			CanonicalTitle:     "沙丘2",
			Year:               2024,
			OrganizerTaskIndex: &taskIdx,
			Origin:             "subscription",
		},
	})
	if err != nil || jobID == 0 {
		t.Fatalf("CompleteCloudOfflinePipeline = (%d, %v), want non-zero jobID", jobID, err)
	}
	job, err := store.GetMediaPipelineJob(jobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.IdentityMode != "locked" || job.TMDBID != 693134 || job.MediaType != "movie" || job.SnapshotID == 0 {
		t.Fatalf("unexpected offline pipeline job: %+v", job)
	}
	snap, err := store.GetShareTransferSnapshot(job.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.PipelineJobID != job.ID || snap.TopLevelJSON != `["Dune.Part.Two.2024.2160p"]` {
		t.Fatalf("unexpected offline snapshot: %+v", snap)
	}
}
