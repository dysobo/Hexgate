package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/subscription"
	"github.com/Qoo-330ml/Hexgate/internal/subscription/matcher"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const (
	activeSearchDefaultLimit       = 30
	activeSearchMaxLimit           = 100
	activeSearchPerSourceTimeout   = 30 * time.Second
	activeSearchFanOutConcurrency  = 6
	payloadTokenTTL                = 30 * time.Minute
	payloadTokenMaxEntries         = 4096
	activeSearchDefaultSavePath    = "/待整理"
	activeSearchDefaultDispatchTag = "Hexgate"
)

// sourceSearchDelivery abstracts the delivery capabilities used by interactive source search.
type sourceSearchDelivery interface {
	SupportsShareTransfer(storageID string) bool
	SupportsOfflineDownload(storageID string) bool
	ListShareFiles(ctx context.Context, storageID, shareURL, receiveCode string) ([]subscription.ShareFileEntry, string, error)
	TransferShare(ctx context.Context, req subscription.ShareTransferRequest) (*subscription.ShareTransferOutcome, error)
	SubmitCloudOffline(ctx context.Context, req subscription.CloudOfflineRequest) (string, error)
	SearchHexPool(ctx context.Context, tmdbID int, mediaType, title string) ([]vfsplugin.SourceItem, error)
	ReceiveHexPool(ctx context.Context, req subscription.HexPoolRapidRequest) (*subscription.ShareTransferOutcome, error)
}

type sourceSearchDeps struct {
	cfg         *gcfg.Config
	sources     subscription.SourceCatalog
	downloaders subscription.DownloaderCatalog
	delivery    sourceSearchDelivery
}

// sourceSearchDepsFactory is swappable in unit tests.
var sourceSearchDepsFactory = defaultSourceSearchDeps

func defaultSourceSearchDeps() (*sourceSearchDeps, error) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		return nil, err
	}
	return &sourceSearchDeps{
		cfg:         cfg,
		sources:     &serverSourceCatalog{cfg: cfg},
		downloaders: &serverDownloaderCatalog{cfg: cfg},
		delivery:    &serverDeliveryBackend{cfg: cfg},
	}, nil
}

// ---- Ephemeral PT payload token store (keeps passkey URLs on the server side) ----

type cachedPayloadRef struct {
	SourceInstanceID string
	ExternalID       string
	DownloadURL      string
	ExpiresAt        time.Time
}

var sourcePayloadTokens = struct {
	mu      sync.Mutex
	entries map[string]cachedPayloadRef
}{
	entries: make(map[string]cachedPayloadRef),
}

func mintSourcePayloadToken(sourceInstanceID, externalID, downloadURL string) string {
	dl := strings.TrimSpace(downloadURL)
	ext := strings.TrimSpace(externalID)
	if dl == "" && ext == "" {
		return ""
	}
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d", sourceInstanceID, ext, dl, time.Now().UnixNano())))
		copy(buf[:], sum[:16])
	}
	tok := hex.EncodeToString(buf[:])
	now := time.Now()

	sourcePayloadTokens.mu.Lock()
	defer sourcePayloadTokens.mu.Unlock()
	if len(sourcePayloadTokens.entries) >= payloadTokenMaxEntries {
		for k, v := range sourcePayloadTokens.entries {
			if now.After(v.ExpiresAt) {
				delete(sourcePayloadTokens.entries, k)
			}
		}
		if len(sourcePayloadTokens.entries) >= payloadTokenMaxEntries {
			// Evict arbitrary excess entries to stay bounded.
			for k := range sourcePayloadTokens.entries {
				delete(sourcePayloadTokens.entries, k)
				if len(sourcePayloadTokens.entries) < payloadTokenMaxEntries/2 {
					break
				}
			}
		}
	}
	sourcePayloadTokens.entries[tok] = cachedPayloadRef{
		SourceInstanceID: strings.TrimSpace(sourceInstanceID),
		ExternalID:       ext,
		DownloadURL:      dl,
		ExpiresAt:        now.Add(payloadTokenTTL),
	}
	return tok
}

func resolveSourcePayloadToken(tok string) (cachedPayloadRef, bool) {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return cachedPayloadRef{}, false
	}
	sourcePayloadTokens.mu.Lock()
	defer sourcePayloadTokens.mu.Unlock()
	ref, ok := sourcePayloadTokens.entries[tok]
	if !ok {
		return cachedPayloadRef{}, false
	}
	if time.Now().After(ref.ExpiresAt) {
		delete(sourcePayloadTokens.entries, tok)
		return cachedPayloadRef{}, false
	}
	return ref, true
}

// ---- DTOs ----

type searchMetaSource struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	PluginType string `json:"plugin_type"`
}

type searchMetaStorage struct {
	ID                      string   `json:"id"`
	Name                    string   `json:"name"`
	Type                    string   `json:"type"`
	SupportsShareTransfer   bool     `json:"supports_share_transfer"`
	SupportsOfflineDownload bool     `json:"supports_offline_download"`
	Aliases                 []string `json:"aliases,omitempty"`
}

type searchMetaDownloader struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	PluginType string `json:"plugin_type"`
}

type searchMetaDefaults struct {
	StorageID            string   `json:"storage_id"`
	SavePath             string   `json:"save_path"`
	HexPoolSavePath      string   `json:"hexpool_save_path"`
	DownloaderID         string   `json:"downloader_id"`
	AutoOrganize         bool     `json:"auto_organize"`
	AutoGenerateStrm     bool     `json:"auto_generate_strm"`
	OrganizerSourcePaths []string `json:"organizer_source_paths"`
}

type activeSourceSearchRequest struct {
	Query            string   `json:"query"`
	OriginalTitle    string   `json:"original_title,omitempty"`
	Aliases          []string `json:"aliases,omitempty"`
	SourceIDs        []string `json:"source_ids,omitempty"`
	IncludeHexPool   *bool    `json:"include_hexpool,omitempty"`
	IncludeUnmatched bool     `json:"include_unmatched,omitempty"`
	TMDBID           int      `json:"tmdb_id,omitempty"`
	IMDbID           string   `json:"imdb_id,omitempty"`
	DoubanID         string   `json:"douban_id,omitempty"`
	Kind             string   `json:"kind,omitempty"`
	Year             int      `json:"year,omitempty"`
	Season           int      `json:"season,omitempty"`
	Episode          int      `json:"episode,omitempty"`
	LimitPerSource   int      `json:"limit_per_source,omitempty"`
}

type activeSearchSourceStat struct {
	SourceID      string   `json:"source_id"`
	SourceName    string   `json:"source_name"`
	PluginType    string   `json:"plugin_type"`
	Count         int      `json:"count"`
	FilteredCount int      `json:"filtered_count,omitempty"`
	LatencyMs     int64    `json:"latency_ms"`
	Error         string   `json:"error,omitempty"`
	Warnings      []string `json:"warnings,omitempty"`
}

type activeSearchParsedMeta struct {
	Resolution        string   `json:"resolution,omitempty"`
	SourceTier        string   `json:"source_tier,omitempty"`
	VideoCodec        string   `json:"video_codec,omitempty"`
	HDRFormats        []string `json:"hdr_formats,omitempty"`
	SubtitleLanguages []string `json:"subtitle_languages,omitempty"`
	AudioLanguages    []string `json:"audio_languages,omitempty"`
	ReleaseGroup      string   `json:"release_group,omitempty"`
	Season            int      `json:"season,omitempty"`
	Episodes          []int    `json:"episodes,omitempty"`
	IsSeasonPack      bool     `json:"is_season_pack,omitempty"`
	Year              int      `json:"year,omitempty"`
}

type activeSearchResultItem struct {
	Fingerprint      string                 `json:"fingerprint"`
	SourceInstanceID string                 `json:"source_instance_id"`
	SourceName       string                 `json:"source_name"`
	PluginType       string                 `json:"plugin_type"`
	SourceNames      []string               `json:"source_names"`
	ExternalID       string                 `json:"external_id,omitempty"`
	SourceKind       string                 `json:"source_kind"` // "cloud_share" | "torrent" | "magnet" | "ed2k" | "hexpool"
	Provider         string                 `json:"provider"`
	Category         string                 `json:"category,omitempty"`
	Title            string                 `json:"title"`
	Subtitle         string                 `json:"subtitle,omitempty"`
	DetailURL        string                 `json:"detail_url,omitempty"`
	DownloadURL      string                 `json:"download_url,omitempty"`
	PayloadToken     string                 `json:"payload_token,omitempty"`
	ReceiveCode      string                 `json:"receive_code,omitempty"`
	SHA1             string                 `json:"sha1,omitempty"`
	ED2K             string                 `json:"ed2k,omitempty"`
	InfoHash         string                 `json:"info_hash,omitempty"`
	TMDBID           int                    `json:"tmdb_id,omitempty"`
	SizeBytes        int64                  `json:"size_bytes,omitempty"`
	Seeders          *int                   `json:"seeders,omitempty"`
	Leechers         *int                   `json:"leechers,omitempty"`
	PublishedAt      int64                  `json:"published_at,omitempty"`
	DownloadFactor   *float64               `json:"download_factor,omitempty"`
	HitAndRun        *bool                  `json:"hit_and_run,omitempty"`
	OnlineHolders    int                    `json:"online_holders,omitempty"`
	RequiresUnlock   bool                   `json:"requires_unlock,omitempty"`
	UnlockCost       int                    `json:"unlock_cost,omitempty"`
	Unlocked         bool                   `json:"unlocked,omitempty"`
	RelevanceScore   int                    `json:"relevance_score,omitempty"`
	Parsed           activeSearchParsedMeta `json:"parsed"`
	Actions          []string               `json:"actions"` // e.g. ["share_transfer","share_preview"] | ["downloader_submit"] | ["cloud_offline","downloader_submit"] | ["hexpool_receive"] | ["copy_link"]
}

type sharePreviewRequest struct {
	StorageID        string `json:"storage_id"`
	ShareURL         string `json:"share_url"`
	ReceiveCode      string `json:"receive_code,omitempty"`
	SourceInstanceID string `json:"source_instance_id,omitempty"`
	ExternalID       string `json:"external_id,omitempty"`
	PayloadToken     string `json:"payload_token,omitempty"`
}

type sourceDispatchMediaHint struct {
	TMDBID         int    `json:"tmdb_id,omitempty"`
	MediaType      string `json:"media_type,omitempty"` // "movie" | "tv"
	CanonicalTitle string `json:"canonical_title,omitempty"`
	OriginalTitle  string `json:"original_title,omitempty"`
	Year           int    `json:"year,omitempty"`
	SeasonNumber   *int   `json:"season_number,omitempty"`
}

type sourceDispatchItemPayload struct {
	SourceInstanceID string `json:"source_instance_id,omitempty"`
	ExternalID       string `json:"external_id,omitempty"`
	SourceKind       string `json:"source_kind,omitempty"`
	Provider         string `json:"provider,omitempty"`
	Title            string `json:"title,omitempty"`
	DownloadURL      string `json:"download_url,omitempty"`
	PayloadToken     string `json:"payload_token,omitempty"`
	ReceiveCode      string `json:"receive_code,omitempty"`
	SHA1             string `json:"sha1,omitempty"`
	ED2K             string `json:"ed2k,omitempty"`
	InfoHash         string `json:"info_hash,omitempty"`
	SizeBytes        int64  `json:"size_bytes,omitempty"`
}

type sourceDispatchRequest struct {
	Action       string                    `json:"action"` // "share_transfer" | "cloud_offline" | "downloader_submit" | "hexpool_receive"
	Item         sourceDispatchItemPayload `json:"item"`
	StorageID    string                    `json:"storage_id,omitempty"`
	SavePath     string                    `json:"save_path,omitempty"`
	FileIDs      []string                  `json:"file_ids,omitempty"`
	FileNames    []string                  `json:"file_names,omitempty"`
	DownloaderID string                    `json:"downloader_id,omitempty"`
	Paused       bool                      `json:"paused,omitempty"`
	MediaHint    *sourceDispatchMediaHint  `json:"media_hint,omitempty"`
}

// ---- Handlers ----

func getSourceSearchMetaHandler(c *gin.Context) {
	deps, err := sourceSearchDepsFactory()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	sources := make([]searchMetaSource, 0)
	if deps.sources != nil {
		for _, src := range deps.sources.ListActiveSources() {
			if hasCapability(src.Capabilities, vfsplugin.CapSourceSearch) {
				sources = append(sources, searchMetaSource{
					ID:         src.ID,
					Name:       firstNonEmpty(src.Name, src.ID),
					PluginType: src.PluginType,
				})
			}
		}
	}

	storages := collectSearchMetaStorages(deps.cfg, deps.delivery)

	downloaders := make([]searchMetaDownloader, 0)
	if deps.downloaders != nil {
		for _, dl := range deps.downloaders.ListActiveDownloaders() {
			downloaders = append(downloaders, searchMetaDownloader{
				ID:         dl.ID,
				Name:       firstNonEmpty(dl.Name, dl.ID),
				PluginType: dl.PluginType,
			})
		}
	}

	hexpoolEnabled := isHexPoolSearchEnabled(deps.cfg)

	defaultStorage := ""
	if deps.cfg != nil {
		defaultStorage = strings.TrimSpace(deps.cfg.Subscription.DefaultStorageID)
	}
	if defaultStorage == "" {
		for _, st := range storages {
			if st.SupportsShareTransfer {
				defaultStorage = st.ID
				break
			}
		}
	}
	if defaultStorage == "" && len(storages) > 0 {
		defaultStorage = storages[0].ID
	}

	defaultSavePath := activeSearchDefaultSavePath
	defaultHexPoolSavePath := ""
	defaultDownloader := ""
	autoOrganize := false
	autoGenerateStrm := false
	orgSourcePaths := make([]string, 0)
	if deps.cfg != nil {
		if sp := strings.TrimSpace(deps.cfg.Organizer.ShareTransfer.SavePath); sp != "" {
			defaultSavePath = sp
		}
		defaultHexPoolSavePath = deps.cfg.HexPool.EffectiveReceiveDir()
		defaultDownloader = strings.TrimSpace(deps.cfg.Subscription.DefaultDownloaderID)
		autoOrganize = deps.cfg.Organizer.ShareTransfer.AutoOrganize
		autoGenerateStrm = deps.cfg.Organizer.ShareTransfer.AutoGenerateStrm
		seenOrg := make(map[string]struct{})
		for _, task := range deps.cfg.Organizer.Tasks {
			if !task.Enabled {
				continue
			}
			sp := strings.TrimSpace(task.SourcePath)
			if sp == "" {
				continue
			}
			if _, ok := seenOrg[sp]; !ok {
				seenOrg[sp] = struct{}{}
				orgSourcePaths = append(orgSourcePaths, sp)
			}
		}
	}
	if defaultDownloader == "" && len(downloaders) > 0 {
		defaultDownloader = downloaders[0].ID
	}

	c.JSON(http.StatusOK, gin.H{
		"sources":         sources,
		"hexpool_enabled": hexpoolEnabled,
		"storages":        storages,
		"downloaders":     downloaders,
		"defaults": searchMetaDefaults{
			StorageID:            defaultStorage,
			SavePath:             defaultSavePath,
			HexPoolSavePath:      defaultHexPoolSavePath,
			DownloaderID:         defaultDownloader,
			AutoOrganize:         autoOrganize,
			AutoGenerateStrm:     autoGenerateStrm,
			OrganizerSourcePaths: orgSourcePaths,
		},
	})
}

func searchSourcesActiveHandler(c *gin.Context) {
	deps, err := sourceSearchDepsFactory()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var req activeSourceSearchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	req.Query = strings.TrimSpace(req.Query)
	req.Kind = strings.ToLower(strings.TrimSpace(req.Kind))
	if req.Kind != "movie" && req.Kind != "tv" {
		req.Kind = ""
	}
	if req.Query == "" && req.TMDBID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入搜索关键词或指定 TMDB ID"})
		return
	}
	limit := req.LimitPerSource
	if limit <= 0 {
		limit = activeSearchDefaultLimit
	}
	if limit > activeSearchMaxLimit {
		limit = activeSearchMaxLimit
	}

	selectedSet := make(map[string]struct{}, len(req.SourceIDs))
	for _, id := range req.SourceIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			selectedSet[trimmed] = struct{}{}
		}
	}

	type fanTask struct {
		sourceID   string
		sourceName string
		pluginType string
		isHexPool  bool
	}
	tasks := make([]fanTask, 0)
	if deps.sources != nil {
		for _, src := range deps.sources.ListActiveSources() {
			if !hasCapability(src.Capabilities, vfsplugin.CapSourceSearch) {
				continue
			}
			if len(selectedSet) > 0 {
				if _, ok := selectedSet[src.ID]; !ok {
					continue
				}
			}
			tasks = append(tasks, fanTask{
				sourceID:   src.ID,
				sourceName: firstNonEmpty(src.Name, src.ID),
				pluginType: src.PluginType,
			})
		}
	}

	includeHexPool := isHexPoolSearchEnabled(deps.cfg)
	if req.IncludeHexPool != nil {
		includeHexPool = *req.IncludeHexPool && isHexPoolSearchEnabled(deps.cfg)
	} else if len(selectedSet) > 0 {
		// If the caller explicitly chose a subset of source_ids without setting include_hexpool,
		// only include HexPool when "hexpool" is in source_ids.
		_, includeHexPool = selectedSet["hexpool"]
		includeHexPool = includeHexPool && isHexPoolSearchEnabled(deps.cfg)
	}
	if includeHexPool && deps.delivery != nil {
		tasks = append(tasks, fanTask{
			sourceID:   "hexpool",
			sourceName: "HexPool 协作",
			pluginType: "hexpool",
			isHexPool:  true,
		})
	}

	if len(tasks) == 0 {
		c.JSON(http.StatusOK, gin.H{
			"items":        []activeSearchResultItem{},
			"source_stats": []activeSearchSourceStat{},
			"total":        0,
			"deduplicated": 0,
		})
		return
	}

	type fanOutcome struct {
		task      fanTask
		items     []vfsplugin.SourceItem
		warnings  []string
		err       error
		latencyMs int64
	}

	outcomes := make([]fanOutcome, len(tasks))
	sem := make(chan struct{}, activeSearchFanOutConcurrency)
	var wg sync.WaitGroup
	for idx, t := range tasks {
		wg.Add(1)
		go func(i int, task fanTask) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			started := time.Now()
			callCtx, cancel := context.WithTimeout(c.Request.Context(), activeSearchPerSourceTimeout)
			defer cancel()

			var resItems []vfsplugin.SourceItem
			var warnings []string
			var callErr error
			if task.isHexPool {
				resItems, callErr = deps.delivery.SearchHexPool(callCtx, req.TMDBID, req.Kind, req.Query)
			} else {
				resp, sErr := deps.sources.SearchSource(callCtx, task.sourceID, vfsplugin.SourceSearchRequest{
					Query:    req.Query,
					TMDBID:   req.TMDBID,
					IMDbID:   strings.TrimSpace(req.IMDbID),
					DoubanID: strings.TrimSpace(req.DoubanID),
					Kind:     req.Kind,
					Year:     req.Year,
					Season:   req.Season,
					Episode:  req.Episode,
					Limit:    limit,
				})
				callErr = sErr
				if resp != nil {
					resItems = resp.Items
					warnings = resp.Warnings
				}
			}
			outcomes[i] = fanOutcome{
				task:      task,
				items:     resItems,
				warnings:  warnings,
				err:       callErr,
				latencyMs: time.Since(started).Milliseconds(),
			}
		}(idx, t)
	}
	wg.Wait()

	stats := make([]activeSearchSourceStat, 0, len(outcomes))
	merged := make([]activeSearchResultItem, 0)
	byFP := make(map[string]int)
	rawKept := 0
	filteredTotal := 0

	for _, out := range outcomes {
		st := activeSearchSourceStat{
			SourceID:   out.task.sourceID,
			SourceName: out.task.sourceName,
			PluginType: out.task.pluginType,
			LatencyMs:  out.latencyMs,
			Warnings:   out.warnings,
		}
		if out.err != nil {
			st.Error = out.err.Error()
			if store != nil {
				hexlog.New("warn", "subscription", "source_search.source_error").
					Narrative("主动搜源「%s」在资源源 %s 查询失败：%v", firstNonEmpty(req.Query, fmt.Sprintf("TMDB #%d", req.TMDBID)), out.task.sourceName, out.err).
					Group("搜源",
						hexlog.F("资源源", out.task.sourceName),
						hexlog.Mono("源类型", out.task.pluginType),
						hexlog.Mono("关键词", req.Query),
						hexlog.F("TMDB", fmt.Sprintf("%d", req.TMDBID)),
						hexlog.F("耗时", fmt.Sprintf("%dms", out.latencyMs)),
					).
					Emit(store)
			}
		}

		for _, raw := range out.items {
			item, cand, parsed := buildActiveSearchResultItem(out.task.sourceID, out.task.sourceName, out.task.pluginType, raw)
			relevant, relScore := evaluateActiveSearchRelevance(req, out.task.pluginType, raw, item, cand, parsed)
			if !relevant {
				st.FilteredCount++
				filteredTotal++
				if !req.IncludeUnmatched {
					continue
				}
				relScore = 10
			}
			item.RelevanceScore = relScore
			st.Count++
			rawKept++

			if existingIdx, dup := byFP[item.Fingerprint]; dup {
				mergeDuplicateSearchResult(&merged[existingIdx], item)
				continue
			}
			byFP[item.Fingerprint] = len(merged)
			merged = append(merged, item)
		}
		stats = append(stats, st)
	}

	sortActiveSearchResults(merged)

	c.JSON(http.StatusOK, gin.H{
		"items":          merged,
		"source_stats":   stats,
		"total":          len(merged),
		"deduplicated":   rawKept - len(merged),
		"filtered_count": filteredTotal,
	})
}

func previewShareFilesHandler(c *gin.Context) {
	deps, err := sourceSearchDepsFactory()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var req sharePreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	req.ShareURL = strings.TrimSpace(req.ShareURL)
	receiveCode := strings.TrimSpace(req.ReceiveCode)
	var unlockedCost int
	var alreadyUnlocked bool
	if req.ShareURL == "" {
		resolvedURL, resolvedCode, cost, already, uErr := resolveLazySourceLink(
			c.Request.Context(), deps, req.SourceInstanceID, req.ExternalID, req.PayloadToken, true,
		)
		if uErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": uErr.Error()})
			return
		}
		req.ShareURL = resolvedURL
		if receiveCode == "" {
			receiveCode = resolvedCode
		}
		unlockedCost = cost
		alreadyUnlocked = already
	}
	if req.ShareURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "分享链接不能为空"})
		return
	}
	storageID := resolveEffective115StorageID(deps, req.StorageID)
	if storageID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未找到支持分享转存的 115 存储账号，请先在设置中配置"})
		return
	}
	callCtx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()

	files, shareTitle, err := deps.delivery.ListShareFiles(callCtx, storageID, req.ShareURL, receiveCode)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, subscription.ErrShareExpired) || errors.Is(err, subscription.ErrShareBanned) {
			status = http.StatusBadRequest
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	if files == nil {
		files = []subscription.ShareFileEntry{}
	}
	c.JSON(http.StatusOK, gin.H{
		"share_title":      shareTitle,
		"storage_id":       storageID,
		"files":            files,
		"share_url":        req.ShareURL,
		"receive_code":     receiveCode,
		"cost_points":      unlockedCost,
		"already_unlocked": alreadyUnlocked,
	})
}

func dispatchSourceItemHandler(c *gin.Context) {
	deps, err := sourceSearchDepsFactory()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var req sourceDispatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "share_transfer":
		dispatchShareTransfer(c, deps, req)
	case "cloud_offline":
		dispatchCloudOffline(c, deps, req)
	case "downloader_submit":
		dispatchDownloaderSubmit(c, deps, req)
	case "hexpool_receive":
		dispatchHexPoolReceive(c, deps, req)
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "不支持的直发动作: " + req.Action})
	}
}

// ---- Dispatch implementations ----

func buildPipelineHintFromDispatch(hint *sourceDispatchMediaHint) subscription.MediaPipelineHint {
	out := subscription.MediaPipelineHint{
		Origin: "active_search",
	}
	if hint == nil {
		return out
	}
	out.TMDBID = hint.TMDBID
	out.MediaType = strings.ToLower(strings.TrimSpace(hint.MediaType))
	out.CanonicalTitle = strings.TrimSpace(hint.CanonicalTitle)
	out.OriginalTitle = strings.TrimSpace(hint.OriginalTitle)
	out.Year = hint.Year
	if out.MediaType == "tv" && hint.SeasonNumber != nil && *hint.SeasonNumber > 0 {
		out.SeasonNumber = hint.SeasonNumber
	}
	return out
}

func dispatchShareTransfer(c *gin.Context, deps *sourceSearchDeps, req sourceDispatchRequest) {
	shareURL := strings.TrimSpace(req.Item.DownloadURL)
	receiveCode := strings.TrimSpace(req.Item.ReceiveCode)
	var unlockedCost int
	var alreadyUnlocked bool
	if shareURL == "" && (strings.TrimSpace(req.Item.PayloadToken) != "" || (strings.TrimSpace(req.Item.SourceInstanceID) != "" && strings.TrimSpace(req.Item.ExternalID) != "")) {
		resolvedURL, resolvedCode, cost, already, uErr := resolveLazySourceLink(
			c.Request.Context(), deps, req.Item.SourceInstanceID, req.Item.ExternalID, req.Item.PayloadToken, true,
		)
		if uErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": uErr.Error()})
			return
		}
		shareURL = resolvedURL
		if receiveCode == "" {
			receiveCode = resolvedCode
		}
		unlockedCost = cost
		alreadyUnlocked = already
	}
	if shareURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "分享链接不能为空"})
		return
	}
	storageID := resolveEffective115StorageID(deps, req.StorageID)
	if storageID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未找到支持分享转存的 115 存储账号"})
		return
	}
	savePath := strings.TrimSpace(req.SavePath)
	if savePath == "" && deps.cfg != nil {
		savePath = strings.TrimSpace(deps.cfg.Organizer.ShareTransfer.SavePath)
	}
	if savePath == "" {
		savePath = activeSearchDefaultSavePath
	}

	callCtx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
	defer cancel()

	outcome, err := deps.delivery.TransferShare(callCtx, subscription.ShareTransferRequest{
		StorageID:    storageID,
		ShareURL:     shareURL,
		ReceiveCode:  receiveCode,
		Provider:     firstNonEmpty(req.Item.Provider, string(vfsplugin.Kind115)),
		SavePath:     savePath,
		FileIDs:      req.FileIDs,
		FileNames:    req.FileNames,
		PipelineHint: buildPipelineHintFromDispatch(req.MediaHint),
	})
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, subscription.ErrShareExpired) || errors.Is(err, subscription.ErrShareBanned) || errors.Is(err, subscription.ErrQuotaExceeded) {
			status = http.StatusBadRequest
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	if store != nil {
		hexlog.New("info", "subscription", "source_search.share_transfer").
			Narrative("主动搜源直转 115 分享「%s」至 %s", firstNonEmpty(req.Item.Title, shareURL), outcome.SavePath).
			Group("投递",
				hexlog.F("存储", storageID),
				hexlog.Mono("保存目录", outcome.SavePath),
				hexlog.F("挑文件数", fmt.Sprintf("%d", len(req.FileIDs))),
				hexlog.F("流水线任务", fmt.Sprintf("#%d", outcome.PipelineJobID)),
			).
			Emit(store)
	}

	msg := fmt.Sprintf("已转存到 %s", outcome.SavePath)
	if outcome.AlreadyReceived {
		msg = fmt.Sprintf("目标目录 %s 已存在该分享文件", outcome.SavePath)
	}
	if unlockedCost > 0 {
		msg = fmt.Sprintf("已消耗 %d 积分解锁，%s", unlockedCost, msg)
	}
	if outcome.PipelineJobID > 0 {
		msg += "，已进入自动整理队列"
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":                true,
		"action":            "share_transfer",
		"message":           msg,
		"save_path":         outcome.SavePath,
		"received_file_ids": outcome.ReceivedFileIDs,
		"already_received":  outcome.AlreadyReceived,
		"pipeline_job_id":   outcome.PipelineJobID,
		"unlocked_url":      shareURL,
		"receive_code":      receiveCode,
		"cost_points":       unlockedCost,
		"already_unlocked":  alreadyUnlocked,
	})
}

func dispatchCloudOffline(c *gin.Context, deps *sourceSearchDeps, req sourceDispatchRequest) {
	rawURL := strings.TrimSpace(req.Item.DownloadURL)
	if rawURL == "" {
		rawURL = strings.TrimSpace(req.Item.ED2K)
	}
	var unlockedCost int
	var alreadyUnlocked bool
	if rawURL == "" && (strings.TrimSpace(req.Item.PayloadToken) != "" || (strings.TrimSpace(req.Item.SourceInstanceID) != "" && strings.TrimSpace(req.Item.ExternalID) != "")) {
		resolvedURL, _, cost, already, uErr := resolveLazySourceLink(
			c.Request.Context(), deps, req.Item.SourceInstanceID, req.Item.ExternalID, req.Item.PayloadToken, true,
		)
		if uErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": uErr.Error()})
			return
		}
		rawURL = resolvedURL
		unlockedCost = cost
		alreadyUnlocked = already
	}
	if rawURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少磁力或 ED2K 链接"})
		return
	}
	storageID := resolveEffectiveOfflineStorageID(deps, req.StorageID)
	if storageID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未找到支持云端离线的 115 存储账号"})
		return
	}
	savePath := strings.TrimSpace(req.SavePath)
	if savePath == "" && deps.cfg != nil {
		savePath = strings.TrimSpace(deps.cfg.Organizer.ShareTransfer.SavePath)
	}

	callCtx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()

	pipeHint := buildPipelineHintFromDispatch(req.MediaHint)
	taskID, err := deps.delivery.SubmitCloudOffline(callCtx, subscription.CloudOfflineRequest{
		StorageID:    storageID,
		URL:          rawURL,
		SavePath:     savePath,
		PipelineHint: pipeHint,
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	manualOfflineTracker.Track(manualCloudOfflineEntry{
		StorageID:    storageID,
		TaskID:       taskID,
		RawURL:       rawURL,
		SavePath:     savePath,
		PipelineHint: pipeHint,
	})

	if store != nil {
		hexlog.New("info", "subscription", "source_search.cloud_offline").
			Narrative("主动搜源已提交 115 云端离线任务「%s」", firstNonEmpty(req.Item.Title, rawURL)).
			Group("投递",
				hexlog.F("存储", storageID),
				hexlog.Mono("保存目录", firstNonEmpty(savePath, "/")),
				hexlog.Mono("离线任务", taskID),
			).
			Emit(store)
	}

	msg := fmt.Sprintf("已提交至 %s 云端离线下载", storageID)
	if unlockedCost > 0 {
		msg = fmt.Sprintf("已消耗 %d 积分解锁，%s", unlockedCost, msg)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":               true,
		"action":           "cloud_offline",
		"message":          msg,
		"task_id":          taskID,
		"save_path":        savePath,
		"unlocked_url":     rawURL,
		"cost_points":      unlockedCost,
		"already_unlocked": alreadyUnlocked,
	})
}

func dispatchDownloaderSubmit(c *gin.Context, deps *sourceSearchDeps, req sourceDispatchRequest) {
	if deps.downloaders == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "下载器服务未初始化"})
		return
	}
	dlID := strings.TrimSpace(req.DownloaderID)
	if dlID == "" && deps.cfg != nil {
		dlID = strings.TrimSpace(deps.cfg.Subscription.DefaultDownloaderID)
	}
	if dlID == "" {
		if active := deps.downloaders.ListActiveDownloaders(); len(active) > 0 {
			dlID = active[0].ID
		}
	}
	if dlID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "尚未配置并启用任何下载器插件（qBittorrent / Transmission）"})
		return
	}

	sourceInstID := strings.TrimSpace(req.Item.SourceInstanceID)
	externalID := strings.TrimSpace(req.Item.ExternalID)
	downloadURL := strings.TrimSpace(req.Item.DownloadURL)

	if tok := strings.TrimSpace(req.Item.PayloadToken); tok != "" {
		ref, ok := resolveSourcePayloadToken(tok)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "种子检索令牌已过期，请重新点击搜索后再试"})
			return
		}
		if ref.SourceInstanceID != "" {
			sourceInstID = ref.SourceInstanceID
		}
		if ref.ExternalID != "" {
			externalID = ref.ExternalID
		}
		if ref.DownloadURL != "" {
			downloadURL = ref.DownloadURL
		}
	}

	if strings.HasPrefix(strings.ToLower(downloadURL), "ed2k://") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ED2K 链接不支持推送 BT 下载器，请使用 115 云端离线"})
		return
	}

	callCtx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
	defer cancel()

	submitReq := vfsplugin.DownloaderSubmitRequest{
		InfoHash: strings.TrimSpace(req.Item.InfoHash),
		SavePath: strings.TrimSpace(req.SavePath),
		Tags:     []string{activeSearchDefaultDispatchTag},
		Paused:   req.Paused,
	}

	if strings.HasPrefix(strings.ToLower(downloadURL), "magnet:?") {
		submitReq.Kind = "magnet"
		submitReq.Magnet = downloadURL
		if submitReq.InfoHash == "" {
			submitReq.InfoHash = vfsplugin.ExtractMagnetInfoHash(downloadURL)
		}
	} else {
		if deps.sources == nil || sourceInstID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "缺少源插件实例信息，无法拉取种子文件"})
			return
		}
		payload, err := deps.sources.FetchSourcePayload(callCtx, sourceInstID, vfsplugin.SourcePayloadRequest{
			ExternalID:      externalID,
			DownloadURL:     downloadURL,
			AllowPaidUnlock: true,
		})
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "拉取种子/解锁链接失败: " + err.Error()})
			return
		}
		if payload == nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "源插件返回了空的种子载荷"})
			return
		}
		switch strings.ToLower(strings.TrimSpace(payload.Kind)) {
		case "magnet":
			submitReq.Kind = "magnet"
			submitReq.Magnet = firstNonEmpty(payload.Magnet, payload.URL)
			if submitReq.InfoHash == "" {
				submitReq.InfoHash = strings.TrimSpace(payload.InfoHash)
			}
		case "link":
			u := strings.TrimSpace(payload.URL)
			if strings.HasPrefix(strings.ToLower(u), "magnet:?") {
				submitReq.Kind = "magnet"
				submitReq.Magnet = u
				if submitReq.InfoHash == "" {
					submitReq.InfoHash = vfsplugin.ExtractMagnetInfoHash(u)
				}
			} else {
				c.JSON(http.StatusBadRequest, gin.H{"error": "该资源解锁后不是磁力/种子链接，请使用 115 转存或离线"})
				return
			}
		case "torrent":
			submitReq.Kind = "torrent"
			submitReq.PayloadB64 = strings.TrimSpace(payload.PayloadB64)
			if submitReq.InfoHash == "" {
				submitReq.InfoHash = strings.TrimSpace(payload.InfoHash)
			}
		default:
			if strings.TrimSpace(payload.PayloadB64) != "" {
				submitReq.Kind = "torrent"
				submitReq.PayloadB64 = strings.TrimSpace(payload.PayloadB64)
			} else if mag := firstNonEmpty(payload.Magnet, payload.URL); strings.HasPrefix(strings.ToLower(mag), "magnet:?") {
				submitReq.Kind = "magnet"
				submitReq.Magnet = mag
			} else {
				c.JSON(http.StatusBadGateway, gin.H{"error": "无法识别源插件返回的种子载荷类型: " + payload.Kind})
				return
			}
		}
	}

	resp, err := deps.downloaders.Submit(callCtx, dlID, submitReq)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "推送下载器失败: " + err.Error()})
		return
	}
	if req.MediaHint != nil {
		downloadCompleteOrganizer.RegisterHint(dlID, firstNonEmpty(resp.InfoHash, submitReq.InfoHash), buildPipelineHintFromDispatch(req.MediaHint))
	}

	dlName := dlID
	for _, dl := range deps.downloaders.ListActiveDownloaders() {
		if strings.EqualFold(dl.ID, dlID) {
			dlName = firstNonEmpty(dl.Name, dl.ID)
			break
		}
	}

	if store != nil {
		hexlog.New("info", "subscription", "source_search.downloader_submit").
			Narrative("主动搜源已推送「%s」至下载器 %s", firstNonEmpty(req.Item.Title, resp.Name, resp.InfoHash), dlName).
			Group("投递",
				hexlog.F("下载器", dlName),
				hexlog.Mono("InfoHash", resp.InfoHash),
				hexlog.F("来源", firstNonEmpty(sourceInstID, req.Item.Provider)),
			).
			Emit(store)
	}

	msg := fmt.Sprintf("已推送到下载器 %s", dlName)
	if resp.AlreadyExists {
		msg = fmt.Sprintf("下载器 %s 中已存在该任务", dlName)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":             true,
		"action":         "downloader_submit",
		"message":        msg,
		"downloader_id":  dlID,
		"info_hash":      resp.InfoHash,
		"name":           resp.Name,
		"already_exists": resp.AlreadyExists,
	})
}

func dispatchHexPoolReceive(c *gin.Context, deps *sourceSearchDeps, req sourceDispatchRequest) {
	sha1Hex := strings.TrimSpace(req.Item.SHA1)
	if sha1Hex == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 HexPool 文件 SHA1"})
		return
	}
	storageID := resolveEffective115StorageID(deps, req.StorageID)
	callCtx, cancel := context.WithTimeout(c.Request.Context(), 60*time.Second)
	defer cancel()

	outcome, err := deps.delivery.ReceiveHexPool(callCtx, subscription.HexPoolRapidRequest{
		StorageID:    storageID,
		SHA1:         sha1Hex,
		FileName:     strings.TrimSpace(req.Item.Title),
		FileSize:     req.Item.SizeBytes,
		SavePath:     strings.TrimSpace(req.SavePath),
		PipelineHint: buildPipelineHintFromDispatch(req.MediaHint),
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	msg := fmt.Sprintf("HexPool 秒传完成：%s", outcome.SavePath)
	if outcome.AlreadyReceived {
		msg = fmt.Sprintf("目标目录 %s 已存在相同文件", outcome.SavePath)
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":               true,
		"action":           "hexpool_receive",
		"message":          msg,
		"save_path":        outcome.SavePath,
		"remote_path":      outcome.RemotePath,
		"already_received": outcome.AlreadyReceived,
	})
}

// ---- Helpers ----

// resolveLazySourceLink unlocks a protected/lazy-unlock source item (e.g. Dian115 share/offline)
// via FetchSourcePayload when the user initiates share_preview, share_transfer, or cloud_offline.
func resolveLazySourceLink(
	ctx context.Context,
	deps *sourceSearchDeps,
	sourceInstID, externalID, payloadToken string,
	allowPaidUnlock bool,
) (resolvedURL string, receiveCode string, costPoints int, alreadyUnlocked bool, err error) {
	sourceInstID = strings.TrimSpace(sourceInstID)
	externalID = strings.TrimSpace(externalID)
	downloadURL := ""

	if tok := strings.TrimSpace(payloadToken); tok != "" {
		ref, ok := resolveSourcePayloadToken(tok)
		if !ok {
			return "", "", 0, false, fmt.Errorf("资源解锁令牌已过期，请重新点击搜索后再试")
		}
		if ref.SourceInstanceID != "" {
			sourceInstID = ref.SourceInstanceID
		}
		if ref.ExternalID != "" {
			externalID = ref.ExternalID
		}
		if ref.DownloadURL != "" {
			downloadURL = ref.DownloadURL
		}
	}
	if deps == nil || deps.sources == nil || sourceInstID == "" || externalID == "" {
		return "", "", 0, false, fmt.Errorf("缺少源插件实例或资源标识，无法按需解锁")
	}

	callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	payload, fErr := deps.sources.FetchSourcePayload(callCtx, sourceInstID, vfsplugin.SourcePayloadRequest{
		ExternalID:      externalID,
		DownloadURL:     downloadURL,
		AllowPaidUnlock: allowPaidUnlock,
	})
	if fErr != nil {
		return "", "", 0, false, fmt.Errorf("解锁资源链接失败: %w", fErr)
	}
	if payload == nil {
		return "", "", 0, false, fmt.Errorf("源插件返回了空的解锁结果")
	}
	resolvedURL = firstNonEmpty(payload.URL, payload.Magnet)
	if resolvedURL == "" {
		return "", "", 0, false, fmt.Errorf("源插件解锁成功但未返回有效链接")
	}
	return resolvedURL, strings.TrimSpace(payload.ReceiveCode), payload.CostPoints, payload.AlreadyUnlocked, nil
}

func hasCapability(caps []vfsplugin.Capability, target vfsplugin.Capability) bool {
	for _, cap := range caps {
		if cap == target {
			return true
		}
	}
	return false
}

func isHexPoolSearchEnabled(cfg *gcfg.Config) bool {
	return cfg != nil && cfg.HexPool.Enabled &&
		strings.TrimSpace(cfg.HexPool.PoolURL) != "" &&
		strings.TrimSpace(cfg.HexPool.NodeToken) != ""
}

func collectSearchMetaStorages(cfg *gcfg.Config, delivery sourceSearchDelivery) []searchMetaStorage {
	if cfg == nil {
		return []searchMetaStorage{}
	}
	out := make([]searchMetaStorage, 0)
	seen := make(map[string]struct{})
	add := func(id, name, typ string, aliases []string) {
		id = strings.TrimSpace(id)
		name = firstNonEmpty(strings.TrimSpace(name), id)
		if id == "" {
			return
		}
		key := strings.ToLower(id)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		seen[strings.ToLower(name)] = struct{}{}
		supportsShare := delivery != nil && delivery.SupportsShareTransfer(id)
		supportsOffline := delivery != nil && delivery.SupportsOfflineDownload(id)
		out = append(out, searchMetaStorage{
			ID:                      id,
			Name:                    name,
			Type:                    typ,
			SupportsShareTransfer:   supportsShare,
			SupportsOfflineDownload: supportsOffline,
			Aliases:                 aliases,
		})
	}
	for _, inst := range cfg.Plugins.Instances {
		if !inst.Enabled || inst.NormalizedCategory() != "storage" {
			continue
		}
		add(firstNonEmpty(inst.ID, inst.Name), inst.Name, inst.Type, nil)
	}
	for _, acc := range cfg.LogicalMain115Accounts() {
		add(acc.Name, acc.Name, string(vfsplugin.Kind115), acc.Aliases)
	}
	return out
}

func resolveEffective115StorageID(deps *sourceSearchDeps, requested string) string {
	if reqID := strings.TrimSpace(requested); reqID != "" {
		return reqID
	}
	if deps.cfg != nil {
		if def := strings.TrimSpace(deps.cfg.Subscription.DefaultStorageID); def != "" && (deps.delivery == nil || deps.delivery.SupportsShareTransfer(def)) {
			return def
		}
	}
	for _, st := range collectSearchMetaStorages(deps.cfg, deps.delivery) {
		if st.SupportsShareTransfer {
			return st.ID
		}
	}
	return ""
}

func resolveEffectiveOfflineStorageID(deps *sourceSearchDeps, requested string) string {
	if reqID := strings.TrimSpace(requested); reqID != "" {
		return reqID
	}
	if deps.cfg != nil {
		if def := strings.TrimSpace(deps.cfg.Subscription.DefaultStorageID); def != "" && (deps.delivery == nil || deps.delivery.SupportsOfflineDownload(def)) {
			return def
		}
	}
	for _, st := range collectSearchMetaStorages(deps.cfg, deps.delivery) {
		if st.SupportsOfflineDownload {
			return st.ID
		}
	}
	return ""
}

func normalizeActiveSourceKind(raw vfsplugin.SourceItem) string {
	kind := strings.ToLower(strings.TrimSpace(raw.SourceKind))
	dlLower := strings.ToLower(strings.TrimSpace(raw.DownloadURL))
	provLower := strings.ToLower(strings.TrimSpace(raw.Provider))
	switch kind {
	case "hexpool", "hexpool_rapid":
		return "hexpool"
	case "cloud_share":
		return "cloud_share"
	case "torrent":
		return "torrent"
	case "magnet":
		if strings.HasPrefix(dlLower, "ed2k://") || provLower == "ed2k" || (raw.ED2K != "" && !strings.HasPrefix(dlLower, "magnet:?")) {
			return "ed2k"
		}
		return "magnet"
	case "ed2k":
		return "ed2k"
	}
	if raw.SHA1 != "" && provLower == "115" && dlLower == "" {
		return "hexpool"
	}
	if strings.HasPrefix(dlLower, "ed2k://") || raw.ED2K != "" {
		return "ed2k"
	}
	if strings.HasPrefix(dlLower, "magnet:?") {
		return "magnet"
	}
	if extract115ShareCode(raw.DownloadURL) != "" {
		return "cloud_share"
	}
	return "torrent"
}

func extract115ShareCode(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	if sc, _, err := parse115ShareLink(rawURL); err == nil && sc != "" {
		return strings.ToLower(sc)
	}
	if m := shareTransferShareCodeRE.FindStringSubmatch(rawURL); len(m) == 2 {
		return strings.ToLower(strings.TrimSpace(m[1]))
	}
	return ""
}

func is115ShareItem(kind, provider, downloadURL string) bool {
	if kind != "cloud_share" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(provider), string(vfsplugin.Kind115)) {
		return true
	}
	return extract115ShareCode(downloadURL) != ""
}

func computeActiveSearchFingerprint(sourceKind, provider string, raw vfsplugin.SourceItem) string {
	switch sourceKind {
	case "hexpool":
		if s := strings.ToLower(strings.TrimSpace(raw.SHA1)); s != "" {
			return "hexpool:" + s
		}
	case "cloud_share":
		if is115ShareItem(sourceKind, provider, raw.DownloadURL) {
			if sc := extract115ShareCode(raw.DownloadURL); sc != "" {
				return "share:115:" + sc
			}
		}
		if norm := normalizeURLForDedup(raw.DownloadURL); norm != "" {
			return "share:" + strings.ToLower(provider) + ":" + norm
		}
		if ext := strings.TrimSpace(raw.ExternalID); ext != "" {
			return "unlock:" + strings.ToLower(provider) + ":" + ext
		}
	case "ed2k":
		if u := strings.ToLower(strings.TrimSpace(firstNonEmpty(raw.ED2K, raw.DownloadURL))); u != "" {
			sum := sha256.Sum256([]byte(u))
			return "ed2k:" + hex.EncodeToString(sum[:12])
		}
		if ext := strings.TrimSpace(raw.ExternalID); ext != "" {
			return "unlock:ed2k:" + ext
		}
	case "magnet", "torrent":
		ih := strings.ToLower(strings.TrimSpace(raw.InfoHash))
		if ih == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw.DownloadURL)), "magnet:?") {
			ih = strings.ToLower(vfsplugin.ExtractMagnetInfoHash(raw.DownloadURL))
		}
		if ih != "" {
			return "bt:" + ih
		}
		if ext := strings.TrimSpace(raw.ExternalID); ext != "" {
			return "src:" + strings.ToLower(provider) + ":" + ext
		}
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.Join([]string{
		sourceKind,
		strings.TrimSpace(provider),
		strings.TrimSpace(raw.Title),
		strings.TrimSpace(raw.DownloadURL),
		strings.TrimSpace(raw.DetailURL),
	}, "|"))))
	return "hash:" + hex.EncodeToString(sum[:12])
}

func normalizeURLForDedup(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return strings.ToLower(raw)
	}
	u.Fragment = ""
	return strings.ToLower(strings.TrimRight(u.Host+u.Path, "/"))
}

func buildActiveSearchResultItem(sourceID, sourceName, pluginType string, raw vfsplugin.SourceItem) (activeSearchResultItem, matcher.CandidateInput, matcher.ParsedCandidate) {
	kind := normalizeActiveSourceKind(raw)
	provider := strings.TrimSpace(raw.Provider)
	if provider == "" {
		provider = pluginType
	}
	if kind == "cloud_share" && is115ShareItem(kind, provider, raw.DownloadURL) {
		provider = string(vfsplugin.Kind115)
	}

	fp := computeActiveSearchFingerprint(kind, provider, raw)
	cand := matcher.CandidateInput{
		Fingerprint:    fp,
		SourceKind:     kind,
		Provider:       provider,
		Category:       raw.Category,
		Title:          raw.Title,
		Subtitle:       raw.Subtitle,
		IMDbID:         raw.IMDbID,
		DoubanID:       raw.DoubanID,
		TMDBID:         raw.TMDBID,
		SeasonHint:     raw.Season,
		EpisodeHint:    raw.Episode,
		SizeBytes:      raw.SizeBytes,
		Seeders:        raw.Seeders,
		DownloadFactor: raw.DownloadFactor,
		HitAndRun:      raw.HitAndRun,
		FilesHint:      raw.FilesHint,
	}
	parsed := matcher.ParseCandidate(cand)

	actions := make([]string, 0, 3)
	dlURLForClient := strings.TrimSpace(raw.DownloadURL)
	payloadToken := ""

	requiresUnlock := raw.RequiresUnlock && dlURLForClient == ""
	unlockCost := raw.UnlockCost
	if !requiresUnlock || raw.Unlocked {
		unlockCost = 0
	}

	switch kind {
	case "hexpool":
		if strings.TrimSpace(raw.SHA1) != "" {
			actions = append(actions, "hexpool_receive")
		}
	case "cloud_share":
		if is115ShareItem(kind, provider, raw.DownloadURL) {
			actions = append(actions, "share_transfer", "share_preview")
		}
		if requiresUnlock {
			payloadToken = mintSourcePayloadToken(sourceID, raw.ExternalID, "")
		} else if dlURLForClient != "" {
			actions = append(actions, "copy_link")
		}
	case "ed2k":
		actions = append(actions, "cloud_offline")
		if requiresUnlock {
			payloadToken = mintSourcePayloadToken(sourceID, raw.ExternalID, "")
		} else if dlURLForClient != "" || raw.ED2K != "" {
			actions = append(actions, "copy_link")
		}
	case "magnet":
		actions = append(actions, "downloader_submit", "cloud_offline")
		if requiresUnlock {
			payloadToken = mintSourcePayloadToken(sourceID, raw.ExternalID, "")
		} else if dlURLForClient != "" {
			actions = append(actions, "copy_link")
		}
	case "torrent":
		actions = append(actions, "downloader_submit")
		// Redact PT download URLs (which may contain passkey/downhash) behind a short-lived token.
		if strings.EqualFold(pluginType, "pt") {
			payloadToken = mintSourcePayloadToken(sourceID, raw.ExternalID, dlURLForClient)
			dlURLForClient = ""
		} else if dlURLForClient != "" {
			payloadToken = mintSourcePayloadToken(sourceID, raw.ExternalID, dlURLForClient)
		}
	}

	return activeSearchResultItem{
		Fingerprint:      fp,
		SourceInstanceID: sourceID,
		SourceName:       sourceName,
		PluginType:       pluginType,
		SourceNames:      []string{sourceName},
		ExternalID:       strings.TrimSpace(raw.ExternalID),
		SourceKind:       kind,
		Provider:         provider,
		Category:         strings.TrimSpace(raw.Category),
		Title:            strings.TrimSpace(raw.Title),
		Subtitle:         strings.TrimSpace(raw.Subtitle),
		DetailURL:        strings.TrimSpace(raw.DetailURL),
		DownloadURL:      dlURLForClient,
		PayloadToken:     payloadToken,
		ReceiveCode:      strings.TrimSpace(raw.ReceiveCode),
		SHA1:             strings.TrimSpace(raw.SHA1),
		ED2K:             strings.TrimSpace(raw.ED2K),
		InfoHash:         strings.TrimSpace(raw.InfoHash),
		TMDBID:           raw.TMDBID,
		SizeBytes:        raw.SizeBytes,
		Seeders:          raw.Seeders,
		Leechers:         raw.Leechers,
		PublishedAt:      raw.PublishedAt,
		DownloadFactor:   raw.DownloadFactor,
		HitAndRun:        raw.HitAndRun,
		OnlineHolders:    raw.OnlineHolders,
		RequiresUnlock:   requiresUnlock,
		UnlockCost:       unlockCost,
		Unlocked:         raw.Unlocked,
		Parsed: activeSearchParsedMeta{
			Resolution:        parsed.Resolution,
			SourceTier:        parsed.SourceTier,
			VideoCodec:        parsed.VideoCodec,
			HDRFormats:        parsed.HDRFormats,
			SubtitleLanguages: parsed.SubtitleLanguages,
			AudioLanguages:    parsed.AudioLanguages,
			ReleaseGroup:      parsed.ReleaseGroup,
			Season:            parsed.Season,
			Episodes:          parsed.Episodes,
			IsSeasonPack:      parsed.IsSeasonPack,
			Year:              parsed.Year,
		},
		Actions: actions,
	}, cand, parsed
}

var activeSearchSubtitleNoiseMarkers = []string{
	"简介", "剧情", "评分", "主演", "演员", "导演", "编剧", "语言", "地区", "制片国家", "类型", "首播", "上映", "又名", "豆瓣", "imdb", "tmdb",
}

func containsCJKRunes(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

func containsLatinRunes(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

func normalizeSpacedWords(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	lastSpace := true
	for _, r := range raw {
		if r >= 0xFF01 && r <= 0xFF5E {
			r = r - 0xFEE0
		} else if r == 0x3000 {
			r = ' '
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(unicode.ToLower(r))
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

// extractSubtitleHeader trims long synopsis/metadata sections from Telegram-style subtitles
// so keyword matching only considers actual title/alias headers.
func extractSubtitleHeader(subtitle, pluginType string) string {
	s := strings.TrimSpace(subtitle)
	if s == "" {
		return ""
	}
	if strings.EqualFold(pluginType, "pt") {
		return s
	}
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	lower := strings.ToLower(s)
	cut := len(s)
	for _, marker := range activeSearchSubtitleNoiseMarkers {
		if pos := strings.Index(lower, marker); pos >= 0 && pos < cut {
			cut = pos
		}
	}
	s = strings.TrimSpace(s[:cut])
	if len([]rune(s)) > 80 {
		return ""
	}
	return s
}

func collectActiveSearchAliases(req activeSourceSearchRequest) []string {
	seen := make(map[string]struct{}, 4)
	var out []string
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		norm := matcher.NormalizeTitle(raw)
		if norm == "" {
			return
		}
		if _, ok := seen[norm]; ok {
			return
		}
		seen[norm] = struct{}{}
		out = append(out, raw)
	}
	add(req.Query)
	add(req.OriginalTitle)
	for _, al := range req.Aliases {
		add(al)
	}
	return out
}

func textMatchesAlias(text, alias string) bool {
	aliasNorm := matcher.NormalizeTitle(alias)
	if len([]rune(aliasNorm)) < 2 {
		return false
	}
	if containsCJKRunes(aliasNorm) {
		textNorm := matcher.NormalizeTitle(text)
		return textNorm != "" && strings.Contains(textNorm, aliasNorm)
	}
	// For Latin/ASCII queries, prefer word-boundary matching to avoid "up" matching "super".
	textWords := normalizeSpacedWords(text)
	aliasWords := normalizeSpacedWords(alias)
	if aliasWords != "" && textWords != "" {
		if strings.Contains(" "+textWords+" ", " "+aliasWords+" ") {
			return true
		}
	}
	if len([]rune(aliasNorm)) >= 4 {
		textNorm := matcher.NormalizeTitle(text)
		if textNorm != "" && strings.Contains(textNorm, aliasNorm) {
			return true
		}
	}
	return false
}

// evaluateActiveSearchRelevance evaluates whether a candidate returned by a source plugin
// actually matches the user's active search request, preventing noisy full-text matches
// (such as Telegram CJK tokenization hits inside synopses) from polluting search results.
func evaluateActiveSearchRelevance(
	req activeSourceSearchRequest,
	pluginType string,
	raw vfsplugin.SourceItem,
	item activeSearchResultItem,
	cand matcher.CandidateInput,
	parsed matcher.ParsedCandidate,
) (bool, int) {
	if item.SourceKind == "hexpool" {
		return true, 100
	}

	cat := strings.ToLower(strings.TrimSpace(raw.Category))
	if req.Kind == "movie" && cat == "tv" {
		return false, 0
	}
	if req.Kind == "tv" && cat == "movie" {
		return false, 0
	}

	// Exact external ID match wins; explicit conflict rejects.
	if req.TMDBID > 0 && raw.TMDBID > 0 {
		if req.TMDBID == raw.TMDBID {
			if req.Kind == "movie" && cat != "movie" && (parsed.Season > 0 || len(parsed.Episodes) > 0 || parsed.IsSeasonPack) {
				return false, 0
			}
			return true, 100
		}
		return false, 0
	}
	if req.IMDbID != "" && strings.TrimSpace(raw.IMDbID) != "" {
		if strings.EqualFold(strings.TrimSpace(req.IMDbID), strings.TrimSpace(raw.IMDbID)) {
			return true, 98
		}
		return false, 0
	}
	if req.DoubanID != "" && strings.TrimSpace(raw.DoubanID) != "" {
		if strings.TrimSpace(req.DoubanID) == strings.TrimSpace(raw.DoubanID) {
			return true, 96
		}
		return false, 0
	}

	aliases := collectActiveSearchAliases(req)
	if len(aliases) == 0 {
		return true, 70
	}

	// Level 1: strict identity matcher (handles trad/simp folding, title segmentation, year/season rules).
	media := matcher.MediaIdentity{
		Kind:          req.Kind,
		TMDBID:        req.TMDBID,
		IMDbID:        strings.TrimSpace(req.IMDbID),
		DoubanID:      strings.TrimSpace(req.DoubanID),
		Title:         req.Query,
		OriginalTitle: strings.TrimSpace(req.OriginalTitle),
		Aliases:       req.Aliases,
		Year:          req.Year,
	}
	if m := matcher.MatchIdentity(media, cand, parsed); m.Matched {
		score := int(m.Confidence*100 + 0.5)
		if score < 72 {
			score = 72
		}
		if score > 99 {
			score = 99
		}
		return true, score
	}

	// Reject obvious year mismatches for unverified candidates.
	if req.Year > 0 && parsed.Year > 0 {
		if req.Kind == "movie" {
			diff := parsed.Year - req.Year
			if diff < 0 {
				diff = -diff
			}
			if diff > 2 {
				return false, 0
			}
		} else if req.Kind == "tv" {
			if parsed.Year < req.Year-1 {
				return false, 0
			}
		}
	}

	// Level 2: contiguous keyword presence in the title or short non-synopsis subtitle header.
	subHeader := extractSubtitleHeader(raw.Subtitle, pluginType)
	for _, al := range aliases {
		if textMatchesAlias(raw.Title, al) {
			return true, 65
		}
		if subHeader != "" && textMatchesAlias(subHeader, al) {
			return true, 60
		}
	}

	// Level 3: cross-script tolerance when caller searched only in CJK (without original_title)
	// and a non-TG source (e.g. PT/BT/PanSou) returned a pure-English release title with no year/kind conflict.
	if !strings.EqualFold(pluginType, "tg") {
		hasCJKQuery := false
		hasLatinQuery := false
		for _, al := range aliases {
			if containsCJKRunes(al) {
				hasCJKQuery = true
			}
			if containsLatinRunes(al) {
				hasLatinQuery = true
			}
		}
		if hasCJKQuery && !hasLatinQuery && !containsCJKRunes(raw.Title) && !containsCJKRunes(subHeader) {
			return true, 45
		}
	}

	return false, 0
}

func mergeDuplicateSearchResult(dst *activeSearchResultItem, incoming activeSearchResultItem) {
	if dst == nil {
		return
	}
	found := false
	for _, name := range dst.SourceNames {
		if name == incoming.SourceName {
			found = true
			break
		}
	}
	if !found && incoming.SourceName != "" {
		dst.SourceNames = append(dst.SourceNames, incoming.SourceName)
	}
	if dst.ReceiveCode == "" && incoming.ReceiveCode != "" {
		dst.ReceiveCode = incoming.ReceiveCode
	}
	if dst.SizeBytes == 0 && incoming.SizeBytes > 0 {
		dst.SizeBytes = incoming.SizeBytes
	}
	if dst.DetailURL == "" && incoming.DetailURL != "" {
		dst.DetailURL = incoming.DetailURL
	}
	if dst.Subtitle == "" && incoming.Subtitle != "" {
		dst.Subtitle = incoming.Subtitle
	}
	if dst.Seeders == nil && incoming.Seeders != nil {
		dst.Seeders = incoming.Seeders
	} else if dst.Seeders != nil && incoming.Seeders != nil && *incoming.Seeders > *dst.Seeders {
		dst.Seeders = incoming.Seeders
	}
	if incoming.PublishedAt > dst.PublishedAt {
		dst.PublishedAt = incoming.PublishedAt
	}
	if incoming.RelevanceScore > dst.RelevanceScore {
		dst.RelevanceScore = incoming.RelevanceScore
	}
}

func activeSearchRelevanceTier(score int) int {
	switch {
	case score >= 70:
		return 0
	case score >= 55:
		return 1
	case score >= 30:
		return 2
	default:
		return 3
	}
}

func activeSearchKindRank(item activeSearchResultItem) int {
	switch item.SourceKind {
	case "hexpool":
		return 0
	case "cloud_share":
		if strings.EqualFold(item.Provider, string(vfsplugin.Kind115)) {
			return 1
		}
		return 4
	case "torrent":
		return 2
	case "magnet", "ed2k":
		return 3
	default:
		return 5
	}
}

func resolutionRank(res string) int {
	switch strings.ToLower(strings.TrimSpace(res)) {
	case "2160p":
		return 4
	case "1080p":
		return 3
	case "720p":
		return 2
	case "480p":
		return 1
	default:
		return 0
	}
}

func sortActiveSearchResults(items []activeSearchResultItem) {
	sort.SliceStable(items, func(i, j int) bool {
		ti, tj := activeSearchRelevanceTier(items[i].RelevanceScore), activeSearchRelevanceTier(items[j].RelevanceScore)
		if ti != tj {
			return ti < tj
		}
		ri, rj := activeSearchKindRank(items[i]), activeSearchKindRank(items[j])
		if ri != rj {
			return ri < rj
		}
		resi, resj := resolutionRank(items[i].Parsed.Resolution), resolutionRank(items[j].Parsed.Resolution)
		if resi != resj {
			return resi > resj
		}
		// Prefer already-unlocked / zero-cost items over paid-unlock items at equal rank & resolution.
		ci, cj := 0, 0
		if items[i].RequiresUnlock {
			ci = items[i].UnlockCost
		}
		if items[j].RequiresUnlock {
			cj = items[j].UnlockCost
		}
		if ci != cj {
			return ci < cj
		}
		si, sj := 0, 0
		if items[i].Seeders != nil {
			si = *items[i].Seeders
		}
		if items[j].Seeders != nil {
			sj = *items[j].Seeders
		}
		if si != sj {
			return si > sj
		}
		if items[i].PublishedAt != items[j].PublishedAt {
			return items[i].PublishedAt > items[j].PublishedAt
		}
		return items[i].SizeBytes > items[j].SizeBytes
	})
}
