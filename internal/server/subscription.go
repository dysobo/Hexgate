package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/internal/pluginhost"
	"github.com/Qoo-330ml/Hexgate/internal/subscription"
	"github.com/Qoo-330ml/Hexgate/internal/subscription/matcher"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func newSubscriptionServiceForRequest() (*subscription.Service, error) {
	if store == nil {
		return nil, errors.New("数据库未初始化")
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		return nil, err
	}
	var tmdbClient *organizer.TMDBClient
	if strings.TrimSpace(cfg.Organizer.TMDBAPIKey) != "" {
		tmdbClient = organizer.NewTMDBClient(cfg.Organizer.TMDBAPIKey, cfg.Organizer.Language, cfg.Organizer.Region)
		_ = tmdbClient.SetProxy(cfg.System.Proxy)
	}
	doubanClient := organizer.NewDoubanClient()
	meta := subscription.NewDefaultMetadataProvider(tmdbClient, doubanClient)
	svc := subscription.NewService(store, meta, func() *gcfg.Config { return cfg })
	svc.SetSourceCatalog(&serverSourceCatalog{cfg: cfg})
	svc.SetDownloaderCatalog(&serverDownloaderCatalog{cfg: cfg})
	svc.SetDeliveryBackend(&serverDeliveryBackend{cfg: cfg})
	svc.SetPathMappingPersister(persistLearnedDownloaderPathMapping)
	return svc, nil
}

func discoverMediaHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	query := strings.TrimSpace(c.Query("q"))
	if query == "" {
		query = strings.TrimSpace(c.Query("query"))
	}
	kind := strings.TrimSpace(c.Query("kind"))
	year, _ := strconv.Atoi(c.Query("year"))
	results, err := svc.Discover(c.Request.Context(), query, kind, year)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"results": results})
}

func getSubscriptionHealthHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, svc.PipelineHealth())
}

func buildAvailableSubscriptionSources(cfg *gcfg.Config) []subscription.PrepareSourceOption {
	if cfg == nil {
		return []subscription.PrepareSourceOption{}
	}
	svc := subscription.NewService(nil, nil, func() *gcfg.Config { return cfg })
	svc.SetSourceCatalog(&serverSourceCatalog{cfg: cfg})
	return svc.AvailableSubscriptionSources()
}

func buildSubscriptionSettingsView(cfg *gcfg.Config) gin.H {
	return gin.H{
		"scheduler_enabled":              cfg.Subscription.EffectiveSchedulerEnabled(),
		"feed_poll_interval_minutes":     cfg.Subscription.EffectiveFeedPollIntervalMinutes(),
		"active_search_interval_minutes": cfg.Subscription.EffectiveActiveSearchIntervalMinutes(),
		"staging_dir":                    strings.TrimSpace(cfg.Subscription.StagingDir),
		"default_storage_id":             strings.TrimSpace(cfg.Subscription.DefaultStorageID),
		"resolved_default_storage_id":    subscription.ResolveDefaultStorageID(cfg),
		"default_downloader_id":          strings.TrimSpace(cfg.Subscription.DefaultDownloaderID),
		"available_sources":              buildAvailableSubscriptionSources(cfg),
	}
}

func getSubscriptionSettingsHandler(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": buildSubscriptionSettingsView(cfg)})
}

func putSubscriptionSettingsHandler(c *gin.Context) {
	var req struct {
		SchedulerEnabled        *bool   `json:"scheduler_enabled"`
		FeedPollIntervalMinutes *int    `json:"feed_poll_interval_minutes"`
		ActiveSearchIntervalMin *int    `json:"active_search_interval_minutes"`
		StagingDir              *string `json:"staging_dir"`
		DefaultStorageID        *string `json:"default_storage_id"`
		DefaultDownloaderID     *string `json:"default_downloader_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	var savedCfg *gcfg.Config
	if err := gcfg.Update(configPath, func(cfg *gcfg.Config) error {
		if req.SchedulerEnabled != nil {
			v := *req.SchedulerEnabled
			cfg.Subscription.SchedulerEnabled = &v
			cfg.Subscription.Enabled = v
		}
		if req.FeedPollIntervalMinutes != nil && *req.FeedPollIntervalMinutes > 0 {
			iv := *req.FeedPollIntervalMinutes
			if iv > 1440 {
				iv = 1440
			}
			cfg.Subscription.FeedPollIntervalMinutes = iv
		}
		if req.ActiveSearchIntervalMin != nil && *req.ActiveSearchIntervalMin > 0 {
			iv := *req.ActiveSearchIntervalMin
			if iv > 1440 {
				iv = 1440
			}
			cfg.Subscription.ActiveSearchIntervalMin = iv
		}
		if req.StagingDir != nil {
			cfg.Subscription.StagingDir = strings.TrimSpace(*req.StagingDir)
		}
		if req.DefaultStorageID != nil {
			cfg.Subscription.DefaultStorageID = strings.TrimSpace(*req.DefaultStorageID)
		}
		if req.DefaultDownloaderID != nil {
			cfg.Subscription.DefaultDownloaderID = strings.TrimSpace(*req.DefaultDownloaderID)
		}
		savedCfg = cfg
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if store != nil && req.SchedulerEnabled != nil {
		if *req.SchedulerEnabled {
			hexlog.New("info", "subscription", "sub.scheduler_enabled").
				Narrative("已开启订阅后台自动巡检（涵盖 PT 入云、RSS 轮询与定时补漏）").
				Group("配置", hexlog.F("巡检状态", "已开启")).
				Emit(store)
		} else {
			hexlog.New("warn", "subscription", "sub.scheduler_paused").
				Narrative("已暂停订阅后台自动巡检，目前仅保留手动触发").
				Group("配置", hexlog.F("巡检状态", "已暂停")).
				Emit(store)
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "订阅后台设置已保存",
		"data":    buildSubscriptionSettingsView(savedCfg),
	})
}

func prepareSubscriptionHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var req struct {
		Kind   string `json:"kind"`
		TMDBID int    `json:"tmdb_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	res, err := svc.PrepareSubscription(c.Request.Context(), req.Kind, req.TMDBID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, res)
}

func listSubscriptionsHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	items, err := svc.ListSubscriptions(c.Query("status"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscriptions": items})
}

func getSubscriptionScheduleHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	status := strings.TrimSpace(c.Query("status"))
	if status == "" {
		status = "all"
	}
	items, err := svc.ListSchedule(status)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"items": items,
		"today": time.Now().Format("2006-01-02"),
	})
}

func refreshSubscriptionMetadataHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	refreshed, rErr := svc.RefreshDueMetadata(c.Request.Context(), true)
	if rErr != nil && refreshed == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": rErr.Error()})
		return
	}
	warning := ""
	if rErr != nil {
		warning = rErr.Error()
	}
	c.JSON(http.StatusOK, gin.H{
		"refreshed": refreshed,
		"warning":   warning,
	})
}

func createSubscriptionHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var req subscription.CreateSubscriptionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	if req.Origin == "" {
		req.Origin = "web"
	}
	detail, reused, err := svc.CreateSubscription(c.Request.Context(), req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscription": detail, "reused": reused})
}

func getSubscriptionDetailHandler(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	detail, err := svc.GetSubscriptionDetail(id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "订阅不存在"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscription": detail})
}

func updateSubscriptionHandler(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rawBody, err := c.GetRawData()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "读取请求体失败"})
		return
	}
	var req subscription.UpdateSubscriptionRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &rawMap); err == nil {
		_, req.HasSeasons = rawMap["seasons"]
		_, req.HasEpisodeCaps = rawMap["episode_caps"]
		_, req.HasPinnedShares = rawMap["pinned_shares"]
		_, req.HasSourceIDs = rawMap["source_ids"]
	}
	detail, err := svc.UpdateSubscription(id, req)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "订阅不存在"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscription": detail})
}

func pauseSubscriptionHandler(c *gin.Context) {
	setSubscriptionPaused(c, true)
}

func resumeSubscriptionHandler(c *gin.Context) {
	setSubscriptionPaused(c, false)
}

func setSubscriptionPaused(c *gin.Context, paused bool) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	detail, err := svc.SetSubscriptionPaused(id, paused)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "订阅不存在"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscription": detail})
}

func deleteSubscriptionHandler(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if err := svc.DeleteSubscription(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func applyEpisodeFloorHandler(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var req struct {
		SeasonNumber int  `json:"season_number"`
		Floor        int  `json:"floor"`
		Dismiss      bool `json:"dismiss"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	detail, err := svc.ApplyEpisodeFloor(id, req.SeasonNumber, req.Floor, req.Dismiss)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscription": detail})
}

func listSubscriptionActivitiesHandler(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	items, total, err := svc.ListActivities(id, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"activities": items, "total": total})
}

func getSmartMemoryHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	mem, err := svc.GetSmartMemory()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, mem)
}

func updateSmartMemoryHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var req subscription.SmartMemoryView
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	updated, err := svc.UpdateSmartMemory(req)
	if err != nil {
		if errors.Is(err, database.ErrSmartMemoryConflict) {
			c.JSON(http.StatusConflict, gin.H{"error": "智能记忆已被其他会话更新，请刷新后重试"})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, updated)
}

func listSubscriptionRuleSetsHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rules, err := svc.ListRuleSets()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"rules": rules})
}

func saveSubscriptionRuleSetHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var req subscription.RuleSetView
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	if idStr := c.Param("id"); idStr != "" {
		id, ok := parseUintParam(c, "id")
		if !ok {
			return
		}
		req.ID = id
	}
	saved, err := svc.SaveRuleSet(req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"rule": saved})
}

func deleteSubscriptionRuleSetHandler(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if err := svc.DeleteRuleSet(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func listSubscriptionCandidatesHandler(c *gin.Context) {
	if store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "数据库未初始化"})
		return
	}
	query := c.Query("q")
	kind := c.Query("source_kind")
	tmdbID, _ := strconv.Atoi(c.Query("tmdb_id"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
	items, err := store.Subscriptions.ListCandidates(store.DB, query, kind, tmdbID, limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"candidates": items})
}

func evaluateSubscriptionCandidateHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var req matcher.CandidateInput
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	if req.SourceKind == "" {
		req.SourceKind = "cloud_share"
	}
	cand, evals, err := svc.IngestAndEvaluateCandidate(req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"candidate": cand, "matches": evals})
}

func ingestSubscriptionCandidatesHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	var req struct {
		SourceID string                 `json:"source_id"`
		Items    []vfsplugin.SourceItem `json:"items"`
		Dispatch *bool                  `json:"dispatch"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	if len(req.Items) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "items 不能为空"})
		return
	}
	sourceID := strings.TrimSpace(req.SourceID)
	if sourceID == "" {
		sourceID = "manual_ingest"
	}
	triggerMatch := true
	if req.Dispatch != nil {
		triggerMatch = *req.Dispatch
	}
	sum, err := svc.IngestSourceItems(c.Request.Context(), sourceID, req.Items, triggerMatch)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, sum)
}

func getSubscriptionFeedDemandHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	demands := svc.EvaluateSourceFeedDemand()
	if demands == nil {
		demands = []subscription.SourceFeedDemand{}
	}
	c.JSON(http.StatusOK, gin.H{"sources": demands})
}

func pollSubscriptionFeedsHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	// Manual feed poll defaults to ForceAll=true so users can inspect/test any enabled source on demand;
	// pass ?demand_only=1 or ?force=false to honor automatic demand/sleep filtering.
	forceAll := true
	if strings.EqualFold(strings.TrimSpace(c.Query("demand_only")), "1") ||
		strings.EqualFold(strings.TrimSpace(c.Query("demand_only")), "true") ||
		strings.EqualFold(strings.TrimSpace(c.Query("force")), "0") ||
		strings.EqualFold(strings.TrimSpace(c.Query("force")), "false") {
		forceAll = false
	}
	sum, err := svc.PollAllSourceFeedsWithOptions(c.Request.Context(), subscription.FeedPollOptions{ForceAll: forceAll})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, sum)
}

func searchSubscriptionNowHandler(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rep, err := svc.SearchAndDispatchSubscription(c.Request.Context(), id, true)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, rep)
}

func watchSubscriptionSharesNowHandler(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rep, err := svc.RunPinnedShareWatch(c.Request.Context(), id)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, rep)
}

func grabWantedNowHandler(c *gin.Context) {
	subID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	wantedID, ok := parseUintParam(c, "wanted_id")
	if !ok {
		return
	}
	var req struct {
		CandidateID uint `json:"candidate_id"`
	}
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
			return
		}
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rep, err := svc.GrabWantedItemNow(c.Request.Context(), subID, wantedID, req.CandidateID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, rep)
}

func reselectWantedHandler(c *gin.Context) {
	subID, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	wantedID, ok := parseUintParam(c, "wanted_id")
	if !ok {
		return
	}
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	detail, err := svc.ReselectWantedItem(subID, wantedID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscription": detail})
}

func pollOrganizingNowHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rep, err := svc.PollOrganizingWanted(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, rep)
}

func pollPTAttemptsNowHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rep, err := svc.PollPTAttempts(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, rep)
}

func listSubscriptionAttemptsHandler(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	if store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "数据库未初始化"})
		return
	}
	items, err := store.Subscriptions.ListAttemptsBySubscription(store.DB, id, 50)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"attempts": items})
}

func listDownloaderTasksHandler(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	cat := &serverDownloaderCatalog{cfg: cfg}
	targetID := strings.TrimSpace(c.Query("downloader_id"))
	category := strings.TrimSpace(c.Query("category"))

	downloaders := cat.ListActiveDownloaders()
	type downloaderTaskEntry struct {
		DownloaderID   string                   `json:"downloader_id"`
		DownloaderName string                   `json:"downloader_name"`
		Task           vfsplugin.DownloaderTask `json:"task"`
	}
	var all []downloaderTaskEntry
	var warnings []string

	for _, dl := range downloaders {
		if targetID != "" && !strings.EqualFold(dl.ID, targetID) && !strings.EqualFold(dl.Name, targetID) {
			continue
		}
		res, lErr := cat.ListTasks(c.Request.Context(), dl.ID, vfsplugin.DownloaderListRequest{Category: category})
		if lErr != nil {
			warnings = append(warnings, dl.Name+": "+lErr.Error())
			continue
		}
		if res != nil {
			for _, t := range res.Tasks {
				all = append(all, downloaderTaskEntry{
					DownloaderID:   dl.ID,
					DownloaderName: dl.Name,
					Task:           t,
				})
			}
		}
	}
	if all == nil {
		all = []downloaderTaskEntry{}
	}
	c.JSON(http.StatusOK, gin.H{"tasks": all, "warnings": warnings})
}

func getDownloaderStatusHandler(c *gin.Context) {
	instanceID := strings.TrimSpace(c.Param("instance_id"))
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	cat := &serverDownloaderCatalog{cfg: cfg}
	st, err := cat.GetStatus(c.Request.Context(), instanceID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, st)
}

func getDownloaderLandingHealthHandler(c *gin.Context) {
	svc, err := newSubscriptionServiceForRequest()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	checks := svc.CheckDownloaderLandingHealth()
	if checks == nil {
		checks = []subscription.LandingCheckResult{}
	}
	c.JSON(http.StatusOK, gin.H{"checks": checks})
}

type ephemeralDownloaderProbeClient struct {
	client     *vfsplugin.Client
	instanceID string
}

func (e *ephemeralDownloaderProbeClient) GetStatus(ctx context.Context) (*vfsplugin.DownloaderStatusResponse, error) {
	return e.client.GetDownloaderStatus(ctx, e.instanceID)
}

func (e *ephemeralDownloaderProbeClient) ListTasks(ctx context.Context, req vfsplugin.DownloaderListRequest) (*vfsplugin.DownloaderListResponse, error) {
	return e.client.ListDownloaderTasks(ctx, e.instanceID, req)
}

func (e *ephemeralDownloaderProbeClient) GetTorrent(ctx context.Context, req vfsplugin.DownloaderGetRequest) (*vfsplugin.DownloaderTask, error) {
	return e.client.GetDownloaderTorrent(ctx, e.instanceID, req)
}

func (e *ephemeralDownloaderProbeClient) Submit(ctx context.Context, req vfsplugin.DownloaderSubmitRequest) (*vfsplugin.DownloaderSubmitResponse, error) {
	return e.client.SubmitDownload(ctx, e.instanceID, req)
}

func (e *ephemeralDownloaderProbeClient) Recheck(ctx context.Context, infoHash string) error {
	return e.client.RecheckDownloaderTask(ctx, e.instanceID, infoHash)
}

func (e *ephemeralDownloaderProbeClient) DeleteTasks(ctx context.Context, req vfsplugin.DownloaderDeleteRequest) (*vfsplugin.DownloaderDeleteResponse, error) {
	return e.client.DeleteDownloaderTasks(ctx, e.instanceID, req)
}

func persistLearnedDownloaderPathMapping(downloaderID, remotePrefix, localPrefix string) error {
	dlID := strings.TrimSpace(downloaderID)
	rp := strings.TrimRight(strings.TrimSpace(remotePrefix), "/")
	lp := filepath.Clean(strings.TrimSpace(localPrefix))
	if rp == "" || lp == "" || lp == "." {
		return nil
	}
	return gcfg.Update(configPath, func(cfg *gcfg.Config) error {
		if dlID != "" {
			for i := range cfg.Plugins.Instances {
				inst := &cfg.Plugins.Instances[i]
				if inst.NormalizedCategory() != "downloader" {
					continue
				}
				if !strings.EqualFold(strings.TrimSpace(inst.ID), dlID) && !strings.EqualFold(strings.TrimSpace(inst.Name), dlID) {
					continue
				}
				if inst.Extra == nil {
					inst.Extra = map[string]any{}
				}
				curRemote := ""
				if v, ok := inst.Extra["default_save_path"]; ok && v != nil {
					curRemote = strings.TrimRight(strings.TrimSpace(fmt.Sprintf("%v", v)), "/")
				}
				if curRemote == "" || strings.EqualFold(curRemote, rp) {
					if curRemote == "" {
						inst.Extra["default_save_path"] = rp
					}
					if strings.TrimRight(filepath.ToSlash(lp), "/") == rp {
						delete(inst.Extra, "local_save_path")
					} else {
						inst.Extra["local_save_path"] = lp
					}
					return nil
				}
				break
			}
		}

		// Fallback: persist into subscription.downloader_path_mappings when task save_path is outside default_save_path.
		for i := range cfg.Subscription.DownloaderPathMappings {
			m := &cfg.Subscription.DownloaderPathMappings[i]
			if strings.EqualFold(strings.TrimSpace(m.DownloaderID), dlID) &&
				strings.EqualFold(strings.TrimRight(strings.TrimSpace(m.RemotePrefix), "/"), rp) {
				m.LocalPrefix = lp
				return nil
			}
		}
		cfg.Subscription.DownloaderPathMappings = append(cfg.Subscription.DownloaderPathMappings, gcfg.DownloaderPathMapping{
			DownloaderID: dlID,
			RemotePrefix: rp,
			LocalPrefix:  lp,
		})
		return nil
	})
}

type detectDownloaderPathRequest struct {
	InstanceID     string         `json:"instance_id,omitempty"`
	ID             string         `json:"id,omitempty"`
	Type           string         `json:"type,omitempty"`
	Name           string         `json:"name,omitempty"`
	BaseURL        string         `json:"base_url,omitempty"`
	Username       string         `json:"username,omitempty"`
	Password       string         `json:"password,omitempty"`
	InsecureTLS    bool           `json:"insecure_tls,omitempty"`
	Extra          map[string]any `json:"extra,omitempty"`
	RemoteSavePath string         `json:"remote_save_path,omitempty"`
	AutoSave       bool           `json:"auto_save,omitempty"`
}

func detectDownloaderPathHandler(c *gin.Context) {
	var req detectDownloaderPathRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	targetInstID := strings.TrimSpace(req.InstanceID)
	if targetInstID == "" {
		targetInstID = strings.TrimSpace(req.ID)
	}

	var savedInst *gcfg.PluginInstance
	if targetInstID != "" {
		for i := range cfg.Plugins.Instances {
			inst := &cfg.Plugins.Instances[i]
			if inst.NormalizedCategory() != "downloader" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(inst.ID), targetInstID) || strings.EqualFold(strings.TrimSpace(inst.Name), targetInstID) {
				savedInst = inst
				targetInstID = inst.ID
				break
			}
		}
	}

	remoteSavePath := strings.TrimSpace(req.RemoteSavePath)
	var hintDirs []string
	if req.Extra != nil {
		if remoteSavePath == "" {
			if v, ok := req.Extra["default_save_path"]; ok && v != nil {
				remoteSavePath = strings.TrimSpace(fmt.Sprintf("%v", v))
			}
		}
		if v, ok := req.Extra["local_save_path"]; ok && v != nil {
			if s := strings.TrimSpace(fmt.Sprintf("%v", v)); s != "" {
				hintDirs = append(hintDirs, s)
			}
		}
	}
	if savedInst != nil && savedInst.Extra != nil {
		if remoteSavePath == "" {
			if v, ok := savedInst.Extra["default_save_path"]; ok && v != nil {
				remoteSavePath = strings.TrimSpace(fmt.Sprintf("%v", v))
			}
		}
		if v, ok := savedInst.Extra["local_save_path"]; ok && v != nil {
			if s := strings.TrimSpace(fmt.Sprintf("%v", v)); s != "" {
				hintDirs = append(hintDirs, s)
			}
		}
	}

	var excludePaths []string
	if absData, err := filepath.Abs("data"); err == nil {
		excludePaths = append(excludePaths, absData)
	}
	for _, st := range cfg.Strm.Tasks {
		if d := strings.TrimSpace(st.OutputDir); d != "" {
			excludePaths = append(excludePaths, d)
		}
	}

	opts := subscription.PathDetectOptions{
		RemoteSavePath: remoteSavePath,
		HintLocalDirs:  hintDirs,
		ExcludePaths:   excludePaths,
	}

	var result *subscription.DownloaderPathDetectResult
	var detectErr error

	// If caller provided draft connection fields (create/edit dialog), test ephemerally so unsaved edits work.
	if strings.TrimSpace(req.BaseURL) != "" {
		pluginType := pluginhost.NormalizePluginType(req.Type)
		if pluginType == "" && savedInst != nil {
			pluginType = pluginhost.NormalizePluginType(savedInst.Type)
		}
		if pluginType == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "下载器类型不能为空"})
			return
		}
		draft := gcfg.PluginInstance{
			ID:          targetInstID,
			Name:        strings.TrimSpace(req.Name),
			Category:    "downloader",
			Type:        pluginType,
			Enabled:     true,
			BaseURL:     strings.TrimSpace(req.BaseURL),
			Username:    strings.TrimSpace(req.Username),
			Password:    req.Password,
			InsecureTLS: req.InsecureTLS,
			Extra:       req.Extra,
		}
		if draft.Password == "" && savedInst != nil {
			draft.Password = savedInst.Password
		}
		rpcCfg := toPluginRPCConfigWithSystem(draft, cfg.System.Proxy)
		detectErr = pluginhost.Default().WithEphemeralDownloaderClient(c.Request.Context(), rpcCfg, func(client *vfsplugin.Client, instanceID string) error {
			probeCli := &ephemeralDownloaderProbeClient{client: client, instanceID: instanceID}
			var rErr error
			result, rErr = subscription.DetectDownloaderPath(c.Request.Context(), probeCli, opts)
			return rErr
		})
	} else {
		if savedInst == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请提供下载器连接地址或有效的 instance_id"})
			return
		}
		probeCli := &subscription.CatalogProbeClient{
			Catalog:      &serverDownloaderCatalog{cfg: cfg},
			DownloaderID: savedInst.ID,
		}
		result, detectErr = subscription.DetectDownloaderPath(c.Request.Context(), probeCli, opts)
	}

	if detectErr != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("路径自动检测失败: %v", detectErr)})
		return
	}

	saved := false
	if req.AutoSave && result != nil && result.Detected && targetInstID != "" {
		if pErr := persistLearnedDownloaderPathMapping(targetInstID, result.RemoteSavePath, result.LocalSavePath); pErr == nil {
			saved = true
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"result": result,
		"saved":  saved,
	})
}

func parseUintParam(c *gin.Context, name string) (uint, bool) {
	v, err := strconv.ParseUint(c.Param(name), 10, 64)
	if err != nil || v == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的 ID"})
		return 0, false
	}
	return uint(v), true
}
