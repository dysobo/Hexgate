package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
)

func listMediaPipelineJobsHandler(c *gin.Context) {
	if store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "数据库未初始化"})
		return
	}
	status := strings.TrimSpace(c.Query("status"))
	subID64, _ := strconv.ParseUint(strings.TrimSpace(c.Query("subscription_id")), 10, 64)
	limit, _ := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
	offset, _ := strconv.Atoi(strings.TrimSpace(c.Query("offset")))
	items, total, err := store.ListMediaPipelineJobs(status, uint(subID64), limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"items": items,
		"total": total,
	})
}

func getMediaPipelineJobHandler(c *gin.Context) {
	if store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "数据库未初始化"})
		return
	}
	id64, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id64 == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的流水线 ID"})
		return
	}
	job, err := store.GetMediaPipelineJob(uint(id64))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "媒体流水线不存在"})
		return
	}
	var snapshot *database.ShareTransferSnapshot
	if job.SnapshotID > 0 {
		if snap, sErr := store.GetShareTransferSnapshot(job.SnapshotID); sErr == nil {
			snapshot = snap
		}
	}
	records, _ := store.ListSuccessfulOrganizerRecordsByPipeline(job.ID)
	c.JSON(http.StatusOK, gin.H{
		"job":      job,
		"snapshot": snapshot,
		"records":  records,
	})
}

type retryMediaPipelineRequest struct {
	TMDBID            *int    `json:"tmdb_id"`
	MediaType         *string `json:"media_type"`
	SeasonNumber      *int    `json:"season_number"`
	OverwriteExisting *bool   `json:"overwrite_existing"`
	Stage             string  `json:"stage"`
}

func retryMediaPipelineJobHandler(c *gin.Context) {
	if store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "数据库未初始化"})
		return
	}
	id64, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id64 == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的流水线 ID"})
		return
	}
	job, err := store.GetMediaPipelineJob(uint(id64))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "媒体流水线不存在"})
		return
	}
	var req retryMediaPipelineRequest
	_ = c.ShouldBindJSON(&req)

	updates := map[string]any{
		"status":        database.MediaPipelineStatusPending,
		"error_code":    "",
		"error_message": "",
	}
	stage := strings.TrimSpace(req.Stage)
	if stage == "" {
		if job.AutoOrganize && job.SnapshotID > 0 {
			stage = database.MediaPipelineStageOrganize
		} else if job.AutoGenerateSTRM {
			stage = database.MediaPipelineStageSTRM
		} else {
			stage = database.MediaPipelineStageOrganize
		}
	}
	updates["stage"] = stage

	if req.TMDBID != nil && *req.TMDBID > 0 {
		updates["tmdb_id"] = *req.TMDBID
		updates["identity_mode"] = "locked"
		job.TMDBID = *req.TMDBID
	}
	if req.MediaType != nil {
		mt := strings.ToLower(strings.TrimSpace(*req.MediaType))
		if mt == "movie" || mt == "tv" {
			updates["media_type"] = mt
			job.MediaType = mt
		}
	}
	if req.SeasonNumber != nil && *req.SeasonNumber >= 0 {
		updates["season_number"] = req.SeasonNumber
		job.SeasonNumber = req.SeasonNumber
	}
	if req.OverwriteExisting != nil {
		updates["overwrite_existing"] = *req.OverwriteExisting
		job.OverwriteExisting = *req.OverwriteExisting
	}

	if err := store.UpdateMediaPipelineJob(job.ID, updates); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if job.SnapshotID > 0 && stage == database.MediaPipelineStageOrganize {
		_ = store.ResetShareTransferSnapshotForRetry(job.SnapshotID)
	}

	var strmTasks []int
	_ = json.Unmarshal([]byte(job.STRMTaskIndexesJSON), &strmTasks)
	var task gcfg.OrganizerTask
	if cfg, cfgErr := gcfg.Load(configPath); cfgErr == nil && job.OrganizerTaskIndex >= 0 && job.OrganizerTaskIndex < len(cfg.Organizer.Tasks) {
		task = cfg.Organizer.Tasks[job.OrganizerTaskIndex]
	}

	enqueuePostShareTransferFlow(postShareTransferJob{
		PipelineJobID:    job.ID,
		TaskIndex:        job.OrganizerTaskIndex,
		Task:             task,
		StrmTasks:        strmTasks,
		AutoOrganize:     job.AutoOrganize && stage == database.MediaPipelineStageOrganize,
		AutoGenerateStrm: job.AutoGenerateSTRM,
		TMDBID:           job.TMDBID,
		MediaType:        job.MediaType,
		SeasonNumber:     job.SeasonNumber,
		SnapshotID:       job.SnapshotID,
	})

	hexlog.New("info", "organizer", "pipeline.manual_retry").
		Narrative("已人工触发媒体流水线 #%d 重试（阶段：%s）", job.ID, stage).
		Group("流水线", hexlog.Mono("流水线 ID", fmt.Sprintf("#%d", job.ID)), hexlog.F("阶段", stage)).
		Emit(store)
	c.JSON(http.StatusOK, gin.H{"message": "已重新加入媒体流水线队列", "id": job.ID, "stage": stage})
}

func releaseMediaPipelineJobHandler(c *gin.Context) {
	if store == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "数据库未初始化"})
		return
	}
	id64, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id64 == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的流水线 ID"})
		return
	}
	job, err := store.GetMediaPipelineJob(uint(id64))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "媒体流水线不存在"})
		return
	}
	setMediaPipelineState(job.ID, job.Stage, database.MediaPipelineStatusCancelled)
	hexlog.New("info", "organizer", "pipeline.manual_release").
		Narrative("已人工释放媒体流水线 #%d 并解除关联目录快照锁定", job.ID).
		Group("流水线", hexlog.Mono("流水线 ID", fmt.Sprintf("#%d", job.ID))).
		Emit(store)
	c.JSON(http.StatusOK, gin.H{"message": "已释放流水线并解除快照锁定", "id": job.ID})
}
