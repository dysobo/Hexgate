package organizer

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/strm"
)

type localFileEntry struct {
	Name  string
	Path  string
	IsDir bool
	Size  int64
}

type localOpFunc func(src, dst string) error

func localOpMove(src, dst string) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("创建目标目录失败: %w", err)
	}
	return os.Rename(src, dst)
}

func localOpHardlink(src, dst string) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("创建目标目录失败: %w", err)
	}
	if err := os.Link(src, dst); err == nil {
		return nil
	} else if !os.IsExist(err) {
		return err
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("读取源文件失败: %w", err)
	}
	dstInfo, err := os.Stat(dst)
	if err != nil {
		return fmt.Errorf("读取目标文件失败: %w", err)
	}
	if os.SameFile(srcInfo, dstInfo) {
		return nil
	}
	if dstInfo.IsDir() {
		return fmt.Errorf("目标路径已存在且是目录: %s", dst)
	}
	if err := os.Remove(dst); err != nil {
		return fmt.Errorf("删除已有目标文件失败: %w", err)
	}
	return os.Link(src, dst)
}

func localOpCopy(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("读取源文件信息失败: %w", err)
	}
	if dstInfo, statErr := os.Stat(dst); statErr == nil {
		if os.SameFile(srcInfo, dstInfo) {
			return nil
		}
		if dstInfo.IsDir() {
			return fmt.Errorf("目标路径已存在且是目录: %s", dst)
		}
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("创建目标目录失败: %w", err)
	}
	srcFile, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("打开源文件失败: %w", err)
	}
	defer srcFile.Close()
	tmpFile, err := os.CreateTemp(dir, ".hexgate-copy-*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时目标文件失败: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := io.Copy(tmpFile, srcFile); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return fmt.Errorf("复制文件失败: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return fmt.Errorf("关闭目标文件失败: %w", err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		cleanup()
		return fmt.Errorf("落盘目标文件失败: %w", err)
	}
	return nil
}

func localOpName(mode string) string {
	switch mode {
	case "move":
		return "移动"
	case "hardlink":
		return "硬链接"
	case "copy":
		return "复制"
	default:
		return mode
	}
}

func localOpForMode(mode string) (localOpFunc, error) {
	switch mode {
	case "move":
		return localOpMove, nil
	case "hardlink":
		return localOpHardlink, nil
	case "copy":
		return localOpCopy, nil
	default:
		return nil, fmt.Errorf("不支持的本地整理方式: %s（支持 move / hardlink / copy）", mode)
	}
}

func localRecordPath(path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return cleanRemotePath(path)
}

type localRunStats struct {
	processed   int
	success     int
	skipped     int
	failed      int
	movieCount  int
	tvCount     int
	strmEntries []strm.MediaEntry
}

func (s *Service) createLocalOrganizerRecord(ctx context.Context, taskIndex int, task gcfg.OrganizerTask, mediaType, originalName, originalPath string, fileSize int64, parsed ParsedName, match *TMDBMatch, targetName, targetPath, status, message string) uint {
	hint := localMediaHintFromContext(ctx)
	id := s.createPipelineOrganizerRecord(taskIndex, task, mediaType, originalName, originalPath, parsed, match, targetName, targetPath, status, message, hint.pipelineJobID())
	if id > 0 && fileSize > 0 {
		values := map[string]any{"file_size": fileSize}
		if match != nil && match.ID > 0 {
			if review := EvaluateMatchSanity(match, mediaType, fileSize); review != "" {
				values["review_reason"] = review
			}
		}
		s.updateOrganizerRecord(id, values)
	}
	return id
}

func appendLocalStrmEntry(ctx context.Context, stats *localRunStats, destPath string, _ int64, mediaType string, match *TMDBMatch) {
	if stats == nil || strings.TrimSpace(destPath) == "" {
		return
	}
	hint := localMediaHintFromContext(ctx)
	entry := strm.MediaEntry{
		Path:      filepath.Clean(destPath),
		MediaType: mediaType,
	}
	if match != nil {
		entry.TMDBID = match.ID
	}
	if hint != nil {
		entry.PipelineJobID = hint.PipelineJobID
		if entry.TMDBID == 0 {
			entry.TMDBID = hint.effectiveContext().TMDBID
		}
		if entry.MediaType == "" {
			entry.MediaType = hint.effectiveContext().MediaType
		}
	}
	stats.strmEntries = append(stats.strmEntries, entry)
}

func uniqueLocalStrmEntries(entries []strm.MediaEntry) []strm.MediaEntry {
	seen := make(map[string]int, len(entries))
	out := make([]strm.MediaEntry, 0, len(entries))
	for _, entry := range entries {
		p := filepath.Clean(strings.TrimSpace(entry.Path))
		if p == "" || p == "." {
			continue
		}
		entry.Path = p
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = len(out)
		out = append(out, entry)
	}
	return out
}

type localSkipIndex struct {
	records         map[string]string
	targetDirs      map[string]map[string]os.FileMode
	targetDirErrors map[string]error
}

func (s *Service) loadLocalSkipIndex(taskIndex int) (*localSkipIndex, error) {
	index := &localSkipIndex{
		records:         make(map[string]string),
		targetDirs:      make(map[string]map[string]os.FileMode),
		targetDirErrors: make(map[string]error),
	}
	if s.store == nil {
		return index, nil
	}
	records, err := s.store.ListSuccessfulOrganizerRecordsByTask(taskIndex)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		for _, path := range localRecordPathCandidates(record.OriginalPath) {
			if _, exists := index.records[path]; !exists {
				index.records[path] = record.TargetPath
			}
		}
	}
	return index, nil
}

func localRecordPathCandidates(path string) []string {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	return []string{localRecordPath(path)}
}

func (i *localSkipIndex) targetPath(path string) string {
	if i == nil {
		return ""
	}
	for _, candidate := range localRecordPathCandidates(path) {
		if target := i.records[candidate]; target != "" {
			return target
		}
	}
	return ""
}

func (i *localSkipIndex) shouldSkip(entry localFileEntry) bool {
	targetPath := i.targetPath(entry.Path)
	if targetPath == "" {
		return false
	}
	for _, candidate := range localTargetPathCandidates(targetPath) {
		if i.pathExists(candidate) {
			return true
		}
	}
	return false
}

func (i *localSkipIndex) pathExists(path string) bool {
	if i.targetDirs == nil {
		i.targetDirs = make(map[string]map[string]os.FileMode)
	}
	if i.targetDirErrors == nil {
		i.targetDirErrors = make(map[string]error)
	}
	dir := filepath.Dir(path)
	entries, loaded := i.targetDirs[dir]
	if !loaded {
		entries = make(map[string]os.FileMode)
		dirEntries, err := os.ReadDir(dir)
		if err != nil {
			i.targetDirErrors[dir] = err
		} else {
			for _, entry := range dirEntries {
				entries[entry.Name()] = entry.Type()
			}
		}
		i.targetDirs[dir] = entries
	}
	if _, failed := i.targetDirErrors[dir]; failed {
		_, statErr := os.Stat(path)
		return statErr == nil
	}
	mode, ok := entries[filepath.Base(path)]
	if !ok {
		return false
	}
	if mode&os.ModeSymlink != 0 {
		_, err := os.Stat(path)
		return err == nil
	}
	return true
}

type localMediaHintContextKey struct{}

func withLocalMediaHint(ctx context.Context, hint *MediaHint) context.Context {
	if hint == nil {
		return ctx
	}
	return context.WithValue(ctx, localMediaHintContextKey{}, hint)
}

func localMediaHintFromContext(ctx context.Context) *MediaHint {
	if ctx == nil {
		return nil
	}
	hint, _ := ctx.Value(localMediaHintContextKey{}).(*MediaHint)
	return hint
}

func (s *Service) RunLocalTask(ctx context.Context, index int) error {
	return s.RunLocalTaskAndHint(ctx, index, nil)
}

func (s *Service) RunLocalTaskAndHint(ctx context.Context, index int, hint *MediaHint) error {
	_, err := s.runLocalTaskWithResultAndHint(ctx, index, hint)
	return err
}

func (s *Service) runLocalTaskWithResultAndHint(ctx context.Context, index int, hint *MediaHint) (RunResult, error) {
	startTime := time.Now()
	hydratedHint, err := s.hydrateMediaHint(hint)
	if err != nil {
		return RunResult{}, err
	}
	if err := hydratedHint.effectiveContext().Validate(); err != nil {
		return RunResult{}, err
	}
	ctx = withLocalMediaHint(ctx, hydratedHint)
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
	if task.TaskType != "local" {
		return RunResult{}, fmt.Errorf("任务类型不是本地整理: %s", task.Name)
	}
	if task.SourcePath == "" {
		return RunResult{}, fmt.Errorf("任务 %s 缺少来源目录", task.Name)
	}
	if task.MovieDestPath == "" && task.TVDestPath == "" {
		return RunResult{}, fmt.Errorf("任务 %s 至少需要配置一个目标目录", task.Name)
	}

	var fileOp localOpFunc
	switch task.LocalMode {
	case "move":
		fileOp = localOpMove
	case "hardlink":
		fileOp = localOpHardlink
	case "copy":
		fileOp = localOpCopy
	default:
		return RunResult{}, fmt.Errorf("不支持的本地整理方式: %s（支持 move / hardlink / copy）", task.LocalMode)
	}

	srcInfo, err := os.Stat(task.SourcePath)
	if err != nil {
		return RunResult{}, fmt.Errorf("访问来源目录失败: %w", err)
	}
	if !srcInfo.IsDir() {
		return RunResult{}, fmt.Errorf("来源路径不是目录: %s", task.SourcePath)
	}

	opName := localOpName(task.LocalMode)
	mediaContext := hydratedHint.effectiveContext()
	ctx = withRunLogContext(ctx, runLogContext{
		TaskIndex:     index,
		TaskName:      task.Name,
		Mode:          opName,
		PipelineJobID: hydratedHint.pipelineJobID(),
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

	entries, err := readLocalDir(task.SourcePath)
	if err != nil {
		return RunResult{}, fmt.Errorf("读取来源目录失败: %w", err)
	}

	// Scope locked local runs to their snapshot top-level entries when SnapshotID is provided,
	// so unrelated files in task.SourcePath are never stamped with the locked TMDB identity.
	var activeSnapshotID uint
	if hydratedHint != nil && hydratedHint.SnapshotID > 0 && s.store != nil {
		snap, sErr := s.store.GetShareTransferSnapshot(hydratedHint.SnapshotID)
		if sErr != nil {
			return RunResult{}, fmt.Errorf("加载本地流水线快照 #%d 失败: %w", hydratedHint.SnapshotID, sErr)
		}
		if hydratedHint.PipelineJobID > 0 && snap.PipelineJobID != hydratedHint.PipelineJobID {
			return RunResult{}, newMediaContextError(MediaErrorIdentity, "快照 %d 未绑定到媒体流水线任务 %d", snap.ID, hydratedHint.PipelineJobID)
		}
		topLevel, dErr := decodeStringList(snap.TopLevelJSON)
		if dErr != nil {
			return RunResult{}, dErr
		}
		if len(topLevel) > 0 {
			allowed := make(map[string]bool, len(topLevel))
			for _, name := range topLevel {
				if trimmed := strings.Trim(name, "/"); trimmed != "" {
					allowed[trimmed] = true
				}
			}
			filtered := make([]localFileEntry, 0, len(entries))
			for _, entry := range entries {
				if allowed[entry.Name] {
					filtered = append(filtered, entry)
				}
			}
			entries = filtered
		}
		activeSnapshotID = snap.ID
	}

	var skipIndex *localSkipIndex
	if hydratedHint == nil || !hydratedHint.OverwriteExisting {
		if loaded, loadErr := s.loadLocalSkipIndex(index); loadErr != nil {
			s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.local_cache_failed").
				Narrative("加载本地整理历史缓存失败，将改为逐文件校验").
				Error(loadErr))
		} else {
			skipIndex = loaded
		}
	}

	taskDisplayName := firstNonEmptyOrg(task.Name, fmt.Sprintf("#%d", index))
	s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.local_start").
		Narrative("开始执行本地整理任务「%s」（方式：%s），扫描目录 %s", taskDisplayName, opName, task.SourcePath).
		FlowLabeled("目录配置", task.SourcePath, firstNonEmptyOrg(task.TVDestPath, task.MovieDestPath)).
		Group("目标目录", hexlog.Mono("电影目标", task.MovieDestPath), hexlog.Mono("剧集目标", task.TVDestPath)))

	stats := &localRunStats{}

	for _, entry := range entries {
		select {
		case <-ctx.Done():
			s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.local_cancelled").
				Narrative("本地整理任务「%s」已按请求取消", taskDisplayName))
			return RunResult{}, ctx.Err()
		default:
		}

		if entry.IsDir {
			s.processLocalDir(ctx, tmdb, &task, mediaExts, fileOp, entry, index, stats, cfg.Movie, cfg.TV, skipIndex)
		} else if isVideoFile(entry.Name, mediaExts) {
			s.processLocalStandaloneVideo(ctx, tmdb, &task, fileOp, entry, index, stats, cfg.Movie, cfg.TV, skipIndex)
		}
	}

	if activeSnapshotID > 0 && s.store != nil {
		if stats.failed == 0 && !task.DryRun {
			_ = s.store.CompleteShareTransferSnapshot(activeSnapshotID, "", stats.skipped, stats.success)
		} else {
			_ = s.store.FailShareTransferSnapshot(activeSnapshotID)
		}
	}

	elapsed := time.Since(startTime).Round(time.Millisecond)
	localSummary := hexlog.SummarizeCounts(
		hexlog.CountPart{Label: "归档", Count: stats.success, Unit: "项"},
		hexlog.CountPart{Label: "跳过", Count: stats.skipped, Unit: "项"},
		hexlog.CountPart{Label: "失败", Count: stats.failed, Unit: "项"},
	)
	localNarrative := fmt.Sprintf("本地整理「%s」（%s）巡检完毕，无新增变更", taskDisplayName, opName)
	if stats.success > 0 || stats.failed > 0 {
		localNarrative = fmt.Sprintf("本地整理「%s」（%s）完成：%s", taskDisplayName, opName, localSummary)
	} else if stats.skipped > 0 {
		localNarrative = fmt.Sprintf("本地整理「%s」（%s）无新增变更，跳过 %d 项", taskDisplayName, opName, stats.skipped)
	}
	completeLevel := "success"
	if stats.failed > 0 {
		completeLevel = "error"
	}
	localEv := hexlog.New(completeLevel, "organizer", "organizer.local_complete").
		Narrative("%s", localNarrative).
		Duration(elapsed).
		FlowLabeled("本地整理", task.SourcePath, firstNonEmptyOrg(task.TVDestPath, task.MovieDestPath))
	if stats.success > 0 {
		localEv.Metric("归档", fmt.Sprintf("+%d", stats.success), "good")
	}
	if stats.skipped > 0 {
		localEv.Metric("跳过", fmt.Sprintf("%d", stats.skipped))
	}
	if stats.failed > 0 {
		localEv.Metric("失败", fmt.Sprintf("%d", stats.failed), "bad")
	}
	s.emitEvent(ctx, localEv.
		Group("媒体统计",
			hexlog.F("电影", fmt.Sprintf("%d 部", stats.movieCount)),
			hexlog.F("剧集", fmt.Sprintf("%d 部", stats.tvCount)),
		).
		Data("task_name", taskDisplayName).
		Data("source", task.SourcePath).
		Data("mode", opName).
		Data("movies", stats.movieCount).
		Data("tvs", stats.tvCount).
		Data("succeeded", stats.success).
		Data("skipped", stats.skipped).
		Data("failed", stats.failed).
		Data("duration", hexlog.FormatDuration(elapsed)))

	entriesOut := uniqueLocalStrmEntries(stats.strmEntries)
	result := RunResult{
		StrmPaths:      strmPathsFromEntries(entriesOut),
		StrmEntries:    entriesOut,
		PipelineJobID:  hydratedHint.pipelineJobID(),
		MediaType:      mediaContext.MediaType,
		TMDBID:         mediaContext.TMDBID,
		ProcessedCount: stats.processed,
		SkippedCount:   stats.skipped,
		FailedCount:    stats.failed,
	}
	if stats.failed > 0 && len(entriesOut) == 0 && (mediaContext.IsLocked() || hydratedHint.pipelineJobID() > 0) {
		return result, fmt.Errorf("本地整理执行失败（失败 %d 项，无成功入库文件）", stats.failed)
	}
	return result, nil
}

func (s *Service) runManualLocalTask(ctx context.Context, cfg *gcfg.Config, index int, task gcfg.OrganizerTask, files []ManualFile, startTime time.Time) (RunResult, error) {
	if task.TaskType != "local" {
		return RunResult{}, fmt.Errorf("任务类型不是本地整理: %s", task.Name)
	}
	var fileOp localOpFunc
	switch task.LocalMode {
	case "move":
		fileOp = localOpMove
	case "hardlink":
		fileOp = localOpHardlink
	case "copy":
		fileOp = localOpCopy
	default:
		return RunResult{}, fmt.Errorf("不支持的本地整理方式: %s（支持 move / hardlink / copy）", task.LocalMode)
	}

	opName := localOpName(task.LocalMode)
	ctx = withRunLogContext(ctx, runLogContext{
		TaskIndex: index,
		TaskName:  task.Name,
		Mode:      opName,
	})
	tmdb := NewTMDBClient(cfg.Organizer.TMDBAPIKey, cfg.Organizer.Language, cfg.Organizer.Region)
	if err := tmdb.SetProxy(cfg.System.Proxy); err != nil {
		s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.proxy_invalid").
			Narrative("TMDB 代理配置无效，已跳过代理直接连接").
			Group("代理", hexlog.Mono("配置值", cfg.System.Proxy)).
			Error(err))
	}
	mediaExts := cfg.Strm.MediaExtMap()
	var skipIndex *localSkipIndex
	if loaded, loadErr := s.loadLocalSkipIndex(index); loadErr != nil {
		s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.local_cache_failed").
			Narrative("加载本地整理历史缓存失败，将改为逐文件校验").
			Error(loadErr))
	} else {
		skipIndex = loaded
	}
	stats := &localRunStats{}
	taskDisplayName := firstNonEmptyOrg(task.Name, fmt.Sprintf("#%d", index))

	s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.local_manual_start").
		Narrative("开始手动本地整理任务「%s」（%s），共选择 %d 个项目", taskDisplayName, opName, len(files)).
		Metric("选择项", fmt.Sprintf("%d 项", len(files))))
	for _, item := range files {
		select {
		case <-ctx.Done():
			s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.local_cancelled").
				Narrative("手动本地整理任务「%s」已按请求取消", taskDisplayName))
			return RunResult{}, ctx.Err()
		default:
		}
		entry, err := manualLocalEntry(item)
		if err != nil {
			stats.failed++
			s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.local_read_failed").
				Narrative("读取手动选择的本地路径「%s」失败", hexlog.PathLeaf(item.Path)).
				Group("文件", hexlog.Mono("路径", item.Path)).
				Error(err))
			s.recordOrganizerFailure("failed", item.Name, item.Path, err.Error())
			continue
		}
		if entry.IsDir {
			s.processLocalDir(ctx, tmdb, &task, mediaExts, fileOp, entry, index, stats, cfg.Movie, cfg.TV, skipIndex)
			continue
		}
		if !isVideoFile(entry.Name, mediaExts) {
			stats.skipped++
			continue
		}
		s.processLocalStandaloneVideo(ctx, tmdb, &task, fileOp, entry, index, stats, cfg.Movie, cfg.TV, skipIndex)
	}

	elapsed := time.Since(startTime).Round(time.Millisecond)
	manualLocalSummary := hexlog.SummarizeCounts(
		hexlog.CountPart{Label: "归档", Count: stats.success, Unit: "项"},
		hexlog.CountPart{Label: "跳过", Count: stats.skipped, Unit: "项"},
		hexlog.CountPart{Label: "失败", Count: stats.failed, Unit: "项"},
	)
	manualLocalNarrative := fmt.Sprintf("手动本地整理「%s」（%s）完成，无新增变更", taskDisplayName, opName)
	if stats.success > 0 || stats.failed > 0 {
		manualLocalNarrative = fmt.Sprintf("手动本地整理「%s」（%s）完成：%s", taskDisplayName, opName, manualLocalSummary)
	} else if stats.skipped > 0 {
		manualLocalNarrative = fmt.Sprintf("手动本地整理「%s」（%s）无新增变更，跳过 %d 项", taskDisplayName, opName, stats.skipped)
	}
	manualLevel := "success"
	if stats.failed > 0 {
		manualLevel = "error"
	}
	manualLocalEv := hexlog.New(manualLevel, "organizer", "organizer.local_complete").
		Narrative("%s", manualLocalNarrative).
		Duration(elapsed)
	if stats.success > 0 {
		manualLocalEv.Metric("归档", fmt.Sprintf("+%d", stats.success), "good")
	}
	if stats.skipped > 0 {
		manualLocalEv.Metric("跳过", fmt.Sprintf("%d", stats.skipped))
	}
	if stats.failed > 0 {
		manualLocalEv.Metric("失败", fmt.Sprintf("%d", stats.failed), "bad")
	}
	s.emitEvent(ctx, manualLocalEv.
		Group("媒体统计",
			hexlog.F("电影", fmt.Sprintf("%d 部", stats.movieCount)),
			hexlog.F("剧集", fmt.Sprintf("%d 部", stats.tvCount)),
		).
		Data("task_name", taskDisplayName).
		Data("mode", opName).
		Data("movies", stats.movieCount).
		Data("tvs", stats.tvCount).
		Data("succeeded", stats.success).
		Data("skipped", stats.skipped).
		Data("failed", stats.failed).
		Data("duration", hexlog.FormatDuration(elapsed)))
	entriesOut := uniqueLocalStrmEntries(stats.strmEntries)
	return RunResult{
		StrmPaths:      strmPathsFromEntries(entriesOut),
		StrmEntries:    entriesOut,
		ProcessedCount: stats.processed,
		SkippedCount:   stats.skipped,
		FailedCount:    stats.failed,
	}, nil
}

func manualLocalEntry(item ManualFile) (localFileEntry, error) {
	path := filepath.Clean(item.Path)
	info, err := os.Stat(path)
	if err != nil {
		return localFileEntry{}, err
	}
	name := item.Name
	if name == "" {
		name = info.Name()
	}
	return localFileEntry{
		Name:  name,
		Path:  path,
		IsDir: info.IsDir(),
		Size:  info.Size(),
	}, nil
}

func (s *Service) shouldSkipLocalEntry(taskIndex int, entry localFileEntry, skipIndexes ...*localSkipIndex) bool {
	if len(skipIndexes) > 0 && skipIndexes[0] != nil {
		return skipIndexes[0].shouldSkip(entry)
	}
	if s.store == nil {
		return false
	}
	paths := []string{localRecordPath(entry.Path)}
	record, err := s.store.LatestSuccessOrganizerRecordByOriginalPaths(taskIndex, paths)
	if err != nil || record == nil || record.TargetPath == "" {
		return false
	}
	if _, err := os.Stat(strings.TrimSpace(record.TargetPath)); err == nil {
		return true
	}
	return false
}

func localTargetPathCandidates(path string) []string {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	return []string{path}
}

func readLocalDir(path string) ([]localFileEntry, error) {
	dirEntries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	entries := make([]localFileEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		if shouldIgnoreLocalEntryName(de.Name()) {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		entries = append(entries, localFileEntry{
			Name:  de.Name(),
			Path:  filepath.Join(path, de.Name()),
			IsDir: de.IsDir(),
			Size:  info.Size(),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name < entries[j].Name
	})
	return entries, nil
}

func (s *Service) processLocalDir(ctx context.Context, tmdb *TMDBClient, task *gcfg.OrganizerTask, mediaExts map[string]bool, fileOp localOpFunc, dir localFileEntry, taskIndex int, stats *localRunStats, moviePolicy, tvPolicy gcfg.CategoryPolicy, skipIndexes ...*localSkipIndex) {
	var skipIndex *localSkipIndex
	if len(skipIndexes) > 0 {
		skipIndex = skipIndexes[0]
	}
	children, err := readLocalDir(dir.Path)
	if err != nil {
		stats.failed++
		s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.local_read_failed").
			Narrative("读取本地目录「%s」失败", dir.Name).
			Group("路径", hexlog.Mono("目录", dir.Path)).
			Error(err))
		s.recordOrganizerFailure("failed", dir.Name, dir.Path, err.Error())
		return
	}

	var videos []localFileEntry
	var subDirs []localFileEntry
	for _, child := range children {
		if child.IsDir {
			subDirs = append(subDirs, child)
		} else if isVideoFile(child.Name, mediaExts) && !tooSmall(child.Size, task.MinVideoSizeMB) {
			videos = append(videos, child)
		}
	}

	if len(videos) == 0 && len(subDirs) == 0 {
		stats.skipped++
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_empty_dir").
			Narrative("已跳过不含可整理视频的目录「%s」", dir.Name).
			Group("路径", hexlog.Mono("目录", dir.Path)))
		return
	}

	if isGenericContainerDirName(dir.Name) {
		for _, subDir := range subDirs {
			s.processLocalDir(ctx, tmdb, task, mediaExts, fileOp, subDir, taskIndex, stats, moviePolicy, tvPolicy, skipIndex)
		}
		for _, video := range videos {
			s.processLocalStandaloneVideo(ctx, tmdb, task, fileOp, video, taskIndex, stats, moviePolicy, tvPolicy, skipIndex)
		}
		return
	}

	mediaCtx := localMediaHintFromContext(ctx).effectiveContext()
	if mediaCtx.IsLocked() {
		switch mediaCtx.MediaType {
		case "tv":
			if task.TVDestPath == "" {
				stats.skipped += len(videos)
				s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_unconfigured_dest").
					Narrative("已跳过剧集目录「%s」（未配置剧集目标目录）", dir.Name).
					Group("路径", hexlog.Mono("目录", dir.Path)))
				return
			}
			s.processLocalTVDir(ctx, tmdb, task, mediaExts, fileOp, dir, subDirs, videos, taskIndex, stats, tvPolicy, skipIndex)
			return
		case "movie":
			if len(videos) == 0 {
				for _, subDir := range subDirs {
					s.processLocalDir(ctx, tmdb, task, mediaExts, fileOp, subDir, taskIndex, stats, moviePolicy, tvPolicy, skipIndex)
				}
				return
			}
			if task.MovieDestPath == "" {
				stats.skipped += len(videos)
				s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_unconfigured_dest").
					Narrative("已跳过电影目录「%s」（未配置电影目标目录）", dir.Name).
					Group("路径", hexlog.Mono("目录", dir.Path)))
				return
			}
			s.processLocalMovieDir(ctx, tmdb, task, fileOp, dir, videos, taskIndex, stats, moviePolicy, skipIndex)
			return
		}
	}

	if isLocalSeriesDir(subDirs, videos) {
		if task.TVDestPath == "" {
			stats.skipped += len(videos)
			s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_unconfigured_dest").
				Narrative("已跳过剧集目录「%s」（未配置剧集目标目录）", dir.Name).
				Group("路径", hexlog.Mono("目录", dir.Path)))
			return
		}
		s.processLocalTVDir(ctx, tmdb, task, mediaExts, fileOp, dir, subDirs, videos, taskIndex, stats, tvPolicy, skipIndex)
	} else if len(videos) == 0 {
		for _, subDir := range subDirs {
			s.processLocalDir(ctx, tmdb, task, mediaExts, fileOp, subDir, taskIndex, stats, moviePolicy, tvPolicy, skipIndex)
		}
	} else {
		if task.MovieDestPath == "" {
			stats.skipped += len(videos)
			s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_unconfigured_dest").
				Narrative("已跳过电影目录「%s」（未配置电影目标目录）", dir.Name).
				Group("路径", hexlog.Mono("目录", dir.Path)))
			return
		}
		s.processLocalMovieDir(ctx, tmdb, task, fileOp, dir, videos, taskIndex, stats, moviePolicy, skipIndex)
	}
}

func isLocalSeriesDir(subDirs []localFileEntry, videos []localFileEntry) bool {
	for _, v := range videos {
		if isEpisodeName(v.Name) {
			return true
		}
	}
	for _, d := range subDirs {
		if isSeasonDirectoryName(d.Name) {
			return true
		}
	}
	return false
}

func (s *Service) processLocalStandaloneVideo(ctx context.Context, tmdb *TMDBClient, task *gcfg.OrganizerTask, fileOp localOpFunc, file localFileEntry, taskIndex int, stats *localRunStats, moviePolicy, tvPolicy gcfg.CategoryPolicy, skipIndexes ...*localSkipIndex) {
	if tooSmall(file.Size, task.MinVideoSizeMB) {
		stats.skipped++
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_small_video").
			Narrative("已跳过过小视频「%s」（体积 %s，低于阈值 %d MB）", file.Name, hexlog.FormatBytes(file.Size), task.MinVideoSizeMB).
			Group("文件", hexlog.Mono("路径", file.Path), hexlog.F("体积", hexlog.FormatBytes(file.Size))))
		return
	}
	mediaCtx := localMediaHintFromContext(ctx).effectiveContext()
	isTV := isEpisodeName(file.Name)
	if mediaCtx.IsLocked() {
		isTV = mediaCtx.MediaType == "tv"
	}
	if isTV {
		if strings.TrimSpace(task.TVDestPath) == "" {
			stats.skipped++
			s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_unconfigured_dest").
				Narrative("已跳过散落剧集文件「%s」（未配置剧集目标目录）", file.Name).
				Group("文件", hexlog.Mono("路径", file.Path)))
			return
		}
		s.processLocalTVFile(ctx, tmdb, task, fileOp, file, taskIndex, stats, tvPolicy, skipIndexes...)
		return
	}
	if strings.TrimSpace(task.MovieDestPath) == "" {
		stats.skipped++
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_unconfigured_dest").
			Narrative("已跳过散落电影文件「%s」（未配置电影目标目录）", file.Name).
			Group("文件", hexlog.Mono("路径", file.Path)))
		return
	}
	s.processLocalMovieFile(ctx, tmdb, task, fileOp, file, taskIndex, stats, moviePolicy, skipIndexes...)
}

func (s *Service) processLocalTVFile(ctx context.Context, tmdb *TMDBClient, task *gcfg.OrganizerTask, fileOp localOpFunc, file localFileEntry, taskIndex int, stats *localRunStats, tvPolicy gcfg.CategoryPolicy, skipIndexes ...*localSkipIndex) {
	if s.shouldSkipLocalEntry(taskIndex, file, skipIndexes...) {
		stats.skipped++
		return
	}
	parsed := ParseMediaName(file.Name)
	if ShouldSkipEpisode(parsed) {
		stats.skipped++
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_extra").
			Narrative("已跳过非正片附加内容「%s」", file.Name).
			Group("文件", hexlog.Mono("路径", file.Path)))
		return
	}
	stats.processed++
	match, err := s.resolveMediaMatch(ctx, tmdb, "tv", parsed.Title, parsed.Year, file.Name, localMediaHintFromContext(ctx))
	if err != nil {
		stats.failed++
		s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.tmdb_search_failed").
			Narrative("TMDB 未能匹配剧集文件「%s」", file.Name).
			Group("文件", hexlog.Mono("路径", file.Path), hexlog.F("解析标题", parsed.Title)).
			Error(err))
		s.createLocalOrganizerRecord(ctx, taskIndex, *task, "tv", file.Name, file.Path, file.Size, parsed, nil, "", "", "failed", err.Error())
		return
	}
	season := parsed.Season
	if !parsed.SeasonExplicit && !hasExplicitSeasonMarker(file.Name) {
		if hint := localMediaHintFromContext(ctx); hint != nil && hint.effectiveContext().SeasonNumber != nil && *hint.effectiveContext().SeasonNumber > 0 && season <= 1 {
			season = *hint.effectiveContext().SeasonNumber
		} else if season <= 0 {
			season = 1
		}
	}
	showDir := filepath.Join(categoryDestPath(task.TVDestPath, match, tvPolicy), movieBaseName(match))
	s.processLocalSeasonVideos(ctx, tmdb, task, fileOp, match, showDir, season, []localFileEntry{file}, taskIndex, stats, "tv")
	stats.tvCount++
}

func (s *Service) processLocalMovieFile(ctx context.Context, tmdb *TMDBClient, task *gcfg.OrganizerTask, fileOp localOpFunc, file localFileEntry, taskIndex int, stats *localRunStats, moviePolicy gcfg.CategoryPolicy, skipIndexes ...*localSkipIndex) {
	if s.shouldSkipLocalEntry(taskIndex, file, skipIndexes...) {
		stats.skipped++
		return
	}
	stats.processed++
	parsed := ParseMediaName(file.Name)
	match, err := s.resolveMediaMatch(ctx, tmdb, "movie", parsed.Title, parsed.Year, file.Name, localMediaHintFromContext(ctx), parsed.AlternateTitle)
	if err != nil {
		stats.failed++
		s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.tmdb_search_failed").
			Narrative("TMDB 未能匹配电影文件「%s」", file.Name).
			Group("文件", hexlog.Mono("路径", file.Path), hexlog.F("解析标题", parsed.Title)).
			Error(err))
		s.createLocalOrganizerRecord(ctx, taskIndex, *task, "movie", file.Name, file.Path, file.Size, parsed, nil, "", "", "failed", err.Error())
		return
	}
	ext := filepath.Ext(file.Name)
	newName := FormatMovieFileNameWithFields(match, parsed, ext, task.MovieNamingFields)
	baseName := movieBaseName(match)
	catPath := categoryDestPath(task.MovieDestPath, match, moviePolicy)
	destDir := filepath.Join(catPath, baseName)
	destPath := filepath.Join(destDir, newName)

	if task.DryRun {
		stats.success++
		stats.movieCount++
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.dryrun_plan").
			Narrative("【演练】计划将电影《%s》的「%s」归档至本地目录", baseName, file.Name).
			FlowLabeled("演练目标", file.Path, destPath).
			Group("媒体", hexlog.F("类型", "电影"), hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID))))
		s.createLocalOrganizerRecord(ctx, taskIndex, *task, "movie", file.Name, file.Path, file.Size, parsed, match, newName, destPath, "success", "dry-run")
		return
	}

	opStart := time.Now()
	if err := fileOp(file.Path, destPath); err != nil {
		stats.failed++
		s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.local_op_failed").
			Narrative("本地%s电影《%s》失败：「%s」", localOpName(task.LocalMode), baseName, file.Name).
			Flow(file.Path, destPath).
			Group("媒体", hexlog.F("类型", "电影"), hexlog.F("标题", baseName), hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID))).
			Error(err))
		s.createLocalOrganizerRecord(ctx, taskIndex, *task, "movie", file.Name, file.Path, file.Size, parsed, match, newName, destPath, "failed", err.Error())
		return
	}

	opElapsed := time.Since(opStart)
	stats.success++
	stats.movieCount++
	appendLocalStrmEntry(ctx, stats, destPath, file.Size, "movie", match)
	sizeStr := hexlog.FormatBytes(file.Size)
	sizePart := ""
	if sizeStr != "" {
		sizePart = fmt.Sprintf("（%s）", sizeStr)
	}
	s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.local_movie").
		Narrative("已通过%s整理电影《%s》：「%s」%s，耗时 %s", localOpName(task.LocalMode), baseName, newName, sizePart, hexlog.FormatDuration(opElapsed)).
		FlowLabeled("本地归档", file.Path, destPath).
		Duration(opElapsed).
		Metric("大小", sizeStr).
		Group("媒体", hexlog.F("类型", "电影"), hexlog.F("标题", baseName), hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID))).
		Files(hexlog.FileDetail{Name: newName, From: file.Path, To: destPath, SizeBytes: file.Size, Status: "ok"}))
	s.createLocalOrganizerRecord(ctx, taskIndex, *task, "movie", file.Name, file.Path, file.Size, parsed, match, newName, destPath, "success", localOpName(task.LocalMode))
	s.scrapeLocalMetadata(ctx, tmdb, *task, match, destPath, parsed)
}

func (s *Service) processLocalMovieDir(ctx context.Context, tmdb *TMDBClient, task *gcfg.OrganizerTask, fileOp localOpFunc, dir localFileEntry, videos []localFileEntry, taskIndex int, stats *localRunStats, moviePolicy gcfg.CategoryPolicy, skipIndexes ...*localSkipIndex) {
	videos = s.filterPendingLocalEntries(taskIndex, videos, stats, skipIndexes...)
	if len(videos) == 0 {
		return
	}
	stats.processed++
	parsed := ParseMediaName(dir.Name)
	rawName := dir.Name
	if parsed.Title == "" && len(videos) > 0 {
		parsed = ParseMediaName(videos[0].Name)
		rawName = videos[0].Name
	}
	match, err := s.resolveMediaMatch(ctx, tmdb, "movie", parsed.Title, parsed.Year, rawName, localMediaHintFromContext(ctx), parsed.AlternateTitle)
	if err != nil {
		stats.failed++
		s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.tmdb_search_failed").
			Narrative("TMDB 未能匹配电影目录「%s」", dir.Name).
			Group("路径", hexlog.Mono("目录", dir.Path), hexlog.F("解析标题", parsed.Title)).
			Error(err))
		for _, v := range videos {
			vParsed := ParseMediaName(v.Name)
			s.createLocalOrganizerRecord(ctx, taskIndex, *task, "movie", v.Name, v.Path, v.Size, vParsed, nil, "", "", "failed", err.Error())
		}
		return
	}
	baseName := movieBaseName(match)
	catPath := categoryDestPath(task.MovieDestPath, match, moviePolicy)
	destDir := filepath.Join(catPath, baseName)

	sort.Slice(videos, func(i, j int) bool { return videos[i].Size > videos[j].Size })

	for _, video := range videos {
		vParsed := ParseMediaName(video.Name)
		ext := filepath.Ext(video.Name)
		newName := FormatMovieFileNameWithFields(match, vParsed, ext, task.MovieNamingFields)
		destPath := filepath.Join(destDir, newName)

		if task.DryRun {
			s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.dryrun_plan").
				Narrative("【演练】计划将电影《%s》的「%s」归档至本地目录", baseName, video.Name).
				FlowLabeled("演练目标", video.Path, destPath).
				Group("媒体", hexlog.F("类型", "电影"), hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID))))
			s.createLocalOrganizerRecord(ctx, taskIndex, *task, "movie", video.Name, video.Path, video.Size, vParsed, match, newName, destPath, "success", "dry-run")
			continue
		}

		opStart := time.Now()
		if err := fileOp(video.Path, destPath); err != nil {
			stats.failed++
			s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.local_op_failed").
				Narrative("本地%s电影《%s》失败：「%s」", localOpName(task.LocalMode), baseName, video.Name).
				Flow(video.Path, destPath).
				Group("媒体", hexlog.F("类型", "电影"), hexlog.F("标题", baseName), hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID))).
				Error(err))
			s.createLocalOrganizerRecord(ctx, taskIndex, *task, "movie", video.Name, video.Path, video.Size, vParsed, match, newName, destPath, "failed", err.Error())
			continue
		}

		opElapsed := time.Since(opStart)
		stats.success++
		appendLocalStrmEntry(ctx, stats, destPath, video.Size, "movie", match)
		sizeStr := hexlog.FormatBytes(video.Size)
		sizePart := ""
		if sizeStr != "" {
			sizePart = fmt.Sprintf("（%s）", sizeStr)
		}
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.local_movie").
			Narrative("已通过%s整理电影《%s》：「%s」%s，耗时 %s", localOpName(task.LocalMode), baseName, newName, sizePart, hexlog.FormatDuration(opElapsed)).
			FlowLabeled("本地归档", video.Path, destPath).
			Duration(opElapsed).
			Metric("大小", sizeStr).
			Group("媒体", hexlog.F("类型", "电影"), hexlog.F("标题", baseName), hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID))).
			Files(hexlog.FileDetail{Name: newName, From: video.Path, To: destPath, SizeBytes: video.Size, Status: "ok"}))
		s.createLocalOrganizerRecord(ctx, taskIndex, *task, "movie", video.Name, video.Path, video.Size, vParsed, match, newName, destPath, "success", localOpName(task.LocalMode))
		s.scrapeLocalMetadata(ctx, tmdb, *task, match, destPath, vParsed)
	}
	stats.movieCount++
}

func (s *Service) processLocalTVDir(ctx context.Context, tmdb *TMDBClient, task *gcfg.OrganizerTask, mediaExts map[string]bool, fileOp localOpFunc, dir localFileEntry, subDirs []localFileEntry, videos []localFileEntry, taskIndex int, stats *localRunStats, tvPolicy gcfg.CategoryPolicy, skipIndexes ...*localSkipIndex) {
	var skipIndex *localSkipIndex
	if len(skipIndexes) > 0 {
		skipIndex = skipIndexes[0]
	}
	videos = s.filterPendingLocalEntries(taskIndex, videos, stats, skipIndex)
	stats.processed++
	parsed := ParseMediaName(dir.Name)
	rawName := dir.Name
	if (parsed.Title == "" || looksLikeSeasonDir(dir.Name)) && len(videos) > 0 {
		parsed = ParseMediaName(videos[0].Name)
		rawName = videos[0].Name
	}
	hint := localMediaHintFromContext(ctx)
	match, err := s.resolveMediaMatch(ctx, tmdb, "tv", parsed.Title, parsed.Year, rawName, hint)
	if err != nil {
		stats.failed++
		s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.tmdb_search_failed").
			Narrative("TMDB 未能匹配剧集目录「%s」", dir.Name).
			Group("路径", hexlog.Mono("目录", dir.Path), hexlog.F("解析标题", parsed.Title)).
			Error(err))
		for _, v := range videos {
			vParsed := ParseMediaName(v.Name)
			s.createLocalOrganizerRecord(ctx, taskIndex, *task, "tv", v.Name, v.Path, v.Size, vParsed, nil, "", "", "failed", err.Error())
		}
		return
	}
	baseName := movieBaseName(match)
	catPath := categoryDestPath(task.TVDestPath, match, tvPolicy)
	showDir := filepath.Join(catPath, baseName)

	var hintSeason int
	if hint != nil && hint.effectiveContext().SeasonNumber != nil && *hint.effectiveContext().SeasonNumber > 0 {
		hintSeason = *hint.effectiveContext().SeasonNumber
	}
	seasonVideoMap := make(map[int][]localFileEntry)
	for _, v := range videos {
		vParsed := ParseMediaName(v.Name)
		season := vParsed.Season
		// 只有完全没有季标记时才回退到锁定季或第 1 季；显式 S00 属于特典季，要保留 0。
		if !vParsed.SeasonExplicit && !hasExplicitSeasonMarker(v.Name) {
			if hintSeason > 0 && season <= 1 {
				season = hintSeason
			} else if season <= 0 {
				season = 1
			}
		}
		seasonVideoMap[season] = append(seasonVideoMap[season], v)
	}

	processedSeasons := make(map[int]bool)

	for _, sd := range subDirs {
		if !looksLikeSeasonDir(sd.Name) {
			continue
		}
		season := extractSeasonNumber(sd.Name)
		children, err := readLocalDir(sd.Path)
		if err != nil {
			stats.failed++
			s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.local_read_failed").
				Narrative("读取季目录「%s」失败", sd.Name).
				Group("路径", hexlog.Mono("目录", sd.Path)).
				Error(err))
			s.recordOrganizerFailure("failed", sd.Name, sd.Path, err.Error())
			continue
		}
		var seasonVideos []localFileEntry
		for _, child := range children {
			if !child.IsDir && isVideoFile(child.Name, mediaExts) && !tooSmall(child.Size, task.MinVideoSizeMB) {
				seasonVideos = append(seasonVideos, child)
			}
		}
		seasonVideos = s.filterPendingLocalEntries(taskIndex, seasonVideos, stats, skipIndex)
		if len(seasonVideos) == 0 {
			continue
		}
		s.processLocalSeasonVideos(ctx, tmdb, task, fileOp, match, showDir, season, seasonVideos, taskIndex, stats, "tv")
		processedSeasons[season] = true
	}

	for season, sv := range seasonVideoMap {
		if processedSeasons[season] {
			continue
		}
		s.processLocalSeasonVideos(ctx, tmdb, task, fileOp, match, showDir, season, sv, taskIndex, stats, "tv")
	}

	stats.tvCount++
}

func (s *Service) filterPendingLocalEntries(taskIndex int, videos []localFileEntry, stats *localRunStats, skipIndexes ...*localSkipIndex) []localFileEntry {
	pending := videos[:0]
	for _, video := range videos {
		if s.shouldSkipLocalEntry(taskIndex, video, skipIndexes...) {
			stats.skipped++
			continue
		}
		pending = append(pending, video)
	}
	return pending
}

func (s *Service) processLocalSeasonVideos(ctx context.Context, tmdb *TMDBClient, task *gcfg.OrganizerTask, fileOp localOpFunc, match *TMDBMatch, showDir string, season int, videos []localFileEntry, taskIndex int, stats *localRunStats, mediaType string) {
	hint := localMediaHintFromContext(ctx)
	epPlans := s.loadEpisodePlanIndex(hint.pipelineJobID())
	episodes := make([]ParsedName, 0, len(videos))
	matchedPlans := make([]*database.DownloadEpisodePlan, len(videos))
	sort.Slice(videos, func(i, j int) bool { return videos[i].Name < videos[j].Name })
	for i, v := range videos {
		parsed := ParseMediaName(v.Name)
		if season > 1 && parsed.Season == 1 && parsed.Episode > 0 && !parsed.SeasonExplicit && !hasExplicitSeasonMarker(v.Name) {
			parsed.Season = season
		}
		if epPlan := epPlans.match(v.Path, v.Name); epPlan != nil {
			matchedPlans[i] = epPlan
			if epPlan.LibrarySeason > 0 {
				parsed.Season = epPlan.LibrarySeason
				parsed.SeasonExplicit = true
			}
			if epPlan.LibraryEpisode > 0 {
				parsed.Episode = epPlan.LibraryEpisode
			}
		}
		episodes = append(episodes, parsed)
	}
	sourceEpisodes := append([]ParsedName(nil), episodes...)
	episodes = NormalizeEpisodeSequenceForMatch(episodes, match)

	destinationSeason := season
	for i, episode := range episodes {
		if episode.Season > 0 && episode.Season != sourceEpisodes[i].Season {
			destinationSeason = episode.Season
			break
		}
	}

	showTitle := movieBaseName(match)
	for i, video := range videos {
		ep := episodes[i]
		epPlan := matchedPlans[i]
		if epPlan != nil {
			if !epPlan.Selected {
				stats.skipped++
				s.markEpisodePlanStatus(epPlan.ID, database.EpisodePlanStatusSkipped, "", "三坐标计划已取消选中")
				continue
			}
			if epPlan.LibrarySeason > 0 {
				ep.Season = epPlan.LibrarySeason
				ep.SeasonExplicit = true
			}
			if epPlan.LibraryEpisode > 0 {
				ep.Episode = epPlan.LibraryEpisode
			}
		}
		if ShouldSkipEpisode(ep) || isExtraOrSampleVideo(video.Name) {
			stats.skipped++
			if epPlan != nil {
				s.markEpisodePlanStatus(epPlan.ID, database.EpisodePlanStatusSkipped, "", "非正片附加内容")
			}
			s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_extra").
				Narrative("已跳过非正片附加内容「%s」（所属剧集《%s》）", video.Name, showTitle).
				Group("文件", hexlog.Mono("路径", video.Path)))
			continue
		}
		if ep.Season <= 0 && !hasExplicitSeasonMarker(video.Name) {
			ep.Season = season
		}
		if !isParsedEpisode(ep, video.Name) && (epPlan == nil || epPlan.LibraryEpisode <= 0) {
			stats.skipped++
			s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.skip_unparsed_episode").
				Narrative("未能从文件名「%s」中识别集数，已跳过（所属剧集《%s》）", video.Name, showTitle).
				Group("文件", hexlog.Mono("路径", video.Path)))
			continue
		}

		itemSeason := destinationSeason
		if ep.Season > 0 {
			itemSeason = ep.Season
		}
		seasonLabel := seasonDirName(itemSeason)
		destDir := filepath.Join(showDir, seasonLabel)
		ext := filepath.Ext(video.Name)
		newName := FormatEpisodeFileNameWithFields(match, ep, ext, task.TVNamingFields)
		destPath := filepath.Join(destDir, newName)

		if task.DryRun {
			stats.success++
			s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.dryrun_plan").
				Narrative("【演练】计划将剧集《%s》的「%s」归档至 %s", showTitle, video.Name, seasonLabel).
				FlowLabeled("演练目标", video.Path, destPath).
				Group("媒体", hexlog.F("类型", "剧集"), hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID))))
			s.createLocalOrganizerRecord(ctx, taskIndex, *task, mediaType, video.Name, video.Path, video.Size, ep, match, newName, destPath, "success", "dry-run")
			continue
		}

		opStart := time.Now()
		if err := fileOp(video.Path, destPath); err != nil {
			stats.failed++
			if epPlan != nil {
				s.markEpisodePlanStatus(epPlan.ID, database.EpisodePlanStatusFailed, "", err.Error())
			}
			s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.local_op_failed").
				Narrative("本地%s剧集《%s》失败：「%s」", localOpName(task.LocalMode), showTitle, video.Name).
				Flow(video.Path, destPath).
				Group("媒体", hexlog.F("类型", "剧集"), hexlog.F("标题", showTitle), hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID))).
				Error(err))
			s.createLocalOrganizerRecord(ctx, taskIndex, *task, mediaType, video.Name, video.Path, video.Size, ep, match, newName, destPath, "failed", err.Error())
			continue
		}

		opElapsed := time.Since(opStart)
		stats.success++
		appendLocalStrmEntry(ctx, stats, destPath, video.Size, mediaType, match)
		if epPlan != nil {
			s.markEpisodePlanStatus(epPlan.ID, database.EpisodePlanStatusCompleted, destPath, "")
		}
		sizeStr := hexlog.FormatBytes(video.Size)
		sizePart := ""
		if sizeStr != "" {
			sizePart = fmt.Sprintf("（%s）", sizeStr)
		}
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.local_tv").
			Narrative("已通过%s将剧集《%s》的「%s」%s归档至 %s，耗时 %s",
				localOpName(task.LocalMode), showTitle, newName, sizePart, seasonLabel, hexlog.FormatDuration(opElapsed)).
			FlowLabeled("本地归档", video.Path, destPath).
			Duration(opElapsed).
			Metric("大小", sizeStr).
			Group("媒体",
				hexlog.F("类型", "剧集"),
				hexlog.F("标题", showTitle),
				hexlog.Mono("季集", fmt.Sprintf("S%02dE%02d", ep.Season, ep.Episode)),
				hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID)),
			).
			Files(hexlog.FileDetail{Name: newName, From: video.Path, To: destPath, SizeBytes: video.Size, Status: "ok"}))
		s.createLocalOrganizerRecord(ctx, taskIndex, *task, mediaType, video.Name, video.Path, video.Size, ep, match, newName, destPath, "success", localOpName(task.LocalMode))
		s.scrapeLocalMetadata(ctx, tmdb, *task, match, destPath, ep)
	}
}

func extractSeasonNumber(name string) int {
	name = strings.TrimSpace(name)
	if n, ok := seasonDirectoryNumber(name); ok {
		return n
	}
	if parsed := ParseMediaName(name); parsed.Season > 0 {
		return parsed.Season
	}
	return 1
}
