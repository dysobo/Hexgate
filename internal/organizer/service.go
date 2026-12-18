package organizer

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/strm"
	"go.uber.org/zap"
)

type Service struct {
	configPath string
	logger     *zap.SugaredLogger
	store      *database.Store
	doubanOnce sync.Once
	douban     *DoubanClient
	mu         sync.Mutex
	running    bool
	taskIndex  int
	cancel     context.CancelFunc
	afterRun   func(index int, result RunResult)
}

func (s *Service) getDoubanClient() *DoubanClient {
	s.doubanOnce.Do(func() {
		s.douban = NewDoubanClient()
	})
	return s.douban
}

type RunStatus struct {
	Running   bool `json:"running"`
	TaskIndex int  `json:"task_index"`
}

type RunResult struct {
	StrmPaths      []string
	StrmEntries    []strm.MediaEntry
	PipelineJobID  uint
	MediaType      string
	TMDBID         int
	ProcessedCount int
	SkippedCount   int
	FailedCount    int
}

type MediaHint struct {
	Context           MediaContext
	TMDBID            int
	MediaType         string
	SeasonNumber      *int
	SnapshotID        uint
	PipelineJobID     uint
	OverwriteExisting bool
}

func (hint *MediaHint) effectiveContext() MediaContext {
	if hint == nil {
		return MediaContext{Mode: MediaIdentityInfer}
	}
	context := hint.Context
	if context.Mode == "" && hint.TMDBID > 0 && normalizedMediaType(hint.MediaType) != "" {
		context = MediaContext{
			Version:      1,
			Mode:         MediaIdentityLocked,
			MediaType:    normalizedMediaType(hint.MediaType),
			TMDBID:       hint.TMDBID,
			SeasonNumber: hint.SeasonNumber,
		}
	}
	return context
}

func (hint *MediaHint) pipelineJobID() uint {
	if hint == nil {
		return 0
	}
	return hint.PipelineJobID
}

func NewService(configPath string, logger *zap.SugaredLogger, store *database.Store) *Service {
	return &Service{configPath: configPath, logger: logger, store: store, taskIndex: -1}
}

func (s *Service) SetAfterRunHook(hook func(index int, result RunResult)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.afterRun = hook
}

func (s *Service) Status() RunStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return RunStatus{Running: s.running, TaskIndex: s.taskIndex}
}

func (s *Service) RunTaskWithResultAndHint(ctx context.Context, index int, hint *MediaHint) (RunResult, error) {
	startTime := time.Now()
	var err error
	hint, err = s.hydrateMediaHint(hint)
	if err != nil {
		return RunResult{}, err
	}
	cfg, err := gcfg.Load(s.configPath)
	if err != nil {
		return RunResult{}, err
	}
	if index < 0 || index >= len(cfg.Organizer.Tasks) {
		return RunResult{}, fmt.Errorf("无效的任务索引: %d", index)
	}
	task := cfg.Organizer.Tasks[index]
	if !task.Enabled {
		return RunResult{}, fmt.Errorf("任务未启用: %s", task.Name)
	}
	if task.SourcePath == "" {
		return RunResult{}, fmt.Errorf("任务 %s 缺少来源目录", task.Name)
	}
	if task.MovieDestPath == "" && task.TVDestPath == "" {
		return RunResult{}, fmt.Errorf("任务 %s 至少需要配置一个目标目录", task.Name)
	}

	if task.TaskType == "local" {
		return s.runLocalTaskWithResultAndHint(ctx, index, hint)
	}

	resolvedDrv, err := s.resolveDualDriverForTaskWithOverride(cfg, index, "")
	if err != nil {
		return RunResult{}, err
	}
	drv := resolvedDrv.Driver
	mediaContext := hint.effectiveContext()
	ctx = withRunLogContext(ctx, runLogContext{
		TaskIndex:     index,
		TaskName:      task.Name,
		DriverName:    resolvedDrv.Name,
		StorageType:   resolvedDrv.StorageType,
		PipelineJobID: hint.pipelineJobID(),
		TMDBID:        mediaContext.TMDBID,
		MediaType:     mediaContext.MediaType,
	})

	tmdb := NewTMDBClient(cfg.Organizer.TMDBAPIKey, cfg.Organizer.Language, cfg.Organizer.Region)
	if err := tmdb.SetProxy(cfg.System.Proxy); err != nil {
		s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.proxy_invalid").
			Narrative("TMDB 代理配置无效，已跳过代理直接连接").
			Group("代理", hexlog.Mono("配置值", cfg.System.Proxy)).
			Error(err))
	}
	mediaExts := cfg.Strm.MediaExtMap()
	source, err := drv.GetFileByPath(ctx, task.SourcePath)
	if err != nil {
		return RunResult{}, fmt.Errorf("解析来源目录失败: %w", err)
	}
	if !source.IsDir() {
		return RunResult{}, fmt.Errorf("来源路径不是目录: %s", task.SourcePath)
	}
	pathCache := newOrganizerPathCache(drv)
	pathCache.cacheFile(task.SourcePath, source)
	if !task.DryRun {
		if task.MovieDestPath != "" {
			if _, err := pathCache.ensureDir(ctx, task.MovieDestPath); err != nil {
				return RunResult{}, fmt.Errorf("准备电影目标目录失败: %w", err)
			}
		}
		if task.TVDestPath != "" {
			if _, err := pathCache.ensureDir(ctx, task.TVDestPath); err != nil {
				return RunResult{}, fmt.Errorf("准备剧集目标目录失败: %w", err)
			}
		}
	}

	modeText := "云端整理"
	if task.DryRun {
		modeText = "演练预演"
	}
	s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.start").
		Narrative("开始执行%s任务「%s」，准备扫描来源目录 %s", modeText, firstNonEmptyOrg(task.Name, fmt.Sprintf("#%d", index)), task.SourcePath).
		FlowLabeled("目录配置", task.SourcePath, firstNonEmptyOrg(task.TVDestPath, task.MovieDestPath)).
		Group("目标目录",
			hexlog.Mono("电影目标", task.MovieDestPath),
			hexlog.Mono("剧集目标", task.TVDestPath),
			hexlog.F("运行模式", modeText),
		))
	scanStart := time.Now()
	var treePaths []string
	if entries, entryErr := drv.ExportDirTreeEntries(ctx, source.ID, task.SourcePath, 5*time.Minute); entryErr == nil {
		pathCache.preloadTree(task.SourcePath, entries)
		treePaths = make([]string, 0, len(entries))
		for _, entry := range entries {
			if p := strings.TrimSpace(entry.Path); p != "" {
				treePaths = append(treePaths, p)
			}
		}
		scanElapsed := time.Since(scanStart)
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.scan").
			Narrative("已完成云端目录扫描并预热路径缓存，共发现 %d 个条目，耗时 %s", len(entries), hexlog.FormatDuration(scanElapsed)).
			Duration(scanElapsed).
			Metric("扫描条目", fmt.Sprintf("%d 项", len(entries))).
			Group("扫描范围", hexlog.Mono("来源目录", task.SourcePath), hexlog.F("扫描方式", "扁平目录树")))
	} else {
		if ctx.Err() != nil {
			return RunResult{}, fmt.Errorf("导出来源目录树失败: %w", entryErr)
		}
		s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.scan_fallback").
			Narrative("扁平目录树扫描失败，已自动回退为标准目录树导出").
			Group("扫描范围", hexlog.Mono("来源目录", task.SourcePath)).
			Error(entryErr))
		treePaths, err = drv.ExportDirTree(ctx, source.ID, 5*time.Minute)
		if err != nil {
			return RunResult{}, fmt.Errorf("导出来源目录树失败: %w", err)
		}
		scanElapsed := time.Since(scanStart)
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.scan").
			Narrative("已通过标准目录树导出完成扫描，共发现 %d 个条目，耗时 %s", len(treePaths), hexlog.FormatDuration(scanElapsed)).
			Duration(scanElapsed).
			Metric("扫描条目", fmt.Sprintf("%d 项", len(treePaths))).
			Group("扫描范围", hexlog.Mono("来源目录", task.SourcePath), hexlog.F("扫描方式", "标准目录树")))
	}
	root := buildTreeFromPaths(task.SourcePath, treePaths, mediaExts)
	shareCtx, err := s.applyShareTransferOriginalNameFilter(ctx, drv, pathCache, index, task, mediaExts, root, hint)
	if err != nil {
		return RunResult{}, fmt.Errorf("筛选分享转存快照失败: %w", err)
	}
	if shareCtx != nil && shareCtx.deleted > 0 {
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.share_dedupe").
			Narrative("分享转存差分去重命中，已自动清理 %d 个历史重复文件", shareCtx.deleted).
			Metric("已清理重复", fmt.Sprintf("%d 个", shareCtx.deleted)).
			Group("去重详情", hexlog.Mono("来源目录", task.SourcePath)))
	}

	plan, stats := s.planFromTree(ctx, tmdb, index, task, mediaExts, root, task.MovieDestPath, task.TVDestPath, cfg.Movie, cfg.TV, hint)
	plannedRenames, plannedMoves := plan.ActionCounts()
	s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.plan_ready").
		Narrative("整理计划已就绪：识别 %d 个媒体项，待执行 %d 项动作（重命名 %d、移动 %d），跳过 %d、失败 %d", stats.processed, len(plan.Actions), plannedRenames, plannedMoves, stats.skipped, stats.failed).
		Metric("识别", fmt.Sprintf("%d 项", stats.processed)).
		Metric("重命名", fmt.Sprintf("%d", plannedRenames)).
		Metric("移动", fmt.Sprintf("%d", plannedMoves)).
		Group("统计",
			hexlog.F("计划动作", fmt.Sprintf("%d 项", len(plan.Actions))),
			hexlog.F("跳过", fmt.Sprintf("%d 项", stats.skipped)),
			hexlog.F("失败", fmt.Sprintf("%d 项", stats.failed)),
		))
	if plan.ValidationError != nil {
		return RunResult{}, plan.ValidationError
	}
	taskDisplayName := firstNonEmptyOrg(task.Name, fmt.Sprintf("#%d", index))
	if task.DryRun {
		if shareCtx != nil && s.store != nil {
			for _, snapID := range shareCtx.snapshotIDs {
				_ = s.store.FailShareTransferSnapshot(snapID)
			}
		}
		elapsed := time.Since(startTime).Round(time.Millisecond)
		planSummary := hexlog.SummarizeCounts(
			hexlog.CountPart{Label: "计划重命名", Count: plannedRenames, Unit: "项"},
			hexlog.CountPart{Label: "计划移动", Count: plannedMoves, Unit: "项"},
			hexlog.CountPart{Label: "跳过", Count: stats.skipped, Unit: "项"},
			hexlog.CountPart{Label: "失败", Count: stats.failed, Unit: "项"},
		)
		dryNarrative := fmt.Sprintf("整理预演「%s」完成，无可变更项目", taskDisplayName)
		if planSummary != "" {
			dryNarrative = fmt.Sprintf("整理预演「%s」完成：%s", taskDisplayName, planSummary)
		}
		s.emitEvent(ctx, hexlog.New("success", "organizer", "organizer.complete").
			Narrative("%s", dryNarrative).
			Duration(elapsed).
			FlowLabeled("整理范围", task.SourcePath, firstNonEmptyOrg(task.TVDestPath, task.MovieDestPath)).
			Metric("识别", fmt.Sprintf("%d 项", stats.processed)).
			Metric("计划动作", fmt.Sprintf("%d 项", len(plan.Actions))).
			Group("统计",
				hexlog.F("计划重命名", fmt.Sprintf("%d", plannedRenames)),
				hexlog.F("计划移动", fmt.Sprintf("%d", plannedMoves)),
				hexlog.F("未处理", fmt.Sprintf("%d", stats.unprocessed())),
				hexlog.F("跳过", fmt.Sprintf("%d", stats.skipped)),
				hexlog.F("失败", fmt.Sprintf("%d", stats.failed)),
			).
			Group("目录",
				hexlog.Mono("来源", task.SourcePath),
				hexlog.Mono("电影目标", task.MovieDestPath),
				hexlog.Mono("剧集目标", task.TVDestPath),
			).
			Data("task_name", taskDisplayName).
			Data("dry_run", true).
			Data("source", task.SourcePath).
			Data("movie_dest", task.MovieDestPath).
			Data("tv_dest", task.TVDestPath).
			Data("processed", stats.processed).
			Data("planned_actions", len(plan.Actions)).
			Data("renamed", plannedRenames).
			Data("moved", plannedMoves).
			Data("unprocessed", stats.unprocessed()).
			Data("skipped", stats.skipped).
			Data("failed", stats.failed).
			Data("duration", hexlog.FormatDuration(elapsed)))
		return RunResult{}, nil
	}
	strmEntries, err := s.executePlan(ctx, drv, plan, &stats, pathCache)
	if err != nil {
		return RunResult{}, err
	}
	if stats.failed == 0 {
		s.recordShareTransferOriginalNames(shareCtx)
		if shareCtx != nil {
			for _, snapID := range shareCtx.snapshotIDs {
				if snapID == 0 {
					continue
				}
				if err := s.store.CompleteShareTransferSnapshot(snapID, "", shareCtx.deleted, shareCtx.pending); err != nil {
					return RunResult{}, fmt.Errorf("完成分享转存快照失败: %w", err)
				}
			}
		}
	} else if shareCtx != nil && s.store != nil {
		// Release unfinished snapshots on failure so failed batches do not permanently block
		// future scans of the same top-level folder name.
		for _, snapID := range shareCtx.snapshotIDs {
			_ = s.store.FailShareTransferSnapshot(snapID)
		}
	}
	for i := range strmEntries {
		strmEntries[i].MediaType = mediaContext.MediaType
		strmEntries[i].TMDBID = mediaContext.TMDBID
		if hint != nil {
			strmEntries[i].PipelineJobID = hint.PipelineJobID
		}
	}
	elapsed := time.Since(startTime).Round(time.Millisecond)
	completeLevel := "success"
	if stats.failed > 0 {
		completeLevel = "error"
	}
	changeSummary := hexlog.SummarizeCounts(
		hexlog.CountPart{Label: "重命名", Count: stats.renamed, Unit: "项"},
		hexlog.CountPart{Label: "归档移动", Count: stats.moved, Unit: "项"},
		hexlog.CountPart{Label: "失败", Count: stats.failed, Unit: "项"},
	)
	var completeNarrative string
	switch {
	case stats.failed > 0 && changeSummary != "":
		completeNarrative = fmt.Sprintf("整理「%s」部分失败：%s", taskDisplayName, changeSummary)
	case changeSummary != "":
		completeNarrative = fmt.Sprintf("整理「%s」已归档：%s", taskDisplayName, changeSummary)
	case stats.skipped > 0:
		completeNarrative = fmt.Sprintf("整理「%s」巡检完毕，无新增变更（跳过 %d 项）", taskDisplayName, stats.skipped)
	default:
		completeNarrative = fmt.Sprintf("整理「%s」巡检完毕，无待整理项目", taskDisplayName)
	}
	completeEv := hexlog.New(completeLevel, "organizer", "organizer.complete").
		Narrative("%s", completeNarrative).
		Duration(elapsed).
		FlowLabeled("整理范围", task.SourcePath, firstNonEmptyOrg(task.TVDestPath, task.MovieDestPath)).
		Metric("处理", fmt.Sprintf("%d 项", stats.processed), "good")
	if stats.moved > 0 {
		completeEv.Metric("移动", fmt.Sprintf("%d", stats.moved))
	}
	if stats.renamed > 0 {
		completeEv.Metric("重命名", fmt.Sprintf("%d", stats.renamed))
	}
	if stats.failed > 0 {
		completeEv.Metric("失败", fmt.Sprintf("%d", stats.failed), "bad")
	}
	s.emitEvent(ctx, completeEv.
		Group("统计",
			hexlog.F("重命名", fmt.Sprintf("%d", stats.renamed)),
			hexlog.F("移动", fmt.Sprintf("%d", stats.moved)),
			hexlog.F("未处理", fmt.Sprintf("%d", stats.unprocessed())),
			hexlog.F("跳过", fmt.Sprintf("%d", stats.skipped)),
			hexlog.F("失败", fmt.Sprintf("%d", stats.failed)),
		).
		Group("目录",
			hexlog.Mono("来源", task.SourcePath),
			hexlog.Mono("电影目标", task.MovieDestPath),
			hexlog.Mono("剧集目标", task.TVDestPath),
		).
		Data("task_name", taskDisplayName).
		Data("dry_run", false).
		Data("source", task.SourcePath).
		Data("movie_dest", task.MovieDestPath).
		Data("tv_dest", task.TVDestPath).
		Data("processed", stats.processed).
		Data("renamed", stats.renamed).
		Data("moved", stats.moved).
		Data("unprocessed", stats.unprocessed()).
		Data("skipped", stats.skipped).
		Data("failed", stats.failed).
		Data("duration", hexlog.FormatDuration(elapsed)))
	result := RunResult{
		StrmPaths:      strmPathsFromEntries(strmEntries),
		StrmEntries:    strmEntries,
		MediaType:      mediaContext.MediaType,
		TMDBID:         mediaContext.TMDBID,
		ProcessedCount: stats.processed,
		SkippedCount:   stats.skipped,
		FailedCount:    stats.failed,
	}
	if hint != nil {
		result.PipelineJobID = hint.PipelineJobID
	}
	if stats.failed > 0 && len(strmEntries) == 0 && (mediaContext.IsLocked() || (hint != nil && hint.PipelineJobID > 0)) {
		return result, fmt.Errorf("整理执行失败（失败 %d 项，无成功入库文件）", stats.failed)
	}
	return result, nil
}

func firstNonEmptyOrg(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
