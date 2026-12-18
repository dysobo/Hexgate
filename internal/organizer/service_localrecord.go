package organizer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

func (s *Service) ReorganizeRecord(ctx context.Context, id uint, req ManualReorganizeRequest) (*database.OrganizerRecord, error) {
	if s.store == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil, fmt.Errorf("当前已有识别整理任务正在运行，请稍后再执行手动重整理")
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()
	record, err := s.store.GetOrganizerRecord(id)
	if err != nil {
		return nil, err
	}
	cfg, err := gcfg.Load(s.configPath)
	if err != nil {
		return nil, err
	}
	if record.TaskIndex < 0 || record.TaskIndex >= len(cfg.Organizer.Tasks) {
		return nil, fmt.Errorf("整理任务不存在: %d", record.TaskIndex)
	}
	task := cfg.Organizer.Tasks[record.TaskIndex]
	if req.MediaType != "movie" && req.MediaType != "tv" {
		return nil, fmt.Errorf("类型必须是 movie 或 tv")
	}
	if req.MediaType == "tv" && req.Episode <= 0 {
		return nil, fmt.Errorf("剧集必须填写集数")
	}
	tmdb := NewTMDBClient(cfg.Organizer.TMDBAPIKey, cfg.Organizer.Language, cfg.Organizer.Region)
	if err := tmdb.SetProxy(cfg.System.Proxy); err != nil {
		s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.proxy_invalid").
			Narrative("TMDB 代理配置无效，已跳过代理直接连接").
			Group("代理", hexlog.Mono("配置值", cfg.System.Proxy)).
			Error(err))
	}
	match, err := tmdb.GetByID(ctx, req.MediaType, req.TMDBID)
	if err != nil {
		return nil, err
	}
	if task.TaskType == "local" {
		return s.reorganizeLocalRecord(ctx, tmdb, record, task, cfg, match, req)
	}
	drv, err := s.buildDualDriverForTask(cfg, record.TaskIndex)
	if err != nil {
		return nil, err
	}
	pathCache := newOrganizerPathCache(drv)
	file, err := resolveRemoteOrganizerRecordFile(ctx, pathCache, drv, record)
	if err != nil {
		message := fmt.Sprintf("手动定位失败: %v", err)
		_ = s.store.UpdateOrganizerRecord(record.ID, map[string]any{"status": "failed", "message": message, "manual_override": true})
		s.recordOrganizerFailure("manual_failed", record.OriginalName, record.OriginalPath, message)
		return nil, err
	}
	s.updateOrganizerRecordIdentity(record.ID, file)
	parsed := ParseMediaName(file.Name)
	if req.MediaType == "tv" {
		parsed = resolveManualEpisode(parsed, file.Name, req)
	}
	ext := filepath.Ext(file.Name)
	var newName, destPath, finalPath string
	if req.MediaType == "movie" {
		newName = FormatMovieFileNameWithFields(match, parsed, ext, task.MovieNamingFields)
		categoryPath := categoryDestPath(task.MovieDestPath, match, cfg.Movie)
		destPath = sourcePath(categoryPath, movieBaseName(match))
		finalPath = sourcePath(destPath, newName)
	} else {
		newName = FormatEpisodeFileNameWithFields(match, parsed, ext, task.TVNamingFields)
		categoryPath := categoryDestPath(task.TVDestPath, match, cfg.TV)
		destPath = sourcePath(sourcePath(categoryPath, movieBaseName(match)), seasonDirName(parsed.Season))
		finalPath = sourcePath(destPath, newName)
	}
	dest, err := pathCache.ensureDir(ctx, destPath)
	if err != nil {
		message := fmt.Sprintf("手动准备目标目录失败: %v", err)
		_ = s.store.UpdateOrganizerRecord(record.ID, map[string]any{"status": "failed", "message": message, "manual_override": true})
		s.recordOrganizerFailure("manual_failed", record.OriginalName, record.OriginalPath, message)
		return nil, err
	}
	if file.Name != newName {
		if err := drv.Rename(ctx, file.ID, newName); err != nil {
			message := fmt.Sprintf("手动重命名失败: %v", err)
			_ = s.store.UpdateOrganizerRecord(record.ID, map[string]any{"status": "failed", "message": message, "manual_override": true})
			s.recordOrganizerFailure("manual_failed", record.OriginalName, record.OriginalPath, message)
			return nil, err
		}
		file.ID = renamedFileRef(file.ID, newName)
		if isPathBasedFileID(file.PickCode) {
			file.PickCode = file.ID
		}
		file.Name = newName
	}
	if err := drv.Move(ctx, dest.ID, file.ID); err != nil {
		message := fmt.Sprintf("手动移动失败: %v", err)
		_ = s.store.UpdateOrganizerRecord(record.ID, map[string]any{"status": "failed", "message": message, "manual_override": true})
		s.recordOrganizerFailure("manual_failed", record.OriginalName, record.OriginalPath, message)
		return nil, err
	}
	if isPathBasedFileID(file.ID) {
		movedRef := vfs.CleanPath(finalPath)
		file.ID = movedRef
		file.Path = movedRef
		if isPathBasedFileID(file.PickCode) {
			file.PickCode = movedRef
		}
	}
	values := map[string]any{
		"media_type":      req.MediaType,
		"status":          "success",
		"current_path":    finalPath,
		"target_name":     newName,
		"target_path":     finalPath,
		"tmdb_id":         match.ID,
		"tmdb_title":      match.Title,
		"tmdb_year":       match.Year,
		"season":          parsed.Season,
		"episode":         parsed.Episode,
		"message":         "手动重新整理完成",
		"manual_override": true,
	}
	for key, value := range organizerRecordIdentityValues(file) {
		values[key] = value
	}
	if err := s.store.UpdateOrganizerRecord(record.ID, values); err != nil {
		return nil, err
	}
	if file.PickCode != "" && s.store.PathPickCodes != nil {
		if oldPath := cleanRemotePath(firstNonEmptyOrg(record.CurrentPath, record.TargetPath)); oldPath != "" && oldPath != cleanRemotePath(finalPath) && s.store.DB != nil {
			_ = s.store.DB.Where("path IN ?", []string{oldPath, "/" + oldPath}).Delete(&database.PathPickCode{}).Error
		}
		if err := s.store.SetPathPickCode(finalPath, file.PickCode); err != nil {
			s.emitEvent(ctx, hexlog.New("warn", "organizer", "organizer.pickcode_cache_failed").
				Narrative("更新手动整理后文件的 PickCode 缓存失败").
				Group("文件", hexlog.Mono("路径", finalPath), hexlog.Mono("PickCode", file.PickCode)).
				Error(err))
		}
	}
	s.recordOrganizerFailure("manual_reorganize", record.OriginalName, record.OriginalPath, "手动重新整理")
	s.recordManualCorrection(record, parsed, match)
	return s.store.GetOrganizerRecord(record.ID)
}

func (s *Service) reorganizeLocalRecord(ctx context.Context, tmdb *TMDBClient, record *database.OrganizerRecord, task gcfg.OrganizerTask, cfg *gcfg.Config, match *TMDBMatch, req ManualReorganizeRequest) (*database.OrganizerRecord, error) {
	fileOp, err := localOpForMode(task.LocalMode)
	if err != nil {
		return nil, err
	}
	currentPath, err := resolveLocalRecordPath(record.CurrentPath, record.TargetPath, record.OriginalPath)
	if err != nil {
		message := fmt.Sprintf("手动定位失败: %v", err)
		_ = s.store.UpdateOrganizerRecord(record.ID, map[string]any{"status": "failed", "message": message, "manual_override": true})
		s.recordOrganizerFailure("manual_failed", record.OriginalName, record.OriginalPath, message)
		return nil, err
	}
	info, err := os.Stat(currentPath)
	if err != nil {
		message := fmt.Sprintf("手动定位失败: %v", err)
		_ = s.store.UpdateOrganizerRecord(record.ID, map[string]any{"status": "failed", "message": message, "manual_override": true})
		s.recordOrganizerFailure("manual_failed", record.OriginalName, record.OriginalPath, message)
		return nil, err
	}
	if info.IsDir() {
		err := fmt.Errorf("当前路径是目录: %s", currentPath)
		message := fmt.Sprintf("手动定位失败: %v", err)
		_ = s.store.UpdateOrganizerRecord(record.ID, map[string]any{"status": "failed", "message": message, "manual_override": true})
		s.recordOrganizerFailure("manual_failed", record.OriginalName, record.OriginalPath, message)
		return nil, err
	}

	name := info.Name()
	parsed := ParseMediaName(name)
	if req.MediaType == "tv" {
		parsed = resolveManualEpisode(parsed, name, req)
	}
	ext := filepath.Ext(name)
	var newName, destPath string
	if req.MediaType == "movie" {
		newName = FormatMovieFileNameWithFields(match, parsed, ext, task.MovieNamingFields)
		categoryPath := categoryDestPath(task.MovieDestPath, match, cfg.Movie)
		destPath = filepath.Join(categoryPath, movieBaseName(match), newName)
	} else {
		newName = FormatEpisodeFileNameWithFields(match, parsed, ext, task.TVNamingFields)
		categoryPath := categoryDestPath(task.TVDestPath, match, cfg.TV)
		destPath = filepath.Join(categoryPath, movieBaseName(match), seasonDirName(parsed.Season), newName)
	}
	if err := fileOp(currentPath, destPath); err != nil {
		message := fmt.Sprintf("手动%s失败: %v", localOpName(task.LocalMode), err)
		_ = s.store.UpdateOrganizerRecord(record.ID, map[string]any{"status": "failed", "message": message, "manual_override": true})
		s.recordOrganizerFailure("manual_failed", record.OriginalName, record.OriginalPath, message)
		return nil, err
	}
	values := map[string]any{
		"media_type":      req.MediaType,
		"status":          "success",
		"current_path":    localRecordPath(destPath),
		"target_name":     newName,
		"target_path":     localRecordPath(destPath),
		"tmdb_id":         match.ID,
		"tmdb_title":      match.Title,
		"tmdb_year":       match.Year,
		"season":          parsed.Season,
		"episode":         parsed.Episode,
		"message":         "手动重新整理完成",
		"manual_override": true,
	}
	if err := s.store.UpdateOrganizerRecord(record.ID, values); err != nil {
		return nil, err
	}
	s.recordOrganizerFailure("manual_reorganize", record.OriginalName, record.OriginalPath, "手动重新整理")
	s.recordManualCorrection(record, parsed, match)
	s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.manual_reorganize_local").
		Narrative("已手动将本地记录 #%d 重新整理至《%s》（%s）", record.ID, match.Title, hexlog.PathLeaf(destPath)).
		FlowLabeled("手动重整", currentPath, destPath).
		Group("媒体", hexlog.F("类型", hexlog.MediaTypeLabel(req.MediaType)), hexlog.F("标题", match.Title), hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID))).
		Group("记录", hexlog.Mono("记录 ID", fmt.Sprintf("#%d", record.ID)), hexlog.F("方式", localOpName(task.LocalMode))))
	s.scrapeLocalMetadata(ctx, tmdb, task, match, destPath, parsed)
	return s.store.GetOrganizerRecord(record.ID)
}

func resolveLocalRecordPath(values ...string) (string, error) {
	var last string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		for _, candidate := range localTargetPathCandidates(value) {
			if candidate == "" {
				continue
			}
			last = candidate
			if _, err := os.Stat(candidate); err == nil {
				return candidate, nil
			}
		}
	}
	if last == "" {
		return "", fmt.Errorf("empty path")
	}
	return "", fmt.Errorf("file not found: %s", last)
}

func firstNonEmptyPath(values ...string) string {
	for _, value := range values {
		value = cleanRemotePath(value)
		if value != "" {
			return value
		}
	}
	return ""
}
