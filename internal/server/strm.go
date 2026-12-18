package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/strm"
)

func getStrmStatus(c *gin.Context) {
	strmMu.Lock()
	running := strmRunning
	idx := strmTaskIdx
	strmMu.Unlock()
	c.JSON(http.StatusOK, gin.H{"running": running, "task_index": idx})
}

func checkStrm(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}
	missing := cfg.CheckStrmReady()
	c.JSON(http.StatusOK, gin.H{"ready": len(missing) == 0, "missing": missing})
}

func generateStrm(c *gin.Context) {
	indexStr := c.Param("index")
	index, err := strconv.Atoi(indexStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的任务索引"})
		return
	}

	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}

	if missing := cfg.CheckStrmReady(); len(missing) > 0 {
		msg := "系统设置未完成，无法运行 STRM 生成任务：" + strings.Join(missing, "；")
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}

	strmMu.Lock()
	if strmRunning {
		strmMu.Unlock()
		c.JSON(http.StatusConflict, gin.H{"error": "已有 STRM 生成任务正在运行"})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	strmRunning = true
	strmTaskIdx = index
	strmCancel = cancel
	strmMu.Unlock()

	go runStrmGeneration(ctx, index)

	taskName := ""
	if index >= 0 && index < len(cfg.Strm.Tasks) {
		taskName = cfg.Strm.Tasks[index].Name
	}
	hexlog.New("info", "strm", "strm.manual_trigger").
		Narrative("已手动启动 STRM 生成任务「%s」", firstNonEmpty(taskName, fmt.Sprintf("#%d", index))).
		Group("任务", hexlog.F("任务", formatLogTaskLabel(index, taskName)), hexlog.F("触发方式", "管理面板")).
		Emit(store)
	c.JSON(http.StatusOK, gin.H{"message": fmt.Sprintf("STRM 生成任务 #%d 已启动", index)})
}

func runStrmTaskBlocking(ctx context.Context, taskIndex int) error {
	strmMu.Lock()
	if strmRunning {
		strmMu.Unlock()
		return fmt.Errorf("已有 STRM 生成任务正在运行")
	}
	ctx, cancel := context.WithCancel(ctx)
	strmRunning = true
	strmTaskIdx = taskIndex
	strmCancel = cancel
	strmMu.Unlock()

	defer cancel()
	defer finishStrmGeneration()
	return runStrmTask(ctx, taskIndex)
}

func runStrmTaskForPathsBlocking(ctx context.Context, taskIndex int, paths []string) error {
	return runStrmTaskForEntriesBlocking(ctx, taskIndex, strmEntriesFromPaths(paths))
}

func strmEntriesFromPaths(paths []string) []strm.MediaEntry {
	entries := make([]strm.MediaEntry, 0, len(paths))
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		entries = append(entries, strm.MediaEntry{Path: path})
	}
	return entries
}

func runStrmTaskForEntriesBlocking(ctx context.Context, taskIndex int, entries []strm.MediaEntry) error {
	strmMu.Lock()
	if strmRunning {
		strmMu.Unlock()
		return fmt.Errorf("已有 STRM 生成任务正在运行")
	}
	ctx, cancel := context.WithCancel(ctx)
	strmRunning = true
	strmTaskIdx = taskIndex
	strmCancel = cancel
	strmMu.Unlock()

	defer cancel()
	defer finishStrmGeneration()
	return runStrmTaskWithEntries(ctx, taskIndex, entries)
}

func cancelStrm(c *gin.Context) {
	strmMu.Lock()
	cancel := strmCancel
	running := strmRunning
	activeIdx := strmTaskIdx
	strmMu.Unlock()
	if !running || cancel == nil {
		c.JSON(http.StatusConflict, gin.H{"error": "没有 STRM 生成任务正在运行"})
		return
	}
	cancel()
	hexlog.New("info", "strm", "strm.cancel_requested").
		Narrative("已发送停止信号，正在中断 STRM 生成任务 #%d", activeIdx).
		Group("任务", hexlog.Mono("任务索引", fmt.Sprintf("#%d", activeIdx)), hexlog.F("来源", "管理面板")).
		Emit(store)
	c.JSON(http.StatusOK, gin.H{"message": "停止请求已发送"})
}

var strmIncrementalTracker = strm.NewIncrementalTracker(strm.DefaultFullSyncFallbackInterval)

func runStrmGeneration(ctx context.Context, taskIndex int) {
	defer finishStrmGeneration()
	_ = runStrmTaskWithOptions(ctx, taskIndex, nil, false)
}

func runScheduledStrmGeneration(ctx context.Context, taskIndex int) {
	defer finishStrmGeneration()
	_ = runStrmTaskWithOptions(ctx, taskIndex, nil, true)
}

func finishStrmGeneration() {
	strmMu.Lock()
	strmRunning = false
	strmCancel = nil
	strmMu.Unlock()
}

func runStrmTask(ctx context.Context, taskIndex int) error {
	return runStrmTaskWithEntries(ctx, taskIndex, nil)
}

func runStrmTaskForPaths(ctx context.Context, taskIndex int, paths []string) error {
	entries := make([]strm.MediaEntry, 0, len(paths))
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		entries = append(entries, strm.MediaEntry{Path: path})
	}
	return runStrmTaskWithEntries(ctx, taskIndex, entries)
}

func runStrmTaskWithEntries(ctx context.Context, taskIndex int, entries []strm.MediaEntry) error {
	return runStrmTaskWithOptions(ctx, taskIndex, entries, false)
}

func runStrmTaskWithOptions(ctx context.Context, taskIndex int, entries []strm.MediaEntry, allowIncremental bool) error {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		hexlog.New("error", "strm", "strm.config_failed").
			Narrative("启动 STRM 任务 #%d 时加载配置失败", taskIndex).
			Group("任务", hexlog.Mono("任务索引", fmt.Sprintf("#%d", taskIndex))).
			Error(err).
			Emit(store)
		return err
	}

	if missing := cfg.CheckStrmReady(); len(missing) > 0 {
		msg := "系统设置未完成，无法运行 STRM 生成任务：" + strings.Join(missing, "；")
		hexlog.New("error", "strm", "strm.not_ready").
			Narrative("无法启动 STRM 任务 #%d：系统设置尚未完成（%s）", taskIndex, strings.Join(missing, "；")).
			Group("诊断", hexlog.F("缺失项", strings.Join(missing, "；"))).
			Emit(store)
		return errors.New(msg)
	}

	if taskIndex < 0 || taskIndex >= len(cfg.Strm.Tasks) {
		err := fmt.Errorf("无效的任务索引: %d", taskIndex)
		hexlog.New("error", "strm", "strm.invalid_index").
			Narrative("无法启动 STRM 任务 #%d：任务索引超出配置范围", taskIndex).
			Emit(store)
		return err
	}

	task := cfg.Strm.Tasks[taskIndex]
	taskLabel := formatLogTaskLabel(taskIndex, task.Name)
	taskDisplayName := firstNonEmpty(task.Name, fmt.Sprintf("#%d", taskIndex))
	if !task.Enabled {
		err := fmt.Errorf("任务 #%d 未启用", taskIndex)
		hexlog.New("error", "strm", "strm.disabled").
			Narrative("无法启动 STRM 任务「%s」：当前任务处于禁用状态", taskDisplayName).
			Group("任务", hexlog.F("任务", taskLabel)).
			Emit(store)
		return err
	}

	resolved, drvErr := resolveServerDualDriver(cfg, task.DriverName)
	if drvErr != nil {
		hexlog.New("error", "strm", "strm.driver_failed").
			Narrative("启动 STRM 任务「%s」失败：无法初始化存储驱动「%s」", taskDisplayName, firstNonEmpty(task.DriverName, "默认")).
			Group("任务", hexlog.F("任务", taskLabel), hexlog.F("目标驱动", firstNonEmpty(task.DriverName, "默认"))).
			Error(drvErr).
			Emit(store)
		return drvErr
	}
	logFn := func(format string, args ...interface{}) {
		msg := fmt.Sprintf(format, args...)
		logger.Infof("[strm] " + msg)
	}
	logFn("使用存储驱动 [%s]: %s", resolved.StorageType, resolved.Name)

	dd := resolved.Driver
	drv := strm.StrmDriver(dd)

	outputDir := task.OutputDir
	if outputDir == "" {
		outputDir = cfg.Strm.OutputDir
	}
	taskBindingGen := currentBindingGenerationForTask(taskIndex, resolved.Name)
	hexlog.New("info", "strm", "strm.ready").
		Narrative("STRM 任务「%s」准备就绪，将从 %s 生成至 %s（%s · %s）", taskDisplayName, task.Path, outputDir, formatStrmModeLabel(task.Mode), formatStrmFormatLabel(task.StrmFormat)).
		FlowLabeled("生成映射", task.Path, outputDir).
		Group("配置",
			hexlog.F("任务", taskLabel),
			hexlog.F("存储驱动", fmt.Sprintf("%s (%s)", resolved.Name, resolved.StorageType)),
			hexlog.F("写入模式", formatStrmModeLabel(task.Mode)),
			hexlog.F("链接形式", formatStrmFormatLabel(task.StrmFormat)),
			hexlog.F("下载元数据", formatLogBoolCN(task.DownloadMetadata)),
		).
		Emit(store)

	genCfg := strm.GenConfig{
		RedirectHost:   cfg.RedirectHostForPort(task.RedirectPort),
		APIDelayMs:     cfg.Strm.APIDelayMs,
		MediaExtMap:    cfg.Strm.MediaExtMap(),
		MetadataExtMap: cfg.Strm.MetadataExtMap(),
	}

	storageNameForTask := ""
	if resolved.StorageType != "" && resolved.StorageType != "115" {
		storageNameForTask = resolved.Name
	}

	taskCfg := strm.TaskConfig{
		Name:             task.Name,
		Path:             task.Path,
		Mode:             task.Mode,
		OutputDir:        task.OutputDir,
		StripPrefix:      task.StripPrefix,
		StrmFormat:       task.StrmFormat,
		StorageName:      storageNameForTask,
		StorageType:      resolved.StorageType,
		DownloadMetadata: task.DownloadMetadata,
	}

	var stats *strm.GenerateStats
	if len(entries) > 0 {
		var genErr error
		stats, genErr = strm.GenerateForEntries(ctx, drv, task.Path, outputDir, entries, taskCfg, genCfg, logFn)
		if genErr != nil {
			if ctx.Err() != nil {
				hexlog.New("warn", "strm", "strm.cancelled").
					Narrative("STRM 增量生成任务「%s」已按请求取消", taskDisplayName).
					FlowLabeled("生成映射", task.Path, outputDir).
					Group("任务", hexlog.F("任务", taskLabel), hexlog.F("类型", "增量条目")).
					Emit(store)
			}
			if stats != nil {
				emitStrmCompletionLog("error", taskIndex, task, outputDir, resolved.Name, resolved.StorageType, stats, genErr)
			} else {
				hexlog.New("error", "strm", "strm.failed").
					Narrative("STRM 增量生成任务「%s」执行失败", taskDisplayName).
					FlowLabeled("生成映射", task.Path, outputDir).
					Group("任务", hexlog.F("任务", taskLabel), hexlog.F("存储驱动", fmt.Sprintf("%s (%s)", resolved.Name, resolved.StorageType))).
					Error(genErr).
					Emit(store)
			}
			return genErr
		}
		if stats != nil && stats.Failed == 0 && len(stats.Written) > 0 {
			strmIncrementalTracker.RecordAddedEntries(resolved.Name, task.Path, outputDir, drv, entries)
		}
	} else if task.Path != "" {
		outputRoot, _ := filepath.Abs(outputDir)
		allowOrphanDelete := strmOutputTaskCount(cfg, outputRoot) <= 1

		handledIncremental := false
		if allowIncremental {
			incStats, handled, incErr := strmIncrementalTracker.TryIncrementalSyncWithGeneration(
				ctx,
				drv,
				resolved.Name,
				task.Path,
				outputDir,
				allowOrphanDelete,
				taskBindingGen,
				taskCfg,
				genCfg,
				logFn,
			)
			if handled {
				handledIncremental = true
				stats = incStats
				if incErr != nil {
					if ctx.Err() != nil {
						hexlog.New("warn", "strm", "strm.cancelled").
							Narrative("STRM 增量事件同步任务「%s」已按请求取消", taskDisplayName).
							FlowLabeled("生成映射", task.Path, outputDir).
							Group("任务", hexlog.F("任务", taskLabel), hexlog.F("类型", "增量事件")).
							Emit(store)
					}
					if stats != nil {
						emitStrmCompletionLog("error", taskIndex, task, outputDir, resolved.Name, resolved.StorageType, stats, incErr)
					} else {
						hexlog.New("error", "strm", "strm.failed").
							Narrative("STRM 增量事件同步任务「%s」执行失败", taskDisplayName).
							FlowLabeled("生成映射", task.Path, outputDir).
							Group("任务", hexlog.F("任务", taskLabel), hexlog.F("存储驱动", fmt.Sprintf("%s (%s)", resolved.Name, resolved.StorageType))).
							Error(incErr).
							Emit(store)
					}
					return incErr
				}
			}
		}

		if !handledIncremental {
			startCursor := strm.CaptureStartCursor(ctx, drv)
			var genErr error
			stats, genErr = strm.GenerateForPath(ctx, drv, task.Path, outputDir, taskCfg, genCfg, logFn)
			if genErr != nil {
				if ctx.Err() != nil {
					hexlog.New("warn", "strm", "strm.cancelled").
						Narrative("STRM 生成任务「%s」已按请求取消", taskDisplayName).
						FlowLabeled("生成映射", task.Path, outputDir).
						Group("任务", hexlog.F("任务", taskLabel)).
						Emit(store)
				}
				if stats != nil {
					emitStrmCompletionLog("error", taskIndex, task, outputDir, resolved.Name, resolved.StorageType, stats, genErr)
				} else {
					hexlog.New("error", "strm", "strm.failed").
						Narrative("STRM 生成任务「%s」执行失败", taskDisplayName).
						FlowLabeled("生成映射", task.Path, outputDir).
						Group("任务", hexlog.F("任务", taskLabel), hexlog.F("存储驱动", fmt.Sprintf("%s (%s)", resolved.Name, resolved.StorageType))).
						Error(genErr).
						Emit(store)
				}
				return genErr
			}
			if stats != nil && stats.Failed == 0 && startCursor != "" {
				if currentBindingGenerationForTask(taskIndex, resolved.Name) == taskBindingGen {
					strmIncrementalTracker.RecordFullSyncBaselineWithGeneration(resolved.Name, task.Path, outputDir, startCursor, taskBindingGen, stats)
				}
			}
		}
	}

	if stats == nil {
		stats = &strm.GenerateStats{}
	}
	if len(entries) == 0 && !stats.Incremental && len(stats.Expected) > 0 && stats.Failed == 0 && stats.MediaTotal > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if latestGen := currentBindingGenerationForTask(taskIndex, resolved.Name); latestGen != taskBindingGen {
			hexlog.New("warn", "strm", "strm.generation_fenced").
				Narrative("STRM 任务「%s」执行期间 115 绑定代际已变化（#%d → #%d），已跳过孤儿清理防止跨号误删", taskDisplayName, taskBindingGen, latestGen).
				Group("代际防护", hexlog.F("任务", taskLabel), hexlog.Mono("任务代际", fmt.Sprintf("#%d", taskBindingGen)), hexlog.Mono("当前代际", fmt.Sprintf("#%d", latestGen))).
				Emit(store)
			emitStrmCompletionLog("warn", taskIndex, task, outputDir, resolved.Name, resolved.StorageType, stats, nil)
			return nil
		}
		outputs := map[string][]string{}
		for _, configuredTask := range cfg.Strm.Tasks {
			root, err := filepath.Abs(firstNonEmptyString(configuredTask.OutputDir, cfg.Strm.OutputDir))
			if err == nil {
				outputs[root] = nil
			}
		}
		outputRoot, _ := filepath.Abs(outputDir)
		if strmOutputTaskCount(cfg, outputRoot) > 1 {
			logFn("输出目录被多个 STRM 任务共用，跳过自动孤儿清理；可使用三方工具中的孤儿 STRM 清理插件")
		} else {
			deleted, cleanupErr := cleanupGeneratedStrm(outputRoot, stats.Expected, nestedCleanupRoots(outputRoot, outputs)...)
			if cleanupErr != nil {
				level := "error"
				if errors.Is(cleanupErr, errUnsafeStrmCleanup) {
					level = "warn"
				}
				hexlog.New(level, "strm", "strm.orphan_cleanup_blocked").
					Narrative("已阻止 STRM 任务「%s」的孤儿文件清理以保护现有媒体库", taskDisplayName).
					Group("清理保护", hexlog.F("任务", taskLabel), hexlog.Mono("输出目录", outputRoot)).
					Error(cleanupErr).
					Emit(store)
				return cleanupErr
			}
			logFn("清理无效 STRM %d 个", deleted)
		}
	}
	shouldNotifyEmby := !stats.Incremental || stats.Created > 0 || stats.Overwritten > 0 || stats.RemovedStrm > 0 || stats.MetadataDownloaded > 0
	if shouldNotifyEmby {
		if stats.Incremental && len(stats.Written) > 0 {
			notifiedDirs := make(map[string]bool)
			for _, w := range stats.Written {
				fullPath := filepath.Join(outputDir, filepath.FromSlash(w.StrmRelPath))
				dir := filepath.Dir(fullPath)
				if !notifiedDirs[dir] {
					notifiedDirs[dir] = true
					notifyEmbyStrmGenerated(cfg, dir)
				}
			}
		} else {
			notifyEmbyStrmGenerated(cfg, outputDir)
		}
		if resolved.StorageType == "" || strings.EqualFold(resolved.StorageType, "115") {
			getHexPoolManager().TriggerAsyncSync()
		}
	}
	emitStrmCompletionLog("success", taskIndex, task, outputDir, resolved.Name, resolved.StorageType, stats, nil)
	return nil
}

func emitStrmCompletionLog(level string, taskIndex int, task gcfg.StrmTask, outputDir, driverName, storageType string, stats *strm.GenerateStats, err error) {
	taskDisplayName := firstNonEmpty(task.Name, fmt.Sprintf("#%d", taskIndex))
	modeKind := "全量"
	if stats.Incremental {
		modeKind = "增量"
	}
	durText := hexlog.FormatDuration(stats.Duration)
	if durText == "" {
		durText = stats.Duration.String()
	}
	changeSummary := hexlog.SummarizeCounts(
		hexlog.CountPart{Label: "新增", Count: stats.Created},
		hexlog.CountPart{Label: "覆盖", Count: stats.Overwritten},
		hexlog.CountPart{Label: "清理孤儿", Count: stats.RemovedStrm},
		hexlog.CountPart{Label: "失败", Count: stats.Failed},
	)
	var narrative string
	switch {
	case err != nil:
		if changeSummary != "" {
			narrative = fmt.Sprintf("STRM %s「%s」完成但存在异常：%s", modeKind, taskDisplayName, changeSummary)
		} else {
			narrative = fmt.Sprintf("STRM %s「%s」执行异常", modeKind, taskDisplayName)
		}
	case changeSummary != "":
		narrative = fmt.Sprintf("STRM %s「%s」已更新：%s", modeKind, taskDisplayName, changeSummary)
	default:
		narrative = fmt.Sprintf("STRM %s「%s」巡检完毕，%d 个媒体均已最新", modeKind, taskDisplayName, stats.MediaTotal)
	}

	ev := hexlog.New(level, "strm", "strm.complete").
		Narrative("%s", narrative).
		FlowLabeled("生成映射", task.Path, outputDir).
		Duration(stats.Duration).
		Metric("媒体", fmt.Sprintf("%d 个", stats.MediaTotal))
	if stats.Created > 0 {
		ev.Metric("新增", fmt.Sprintf("+%d", stats.Created), "good")
	}
	if stats.Overwritten > 0 {
		ev.Metric("覆盖", fmt.Sprintf("%d", stats.Overwritten))
	}
	if stats.Failed > 0 {
		ev.Metric("失败", fmt.Sprintf("%d", stats.Failed), "bad")
	}
	ev.
		Group("归属",
			hexlog.F("任务", formatLogTaskLabel(taskIndex, task.Name)),
			hexlog.F("存储驱动", fmt.Sprintf("%s (%s)", driverName, storageType)),
			hexlog.F("同步方式", modeKind),
		).
		Group("统计",
			hexlog.F("新增", fmt.Sprintf("%d", stats.Created)),
			hexlog.F("覆盖", fmt.Sprintf("%d", stats.Overwritten)),
			hexlog.F("跳过", fmt.Sprintf("%d", stats.Skipped)),
			hexlog.F("失败", fmt.Sprintf("%d", stats.Failed)),
		).
		WithWritten(stats.Written, task.MediaType).
		Data("task_name", taskDisplayName).
		Data("source", task.Path).
		Data("output", outputDir).
		Data("media", stats.MediaTotal).
		Data("created", stats.Created).
		Data("overwritten", stats.Overwritten).
		Data("skipped", stats.Skipped).
		Data("failed", stats.Failed).
		Data("duration", durText)

	if stats.RemovedStrm > 0 {
		ev.Group("统计", hexlog.F("清理孤儿", fmt.Sprintf("%d", stats.RemovedStrm)))
	}
	if task.DownloadMetadata {
		ev.Group("元数据",
			hexlog.F("总计", fmt.Sprintf("%d", stats.MetadataTotal)),
			hexlog.F("下载", fmt.Sprintf("%d", stats.MetadataDownloaded)),
			hexlog.F("覆盖", fmt.Sprintf("%d", stats.MetadataOverwritten)),
			hexlog.F("跳过", fmt.Sprintf("%d", stats.MetadataSkipped)),
			hexlog.F("失败", fmt.Sprintf("%d", stats.MetadataFailed)),
		)
	}
	if len(stats.Written) > 0 {
		files := make([]hexlog.FileDetail, 0, len(stats.Written))
		for _, w := range stats.Written {
			files = append(files, hexlog.FileDetail{
				Name:   hexlog.PathLeaf(w.StrmRelPath),
				From:   w.SourcePath,
				To:     w.StrmRelPath,
				Status: "ok",
			})
		}
		ev.Files(files...)
	}
	if err != nil {
		ev.Error(err)
	}
	ev.Emit(store)
}

type strmCompletionMetadata struct {
	Written   []strm.WrittenStrm `json:"written,omitempty"`
	MediaType string             `json:"media_type,omitempty"`
}
