package database

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ScheduleRescheduleEvent records one air-date shift detected for an episode obligation.
type ScheduleRescheduleEvent struct {
	OldAirDate string     `json:"old_air_date"`
	NewAirDate string     `json:"new_air_date"`
	OldAirAt   *time.Time `json:"old_air_at,omitempty"`
	NewAirAt   *time.Time `json:"new_air_at,omitempty"`
	DetectedAt time.Time  `json:"detected_at"`
	Reason     string     `json:"reason,omitempty"`
}

// EpisodeClaimConflict describes a single episode that could not be claimed because
// another active delivery/task already holds its UNIQUE(scope_key, episode) lock.
type EpisodeClaimConflict struct {
	ScopeKey string               `json:"scope_key"`
	Episode  int                  `json:"episode"`
	Holder   DownloadEpisodeClaim `json:"holder"`
}

// EpisodePlanSelectionPatch updates selection and/or library coordinates for one file in a plan.
type EpisodePlanSelectionPatch struct {
	ID             uint    `json:"id,omitempty"`
	FilePath       string  `json:"file_path,omitempty"`
	Selected       *bool   `json:"selected,omitempty"`
	LibrarySeason  *int    `json:"library_season,omitempty"`
	LibraryEpisode *int    `json:"library_episode,omitempty"`
	Note           *string `json:"note,omitempty"`
}

// EpisodePlanSummary aggregates one plan_key for list views.
type EpisodePlanSummary struct {
	PlanKey              string    `json:"plan_key"`
	SubscriptionID       *uint     `json:"subscription_id,omitempty"`
	AttemptID            *uint     `json:"attempt_id,omitempty"`
	PipelineJobID        *uint     `json:"pipeline_job_id,omitempty"`
	TMDBID               int       `json:"tmdb_id"`
	MediaType            string    `json:"media_type"`
	MediaTitle           string    `json:"media_title"`
	TotalFiles           int       `json:"total_files"`
	SelectedFiles        int       `json:"selected_files"`
	CompletedFiles       int       `json:"completed_files"`
	SplitPackageDetected bool      `json:"split_package_detected"`
	SplitPackageReason   string    `json:"split_package_reason,omitempty"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// ScheduleObligationStore manages episode schedule obligations & movie phased schedules.
type ScheduleObligationStore struct{}

func NewScheduleObligationStore() *ScheduleObligationStore { return &ScheduleObligationStore{} }

// UpsertObligation creates or updates one episode obligation. When an existing record's
// air_date changes (non-empty -> different non-empty), it appends a reschedule event,
// increments RescheduledCount, preserves PreviousAirDate/PreviousAirAt, and returns rescheduled=true.
func (s *ScheduleObligationStore) UpsertObligation(
	db *gorm.DB,
	in *SubscriptionScheduleObligation,
	now time.Time,
	reason string,
) (*SubscriptionScheduleObligation, bool, error) {
	if db == nil || in == nil {
		return nil, false, gorm.ErrInvalidDB
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	in.AirDate = strings.TrimSpace(in.AirDate)
	in.Platform = strings.TrimSpace(in.Platform)
	if strings.TrimSpace(in.Confidence) == "" {
		in.Confidence = "tmdb"
	}
	if strings.TrimSpace(in.Status) == "" {
		in.Status = ScheduleObligationStatusScheduled
	}

	var existing SubscriptionScheduleObligation
	err := db.Where(
		"subscription_id = ? AND season_number = ? AND episode_number = ?",
		in.SubscriptionID, in.SeasonNumber, in.EpisodeNumber,
	).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if strings.TrimSpace(in.RescheduleHistoryJSON) == "" {
			in.RescheduleHistoryJSON = "[]"
		}
		if err := db.Create(in).Error; err != nil {
			return nil, false, err
		}
		return in, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	rescheduled := false
	oldDate := strings.TrimSpace(existing.AirDate)
	newDate := in.AirDate
	if oldDate != "" && newDate != "" && oldDate != newDate {
		rescheduled = true
		existing.PreviousAirDate = oldDate
		existing.PreviousAirAt = existing.AirAt
		existing.RescheduledCount++
		ts := now
		existing.LastRescheduledAt = &ts

		var history []ScheduleRescheduleEvent
		if strings.TrimSpace(existing.RescheduleHistoryJSON) != "" {
			_ = json.Unmarshal([]byte(existing.RescheduleHistoryJSON), &history)
		}
		history = append(history, ScheduleRescheduleEvent{
			OldAirDate: oldDate,
			NewAirDate: newDate,
			OldAirAt:   existing.PreviousAirAt,
			NewAirAt:   in.AirAt,
			DetectedAt: ts,
			Reason:     strings.TrimSpace(reason),
		})
		if raw, mErr := json.Marshal(history); mErr == nil {
			existing.RescheduleHistoryJSON = string(raw)
		}
		if existing.Status != ScheduleObligationStatusFulfilled && in.Status != ScheduleObligationStatusFulfilled {
			existing.Status = ScheduleObligationStatusRescheduled
		}
	}

	if newDate != "" {
		existing.AirDate = newDate
	}
	if in.AirAt != nil {
		existing.AirAt = in.AirAt
	}
	if strings.TrimSpace(in.EpisodeName) != "" {
		existing.EpisodeName = strings.TrimSpace(in.EpisodeName)
	}
	if in.Platform != "" {
		existing.Platform = in.Platform
	}
	if in.Confidence != "" {
		existing.Confidence = in.Confidence
	}
	if !rescheduled {
		if in.Status == ScheduleObligationStatusFulfilled {
			existing.Status = ScheduleObligationStatusFulfilled
		} else if existing.Status != ScheduleObligationStatusRescheduled || in.Status == ScheduleObligationStatusAired {
			existing.Status = in.Status
		}
	} else if in.Status == ScheduleObligationStatusFulfilled {
		existing.Status = ScheduleObligationStatusFulfilled
	}
	existing.MediaItemID = in.MediaItemID
	existing.UpdatedAt = now

	if err := db.Save(&existing).Error; err != nil {
		return nil, false, err
	}
	return &existing, rescheduled, nil
}

func (s *ScheduleObligationStore) ListBySubscription(db *gorm.DB, subID uint) ([]SubscriptionScheduleObligation, error) {
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	var out []SubscriptionScheduleObligation
	err := db.Where("subscription_id = ?", subID).
		Order("season_number ASC, episode_number ASC").
		Find(&out).Error
	return out, err
}

func (s *ScheduleObligationStore) ListBySubscriptions(db *gorm.DB, subIDs []uint) ([]SubscriptionScheduleObligation, error) {
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	if len(subIDs) == 0 {
		return []SubscriptionScheduleObligation{}, nil
	}
	var out []SubscriptionScheduleObligation
	err := db.Where("subscription_id IN ?", subIDs).
		Order("air_date ASC, subscription_id ASC, season_number ASC, episode_number ASC").
		Find(&out).Error
	return out, err
}

func (s *ScheduleObligationStore) ListRescheduled(db *gorm.DB, limit int) ([]SubscriptionScheduleObligation, error) {
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []SubscriptionScheduleObligation
	err := db.Where("rescheduled_count > 0").
		Order("last_rescheduled_at DESC, updated_at DESC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

func (s *ScheduleObligationStore) UpsertMovieSchedule(
	db *gorm.DB,
	in *MovieSearchSchedule,
	now time.Time,
) (*MovieSearchSchedule, bool, error) {
	if db == nil || in == nil {
		return nil, false, gorm.ErrInvalidDB
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	in.ReleaseDate = strings.TrimSpace(in.ReleaseDate)
	if in.GraceDays <= 0 {
		in.GraceDays = 14
	}
	if strings.TrimSpace(in.Phase) == "" {
		in.Phase = MovieSearchPhasePendingRelease
	}

	var existing MovieSearchSchedule
	err := db.Where("subscription_id = ?", in.SubscriptionID).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if err := db.Create(in).Error; err != nil {
			return nil, false, err
		}
		return in, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	rescheduled := false
	oldDate := strings.TrimSpace(existing.ReleaseDate)
	if oldDate != "" && in.ReleaseDate != "" && oldDate != in.ReleaseDate {
		rescheduled = true
		existing.PreviousReleaseDate = oldDate
		existing.RescheduledCount++
		ts := now
		existing.LastRescheduledAt = &ts
	}
	if in.ReleaseDate != "" {
		existing.ReleaseDate = in.ReleaseDate
	}
	existing.MediaItemID = in.MediaItemID
	existing.Phase = in.Phase
	existing.GraceDays = in.GraceDays
	existing.NextSearchAt = in.NextSearchAt
	if in.LastSearchedAt != nil {
		existing.LastSearchedAt = in.LastSearchedAt
	}
	if in.SearchCount > existing.SearchCount {
		existing.SearchCount = in.SearchCount
	}
	existing.UpdatedAt = now
	if err := db.Save(&existing).Error; err != nil {
		return nil, false, err
	}
	return &existing, rescheduled, nil
}

func (s *ScheduleObligationStore) GetMovieSchedule(db *gorm.DB, subID uint) (*MovieSearchSchedule, error) {
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	var out MovieSearchSchedule
	if err := db.Where("subscription_id = ?", subID).First(&out).Error; err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *ScheduleObligationStore) ListMovieSchedules(db *gorm.DB, subIDs []uint) ([]MovieSearchSchedule, error) {
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	var out []MovieSearchSchedule
	q := db.Order("updated_at DESC")
	if len(subIDs) > 0 {
		q = q.Where("subscription_id IN ?", subIDs)
	}
	err := q.Find(&out).Error
	return out, err
}

func (s *ScheduleObligationStore) DeleteBySubscription(db *gorm.DB, subID uint) error {
	if db == nil || subID == 0 {
		return nil
	}
	if err := db.Where("subscription_id = ?", subID).Delete(&SubscriptionScheduleObligation{}).Error; err != nil {
		return err
	}
	return db.Where("subscription_id = ?", subID).Delete(&MovieSearchSchedule{}).Error
}

// DownloadEpisodeClaimStore manages atomic UNIQUE(scope_key, episode) concurrency locks.
type DownloadEpisodeClaimStore struct{}

func NewDownloadEpisodeClaimStore() *DownloadEpisodeClaimStore { return &DownloadEpisodeClaimStore{} }

// AcquireBatch attempts to claim a batch of episodes atomically inside a transaction.
// Expired claims are automatically evicted before inserting. If allOrNothing is true and
// any episode conflicts with an active holder, the transaction rolls back and returns zero acquired.
func (s *DownloadEpisodeClaimStore) AcquireBatch(
	db *gorm.DB,
	claims []DownloadEpisodeClaim,
	now time.Time,
	allOrNothing bool,
) ([]DownloadEpisodeClaim, []EpisodeClaimConflict, error) {
	if db == nil {
		return nil, nil, gorm.ErrInvalidDB
	}
	if len(claims) == 0 {
		return nil, nil, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var acquired []DownloadEpisodeClaim
	var conflicts []EpisodeClaimConflict

	err := RetryTransactionOnBusy(contextFromDB(db), db, func(tx *gorm.DB) error {
		acquired = acquired[:0]
		conflicts = conflicts[:0]
		// Evict expired claims globally first so stale leases never block new grabs.
		if err := tx.Where("expires_at IS NOT NULL AND expires_at <= ?", now).
			Delete(&DownloadEpisodeClaim{}).Error; err != nil {
			return err
		}

		for i := range claims {
			c := claims[i]
			c.ScopeKey = strings.TrimSpace(c.ScopeKey)
			if c.ScopeKey == "" {
				continue
			}
			if strings.TrimSpace(c.Status) == "" {
				c.Status = EpisodeClaimStatusActive
			}
			c.CreatedAt = now
			c.UpdatedAt = now

			res := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "scope_key"}, {Name: "episode"}},
				DoNothing: true,
			}).Create(&c)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected > 0 {
				acquired = append(acquired, c)
				continue
			}
			var holder DownloadEpisodeClaim
			if err := tx.Where("scope_key = ? AND episode = ?", c.ScopeKey, c.Episode).First(&holder).Error; err == nil {
				conflicts = append(conflicts, EpisodeClaimConflict{
					ScopeKey: c.ScopeKey,
					Episode:  c.Episode,
					Holder:   holder,
				})
			} else {
				conflicts = append(conflicts, EpisodeClaimConflict{
					ScopeKey: c.ScopeKey,
					Episode:  c.Episode,
				})
			}
		}

		if allOrNothing && len(conflicts) > 0 {
			acquired = nil
			return errClaimConflictRollback
		}
		return nil
	})
	if errors.Is(err, errClaimConflictRollback) {
		return nil, conflicts, nil
	}
	return acquired, conflicts, err
}

var errClaimConflictRollback = errors.New("episode claim conflict rollback")

func (s *DownloadEpisodeClaimStore) BindAttempt(db *gorm.DB, claimIDs []uint, attemptID uint, taskID string) error {
	if db == nil || len(claimIDs) == 0 {
		return nil
	}
	updates := map[string]any{
		"attempt_id": attemptID,
		"updated_at": time.Now().UTC(),
	}
	if strings.TrimSpace(taskID) != "" {
		updates["task_id"] = strings.TrimSpace(taskID)
	}
	return db.Model(&DownloadEpisodeClaim{}).Where("id IN ?", claimIDs).Updates(updates).Error
}

func (s *DownloadEpisodeClaimStore) ReleaseByIDs(db *gorm.DB, ids []uint) error {
	if db == nil || len(ids) == 0 {
		return nil
	}
	return db.Where("id IN ?", ids).Delete(&DownloadEpisodeClaim{}).Error
}

func (s *DownloadEpisodeClaimStore) ReleaseByAttempt(db *gorm.DB, attemptID uint) error {
	if db == nil || attemptID == 0 {
		return nil
	}
	return db.Where("attempt_id = ?", attemptID).Delete(&DownloadEpisodeClaim{}).Error
}

func (s *DownloadEpisodeClaimStore) ReleaseByWantedIDs(db *gorm.DB, wantedIDs []uint) error {
	if db == nil || len(wantedIDs) == 0 {
		return nil
	}
	return db.Where("wanted_item_id IN ?", wantedIDs).Delete(&DownloadEpisodeClaim{}).Error
}

func (s *DownloadEpisodeClaimStore) ReleaseByScopeEpisodes(db *gorm.DB, scopeKey string, episodes []int) error {
	if db == nil || strings.TrimSpace(scopeKey) == "" || len(episodes) == 0 {
		return nil
	}
	return db.Where("scope_key = ? AND episode IN ?", strings.TrimSpace(scopeKey), episodes).
		Delete(&DownloadEpisodeClaim{}).Error
}

func (s *DownloadEpisodeClaimStore) ReleaseBySubscription(db *gorm.DB, subID uint) error {
	if db == nil || subID == 0 {
		return nil
	}
	return db.Where("subscription_id = ?", subID).Delete(&DownloadEpisodeClaim{}).Error
}

func (s *DownloadEpisodeClaimStore) ReleaseExpired(db *gorm.DB, now time.Time) (int64, error) {
	if db == nil {
		return 0, gorm.ErrInvalidDB
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res := db.Where("expires_at IS NOT NULL AND expires_at <= ?", now).Delete(&DownloadEpisodeClaim{})
	return res.RowsAffected, res.Error
}

func (s *DownloadEpisodeClaimStore) ListActive(db *gorm.DB, subID uint, now time.Time, limit int) ([]DownloadEpisodeClaim, error) {
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	q := db.Where("expires_at IS NULL OR expires_at > ?", now).Order("created_at DESC").Limit(limit)
	if subID > 0 {
		q = q.Where("subscription_id = ?", subID)
	}
	var out []DownloadEpisodeClaim
	err := q.Find(&out).Error
	return out, err
}

// DownloadEpisodePlanStore manages 3-coordinate per-file organizer plans.
type DownloadEpisodePlanStore struct{}

func NewDownloadEpisodePlanStore() *DownloadEpisodePlanStore { return &DownloadEpisodePlanStore{} }

func (s *DownloadEpisodePlanStore) ReplaceForPlanKey(db *gorm.DB, planKey string, items []DownloadEpisodePlan) error {
	if db == nil {
		return gorm.ErrInvalidDB
	}
	planKey = strings.TrimSpace(planKey)
	if planKey == "" {
		return errors.New("plan_key cannot be empty")
	}
	return RetryTransactionOnBusy(contextFromDB(db), db, func(tx *gorm.DB) error {
		if err := tx.Where("plan_key = ?", planKey).Delete(&DownloadEpisodePlan{}).Error; err != nil {
			return err
		}
		for i := range items {
			items[i].ID = 0
			items[i].PlanKey = planKey
			if strings.TrimSpace(items[i].OrganizeStatus) == "" {
				if items[i].Selected {
					items[i].OrganizeStatus = EpisodePlanStatusPlanned
				} else {
					items[i].OrganizeStatus = EpisodePlanStatusSkipped
				}
			}
		}
		if len(items) == 0 {
			return nil
		}
		return tx.Create(&items).Error
	})
}

func (s *DownloadEpisodePlanStore) ListByPlanKey(db *gorm.DB, planKey string) ([]DownloadEpisodePlan, error) {
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	var out []DownloadEpisodePlan
	err := db.Where("plan_key = ?", strings.TrimSpace(planKey)).
		Order("file_index ASC, id ASC").
		Find(&out).Error
	return out, err
}

func (s *DownloadEpisodePlanStore) ListByPipelineJobID(db *gorm.DB, jobID uint) ([]DownloadEpisodePlan, error) {
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	if jobID == 0 {
		return nil, nil
	}
	var out []DownloadEpisodePlan
	err := db.Where("pipeline_job_id = ?", jobID).
		Order("file_index ASC, id ASC").
		Find(&out).Error
	return out, err
}

func (s *DownloadEpisodePlanStore) DeleteBySubscription(db *gorm.DB, subID uint) error {
	if db == nil || subID == 0 {
		return nil
	}
	return db.Where("subscription_id = ?", subID).Delete(&DownloadEpisodePlan{}).Error
}

func (s *DownloadEpisodePlanStore) ListRecentSummaries(db *gorm.DB, subID uint, limit int) ([]EpisodePlanSummary, error) {
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	q := db.Model(&DownloadEpisodePlan{})
	if subID > 0 {
		q = q.Where("subscription_id = ?", subID)
	}
	var all []DownloadEpisodePlan
	if err := q.Order("updated_at DESC, id ASC").Limit(limit * 30).Find(&all).Error; err != nil {
		return nil, err
	}
	order := make([]string, 0, limit)
	byKey := make(map[string]*EpisodePlanSummary)
	for _, row := range all {
		sum, ok := byKey[row.PlanKey]
		if !ok {
			if len(order) >= limit {
				continue
			}
			sum = &EpisodePlanSummary{
				PlanKey:        row.PlanKey,
				SubscriptionID: row.SubscriptionID,
				AttemptID:      row.AttemptID,
				PipelineJobID:  row.PipelineJobID,
				TMDBID:         row.TMDBID,
				MediaType:      row.MediaType,
				MediaTitle:     row.MediaTitle,
				UpdatedAt:      row.UpdatedAt,
			}
			byKey[row.PlanKey] = sum
			order = append(order, row.PlanKey)
		}
		sum.TotalFiles++
		if row.Selected {
			sum.SelectedFiles++
		}
		if row.OrganizeStatus == EpisodePlanStatusCompleted {
			sum.CompletedFiles++
		}
		if row.SplitPackageDetected {
			sum.SplitPackageDetected = true
			if sum.SplitPackageReason == "" && row.SplitPackageReason != "" {
				sum.SplitPackageReason = row.SplitPackageReason
			}
		}
		if row.UpdatedAt.After(sum.UpdatedAt) {
			sum.UpdatedAt = row.UpdatedAt
		}
	}
	out := make([]EpisodePlanSummary, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, nil
}

func (s *DownloadEpisodePlanStore) BatchUpdateSelection(
	db *gorm.DB,
	planKey string,
	patches []EpisodePlanSelectionPatch,
) ([]DownloadEpisodePlan, error) {
	if db == nil {
		return nil, gorm.ErrInvalidDB
	}
	planKey = strings.TrimSpace(planKey)
	if planKey == "" {
		return nil, errors.New("plan_key cannot be empty")
	}
	now := time.Now().UTC()
	err := RetryTransactionOnBusy(contextFromDB(db), db, func(tx *gorm.DB) error {
		for _, p := range patches {
			updates := map[string]any{"updated_at": now}
			if p.Selected != nil {
				updates["selected"] = *p.Selected
				if *p.Selected {
					updates["organize_status"] = EpisodePlanStatusPlanned
				} else {
					updates["organize_status"] = EpisodePlanStatusSkipped
				}
			}
			if p.LibrarySeason != nil {
				updates["library_season"] = *p.LibrarySeason
			}
			if p.LibraryEpisode != nil {
				updates["library_episode"] = *p.LibraryEpisode
			}
			if p.Note != nil {
				updates["note"] = strings.TrimSpace(*p.Note)
			}
			q := tx.Model(&DownloadEpisodePlan{}).Where("plan_key = ?", planKey)
			if p.ID > 0 {
				q = q.Where("id = ?", p.ID)
			} else if strings.TrimSpace(p.FilePath) != "" {
				q = q.Where("file_path = ?", strings.TrimSpace(p.FilePath))
			} else {
				continue
			}
			if err := q.Updates(updates).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.ListByPlanKey(db, planKey)
}

func (s *DownloadEpisodePlanStore) UpdateStatus(db *gorm.DB, id uint, status, targetPath, note string) error {
	if db == nil || id == 0 {
		return nil
	}
	updates := map[string]any{
		"organize_status": strings.TrimSpace(status),
		"updated_at":      time.Now().UTC(),
	}
	if strings.TrimSpace(targetPath) != "" {
		updates["target_path"] = strings.TrimSpace(targetPath)
	}
	if strings.TrimSpace(note) != "" {
		updates["note"] = strings.TrimSpace(note)
	}
	return db.Model(&DownloadEpisodePlan{}).Where("id = ?", id).Updates(updates).Error
}

func (s *DownloadEpisodePlanStore) DeleteByPlanKey(db *gorm.DB, planKey string) error {
	if db == nil || strings.TrimSpace(planKey) == "" {
		return nil
	}
	return db.Where("plan_key = ?", strings.TrimSpace(planKey)).Delete(&DownloadEpisodePlan{}).Error
}
