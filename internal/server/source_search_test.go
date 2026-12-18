package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/subscription"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type stubSearchSourceCatalog struct {
	mu       sync.Mutex
	sources  []subscription.SourceInstanceDescriptor
	results  map[string]*vfsplugin.SourceItemsResponse
	errs     map[string]error
	payloads map[string]*vfsplugin.SourcePayloadResponse
	lastReq  map[string]vfsplugin.SourceSearchRequest
	lastPay  *vfsplugin.SourcePayloadRequest
}

func (s *stubSearchSourceCatalog) ListActiveSources() []subscription.SourceInstanceDescriptor {
	return s.sources
}

func (s *stubSearchSourceCatalog) SearchSource(_ context.Context, instanceID string, req vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error) {
	s.mu.Lock()
	if s.lastReq != nil {
		s.lastReq[instanceID] = req
	}
	err := s.errs[instanceID]
	res := s.results[instanceID]
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (s *stubSearchSourceCatalog) FetchSourceFeed(_ context.Context, _ string, _ vfsplugin.SourceFeedRequest) (*vfsplugin.SourceItemsResponse, error) {
	return nil, nil
}

func (s *stubSearchSourceCatalog) FetchSourcePayload(_ context.Context, instanceID string, req vfsplugin.SourcePayloadRequest) (*vfsplugin.SourcePayloadResponse, error) {
	s.mu.Lock()
	reqCopy := req
	s.lastPay = &reqCopy
	resp, ok := s.payloads[instanceID]
	s.mu.Unlock()
	if ok {
		return resp, nil
	}
	return nil, errors.New("payload not found")
}

type stubSearchDownloaderCatalog struct {
	list       []subscription.DownloaderInstanceDescriptor
	lastDL     string
	lastSubmit *vfsplugin.DownloaderSubmitRequest
	submitResp *vfsplugin.DownloaderSubmitResponse
	submitErr  error
}

func (d *stubSearchDownloaderCatalog) ListActiveDownloaders() []subscription.DownloaderInstanceDescriptor {
	return d.list
}

func (d *stubSearchDownloaderCatalog) GetStatus(_ context.Context, _ string) (*vfsplugin.DownloaderStatusResponse, error) {
	return nil, nil
}

func (d *stubSearchDownloaderCatalog) Submit(_ context.Context, downloaderID string, req vfsplugin.DownloaderSubmitRequest) (*vfsplugin.DownloaderSubmitResponse, error) {
	d.lastDL = downloaderID
	cp := req
	d.lastSubmit = &cp
	if d.submitErr != nil {
		return nil, d.submitErr
	}
	if d.submitResp != nil {
		return d.submitResp, nil
	}
	return &vfsplugin.DownloaderSubmitResponse{InfoHash: "abc123", Name: "test"}, nil
}

func (d *stubSearchDownloaderCatalog) GetTorrent(_ context.Context, _ string, _ vfsplugin.DownloaderGetRequest) (*vfsplugin.DownloaderTask, error) {
	return nil, nil
}

func (d *stubSearchDownloaderCatalog) ListTasks(_ context.Context, _ string, _ vfsplugin.DownloaderListRequest) (*vfsplugin.DownloaderListResponse, error) {
	return nil, nil
}

func (d *stubSearchDownloaderCatalog) SetFileSelection(_ context.Context, _ string, _ vfsplugin.DownloaderSelectFilesRequest) (*vfsplugin.DownloaderSelectFilesResponse, error) {
	return nil, nil
}

func (d *stubSearchDownloaderCatalog) Resume(_ context.Context, _, _ string) error { return nil }
func (d *stubSearchDownloaderCatalog) SetLocation(_ context.Context, _, _, _ string) error {
	return nil
}
func (d *stubSearchDownloaderCatalog) DeleteTasks(_ context.Context, _ string, _ vfsplugin.DownloaderDeleteRequest) (*vfsplugin.DownloaderDeleteResponse, error) {
	return nil, nil
}
func (d *stubSearchDownloaderCatalog) GetLimits(_ context.Context, _ string) (*vfsplugin.DownloaderLimits, error) {
	return nil, nil
}
func (d *stubSearchDownloaderCatalog) SetLimits(_ context.Context, _ string, _ vfsplugin.DownloaderLimits) (*vfsplugin.DownloaderLimits, error) {
	return nil, nil
}

type stubSearchDelivery struct {
	shareSupport   map[string]bool
	offlineSupport map[string]bool
	shareFiles     []subscription.ShareFileEntry
	shareTitle     string
	shareListErr   error
	lastTransfer   *subscription.ShareTransferRequest
	transferOut    *subscription.ShareTransferOutcome
	transferErr    error
	lastOffline    *subscription.CloudOfflineRequest
	offlineTaskID  string
	hexpoolItems   []vfsplugin.SourceItem
	lastHexPool    *subscription.HexPoolRapidRequest
	hexpoolOut     *subscription.ShareTransferOutcome
}

func (d *stubSearchDelivery) SupportsShareTransfer(storageID string) bool {
	return d.shareSupport[storageID]
}

func (d *stubSearchDelivery) SupportsOfflineDownload(storageID string) bool {
	return d.offlineSupport[storageID]
}

func (d *stubSearchDelivery) ListShareFiles(_ context.Context, _, _, _ string) ([]subscription.ShareFileEntry, string, error) {
	return d.shareFiles, d.shareTitle, d.shareListErr
}

func (d *stubSearchDelivery) TransferShare(_ context.Context, req subscription.ShareTransferRequest) (*subscription.ShareTransferOutcome, error) {
	cp := req
	d.lastTransfer = &cp
	if d.transferErr != nil {
		return nil, d.transferErr
	}
	if d.transferOut != nil {
		return d.transferOut, nil
	}
	return &subscription.ShareTransferOutcome{
		SavePath:      req.SavePath,
		PipelineJobID: 42,
	}, nil
}

func (d *stubSearchDelivery) SubmitCloudOffline(_ context.Context, req subscription.CloudOfflineRequest) (string, error) {
	cp := req
	d.lastOffline = &cp
	if d.offlineTaskID != "" {
		return d.offlineTaskID, nil
	}
	return "offline-1", nil
}

func (d *stubSearchDelivery) SearchHexPool(_ context.Context, _ int, _, _ string) ([]vfsplugin.SourceItem, error) {
	return d.hexpoolItems, nil
}

func (d *stubSearchDelivery) ReceiveHexPool(_ context.Context, req subscription.HexPoolRapidRequest) (*subscription.ShareTransferOutcome, error) {
	cp := req
	d.lastHexPool = &cp
	if d.hexpoolOut != nil {
		return d.hexpoolOut, nil
	}
	return &subscription.ShareTransferOutcome{
		SavePath:   "/HexPool",
		RemotePath: "/HexPool/" + req.FileName,
	}, nil
}

func newSourceSearchTestRouter(t *testing.T, deps *sourceSearchDeps) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	origFactory := sourceSearchDepsFactory
	sourceSearchDepsFactory = func() (*sourceSearchDeps, error) {
		return deps, nil
	}
	t.Cleanup(func() {
		sourceSearchDepsFactory = origFactory
	})

	r := gin.New()
	sources := r.Group("/api/sources")
	sources.GET("/search-meta", getSourceSearchMetaHandler)
	sources.POST("/search", searchSourcesActiveHandler)
	sources.POST("/share-preview", previewShareFilesHandler)
	sources.POST("/dispatch", dispatchSourceItemHandler)
	return r
}

func TestActiveSourceSearchMeta(t *testing.T) {
	cfg := &gcfg.Config{}
	cfg.Organizer.ShareTransfer.SavePath = "/待整理"
	cfg.Organizer.ShareTransfer.AutoOrganize = true
	cfg.Organizer.Tasks = []gcfg.OrganizerTask{
		{Name: "自动整理", Enabled: true, SourcePath: "/待整理"},
	}
	cfg.Cookies.MainCookies = []gcfg.CookieEntry{
		{Name: "主号115", Enabled: true, Cookie: "UID=123; CID=456; SEID=789"},
	}
	cfg.HexPool.Enabled = true
	cfg.HexPool.PoolURL = "https://pool.example.com"
	cfg.HexPool.NodeToken = "secret-token"

	deps := &sourceSearchDeps{
		cfg: cfg,
		sources: &stubSearchSourceCatalog{
			sources: []subscription.SourceInstanceDescriptor{
				{ID: "pansou-1", Name: "PanSou", PluginType: "pansou", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch}},
				{ID: "feed-only", Name: "FeedOnly", PluginType: "tg", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceFeed}},
			},
		},
		downloaders: &stubSearchDownloaderCatalog{
			list: []subscription.DownloaderInstanceDescriptor{
				{ID: "qb-main", Name: "家里的 qB", PluginType: "qbittorrent"},
			},
		},
		delivery: &stubSearchDelivery{
			shareSupport:   map[string]bool{"主号115": true},
			offlineSupport: map[string]bool{"主号115": true},
		},
	}

	r := newSourceSearchTestRouter(t, deps)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sources/search-meta", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Sources        []searchMetaSource     `json:"sources"`
		HexPoolEnabled bool                   `json:"hexpool_enabled"`
		Storages       []searchMetaStorage    `json:"storages"`
		Downloaders    []searchMetaDownloader `json:"downloaders"`
		Defaults       searchMetaDefaults     `json:"defaults"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.Sources) != 1 || resp.Sources[0].ID != "pansou-1" {
		t.Fatalf("expected only searchable source pansou-1, got %+v", resp.Sources)
	}
	if !resp.HexPoolEnabled {
		t.Fatalf("expected hexpool_enabled=true")
	}
	if resp.Defaults.StorageID != "主号115" || resp.Defaults.DownloaderID != "qb-main" || resp.Defaults.SavePath != "/待整理" {
		t.Fatalf("unexpected defaults: %+v", resp.Defaults)
	}
	if len(resp.Defaults.OrganizerSourcePaths) != 1 || resp.Defaults.OrganizerSourcePaths[0] != "/待整理" {
		t.Fatalf("unexpected organizer_source_paths: %+v", resp.Defaults.OrganizerSourcePaths)
	}
}

func TestActiveSourceSearchFanOutDedupAndRedaction(t *testing.T) {
	seeders := 88
	free := 0.0
	cfg := &gcfg.Config{}
	cfg.HexPool.Enabled = true
	cfg.HexPool.PoolURL = "https://pool.example.com"
	cfg.HexPool.NodeToken = "tok"

	srcStub := &stubSearchSourceCatalog{
		sources: []subscription.SourceInstanceDescriptor{
			{ID: "pansou-1", Name: "PanSou", PluginType: "pansou", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch}},
			{ID: "tg-1", Name: "TG频道", PluginType: "tg", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch}},
			{ID: "pt-1", Name: "M-Team", PluginType: "pt", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch}},
			{ID: "broken-1", Name: "异常源", PluginType: "pt", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch}},
		},
		results: map[string]*vfsplugin.SourceItemsResponse{
			"pansou-1": {
				Items: []vfsplugin.SourceItem{
					{
						SourceKind:  "cloud_share",
						Provider:    "115",
						Title:       "沙丘2 Dune.Part.Two.2024.2160p.WEB-DL.HEVC.HDR10.简繁中字",
						DownloadURL: "https://115cdn.com/s/sw3abc123?password=xyzw",
					},
					{
						SourceKind:  "magnet",
						Provider:    "ed2k",
						Title:       "Dune.Part.Two.2024.1080p.ed2k",
						DownloadURL: "ed2k://|file|Dune.2024.mkv|12345|ABCDEF|/",
					},
				},
			},
			"tg-1": {
				Items: []vfsplugin.SourceItem{
					{
						// Duplicate 115 share code as pansou-1, should deduplicate and merge source_names.
						SourceKind:  "cloud_share",
						Provider:    "115",
						Title:       "沙丘2 4K HDR",
						DownloadURL: "https://115.com/s/sw3abc123",
						ReceiveCode: "xyzw",
					},
				},
			},
			"pt-1": {
				Items: []vfsplugin.SourceItem{
					{
						ExternalID:     "99001",
						SourceKind:     "torrent",
						Provider:       "mteam",
						Title:          "Dune.Part.Two.2024.2160p.UHD.BluRay.Remux.HEVC-Group",
						DownloadURL:    "https://pt.example.com/download.php?id=99001&passkey=SUPER_SECRET",
						SizeBytes:      60 * 1024 * 1024 * 1024,
						Seeders:        &seeders,
						DownloadFactor: &free,
					},
				},
			},
		},
		errs: map[string]error{
			"broken-1": errors.New("upstream timeout"),
		},
		lastReq: map[string]vfsplugin.SourceSearchRequest{},
	}

	deps := &sourceSearchDeps{
		cfg:     cfg,
		sources: srcStub,
		delivery: &stubSearchDelivery{
			hexpoolItems: []vfsplugin.SourceItem{
				{
					SourceKind: "hexpool_rapid",
					Provider:   "115",
					ExternalID: "deadbeef1234",
					SHA1:       "deadbeef1234",
					Title:      "Dune.Part.Two.2024.2160p.WEB-DL.mkv",
					SizeBytes:  20 * 1024 * 1024 * 1024,
				},
			},
		},
	}

	r := newSourceSearchTestRouter(t, deps)
	body := `{"query":"沙丘2","tmdb_id":693134,"kind":"movie","year":2024}`
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sources/search", bytes.NewBufferString(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Items        []activeSearchResultItem `json:"items"`
		SourceStats  []activeSearchSourceStat `json:"source_stats"`
		Total        int                      `json:"total"`
		Deduplicated int                      `json:"deduplicated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Total != 4 || resp.Deduplicated != 1 {
		t.Fatalf("expected total=4 deduplicated=1, got total=%d dedup=%d", resp.Total, resp.Deduplicated)
	}
	if len(resp.SourceStats) != 5 {
		t.Fatalf("expected 5 source stats (4 plugins + hexpool), got %d", len(resp.SourceStats))
	}

	var sawPT, saw115, sawED2K, sawHexPool bool
	for _, it := range resp.Items {
		switch it.SourceKind {
		case "hexpool":
			sawHexPool = true
			if len(it.Actions) != 1 || it.Actions[0] != "hexpool_receive" {
				t.Fatalf("unexpected hexpool actions: %+v", it.Actions)
			}
		case "cloud_share":
			saw115 = true
			if len(it.SourceNames) != 2 {
				t.Fatalf("expected merged 2 source_names for deduped 115 share, got %+v", it.SourceNames)
			}
			if it.Parsed.Resolution != "2160p" {
				t.Fatalf("expected parsed resolution 2160p, got %q", it.Parsed.Resolution)
			}
		case "torrent":
			sawPT = true
			if it.DownloadURL != "" {
				t.Fatalf("expected PT download_url to be redacted, got %q", it.DownloadURL)
			}
			if it.PayloadToken == "" {
				t.Fatalf("expected PT payload_token to be minted")
			}
		case "ed2k":
			sawED2K = true
			for _, a := range it.Actions {
				if a == "downloader_submit" {
					t.Fatalf("ed2k must not expose downloader_submit action")
				}
			}
		}
	}
	if !sawPT || !saw115 || !sawED2K || !sawHexPool {
		t.Fatalf("missing expected item kinds: pt=%v 115=%v ed2k=%v hexpool=%v", sawPT, saw115, sawED2K, sawHexPool)
	}
}

func TestActiveSourceDispatchAndPreview(t *testing.T) {
	cfg := &gcfg.Config{}
	cfg.Organizer.ShareTransfer.SavePath = "/待整理"
	cfg.Cookies.MainCookies = []gcfg.CookieEntry{
		{Name: "主号115", Enabled: true, Cookie: "UID=1; CID=2; SEID=3"},
	}

	srcStub := &stubSearchSourceCatalog{
		payloads: map[string]*vfsplugin.SourcePayloadResponse{
			"pt-1": {
				Kind:       "torrent",
				PayloadB64: "ZDEwOmNyZWF0ZWQgYnk=",
				InfoHash:   "1234567890abcdef",
			},
		},
	}
	dlStub := &stubSearchDownloaderCatalog{
		list: []subscription.DownloaderInstanceDescriptor{
			{ID: "qb-1", Name: "qB", PluginType: "qbittorrent"},
		},
		submitResp: &vfsplugin.DownloaderSubmitResponse{
			InfoHash: "1234567890abcdef",
			Name:     "Dune.2024",
		},
	}
	delStub := &stubSearchDelivery{
		shareSupport:   map[string]bool{"主号115": true},
		offlineSupport: map[string]bool{"主号115": true},
		shareTitle:     "沙丘2合集",
		shareFiles: []subscription.ShareFileEntry{
			{ID: "f1", Name: "Dune.2024.mkv", Path: "/Dune.2024.mkv", Size: 1024},
		},
	}

	r := newSourceSearchTestRouter(t, &sourceSearchDeps{
		cfg:         cfg,
		sources:     srcStub,
		downloaders: dlStub,
		delivery:    delStub,
	})

	// 1. Share preview
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sources/share-preview", bytes.NewBufferString(`{"share_url":"https://115cdn.com/s/sw3abc123"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("share-preview failed: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Share transfer with TMDB hint and selective file_ids
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sources/dispatch", bytes.NewBufferString(`{
		"action": "share_transfer",
		"save_path": "/待整理",
		"file_ids": ["f1"],
		"item": {"title":"沙丘2","provider":"115","download_url":"https://115cdn.com/s/sw3abc123","receive_code":"xyzw"},
		"media_hint": {"tmdb_id":693134,"media_type":"movie","canonical_title":"沙丘2","year":2024}
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("share_transfer dispatch failed: %d %s", rec.Code, rec.Body.String())
	}
	if delStub.lastTransfer == nil || delStub.lastTransfer.PipelineHint.TMDBID != 693134 || len(delStub.lastTransfer.FileIDs) != 1 {
		t.Fatalf("unexpected TransferShare request: %+v", delStub.lastTransfer)
	}

	// 3. PT torrent submit via opaque payload_token
	tok := mintSourcePayloadToken("pt-1", "99001", "https://pt.example.com/download.php?id=99001&passkey=SECRET")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sources/dispatch", bytes.NewBufferString(`{
		"action": "downloader_submit",
		"downloader_id": "qb-1",
		"item": {"title":"Dune.2024","source_instance_id":"pt-1","payload_token":"`+tok+`"}
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("downloader_submit PT failed: %d %s", rec.Code, rec.Body.String())
	}
	if srcStub.lastPay == nil || srcStub.lastPay.DownloadURL != "https://pt.example.com/download.php?id=99001&passkey=SECRET" {
		t.Fatalf("expected token to resolve PT download URL server-side, got %+v", srcStub.lastPay)
	}
	if dlStub.lastSubmit == nil || dlStub.lastSubmit.Kind != "torrent" || dlStub.lastSubmit.PayloadB64 == "" {
		t.Fatalf("unexpected downloader submit: %+v", dlStub.lastSubmit)
	}

	// 4. Cloud offline submit
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sources/dispatch", bytes.NewBufferString(`{
		"action": "cloud_offline",
		"item": {"title":"Dune magnet","download_url":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"}
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("cloud_offline failed: %d %s", rec.Code, rec.Body.String())
	}
	if delStub.lastOffline == nil || delStub.lastOffline.StorageID != "主号115" {
		t.Fatalf("unexpected cloud_offline req: %+v", delStub.lastOffline)
	}

	// 5. HexPool rapid receive
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sources/dispatch", bytes.NewBufferString(`{
		"action": "hexpool_receive",
		"item": {"title":"Dune.mkv","sha1":"deadbeef1234","size_bytes":2048},
		"media_hint": {"tmdb_id":693134,"media_type":"movie","canonical_title":"沙丘2","year":2024}
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("hexpool_receive failed: %d %s", rec.Code, rec.Body.String())
	}
	if delStub.lastHexPool == nil || delStub.lastHexPool.SHA1 != "deadbeef1234" {
		t.Fatalf("unexpected hexpool receive req: %+v", delStub.lastHexPool)
	}

	// 6. Dian115 lazy-unlock share_preview and share_transfer via payload_token
	srcStub.payloads["dian115-1"] = &vfsplugin.SourcePayloadResponse{
		Kind:        "link",
		URL:         "https://115cdn.com/s/sw3dian9001?password=abcd",
		ReceiveCode: "abcd",
		CostPoints:  8,
	}
	unlockTok := mintSourcePayloadToken("dian115-1", "dian115:9001:1001", "")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sources/share-preview", bytes.NewBufferString(`{
		"source_instance_id": "dian115-1",
		"external_id": "dian115:9001:1001",
		"payload_token": "`+unlockTok+`"
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("lazy unlock share-preview failed: %d %s", rec.Code, rec.Body.String())
	}
	if srcStub.lastPay == nil || !srcStub.lastPay.AllowPaidUnlock || srcStub.lastPay.ExternalID != "dian115:9001:1001" {
		t.Fatalf("expected AllowPaidUnlock=true for interactive share-preview, got %+v", srcStub.lastPay)
	}
	if !strings.Contains(rec.Body.String(), `"sw3dian9001"`) && !strings.Contains(rec.Body.String(), "sw3dian9001") {
		t.Fatalf("expected unlocked share_url in preview response, got %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sources/dispatch", bytes.NewBufferString(`{
		"action": "share_transfer",
		"item": {"title":"Inception 4K","provider":"115","source_instance_id":"dian115-1","external_id":"dian115:9001:1001","payload_token":"`+unlockTok+`"}
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("lazy unlock share_transfer failed: %d %s", rec.Code, rec.Body.String())
	}
	if delStub.lastTransfer == nil || !strings.Contains(delStub.lastTransfer.ShareURL, "sw3dian9001") || delStub.lastTransfer.ReceiveCode != "abcd" {
		t.Fatalf("unexpected transferred URL after lazy unlock: %+v", delStub.lastTransfer)
	}
}

func TestActiveSourceSearchRelevanceFilteringAndOrdering(t *testing.T) {
	cfg := &gcfg.Config{}
	srcStub := &stubSearchSourceCatalog{
		sources: []subscription.SourceInstanceDescriptor{
			{ID: "tg-1", Name: "Telegram", PluginType: "tg", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch}},
			{ID: "pt-1", Name: "Audiences", PluginType: "pt", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch}},
			{ID: "dian115-1", Name: "颠影", PluginType: "dian115", Capabilities: []vfsplugin.Capability{vfsplugin.CapSourceSearch}},
		},
		results: map[string]*vfsplugin.SourceItemsResponse{
			"tg-1": {
				Items: []vfsplugin.SourceItem{
					{
						ExternalID:  "tg-noise-1",
						SourceKind:  "cloud_share",
						Provider:    "115",
						Title:       "黑色月光 (2024) 更新至 25 集 已刮削 4K 28.2G",
						Subtitle:    "评分: 9.0, 类型: 剧情, 语言: 广州话 / 廣州話 | 简介: 与卓慧云的斗争愈演愈烈，成风的出现...",
						DownloadURL: "https://115cdn.com/s/sw3noise001?password=8023",
					},
					{
						ExternalID:  "tg-match-1",
						SourceKind:  "cloud_share",
						Provider:    "115",
						Title:       "【2026热剧】广州风云 更新至第6集 1080p",
						DownloadURL: "https://115cdn.com/s/sw3match001?password=1234",
					},
				},
			},
			"pt-1": {
				Items: []vfsplugin.SourceItem{
					{
						ExternalID: "pt-noise-1",
						SourceKind: "torrent",
						Provider:   "audiences",
						Title:      "Old.Canton.Drama.2020.S01.1080p",
						Subtitle:   "广州往事 第一季 国粤双语",
					},
					{
						ExternalID: "pt-match-1",
						SourceKind: "torrent",
						Provider:   "audiences",
						Title:      "Guangzhou.Storm.2026.S01E01-E06.2160p.WEB-DL.H265",
						Subtitle:   "广州风云 第1-6集 国粤双语",
					},
				},
			},
			"dian115-1": {
				Items: []vfsplugin.SourceItem{
					{
						ExternalID:     "dian115:8001:2001",
						SourceKind:     "cloud_share",
						Provider:       "115",
						Category:       "tv",
						TMDBID:         233970,
						Title:          "广州风云 1-6集 [S01 4K H.265]",
						RequiresUnlock: true,
						UnlockCost:     5,
					},
				},
			},
		},
		lastReq: map[string]vfsplugin.SourceSearchRequest{},
	}

	r := newSourceSearchTestRouter(t, &sourceSearchDeps{
		cfg:     cfg,
		sources: srcStub,
	})

	// 1. Default strict active search filters out unrelated TG synopsis hit and unrelated PT hit.
	rec := httptest.NewRecorder()
	body := `{"query":"广州风云","tmdb_id":233970,"kind":"tv","year":2026}`
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/sources/search", bytes.NewBufferString(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Items         []activeSearchResultItem `json:"items"`
		SourceStats   []activeSearchSourceStat `json:"source_stats"`
		Total         int                      `json:"total"`
		FilteredCount int                      `json:"filtered_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Total != 3 || resp.FilteredCount != 2 {
		t.Fatalf("expected total=3 filtered_count=2, got total=%d filtered=%d items=%+v", resp.Total, resp.FilteredCount, resp.Items)
	}
	for _, it := range resp.Items {
		if strings.Contains(it.Title, "黑色月光") || strings.Contains(it.Subtitle, "广州往事") {
			t.Fatalf("unrelated item leaked into filtered results: %+v", it)
		}
	}
	// Exact TMDB match from dian115 should sort first.
	if resp.Items[0].ExternalID != "dian115:8001:2001" {
		t.Fatalf("expected exact TMDB dian115 item first, got %+v", resp.Items[0])
	}

	// 2. When include_unmatched=true, unrelated 4K 115 items are included but ranked below matched items.
	rec2 := httptest.NewRecorder()
	body2 := `{"query":"广州风云","tmdb_id":233970,"kind":"tv","year":2026,"include_unmatched":true}`
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/sources/search", bytes.NewBufferString(body2)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var resp2 struct {
		Items         []activeSearchResultItem `json:"items"`
		Total         int                      `json:"total"`
		FilteredCount int                      `json:"filtered_count"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("unmarshal2: %v", err)
	}
	if resp2.Total != 5 || resp2.FilteredCount != 2 {
		t.Fatalf("expected total=5 filtered_count=2, got total=%d filtered=%d", resp2.Total, resp2.FilteredCount)
	}
	// First 3 items must all be the relevant ones; the 4K unrelated 115 item must not jump to #1.
	for idx := 0; idx < 3; idx++ {
		if resp2.Items[idx].RelevanceScore < 55 {
			t.Fatalf("expected relevant item at index %d, got %+v", idx, resp2.Items[idx])
		}
	}
}
