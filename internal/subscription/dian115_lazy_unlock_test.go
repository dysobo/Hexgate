package subscription

import (
	"context"
	"strings"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

func TestDian115SubscriptionLazyUnlockAndDedupSearch(t *testing.T) {
	meta := &fakeMetaProvider{
		details: map[int]*organizer.TMDBSubscriptionDetails{
			438631: {
				Kind:             "movie",
				TMDBID:           438631,
				IMDbID:           "tt1160419",
				Title:            "沙丘",
				OriginalTitle:    "Dune",
				Year:             2021,
				OriginalLanguage: "en",
				Status:           "Released",
				ReleaseDate:      "2021-10-22",
			},
		},
	}
	svc, _ := newTestService(t, meta)

	dryRun := true
	cfg := &gcfg.Config{
		Organizer: gcfg.OrganizerConfig{TMDBAPIKey: "demo"},
		Plugins: gcfg.PluginsConfig{
			Instances: []gcfg.PluginInstance{{ID: "115-main", Name: "115主号", Type: "115", Enabled: true}},
		},
		Subscription: gcfg.SubscriptionConfig{
			Enabled:          true,
			DefaultStorageID: "115-main",
		},
	}
	svc.cfgGetter = func() *gcfg.Config {
		c := *cfg
		c.Subscription.DryRun = dryRun
		return &c
	}

	searchCalls := 0
	unlockCalls := 0
	var lastPayloadReq vfsplugin.SourcePayloadRequest
	unlockedURL := "https://115cdn.com/s/sw3lazy9001?password=wxyz"

	src := &fakeSourceCatalog{
		sources: []SourceInstanceDescriptor{
			{
				ID:           "dian115-1",
				Name:         "颠影测试",
				PluginType:   "dian115",
				Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch, vfsplugin.CapSourcePayload, vfsplugin.CapSourceCloudShare},
			},
		},
		search: func(_ context.Context, _ string, req vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error) {
			searchCalls++
			return &vfsplugin.SourceItemsResponse{
				Items: []vfsplugin.SourceItem{
					{
						ExternalID:     "dian115:9001:1001",
						SourceKind:     "cloud_share",
						Provider:       "115",
						Category:       "movie",
						Title:          "Dune.2021.2160p.WEB-DL.H265.HDR.中字",
						DetailURL:      "https://m.dian115.com/s/test9001",
						TMDBID:         438631,
						SizeBytes:      20 << 30,
						RequiresUnlock: true,
						UnlockCost:     8,
					},
				},
			}, nil
		},
		payload: func(_ context.Context, _ string, req vfsplugin.SourcePayloadRequest) (*vfsplugin.SourcePayloadResponse, error) {
			unlockCalls++
			lastPayloadReq = req
			return &vfsplugin.SourcePayloadResponse{
				Kind:        "link",
				URL:         unlockedURL,
				ReceiveCode: "wxyz",
				CostPoints:  8,
			}, nil
		},
	}
	del := &fakeDeliveryBackend{
		provider: "115",
		shareFilesByURL: map[string][]ShareFileEntry{
			unlockedURL: {
				{ID: "f1", Name: "Dune.2021.2160p.WEB-DL.HDR.CHS.mkv", Path: "/Dune.2021.2160p.WEB-DL.HDR.CHS.mkv", Size: 20 << 30},
			},
		},
	}
	svc.SetSourceCatalog(src)
	svc.SetDeliveryBackend(del)

	detail, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          438631,
		TargetStorageID: "115-main",
		SelectionMode:   "smart",
		DeliveryOrder:   []string{"cloud_share"},
	})
	if err != nil {
		t.Fatalf("CreateSubscription failed: %v", err)
	}

	// 1. Dry-run must NOT call FetchSourcePayload (0 points spent) and queries Dian115 only once by TMDBID.
	repDry, err := svc.SearchAndDispatchSubscription(context.Background(), detail.ID, true)
	if err != nil {
		t.Fatalf("dry-run SearchAndDispatchSubscription failed: %v", err)
	}
	if searchCalls != 1 {
		t.Fatalf("expected exactly 1 TMDB search call to dian115, got %d", searchCalls)
	}
	if unlockCalls != 0 || len(del.transferReqs) != 0 {
		t.Fatalf("dry-run must never unlock or transfer, unlockCalls=%d transfers=%d rep=%+v", unlockCalls, len(del.transferReqs), repDry)
	}

	// 2. Real run lazily unlocks (with AllowPaidUnlock=false) and transfers the resolved 115 share.
	dryRun = false
	rep, err := svc.SearchAndDispatchSubscription(context.Background(), detail.ID, true)
	if err != nil {
		t.Fatalf("SearchAndDispatchSubscription failed: %v", err)
	}
	if searchCalls != 2 {
		t.Fatalf("expected 1 search call per run (total 2), got %d", searchCalls)
	}
	if unlockCalls != 1 {
		t.Fatalf("expected exactly 1 lazy unlock call, got %d", unlockCalls)
	}
	if lastPayloadReq.AllowPaidUnlock {
		t.Fatalf("automatic subscription unlock must pass AllowPaidUnlock=false so plugin budget guardrails apply")
	}
	if rep.DispatchedUnits != 1 || len(del.transferReqs) != 1 {
		t.Fatalf("expected 1 transferred unit after lazy unlock, rep=%+v transfers=%d", rep, len(del.transferReqs))
	}
	if !strings.Contains(del.transferReqs[0].ShareURL, "sw3lazy9001") || del.transferReqs[0].ReceiveCode != "wxyz" {
		t.Fatalf("unexpected transferred share req: %+v", del.transferReqs[0])
	}
}

func TestPaidLazySharePriorityAfterFreeShareAndHexPool(t *testing.T) {
	meta := &fakeMetaProvider{
		details: map[int]*organizer.TMDBSubscriptionDetails{
			880001: {
				Kind:          "movie",
				TMDBID:        880001,
				Title:         "测试电影一",
				OriginalTitle: "Test Movie One",
				Year:          2025,
				ReleaseDate:   "2025-01-01",
			},
			880002: {
				Kind:          "movie",
				TMDBID:        880002,
				Title:         "测试电影二",
				OriginalTitle: "Test Movie Two",
				Year:          2025,
				ReleaseDate:   "2025-02-01",
			},
			880003: {
				Kind:          "movie",
				TMDBID:        880003,
				Title:         "测试电影三",
				OriginalTitle: "Test Movie Three",
				Year:          2025,
				ReleaseDate:   "2025-03-01",
			},
		},
	}
	svc, _ := newTestService(t, meta)
	attachTestStorageCfg(svc)

	unlockCalls := 0
	unlockedURL := "https://115cdn.com/s/sw3paidfallback?password=abcd"
	src := &fakeSourceCatalog{
		sources: []SourceInstanceDescriptor{
			{
				ID:           "dian115-1",
				Name:         "颠影",
				PluginType:   "dian115",
				Capabilities: []vfsplugin.Capability{vfsplugin.CapSourcePayload, vfsplugin.CapSourceCloudShare},
			},
		},
		payload: func(_ context.Context, _ string, _ vfsplugin.SourcePayloadRequest) (*vfsplugin.SourcePayloadResponse, error) {
			unlockCalls++
			return &vfsplugin.SourcePayloadResponse{
				Kind:        "link",
				URL:         unlockedURL,
				ReceiveCode: "abcd",
				CostPoints:  5,
			}, nil
		},
	}
	hpDel := &fakeHexPoolDelivery{
		fakeDeliveryBackend: &fakeDeliveryBackend{
			provider: "115",
			shareFilesByURL: map[string][]ShareFileEntry{
				"https://115cdn.com/s/sw_free_tg": {
					{ID: "f1", Name: "Test.Movie.One.2025.1080p.WEB-DL.H265.中字.mkv", Path: "/Test.Movie.One.2025.1080p.WEB-DL.H265.中字.mkv", Size: 4 << 30},
				},
				unlockedURL: {
					{ID: "f3", Name: "Test.Movie.Three.2025.2160p.WEB-DL.H265.中字.mkv", Path: "/Test.Movie.Three.2025.2160p.WEB-DL.H265.中字.mkv", Size: 15 << 30},
				},
			},
		},
		items: []vfsplugin.SourceItem{{
			SourceKind: "hexpool_rapid",
			Provider:   "115",
			ExternalID: "AAAABBBBCCCCDDDDEEEE11112222333344445555",
			Title:      "Test.Movie.Two.2025.1080p.WEB-DL.H265.中字.mkv",
			Subtitle:   "测试电影二 中字",
			SHA1:       "AAAABBBBCCCCDDDDEEEE11112222333344445555",
			TMDBID:     880002,
			SizeBytes:  5 << 30,
		}},
	}
	svc.SetSourceCatalog(src)
	svc.SetDeliveryBackend(hpDel)

	// Case 1: Free TG 1080p share MUST win over paid Dian115 4K share, with 0 HexPool queries and 0 paid unlocks.
	sub1, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          880001,
		TargetStorageID: "s115",
		SelectionMode:   "smart",
	})
	if err != nil {
		t.Fatalf("create sub1: %v", err)
	}
	_, _ = svc.IngestSourceItems(context.Background(), "tg", []vfsplugin.SourceItem{{
		SourceKind:  "cloud_share",
		Provider:    "115",
		Title:       "Test.Movie.One.2025.1080p.WEB-DL.H265.中字",
		Subtitle:    "测试电影一 中字",
		DownloadURL: "https://115cdn.com/s/sw_free_tg",
		TMDBID:      880001,
		SizeBytes:   4 << 30,
	}}, false)
	_, _ = svc.IngestSourceItems(context.Background(), "dian115-1", []vfsplugin.SourceItem{{
		ExternalID:     "dian115:101:1001",
		SourceKind:     "cloud_share",
		Provider:       "115",
		Title:          "Test.Movie.One.2025.2160p.WEB-DL.H265.中字",
		Subtitle:       "测试电影一 中字",
		TMDBID:         880001,
		SizeBytes:      16 << 30,
		RequiresUnlock: true,
		UnlockCost:     5,
	}}, false)

	rep1, err := svc.SearchAndDispatchSubscription(context.Background(), sub1.ID, true)
	if err != nil {
		t.Fatalf("dispatch sub1: %v", err)
	}
	if rep1.DispatchedUnits != 1 || hpDel.searchCalls != 0 || unlockCalls != 0 {
		t.Fatalf("expected free share first (no hexpool, no paid unlock), got rep=%+v hpSearch=%d unlocks=%d", rep1, hpDel.searchCalls, unlockCalls)
	}
	if len(hpDel.transferReqs) != 1 || hpDel.transferReqs[0].ShareURL != "https://115cdn.com/s/sw_free_tg" {
		t.Fatalf("expected free TG share transferred, got %+v", hpDel.transferReqs)
	}

	// Case 2: No free share, HexPool 1080p vs paid Dian115 4K -> must query HexPool first and use hexpool_rapid (0 paid unlocks).
	sub2, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          880002,
		TargetStorageID: "s115",
		SelectionMode:   "smart",
	})
	if err != nil {
		t.Fatalf("create sub2: %v", err)
	}
	_, _ = svc.IngestSourceItems(context.Background(), "dian115-1", []vfsplugin.SourceItem{{
		ExternalID:     "dian115:102:1002",
		SourceKind:     "cloud_share",
		Provider:       "115",
		Title:          "Test.Movie.Two.2025.2160p.WEB-DL.H265.中字",
		Subtitle:       "测试电影二 中字",
		TMDBID:         880002,
		SizeBytes:      18 << 30,
		RequiresUnlock: true,
		UnlockCost:     5,
	}}, false)

	rep2, err := svc.SearchAndDispatchSubscription(context.Background(), sub2.ID, true)
	if err != nil {
		t.Fatalf("dispatch sub2: %v", err)
	}
	if rep2.DispatchedUnits != 1 || hpDel.searchCalls != 1 || hpDel.receiveCalls != 1 || unlockCalls != 0 {
		t.Fatalf("expected hexpool_rapid ahead of paid dian115, got rep=%+v hpSearch=%d hpRecv=%d unlocks=%d", rep2, hpDel.searchCalls, hpDel.receiveCalls, unlockCalls)
	}
	if len(rep2.DeliveryMethods) == 0 || rep2.DeliveryMethods[0] != "hexpool_rapid" {
		t.Fatalf("expected hexpool_rapid method, got %+v", rep2.DeliveryMethods)
	}

	// Case 3: Neither free share nor HexPool has TMDB 880003; paid Dian115 4K + magnet offline exist -> falls back to paid Dian115 ahead of cloud_offline.
	sub3, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          880003,
		TargetStorageID: "s115",
		SelectionMode:   "smart",
	})
	if err != nil {
		t.Fatalf("create sub3: %v", err)
	}
	_, _ = svc.IngestSourceItems(context.Background(), "tg", []vfsplugin.SourceItem{{
		SourceKind:  "magnet",
		Provider:    "magnet",
		Title:       "Test.Movie.Three.2025.2160p.WEB-DL.H265.中字",
		Subtitle:    "测试电影三 中字",
		DownloadURL: "magnet:?xt=urn:btih:1122334455667788990011223344556677889900",
		InfoHash:    "1122334455667788990011223344556677889900",
		TMDBID:      880003,
		SizeBytes:   15 << 30,
	}}, false)
	_, _ = svc.IngestSourceItems(context.Background(), "dian115-1", []vfsplugin.SourceItem{{
		ExternalID:     "dian115:103:1003",
		SourceKind:     "cloud_share",
		Provider:       "115",
		Title:          "Test.Movie.Three.2025.2160p.WEB-DL.H265.中字",
		Subtitle:       "测试电影三 中字",
		TMDBID:         880003,
		SizeBytes:      15 << 30,
		RequiresUnlock: true,
		UnlockCost:     5,
	}}, false)

	rep3, err := svc.SearchAndDispatchSubscription(context.Background(), sub3.ID, true)
	if err != nil {
		t.Fatalf("dispatch sub3: %v", err)
	}
	if rep3.DispatchedUnits != 1 || hpDel.searchCalls != 2 || unlockCalls != 1 {
		t.Fatalf("expected fallback to paid dian115 after hexpool miss, got rep=%+v hpSearch=%d unlocks=%d", rep3, hpDel.searchCalls, unlockCalls)
	}
	if len(rep3.DeliveryMethods) == 0 || rep3.DeliveryMethods[0] != "cloud_share" {
		t.Fatalf("expected cloud_share ahead of cloud_offline, got %+v", rep3.DeliveryMethods)
	}
}

func TestCustomOrderedSourceIDsDrivePriorityAndHexPoolPhase(t *testing.T) {
	meta := &fakeMetaProvider{
		details: map[int]*organizer.TMDBSubscriptionDetails{
			881001: {
				Kind:          "movie",
				TMDBID:        881001,
				Title:         "顺位测试一",
				OriginalTitle: "Order Test One",
				Year:          2025,
				ReleaseDate:   "2025-01-01",
			},
			881002: {
				Kind:          "movie",
				TMDBID:        881002,
				Title:         "顺位测试二",
				OriginalTitle: "Order Test Two",
				Year:          2025,
				ReleaseDate:   "2025-02-01",
			},
			881003: {
				Kind:          "movie",
				TMDBID:        881003,
				Title:         "顺位测试三",
				OriginalTitle: "Order Test Three",
				Year:          2025,
				ReleaseDate:   "2025-03-01",
			},
		},
	}
	svc, _ := newTestService(t, meta)
	attachTestStorageCfg(svc)

	unlockCalls := 0
	unlockedURL := "https://115cdn.com/s/sw3dianfirst?password=1234"
	src := &fakeSourceCatalog{
		sources: []SourceInstanceDescriptor{
			{ID: "tg-1", Name: "TG 频道", PluginType: "tg", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceCloudShare}},
			{ID: "pansou-1", Name: "盘搜", PluginType: "pansou", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceCloudShare}},
			{ID: "dian115-1", Name: "颠影", PluginType: "dian115", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourcePayload, vfsplugin.CapSourceCloudShare}},
		},
		payload: func(_ context.Context, _ string, _ vfsplugin.SourcePayloadRequest) (*vfsplugin.SourcePayloadResponse, error) {
			unlockCalls++
			return &vfsplugin.SourcePayloadResponse{
				Kind:        "link",
				URL:         unlockedURL,
				ReceiveCode: "1234",
				CostPoints:  5,
			}, nil
		},
	}
	hpDel := &fakeHexPoolDelivery{
		fakeDeliveryBackend: &fakeDeliveryBackend{
			provider: "115",
			shareFilesByURL: map[string][]ShareFileEntry{
				"https://115cdn.com/s/sw_pansou_1": {{ID: "fp1", Name: "Order.Test.One.2025.1080p.WEB-DL.H265.中字.mkv", Path: "/Order.Test.One.2025.1080p.WEB-DL.H265.中字.mkv", Size: 4 << 30}},
				"https://115cdn.com/s/sw_tg_1":     {{ID: "ft1", Name: "Order.Test.One.2025.2160p.WEB-DL.H265.中字.mkv", Path: "/Order.Test.One.2025.2160p.WEB-DL.H265.中字.mkv", Size: 12 << 30}},
				"https://115cdn.com/s/sw_tg_2":     {{ID: "ft2", Name: "Order.Test.Two.2025.2160p.WEB-DL.H265.中字.mkv", Path: "/Order.Test.Two.2025.2160p.WEB-DL.H265.中字.mkv", Size: 12 << 30}},
				unlockedURL:                        {{ID: "fd2", Name: "Order.Test.Two.2025.1080p.WEB-DL.H265.中字.mkv", Path: "/Order.Test.Two.2025.1080p.WEB-DL.H265.中字.mkv", Size: 5 << 30}},
			},
		},
		items: []vfsplugin.SourceItem{
			{
				SourceKind: "hexpool_rapid",
				Provider:   "115",
				ExternalID: "111122223333444455556666777788889999AAAA",
				Title:      "Order.Test.Three.2025.2160p.WEB-DL.H265.中字.mkv",
				Subtitle:   "顺位测试三 中字",
				SHA1:       "111122223333444455556666777788889999AAAA",
				TMDBID:     881003,
				SizeBytes:  10 << 30,
			},
		},
	}
	svc.SetSourceCatalog(src)
	svc.SetDeliveryBackend(hpDel)

	// 1. User clicks [pansou-1, tg-1, hexpool]: PanSou (1st) must beat TG (2nd) and NOT query HexPool.
	sub1, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          881001,
		TargetStorageID: "s115",
		SelectionMode:   "smart",
		SourceIDs:       []string{"pansou-1", "tg-1", "hexpool"},
	})
	if err != nil {
		t.Fatalf("create sub1: %v", err)
	}
	_, _ = svc.IngestSourceItems(context.Background(), "tg-1", []vfsplugin.SourceItem{{
		SourceKind:  "cloud_share",
		Provider:    "115",
		Title:       "Order.Test.One.2025.2160p.WEB-DL.H265.中字",
		Subtitle:    "顺位测试一 中字",
		DownloadURL: "https://115cdn.com/s/sw_tg_1",
		TMDBID:      881001,
		SizeBytes:   12 << 30,
	}}, false)
	_, _ = svc.IngestSourceItems(context.Background(), "pansou-1", []vfsplugin.SourceItem{{
		SourceKind:  "cloud_share",
		Provider:    "115",
		Title:       "Order.Test.One.2025.1080p.WEB-DL.H265.中字",
		Subtitle:    "顺位测试一 中字",
		DownloadURL: "https://115cdn.com/s/sw_pansou_1",
		TMDBID:      881001,
		SizeBytes:   4 << 30,
	}}, false)

	rep1, err := svc.SearchAndDispatchSubscription(context.Background(), sub1.ID, true)
	if err != nil {
		t.Fatalf("dispatch sub1: %v", err)
	}
	if rep1.DispatchedUnits != 1 || hpDel.searchCalls != 0 {
		t.Fatalf("expected pansou-1 dispatched without hexpool query, rep=%+v hpSearch=%d", rep1, hpDel.searchCalls)
	}
	if len(hpDel.transferReqs) != 1 || hpDel.transferReqs[0].ShareURL != "https://115cdn.com/s/sw_pansou_1" {
		t.Fatalf("expected pansou-1 chosen first by custom order, got %+v", hpDel.transferReqs)
	}

	// 2. User explicitly places [dian115-1, tg-1, hexpool]: Dian115 (1st) is honored ahead of TG and HexPool.
	sub2, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          881002,
		TargetStorageID: "s115",
		SelectionMode:   "smart",
		SourceIDs:       []string{"dian115-1", "tg-1", "hexpool"},
	})
	if err != nil {
		t.Fatalf("create sub2: %v", err)
	}
	_, _ = svc.IngestSourceItems(context.Background(), "tg-1", []vfsplugin.SourceItem{{
		SourceKind:  "cloud_share",
		Provider:    "115",
		Title:       "Order.Test.Two.2025.2160p.WEB-DL.H265.中字",
		Subtitle:    "顺位测试二 中字",
		DownloadURL: "https://115cdn.com/s/sw_tg_2",
		TMDBID:      881002,
		SizeBytes:   12 << 30,
	}}, false)
	_, _ = svc.IngestSourceItems(context.Background(), "dian115-1", []vfsplugin.SourceItem{{
		ExternalID:     "dian115:201:2001",
		SourceKind:     "cloud_share",
		Provider:       "115",
		Title:          "Order.Test.Two.2025.1080p.WEB-DL.H265.中字",
		Subtitle:       "顺位测试二 中字",
		TMDBID:         881002,
		SizeBytes:      5 << 30,
		RequiresUnlock: true,
		UnlockCost:     5,
	}}, false)

	rep2, err := svc.SearchAndDispatchSubscription(context.Background(), sub2.ID, true)
	if err != nil {
		t.Fatalf("dispatch sub2: %v", err)
	}
	if rep2.DispatchedUnits != 1 || unlockCalls != 1 || hpDel.searchCalls != 0 {
		t.Fatalf("expected explicit 1st dian115 unlocked ahead of tg/hexpool, rep=%+v unlocks=%d hpSearch=%d", rep2, unlockCalls, hpDel.searchCalls)
	}

	// 3. User clicks [hexpool, tg-1]: HexPool (1st) is queried immediately and wins over TG (2nd).
	sub3, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          881003,
		TargetStorageID: "s115",
		SelectionMode:   "smart",
		SourceIDs:       []string{"hexpool", "tg-1"},
	})
	if err != nil {
		t.Fatalf("create sub3: %v", err)
	}
	_, _ = svc.IngestSourceItems(context.Background(), "tg-1", []vfsplugin.SourceItem{{
		SourceKind:  "cloud_share",
		Provider:    "115",
		Title:       "Order.Test.Three.2025.2160p.WEB-DL.H265.中字",
		Subtitle:    "顺位测试三 中字",
		DownloadURL: "https://115cdn.com/s/sw_tg_3",
		TMDBID:      881003,
		SizeBytes:   12 << 30,
	}}, false)

	rep3, err := svc.SearchAndDispatchSubscription(context.Background(), sub3.ID, true)
	if err != nil {
		t.Fatalf("dispatch sub3: %v", err)
	}
	if rep3.DispatchedUnits != 1 || hpDel.searchCalls != 1 || hpDel.receiveCalls != 1 {
		t.Fatalf("expected hexpool queried first and dispatched, rep=%+v hpSearch=%d hpRecv=%d", rep3, hpDel.searchCalls, hpDel.receiveCalls)
	}
}

func TestAutoRememberMutableShareLinkExcludes115(t *testing.T) {
	meta := &fakeMetaProvider{
		details: map[int]*organizer.TMDBSubscriptionDetails{
			882001: {
				Kind:             "tv",
				TMDBID:           882001,
				Title:            "追更剧集",
				Year:             2025,
				OriginalLanguage: "zh",
				Status:           "Returning Series",
				Seasons: []organizer.TMDBSubscriptionSeason{{
					SeasonNumber: 1,
					EpisodeCount: 2,
					Episodes: []organizer.TMDBSubscriptionEpisode{
						{Number: 1, AirDate: "2025-01-01"},
						{Number: 2, AirDate: "2025-01-02"},
					},
				}},
			},
		},
	}
	svc, _ := newTestService(t, meta)

	// Configure a Quark storage (supports mutable share links).
	cfg := &gcfg.Config{
		Organizer: gcfg.OrganizerConfig{TMDBAPIKey: "demo"},
		Plugins: gcfg.PluginsConfig{
			Instances: []gcfg.PluginInstance{{ID: "quark-1", Name: "夸克主号", Type: "quark", Enabled: true}},
		},
		Subscription: gcfg.SubscriptionConfig{
			Enabled:          true,
			DefaultStorageID: "quark-1",
		},
	}
	svc.cfgGetter = func() *gcfg.Config { return cfg }

	quarkShareURL := "https://pan.quark.cn/s/mutable001"
	del := &fakeDeliveryBackend{
		provider: "quark",
		shareFilesByURL: map[string][]ShareFileEntry{
			quarkShareURL: {
				{ID: "q-e1", Name: "追更剧集.S01E01.2160p.WEB-DL.H265.mkv", Path: "/追更剧集/追更剧集.S01E01.2160p.WEB-DL.H265.mkv", Size: 2 << 30},
			},
		},
	}
	searchCalls := 0
	src := &fakeSourceCatalog{
		sources: []SourceInstanceDescriptor{{
			ID:           "pansou-1",
			Name:         "PanSou",
			PluginType:   "pansou",
			Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch, vfsplugin.CapSourceCloudShare},
		}},
		search: func(_ context.Context, _ string, _ vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error) {
			searchCalls++
			return &vfsplugin.SourceItemsResponse{
				Items: []vfsplugin.SourceItem{{
					ExternalID:  "ps-q-1",
					SourceKind:  "cloud_share",
					Provider:    "quark",
					Category:    "tv",
					Title:       "追更剧集.S01E01.2160p.WEB-DL.H265.中字",
					DownloadURL: quarkShareURL,
					TMDBID:      882001,
					SizeBytes:   2 << 30,
				}},
			}, nil
		},
	}
	svc.SetDeliveryBackend(del)
	svc.SetSourceCatalog(src)

	sub, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "tv",
		TMDBID:          882001,
		Seasons:         []int{1},
		TargetStorageID: "quark-1",
		SelectionMode:   "smart",
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}

	// Round 1: Grabs E01 from Quark share and automatically remembers quarkShareURL.
	rep1, err := svc.SearchAndDispatchSubscription(context.Background(), sub.ID, true)
	if err != nil {
		t.Fatalf("round 1 dispatch: %v", err)
	}
	if rep1.DispatchedUnits != 1 || searchCalls != 1 {
		t.Fatalf("expected 1 unit dispatched in round 1 with 1 search, rep=%+v searchCalls=%d", rep1, searchCalls)
	}
	detail1, err := svc.GetSubscriptionDetail(sub.ID)
	if err != nil || len(detail1.PinnedShares) != 1 || detail1.PinnedShares[0].URL != quarkShareURL {
		t.Fatalf("expected quark share auto-remembered, got %+v err=%v", detail1.PinnedShares, err)
	}

	// Round 2: The same Quark share link now has E02 added -> next poll re-checks that link FIRST
	// and transfers E02 WITHOUT calling external source search at all!
	del.shareFilesByURL[quarkShareURL] = append(del.shareFilesByURL[quarkShareURL], ShareFileEntry{
		ID:   "q-e2",
		Name: "追更剧集.S01E02.2160p.WEB-DL.H265.mkv",
		Path: "/追更剧集/追更剧集.S01E02.2160p.WEB-DL.H265.mkv",
		Size: 2 << 30,
	})
	rep2, err := svc.SearchAndDispatchSubscription(context.Background(), sub.ID, true)
	if err != nil {
		t.Fatalf("round 2 dispatch: %v", err)
	}
	if rep2.DispatchedUnits != 1 || searchCalls != 1 {
		t.Fatalf("expected E02 grabbed directly from remembered mutable quark share with 0 extra searches, rep=%+v searchCalls=%d", rep2, searchCalls)
	}

	// Verify 115 is excluded from mutable share remembering.
	if providerSupportsMutableShareLink("115") {
		t.Fatalf("115 share links are static snapshots and must return false")
	}
	if !providerSupportsMutableShareLink("quark") || !providerSupportsMutableShareLink("alipan") {
		t.Fatalf("quark and alipan should support mutable share links")
	}
}
