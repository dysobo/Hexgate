package server

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/emby"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/gin-gonic/gin"
)

var embyShadowMu sync.Mutex

const embyShadowSyncStateName = "emby_shadow_episodes"
const embyShadowIncrementalLookback = 24 * time.Hour
const embyShadowSyncTimeout = 15 * time.Minute
const maxEmbyMultiEpisodeSpan = 50

type embyShadowSyncResult struct {
	Total         int  `json:"total"`
	Saved         int  `json:"saved"`
	Stale         int  `json:"stale"`
	Full          bool `json:"full"`
	SkippedNoTMDB int  `json:"skipped_no_tmdb,omitempty"`
}

type embyEpisodeStatusResponse struct {
	TMDBID          int    `json:"tmdb_id"`
	SeasonNumber    int    `json:"season_number"`
	EpisodeCount    int    `json:"episode_count"`
	LibraryEpisodes []int  `json:"library_episodes"`
	ShadowUpdatedAt string `json:"shadow_updated_at,omitempty"`
}

func syncEmbyShadow(ctx context.Context, full bool) (embyShadowSyncResult, error) {
	result := embyShadowSyncResult{Full: full}
	if store == nil || store.DB == nil {
		return result, fmt.Errorf("数据库未初始化")
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		return result, err
	}
	client := emby.NewClient(cfg.Emby.URL, cfg.Emby.APIKey)
	if !client.Configured() {
		return result, fmt.Errorf("Emby 未配置")
	}

	db := store.DB.WithContext(ctx)
	// 在拉取开始前记录水位基准，避免同步耗时期间新入库的集掉出增量窗口。
	syncStartedAt := time.Now()

	var lastSynced *time.Time
	if !full {
		var err error
		lastSynced, err = store.EmbyShadowEpisodes.LastSynced(db, embyShadowSyncStateName)
		if err != nil {
			return result, err
		}
		existingCount, err := store.EmbyShadowEpisodes.Count(db)
		if err != nil {
			return result, err
		}
		if existingCount == 0 || lastSynced == nil {
			lastSynced = nil
			result.Full = true
		} else {
			lookback := lastSynced.Add(-embyShadowIncrementalLookback)
			lastSynced = &lookback
		}
	}

	seriesTMDB := make(map[string]int)
	var items []emby.EpisodeLibraryItem
	if result.Full {
		seriesList, err := client.Series(ctx)
		if err != nil {
			return result, fmt.Errorf("拉取 Emby 剧集列表失败: %w", err)
		}
		for _, s := range seriesList {
			seriesTMDB[strings.TrimSpace(s.ID)] = embyProviderTMDBID(s.ProviderIDs)
		}
		items, err = client.TVEpisodesForShadow(ctx, nil)
		if err != nil {
			return result, fmt.Errorf("拉取 Emby 全量剧集分集失败: %w", err)
		}
	} else {
		items, err = client.TVEpisodesForShadow(ctx, lastSynced)
		if err != nil {
			return result, fmt.Errorf("拉取 Emby 增量分集失败: %w", err)
		}
		// 补扫近期元数据变更的剧集（例如先入库、后补刮削/修正 Series TMDB ID 时，
		// Emby 往往只更新 Series 的 DateLastSaved 而不会更新底下 Episode 的 DateLastSaved）。
		updatedSeries, err := client.SeriesUpdatedAfter(ctx, lastSynced)
		if err != nil {
			return result, fmt.Errorf("拉取 Emby 近期变更剧集失败: %w", err)
		}
		seenItemIDs := make(map[string]struct{}, len(items))
		for _, item := range items {
			seenItemIDs[item.ID] = struct{}{}
		}
		for _, s := range updatedSeries {
			seriesID := strings.TrimSpace(s.ID)
			if seriesID == "" {
				continue
			}
			tmdbID := embyProviderTMDBID(s.ProviderIDs)
			seriesTMDB[seriesID] = tmdbID
			if tmdbID <= 0 {
				continue
			}
			seriesEpisodes, err := client.TVEpisodesBySeriesIDForShadow(ctx, seriesID)
			if err != nil {
				return result, fmt.Errorf("补拉变更剧集 %s 分集失败: %w", seriesID, err)
			}
			for _, ep := range seriesEpisodes {
				if _, dup := seenItemIDs[ep.ID]; dup {
					continue
				}
				seenItemIDs[ep.ID] = struct{}{}
				items = append(items, ep)
			}
		}
	}

	// 批量补查尚未命中的 SeriesID（例如增量拉取到的分集所属剧集，或全量同步间隙新增的剧集）。
	// 任何查询失败直接返回错误，严禁静默跳过或推进水位。
	missingSeriesSet := make(map[string]struct{})
	missingSeriesIDs := make([]string, 0)
	for _, item := range items {
		seriesID := strings.TrimSpace(item.SeriesID)
		if seriesID == "" {
			continue
		}
		if _, ok := seriesTMDB[seriesID]; ok {
			continue
		}
		if _, queued := missingSeriesSet[seriesID]; queued {
			continue
		}
		missingSeriesSet[seriesID] = struct{}{}
		missingSeriesIDs = append(missingSeriesIDs, seriesID)
	}
	if len(missingSeriesIDs) > 0 {
		fetched, err := client.ItemsProviderIDs(ctx, missingSeriesIDs)
		if err != nil {
			return result, fmt.Errorf("批量查询剧集 TMDB ID 失败: %w", err)
		}
		for _, seriesID := range missingSeriesIDs {
			if info, ok := fetched[seriesID]; ok && info != nil {
				seriesTMDB[seriesID] = embyProviderTMDBID(info.ProviderIDs)
			} else {
				seriesTMDB[seriesID] = 0
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return result, err
	}

	episodes := make([]database.EmbyShadowEpisode, 0, len(items))
	totalScanned := 0
	for _, item := range items {
		span := embyEpisodeSpan(item)
		totalScanned += span
		seriesID := strings.TrimSpace(item.SeriesID)
		tmdbID := seriesTMDB[seriesID]
		if tmdbID <= 0 {
			result.SkippedNoTMDB += span
			continue
		}
		episodes = append(episodes, expandEmbyShadowEpisodes(item, tmdbID, syncStartedAt)...)
	}
	result.Total = totalScanned
	episodes = dedupeEmbyShadowEpisodes(episodes)
	existingKeys, err := store.EmbyShadowEpisodes.FindExistingKeys(db, episodes)
	if err != nil {
		return result, err
	}
	newCount := 0
	for _, ep := range episodes {
		key := fmt.Sprintf("%d-%d-%d", ep.TMDBID, ep.SeasonNumber, ep.EpisodeNumber)
		if !existingKeys[key] {
			newCount++
		}
	}
	result.Saved = newCount
	if err := store.EmbyShadowEpisodes.UpsertBatch(db, episodes); err != nil {
		return result, err
	}
	if err := store.EmbyShadowEpisodes.SetLastSynced(db, embyShadowSyncStateName, syncStartedAt); err != nil {
		return result, err
	}
	if result.Full {
		deleted, err := store.EmbyShadowEpisodes.DeleteStale(db, syncStartedAt.Add(-24*time.Hour))
		if err != nil {
			return result, err
		}
		result.Stale = int(deleted)
	}
	return result, nil
}

// embyShadowEpisodeCount 统计 Emby 影子库中该剧（可限定季）已入库的集数。
func embyShadowEpisodeCount(tmdbID, seasonNumber int) int {
	if tmdbID <= 0 || store == nil || store.DB == nil {
		return 0
	}
	episodes, err := store.EmbyShadowEpisodes.ListEpisodes(store.DB, tmdbID, seasonNumber)
	if err != nil {
		return 0
	}
	seen := map[int]bool{}
	for _, ep := range episodes {
		if ep.EpisodeNumber > 0 {
			seen[ep.EpisodeNumber] = true
		}
	}
	return len(seen)
}

// tvLibraryCoverage describes how much of a TV season is already in Emby shadow.
// Complete is true only when Total is known and every episode in [Start, Total] is present.
type tvLibraryCoverage struct {
	Season   int
	Start    int
	Total    int
	Have     []int
	Complete bool
}

func loadTVLibraryCoverage(ctx context.Context, tmdbID, seasonNumber, startEpisodeNumber, totalEpisodeCount int) (tvLibraryCoverage, error) {
	cov := tvLibraryCoverage{
		Season: seasonNumber,
		Start:  startEpisodeNumber,
		Total:  totalEpisodeCount,
	}
	if cov.Start < 1 {
		cov.Start = 1
	}
	if tmdbID <= 0 || store == nil || store.DB == nil {
		return cov, nil
	}
	episodes, err := store.EmbyShadowEpisodes.ListEpisodes(store.DB, tmdbID, seasonNumber)
	if err != nil {
		return cov, err
	}
	seen := map[int]bool{}
	for _, ep := range episodes {
		if ep.EpisodeNumber > 0 {
			seen[ep.EpisodeNumber] = true
		}
	}
	have := make([]int, 0, len(seen))
	for number := range seen {
		have = append(have, number)
	}
	sort.Ints(have)
	cov.Have = have
	if cov.Total <= 0 {
		return cov, nil
	}
	for ep := cov.Start; ep <= cov.Total; ep++ {
		if !seen[ep] {
			return cov, nil
		}
	}
	cov.Complete = true
	return cov, nil
}

func movieInEmbyLibrary(ctx context.Context, tmdbID int) (bool, error) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		return false, err
	}
	client := emby.NewClient(cfg.Emby.URL, cfg.Emby.APIKey)
	if !client.Configured() {
		return false, nil
	}
	return client.MovieExistsByTMDBID(ctx, tmdbID)
}

func triggerEmbyShadowSync(c *gin.Context) {
	if !embyShadowMu.TryLock() {
		c.JSON(409, gin.H{"error": "Emby 影子库同步已在运行"})
		return
	}
	defer embyShadowMu.Unlock()
	// 与 HTTP 请求生命周期解耦，避免用户关闭页面、刷新或反向代理超时导致全量同步半途中止。
	ctx, cancel := context.WithTimeout(context.Background(), embyShadowSyncTimeout)
	defer cancel()
	result, err := syncEmbyShadow(ctx, true)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	emitEmbyShadowSyncLog("全量", "手动", result)
	c.JSON(200, gin.H{"result": result})
}

func runEmbyShadowSync(reason string, full bool) {
	if !embyShadowMu.TryLock() {
		hexlog.New("info", "emby", "emby.shadow_sync_skipped").
			Narrative("已跳过本次 Emby 影子库同步（触发：%s），当前已有同步任务正在运行", firstNonEmpty(reason, "未知")).
			Group("同步", hexlog.F("触发", firstNonEmpty(reason, "未知"))).
			Emit(store)
		return
	}
	defer embyShadowMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), embyShadowSyncTimeout)
	defer cancel()
	result, err := syncEmbyShadow(ctx, full)
	if err != nil {
		mode := "增量"
		if full {
			mode = "全量"
		}
		hexlog.New("warn", "emby", "emby.shadow_sync_failed").
			Narrative("Emby 影子库%s同步失败（触发：%s）", mode, firstNonEmpty(reason, "未知")).
			Group("同步", hexlog.F("模式", mode), hexlog.F("触发", firstNonEmpty(reason, "未知"))).
			Error(err).
			Emit(store)
		return
	}
	mode := "增量"
	if result.Full {
		mode = "全量"
	}
	emitEmbyShadowSyncLog(mode, firstNonEmpty(reason, "自动"), result)
	if result.Saved > 0 || result.Stale > 0 {
		go reconcileActiveSubscriptionsFromEmby()
	}
}

func reconcileActiveSubscriptionsFromEmby() {
	if store == nil {
		return
	}
	if !subscriptionTickMu.TryLock() {
		return
	}
	defer subscriptionTickMu.Unlock()
	svc, err := newSubscriptionServiceForRequest()
	if err != nil || svc == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, _ = svc.ReconcileAllActiveSubscriptions(ctx)
}

func emitEmbyShadowSyncLog(mode, trigger string, result embyShadowSyncResult) {
	entry := hexlog.New("success", "emby", "emby.shadow_sync")
	changeSummary := hexlog.SummarizeCounts(
		hexlog.CountPart{Label: "入库", Count: result.Saved, Unit: "集"},
		hexlog.CountPart{Label: "清理过期", Count: result.Stale, Unit: "集"},
		hexlog.CountPart{Label: "跳过无 TMDB", Count: result.SkippedNoTMDB, Unit: "集"},
	)
	if changeSummary != "" {
		entry.Narrative("Emby 影子库%s同步已对齐：%s", mode, changeSummary)
	} else {
		entry.Narrative("Emby 影子库%s同步完毕，库内 %d 集均已对齐", mode, result.Total)
	}
	entry.Metric("库内", fmt.Sprintf("%d 集", result.Total))
	if result.Saved > 0 {
		entry.Metric("入库", fmt.Sprintf("+%d 集", result.Saved), "good")
	}
	if result.Stale > 0 {
		entry.Metric("清理", fmt.Sprintf("%d 集", result.Stale))
	}
	if result.SkippedNoTMDB > 0 {
		entry.Metric("无 TMDB", fmt.Sprintf("%d 集", result.SkippedNoTMDB), "warn")
	}
	entry.
		Group("同步", hexlog.F("模式", mode), hexlog.F("触发", trigger)).
		Data("total", result.Total).
		Data("saved", result.Saved).
		Data("stale", result.Stale).
		Data("skipped_no_tmdb", result.SkippedNoTMDB).
		Emit(store)
}

func embyEpisodeSpan(item emby.EpisodeLibraryItem) int {
	if item.IndexNumberEnd <= item.IndexNumber {
		return 1
	}
	span := item.IndexNumberEnd - item.IndexNumber + 1
	if span > maxEmbyMultiEpisodeSpan {
		return maxEmbyMultiEpisodeSpan
	}
	return span
}

func expandEmbyShadowEpisodes(item emby.EpisodeLibraryItem, tmdbID int, seenAt time.Time) []database.EmbyShadowEpisode {
	span := embyEpisodeSpan(item)
	out := make([]database.EmbyShadowEpisode, 0, span)
	for offset := 0; offset < span; offset++ {
		out = append(out, database.EmbyShadowEpisode{
			ItemID:            item.ID,
			SeriesID:          item.SeriesID,
			SeriesName:        item.SeriesName,
			TMDBID:            tmdbID,
			SeasonNumber:      item.ParentIndexNumber,
			EpisodeNumber:     item.IndexNumber + offset,
			Path:              item.Path,
			EmbyDateCreated:   item.DateCreated,
			EmbyDateLastSaved: item.DateLastSaved,
			SeenAt:            seenAt,
		})
	}
	return out
}

func dedupeEmbyShadowEpisodes(episodes []database.EmbyShadowEpisode) []database.EmbyShadowEpisode {
	type episodeKey struct {
		tmdbID  int
		season  int
		episode int
	}
	seen := make(map[episodeKey]int, len(episodes))
	deduped := make([]database.EmbyShadowEpisode, 0, len(episodes))
	for _, ep := range episodes {
		key := episodeKey{tmdbID: ep.TMDBID, season: ep.SeasonNumber, episode: ep.EpisodeNumber}
		if index, ok := seen[key]; ok {
			deduped[index] = ep
			continue
		}
		seen[key] = len(deduped)
		deduped = append(deduped, ep)
	}
	return deduped
}

func embyProviderTMDBID(providerIDs map[string]string) int {
	for key, value := range providerIDs {
		if !strings.EqualFold(key, "Tmdb") && !strings.EqualFold(key, "TMDB") {
			continue
		}
		id, _ := strconv.Atoi(strings.TrimSpace(value))
		return id
	}
	return 0
}
