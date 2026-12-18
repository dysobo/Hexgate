package organizer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

const failedRecordFileName = "organizer_failed_records.txt"

func (s *Service) createOrganizerRecord(taskIndex int, task gcfg.OrganizerTask, mediaType, originalName, originalPath string, parsed ParsedName, match *TMDBMatch, targetName, targetPath, status, message string) uint {
	return s.createPipelineOrganizerRecord(taskIndex, task, mediaType, originalName, originalPath, parsed, match, targetName, targetPath, status, message, 0)
}

func (s *Service) createPipelineOrganizerRecord(taskIndex int, task gcfg.OrganizerTask, mediaType, originalName, originalPath string, parsed ParsedName, match *TMDBMatch, targetName, targetPath, status, message string, pipelineJobID uint) uint {
	if status == "failed" {
		s.recordOrganizerFailure("failed", originalName, originalPath, message)
	}
	if s.store == nil {
		return 0
	}
	cleanPath := cleanRemotePath
	if task.TaskType == "local" {
		cleanPath = localRecordPath
	}
	record := &database.OrganizerRecord{
		TaskIndex:    taskIndex,
		TaskName:     task.Name,
		MediaType:    mediaType,
		Status:       status,
		OriginalName: originalName,
		OriginalPath: cleanPath(originalPath),
		CurrentPath:  cleanPath(originalPath),
		TargetName:   targetName,
		TargetPath:   cleanPath(targetPath),
		Season:       parsed.Season,
		Episode:      parsed.Episode,
		Quality:      parsed.Quality,
		Source:       parsed.Source,
		VideoCodec:   parsed.VideoCodec,
		Message:      message,
	}
	record.PipelineJobID = pipelineJobID
	if match != nil {
		record.TMDBID = match.ID
		record.TMDBTitle = match.Title
		record.TMDBYear = match.Year
		record.IdentityConfidence = match.Confidence
		if review := EvaluateMatchSanity(match, mediaType, record.FileSize); review != "" {
			record.ReviewReason = review
		}
	}
	if err := s.store.CreateOrganizerRecord(record); err != nil {
		s.emitEvent(context.Background(), hexlog.New("warn", "organizer", "organizer.record_create_failed").
			Narrative("写入「%s」的整理历史记录失败", originalName).
			Group("文件", hexlog.Mono("原路径", originalPath)).
			Error(err))
		return 0
	}
	return record.ID
}

func (s *Service) updateOrganizerRecord(id uint, values map[string]any) {
	if s.store == nil || id == 0 {
		return
	}
	if status, ok := values["status"].(string); ok && status == "failed" {
		if record, err := s.store.GetOrganizerRecord(id); err == nil {
			message, _ := values["message"].(string)
			s.recordOrganizerFailure("failed", record.OriginalName, record.OriginalPath, message)
		}
	}
	if err := s.store.UpdateOrganizerRecord(id, values); err != nil {
		s.emitEvent(context.Background(), hexlog.New("warn", "organizer", "organizer.record_update_failed").
			Narrative("更新整理记录 #%d 失败", id).
			Group("记录", hexlog.Mono("记录 ID", fmt.Sprintf("#%d", id))).
			Error(err))
	}
}

func (s *Service) updateOrganizerRecordIdentity(id uint, file *vfs.File) {
	values := organizerRecordIdentityValues(file)
	if len(values) == 0 {
		return
	}
	if file != nil && file.Size > 0 && s != nil && s.store != nil && id > 0 {
		if rec, err := s.store.GetOrganizerRecord(id); err == nil && rec != nil && rec.TMDBID > 0 && strings.TrimSpace(rec.ReviewReason) == "" {
			match := &TMDBMatch{
				ID:         rec.TMDBID,
				Type:       rec.MediaType,
				Title:      rec.TMDBTitle,
				Year:       rec.TMDBYear,
				Confidence: rec.IdentityConfidence,
			}
			if review := EvaluateMatchSanity(match, rec.MediaType, file.Size); review != "" {
				values["review_reason"] = review
			}
		}
	}
	s.updateOrganizerRecord(id, values)
}

func organizerRecordIdentityValues(file *vfs.File) map[string]any {
	if file == nil || file.ID == "" || file.IsDir() {
		return nil
	}
	values := map[string]any{"remote_file_id": file.ID}
	if file.PickCode != "" {
		values["pick_code"] = file.PickCode
	}
	if file.Sha1 != "" {
		values["sha1"] = file.Sha1
	}
	if file.Size > 0 {
		values["file_size"] = file.Size
	}
	return values
}

func (s *Service) FailedRecordPath() string {
	baseDir := filepath.Dir(s.configPath)
	if baseDir == "." || baseDir == "" {
		baseDir = "data"
	}
	return filepath.Join(baseDir, failedRecordFileName)
}

func (s *Service) recordOrganizerFailure(kind, originalName, originalPath, message string) {
	originalName = strings.TrimSpace(originalName)
	if originalName == "" {
		originalName = filepath.Base(strings.TrimSpace(originalPath))
	}
	if originalName == "." || originalName == string(filepath.Separator) {
		originalName = strings.TrimSpace(originalPath)
	}
	if originalName == "" {
		return
	}
	path := s.FailedRecordPath()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		s.emitEvent(context.Background(), hexlog.New("warn", "organizer", "organizer.fail_log_io_failed").
			Narrative("创建整理失败记录目录失败").
			Group("路径", hexlog.Mono("目录", filepath.Dir(path))).
			Error(err))
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		s.emitEvent(context.Background(), hexlog.New("warn", "organizer", "organizer.fail_log_io_failed").
			Narrative("打开整理失败记录文件失败").
			Group("路径", hexlog.Mono("文件", path)).
			Error(err))
		return
	}
	defer file.Close()
	line := strings.Join([]string{
		time.Now().Format(time.RFC3339),
		sanitizeFailedRecordField(kind),
		sanitizeFailedRecordField(originalName),
		sanitizeFailedRecordField(originalPath),
		sanitizeFailedRecordField(message),
	}, "\t") + "\n"
	if _, err := file.WriteString(line); err != nil {
		s.emitEvent(context.Background(), hexlog.New("warn", "organizer", "organizer.fail_log_io_failed").
			Narrative("写入整理失败记录文件失败").
			Group("路径", hexlog.Mono("文件", path)).
			Error(err))
	}
}

func sanitizeFailedRecordField(value string) string {
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	return strings.ReplaceAll(value, "\t", " ")
}
