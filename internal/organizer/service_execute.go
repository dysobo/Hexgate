package organizer

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/strm"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

const moveSleep = 2 * time.Second

func (s *Service) executePlan(ctx context.Context, drv *dualdriver.DualDriver, plan organizerPlan, stats *runStats, pathCache *organizerPathCache) ([]strm.MediaEntry, error) {
	if pathCache == nil {
		pathCache = newOrganizerPathCache(drv)
	}
	renamedPaths := make(map[string]string)
	var strmEntries []strm.MediaEntry

	for _, group := range plan.groupedActions() {
		select {
		case <-ctx.Done():
			return strmEntries, ctx.Err()
		default:
		}

		entries, err := s.executeActionGroup(ctx, drv, group, stats, pathCache, renamedPaths)
		strmEntries = append(strmEntries, entries...)
		if err != nil {
			return strmEntries, err
		}
	}
	return uniqueCleanStrmEntries(strmEntries), nil
}

func (s *Service) executeActionGroup(ctx context.Context, drv *dualdriver.DualDriver, group organizerActionGroup, stats *runStats, pathCache *organizerPathCache, renamedPaths map[string]string) ([]strm.MediaEntry, error) {
	mediaKind, mediaTitle := hexlog.ParseMediaResource(group.Resource)
	var strmEntries []strm.MediaEntry
	renameFiles := make(map[string]string)
	renameActions := make([]organizerAction, 0)
	for _, action := range group.Actions {
		if action.Kind != "rename" {
			continue
		}
		currentPath := applyRenamedPath(action.Path, renamedPaths)
		file := pathCache.getFile(currentPath)
		if file == nil || file.ID == "" {
			found, err := pathCache.resolveFile(ctx, currentPath)
			if err != nil {
				stats.failed++
				s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("定位失败: %v", err)})
				s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.locate_failed").
					Narrative("无法在云端定位待重命名文件「%s」", hexlog.PathLeaf(currentPath)).
					Group("文件", hexlog.Mono("路径", currentPath), hexlog.F("目标名", action.NewName)).
					Group("媒体", hexlog.F("类型", mediaKind), hexlog.F("标题", mediaTitle)).
					Error(err))
				continue
			}
			file = found
		}
		s.updateOrganizerRecordIdentity(action.RecordID, file)
		if file.Name == action.NewName {
			continue
		}
		renameFiles[file.ID] = action.NewName
		renameActions = append(renameActions, action)
	}
	if len(renameFiles) > 0 {
		renameStart := time.Now()
		if err := drv.BatchRename(ctx, renameFiles); err != nil {
			stats.failed += len(renameActions)
			for _, action := range renameActions {
				s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("重命名失败: %v", err)})
			}
			s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.rename_failed").
				Narrative("为%s《%s》执行云端重命名失败（涉及 %d 项）", mediaKind, firstNonEmptyOrg(mediaTitle, group.Resource), len(renameActions)).
				Duration(time.Since(renameStart)).
				Group("媒体", hexlog.F("类型", mediaKind), hexlog.F("标题", mediaTitle), hexlog.F("涉及数量", fmt.Sprintf("%d 项", len(renameActions)))).
				Error(err))
			return strmEntries, nil
		}
		renameElapsed := time.Since(renameStart)
		// Update pathCache from deepest paths to shallowest (children before parent dirs)
		// so renaming a parent directory never evicts child entries before they are updated.
		sort.SliceStable(renameActions, func(i, j int) bool {
			di := strings.Count(strings.Trim(vfs.CleanPath(renameActions[i].Path), "/"), "/")
			dj := strings.Count(strings.Trim(vfs.CleanPath(renameActions[j].Path), "/"), "/")
			if di != dj {
				return di > dj
			}
			return len(renameActions[i].Path) > len(renameActions[j].Path)
		})
		for _, action := range renameActions {
			currentPath := applyRenamedPath(action.Path, renamedPaths)
			file := pathCache.getFile(currentPath)
			if file == nil || file.ID == "" {
				found, err := pathCache.resolveFile(ctx, currentPath)
				if err != nil {
					stats.failed++
					s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("重命名后更新缓存失败: %v", err)})
					s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.cache_refresh_failed").
						Narrative("重命名后未能刷新「%s」的云端目录缓存", hexlog.PathLeaf(currentPath)).
						Group("文件", hexlog.Mono("原路径", currentPath), hexlog.F("新名称", action.NewName)).
						Error(err))
					continue
				}
				file = found
			}
			newPath := sourcePath(strings.TrimRight(filepath.Dir(currentPath), "/"), action.NewName)
			if filepath.Dir(currentPath) == "." || filepath.Dir(currentPath) == "/" {
				newPath = action.NewName
			}
			oldName := hexlog.PathLeaf(currentPath)
			file.Name = action.NewName
			if isPathBasedFileID(file.ID) {
				file.ID = vfs.CleanPath(newPath)
				if isPathBasedFileID(file.PickCode) {
					file.PickCode = file.ID
				}
			}
			pathCache.moveCachedPath(currentPath, newPath, file)
			renamedPaths[action.Path] = newPath
			if action.MoveRoot {
				renamedPaths[currentPath] = newPath
			}
			stats.renamed++
			s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "renamed", "current_path": newPath, "message": ""})

			ev := hexlog.New("info", "organizer", "organizer.rename").
				Narrative("已将%s《%s》的「%s」重命名为「%s」", mediaKind, firstNonEmptyOrg(mediaTitle, oldName), oldName, action.NewName).
				FlowLabeled("重命名", currentPath, newPath).
				Duration(renameElapsed).
				Group("媒体", hexlog.F("类型", mediaKind), hexlog.F("标题", mediaTitle)).
				Group("凭据",
					hexlog.Mono("FileID", file.ID),
					hexlog.Mono("PickCode", file.PickCode),
					hexlog.F("体积", hexlog.FormatBytes(file.Size)),
				)
			if file.Size > 0 {
				ev.Metric("大小", hexlog.FormatBytes(file.Size))
			}
			s.emitEvent(ctx, ev)
		}
	}

	movesByDest := make(map[string][]organizerAction)
	destOrder := make([]string, 0)
	for _, action := range group.Actions {
		if action.Kind != "move" {
			if action.Kind != "rename" {
				stats.failed++
				s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.unknown_action").
					Narrative("已忽略未知整理动作「%s」（文件：%s）", action.Kind, firstNonEmptyOrg(action.Label, hexlog.PathLeaf(action.Path))).
					Group("诊断", hexlog.F("动作类型", action.Kind), hexlog.Mono("文件", firstNonEmptyOrg(action.Label, action.Path))))
			}
			continue
		}
		key := action.DestID
		if key == "" {
			key = action.DestPath
		}
		if _, ok := movesByDest[key]; !ok {
			destOrder = append(destOrder, key)
		}
		movesByDest[key] = append(movesByDest[key], action)
	}
	for _, key := range destOrder {
		actions := movesByDest[key]
		if len(actions) == 0 {
			continue
		}
		destID := actions[0].DestID
		if destID == "" {
			dest, err := pathCache.ensureDir(ctx, actions[0].DestPath)
			if err != nil {
				stats.failed += len(actions)
				for _, action := range actions {
					s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("准备目标目录失败: %v", err)})
				}
				s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.prepare_dest_failed").
					Narrative("准备%s《%s》的目标目录失败，涉及 %d 项待移动文件", mediaKind, firstNonEmptyOrg(mediaTitle, hexlog.PathLeaf(actions[0].DestPath)), len(actions)).
					Group("路径", hexlog.Mono("目标目录", actions[0].DestPath)).
					Group("媒体", hexlog.F("类型", mediaKind), hexlog.F("标题", mediaTitle)).
					Error(err))
				continue
			}
			destID = dest.ID
		}
		fileIDs := make([]string, 0, len(actions))
		resolved := make([]struct {
			path   string
			action organizerAction
			file   *vfs.File
		}, 0, len(actions))
		mergedTVRoot := false
		if len(actions) == 1 && actions[0].MoveRoot && (strings.HasPrefix(group.Resource, "tv:") || strings.HasPrefix(group.Resource, "movie:")) {
			currentPath := applyRenamedPath(actions[0].Path, renamedPaths)
			mergeDest, children, merge, err := pathCache.prepareTVRootMerge(ctx, currentPath, actions[0].DestPath)
			if err != nil {
				stats.failed++
				s.updateOrganizerRecord(actions[0].RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("检查已有目录失败: %v", err)})
				s.markEpisodePlanStatus(actions[0].EpisodePlanID, database.EpisodePlanStatusFailed, "", err.Error())
				s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.merge_check_failed").
					Narrative("检查%s《%s》是否已有同名目录时出错", mediaKind, firstNonEmptyOrg(mediaTitle, hexlog.PathLeaf(currentPath))).
					Flow(currentPath, actions[0].DestPath).
					Error(err))
				continue
			}
			if merge {
				// For movie root merges, check target conflict against the actual primary video file
				// instead of comparing a directory node against the target video file.
				if strings.HasPrefix(group.Resource, "movie:") && actions[0].TargetPath != "" {
					existing, existErr := pathCache.existingFile(ctx, actions[0].TargetPath)
					if existErr != nil {
						stats.failed++
						s.updateOrganizerRecord(actions[0].RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("检查目标电影文件失败: %v", existErr)})
						s.markEpisodePlanStatus(actions[0].EpisodePlanID, database.EpisodePlanStatusFailed, "", existErr.Error())
						continue
					}
					var primarySrc *vfs.File
					targetBase := filepath.Base(actions[0].TargetPath)
					for i := range children {
						if !children[i].IsDir() && strings.EqualFold(children[i].Name, targetBase) {
							primarySrc = &children[i]
							break
						}
					}
					if primarySrc != nil {
						s.updateOrganizerRecordIdentity(actions[0].RecordID, primarySrc)
					}
					if existing != nil && existing.ID != "" {
						sameID := primarySrc != nil && existing.ID == primarySrc.ID
						sameContent := primarySrc != nil && existing.Sha1 != "" && primarySrc.Sha1 != "" && strings.EqualFold(existing.Sha1, primarySrc.Sha1)
						if sameID || sameContent {
							if primarySrc != nil && !sameID {
								_ = drv.Delete(ctx, primarySrc.ID)
							}
							stats.skipped++
							s.updateOrganizerRecord(actions[0].RecordID, map[string]any{"status": "skipped", "current_path": actions[0].TargetPath, "message": "目标电影已存在"})
							s.markEpisodePlanStatus(actions[0].EpisodePlanID, database.EpisodePlanStatusCompleted, actions[0].TargetPath, "目标已存在")
							continue
						}
						if actions[0].OverwriteExisting {
							if derr := drv.Delete(ctx, existing.ID); derr != nil {
								stats.failed++
								s.updateOrganizerRecord(actions[0].RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("洗版覆盖删除旧文件失败: %v", derr)})
								s.markEpisodePlanStatus(actions[0].EpisodePlanID, database.EpisodePlanStatusFailed, "", derr.Error())
								continue
							}
							pathCache.deletePath(actions[0].TargetPath)
							s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.overwrite_existing").
								Narrative("洗版升级已移除目标位置旧版电影「%s」，准备迁入新版本", hexlog.PathLeaf(actions[0].TargetPath)).
								FlowLabeled("洗版覆盖", currentPath, actions[0].TargetPath).
								Group("旧文件", hexlog.Mono("FileID", existing.ID), hexlog.F("体积", hexlog.FormatBytes(existing.Size))))
						} else {
							stats.failed++
							s.updateOrganizerRecord(actions[0].RecordID, map[string]any{"status": "failed", "message": "目标路径已存在不同文件，已保留源文件避免误删"})
							s.markEpisodePlanStatus(actions[0].EpisodePlanID, database.EpisodePlanStatusFailed, "", "目标路径已存在不同文件")
							continue
						}
					}
				}
				mergedTVRoot = true
				destID = mergeDest.ID
				for _, child := range children {
					fileIDs = append(fileIDs, child.ID)
				}
				resolved = append(resolved, struct {
					path   string
					action organizerAction
					file   *vfs.File
				}{path: currentPath, action: actions[0], file: nil})
				mergedTarget := sourcePath(actions[0].DestPath, filepath.Base(currentPath))
				s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.merge_dir").
					Narrative("目标库已存在%s《%s》的目录，将直接把 %d 个子项合并迁入", mediaKind, firstNonEmptyOrg(mediaTitle, filepath.Base(currentPath)), len(children)).
					FlowLabeled("目录合并", currentPath, mergedTarget).
					Metric("合并项", fmt.Sprintf("%d 项", len(children))).
					Group("媒体", hexlog.F("类型", mediaKind), hexlog.F("标题", mediaTitle)))
			}
		}
		type dupDeleteItem struct {
			path   string
			action organizerAction
			file   *vfs.File
		}
		var dupDeletes []dupDeleteItem
		for _, action := range actions {
			if mergedTVRoot {
				break
			}
			currentPath := applyRenamedPath(action.Path, renamedPaths)
			file := pathCache.getFile(currentPath)
			if file == nil || file.ID == "" {
				found, err := pathCache.resolveFile(ctx, currentPath)
				if err != nil {
					stats.failed++
					s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("定位失败: %v", err)})
					s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.locate_failed").
						Narrative("移动前未能在云端定位「%s」", hexlog.PathLeaf(currentPath)).
						Flow(currentPath, actions[0].DestPath).
						Group("媒体", hexlog.F("类型", mediaKind), hexlog.F("标题", mediaTitle)).
						Error(err))
					continue
				}
				file = found
			}
			compareFile := file
			if file.IsDir() && action.MovieVideoPath != "" {
				videoPath := applyRenamedPath(action.MovieVideoPath, renamedPaths)
				if vf := pathCache.getFile(videoPath); vf != nil && !vf.IsDir() {
					compareFile = vf
				} else if vf, vErr := pathCache.resolveFile(ctx, videoPath); vErr == nil && vf != nil && !vf.IsDir() {
					compareFile = vf
				}
			}
			s.updateOrganizerRecordIdentity(action.RecordID, compareFile)
			if action.TargetPath != "" {
				existing, err := pathCache.existingFile(ctx, action.TargetPath)
				if err != nil {
					stats.failed++
					s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("检查目标文件失败: %v", err)})
					s.markEpisodePlanStatus(action.EpisodePlanID, database.EpisodePlanStatusFailed, "", err.Error())
					s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.target_check_failed").
						Narrative("检查目标路径是否已有同名文件失败：「%s」", hexlog.PathLeaf(action.TargetPath)).
						Flow(currentPath, action.TargetPath).
						Error(err))
					continue
				}
				if existing != nil && existing.ID != "" {
					if existing.ID != compareFile.ID {
						sameContent := existing.Sha1 != "" && compareFile.Sha1 != "" && strings.EqualFold(existing.Sha1, compareFile.Sha1)
						if !sameContent {
							if action.OverwriteExisting {
								if derr := drv.Delete(ctx, existing.ID); derr != nil {
									stats.failed++
									s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("洗版覆盖删除旧文件失败: %v", derr)})
									s.markEpisodePlanStatus(action.EpisodePlanID, database.EpisodePlanStatusFailed, "", derr.Error())
									s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.overwrite_delete_failed").
										Narrative("洗版升级删除目标位置旧文件「%s」失败，已保留源文件", hexlog.PathLeaf(action.TargetPath)).
										Flow(currentPath, action.TargetPath).
										Error(derr))
									continue
								}
								pathCache.deletePath(action.TargetPath)
								s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.overwrite_existing").
									Narrative("洗版升级已移除目标位置旧版文件「%s」，准备移入新版本", hexlog.PathLeaf(action.TargetPath)).
									FlowLabeled("洗版覆盖", currentPath, action.TargetPath).
									Group("媒体", hexlog.F("类型", mediaKind), hexlog.F("标题", mediaTitle)).
									Group("旧文件", hexlog.Mono("FileID", existing.ID), hexlog.F("体积", hexlog.FormatBytes(existing.Size))))
							} else {
								stats.failed++
								s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "failed", "message": "目标路径已存在不同文件，已保留源文件避免误删"})
								s.markEpisodePlanStatus(action.EpisodePlanID, database.EpisodePlanStatusFailed, "", "目标路径已存在不同文件")
								s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.conflict").
									Narrative("目标路径已存在内容不同的同名文件「%s」，为防误删已保留源文件", hexlog.PathLeaf(action.TargetPath)).
									FlowLabeled("冲突路径", currentPath, action.TargetPath).
									Group("媒体", hexlog.F("类型", mediaKind), hexlog.F("标题", mediaTitle)).
									Group("对比",
										hexlog.Mono("源 FileID", compareFile.ID),
										hexlog.F("源体积", hexlog.FormatBytes(compareFile.Size)),
										hexlog.Mono("源 SHA1", compareFile.Sha1),
										hexlog.Mono("目标 FileID", existing.ID),
										hexlog.F("目标体积", hexlog.FormatBytes(existing.Size)),
										hexlog.Mono("目标 SHA1", existing.Sha1),
									))
								continue
							}
						} else {
							dupDeletes = append(dupDeletes, dupDeleteItem{path: currentPath, action: action, file: file})
							continue
						}
					} else {
						stats.skipped++
						s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "skipped", "current_path": action.TargetPath, "message": "目标剧集已存在"})
						s.markEpisodePlanStatus(action.EpisodePlanID, database.EpisodePlanStatusCompleted, action.TargetPath, "目标已存在")
						s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.skip_duplicate").
							Narrative("目标位置已存在同一文件「%s」，已跳过重复整理", hexlog.PathLeaf(action.TargetPath)).
							Flow(currentPath, action.TargetPath).
							Group("凭据", hexlog.Mono("FileID", compareFile.ID), hexlog.F("体积", hexlog.FormatBytes(compareFile.Size))))
						continue
					}
				}
			}
			fileIDs = append(fileIDs, file.ID)
			resolved = append(resolved, struct {
				path   string
				action organizerAction
				file   *vfs.File
			}{path: currentPath, action: action, file: file})
		}
		if len(dupDeletes) > 0 {
			dupIDs := make([]string, 0, len(dupDeletes))
			for _, item := range dupDeletes {
				dupIDs = append(dupIDs, item.file.ID)
			}
			if err := drv.Delete(ctx, dupIDs...); err == nil {
				for _, item := range dupDeletes {
					pathCache.deletePath(item.path)
					stats.skipped++
					s.updateOrganizerRecord(item.action.RecordID, map[string]any{"status": "skipped", "current_path": item.action.TargetPath, "message": "目标剧集已存在"})
					s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.dedupe_cleaned").
						Narrative("目标位置已有 SHA1 一致的「%s」，已清理重复源文件", hexlog.PathLeaf(item.action.TargetPath)).
						FlowLabeled("去重清理", item.path, item.action.TargetPath).
						Group("凭据",
							hexlog.Mono("已删 FileID", item.file.ID),
							hexlog.F("体积", hexlog.FormatBytes(item.file.Size)),
							hexlog.Mono("SHA1", item.file.Sha1),
						))
				}
			} else {
				// 批量删除失败时降级逐条删除，确保单条错误状态准确记录。
				for _, item := range dupDeletes {
					if derr := drv.Delete(ctx, item.file.ID); derr != nil {
						stats.failed++
						s.updateOrganizerRecord(item.action.RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("删除重复来源文件失败: %v", derr)})
						s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.dedupe_delete_failed").
							Narrative("清理重复源文件「%s」失败", hexlog.PathLeaf(item.path)).
							Flow(item.path, item.action.TargetPath).
							Group("凭据", hexlog.Mono("FileID", item.file.ID)).
							Error(derr))
						continue
					}
					pathCache.deletePath(item.path)
					stats.skipped++
					s.updateOrganizerRecord(item.action.RecordID, map[string]any{"status": "skipped", "current_path": item.action.TargetPath, "message": "目标剧集已存在"})
					s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.dedupe_cleaned").
						Narrative("目标位置已有相同文件「%s」，已逐条清理重复源文件", hexlog.PathLeaf(item.action.TargetPath)).
						FlowLabeled("去重清理", item.path, item.action.TargetPath).
						Group("凭据", hexlog.Mono("已删 FileID", item.file.ID), hexlog.F("体积", hexlog.FormatBytes(item.file.Size))))
				}
			}
		}
		if len(fileIDs) == 0 {
			continue
		}
		moveStart := time.Now()
		if err := drv.Move(ctx, destID, fileIDs...); err != nil {
			stats.failed += len(fileIDs)
			for _, action := range actions {
				s.updateOrganizerRecord(action.RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("移动失败: %v", err)})
				s.markEpisodePlanStatus(action.EpisodePlanID, database.EpisodePlanStatusFailed, "", fmt.Sprintf("移动失败: %v", err))
				for _, sub := range action.MoveRecords {
					s.updateOrganizerRecord(sub.RecordID, map[string]any{"status": "failed", "message": fmt.Sprintf("移动失败: %v", err)})
				}
			}
			var failedFiles []hexlog.FileDetail
			for _, item := range resolved {
				fd := hexlog.FileDetail{
					Name:   hexlog.PathLeaf(item.path),
					From:   item.path,
					To:     actions[0].DestPath,
					Status: "failed",
				}
				if item.file != nil {
					fd.SizeBytes = item.file.Size
					fd.FileID = item.file.ID
					fd.PickCode = item.file.PickCode
				}
				failedFiles = append(failedFiles, fd)
			}
			s.emitEvent(ctx, hexlog.New("error", "organizer", "organizer.move_failed").
				Narrative("将%s《%s》的 %d 个文件移入 %s 失败", mediaKind, firstNonEmptyOrg(mediaTitle, group.Resource), len(fileIDs), hexlog.PathLeaf(actions[0].DestPath)).
				Flow(firstResolvedPath(resolved), actions[0].DestPath).
				Duration(time.Since(moveStart)).
				Group("媒体", hexlog.F("类型", mediaKind), hexlog.F("标题", mediaTitle)).
				Group("凭据", hexlog.Mono("目标目录 ID", destID)).
				Files(failedFiles...).
				Error(err))
			continue
		}
		moveElapsed := time.Since(moveStart)
		stats.moved += len(fileIDs)

		var totalSize int64
		fileDetails := make([]hexlog.FileDetail, 0, len(resolved))
		for _, item := range resolved {
			finalPath := actions[0].DestPath
			if item.action.NewName != "" {
				finalPath = sourcePath(actions[0].DestPath, item.action.NewName)
			} else if item.action.TargetPath != "" {
				finalPath = item.action.TargetPath
			}
			fd := hexlog.FileDetail{
				Name:   firstNonEmptyOrg(item.action.NewName, hexlog.PathLeaf(item.path)),
				From:   item.path,
				To:     finalPath,
				Status: "ok",
			}
			if item.file != nil {
				fd.SizeBytes = item.file.Size
				fd.FileID = item.file.ID
				fd.PickCode = item.file.PickCode
				fd.Sha1 = item.file.Sha1
				totalSize += item.file.Size
			}
			fileDetails = append(fileDetails, fd)
		}
		destPath := actions[0].DestPath
		destLeaf := hexlog.PathLeaf(destPath)
		displayTitle := firstNonEmptyOrg(mediaTitle, destLeaf)
		sizeLabel := hexlog.FormatBytes(totalSize)
		durLabel := hexlog.FormatDuration(moveElapsed)

		var narrative string
		if len(fileDetails) == 1 && !mergedTVRoot {
			single := fileDetails[0]
			sizePart := ""
			if single.Size != "" {
				sizePart = fmt.Sprintf("（%s）", single.Size)
			} else if sizeLabel != "" {
				sizePart = fmt.Sprintf("（%s）", sizeLabel)
			}
			narrative = fmt.Sprintf("已将%s《%s》的「%s」%s移入 %s，耗时 %s",
				mediaKind, displayTitle, single.Name, sizePart, destLeaf, durLabel)
		} else {
			sizePart := ""
			if sizeLabel != "" {
				sizePart = fmt.Sprintf("（共 %s）", sizeLabel)
			}
			narrative = fmt.Sprintf("已将%s《%s》的 %d 个文件%s归档至 %s，耗时 %s",
				mediaKind, displayTitle, len(fileIDs), sizePart, destLeaf, durLabel)
		}

		fromFlow := firstResolvedPath(resolved)
		if len(resolved) > 1 {
			fromFlow = filepath.Dir(fromFlow)
		}
		moveEv := hexlog.New("info", "organizer", "organizer.move").
			Narrative("%s", narrative).
			FlowLabeled("归档路径", fromFlow, destPath).
			Duration(moveElapsed).
			Metric("文件", fmt.Sprintf("%d 个", len(fileIDs))).
			Group("媒体",
				hexlog.F("类型", mediaKind),
				hexlog.F("标题", displayTitle),
			).
			Files(fileDetails...)
		if sizeLabel != "" {
			moveEv.Metric("大小", sizeLabel)
		}
		var credFacts []hexlog.Fact
		if len(fileDetails) == 1 {
			credFacts = append(credFacts,
				hexlog.Mono("FileID", fileDetails[0].FileID),
				hexlog.Mono("PickCode", fileDetails[0].PickCode),
				hexlog.Mono("SHA1", fileDetails[0].Sha1),
			)
		}
		credFacts = append(credFacts, hexlog.Mono("目标目录 ID", destID))
		moveEv.Group("凭据", credFacts...)
		s.emitEvent(ctx, moveEv)
		for _, item := range resolved {
			pathCache.deletePath(item.path)
			values := map[string]any{"status": "success", "message": ""}
			if item.action.NewName != "" {
				values["current_path"] = sourcePath(actions[0].DestPath, item.action.NewName)
			} else if item.action.TargetPath != "" {
				values["current_path"] = item.action.TargetPath
			}
			if currentPath, ok := values["current_path"].(string); ok && currentPath != "" {
				strmEntries = append(strmEntries, movedStrmEntry(currentPath, item.file))
				s.markEpisodePlanStatus(item.action.EpisodePlanID, database.EpisodePlanStatusCompleted, currentPath, "")
			}
			s.updateOrganizerRecord(item.action.RecordID, values)
		}
		// 更新目录级移动下的子记录（例如剧集目录批量移动后，更新每集的记录状态和路径）
		for _, action := range actions {
			if len(action.MoveRecords) > 0 {
				for _, sub := range action.MoveRecords {
					subValues := map[string]any{"status": "success", "message": ""}
					if currentPath := movedSubRecordCurrentPath(actions[0].DestPath, sub); currentPath != "" {
						subValues["current_path"] = currentPath
					}
					if cp, ok := subValues["current_path"].(string); ok && cp != "" {
						strmEntries = append(strmEntries, movedStrmEntry(cp, nil))
					}
					s.updateOrganizerRecord(sub.RecordID, subValues)
				}
			}
		}
		if err := sleepWithContext(ctx, moveSleep); err != nil {
			return strmEntries, err
		}
	}
	return strmEntries, nil
}

func firstResolvedPath(items []struct {
	path   string
	action organizerAction
	file   *vfs.File
}) string {
	for _, item := range items {
		if strings.TrimSpace(item.path) != "" {
			return item.path
		}
	}
	return ""
}

func uniqueCleanPaths(paths []string) []string {
	seen := make(map[string]bool)
	result := make([]string, 0, len(paths))
	for _, p := range paths {
		p = cleanRemotePath(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		result = append(result, p)
	}
	return result
}

func movedStrmEntry(path string, file *vfs.File) strm.MediaEntry {
	entry := strm.MediaEntry{Path: path}
	if file != nil && !file.IsDir() {
		entry.PickCode = file.PickCode
	}
	return entry
}

func uniqueCleanStrmEntries(entries []strm.MediaEntry) []strm.MediaEntry {
	seen := make(map[string]int)
	result := make([]strm.MediaEntry, 0, len(entries))
	for _, entry := range entries {
		entry.Path = cleanRemotePath(entry.Path)
		if entry.Path == "" {
			continue
		}
		if index, ok := seen[entry.Path]; ok {
			if result[index].PickCode == "" && entry.PickCode != "" {
				result[index].PickCode = entry.PickCode
			}
			continue
		}
		seen[entry.Path] = len(result)
		result = append(result, entry)
	}
	return result
}

func strmPathsFromEntries(entries []strm.MediaEntry) []string {
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Path != "" {
			paths = append(paths, entry.Path)
		}
	}
	return uniqueCleanPaths(paths)
}

func cleanRemotePath(path string) string {
	clean := strings.Trim(filepath.Clean(path), "/")
	if clean == "." {
		return ""
	}
	return clean
}

func remoteDir(path string) string {
	clean := cleanRemotePath(path)
	if clean == "" {
		return ""
	}
	dir := filepath.Dir(clean)
	if dir == "." || dir == "/" {
		return ""
	}
	return strings.Trim(dir, "/")
}

func joinRemotePath(root, name string) string {
	root = cleanRemotePath(root)
	name = strings.Trim(name, "/")
	if root == "" {
		return name
	}
	if name == "" {
		return root
	}
	return root + "/" + name
}

func applyRenamedPath(path string, renamed map[string]string) string {
	if next, ok := renamed[path]; ok {
		return next
	}
	bestOld := ""
	bestNew := ""
	for oldPath, newPath := range renamed {
		prefix := strings.TrimRight(oldPath, "/") + "/"
		if strings.HasPrefix(path, prefix) && len(oldPath) > len(bestOld) {
			bestOld = oldPath
			bestNew = newPath
		}
	}
	if bestOld == "" {
		return path
	}
	return strings.TrimRight(bestNew, "/") + strings.TrimPrefix(path, strings.TrimRight(bestOld, "/"))
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func ensureDir(ctx context.Context, drv *dualdriver.DualDriver, path string) (*vfs.File, error) {
	clean := strings.Trim(filepath.Clean(path), "/")
	if clean == "" || clean == "." {
		return &vfs.File{ID: "0", IsDirFlag: 1, Name: "/"}, nil
	}
	parts := strings.Split(clean, "/")
	parentID := "0"
	currentPath := ""
	var current *vfs.File
	for _, part := range parts {
		currentPath = sourcePath(currentPath, part)
		existing, err := drv.GetFileByPath(ctx, currentPath)
		if err == nil {
			if !existing.IsDir() {
				return nil, fmt.Errorf("路径已存在但不是目录: %s", currentPath)
			}
			parentID = existing.ID
			current = existing
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		created, err := drv.MakeDir(ctx, parentID, part)
		if err != nil {
			return nil, err
		}
		parentID = created.ID
		current = created
	}
	return current, nil
}
