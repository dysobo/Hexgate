package organizer

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
)

type downloadHistoryHint struct {
	TMDBID    int
	MediaType string
}

func normalizeForMatch(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, ".", " ")
	s = strings.ReplaceAll(s, "_", " ")
	return s
}

func (s *Service) lookupDownloadHistoryHint(fileName, mediaType string) *downloadHistoryHint {
	if s == nil || s.store == nil || s.store.DB == nil {
		return nil
	}
	wantType := normalizedMediaType(mediaType)
	normalizedFile := normalizeForMatch(fileName)
	baseFile := strings.TrimSpace(filepath.Base(fileName))
	normalizedBase := normalizeForMatch(baseFile)
	if len([]rune(normalizedFile)) < 4 && len([]rune(normalizedBase)) < 4 {
		return nil
	}

	// 1. Check recent locked MediaPipelineJobs & their ShareTransferSnapshots for an exact top-level or file match.
	if s.store.DB.Migrator().HasTable(&database.MediaPipelineJob{}) && s.store.DB.Migrator().HasTable(&database.ShareTransferSnapshot{}) {
		type pipelineSnapshotRow struct {
			TMDBID       int    `gorm:"column:tmdb_id"`
			MediaType    string `gorm:"column:media_type"`
			TopLevelJSON string `gorm:"column:top_level_json"`
			FilesJSON    string `gorm:"column:files_json"`
		}
		var rows []pipelineSnapshotRow
		tx := s.store.DB.Table("share_transfer_snapshots AS s").
			Select("j.tmdb_id, j.media_type, s.top_level_json, s.files_json").
			Joins("JOIN media_pipeline_jobs AS j ON j.id = s.pipeline_job_id").
			Where("j.tmdb_id > 0 AND j.media_type IN ?", []string{"movie", "tv"})
		if wantType != "" {
			tx = tx.Where("j.media_type = ?", wantType)
		}
		if err := tx.Order("s.created_at DESC, s.id DESC").Limit(200).Find(&rows).Error; err == nil {
			for _, row := range rows {
				if snapshotRowMatchesFile(row.TopLevelJSON, row.FilesJSON, baseFile, normalizedBase, normalizedFile) {
					return &downloadHistoryHint{TMDBID: row.TMDBID, MediaType: row.MediaType}
				}
			}
		}
	}

	// 2. Check recent subscription delivery attempts linked to a resource candidate title and TMDB media item.
	if s.store.DB.Migrator().HasTable(&database.SubscriptionAttempt{}) &&
		s.store.DB.Migrator().HasTable(&database.ResourceCandidate{}) &&
		s.store.DB.Migrator().HasTable(&database.Subscription{}) &&
		s.store.DB.Migrator().HasTable(&database.MediaItem{}) {
		type attemptHistoryRow struct {
			TMDBID         int    `gorm:"column:tmdb_id"`
			MediaType      string `gorm:"column:media_type"`
			CandidateTitle string `gorm:"column:candidate_title"`
		}
		var rows []attemptHistoryRow
		tx := s.store.DB.Table("subscription_attempts AS a").
			Select("m.tmdb_id AS tmdb_id, m.kind AS media_type, c.title AS candidate_title").
			Joins("JOIN subscriptions AS sub ON sub.id = a.subscription_id").
			Joins("JOIN media_items AS m ON m.id = sub.media_item_id").
			Joins("JOIN resource_candidates AS c ON c.id = a.candidate_id").
			Where("m.tmdb_id > 0 AND c.title != '' AND a.status != ?", database.AttemptStatusFailed)
		if wantType != "" {
			tx = tx.Where("m.kind = ?", wantType)
		}
		if err := tx.Order("a.created_at DESC, a.id DESC").Limit(200).Find(&rows).Error; err == nil {
			for _, row := range rows {
				if titleMatchesFileName(row.CandidateTitle, normalizedFile) {
					return &downloadHistoryHint{TMDBID: row.TMDBID, MediaType: row.MediaType}
				}
			}
		}
	}

	// 3. Legacy download_history table fallback when present.
	if s.store.DB.Migrator().HasTable("download_history") {
		type downloadHistoryRow struct {
			TMDBID       int    `gorm:"column:tmdb_id"`
			MediaType    string `gorm:"column:media_type"`
			TorrentTitle string `gorm:"column:torrent_title"`
		}
		var rows []downloadHistoryRow
		tx := s.store.DB.Table("download_history").
			Where("tmdb_id > 0 AND torrent_title != ''")
		if wantType != "" {
			tx = tx.Where("media_type = ?", wantType)
		}
		if err := tx.
			Order("created_at DESC").
			Limit(200).
			Find(&rows).Error; err == nil {
			for _, row := range rows {
				if titleMatchesFileName(row.TorrentTitle, normalizedFile) {
					return &downloadHistoryHint{TMDBID: row.TMDBID, MediaType: row.MediaType}
				}
			}
		}
	}
	return nil
}

func titleMatchesFileName(rawTitle, normalizedFile string) bool {
	if len([]rune(normalizedFile)) < 4 {
		return false
	}
	normalizedTitle := normalizeForMatch(rawTitle)
	if len([]rune(normalizedTitle)) < 4 {
		return false
	}
	return strings.Contains(normalizedFile, normalizedTitle) || (len([]rune(normalizedFile)) >= 8 && strings.Contains(normalizedTitle, normalizedFile))
}

func snapshotRowMatchesFile(topLevelJSON, filesJSON, baseFile, normalizedBase, normalizedFile string) bool {
	if topLevel, err := decodeStringList(topLevelJSON); err == nil {
		for _, top := range topLevel {
			trimmed := strings.Trim(top, "/")
			if trimmed == "" {
				continue
			}
			if strings.EqualFold(trimmed, baseFile) || normalizeForMatch(trimmed) == normalizedBase || normalizeForMatch(trimmed) == normalizedFile {
				return true
			}
		}
	}
	if strings.TrimSpace(filesJSON) != "" {
		var files []shareTransferOriginalFile
		if err := json.Unmarshal([]byte(filesJSON), &files); err == nil {
			for _, f := range files {
				name := strings.TrimSpace(f.Name)
				if name == "" {
					continue
				}
				if strings.EqualFold(name, baseFile) || normalizeForMatch(name) == normalizedBase {
					return true
				}
			}
		}
	}
	return false
}

// resolveMediaMatch 优先使用订阅传递的 TMDB ID hint 识别媒体，其次从 download_history 表按文件名匹配，最后回退到 TMDB 搜索
func (s *Service) resolveMediaMatch(ctx context.Context, tmdb *TMDBClient, mediaType, title string, year int, fileName string, hint *MediaHint, alternateTitles ...string) (*TMDBMatch, error) {
	mediaContext := hint.effectiveContext()
	if mediaContext.IsLocked() {
		if err := mediaContext.Validate(); err != nil {
			return nil, err
		}
		if normalizedMediaType(mediaType) != mediaContext.MediaType {
			return nil, newMediaContextError(MediaErrorTypeConflict, "整理分支 %s 与锁定媒体类型 %s 冲突", mediaType, mediaContext.MediaType)
		}
		match, err := tmdb.GetByID(ctx, mediaContext.MediaType, mediaContext.TMDBID)
		if err != nil {
			return nil, fmt.Errorf("按订阅 TMDB ID 获取媒体信息失败: %w", err)
		}
		if match.Type != mediaContext.MediaType {
			return nil, newMediaContextError(MediaErrorTMDBConflict, "TMDB 类型 %s 与锁定媒体类型 %s 冲突", match.Type, mediaContext.MediaType)
		}
		if strings.TrimSpace(mediaContext.CanonicalTitle) != "" {
			match.Title = strings.TrimSpace(mediaContext.CanonicalTitle)
		}
		if mediaContext.Year > 0 {
			match.Year = mediaContext.Year
		}
		match.Confidence = ConfidenceLocked
		return match, nil
	}
	if s.store != nil && s.store.DB != nil && s.store.OrganizerCorrections != nil {
		if corrs, corrErr := s.store.FindOrganizerCorrections(normalizedTMDBTitle(title), year, mediaType); corrErr == nil && len(corrs) > 0 {
			for _, corr := range corrs {
				if corr.CorrectedTMDBID > 0 {
					if match, err := tmdb.GetByID(ctx, mediaType, corr.CorrectedTMDBID); err == nil {
						match.Confidence = ConfidenceCorrection
						s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.match_correction").
							Narrative("命中人工纠错记忆：将「%s」直接关联为《%s》（TMDB #%d）", title, match.Title, match.ID).
							Group("识别",
								hexlog.F("原始标题", fmt.Sprintf("%s (%d)", title, year)),
								hexlog.F("目标作品", match.Title),
								hexlog.Mono("TMDB", fmt.Sprintf("#%d", match.ID)),
							))
						return match, nil
					}
				}
			}
		}
	}
	if hint == nil && s.store != nil && s.store.DB != nil {
		if dbHint := s.lookupDownloadHistoryHint(fileName, mediaType); dbHint != nil {
			match, err := tmdb.GetByID(ctx, dbHint.MediaType, dbHint.TMDBID)
			if err == nil {
				match.Confidence = ConfidenceHistory
				mediaTypeLabel := "电影"
				if strings.EqualFold(dbHint.MediaType, "tv") {
					mediaTypeLabel = "剧集"
				}
				s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.match_history").
					Narrative("命中下载历史记录：「%s」已直接绑定为%s（TMDB #%d）", fileName, mediaTypeLabel, dbHint.TMDBID).
					Group("识别",
						hexlog.Mono("文件名", fileName),
						hexlog.F("类型", mediaTypeLabel),
						hexlog.Mono("TMDB", fmt.Sprintf("#%d", dbHint.TMDBID)),
					))
				return match, nil
			}
		}
	}
	var match *TMDBMatch
	var err error
	if mediaType == "tv" {
		match, err = tmdb.SearchTV(ctx, title, year)
	} else {
		alternateTitle := ""
		if len(alternateTitles) > 0 {
			alternateTitle = alternateTitles[0]
		}
		match, err = tmdb.SearchParsedMovie(ctx, ParsedName{Title: title, AlternateTitle: alternateTitle, Year: year})
	}
	if err == nil && match != nil {
		if match.Confidence == "" {
			match.Confidence = inferMatchConfidence(match, title, year)
		}
		return match, nil
	}
	if hasCJKChar(title) {
		if fallback := s.resolveWithDoubanFallback(ctx, tmdb, mediaType, title, year); fallback != nil {
			return fallback, nil
		}
	}
	return match, err
}

func (s *Service) resolveWithDoubanFallback(ctx context.Context, tmdb *TMDBClient, mediaType, title string, year int) *TMDBMatch {
	douban := s.getDoubanClient()
	subj, err := douban.SearchSubject(ctx, title, mediaType)
	if err != nil || subj == nil {
		return nil
	}
	searchYear := year
	if searchYear <= 0 && subj.Year > 0 {
		searchYear = subj.Year
	}
	for _, candidate := range []string{subj.OriginalTitle, subj.Title} {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || normalizedTMDBTitle(candidate) == normalizedTMDBTitle(title) {
			continue
		}
		var m *TMDBMatch
		var searchErr error
		if mediaType == "tv" {
			m, searchErr = tmdb.SearchTV(ctx, candidate, searchYear)
		} else {
			m, searchErr = tmdb.SearchMovie(ctx, candidate, searchYear)
		}
		if searchErr == nil && m != nil {
			m.Confidence = ConfidenceDoubanFallback
			s.emitEvent(ctx, hexlog.New("info", "organizer", "organizer.match_douban").
				Narrative("通过豆瓣辅助消歧成功将「%s」识别为《%s》（TMDB #%d）", title, firstNonEmptyOrg(m.Title, candidate), m.ID).
				Group("识别",
					hexlog.F("原标题", title),
					hexlog.F("豆瓣候选题名", fmt.Sprintf("%s (%d)", candidate, searchYear)),
					hexlog.Mono("TMDB", fmt.Sprintf("#%d", m.ID)),
				))
			return m
		}
	}
	return nil
}

func (s *Service) recordManualCorrection(record *database.OrganizerRecord, parsed ParsedName, match *TMDBMatch) {
	if s == nil || s.store == nil || s.store.DB == nil || record == nil || match == nil || match.ID <= 0 {
		return
	}
	if s.store.OrganizerRecords != nil {
		_ = s.store.OrganizerRecords.UpsertMeta(s.store.DB, record.ID, ConfidenceLocked, "")
	}
	if s.store.OrganizerCorrections != nil && record.TMDBID != match.ID {
		normTitle := normalizedTMDBTitle(parsed.Title)
		if normTitle == "" {
			normTitle = normalizedTMDBTitle(record.OriginalName)
		}
		_ = s.store.UpsertOrganizerCorrection(&database.OrganizerCorrection{
			NormalizedTitle: normTitle,
			MediaYear:       parsed.Year,
			MediaType:       match.Type,
			BadTMDBID:       record.TMDBID,
			CorrectedTMDBID: match.ID,
			CorrectedTitle:  match.Title,
		})
	}
}
