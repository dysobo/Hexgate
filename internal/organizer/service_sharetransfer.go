package organizer

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
)

type shareTransferOriginalFile struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	ShareCode string `json:"share_code,omitempty"`
}

type shareTransferRunContext struct {
	snapshotID  uint
	snapshotIDs []uint
	shareCode   string
	savePath    string
	files       []shareTransferOriginalFile
	deleted     int
	pending     int
}

func (s *Service) applyShareTransferOriginalNameFilter(ctx context.Context, drv *dualdriver.DualDriver, pathCache *organizerPathCache, taskIndex int, task gcfg.OrganizerTask, mediaExts map[string]bool, root *treeNode, hint *MediaHint) (*shareTransferRunContext, error) {
	if s.store == nil || root == nil {
		return nil, nil
	}
	var pendingSnapshots []database.ShareTransferSnapshot
	if hint != nil && hint.SnapshotID != 0 {
		pending, err := s.store.FindPendingShareTransferSnapshot(hint.SnapshotID, cleanRemotePath(task.SourcePath), taskIndex)
		if err != nil {
			return nil, err
		}
		if hint.PipelineJobID != 0 && pending.PipelineJobID != hint.PipelineJobID {
			return nil, newMediaContextError(MediaErrorIdentity, "快照 %d 未绑定到媒体流水线任务 %d", pending.ID, hint.PipelineJobID)
		}
		pendingSnapshots = []database.ShareTransferSnapshot{*pending}
	} else {
		// Unhinted scheduled/manual scan: protect top-level entries owned by unfinished
		// MediaPipelineJobs (pending debounce, running, failed, or needs_review) so they
		// are never stolen and re-identified blindly by filename.
		s.excludeProtectedPipelineTopLevels(ctx, cleanRemotePath(task.SourcePath), taskIndex, root)
		var err error
		pendingSnapshots, err = s.store.ListPendingShareTransferSnapshots(cleanRemotePath(task.SourcePath), taskIndex)
		if err != nil {
			return nil, err
		}
	}
	if len(pendingSnapshots) == 0 {
		return nil, nil
	}
	if hint != nil && hint.SnapshotID != 0 {
		topLevel, err := decodeStringList(pendingSnapshots[0].TopLevelJSON)
		if err != nil {
			return nil, err
		}
		if retainShareTransferTopLevel(root, topLevel) == 0 {
			return nil, fmt.Errorf("快照 %d 的文件不在待整理目录中", hint.SnapshotID)
		}
	}
	if err := validateLockedPlanTree(root, mediaExts, hint.effectiveContext()); err != nil {
		return nil, err
	}

	currentFiles := make([]shareTransferOriginalFile, 0)
	for _, pending := range pendingSnapshots {
		topLevel, err := decodeStringList(pending.TopLevelJSON)
		if err != nil || len(topLevel) == 0 {
			s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.share_snapshot_invalid").
				Narrative("分享转存目录快照 #%d 解析失败，本次已跳过差分去重", pending.ID).
				Group("快照", hexlog.Mono("快照 ID", fmt.Sprintf("#%d", pending.ID)), hexlog.Mono("分享码", pending.ShareCode)).
				Error(err))
			continue
		}
		files := extractShareTransferFiles(root, topLevel, mediaExts)
		for i := range files {
			files[i].ShareCode = pending.ShareCode
		}
		currentFiles = append(currentFiles, files...)
	}
	if len(currentFiles) == 0 {
		for _, pending := range pendingSnapshots {
			_ = s.store.CompleteShareTransferSnapshot(pending.ID, "", 0, 0)
		}
		return nil, nil
	}
	names := make([]string, 0, len(currentFiles))
	for _, file := range currentFiles {
		names = append(names, file.Name)
	}
	existingNames, err := s.store.ExistingShareTransferOriginalNames(names)
	if err != nil {
		s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.share_history_failed").
			Narrative("读取历史分享转存记录失败，本次暂不做重复文件比对").
			Error(err))
		existingNames = map[string]bool{}
	}

	deletePaths := map[string]bool{}
	keepFiles := make([]shareTransferOriginalFile, 0, len(currentFiles))
	for _, file := range currentFiles {
		if isDistinctShareTransferOriginalName(file.Name) && existingNames[database.NormalizeShareTransferOriginalName(file.Name)] {
			deletePaths[cleanRemotePath(file.Path)] = true
			continue
		}
		keepFiles = append(keepFiles, file)
	}
	snapshotIDs := make([]uint, 0, len(pendingSnapshots))
	for _, pending := range pendingSnapshots {
		snapshotIDs = append(snapshotIDs, pending.ID)
	}
	if task.DryRun {
		pruned := pruneTreePaths(root, deletePaths)
		if len(currentFiles) > 0 {
			s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.share_diff_dryrun").
				Narrative("【演练】已解析 %d 个分享转存快照：发现 %d 个媒体文件，预计去重跳过 %d 个、待整理 %d 个（演练不删云盘）", len(pendingSnapshots), len(currentFiles), pruned, len(keepFiles)).
				Metric("媒体文件", fmt.Sprintf("%d 个", len(currentFiles))).
				Metric("待整理", fmt.Sprintf("%d 个", len(keepFiles))).
				Group("去重摘要", hexlog.F("快照数", fmt.Sprintf("%d", len(pendingSnapshots))), hexlog.F("预计跳过", fmt.Sprintf("%d", pruned))))
		}
		return &shareTransferRunContext{snapshotID: pendingSnapshots[0].ID, snapshotIDs: snapshotIDs, shareCode: pendingSnapshots[0].ShareCode, savePath: pendingSnapshots[0].SavePath, files: keepFiles, deleted: 0, pending: len(keepFiles)}, nil
	}
	filesPayload, err := json.Marshal(currentFiles)
	if err != nil {
		return nil, fmt.Errorf("序列化分享转存结构失败: %w", err)
	}
	for _, pending := range pendingSnapshots {
		if err := s.store.PrepareShareTransferSnapshot(pending.ID, string(filesPayload), len(deletePaths), len(keepFiles)); err != nil {
			return nil, fmt.Errorf("保存分享转存结构失败: %w", err)
		}
	}
	deletedPaths := s.deleteShareTransferDuplicateFilesReturningPaths(ctx, drv, pathCache, deletePaths)
	deleted := len(deletedPaths)
	if deleted > 0 {
		pruneTreePaths(root, deletedPaths)
	}
	if len(currentFiles) > 0 {
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.share_diff_ready").
			Narrative("已解析 %d 个分享转存快照：共 %d 个媒体文件，去重清理 %d 个，剩余 %d 个进入整理", len(pendingSnapshots), len(currentFiles), deleted, len(keepFiles)).
			Metric("待整理", fmt.Sprintf("%d 个", len(keepFiles))).
			Metric("去重删除", fmt.Sprintf("%d 个", deleted)).
			Group("去重摘要", hexlog.F("快照数", fmt.Sprintf("%d", len(pendingSnapshots))), hexlog.F("媒体总数", fmt.Sprintf("%d", len(currentFiles)))))
	}
	return &shareTransferRunContext{snapshotID: pendingSnapshots[0].ID, snapshotIDs: snapshotIDs, shareCode: pendingSnapshots[0].ShareCode, savePath: pendingSnapshots[0].SavePath, files: keepFiles, deleted: deleted, pending: len(keepFiles)}, nil
}

func isDistinctShareTransferOriginalName(name string) bool {
	stem := strings.TrimSpace(strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)))
	if len([]rune(stem)) < 6 {
		return false
	}
	// Avoid matching generic episode-only names like "S01E01", "EP01", "01", "第01集" across unrelated shows.
	parsed := ParseMediaName(name)
	if strings.TrimSpace(parsed.Title) == "" {
		return false
	}
	return true
}

func decodeStringList(payload string) ([]string, error) {
	var values []string
	if strings.TrimSpace(payload) == "" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(payload), &values); err != nil {
		return nil, err
	}
	cleaned := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = cleanRemotePath(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		cleaned = append(cleaned, value)
	}
	sort.Strings(cleaned)
	return cleaned, nil
}

func extractShareTransferFiles(root *treeNode, topLevel []string, mediaExts map[string]bool) []shareTransferOriginalFile {
	if root == nil || len(topLevel) == 0 {
		return nil
	}
	topNames := make(map[string]bool, len(topLevel))
	for _, name := range topLevel {
		name = strings.Trim(name, "/")
		if name != "" {
			topNames[name] = true
		}
	}
	var files []shareTransferOriginalFile
	for _, child := range root.Children {
		if child == nil || !topNames[child.Name] {
			continue
		}
		files = append(files, collectShareTransferFiles(child, mediaExts)...)
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].Path < files[j].Path
	})
	return files
}

func (s *Service) excludeProtectedPipelineTopLevels(ctx context.Context, savePath string, taskIndex int, root *treeNode) int {
	if s == nil || s.store == nil || root == nil || len(root.Children) == 0 {
		return 0
	}
	// Automatically expire ancient stale snapshots (>24h) so dead snapshots never permanently mask folders.
	_, _ = s.store.ExpireStaleShareTransferSnapshots(24 * time.Hour)
	protectedSnaps, err := s.store.ListProtectedPipelineSnapshots(savePath, taskIndex)
	if err != nil || len(protectedSnaps) == 0 {
		return 0
	}
	protectedNames := make(map[string]bool)
	for _, snap := range protectedSnaps {
		if snap.PipelineJobID > 0 && s.store.MediaPipelineJobs != nil {
			if job, jErr := s.store.GetMediaPipelineJob(snap.PipelineJobID); jErr == nil && job != nil {
				switch job.Status {
				case database.MediaPipelineStatusSucceeded, database.MediaPipelineStatusFailed, database.MediaPipelineStatusCancelled:
					// Terminal jobs should not permanently block top-level folder names; release stale snapshot.
					_ = s.store.FailShareTransferSnapshot(snap.ID)
					continue
				}
			}
		}
		topLevel, dErr := decodeStringList(snap.TopLevelJSON)
		if dErr != nil {
			continue
		}
		for _, name := range topLevel {
			if trimmed := strings.Trim(name, "/"); trimmed != "" {
				protectedNames[trimmed] = true
			}
		}
	}
	if len(protectedNames) == 0 {
		return 0
	}
	kept := root.Children[:0]
	excluded := make([]string, 0)
	for _, child := range root.Children {
		if child != nil && protectedNames[child.Name] {
			excluded = append(excluded, child.Name)
			continue
		}
		kept = append(kept, child)
	}
	root.Children = kept
	if len(excluded) > 0 {
		s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_locked_pipeline").
			Narrative("无提示巡检已跳过 %d 个受锁定媒体流水线保护的项目，防止失去订阅 TMDB 身份导致误识别", len(excluded)).
			Metric("保护跳过", fmt.Sprintf("%d 项", len(excluded))).
			Group("保护项", hexlog.Mono("条目", strings.Join(excluded, ", "))))
	}
	return len(excluded)
}

func retainShareTransferTopLevel(root *treeNode, topLevel []string) int {
	if root == nil {
		return 0
	}
	names := make(map[string]bool, len(topLevel))
	for _, name := range topLevel {
		if name = strings.Trim(name, "/"); name != "" {
			names[name] = true
		}
	}
	children := root.Children[:0]
	for _, child := range root.Children {
		if child != nil && names[child.Name] {
			children = append(children, child)
		}
	}
	root.Children = children
	return len(children)
}

func collectShareTransferFiles(node *treeNode, mediaExts map[string]bool) []shareTransferOriginalFile {
	if node == nil {
		return nil
	}
	if !node.IsDir {
		if isVideoFile(node.Name, mediaExts) {
			return []shareTransferOriginalFile{{Path: cleanRemotePath(node.Path), Name: node.Name}}
		}
		return nil
	}
	var files []shareTransferOriginalFile
	for _, child := range node.Children {
		files = append(files, collectShareTransferFiles(child, mediaExts)...)
	}
	return files
}

func (s *Service) deleteShareTransferDuplicateFiles(ctx context.Context, drv *dualdriver.DualDriver, pathCache *organizerPathCache, deletePaths map[string]bool) int {
	return len(s.deleteShareTransferDuplicateFilesReturningPaths(ctx, drv, pathCache, deletePaths))
}

func (s *Service) deleteShareTransferDuplicateFilesReturningPaths(ctx context.Context, drv *dualdriver.DualDriver, pathCache *organizerPathCache, deletePaths map[string]bool) map[string]bool {
	deleted := make(map[string]bool)
	if len(deletePaths) == 0 {
		return deleted
	}
	fileIDs := make([]string, 0, len(deletePaths))
	paths := make([]string, 0, len(deletePaths))
	for path := range deletePaths {
		file, err := pathCache.resolveFile(ctx, path)
		if err != nil {
			s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.share_dedupe_locate_failed").
				Narrative("无法在云端定位待清理的分享重复文件「%s」", hexlog.PathLeaf(path)).
				Group("文件", hexlog.Mono("路径", path)).
				Error(err))
			continue
		}
		if file == nil || file.ID == "" {
			continue
		}
		fileIDs = append(fileIDs, file.ID)
		paths = append(paths, path)
	}
	if len(fileIDs) == 0 {
		return deleted
	}
	if err := drv.Delete(ctx, fileIDs...); err != nil {
		s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.share_dedupe_delete_failed").
			Narrative("批量清理 %d 个分享转存重复文件失败", len(fileIDs)).
			Metric("涉及文件", fmt.Sprintf("%d 个", len(fileIDs)), "bad").
			Error(err))
		return deleted
	}
	for _, path := range paths {
		pathCache.deletePath(path)
		deleted[path] = true
	}
	s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.share_dedupe_deleted").
		Narrative("已批量清理 %d 个重复转存的云端文件", len(fileIDs)).
		Metric("已清理", fmt.Sprintf("%d 个", len(fileIDs))))
	return deleted
}

func (s *Service) recordShareTransferOriginalNames(shareCtx *shareTransferRunContext) {
	if s.store == nil || shareCtx == nil || len(shareCtx.files) == 0 {
		return
	}
	records := make([]database.ShareTransferOriginalName, 0, len(shareCtx.files))
	for _, file := range shareCtx.files {
		records = append(records, database.ShareTransferOriginalName{
			OriginalName: file.Name,
			OriginalPath: file.Path,
			ShareCode:    firstNonEmptyPath(file.ShareCode, shareCtx.shareCode),
			SavePath:     shareCtx.savePath,
		})
	}
	if err := s.store.BatchRecordShareTransferOriginalNames(records); err != nil {
		s.emitEvent(context.Background(), hexlog.New("warn", "organizer", "organizer.share_record_failed").
			Narrative("写入 %d 条分享转存原始文件名历史记录失败", len(records)).
			Error(err))
		return
	}
	s.emitEvent(context.Background(), hexlog.New("info", "organizer", "organizer.share_recorded").
		Narrative("已记录 %d 个分享转存文件的原始文件名，用于后续增量去重", len(records)).
		Metric("记录数", fmt.Sprintf("%d 条", len(records))).
		Group("转存", hexlog.Mono("分享码", shareCtx.shareCode), hexlog.Mono("保存目录", shareCtx.savePath)))
}
