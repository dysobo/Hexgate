package subscription

import (
	"context"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type fakeSourceCatalog struct {
	sources []SourceInstanceDescriptor
	search  func(ctx context.Context, instanceID string, req vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error)
	feed    func(ctx context.Context, instanceID string, req vfsplugin.SourceFeedRequest) (*vfsplugin.SourceItemsResponse, error)
	payload func(ctx context.Context, instanceID string, req vfsplugin.SourcePayloadRequest) (*vfsplugin.SourcePayloadResponse, error)
}

func (f *fakeSourceCatalog) ListActiveSources() []SourceInstanceDescriptor { return f.sources }
func (f *fakeSourceCatalog) SearchSource(ctx context.Context, instanceID string, req vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error) {
	if f.search != nil {
		return f.search(ctx, instanceID, req)
	}
	return &vfsplugin.SourceItemsResponse{}, nil
}
func (f *fakeSourceCatalog) FetchSourceFeed(ctx context.Context, instanceID string, req vfsplugin.SourceFeedRequest) (*vfsplugin.SourceItemsResponse, error) {
	if f.feed != nil {
		return f.feed(ctx, instanceID, req)
	}
	return &vfsplugin.SourceItemsResponse{}, nil
}
func (f *fakeSourceCatalog) FetchSourcePayload(ctx context.Context, instanceID string, req vfsplugin.SourcePayloadRequest) (*vfsplugin.SourcePayloadResponse, error) {
	if f.payload != nil {
		return f.payload(ctx, instanceID, req)
	}
	return nil, ErrDeliveryUnsup
}

type fakeDeliveryBackend struct {
	provider             string
	shareFilesByURL      map[string][]ShareFileEntry
	shareErrByURL        map[string]error
	transferReqs         []ShareTransferRequest
	offlineReqs          []CloudOfflineRequest
	offlineStatus        CloudOfflineStatus
	offlineCompleteReqs  []CloudOfflineCompleteRequest
	offlineCompleteJobID uint
	stageReqs            []StageUploadRequest
	stageErr             error
	onStageUpload        func(req StageUploadRequest)
}

func (f *fakeDeliveryBackend) StorageProvider(string) string     { return f.provider }
func (f *fakeDeliveryBackend) SupportsShareTransfer(string) bool { return true }
func (f *fakeDeliveryBackend) SupportsOfflineDownload(string) bool {
	return true
}
func (f *fakeDeliveryBackend) ListShareFiles(_ context.Context, _, shareURL, _ string) ([]ShareFileEntry, string, error) {
	if err, ok := f.shareErrByURL[shareURL]; ok {
		return nil, "", err
	}
	return f.shareFilesByURL[shareURL], "Demo Share", nil
}
func (f *fakeDeliveryBackend) TransferShare(_ context.Context, req ShareTransferRequest) (*ShareTransferOutcome, error) {
	f.transferReqs = append(f.transferReqs, req)
	return &ShareTransferOutcome{
		SavePath:        "/待整理",
		ReceivedFileIDs: req.FileIDs,
		PipelineJobID:   101,
	}, nil
}
func (f *fakeDeliveryBackend) SubmitCloudOffline(_ context.Context, req CloudOfflineRequest) (string, error) {
	f.offlineReqs = append(f.offlineReqs, req)
	return "off-task-1", nil
}
func (f *fakeDeliveryBackend) CheckCloudOffline(_ context.Context, _, _, _ string) (CloudOfflineStatus, error) {
	return f.offlineStatus, nil
}
func (f *fakeDeliveryBackend) CompleteCloudOfflinePipeline(_ context.Context, req CloudOfflineCompleteRequest) (uint, error) {
	f.offlineCompleteReqs = append(f.offlineCompleteReqs, req)
	return f.offlineCompleteJobID, nil
}
func (f *fakeDeliveryBackend) UploadStagedDir(_ context.Context, req StageUploadRequest) (*StageUploadOutcome, error) {
	f.stageReqs = append(f.stageReqs, req)
	if f.onStageUpload != nil {
		f.onStageUpload(req)
	}
	if f.stageErr != nil {
		return nil, f.stageErr
	}
	return &StageUploadOutcome{
		UploadedFiles: len(req.Files),
		RemotePath:    "/云整理入库",
		PipelineJobID: 202,
	}, nil
}

func TestPhase2PassiveIngestCloudShareDelivery(t *testing.T) {
	meta := &fakeMetaProvider{
		details: map[int]*organizer.TMDBSubscriptionDetails{
			693134: {
				Kind:             "movie",
				TMDBID:           693134,
				IMDbID:           "tt15239678",
				Title:            "沙丘2",
				OriginalTitle:    "Dune: Part Two",
				Year:             2024,
				OriginalLanguage: "en",
				Status:           "Released",
				ReleaseDate:      "2024-03-01",
			},
		},
	}
	svc, _ := newTestService(t, meta)
	cfg := &gcfg.Config{
		Organizer: gcfg.OrganizerConfig{TMDBAPIKey: "demo"},
		Plugins: gcfg.PluginsConfig{
			Instances: []gcfg.PluginInstance{{ID: "115-main", Name: "115主号", Type: "115", Enabled: true}},
		},
		Subscription: gcfg.SubscriptionConfig{Enabled: true, DefaultStorageID: "115-main"},
	}
	svc.cfgGetter = func() *gcfg.Config { return cfg }

	delivery := &fakeDeliveryBackend{
		provider: "115",
		shareFilesByURL: map[string][]ShareFileEntry{
			"https://115.com/s/sw3dune2?password=abcd": {
				{ID: "f-movie-1", Name: "Dune.Part.Two.2024.2160p.WEB-DL.HDR10.CHS.mkv", Path: "/Dune.Part.Two.2024.2160p.WEB-DL.HDR10.CHS.mkv", Size: 20 << 30},
			},
		},
	}
	svc.SetDeliveryBackend(delivery)

	detail, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:              "movie",
		TMDBID:            693134,
		SelectionMode:     "smart",
		TargetStorageID:   "115-main",
		PlaybackStorageID: "openlist-play",
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}

	// Ingest a cloud_share candidate via passive hook -> should immediately match and transfer.
	sum, err := svc.IngestSourceItems(context.Background(), "pansou-1", []vfsplugin.SourceItem{
		{
			ExternalID:  "ps-1",
			SourceKind:  "cloud_share",
			Provider:    "115",
			Title:       "沙丘2 Dune.Part.Two.2024.2160p.WEB-DL.HDR10.简繁中字",
			DownloadURL: "https://115.com/s/sw3dune2?password=abcd",
			ReceiveCode: "abcd",
			TMDBID:      693134,
		},
	}, true)
	if err != nil {
		t.Fatalf("ingest failed: %v", err)
	}
	if sum.Upserted != 1 || sum.Dispatched != 1 {
		t.Fatalf("expected upserted=1 dispatched=1, got %+v", sum)
	}
	if len(delivery.transferReqs) != 1 {
		t.Fatalf("expected 1 transfer call, got %d", len(delivery.transferReqs))
	}
	tr := delivery.transferReqs[0]
	if tr.StorageID != "115-main" || tr.PipelineHint.PlaybackStorageID != "openlist-play" {
		t.Fatalf("expected transfer/playback storage separation, got %+v", tr)
	}
	if len(tr.FileIDs) != 1 || tr.FileIDs[0] != "f-movie-1" {
		t.Fatalf("expected selective file_id f-movie-1, got %v", tr.FileIDs)
	}

	updated, err := svc.GetSubscriptionDetail(detail.ID)
	if err != nil {
		t.Fatalf("reload detail: %v", err)
	}
	if updated.WantedItems[0].Status != database.WantedStatusOrganizing {
		t.Fatalf("expected organizing status after pipeline job, got %s", updated.WantedItems[0].Status)
	}
}

func TestPhase2PinnedShareIncrementalWatchRelinkAndEpisodeEvidence(t *testing.T) {
	meta := &fakeMetaProvider{
		details: map[int]*organizer.TMDBSubscriptionDetails{
			95555: {
				Kind:             "tv",
				TMDBID:           95555,
				Title:            "庆余年",
				Year:             2019,
				OriginalLanguage: "zh",
				OriginCountries:  []string{"CN"},
				Status:           "Returning Series",
				Seasons: []organizer.TMDBSubscriptionSeason{
					{
						SeasonNumber: 1,
						Name:         "第 1 季",
						EpisodeCount: 3,
						Episodes: []organizer.TMDBSubscriptionEpisode{
							{Number: 1, AirDate: "2019-11-26"},
							{Number: 2, AirDate: "2019-11-26"},
							{Number: 3, AirDate: "2019-11-27"},
						},
					},
				},
			},
		},
	}
	svc, st := newTestService(t, meta)

	// Pre-populate Emby shadow with S01E01 so only E02 & E03 are missing.
	if err := st.DB.Create(&database.EmbyShadowEpisode{
		TMDBID:        95555,
		SeasonNumber:  1,
		EpisodeNumber: 1,
		SeriesName:    "庆余年",
	}).Error; err != nil {
		t.Fatalf("seed emby shadow: %v", err)
	}

	cfg := &gcfg.Config{
		Organizer: gcfg.OrganizerConfig{TMDBAPIKey: "demo"},
		Subscription: gcfg.SubscriptionConfig{
			Enabled:          true,
			DefaultStorageID: "115-main",
			ShareAutoRelink:  true,
		},
	}
	svc.cfgGetter = func() *gcfg.Config { return cfg }

	deadURL := "https://115.com/s/sw3dead?password=1111"
	freshURL := "https://115.com/s/sw3fresh?password=2222"

	delivery := &fakeDeliveryBackend{
		provider: "115",
		shareErrByURL: map[string]error{
			deadURL: ErrShareExpired,
		},
		shareFilesByURL: map[string][]ShareFileEntry{
			freshURL: {
				{ID: "f-e1", Name: "庆余年.S01E01.2160p.mkv", Path: "/庆余年/庆余年.S01E01.2160p.mkv", Size: 3 << 30},
				{ID: "f-e2", Name: "庆余年.S01E02.2160p.mkv", Path: "/庆余年/庆余年.S01E02.2160p.mkv", Size: 3 << 30},
				{ID: "f-e3", Name: "庆余年.S01E03.2160p.mkv", Path: "/庆余年/庆余年.S01E03.2160p.mkv", Size: 3 << 30},
				// Episode 4 exceeds TMDB episode_count=3 -> should populate domestic drama episode_evidence!
				{ID: "f-e4", Name: "庆余年.S01E04.2160p.mkv", Path: "/庆余年/庆余年.S01E04.2160p.mkv", Size: 3 << 30},
			},
		},
	}
	catalog := &fakeSourceCatalog{
		sources: []SourceInstanceDescriptor{{ID: "pansou-1", Name: "PanSou", PluginType: "pansou"}},
		search: func(_ context.Context, _ string, _ vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error) {
			return &vfsplugin.SourceItemsResponse{
				Items: []vfsplugin.SourceItem{{
					ExternalID:  "relink-1",
					SourceKind:  "cloud_share",
					Provider:    "115",
					Title:       "庆余年 2019 S01 2160p 全集",
					DownloadURL: freshURL,
					ReceiveCode: "2222",
					TMDBID:      95555,
				}},
			}, nil
		},
	}

	svc.SetSourceCatalog(catalog)
	svc.SetDeliveryBackend(delivery)

	detail, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "tv",
		TMDBID:          95555,
		Seasons:         []int{1},
		TargetStorageID: "115-main",
		PinnedShares:    []PinnedShare{{URL: deadURL, ReceiveCode: "1111", Provider: "115", Status: "active"}},
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}

	rep, err := svc.RunPinnedShareWatch(context.Background(), detail.ID)
	if err != nil {
		t.Fatalf("watch pinned shares: %v", err)
	}
	if rep.RelinkedShares != 1 {
		t.Fatalf("expected auto-relink count 1, got %+v", rep)
	}
	if rep.TransferredUnits != 2 {
		t.Fatalf("expected only missing E02 & E03 transferred (2 units), got %+v", rep)
	}
	if len(delivery.transferReqs) != 1 || len(delivery.transferReqs[0].FileIDs) != 2 {
		t.Fatalf("expected 1 selective transfer with 2 file_ids (not E01), got %+v", delivery.transferReqs)
	}
	for _, fid := range delivery.transferReqs[0].FileIDs {
		if fid == "f-e1" {
			t.Fatalf("must not re-transfer already owned E01 (f-e1)")
		}
	}

	after, err := svc.GetSubscriptionDetail(detail.ID)
	if err != nil {
		t.Fatalf("reload detail: %v", err)
	}
	if len(after.PendingHints) != 1 || after.PendingHints[0].Suggested != 4 {
		t.Fatalf("expected domestic drama episode hint suggesting 4 episodes, got %+v", after.PendingHints)
	}
}

func TestPhase2CloudOfflineSubmitAndTimeoutFallback(t *testing.T) {
	meta := &fakeMetaProvider{
		details: map[int]*organizer.TMDBSubscriptionDetails{
			42: {
				Kind:             "movie",
				TMDBID:           42,
				Title:            "流浪地球2",
				Year:             2023,
				OriginalLanguage: "zh",
				OriginCountries:  []string{"CN"},
				Status:           "Released",
				ReleaseDate:      "2023-01-22",
			},
		},
	}
	svc, _ := newTestService(t, meta)
	cfg := &gcfg.Config{
		Organizer: gcfg.OrganizerConfig{TMDBAPIKey: "demo"},
		Subscription: gcfg.SubscriptionConfig{
			Enabled:                    true,
			DefaultStorageID:           "115-main",
			CloudOfflineTimeoutMinutes: 30,
		},
	}
	svc.cfgGetter = func() *gcfg.Config { return cfg }

	delivery := &fakeDeliveryBackend{
		provider:      "115",
		offlineStatus: CloudOfflineStatus{State: "running", Percent: 10},
	}
	baseNow := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	svc.SetDeliveryBackend(delivery)
	svc.SetNowFunc(func() time.Time { return baseNow })

	detail, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          42,
		TargetStorageID: "115-main",
		DeliveryOrder:   []string{"cloud_offline"},
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}

	sum, err := svc.IngestSourceItems(context.Background(), "pansou-1", []vfsplugin.SourceItem{{
		ExternalID:  "mag-1",
		SourceKind:  "magnet",
		Provider:    "magnet",
		Title:       "流浪地球2 2023 2160p WEB-DL",
		DownloadURL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		TMDBID:      42,
	}}, true)
	if err != nil || sum.Dispatched != 1 {
		t.Fatalf("expected cloud offline dispatch, sum=%+v err=%v", sum, err)
	}

	// Advance clock past 30 min timeout -> should mark attempt failed+blacklisted and release wanted unit back to wanted.
	svc.SetNowFunc(func() time.Time { return baseNow.Add(40 * time.Minute) })
	_, timedOut, err := svc.PollCloudOfflineAttempts(context.Background())
	if err != nil || timedOut != 1 {
		t.Fatalf("expected 1 timedOut offline attempt, got timedOut=%d err=%v", timedOut, err)
	}

	after, _ := svc.GetSubscriptionDetail(detail.ID)
	if after.WantedItems[0].Status != database.WantedStatusWanted {
		t.Fatalf("expected wanted unit released back to wanted for fallback, got %s", after.WantedItems[0].Status)
	}
}

func TestBuildPipelineHintClearsSeasonNumberForMultiSeasonUnits(t *testing.T) {
	svc := &Service{}
	sub := &database.Subscription{ID: 1}
	media := &database.MediaItem{Kind: "tv", TMDBID: 100, Title: "Demo Show", Year: 2024}

	singleSeason := svc.buildPipelineHint(sub, media, []database.SubscriptionWantedItem{
		{SeasonNumber: 2, EpisodeNumber: 1},
		{SeasonNumber: 2, EpisodeNumber: 2},
	})
	if singleSeason.SeasonNumber == nil || *singleSeason.SeasonNumber != 2 {
		t.Fatalf("single season hint = %v, want 2", singleSeason.SeasonNumber)
	}

	multiSeason := svc.buildPipelineHint(sub, media, []database.SubscriptionWantedItem{
		{SeasonNumber: 1, EpisodeNumber: 12},
		{SeasonNumber: 2, EpisodeNumber: 1},
	})
	if multiSeason.SeasonNumber != nil {
		t.Fatalf("multi season hint must have nil SeasonNumber, got %d", *multiSeason.SeasonNumber)
	}
}

func TestPollCloudOfflineCompletedTriggersLockedPipeline(t *testing.T) {
	meta := &fakeMetaProvider{
		details: map[int]*organizer.TMDBSubscriptionDetails{
			42: {
				Kind:             "movie",
				TMDBID:           42,
				Title:            "流浪地球2",
				Year:             2023,
				OriginalLanguage: "zh",
				OriginCountries:  []string{"CN"},
				Status:           "Released",
				ReleaseDate:      "2023-01-22",
			},
		},
	}
	svc, _ := newTestService(t, meta)
	cfg := &gcfg.Config{
		Organizer: gcfg.OrganizerConfig{TMDBAPIKey: "demo"},
		Subscription: gcfg.SubscriptionConfig{
			Enabled:          true,
			DefaultStorageID: "115-main",
		},
	}
	svc.cfgGetter = func() *gcfg.Config { return cfg }

	delivery := &fakeDeliveryBackend{
		provider:             "115",
		offlineStatus:        CloudOfflineStatus{State: "completed", Percent: 100, Message: "The.Wandering.Earth.II.2023.2160p"},
		offlineCompleteJobID: 555,
	}
	svc.SetDeliveryBackend(delivery)

	detail, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          42,
		TargetStorageID: "115-main",
		DeliveryOrder:   []string{"cloud_offline"},
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}

	sum, err := svc.IngestSourceItems(context.Background(), "pansou-1", []vfsplugin.SourceItem{{
		ExternalID:  "mag-complete-1",
		SourceKind:  "magnet",
		Provider:    "magnet",
		Title:       "流浪地球2 2023 2160p WEB-DL",
		DownloadURL: "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TMDBID:      42,
	}}, true)
	if err != nil || sum.Dispatched != 1 {
		t.Fatalf("expected cloud offline dispatch, sum=%+v err=%v", sum, err)
	}

	completed, timedOut, err := svc.PollCloudOfflineAttempts(context.Background())
	if err != nil || completed != 1 || timedOut != 0 {
		t.Fatalf("PollCloudOfflineAttempts = (%d, %d, %v), want (1, 0, nil)", completed, timedOut, err)
	}
	if len(delivery.offlineCompleteReqs) != 1 {
		t.Fatalf("expected 1 CompleteCloudOfflinePipeline call, got %d", len(delivery.offlineCompleteReqs))
	}
	req := delivery.offlineCompleteReqs[0]
	if req.ItemName != "The.Wandering.Earth.II.2023.2160p" || req.PipelineHint.TMDBID != 42 || req.PipelineHint.MediaType != "movie" {
		t.Fatalf("unexpected CompleteCloudOfflinePipeline req: %+v", req)
	}
	after, _ := svc.GetSubscriptionDetail(detail.ID)
	if after.WantedItems[0].Status != database.WantedStatusOrganizing {
		t.Fatalf("expected wanted status organizing after locked offline pipeline enqueue, got %s", after.WantedItems[0].Status)
	}
	var dbWanted database.SubscriptionWantedItem
	if err := svc.store.DB.First(&dbWanted, after.WantedItems[0].ID).Error; err != nil {
		t.Fatalf("load wanted item: %v", err)
	}
	if dbWanted.PipelineJobID == nil || *dbWanted.PipelineJobID != 555 {
		t.Fatalf("expected wanted PipelineJobID = 555, got %v", dbWanted.PipelineJobID)
	}
}
