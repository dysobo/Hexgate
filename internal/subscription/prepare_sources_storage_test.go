package subscription

import (
	"context"
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

func TestResolveDefaultStorageIDSkipsNonStoragePluginsAndResolves115LogicalAccount(t *testing.T) {
	cfg := &gcfg.Config{
		Plugins: gcfg.PluginsConfig{
			Instances: []gcfg.PluginInstance{
				// Source plugin with empty category must NOT be mistaken for default storage.
				{ID: "tg-main", Name: "TG 频道", Type: "tg", Enabled: true},
				{ID: "dian115-main", Name: "颠影", Type: "dian115", Enabled: true},
				{ID: "qb-main", Name: "qB", Type: "qbittorrent", Enabled: true},
			},
		},
		Cookies: gcfg.CookiesConfig{
			MainCookies: []gcfg.CookieEntry{
				{
					Name:    "我的115 微信小程序",
					Enabled: true,
					Cookie:  "UID=89231102_R1_1760012; CID=abc; SEID=def",
				},
				{
					Name:    "我的115 115 Android",
					Enabled: true,
					Cookie:  "UID=89231102_R2_1760013; CID=ghi; SEID=jkl",
				},
			},
		},
	}

	if got := ResolveDefaultStorageID(cfg); got != "我的115" {
		t.Fatalf("ResolveDefaultStorageID(implicit 115) = %q, want %q", got, "我的115")
	}

	// Explicit DefaultStorageID using raw app-suffixed cookie name or UID alias resolves to logical name.
	cfg.Subscription.DefaultStorageID = "我的115 微信小程序"
	if got := ResolveDefaultStorageID(cfg); got != "我的115" {
		t.Fatalf("ResolveDefaultStorageID(alias) = %q, want %q", got, "我的115")
	}

	cfg.Subscription.DefaultStorageID = "uid:89231102"
	if got := ResolveDefaultStorageID(cfg); got != "我的115" {
		t.Fatalf("ResolveDefaultStorageID(uid alias) = %q, want %q", got, "我的115")
	}
}

func TestPrepareSubscriptionIncludesAvailableSourcesAndHexPool(t *testing.T) {
	meta := &fakeMetaProvider{
		details: map[int]*organizer.TMDBSubscriptionDetails{
			880011: {
				Kind:        "movie",
				TMDBID:      880011,
				Title:       "测试电影",
				Year:        2026,
				ReleaseDate: "2026-01-01",
			},
		},
	}
	svc, _ := newTestService(t, meta)
	svc.cfgGetter = func() *gcfg.Config {
		return &gcfg.Config{
			HexPool: gcfg.HexPoolConfig{
				Enabled:   true,
				PoolURL:   "https://pool.example.com",
				NodeToken: "node-token-1",
			},
			Cookies: gcfg.CookiesConfig{
				MainCookies: []gcfg.CookieEntry{
					{
						Name:    "主力115 网页版",
						Enabled: true,
						Cookie:  "UID=10086_R1_1; CID=a; SEID=b",
					},
				},
			},
		}
	}
	svc.SetSourceCatalog(&fakeSourceCatalog{
		sources: []SourceInstanceDescriptor{
			{ID: "tg-1", Name: "TG 资源频道", PluginType: "tg", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch}},
			{ID: "dian-1", Name: "颠影 115", PluginType: "dian115", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch}},
			{ID: "pt-1", Name: "HDHome", PluginType: "pt", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceFeed}},
		},
	})

	prep, err := svc.PrepareSubscription(context.Background(), "movie", 880011)
	if err != nil {
		t.Fatalf("PrepareSubscription: %v", err)
	}
	if prep.DefaultStorageID != "主力115" {
		t.Fatalf("DefaultStorageID = %q, want %q", prep.DefaultStorageID, "主力115")
	}
	if len(prep.AvailableSources) != 4 {
		t.Fatalf("expected 4 available sources (3 plugins + hexpool), got %+v", prep.AvailableSources)
	}
	foundHexPool := false
	for _, src := range prep.AvailableSources {
		if src.ID == "hexpool" && src.PluginType == "hexpool" {
			foundHexPool = true
		}
	}
	if !foundHexPool {
		t.Fatalf("expected hexpool in AvailableSources, got %+v", prep.AvailableSources)
	}
}

func TestSourceIDsControlHexPoolSearchAndReset(t *testing.T) {
	meta := &fakeMetaProvider{
		details: map[int]*organizer.TMDBSubscriptionDetails{
			880021: {
				Kind:          "movie",
				TMDBID:        880021,
				Title:         "星际迷航",
				OriginalTitle: "Star Trek",
				Year:          2025,
				ReleaseDate:   "2025-05-01",
			},
			880022: {
				Kind:          "movie",
				TMDBID:        880022,
				Title:         "沙丘",
				OriginalTitle: "Dune",
				Year:          2024,
				ReleaseDate:   "2024-03-01",
			},
		},
	}
	svc, _ := newTestService(t, meta)
	attachTestStorageCfg(svc)

	hpDel := &fakeHexPoolDelivery{
		fakeDeliveryBackend: &fakeDeliveryBackend{provider: "115"},
		items: []vfsplugin.SourceItem{
			{
				SourceKind: "hexpool_rapid",
				Provider:   "115",
				ExternalID: "1111111111111111111111111111111111111111",
				Title:      "Star.Trek.2025.2160p.WEB-DL.H265.中字.mkv",
				Subtitle:   "星际迷航 中字",
				SHA1:       "1111111111111111111111111111111111111111",
				TMDBID:     880021,
				SizeBytes:  8 * 1024 * 1024 * 1024,
			},
			{
				SourceKind: "hexpool_rapid",
				Provider:   "115",
				ExternalID: "2222222222222222222222222222222222222222",
				Title:      "Dune.2024.2160p.WEB-DL.H265.中字.mkv",
				Subtitle:   "沙丘 中字",
				SHA1:       "2222222222222222222222222222222222222222",
				TMDBID:     880022,
				SizeBytes:  9 * 1024 * 1024 * 1024,
			},
		},
	}
	svc.SetDeliveryBackend(hpDel)
	type countingSourceCatalog struct {
		fakeSourceCatalog
		searchCalls int
	}
	srcSpy := &countingSourceCatalog{
		fakeSourceCatalog: fakeSourceCatalog{
			sources: []SourceInstanceDescriptor{
				{ID: "tg-main", Name: "TG 频道", PluginType: "tg"},
			},
		},
	}
	svc.SetSourceCatalog(&spySearchCatalog{
		sources: srcSpy.sources,
		onSearch: func() {
			srcSpy.searchCalls++
		},
	})

	// 1. Explicit SourceIDs excluding "hexpool" must NOT query HexPool or dispatch pre-ingested HexPool candidates.
	_, _ = svc.IngestSourceItems(context.Background(), "hexpool", []vfsplugin.SourceItem{hpDel.items[0]}, false)
	sub1, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          880021,
		TargetStorageID: "s115",
		SelectionMode:   "smart",
		SourceIDs:       []string{"tg-main"},
	})
	if err != nil {
		t.Fatalf("create sub1: %v", err)
	}
	rep1, err := svc.SearchAndDispatchSubscription(context.Background(), sub1.ID, true)
	if err != nil {
		t.Fatalf("search sub1: %v", err)
	}
	if hpDel.searchCalls != 0 || hpDel.receiveCalls != 0 || rep1.DispatchedUnits != 0 {
		t.Fatalf("expected HexPool skipped when excluded from SourceIDs, got search=%d recv=%d rep=%+v",
			hpDel.searchCalls, hpDel.receiveCalls, rep1)
	}

	// 2. Updating SourceIDs back to empty with HasSourceIDs=true re-enables all sources including HexPool.
	updated, err := svc.UpdateSubscription(sub1.ID, UpdateSubscriptionRequest{
		SourceIDs:    []string{},
		HasSourceIDs: true,
	})
	if err != nil {
		t.Fatalf("UpdateSubscription reset source_ids: %v", err)
	}
	if len(updated.SourceIDs) != 0 {
		t.Fatalf("expected empty SourceIDs after reset, got %+v", updated.SourceIDs)
	}

	// 3. Explicit SourceIDs containing only ["hexpool"] queries HexPool and skips external plugins.
	srcSpy.searchCalls = 0
	sub2, _, err := svc.CreateSubscription(context.Background(), CreateSubscriptionRequest{
		Kind:            "movie",
		TMDBID:          880022,
		TargetStorageID: "s115",
		SelectionMode:   "smart",
		SourceIDs:       []string{"hexpool"},
	})
	if err != nil {
		t.Fatalf("create sub2: %v", err)
	}
	rep2, err := svc.SearchAndDispatchSubscription(context.Background(), sub2.ID, true)
	if err != nil {
		t.Fatalf("search sub2: %v", err)
	}
	if srcSpy.searchCalls != 0 {
		t.Fatalf("expected 0 external source plugin searches when only hexpool is bound, got %d", srcSpy.searchCalls)
	}
	if hpDel.searchCalls != 1 || hpDel.receiveCalls != 1 || rep2.DispatchedUnits != 1 {
		t.Fatalf("expected hexpool search+dispatch when explicitly bound, got search=%d recv=%d rep=%+v",
			hpDel.searchCalls, hpDel.receiveCalls, rep2)
	}
}

type spySearchCatalog struct {
	sources  []SourceInstanceDescriptor
	onSearch func()
}

func (s *spySearchCatalog) ListActiveSources() []SourceInstanceDescriptor { return s.sources }
func (s *spySearchCatalog) SearchSource(_ context.Context, _ string, _ vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error) {
	if s.onSearch != nil {
		s.onSearch()
	}
	return &vfsplugin.SourceItemsResponse{}, nil
}
func (s *spySearchCatalog) FetchSourceFeed(_ context.Context, _ string, _ vfsplugin.SourceFeedRequest) (*vfsplugin.SourceItemsResponse, error) {
	return &vfsplugin.SourceItemsResponse{}, nil
}
func (s *spySearchCatalog) FetchSourcePayload(_ context.Context, _ string, _ vfsplugin.SourcePayloadRequest) (*vfsplugin.SourcePayloadResponse, error) {
	return nil, nil
}
func (s *spySearchCatalog) GetSourceDetail(_ context.Context, _ string, _ vfsplugin.SourceDetailRequest) (*vfsplugin.SourceItem, error) {
	return nil, nil
}
