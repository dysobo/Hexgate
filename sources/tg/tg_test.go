package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

func TestTGPublicChannelParsingAndFeed(t *testing.T) {
	sampleHTML := `<html><body>
<div class="tgme_widget_message_wrap js-widget_message_wrap">
  <div class="tgme_widget_message" data-post="demo_4k/1024">
    <div class="tgme_widget_message_text js-message_text">
      名称：庆余年 第二季 S02E01-E05 2160p HDR10+<br/>
      TMDB: 95555 | 豆瓣: 34937650<br/>
      115网盘: <a href="https://115cdn.com/s/sw3demo888?password=ab12">https://115cdn.com/s/sw3demo888?password=ab12</a><br/>
      夸克网盘: <a href="https://pan.quark.cn/s/9876543210ab">https://pan.quark.cn/s/9876543210ab</a> 提取码: qk99
    </div>
    <time datetime="2026-11-12T08:30:00+00:00"></time>
  </div>
</div>
</body></html>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/demo_4k" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(sampleHTML))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	plug := &TGSourcePlugin{}
	inst, err := plug.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:      "tg-test",
		Name:    "TG Demo",
		Type:    "tg",
		BaseURL: srv.URL,
		Extra:   map[string]any{"channels": "https://t.me/s/demo_4k"},
	})
	if err != nil {
		t.Fatalf("build instance: %v", err)
	}
	res, err := inst.(vfsplugin.SourceFeeder).FetchFeed(context.Background(), vfsplugin.SourceFeedRequest{Limit: 10})
	if err != nil {
		t.Fatalf("fetch feed: %v", err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("expected 2 items (115 + quark), got %d", len(res.Items))
	}
	for _, it := range res.Items {
		if it.TMDBID != 95555 || it.DoubanID != "34937650" {
			t.Fatalf("expected TMDB/Douban extracted, got %+v", it)
		}
		if it.Provider == "115" && it.ReceiveCode != "ab12" {
			t.Fatalf("expected 115 receive_code ab12, got %q", it.ReceiveCode)
		}
	}
}

func TestTGManifestPresetsAndBuildInstance(t *testing.T) {
	plug := &TGSourcePlugin{}
	manifest := plug.Manifest()

	var channelsField, concurrencyField *vfsplugin.SchemaField
	for i := range manifest.ConfigSchema.Fields {
		f := &manifest.ConfigSchema.Fields[i]
		switch f.Key {
		case "channels":
			channelsField = f
		case "concurrency":
			concurrencyField = f
		}
	}
	if channelsField == nil {
		t.Fatalf("expected channels field in manifest")
	}
	if channelsField.Type != "textarea" {
		t.Fatalf("expected channels type textarea, got %q", channelsField.Type)
	}
	if len(channelsField.Presets) < 3 {
		t.Fatalf("expected at least 3 channel presets, got %d", len(channelsField.Presets))
	}
	if def, _ := channelsField.Default.(string); strings.TrimSpace(def) == "" {
		t.Fatalf("expected non-empty default channels")
	}
	if concurrencyField == nil {
		t.Fatalf("expected concurrency field in manifest")
	}

	rawInst, err := plug.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:   "tg-preset",
		Name: "TG Preset",
		Type: "tg",
		Extra: map[string]any{
			"channels":       "custom_ch,Lsp115",
			"channel_preset": "115_focus",
			"concurrency":    99,
		},
	})
	if err != nil {
		t.Fatalf("build preset instance: %v", err)
	}
	tgInst := rawInst.(*tgInstance)
	if tgInst.concurrency != maxConcurrency {
		t.Fatalf("expected concurrency clamped to %d, got %d", maxConcurrency, tgInst.concurrency)
	}
	// custom_ch + 5 preset channels with Lsp115 deduplicated => 6 unique channels
	if len(tgInst.channels) != 6 || tgInst.channels[0] != "custom_ch" {
		t.Fatalf("unexpected merged channels: %v", tgInst.channels)
	}
}

func TestTGConcurrentFetchAndNewestFirstOrdering(t *testing.T) {
	var inFlight atomic.Int32
	var peakInFlight atomic.Int32

	channelTimes := map[string]string{
		"ch1": "2026-12-01T08:00:00+00:00",
		"ch2": "2026-12-05T08:00:00+00:00",
		"ch3": "2026-12-03T08:00:00+00:00",
		"ch4": "2026-12-06T08:00:00+00:00",
		"ch5": "2026-12-02T08:00:00+00:00",
		"ch6": "2026-12-04T08:00:00+00:00",
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := peakInFlight.Load()
			if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		time.Sleep(70 * time.Millisecond)

		ch := strings.TrimPrefix(r.URL.Path, "/")
		ts, ok := channelTimes[ch]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		htmlDoc := fmt.Sprintf(`<html><body>
<div class="tgme_widget_message_wrap">
  <div class="tgme_widget_message" data-post="%s/1">
    <div class="tgme_widget_message_text">
      名称：电影 %s 4K<br/>
      115: <a href="https://115cdn.com/s/%slink?password=1234">https://115cdn.com/s/%slink?password=1234</a>
    </div>
    <time datetime="%s"></time>
  </div>
</div>
</body></html>`, ch, ch, ch, ch, ts)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(htmlDoc))
	}))
	defer srv.Close()

	plug := &TGSourcePlugin{}
	inst, err := plug.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:      "tg-concurrent",
		Name:    "TG Concurrent",
		Type:    "tg",
		BaseURL: srv.URL,
		Extra: map[string]any{
			"channels":    "ch1,ch2,ch3,ch4,ch5,ch6",
			"concurrency": 3,
		},
	})
	if err != nil {
		t.Fatalf("build instance: %v", err)
	}

	start := time.Now()
	res, err := inst.(vfsplugin.SourceFeeder).FetchFeed(context.Background(), vfsplugin.SourceFeedRequest{Limit: 4})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("fetch feed: %v", err)
	}

	if peak := peakInFlight.Load(); peak < 2 || peak > 3 {
		t.Fatalf("expected bounded concurrency in [2,3], got peak=%d", peak)
	}
	// Serial would take >= 420ms; with 3 workers, 6 channels take ~140ms.
	if elapsed >= 360*time.Millisecond {
		t.Fatalf("expected concurrent fetch faster than serial, elapsed=%v", elapsed)
	}
	if len(res.Items) != 4 {
		t.Fatalf("expected 4 items after limit, got %d", len(res.Items))
	}
	wantTitles := []string{"电影 ch4 4K", "电影 ch2 4K", "电影 ch6 4K", "电影 ch3 4K"}
	for idx, want := range wantTitles {
		if res.Items[idx].Title != want {
			t.Fatalf("item[%d] expected %q (newest first), got %q", idx, want, res.Items[idx].Title)
		}
	}
}

func TestTGDiagnoseConcurrentAndEmptyPreviewDetection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "ok1", "ok2", "ok3", "ok4":
			_, _ = w.Write([]byte(`<html><body>
<div class="tgme_widget_message_wrap">
  <div class="tgme_widget_message" data-post="ok/1">
    <div class="tgme_widget_message_text">片名：测试<br/>https://115.com/s/sw123456</div>
    <time datetime="2026-12-09T00:00:00+00:00"></time>
  </div>
</div>
</body></html>`))
		case "empty_preview":
			_, _ = w.Write([]byte(`<html><body><div class="tgme_page_extra">Preview disabled</div></body></html>`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	plug := &TGSourcePlugin{}
	inst, err := plug.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:      "tg-diag",
		Name:    "TG Diag",
		Type:    "tg",
		BaseURL: srv.URL,
		Extra: map[string]any{
			"channels":    "ok1,empty_preview,ok2,broken,ok3,ok4",
			"concurrency": 4,
		},
	})
	if err != nil {
		t.Fatalf("build instance: %v", err)
	}

	diag, err := inst.(vfsplugin.SourceDiagnoser).DiagnoseSource(context.Background())
	if err != nil {
		t.Fatalf("diagnose: %v", err)
	}
	if !diag.OK {
		t.Fatalf("expected overall diagnose OK=true, got %+v", diag)
	}
	if len(diag.Checks) != 6 {
		t.Fatalf("expected all 6 channels probed (up to maxDiagnoseChannels=8), got %d", len(diag.Checks))
	}
	if diag.Checks[0].Name != "ok1" || !diag.Checks[0].OK {
		t.Fatalf("expected ok1 OK, got %+v", diag.Checks[0])
	}
	if diag.Checks[1].Name != "empty_preview" || diag.Checks[1].OK {
		t.Fatalf("expected empty_preview OK=false, got %+v", diag.Checks[1])
	}
	if diag.Checks[3].Name != "broken" || diag.Checks[3].OK {
		t.Fatalf("expected broken OK=false, got %+v", diag.Checks[3])
	}
	if diag.SampleCount != 4 {
		t.Fatalf("expected 4 total samples, got %d", diag.SampleCount)
	}
}

func TestParseChannelTargetsPublicPrivateAndDedup(t *testing.T) {
	raw := strings.Join([]string{
		"Lsp115",
		"@Lsp115",
		"https://t.me/s/lsp115",
		"https://t.me/Lsp115/99",
		"https://t.me/+AbCdEf123",
		"https://t.me/joinchat/AbCdEf123",
		"+AbCdEf123",
		"-1001234567890",
		"https://t.me/c/1234567890/55",
		"id:1234567890",
	}, "\n")

	targets := parseChannelTargets(raw)
	if len(targets) != 3 {
		t.Fatalf("expected 3 deduplicated targets, got %d: %+v", len(targets), targets)
	}
	if targets[0].Kind != channelKindPublic || targets[0].Username != "Lsp115" || targets[0].RequiresLogin() {
		t.Fatalf("unexpected public target: %+v", targets[0])
	}
	if targets[1].Kind != channelKindInvite || targets[1].Invite != "AbCdEf123" || !targets[1].RequiresLogin() {
		t.Fatalf("unexpected invite target: %+v", targets[1])
	}
	if targets[2].Kind != channelKindID || targets[2].ChannelID != 1234567890 || targets[2].Display != "-1001234567890" || !targets[2].RequiresLogin() {
		t.Fatalf("unexpected numeric id target: %+v", targets[2])
	}
}

func TestParseMTProtoMessagesEntitiesAndInlineButtons(t *testing.T) {
	msgs := []*tg.Message{
		{
			ID:      88,
			Date:    1765000000,
			Message: "片名：沙丘2 2160p Remux\nTMDB: 693134 | IMDb: tt15239678\n点击夸克转存 提取码: ab99",
			Entities: []tg.MessageEntityClass{
				&tg.MessageEntityTextURL{
					Offset: 0,
					Length: 4,
					URL:    "https://pan.quark.cn/s/abcdef123456",
				},
			},
			ReplyMarkup: &tg.ReplyInlineMarkup{
				Rows: []tg.KeyboardInlineButtonRow{
					{
						Buttons: []tg.KeyboardInlineButton{
							{
								Text: "115网盘直达",
								Type: &tg.InlineButtonTypeURL{
									URL: "https://115cdn.com/s/sw998877?password=p115",
								},
							},
						},
					},
				},
			},
		},
	}

	items := parseMTProtoMessages("私密4K频道", "", 1234567890, msgs)
	if len(items) != 2 {
		t.Fatalf("expected 2 items from entity + inline button, got %d: %+v", len(items), items)
	}
	for _, it := range items {
		if it.DetailURL != "https://t.me/c/1234567890/88" {
			t.Fatalf("expected private t.me/c detail url, got %q", it.DetailURL)
		}
		if it.TMDBID != 693134 || it.IMDbID != "tt15239678" {
			t.Fatalf("expected metadata extracted, got %+v", it)
		}
		if it.Provider == "115" && it.ReceiveCode != "p115" {
			t.Fatalf("expected 115 password p115, got %q", it.ReceiveCode)
		}
	}
}

func TestTGBuildInstanceLoginValidationAndManifest(t *testing.T) {
	plug := &TGSourcePlugin{}
	manifest := plug.Manifest()
	if len(manifest.AuthFlows) == 0 || manifest.AuthFlows[0].ID != "qr_login" {
		t.Fatalf("expected qr_login auth flow in manifest, got %+v", manifest.AuthFlows)
	}
	if len(manifest.Actions) == 0 || manifest.Actions[0].ID != "list_channels" {
		t.Fatalf("expected list_channels action in manifest, got %+v", manifest.Actions)
	}

	// Private channel without login session should fail cleanly.
	if _, err := plug.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:    "tg-priv-no-auth",
		Name:  "Private No Auth",
		Type:  "tg",
		Extra: map[string]any{"channels": "https://t.me/+PrivateInvite"},
	}); err == nil {
		t.Fatalf("expected error when configuring private channel without login session")
	}

	// mtproto mode without session should fail cleanly.
	if _, err := plug.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:    "tg-mt-no-auth",
		Name:  "MTProto No Auth",
		Type:  "tg",
		Extra: map[string]any{"channels": "Lsp115", "fetch_mode": "mtproto"},
	}); err == nil {
		t.Fatalf("expected error when fetch_mode=mtproto without login session")
	}

	// Valid session + API ID/Hash should build cleanly and close cleanly.
	token := encodeSessionToken([]byte(`{"Version":1,"Data":{"DC":2}}`))
	inst, err := plug.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:    "tg-priv-ok",
		Name:  "Private OK",
		Type:  "tg",
		Token: token,
		Extra: map[string]any{
			"channels":                "Lsp115,https://t.me/+PrivateInvite,-1001234567890",
			"api_id":                  123456,
			"api_hash":                "0123456789abcdef0123456789abcdef",
			"fetch_mode":              "auto",
			"proxy_url":               "http://127.0.0.1:7890",
			"enable_realtime_monitor": false,
		},
	})
	if err != nil {
		t.Fatalf("expected valid mtproto instance build, got err: %v", err)
	}
	tgInst := inst.(*tgInstance)
	if tgInst.mtproto == nil {
		t.Fatalf("expected non-nil mtproto manager")
	}
	if err := tgInst.Close(); err != nil {
		t.Fatalf("close instance: %v", err)
	}

	// Proxy dialer checks.
	if dialer, err := buildMTProtoDialer("http://127.0.0.1:7890"); err != nil || dialer == nil {
		t.Fatalf("expected valid http proxy dialer, err=%v", err)
	}
	if dialer, err := buildMTProtoDialer("socks5://127.0.0.1:7891"); err != nil || dialer == nil {
		t.Fatalf("expected valid socks5 proxy dialer, err=%v", err)
	}
	if _, err := buildMTProtoDialer("ftp://127.0.0.1:21"); err == nil {
		t.Fatalf("expected unsupported proxy scheme error")
	}
}

func TestHistoryIndexStoreSearchAndVariants(t *testing.T) {
	store, err := openHistoryIndex(t.TempDir())
	if err != nil {
		t.Fatalf("openHistoryIndex: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	items := []vfsplugin.SourceItem{
		{
			ExternalID:  "ext-qy-1",
			SourceKind:  "cloud_share",
			Provider:    "115",
			Title:       "庆余年 第一季+第二季 4K HDR 合集",
			Subtitle:    "全集无删减 · tg:@Lsp115",
			DetailURL:   "https://t.me/Lsp115/501",
			DownloadURL: "https://115.com/s/qy4k001",
			ReceiveCode: "qyn1",
			TMDBID:      95914,
			IMDbID:      "tt11398916",
			PublishedAt: 1700000100,
		},
		{
			ExternalID:  "ext-st-1",
			SourceKind:  "cloud_share",
			Provider:    "quark",
			Title:       "三体 (2023) 4K 杜比视界",
			Subtitle:    "全30集 · tg:@Quark_Movies",
			DetailURL:   "https://t.me/Quark_Movies/205",
			DownloadURL: "https://pan.quark.cn/s/santi2023",
			DoubanID:    "26647087",
			PublishedAt: 1690000100,
		},
	}

	inserted, err := store.UpsertItems(ctx, "public:lsp115", "Lsp115", items[:1])
	if err != nil || inserted != 1 {
		t.Fatalf("expected 1 inserted, got %d, err=%v", inserted, err)
	}
	inserted, err = store.UpsertItems(ctx, "public:quark_movies", "Quark_Movies", items[1:])
	if err != nil || inserted != 1 {
		t.Fatalf("expected 1 inserted for quark, got %d, err=%v", inserted, err)
	}
	// Re-upserting same external_id must report 0 new inserts.
	inserted, err = store.UpsertItems(ctx, "public:lsp115", "Lsp115", items[:1])
	if err != nil || inserted != 0 {
		t.Fatalf("expected 0 new inserts on duplicate upsert, got %d, err=%v", inserted, err)
	}

	// Subtitle/colon query variant should still match historical item.
	hits, err := store.Search(ctx, historySearchOptions{
		Query:       "庆余年：第二季",
		ChannelKeys: []string{"public:lsp115"},
		Limit:       10,
	})
	if err != nil || len(hits) != 1 || hits[0].ExternalID != "ext-qy-1" {
		t.Fatalf("expected subtitle variant match ext-qy-1, got %+v, err=%v", hits, err)
	}

	// Season/episode suffix query should match across all channels when IncludeAllChannels is enabled.
	hits, err = store.Search(ctx, historySearchOptions{
		Query:              "三体 S01E05",
		ChannelKeys:        []string{"public:lsp115"},
		IncludeAllChannels: true,
		Limit:              10,
	})
	if err != nil || len(hits) != 1 || hits[0].ExternalID != "ext-st-1" {
		t.Fatalf("expected global local match ext-st-1, got %+v, err=%v", hits, err)
	}

	// Structured Douban/TMDB ID match should work even with empty query.
	hits, err = store.Search(ctx, historySearchOptions{
		TMDBID:             95914,
		IncludeAllChannels: true,
		Limit:              10,
	})
	if err != nil || len(hits) != 1 || hits[0].ExternalID != "ext-qy-1" {
		t.Fatalf("expected TMDB match ext-qy-1, got %+v, err=%v", hits, err)
	}

	// Provider filter should restrict results.
	hits, err = store.Search(ctx, historySearchOptions{
		Query:              "三体",
		Providers:          []string{"115"},
		IncludeAllChannels: true,
		Limit:              10,
	})
	if err != nil || len(hits) != 0 {
		t.Fatalf("expected 0 hits when filtered to provider=115, got %+v, err=%v", hits, err)
	}

	stats, err := store.Stats(ctx, nil)
	if err != nil || stats.TotalItems != 2 || stats.TotalChannels != 2 {
		t.Fatalf("unexpected stats: %+v, err=%v", stats, err)
	}
	if stats.ProviderCounts["115"] != 1 || stats.ProviderCounts["quark"] != 1 {
		t.Fatalf("unexpected provider counts: %+v", stats.ProviderCounts)
	}

	removed, err := store.Clear(ctx, []string{"public:lsp115"})
	if err != nil || removed != 1 {
		t.Fatalf("expected 1 removed, got %d, err=%v", removed, err)
	}
}

func TestWebSearchPaginationFallbackAndLocalCache(t *testing.T) {
	var seenQueries []string
	var seenBefores []string
	var reqMu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		before := r.URL.Query().Get("before")
		reqMu.Lock()
		seenQueries = append(seenQueries, q)
		seenBefores = append(seenBefores, before)
		reqMu.Unlock()

		// Simulate Telegram web search returning 0 results for subtitle query "漫长的季节：导演剪辑版",
		// then returning 2 paginated pages for the cleaned main title "漫长的季节".
		if strings.Contains(q, "：") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<div class="tgme_channel_history"></div>`))
			return
		}
		if before == "" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`
<a class="tme_messages_more" data-before="100" href="/s/OldDrama?q=test&before=100">Load more</a>
<div class="tgme_widget_message_wrap">
  <div class="tgme_widget_message" data-post="OldDrama/120">
    <div class="tgme_widget_message_text">漫长的季节 最新补档<br/>https://115.com/s/new120</div>
    <time datetime="2026-04-01T10:00:00+00:00"></time>
  </div>
</div>`))
			return
		}
		if before == "100" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`
<div class="tgme_widget_message_wrap">
  <div class="tgme_widget_message" data-post="OldDrama/42">
    <div class="tgme_widget_message_text">漫长的季节 2023 4K 珍藏合集<br/>https://115.com/s/old042 提取码：ab12</div>
    <time datetime="2023-05-01T10:00:00+00:00"></time>
  </div>
</div>`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	plug := &TGSourcePlugin{}
	plug.SetStateDir(t.TempDir())
	defer func() {
		if plug.historyStore != nil {
			_ = plug.historyStore.Close()
		}
	}()

	rawInst, err := plug.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:      "tg-deep-search",
		Name:    "TG Deep Search",
		Type:    "tg",
		BaseURL: srv.URL,
		Extra: map[string]any{
			"channels":             "OldDrama",
			"search_pages":         2,
			"enable_history_index": true,
		},
	})
	if err != nil {
		t.Fatalf("BuildInstance: %v", err)
	}
	inst := rawInst.(*tgInstance)
	defer inst.Close()

	res, err := inst.SearchSources(context.Background(), vfsplugin.SourceSearchRequest{
		Query: "漫长的季节：导演剪辑版",
		Limit: 20,
	})
	if err != nil {
		t.Fatalf("SearchSources: %v", err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("expected 2 items across cleaned fallback + 2 pages, got %d: %+v", len(res.Items), res.Items)
	}
	if res.Items[0].DownloadURL != "https://115.com/s/new120" || res.Items[1].DownloadURL != "https://115.com/s/old042" {
		t.Fatalf("unexpected item ordering/urls: %+v", res.Items)
	}

	// Shut down remote mock server; local SQLite history index must still serve historical matches!
	srv.Close()
	cachedRes, err := inst.SearchSources(context.Background(), vfsplugin.SourceSearchRequest{
		Query: "漫长的季节",
		Limit: 20,
	})
	if err != nil {
		t.Fatalf("expected local history index fallback when remote is down, got err: %v", err)
	}
	if len(cachedRes.Items) != 2 {
		t.Fatalf("expected 2 cached historical items from SQLite, got %d", len(cachedRes.Items))
	}
}

func TestBackfillResumeAndActions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		before := r.URL.Query().Get("before")
		switch before {
		case "":
			_, _ = w.Write([]byte(`
<a class="tme_messages_more" data-before="30" href="/s/ArchiveChan?before=30">Older</a>
<div class="tgme_widget_message_wrap"><div class="tgme_widget_message" data-post="ArchiveChan/30">
  <div class="tgme_widget_message_text">黑客帝国3 4K<br/>https://115.com/s/m3</div>
  <time datetime="2026-03-01T00:00:00+00:00"></time>
</div></div>`))
		case "30":
			_, _ = w.Write([]byte(`
<a class="tme_messages_more" data-before="20" href="/s/ArchiveChan?before=20">Older</a>
<div class="tgme_widget_message_wrap"><div class="tgme_widget_message" data-post="ArchiveChan/20">
  <div class="tgme_widget_message_text">黑客帝国2 重装上阵 4K<br/>https://115.com/s/m2</div>
  <time datetime="2025-03-01T00:00:00+00:00"></time>
</div></div>`))
		case "20":
			_, _ = w.Write([]byte(`
<div class="tgme_widget_message_wrap"><div class="tgme_widget_message" data-post="ArchiveChan/10">
  <div class="tgme_widget_message_text">黑客帝国1 1999 4K 原盘<br/>https://115.com/s/m1</div>
  <time datetime="2024-03-01T00:00:00+00:00"></time>
</div></div>`))
		default:
			_, _ = w.Write([]byte(`<div class="tgme_channel_history"></div>`))
		}
	}))
	defer srv.Close()

	plug := &TGSourcePlugin{}
	plug.SetStateDir(t.TempDir())
	defer func() {
		if plug.historyStore != nil {
			_ = plug.historyStore.Close()
		}
	}()

	// Verify manifest exposes history actions and fields.
	manifest := plug.Manifest()
	actionIDs := map[string]bool{}
	for _, a := range manifest.Actions {
		actionIDs[a.ID] = true
	}
	for _, want := range []string{"list_channels", "history_status", "start_backfill", "stop_backfill", "clear_history", "realtime_status"} {
		if !actionIDs[want] {
			t.Fatalf("manifest missing action %q", want)
		}
	}

	rawInst, err := plug.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:      "tg-backfill",
		Name:    "TG Backfill",
		Type:    "tg",
		BaseURL: srv.URL,
		Extra: map[string]any{
			"channels":             "ArchiveChan",
			"enable_history_index": true,
		},
	})
	if err != nil {
		t.Fatalf("BuildInstance: %v", err)
	}
	inst := rawInst.(*tgInstance)
	inst.backfillDelay = 0
	defer inst.Close()

	ctx := context.Background()
	waitBackfill := func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if !inst.backfill.Snapshot().Running {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("backfill did not finish within timeout")
	}

	// Pass 1: backfill 1 page only.
	resp, err := inst.ExecuteAction(ctx, "start_backfill", map[string]any{"max_pages": 1})
	if err != nil || !resp.OK {
		t.Fatalf("start_backfill pass 1 failed: %v, resp=%+v", err, resp)
	}
	waitBackfill()

	stats, err := inst.history.Stats(ctx, nil)
	if err != nil || stats.TotalItems != 1 {
		t.Fatalf("expected 1 indexed item after 1 page, got %+v, err=%v", stats, err)
	}
	cur, ok, err := inst.history.GetCursor(ctx, "public:archivechan")
	if err != nil || !ok || cur.OldestMsgID != 30 || cur.Exhausted {
		t.Fatalf("unexpected cursor after pass 1: %+v, ok=%v, err=%v", cur, ok, err)
	}

	// Pass 2: resume from cursor (before=30 -> before=20 -> exhausted).
	resp, err = inst.ExecuteAction(ctx, "start_backfill", map[string]any{"max_pages": 5, "reset": false})
	if err != nil || !resp.OK {
		t.Fatalf("start_backfill pass 2 failed: %v", err)
	}
	waitBackfill()

	statusResp, err := inst.ExecuteAction(ctx, "history_status", nil)
	if err != nil || !statusResp.OK {
		t.Fatalf("history_status failed: %v", err)
	}
	stats, err = inst.history.Stats(ctx, nil)
	if err != nil || stats.TotalItems != 3 {
		t.Fatalf("expected 3 indexed items after resume backfill, got %+v, err=%v", stats, err)
	}
	cur, ok, err = inst.history.GetCursor(ctx, "public:archivechan")
	if err != nil || !ok || !cur.Exhausted || cur.OldestMsgID != 10 {
		t.Fatalf("expected exhausted cursor at msg 10, got %+v, ok=%v, err=%v", cur, ok, err)
	}

	// Verify clear_history removes records and resets cursors.
	clearResp, err := inst.ExecuteAction(ctx, "clear_history", nil)
	if err != nil || !clearResp.OK {
		t.Fatalf("clear_history failed: %v", err)
	}
	stats, err = inst.history.Stats(ctx, nil)
	if err != nil || stats.TotalItems != 0 {
		t.Fatalf("expected 0 items after clear_history, got %+v, err=%v", stats, err)
	}

	// Legacy alias backfill_history should remain accepted for cached frontends.
	aliasResp, err := inst.ExecuteAction(ctx, "backfill_history", map[string]any{"max_pages": 1})
	if err != nil || !aliasResp.OK {
		t.Fatalf("backfill_history alias failed: %v, resp=%+v", err, aliasResp)
	}
	waitBackfill()
	stats, err = inst.history.Stats(ctx, nil)
	if err != nil || stats.TotalItems != 1 {
		t.Fatalf("expected 1 indexed item via backfill_history alias, got %+v, err=%v", stats, err)
	}
}

func TestRealtimeMonitorCaptureScopeHistoryAndFeedPriority(t *testing.T) {
	store, err := openHistoryIndex(t.TempDir())
	if err != nil {
		t.Fatalf("openHistoryIndex: %v", err)
	}
	defer store.Close()

	targets := parseChannelTargets("Lsp115,-100888999")
	rm := newRealtimeMonitor(true, realtimeScopeConfigured, targets, store)
	rm.setState("connected", "")
	rm.setTrackedCount(2)

	ctx := context.Background()
	entities := tg.Entities{
		Channels: map[int64]*tg.Channel{
			10001:  {ID: 10001, Username: "Lsp115", Title: "115主力频道"},
			888999: {ID: 888999, Title: "私密4K群"},
			777777: {ID: 777777, Username: "OtherChan", Title: "未配置频道"},
		},
	}

	// 1. Private 1-on-1 user message must be ignored.
	dmMsg := &tg.Message{
		ID:      1,
		Date:    1770000100,
		PeerID:  &tg.PeerUser{UserID: 42},
		Message: "私聊资源 https://115.com/s/dm001",
	}
	if n := rm.HandleTGMessage(ctx, entities, dmMsg, false, nil); n != 0 {
		t.Fatalf("expected 0 items for 1-on-1 user message, got %d", n)
	}

	// 2. Unconfigured channel must be ignored under realtimeScopeConfigured.
	otherMsg := &tg.Message{
		ID:      2,
		Date:    1770000200,
		PeerID:  &tg.PeerChannel{ChannelID: 777777},
		Message: "别的频道 https://115.com/s/other002",
	}
	if n := rm.HandleTGMessage(ctx, entities, otherMsg, false, nil); n != 0 {
		t.Fatalf("expected 0 items for unconfigured channel in configured scope, got %d", n)
	}

	// 3. Configured public channel new message should be captured and persisted immediately.
	pubMsg := &tg.Message{
		ID:      101,
		Date:    1770000300,
		PeerID:  &tg.PeerChannel{ChannelID: 10001},
		Message: "流浪地球3 4K IMAX\nTMDB: 123456\nhttps://115.com/s/ldq3001 提取码：k9x2",
	}
	if n := rm.HandleTGMessage(ctx, entities, pubMsg, false, nil); n != 1 {
		t.Fatalf("expected 1 captured item from configured public channel, got %d", n)
	}

	// 4. Configured private channel edited message (link added on edit) with inline button should be captured.
	privEditMsg := &tg.Message{
		ID:      202,
		Date:    1770000400,
		PeerID:  &tg.PeerChannel{ChannelID: 888999},
		Message: "封神第二部 4K 杜比视界（编辑补链）",
		ReplyMarkup: &tg.ReplyInlineMarkup{
			Rows: []tg.KeyboardInlineButtonRow{
				{
					Buttons: []tg.KeyboardInlineButton{
						{Text: "夸克秒存", Type: &tg.InlineButtonTypeURL{URL: "https://pan.quark.cn/s/fs2026"}},
					},
				},
			},
		},
	}
	if n := rm.HandleTGMessage(ctx, entities, privEditMsg, true, nil); n != 1 {
		t.Fatalf("expected 1 captured item from private edited message, got %d", n)
	}

	// Verify immediate persistence into local SQLite history index.
	histHits, err := store.Search(ctx, historySearchOptions{
		Query:              "流浪地球3",
		IncludeAllChannels: true,
		Limit:              10,
	})
	if err != nil || len(histHits) != 1 || histHits[0].ReceiveCode != "k9x2" {
		t.Fatalf("expected realtime item immediately searchable in history index, got %+v, err=%v", histHits, err)
	}

	// Verify status snapshot & recent events.
	snap := rm.Snapshot()
	if snap.CapturedMessages != 2 || snap.CapturedItems != 2 || snap.BufferedItems != 2 {
		t.Fatalf("unexpected realtime snapshot: %+v", snap)
	}
	if len(snap.RecentEvents) != 2 || !snap.RecentEvents[0].IsEdit || snap.RecentEvents[0].Provider != "quark" {
		t.Fatalf("unexpected recent events: %+v", snap.RecentEvents)
	}

	// Verify FetchFeed merges realtime buffered items ahead of older web items (and survives web failures).
	failingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer failingSrv.Close()

	inst := &tgInstance{
		baseURL:     failingSrv.URL,
		targets:     parseChannelTargets("Lsp115"),
		fetchMode:   "web",
		concurrency: 2,
		client:      failingSrv.Client(),
		history:     store,
		realtime:    rm,
	}
	feedRes, err := inst.FetchFeed(ctx, vfsplugin.SourceFeedRequest{Limit: 10})
	if err != nil {
		t.Fatalf("expected FetchFeed to return buffered realtime items even when web fails, got err: %v", err)
	}
	if len(feedRes.Items) != 2 || feedRes.Items[0].Provider != "quark" || feedRes.Items[1].Provider != "115" {
		t.Fatalf("unexpected feed merge result: %+v", feedRes.Items)
	}

	// Verify realtime_status action works.
	actResp, err := inst.ExecuteAction(ctx, "realtime_status", nil)
	if err != nil || !actResp.OK {
		t.Fatalf("realtime_status action failed: %v, resp=%+v", err, actResp)
	}

	// Verify all_joined scope captures unconfigured channels too.
	rmAll := newRealtimeMonitor(true, realtimeScopeAllJoined, targets, store)
	if n := rmAll.HandleTGMessage(ctx, entities, otherMsg, false, nil); n != 1 {
		t.Fatalf("expected 1 captured item in all_joined scope, got %d", n)
	}
}

func TestProxyParsingValidationAndDiagnoseVisibility(t *testing.T) {
	// Missing scheme should fail loudly instead of silently falling back to direct.
	plugin := &TGSourcePlugin{}
	_, err := plugin.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:   "tg-bad-proxy",
		Name: "TG",
		Type: "tg",
		Extra: map[string]any{
			"channels":  "Lsp115",
			"proxy_url": "192.168.1.2:7890",
		},
	})
	if err == nil || !strings.Contains(err.Error(), "代理地址格式无效") {
		t.Fatalf("expected explicit proxy format error for schemeless proxy, got: %v", err)
	}

	// socks5h:// should work for both HTTP transport and MTProto dialer.
	rpSocks5h, err := parseProxyConfig("socks5h://user:secret@192.168.1.2:7891", "system")
	if err != nil {
		t.Fatalf("parseProxyConfig socks5h failed: %v", err)
	}
	if got := rpSocks5h.Summary(); got != "系统代理 socks5h://192.168.1.2:7891" {
		t.Fatalf("expected masked system proxy summary without credentials, got %q", got)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if err := applyProxyToTransport(tr, rpSocks5h); err != nil {
		t.Fatalf("applyProxyToTransport socks5h failed: %v", err)
	}
	if tr.Proxy != nil || tr.DialContext == nil {
		t.Fatalf("expected socks5h to configure custom DialContext and clear HTTP Proxy")
	}
	if dialFn, err := buildMTProtoDialer("socks5h://192.168.1.2:7891"); err != nil || dialFn == nil {
		t.Fatalf("expected buildMTProtoDialer to accept socks5h, got dialFn=%v err=%v", dialFn, err)
	}

	// direct keyword disables proxy even if env vars exist.
	rpDirect, err := parseProxyConfig("direct", "direct")
	if err != nil || !rpDirect.directOnly || rpDirect.Summary() != "强制直连" {
		t.Fatalf("unexpected direct proxy config: %+v err=%v", rpDirect, err)
	}
	trDirect := http.DefaultTransport.(*http.Transport).Clone()
	if err := applyProxyToTransport(trDirect, rpDirect); err != nil {
		t.Fatalf("applyProxyToTransport direct failed: %v", err)
	}
	if trDirect.Proxy != nil {
		t.Fatalf("expected direct proxy to clear Transport.Proxy")
	}

	// DiagnoseSource should report effective proxy source on both failure and success.
	failingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer failingSrv.Close()

	instAny, err := plugin.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:      "tg-diag-proxy",
		Name:    "TG",
		Type:    "tg",
		BaseURL: failingSrv.URL,
		Extra: map[string]any{
			"channels":      "Lsp115",
			"proxy_url":     "direct",
			"_proxy_source": "direct",
		},
	})
	if err != nil {
		t.Fatalf("BuildInstance direct failed: %v", err)
	}
	if closer, ok := instAny.(interface{ Close() error }); ok {
		defer closer.Close()
	}
	diag, err := instAny.(vfsplugin.SourceDiagnoser).DiagnoseSource(context.Background())
	if err != nil {
		t.Fatalf("DiagnoseSource error: %v", err)
	}
	if diag.OK || !strings.Contains(diag.Message, "强制直连") {
		t.Fatalf("expected failure DiagnoseSource message to show proxy mode, got: %+v", diag)
	}
}

func TestMTProtoRetryMiddleware(t *testing.T) {
	t.Run("retries transient 500 RPC_CALL_FAIL then succeeds", func(t *testing.T) {
		var attempts atomic.Int32
		mw := newMTProtoRetryMiddleware(3, time.Millisecond)
		inv := mw.Handle(telegram.InvokeFunc(func(_ context.Context, _ bin.Encoder, _ bin.Decoder) error {
			n := attempts.Add(1)
			if n <= 2 {
				return fmt.Errorf("rpcDoRequest: %w", tgerr.New(500, "RPC_CALL_FAIL"))
			}
			return nil
		}))
		if err := inv.Invoke(context.Background(), nil, nil); err != nil {
			t.Fatalf("expected success after 2 retries, got err: %v", err)
		}
		if got := attempts.Load(); got != 3 {
			t.Fatalf("expected 3 attempts, got %d", got)
		}
	})

	t.Run("does not retry non-5xx or long flood wait", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"401 auth", tgerr.New(401, "AUTH_KEY_UNREGISTERED")},
			{"400 bad request", tgerr.New(400, "PEER_ID_INVALID")},
			{"long flood wait", tgerr.New(420, "FLOOD_WAIT_30")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var attempts atomic.Int32
				mw := newMTProtoRetryMiddleware(3, time.Millisecond)
				inv := mw.Handle(telegram.InvokeFunc(func(_ context.Context, _ bin.Encoder, _ bin.Decoder) error {
					attempts.Add(1)
					return tc.err
				}))
				if err := inv.Invoke(context.Background(), nil, nil); err == nil {
					t.Fatalf("expected error %v, got nil", tc.err)
				}
				if got := attempts.Load(); got != 1 {
					t.Fatalf("expected 1 attempt without retry, got %d", got)
				}
			})
		}
	})

	t.Run("stops promptly on context cancellation during backoff", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var attempts atomic.Int32
		mw := newMTProtoRetryMiddleware(3, 5*time.Second)
		inv := mw.Handle(telegram.InvokeFunc(func(_ context.Context, _ bin.Encoder, _ bin.Decoder) error {
			attempts.Add(1)
			cancel()
			return tgerr.New(500, "RPC_CALL_FAIL")
		}))
		err := inv.Invoke(ctx, nil, nil)
		if err == nil {
			t.Fatalf("expected error on canceled context")
		}
		if got := attempts.Load(); got != 1 {
			t.Fatalf("expected 1 attempt before cancel, got %d", got)
		}
	})
}

func mockTGDialogsClient(t *testing.T, handler func(req *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error)) *tg.Client {
	t.Helper()
	return tg.NewClient(telegram.InvokeFunc(func(_ context.Context, input bin.Encoder, output bin.Decoder) error {
		req, ok := input.(*tg.MessagesGetDialogsRequest)
		if !ok {
			t.Fatalf("unexpected RPC request type %T", input)
		}
		res, err := handler(req)
		if err != nil {
			return err
		}
		box, ok := output.(*tg.MessagesDialogsBox)
		if !ok {
			t.Fatalf("unexpected RPC output type %T", output)
		}
		box.Dialogs = res
		return nil
	}))
}

func TestFetchJoinedChannelsPaginationAndCursor(t *testing.T) {
	// Build a full page (50 dialogs) for folder 0 page 0:
	// - Dialog 0: Channel 1001 whose TopMessage ID=42 has Date=1999999999 (colliding msg ID)
	// - Dialogs 1..48: Private user chats
	// - Dialog 49 (page tail): Private user 90099 whose TopMessage ID=42 is a *tg.MessageService with Date=1700000100
	var page0Dialogs []tg.DialogClass
	var page0Users []tg.UserClass
	var page0Messages []tg.MessageClass

	page0Dialogs = append(page0Dialogs, &tg.Dialog{
		Peer:       &tg.PeerChannel{ChannelID: 1001},
		TopMessage: 42,
		Pts:        10,
	})
	page0Messages = append(page0Messages, &tg.Message{
		ID:     42,
		PeerID: &tg.PeerChannel{ChannelID: 1001},
		Date:   1999999999,
	})
	for i := 1; i <= 48; i++ {
		uid := int64(90000 + i)
		page0Dialogs = append(page0Dialogs, &tg.Dialog{
			Peer:       &tg.PeerUser{UserID: uid},
			TopMessage: 100 + i,
		})
		page0Users = append(page0Users, &tg.User{ID: uid, AccessHash: uid * 10})
		page0Messages = append(page0Messages, &tg.Message{
			ID:     100 + i,
			PeerID: &tg.PeerUser{UserID: uid},
			Date:   1700001000 - i,
		})
	}
	page0Dialogs = append(page0Dialogs, &tg.Dialog{
		Peer:       &tg.PeerUser{UserID: 90099},
		TopMessage: 42,
	})
	page0Users = append(page0Users, &tg.User{ID: 90099, AccessHash: 999888})
	page0Messages = append(page0Messages, &tg.MessageService{
		ID:     42,
		PeerID: &tg.PeerUser{UserID: 90099},
		Date:   1700000100,
	})

	var gotPage1Req *tg.MessagesGetDialogsRequest
	api := mockTGDialogsClient(t, func(req *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
		folderID, hasFolder := req.GetFolderID()
		if !hasFolder {
			t.Fatalf("expected FolderID flag to be set on MessagesGetDialogsRequest")
		}
		switch {
		case folderID == 0 && req.OffsetID == 0:
			return &tg.MessagesDialogsSlice{
				Count:    51,
				Dialogs:  page0Dialogs,
				Messages: page0Messages,
				Chats: []tg.ChatClass{
					&tg.Channel{ID: 1001, AccessHash: 111, Title: "Main Public", Username: "main_pub", Broadcast: true},
				},
				Users: page0Users,
			}, nil
		case folderID == 0 && req.OffsetID == 42:
			cp := *req
			gotPage1Req = &cp
			return &tg.MessagesDialogsSlice{
				Count: 51,
				Dialogs: []tg.DialogClass{
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 1002}, TopMessage: 5, Pts: 2},
				},
				Messages: []tg.MessageClass{
					&tg.Message{ID: 5, PeerID: &tg.PeerChannel{ChannelID: 1002}, Date: 1699999000},
				},
				Chats: []tg.ChatClass{
					&tg.Channel{ID: 1002, AccessHash: 222, Title: "Main Private", Broadcast: true},
				},
			}, nil
		case folderID == 1 && req.OffsetID == 0:
			return &tg.MessagesDialogs{
				Dialogs: []tg.DialogClass{
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 1003}, TopMessage: 9, Pts: 3},
				},
				Messages: []tg.MessageClass{
					&tg.Message{ID: 9, PeerID: &tg.PeerChannel{ChannelID: 1003}, Date: 1699998000},
				},
				Chats: []tg.ChatClass{
					&tg.Channel{ID: 1003, AccessHash: 333, Title: "Archived Channel", Username: "arch_ch", Broadcast: true},
				},
			}, nil
		default:
			t.Fatalf("unexpected MessagesGetDialogsRequest: folder=%d offsetID=%d offsetDate=%d", folderID, req.OffsetID, req.OffsetDate)
			return nil, nil
		}
	})

	channels, byID, err := fetchJoinedChannels(context.Background(), api)
	if err != nil {
		t.Fatalf("fetchJoinedChannels failed: %v", err)
	}
	if gotPage1Req == nil {
		t.Fatalf("expected page 1 to be fetched after trailing PeerUser dialog")
	}
	if gotPage1Req.OffsetDate != 1700000100 {
		t.Fatalf("expected page 1 OffsetDate=1700000100 from user MessageService (not colliding channel date), got %d", gotPage1Req.OffsetDate)
	}
	up, ok := gotPage1Req.OffsetPeer.(*tg.InputPeerUser)
	if !ok || up.UserID != 90099 || up.AccessHash != 999888 {
		t.Fatalf("expected page 1 OffsetPeer=InputPeerUser(90099, 999888), got %#v", gotPage1Req.OffsetPeer)
	}
	if len(channels) != 3 || len(byID) != 3 {
		t.Fatalf("expected 3 channels across 2 pages + archive folder, got channels=%+v byID=%d", channels, len(byID))
	}
	if channels[0].Target != "main_pub" || channels[1].Target != "-1001002" || channels[2].Target != "arch_ch" {
		t.Fatalf("unexpected channel targets: %+v", channels)
	}
}

func TestFetchJoinedChannels5xxFallbackAndPartialResilience(t *testing.T) {
	t.Run("degrades limit and excludes pinned on 500 RPC_CALL_FAIL", func(t *testing.T) {
		var calls []string
		api := mockTGDialogsClient(t, func(req *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
			folderID, _ := req.GetFolderID()
			calls = append(calls, fmt.Sprintf("f=%d,l=%d,ep=%v", folderID, req.Limit, req.ExcludePinned))
			if folderID == 0 && (!req.ExcludePinned || req.Limit > joinedChannelsFallbackLimit) {
				return nil, fmt.Errorf("rpcDoRequest: %w", tgerr.New(500, "RPC_CALL_FAIL"))
			}
			if folderID == 1 {
				// Archive folder fails with 500 -> should still return folder 0 channels.
				return nil, fmt.Errorf("rpcDoRequest: %w", tgerr.New(500, "RPC_CALL_FAIL"))
			}
			return &tg.MessagesDialogs{
				Dialogs: []tg.DialogClass{
					&tg.Dialog{Peer: &tg.PeerChannel{ChannelID: 2001}, TopMessage: 1},
				},
				Messages: []tg.MessageClass{
					&tg.Message{ID: 1, PeerID: &tg.PeerChannel{ChannelID: 2001}, Date: 1700000500},
				},
				Chats: []tg.ChatClass{
					&tg.Channel{ID: 2001, AccessHash: 555, Title: "Recovered Channel", Username: "rec_ch", Broadcast: true},
				},
			}, nil
		})

		channels, _, err := fetchJoinedChannels(context.Background(), api)
		if err != nil {
			t.Fatalf("expected fallback recovery, got err: %v (calls=%v)", err, calls)
		}
		if len(channels) != 1 || channels[0].Target != "rec_ch" {
			t.Fatalf("unexpected recovered channels: %+v", channels)
		}
		if len(calls) < 3 || calls[0] != "f=0,l=50,ep=false" || calls[1] != "f=0,l=20,ep=false" || calls[2] != "f=0,l=20,ep=true" {
			t.Fatalf("unexpected fallback call sequence: %v", calls)
		}
	})

	t.Run("does not fallback on non-5xx auth error", func(t *testing.T) {
		callCount := 0
		api := mockTGDialogsClient(t, func(_ *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
			callCount++
			return nil, tgerr.New(401, "AUTH_KEY_UNREGISTERED")
		})
		_, _, err := fetchJoinedChannels(context.Background(), api)
		if err == nil || !tgerr.Is(err, "AUTH_KEY_UNREGISTERED") {
			t.Fatalf("expected AUTH_KEY_UNREGISTERED error, got %v", err)
		}
		if callCount != 1 {
			t.Fatalf("expected immediate failure without fallback for 401, got %d calls", callCount)
		}
	})

	t.Run("formatListChannelsError clarifies Telegram 500", func(t *testing.T) {
		err := formatListChannelsError(fmt.Errorf("rpcDoRequest: %w", tgerr.New(500, "RPC_CALL_FAIL")))
		if !strings.Contains(err.Error(), "Telegram 服务端 500") || !strings.Contains(err.Error(), "RPC_CALL_FAIL") {
			t.Fatalf("unexpected formatted 500 error: %v", err)
		}
	})
}

func TestSearchSourcesFiltersSynopsisNoise(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`
<div class="tgme_widget_message_wrap">
  <div class="tgme_widget_message" data-post="ShareCh/201">
    <div class="tgme_widget_message_text">黑色月光 (2024) 更新至 25 集 已刮削 4K 28.2G<br/>评分: 9.0, 语言: 广州话 / 廣州話 | 简介: 与卓慧云的斗争愈演愈烈，成风的出现改变了人生。<br/>https://115cdn.com/s/noise201?password=8023</div>
    <time datetime="2024-10-26T10:00:00+00:00"></time>
  </div>
</div>
<div class="tgme_widget_message_wrap">
  <div class="tgme_widget_message" data-post="ShareCh/202">
    <div class="tgme_widget_message_text">广州风云 (2026) 第1-6集 4K<br/>https://115cdn.com/s/match202?password=1234</div>
    <time datetime="2026-12-17T10:00:00+00:00"></time>
  </div>
</div>`))
	}))
	defer srv.Close()

	plug := &TGSourcePlugin{}
	plug.SetStateDir(t.TempDir())
	defer func() {
		if plug.historyStore != nil {
			_ = plug.historyStore.Close()
		}
	}()
	rawInst, err := plug.BuildInstance(context.Background(), vfsplugin.InstanceConfig{
		ID:      "tg-noise-test",
		Name:    "TG Noise Test",
		Type:    "tg",
		BaseURL: srv.URL,
		Extra: map[string]any{
			"channels":             "ShareCh",
			"search_pages":         1,
			"enable_history_index": false,
		},
	})
	if err != nil {
		t.Fatalf("BuildInstance: %v", err)
	}
	inst := rawInst.(*tgInstance)
	defer inst.Close()

	res, err := inst.SearchSources(context.Background(), vfsplugin.SourceSearchRequest{
		Query: "广州风云",
		Limit: 20,
	})
	if err != nil {
		t.Fatalf("SearchSources: %v", err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("expected only 1 relevant item after filtering synopsis noise, got %d: %+v", len(res.Items), res.Items)
	}
	if !strings.Contains(res.Items[0].Title, "广州风云") {
		t.Fatalf("expected 广州风云 item, got %+v", res.Items[0])
	}
}
