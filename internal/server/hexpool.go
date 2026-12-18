package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/hexpool"
	"github.com/Qoo-330ml/Hexgate/pkg/hexpoolproto"
)

var (
	hexPoolMgrMu sync.Mutex
	hexPoolMgr   *hexpool.Manager
)

func getHexPoolManager() *hexpool.Manager {
	hexPoolMgrMu.Lock()
	defer hexPoolMgrMu.Unlock()
	if hexPoolMgr == nil {
		hexPoolMgr = hexpool.NewManager(hexpool.ManagerOptions{
			Store: store,
			ConfigLoader: func() *gcfg.Config {
				cfg, err := gcfg.Load(configPath)
				if err != nil {
					return config
				}
				return cfg
			},
			DriverProvider: func(driverName string) (hexpool.RapidDriver, string, error) {
				return managed115Driver(driverName)
			},
			PipelineHook: func(ctx context.Context, driverName, remoteDir, fileName string, item hexpool.ReceiveItemRequest) {
				triggerHexPoolAutoPipeline(driverName, remoteDir, fileName, item)
			},
			Logger: logger,
		})
	}
	return hexPoolMgr
}

func startHexPoolManager() {
	getHexPoolManager().Start()
}

func reloadHexPoolManager() {
	getHexPoolManager().Reload()
}

func stopHexPoolManager() {
	hexPoolMgrMu.Lock()
	mgr := hexPoolMgr
	hexPoolMgrMu.Unlock()
	if mgr != nil {
		mgr.Stop()
	}
}

func triggerHexPoolAutoPipeline(driverName, remoteDir, fileName string, item hexpool.ReceiveItemRequest) {
	if orgService == nil {
		return
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil || cfg == nil {
		return
	}
	enqueueHexPoolPipelineJob(cfg, driverName, remoteDir, fileName, item)
}

func enqueueHexPoolPipelineJob(cfg *gcfg.Config, driverName, remoteDir, fileName string, item hexpool.ReceiveItemRequest) (uint, bool) {
	if cfg == nil {
		return 0, false
	}
	idx := -1
	var task gcfg.OrganizerTask
	if item.OrganizerTaskIndex != nil && *item.OrganizerTaskIndex >= 0 && *item.OrganizerTaskIndex < len(cfg.Organizer.Tasks) {
		idx = *item.OrganizerTaskIndex
		task = cfg.Organizer.Tasks[idx]
	} else if matchedIdx, matchedTask, err := findOrganizerTaskBySourcePathForDriver(cfg, remoteDir, driverName); err == nil {
		idx = matchedIdx
		task = matchedTask
	}
	if idx < 0 || !task.Enabled {
		return 0, false
	}

	mediaType := strings.ToLower(strings.TrimSpace(item.MediaType))
	hasLockedIdentity := item.TMDBID > 0 && (mediaType == "movie" || mediaType == "tv")
	trimmedFile := strings.TrimSpace(fileName)

	if store != nil && trimmedFile != "" {
		strmTasks := item.StrmTaskIndexes
		if len(strmTasks) == 0 {
			backend := &serverDeliveryBackend{cfg: cfg}
			strmTasks = backend.resolvePlaybackStrmTasks(task, item.PlaybackStorageID, driverName)
		}
		autoOrganize := true
		autoSTRM := cfg.Organizer.ShareTransfer.AutoGenerateStrm || len(strmTasks) > 0
		origin := strings.TrimSpace(item.Origin)
		if origin == "" {
			origin = "hexpool"
		}
		pipeReq := shareTransferRequest{
			SavePath:          remoteDir,
			SubscriptionID:    item.SubscriptionID,
			Origin:            origin,
			OverwriteExisting: item.OverwriteExisting,
		}
		var seasonPtr *int
		if hasLockedIdentity {
			pipeReq.TMDBID = item.TMDBID
			pipeReq.MediaType = mediaType
			pipeReq.CanonicalTitle = strings.TrimSpace(item.TMDBTitle)
			pipeReq.OriginalTitle = strings.TrimSpace(item.OriginalTitle)
			pipeReq.Year = item.TMDBYear
			if mediaType == "tv" && item.Season > 0 {
				sn := item.Season
				seasonPtr = &sn
				pipeReq.SeasonNumber = seasonPtr
			}
		}
		if pipeJob, pErr := buildMediaPipelineJob(pipeReq, idx, strmTasks, autoOrganize, autoSTRM); pErr == nil {
			if cErr := store.CreateMediaPipelineJob(pipeJob); cErr == nil {
				shortHash := strings.TrimSpace(item.SHA1)
				if len(shortHash) > 8 {
					shortHash = shortHash[:8]
				}
				shareCode := "hexpool"
				if shortHash != "" {
					shareCode = "hexpool:" + shortHash
				}
				snapID := recordPendingShareTransferTopLevel(idx, remoteDir, shareCode, "", pipeJob.ID, []string{trimmedFile})
				if mErr := markMediaPipelineTransferred(pipeJob.ID, snapID, autoOrganize, autoSTRM); mErr == nil && snapID > 0 {
					enqueuePostShareTransferFlow(postShareTransferJob{
						PipelineJobID:    pipeJob.ID,
						TaskIndex:        idx,
						Task:             task,
						StrmTasks:        strmTasks,
						AutoOrganize:     true,
						AutoGenerateStrm: autoSTRM,
						TMDBID:           pipeReq.TMDBID,
						MediaType:        pipeReq.MediaType,
						SeasonNumber:     seasonPtr,
						SnapshotID:       snapID,
					})
					ev := hexlog.New("info", "hexpool", "hexpool.rapid_organize").
						Narrative("HexPool 秒传「%s」完成，已通过媒体流水线 #%d 触发整理任务 %s", trimmedFile, pipeJob.ID, formatLogTaskLabel(idx, task.Name)).
						FlowLabeled("落地目录", "", remoteDir).
						Group("联动",
							hexlog.Mono("文件", trimmedFile),
							hexlog.F("整理任务", formatLogTaskLabel(idx, task.Name)),
							hexlog.Mono("保存目录", remoteDir),
							hexlog.Mono("流水线", fmt.Sprintf("#%d", pipeJob.ID)),
						)
					if hasLockedIdentity {
						ev.Group("锁定身份",
							hexlog.F("类型", mediaType),
							hexlog.Mono("TMDB", fmt.Sprintf("#%d", item.TMDBID)),
						)
					}
					ev.Emit(store)
					return pipeJob.ID, true
				}
			}
		}
	}

	if hasLockedIdentity || orgService == nil {
		return 0, false
	}
	if store != nil {
		hexlog.New("info", "hexpool", "hexpool.rapid_organize").
			Narrative("HexPool 秒传「%s」完成，已自动触发整理任务 %s", fileName, formatLogTaskLabel(idx, task.Name)).
			FlowLabeled("落地目录", "", remoteDir).
			Group("联动",
				hexlog.Mono("文件", fileName),
				hexlog.F("整理任务", formatLogTaskLabel(idx, task.Name)),
				hexlog.Mono("保存目录", remoteDir),
			).
			Emit(store)
	}
	go func() {
		result, err := runQueuedOrganizerTask(context.Background(), idx, nil)
		if err == nil && task.AutoGenerateStrm && !task.DryRun && (len(result.StrmEntries) > 0 || len(result.StrmPaths) > 0) {
			runOrganizerAutoStrm(idx, result)
		}
	}()
	return 0, true
}

// ---- Admin API Handlers (/api/hexpool/...) ----

func getHexPoolStatusHandler(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	mgr := getHexPoolManager()
	st := mgr.Status()
	st.PoolTotalResources, st.PoolOnlineResources = mgr.FetchPoolResourceCounts(c.Request.Context())
	accounts := make([]gin.H, 0)
	for _, acc := range managed115Accounts(cfg) {
		accounts = append(accounts, gin.H{
			"id":           acc.ID,
			"name":         acc.Name,
			"role":         acc.Role,
			"uid":          acc.UID,
			"cookie_count": acc.CookieCount,
			"aliases":      acc.Aliases,
		})
	}
	c.JSON(http.StatusOK, gin.H{
		"status":       st,
		"config":       cfg.HexPool,
		"accounts_115": accounts,
	})
}

func putHexPoolConfigHandler(c *gin.Context) {
	var req gcfg.HexPoolConfig
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	// Preserve existing secrets if frontend sends empty placeholder on unchanged credentials.
	if strings.TrimSpace(req.NodeToken) == "" && strings.TrimSpace(req.PoolURL) == strings.TrimSpace(cfg.HexPool.PoolURL) && req.NodeID == cfg.HexPool.NodeID {
		req.NodeToken = cfg.HexPool.NodeToken
	}
	if strings.TrimSpace(req.ApplySecret) == "" {
		req.ApplySecret = cfg.HexPool.ApplySecret
	}
	// Sharing scope is strictly locked to configured 115 STRM task paths and cannot be overridden.
	req.PublishDriver = ""
	req.PublishMode = ""
	req.PublishDirs = nil
	cfg.HexPool = req
	if err := gcfg.Save(configPath, cfg); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	config = cfg
	reloadHexPoolManager()
	getHexPoolManager().TriggerAsyncSync()
	c.JSON(http.StatusOK, gin.H{
		"message": "HexPool 配置已保存",
		"config":  cfg.HexPool,
		"status":  getHexPoolManager().Status(),
	})
}

// postHexPoolApplyHandler submits an approval-gated join request to a private HexPool gateway.
func postHexPoolApplyHandler(c *gin.Context) {
	var req struct {
		PoolURL        string `json:"pool_url"`
		NodeName       string `json:"node_name"`
		Note           string `json:"note"`
		CallbackURL    string `json:"callback_url"`
		CallbackSecret string `json:"callback_secret"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	poolURL := strings.TrimSpace(req.PoolURL)
	if poolURL == "" {
		poolURL = strings.TrimSpace(cfg.HexPool.PoolURL)
	}
	if poolURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请先填写 HexPool 网关地址"})
		return
	}
	nodeName := strings.TrimSpace(req.NodeName)
	if nodeName == "" {
		nodeName = strings.TrimSpace(cfg.HexPool.NodeName)
	}

	gw := hexpool.NewGatewayClient(poolURL, "", nil)
	resp, err := gw.ApplyNode(c.Request.Context(), hexpoolproto.ApplyNodeRequest{
		NodeName:       nodeName,
		Note:           strings.TrimSpace(req.Note),
		CallbackURL:    strings.TrimSpace(req.CallbackURL),
		CallbackSecret: strings.TrimSpace(req.CallbackSecret),
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	cfg.HexPool.PoolURL = poolURL
	if nodeName != "" {
		cfg.HexPool.NodeName = nodeName
	}
	cfg.HexPool.NodeID = resp.NodeID
	cfg.HexPool.ApplySecret = resp.ApplySecret
	cfg.HexPool.ApprovalStatus = resp.Status
	cfg.HexPool.NodeToken = ""
	if strings.TrimSpace(req.CallbackURL) != "" {
		cfg.HexPool.CallbackURL = strings.TrimSpace(req.CallbackURL)
	}
	if strings.TrimSpace(req.CallbackSecret) != "" {
		cfg.HexPool.CallbackSecret = strings.TrimSpace(req.CallbackSecret)
	}
	if err := gcfg.Save(configPath, cfg); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	config = cfg
	c.JSON(http.StatusOK, gin.H{
		"node_id": resp.NodeID,
		"status":  resp.Status,
		"message": resp.Message,
	})
}

// postHexPoolApplyStatusHandler polls the gateway approval status and automatically saves
// the one-time node_token once approved, then enables & connects the WS tunnel.
func postHexPoolApplyStatusHandler(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if strings.TrimSpace(cfg.HexPool.PoolURL) == "" || strings.TrimSpace(cfg.HexPool.NodeID) == "" || strings.TrimSpace(cfg.HexPool.ApplySecret) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前没有待审批的接入申请"})
		return
	}
	gw := hexpool.NewGatewayClient(cfg.HexPool.PoolURL, "", nil)
	resp, err := gw.CheckApplyStatus(c.Request.Context(), hexpoolproto.ApplyStatusRequest{
		NodeID:      cfg.HexPool.NodeID,
		ApplySecret: cfg.HexPool.ApplySecret,
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	cfg.HexPool.ApprovalStatus = resp.Status
	if resp.Status == hexpoolproto.NodeStatusApproved && strings.TrimSpace(resp.NodeToken) != "" {
		cfg.HexPool.NodeToken = strings.TrimSpace(resp.NodeToken)
		cfg.HexPool.Enabled = true
	}
	if err := gcfg.Save(configPath, cfg); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	config = cfg
	if cfg.HexPool.Enabled && cfg.HexPool.NodeToken != "" {
		reloadHexPoolManager()
		getHexPoolManager().TriggerAsyncSync()
	}
	c.JSON(http.StatusOK, gin.H{
		"node_id":   resp.NodeID,
		"status":    resp.Status,
		"activated": cfg.HexPool.NodeToken != "",
		"message":   resp.Message,
	})
}

// postHexPoolRegisterHandler registers immediately with a one-time invite code.
func postHexPoolRegisterHandler(c *gin.Context) {
	var req struct {
		PoolURL        string `json:"pool_url"`
		InviteCode     string `json:"invite_code"`
		NodeName       string `json:"node_name"`
		CallbackURL    string `json:"callback_url"`
		CallbackSecret string `json:"callback_secret"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	poolURL := strings.TrimSpace(req.PoolURL)
	if poolURL == "" {
		poolURL = strings.TrimSpace(cfg.HexPool.PoolURL)
	}
	if poolURL == "" || strings.TrimSpace(req.InviteCode) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请填写网关地址与邀请码"})
		return
	}
	nodeName := strings.TrimSpace(req.NodeName)
	if nodeName == "" {
		nodeName = strings.TrimSpace(cfg.HexPool.NodeName)
	}

	gw := hexpool.NewGatewayClient(poolURL, "", nil)
	resp, err := gw.RegisterNode(c.Request.Context(), hexpoolproto.RegisterNodeRequest{
		InviteCode:     strings.TrimSpace(req.InviteCode),
		NodeName:       nodeName,
		CallbackURL:    strings.TrimSpace(req.CallbackURL),
		CallbackSecret: strings.TrimSpace(req.CallbackSecret),
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	cfg.HexPool.PoolURL = poolURL
	if nodeName != "" {
		cfg.HexPool.NodeName = nodeName
	}
	cfg.HexPool.NodeID = resp.NodeID
	cfg.HexPool.NodeToken = resp.NodeToken
	cfg.HexPool.ApprovalStatus = resp.Status
	cfg.HexPool.Enabled = true
	if strings.TrimSpace(req.CallbackURL) != "" {
		cfg.HexPool.CallbackURL = strings.TrimSpace(req.CallbackURL)
	}
	if strings.TrimSpace(req.CallbackSecret) != "" {
		cfg.HexPool.CallbackSecret = strings.TrimSpace(req.CallbackSecret)
	}
	if err := gcfg.Save(configPath, cfg); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	config = cfg
	reloadHexPoolManager()
	getHexPoolManager().TriggerAsyncSync()
	c.JSON(http.StatusOK, gin.H{
		"node_id": resp.NodeID,
		"status":  resp.Status,
		"message": "已通过邀请码注册并启用 HexPool 连接",
	})
}

func postHexPoolPublishSyncHandler(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Minute)
	defer cancel()
	summary, err := getHexPoolManager().SyncPublished(ctx)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error(), "summary": summary})
		return
	}
	c.JSON(http.StatusOK, gin.H{"summary": summary})
}

func postHexPoolPublishPathsHandler(c *gin.Context) {
	c.JSON(http.StatusForbidden, gin.H{
		"error": "HexPool 共享范围已锁定为已配置的全部 115 STRM 任务路径，不支持手动添加共享路径",
	})
}

func listHexPoolPublishedHandler(c *gin.Context) {
	if store == nil || store.DB == nil || store.HexPool == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database not initialized"})
		return
	}
	q := strings.TrimSpace(c.Query("q"))
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "50"))
	items, total, err := store.HexPool.ListPublished(store.DB, q, true, page, pageSize)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "page_size": pageSize})
}

func toggleHexPoolPublishedHandler(c *gin.Context) {
	c.JSON(http.StatusForbidden, gin.H{
		"error": "HexPool 共享范围已锁定为已配置的全部 115 STRM 任务路径，不支持手动停用或排除单个文件",
	})
}

func deleteHexPoolPublishedHandler(c *gin.Context) {
	c.JSON(http.StatusForbidden, gin.H{
		"error": "HexPool 共享范围已锁定为已配置的全部 115 STRM 任务路径，不支持手动下架单个文件",
	})
}

func browseHexPoolResourcesHandler(c *gin.Context) {
	tmdbID, _ := strconv.Atoi(strings.TrimSpace(c.Query("tmdb_id")))
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	onlineOnly := strings.EqualFold(c.Query("online_only"), "true") || c.Query("online_only") == "1"

	resp, err := getHexPoolManager().GatewayClient().BrowseResources(c.Request.Context(), hexpool.BrowseQuery{
		Q:          strings.TrimSpace(c.Query("q")),
		TMDBID:     tmdbID,
		MediaType:  strings.TrimSpace(c.Query("media_type")),
		OnlineOnly: onlineOnly,
		Page:       page,
		PageSize:   pageSize,
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, resp)
}

func receiveHexPoolResourcesHandler(c *gin.Context) {
	var req struct {
		Items []hexpool.ReceiveItemRequest `json:"items"`
		// Also accept single-item payload directly for convenience.
		SHA1          string `json:"sha1"`
		FileName      string `json:"file_name"`
		FileSize      int64  `json:"file_size"`
		ReceiveDriver string `json:"receive_driver"`
		ReceiveDir    string `json:"receive_dir"`
		MediaType     string `json:"media_type"`
		TMDBID        int    `json:"tmdb_id"`
		TMDBTitle     string `json:"tmdb_title"`
		OriginalTitle string `json:"original_title"`
		TMDBYear      int    `json:"tmdb_year"`
		Season        int    `json:"season"`
		Episode       int    `json:"episode"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	items := req.Items
	if len(items) == 0 && strings.TrimSpace(req.SHA1) != "" {
		items = []hexpool.ReceiveItemRequest{{
			SHA1:          req.SHA1,
			FileName:      req.FileName,
			FileSize:      req.FileSize,
			ReceiveDriver: req.ReceiveDriver,
			ReceiveDir:    req.ReceiveDir,
			MediaType:     req.MediaType,
			TMDBID:        req.TMDBID,
			TMDBTitle:     req.TMDBTitle,
			OriginalTitle: req.OriginalTitle,
			TMDBYear:      req.TMDBYear,
			Season:        req.Season,
			Episode:       req.Episode,
		}}
	}
	if len(items) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请至少选择一条资源"})
		return
	}
	task := getHexPoolManager().StartReceiveBatch(items)
	c.JSON(http.StatusAccepted, gin.H{
		"task_id": task.TaskID,
		"task":    task,
	})
}

func getHexPoolReceiveTaskHandler(c *gin.Context) {
	taskID := strings.TrimSpace(c.Param("task_id"))
	task, ok := getHexPoolManager().GetReceiveTask(taskID)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "task not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"task": task})
}

func listHexPoolLogsHandler(c *gin.Context) {
	if store == nil || store.DB == nil || store.HexPool == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database not initialized"})
		return
	}
	dir := strings.TrimSpace(c.Query("direction"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "100"))
	items, err := store.HexPool.ListLogs(store.DB, dir, limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// ---- Public Webhook Fallback Endpoint (HMAC-SHA256 + Timestamp Replay Protection) ----

func receiveHexPoolCallbackChallenge(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil || cfg == nil || strings.TrimSpace(cfg.HexPool.CallbackSecret) == "" {
		c.JSON(http.StatusForbidden, gin.H{"error": "webhook callback not enabled"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 64*1024))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "read body failed"})
		return
	}
	if err := hexpoolproto.VerifyWebhookSignature(
		cfg.HexPool.CallbackSecret,
		c.GetHeader(hexpoolproto.HeaderTimestamp),
		c.GetHeader(hexpoolproto.HeaderSignature),
		body,
		time.Now(),
	); err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
		return
	}
	var req hexpoolproto.ChallengeRequest
	if err := json.Unmarshal(body, &req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid challenge json"})
		return
	}
	resp := getHexPoolManager().HandleChallenge(c.Request.Context(), req)
	c.JSON(http.StatusOK, resp)
}
