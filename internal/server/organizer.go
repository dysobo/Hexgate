package server

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/internal/strm"
	"github.com/gin-gonic/gin"
)

func getOrganizerStatus(c *gin.Context) {
	if orgService == nil {
		c.JSON(http.StatusOK, gin.H{"running": false, "task_index": -1})
		return
	}
	c.JSON(http.StatusOK, orgService.Status())
}

func runOrganizerTask(c *gin.Context) {
	indexStr := c.Param("index")
	index, err := strconv.Atoi(indexStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的任务索引"})
		return
	}
	if orgService == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "识别整理服务未初始化"})
		return
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if index < 0 || index >= len(cfg.Organizer.Tasks) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的任务索引"})
		return
	}
	if err := orgService.RunTaskAsync(index); err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}
	task := cfg.Organizer.Tasks[index]
	hexlog.New("info", "organizer", "organizer.manual_trigger").
		Narrative("已手动触发识别整理任务「%s」，来源目录 %s", firstNonEmpty(task.Name, fmt.Sprintf("#%d", index)), firstNonEmpty(task.SourcePath, "-")).
		Group("任务", hexlog.F("任务", formatLogTaskLabel(index, task.Name)), hexlog.Mono("来源", task.SourcePath), hexlog.F("触发方式", "管理面板")).
		Emit(store)
	c.JSON(http.StatusOK, gin.H{"message": fmt.Sprintf("识别整理任务 #%d 已启动", index)})
}

func getOrganizerRecords(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
	status := c.Query("status")
	query := database.OrganizerRecordQuery{Status: status, Page: page, Limit: limit}
	if status == "" {
		query.ExcludeStatuses = []string{"planned", "renamed"}
	}
	records, total, err := store.ListOrganizerRecords(query)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"records": records, "total": total})
}

func searchOrganizerTMDB(c *gin.Context) {
	mediaType := c.DefaultQuery("type", "movie")
	query := c.Query("query")
	year, _ := strconv.Atoi(c.Query("year"))
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	tmdb := organizer.NewTMDBClient(cfg.Organizer.TMDBAPIKey, cfg.Organizer.Language, cfg.Organizer.Region)
	if err := tmdb.SetProxy(cfg.System.Proxy); err != nil {
		hexlog.New("warn", "organizer", "organizer.proxy_invalid").
			Narrative("TMDB 搜索代理配置无效，已跳过代理直接请求").
			Group("代理", hexlog.Mono("配置值", cfg.System.Proxy)).
			Error(err).
			Emit(store)
	}
	results, err := tmdb.SearchOptions(c.Request.Context(), mediaType, query, year)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"results": results})
}

func reorganizeOrganizerRecord(c *gin.Context) {
	id64, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id64 == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的整理记录 ID"})
		return
	}
	if orgService == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "识别整理服务未初始化"})
		return
	}
	var req organizer.ManualReorganizeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var oldPath string
	var origPipelineJobID uint
	if store != nil {
		if orig, gErr := store.GetOrganizerRecord(uint(id64)); gErr == nil && orig != nil {
			oldPath = firstNonEmpty(orig.CurrentPath, orig.TargetPath)
			origPipelineJobID = orig.PipelineJobID
		}
	}
	record, err := orgService.ReorganizeRecord(c.Request.Context(), uint(id64), req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// Downstream linkage: clean old .strm + notify Emby removal, trigger incremental STRM for new path,
	// and reconcile any linked pipeline / subscription wanted item.
	go postReorganizeRecordLinkage(record, oldPath, origPipelineJobID)

	hexlog.New("success", "organizer", "organizer.manual_reorganize").
		Narrative("已手动重新整理记录 #%d：「%s」已归档至 %s", record.ID, record.OriginalName, hexlog.PathLeaf(record.CurrentPath)).
		FlowLabeled("手动重整", firstNonEmpty(record.OriginalPath, record.OriginalName), record.CurrentPath).
		Group("记录",
			hexlog.Mono("记录 ID", fmt.Sprintf("#%d", record.ID)),
			hexlog.F("媒体", fmt.Sprintf("%s · TMDB #%d", hexlog.MediaTypeLabel(record.MediaType), record.TMDBID)),
		).
		Emit(store)
	c.JSON(http.StatusOK, gin.H{"message": "重新整理完成", "record": record})
}

func postReorganizeRecordLinkage(record *database.OrganizerRecord, oldPath string, pipelineJobID uint) {
	if record == nil {
		return
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		return
	}
	var task gcfg.OrganizerTask
	hasTask := record.TaskIndex >= 0 && record.TaskIndex < len(cfg.Organizer.Tasks)
	if hasTask {
		task = cfg.Organizer.Tasks[record.TaskIndex]
	}
	newPath := strings.TrimSpace(firstNonEmpty(record.CurrentPath, record.TargetPath))
	if oldPath != "" && !strings.EqualFold(strings.Trim(oldPath, "/"), strings.Trim(newPath, "/")) {
		cleanupStrmAndEmbyForRemotePath(cfg, task.DriverName, oldPath, "")
	}
	if newPath != "" && hasTask {
		if task.TaskType == "local" {
			notifyEmbyStrmGenerated(cfg, filepath.Dir(newPath))
		} else {
			entry := strm.MediaEntry{
				Path:          newPath,
				PickCode:      record.PickCode,
				MediaType:     record.MediaType,
				TMDBID:        record.TMDBID,
				PipelineJobID: pipelineJobID,
			}
			for _, strmIdx := range matchingStrmTaskIndexes(cfg, task) {
				_ = runQueuedStrmTaskForEntries(context.Background(), strmIdx, []strm.MediaEntry{entry})
			}
		}
	}
	if store != nil && store.DB != nil && newPath != "" {
		if oldPath != "" {
			_ = store.DB.Model(&database.SubscriptionWantedItem{}).
				Where("current_file_path IN ?", []string{oldPath, "/" + strings.TrimLeft(oldPath, "/"), strings.TrimLeft(oldPath, "/")}).
				Update("current_file_path", newPath).Error
		}
		if pipelineJobID > 0 {
			if job, jErr := store.GetMediaPipelineJob(pipelineJobID); jErr == nil && job != nil &&
				(job.Status == database.MediaPipelineStatusFailed || job.Status == database.MediaPipelineStatusNeedsReview) {
				setMediaPipelineState(job.ID, database.MediaPipelineStageCompleted, database.MediaPipelineStatusSucceeded)
			}
		}
	}
}

func cancelOrganizerTask(c *gin.Context) {
	if orgService == nil || !orgService.Cancel() {
		c.JSON(http.StatusConflict, gin.H{"error": "没有识别整理任务正在运行"})
		return
	}
	hexlog.New("info", "organizer", "organizer.cancel_requested").
		Narrative("已发送停止信号，正在等待当前识别整理任务安全退出").
		Group("操作", hexlog.F("来源", "管理面板")).
		Emit(store)
	c.JSON(http.StatusOK, gin.H{"message": "停止请求已发送"})
}

func runOrganizerAutoStrm(taskIndex int, result organizer.RunResult) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		hexlog.New("error", "strm", "strm.auto_config_failed").
			Narrative("整理任务 #%d 完成后无法加载 STRM 配置，自动生成已中止", taskIndex).
			Group("归属", hexlog.Mono("整理任务", fmt.Sprintf("#%d", taskIndex))).
			Error(err).
			Emit(store)
		return
	}
	if taskIndex < 0 || taskIndex >= len(cfg.Organizer.Tasks) {
		hexlog.New("warn", "strm", "strm.auto_skipped").
			Narrative("整理完成后跳过自动 STRM（整理任务索引 #%d 无效）", taskIndex).
			Emit(store)
		return
	}
	task := cfg.Organizer.Tasks[taskIndex]
	taskLabel := formatLogTaskLabel(taskIndex, task.Name)
	if !task.AutoGenerateStrm {
		return
	}
	if task.DryRun {
		hexlog.New("info", "strm", "strm.auto_skipped").
			Narrative("整理任务 %s 当前处于演练模式，已跳过自动 STRM 生成", taskLabel).
			Group("归属", hexlog.F("整理任务", taskLabel), hexlog.F("原因", "演练模式")).
			Emit(store)
		return
	}
	strmIndexes := matchingStrmTaskIndexes(cfg, task)
	if len(strmIndexes) == 0 {
		hexlog.New("warn", "strm", "strm.auto_skipped").
			Narrative("整理任务 %s 未绑定有效的 STRM 任务，已跳过自动生成", taskLabel).
			Group("归属", hexlog.F("整理任务", taskLabel), hexlog.F("原因", "未绑定有效 STRM 任务")).
			Emit(store)
		return
	}
	entryCount := len(result.StrmEntries)
	if entryCount == 0 {
		entryCount = len(result.StrmPaths)
	}
	if entryCount == 0 {
		hexlog.New("info", "strm", "strm.auto_skipped").
			Narrative("整理任务 %s 本次无新归档文件，已跳过增量 STRM 生成", taskLabel).
			Group("归属", hexlog.F("整理任务", taskLabel)).
			Emit(store)
		return
	}
	for _, strmIdx := range strmIndexes {
		strmTask := cfg.Strm.Tasks[strmIdx]
		strmLabel := formatLogTaskLabel(strmIdx, strmTask.Name)
		hexlog.New("info", "strm", "strm.auto_start").
			Narrative("整理任务 %s 完成，已自动联动增量 STRM「%s」（待处理 %d 个新文件）", taskLabel, firstNonEmpty(strmTask.Name, strmLabel), entryCount).
			Metric("新增文件", fmt.Sprintf("%d 个", entryCount)).
			Group("联动", hexlog.F("整理任务", taskLabel), hexlog.F("STRM 任务", strmLabel)).
			Emit(store)
		var strmErr error
		if len(result.StrmEntries) > 0 {
			strmErr = runQueuedStrmTaskForEntries(context.Background(), strmIdx, result.StrmEntries)
		} else {
			strmErr = runQueuedStrmTaskForPaths(context.Background(), strmIdx, result.StrmPaths)
		}
		if strmErr != nil {
			hexlog.New("error", "strm", "strm.auto_failed").
				Narrative("整理完成后自动触发的 STRM 任务 %s 执行失败", strmLabel).
				Group("联动", hexlog.F("整理任务", taskLabel), hexlog.F("STRM 任务", strmLabel)).
				Error(strmErr).
				Emit(store)
		}
	}
}
