package organizer

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

type ManualReorganizeRequest struct {
	MediaType string `json:"media_type"`
	TMDBID    int    `json:"tmdb_id"`
	Season    int    `json:"season"`
	Episode   int    `json:"episode"`
}

type ManualFile struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	ID       string `json:"id,omitempty"`
	IsDir    bool   `json:"is_dir"`
	Size     int64  `json:"size,omitempty"`
	PickCode string `json:"pick_code,omitempty"`
	Sha1     string `json:"sha1,omitempty"`
}

func (s *Service) RunManualTaskWithDriverBlocking(ctx context.Context, index int, files []ManualFile, overrideDriverName string) (RunResult, error) {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return RunResult{}, fmt.Errorf("识别整理任务已在运行中")
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.running = true
	s.taskIndex = index
	s.cancel = cancel
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		s.running = false
		s.taskIndex = -1
		s.cancel = nil
		s.mu.Unlock()
	}()

	return s.RunManualTaskWithDriverResult(runCtx, index, files, overrideDriverName)
}

// RunManualTaskAsync runs an organizer task against only the supplied files.
// It shares the same running guard and after-run hook as RunTaskAsync, while
// avoiding a full source-directory scan for event-driven callers.
func (s *Service) RunManualTaskAsync(index int, files []ManualFile) error {
	if len(files) == 0 {
		return fmt.Errorf("未选择来源文件")
	}
	filesCopy := append([]ManualFile(nil), files...)
	return s.runAsync(index, func(ctx context.Context) (RunResult, error) {
		return s.RunManualTaskWithResult(ctx, index, filesCopy)
	})
}

func (s *Service) RunManualTaskWithResult(ctx context.Context, index int, files []ManualFile) (RunResult, error) {
	return s.RunManualTaskWithDriverResult(ctx, index, files, "")
}

func (s *Service) RunManualTaskWithDriverResult(ctx context.Context, index int, files []ManualFile, overrideDriverName string) (RunResult, error) {
	startTime := time.Now()
	cfg, err := gcfg.Load(s.configPath)
	if err != nil {
		return RunResult{}, err
	}
	if index < 0 || index >= len(cfg.Organizer.Tasks) {
		return RunResult{}, fmt.Errorf("无效的任务索引: %d", index)
	}
	if len(files) == 0 {
		return RunResult{}, fmt.Errorf("未选择来源文件")
	}
	task := cfg.Organizer.Tasks[index]
	if !task.Enabled {
		return RunResult{}, fmt.Errorf("任务未启用: %s", task.Name)
	}
	if task.MovieDestPath == "" && task.TVDestPath == "" {
		return RunResult{}, fmt.Errorf("任务 %s 至少需要配置一个目标目录", task.Name)
	}
	if task.TaskType == "local" {
		return s.runManualLocalTask(ctx, cfg, index, task, files, startTime)
	}

	resolvedDrv, err := s.resolveDualDriverForTaskWithOverride(cfg, index, overrideDriverName)
	if err != nil {
		return RunResult{}, err
	}
	drv := resolvedDrv.Driver
	ctx = withRunLogContext(ctx, runLogContext{
		TaskIndex:   index,
		TaskName:    task.Name,
		DriverName:  resolvedDrv.Name,
		StorageType: resolvedDrv.StorageType,
		Mode:        "手动选择",
	})
	tmdb := NewTMDBClient(cfg.Organizer.TMDBAPIKey, cfg.Organizer.Language, cfg.Organizer.Region)
	if err := tmdb.SetProxy(cfg.System.Proxy); err != nil {
		s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.proxy_invalid").
			Narrative("TMDB 代理配置无效，已跳过代理直接连接").
			Group("代理", hexlog.Mono("配置值", cfg.System.Proxy)).
			Error(err))
	}
	mediaExts := cfg.Strm.MediaExtMap()
	pathCache := newOrganizerPathCache(drv)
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

	root := buildManualTree(files, mediaExts)
	if strings.TrimSpace(task.SourcePath) != "" {
		s.excludeProtectedPipelineTopLevels(ctx, cleanRemotePath(task.SourcePath), index, root)
	}
	for _, file := range files {
		if file.ID == "" {
			continue
		}
		pathCache.cacheFile(cleanRemotePath(file.Path), &vfs.File{
			ID:        file.ID,
			Name:      file.Name,
			Path:      cleanRemotePath(file.Path),
			Size:      file.Size,
			PickCode:  file.PickCode,
			Sha1:      file.Sha1,
			IsDirFlag: boolToInt(file.IsDir),
		})
	}
	taskDisplayName := firstNonEmptyOrg(task.Name, fmt.Sprintf("#%d", index))
	s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.manual_start").
		Narrative("开始手动云端整理任务「%s」，共选定 %d 个项目", taskDisplayName, len(files)).
		Metric("选择项", fmt.Sprintf("%d 项", len(files))))
	plan, stats := s.planFromTree(ctx, tmdb, index, task, mediaExts, root, task.MovieDestPath, task.TVDestPath, cfg.Movie, cfg.TV, nil)
	plannedRenames, plannedMoves := plan.ActionCounts()
	if task.DryRun {
		elapsed := time.Since(startTime).Round(time.Millisecond)
		planSummary := hexlog.SummarizeCounts(
			hexlog.CountPart{Label: "计划重命名", Count: plannedRenames, Unit: "项"},
			hexlog.CountPart{Label: "计划移动", Count: plannedMoves, Unit: "项"},
			hexlog.CountPart{Label: "跳过", Count: stats.skipped, Unit: "项"},
			hexlog.CountPart{Label: "失败", Count: stats.failed, Unit: "项"},
		)
		dryNarrative := fmt.Sprintf("手动整理预演「%s」完成，无可变更项目", taskDisplayName)
		if planSummary != "" {
			dryNarrative = fmt.Sprintf("手动整理预演「%s」完成：%s", taskDisplayName, planSummary)
		}
		s.emitEvent(ctx, hexlog.New("success", "organizer", "organizer.complete").
			Narrative("%s", dryNarrative).
			Duration(elapsed).
			Metric("识别", fmt.Sprintf("%d 项", stats.processed)).
			Metric("计划动作", fmt.Sprintf("%d 项", len(plan.Actions))).
			Data("task_name", taskDisplayName).
			Data("dry_run", true).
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
	elapsed := time.Since(startTime).Round(time.Millisecond)
	manualSummary := hexlog.SummarizeCounts(
		hexlog.CountPart{Label: "重命名", Count: stats.renamed, Unit: "项"},
		hexlog.CountPart{Label: "归档移动", Count: stats.moved, Unit: "项"},
		hexlog.CountPart{Label: "失败", Count: stats.failed, Unit: "项"},
	)
	manualNarrative := fmt.Sprintf("手动整理「%s」完毕，无新增变更", taskDisplayName)
	if manualSummary != "" {
		manualNarrative = fmt.Sprintf("手动整理「%s」已归档：%s", taskDisplayName, manualSummary)
	}
	manualLevel := "success"
	if stats.failed > 0 {
		manualLevel = "error"
	}
	manualEv := hexlog.New(manualLevel, "organizer", "organizer.complete").
		Narrative("%s", manualNarrative).
		Duration(elapsed).
		Metric("处理", fmt.Sprintf("%d 项", stats.processed), "good")
	if stats.moved > 0 {
		manualEv.Metric("移动", fmt.Sprintf("%d", stats.moved))
	}
	if stats.renamed > 0 {
		manualEv.Metric("重命名", fmt.Sprintf("%d", stats.renamed))
	}
	if stats.failed > 0 {
		manualEv.Metric("失败", fmt.Sprintf("%d", stats.failed), "bad")
	}
	s.emitEvent(ctx, manualEv.
		Data("task_name", taskDisplayName).
		Data("dry_run", false).
		Data("movie_dest", task.MovieDestPath).
		Data("tv_dest", task.TVDestPath).
		Data("processed", stats.processed).
		Data("renamed", stats.renamed).
		Data("moved", stats.moved).
		Data("unprocessed", stats.unprocessed()).
		Data("skipped", stats.skipped).
		Data("failed", stats.failed).
		Data("duration", hexlog.FormatDuration(elapsed)))
	return RunResult{StrmPaths: strmPathsFromEntries(strmEntries), StrmEntries: strmEntries}, nil
}

func buildManualTree(files []ManualFile, mediaExts map[string]bool) *treeNode {
	root := &treeNode{Name: "手动选择", Path: "", IsDir: true}
	nodeByPath := map[string]*treeNode{"": root}
	for _, item := range files {
		clean := cleanRemotePath(item.Path)
		if clean == "" {
			clean = cleanRemotePath(item.Name)
		}
		parts := strings.Split(clean, "/")
		parent := root
		current := ""
		for i, part := range parts {
			if part == "" || part == "." {
				continue
			}
			current = strings.Trim(current+"/"+part, "/")
			node := nodeByPath[current]
			if node == nil {
				node = &treeNode{Name: part, Path: current, Parent: parent}
				parent.Children = append(parent.Children, node)
				nodeByPath[current] = node
			}
			if i < len(parts)-1 {
				node.IsDir = true
			}
			parent = node
		}
		if parent != nil && parent != root {
			parent.Name = firstManualNonEmpty(item.Name, parent.Name)
			parent.Path = clean
			parent.IsDir = item.IsDir || len(parent.Children) > 0 || !isVideoFile(parent.Name, mediaExts)
		}
	}
	for _, node := range nodeByPath {
		if len(node.Children) > 0 {
			node.IsDir = true
		}
	}
	return root
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func firstManualNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// resolveManualEpisode 把手动填写的季集号合并进解析结果。
// 季号留空（0）时，若文件名已解析出明确季号（含显式 S00），则保留；否则回退第 1 季。
func resolveManualEpisode(parsed ParsedName, fileName string, req ManualReorganizeRequest) ParsedName {
	parsed.Episode = req.Episode
	if req.Season > 0 {
		parsed.Season = req.Season
		return parsed
	}
	if parsed.Season > 0 || (parsed.Season == 0 && hasExplicitSeasonMarker(fileName)) {
		return parsed
	}
	parsed.Season = 1
	return parsed
}
