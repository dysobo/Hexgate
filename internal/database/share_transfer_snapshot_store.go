package database

import (
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ShareTransferSnapshotStore struct{}

func NewShareTransferSnapshotStore() *ShareTransferSnapshotStore {
	return &ShareTransferSnapshotStore{}
}

func (s *ShareTransferSnapshotStore) Create(db *gorm.DB, snapshot *ShareTransferSnapshot) error {
	return db.Create(snapshot).Error
}

func (s *ShareTransferSnapshotStore) Get(db *gorm.DB, id uint) (*ShareTransferSnapshot, error) {
	var snapshot ShareTransferSnapshot
	if err := db.First(&snapshot, id).Error; err != nil {
		return nil, err
	}
	return &snapshot, nil
}

func (s *ShareTransferSnapshotStore) LatestPending(db *gorm.DB, savePath string, taskIndex int) (*ShareTransferSnapshot, error) {
	var snapshot ShareTransferSnapshot
	if err := db.Where("save_path = ? AND task_index = ? AND status = ?", savePath, taskIndex, "pending").
		Order("created_at DESC, id DESC").
		First(&snapshot).Error; err != nil {
		return nil, err
	}
	return &snapshot, nil
}

func (s *ShareTransferSnapshotStore) ListPending(db *gorm.DB, savePath string, taskIndex int) ([]ShareTransferSnapshot, error) {
	var snapshots []ShareTransferSnapshot
	if err := db.Where("save_path = ? AND task_index = ? AND status = ? AND pipeline_job_id = 0", savePath, taskIndex, "pending").
		Order("created_at ASC, id ASC").
		Find(&snapshots).Error; err != nil {
		return nil, err
	}
	return snapshots, nil
}

// ListProtectedPipeline returns unfinished snapshots bound to a MediaPipelineJob (pipeline_job_id > 0)
// so that unhinted scheduled/manual organizer scans do not steal or misidentify locked subscription items.
func (s *ShareTransferSnapshotStore) ListProtectedPipeline(db *gorm.DB, savePath string, taskIndex int) ([]ShareTransferSnapshot, error) {
	var snapshots []ShareTransferSnapshot
	if err := db.Where("save_path = ? AND task_index = ? AND pipeline_job_id > 0 AND status IN ?", savePath, taskIndex, []string{"pending", "processing"}).
		Order("created_at ASC, id ASC").
		Find(&snapshots).Error; err != nil {
		return nil, err
	}
	return snapshots, nil
}

func (s *ShareTransferSnapshotStore) FindPending(db *gorm.DB, id uint, savePath string, taskIndex int) (*ShareTransferSnapshot, error) {
	var snapshot ShareTransferSnapshot
	if err := db.Where("id = ? AND save_path = ? AND task_index = ? AND status IN ?", id, savePath, taskIndex, []string{"pending", "processing"}).
		First(&snapshot).Error; err != nil {
		return nil, err
	}
	return &snapshot, nil
}

func (s *ShareTransferSnapshotStore) Prepare(db *gorm.DB, id uint, filesJSON string, skippedCount, pendingCount int) error {
	return db.Model(&ShareTransferSnapshot{}).Where("id = ?", id).Updates(map[string]any{
		"files_json":    filesJSON,
		"status":        "processing",
		"skipped_count": skippedCount,
		"pending_count": pendingCount,
	}).Error
}

func (s *ShareTransferSnapshotStore) LatestCompletedBefore(db *gorm.DB, shareCode, savePath string, beforeID uint) (*ShareTransferSnapshot, error) {
	var snapshot ShareTransferSnapshot
	tx := db.Where("share_code = ? AND save_path = ? AND status = ?", shareCode, savePath, "completed")
	if beforeID > 0 {
		tx = tx.Where("id < ?", beforeID)
	}
	if err := tx.Order("created_at DESC, id DESC").First(&snapshot).Error; err != nil {
		return nil, err
	}
	return &snapshot, nil
}

func (s *ShareTransferSnapshotStore) Complete(db *gorm.DB, id uint, filesJSON string, skippedCount, pendingCount int) error {
	values := map[string]any{
		"status":        "completed",
		"skipped_count": skippedCount,
		"pending_count": pendingCount,
	}
	if strings.TrimSpace(filesJSON) != "" {
		values["files_json"] = filesJSON
	}
	return db.Model(&ShareTransferSnapshot{}).Where("id = ?", id).Updates(values).Error
}

// Fail marks a snapshot as failed/released so it no longer permanently blocks unhinted organizer scans.
func (s *ShareTransferSnapshotStore) Fail(db *gorm.DB, id uint) error {
	if id == 0 {
		return nil
	}
	return db.Model(&ShareTransferSnapshot{}).
		Where("id = ? AND status IN ?", id, []string{"pending", "processing"}).
		Update("status", "failed").Error
}

// FailByPipelineJobID marks all unfinished snapshots bound to a pipeline job as failed/released.
func (s *ShareTransferSnapshotStore) FailByPipelineJobID(db *gorm.DB, jobID uint) error {
	if jobID == 0 {
		return nil
	}
	return db.Model(&ShareTransferSnapshot{}).
		Where("pipeline_job_id = ? AND status IN ?", jobID, []string{"pending", "processing"}).
		Update("status", "failed").Error
}

// ResetForRetry resets a failed/processing snapshot back to pending so a retried pipeline job can reuse it.
func (s *ShareTransferSnapshotStore) ResetForRetry(db *gorm.DB, id uint) error {
	if id == 0 {
		return nil
	}
	return db.Model(&ShareTransferSnapshot{}).
		Where("id = ?", id).
		Update("status", "pending").Error
}

// ExpireStale marks ancient unfinished snapshots as expired so dead snapshots never block forever.
func (s *ShareTransferSnapshotStore) ExpireStale(db *gorm.DB, olderThan time.Duration) (int64, error) {
	if olderThan <= 0 {
		return 0, nil
	}
	cutoff := time.Now().Add(-olderThan)
	res := db.Model(&ShareTransferSnapshot{}).
		Where("status IN ? AND updated_at < ?", []string{"pending", "processing"}, cutoff).
		Update("status", "expired")
	return res.RowsAffected, res.Error
}

func (s *ShareTransferSnapshotStore) ExistingOriginalNames(db *gorm.DB, names []string) (map[string]bool, error) {
	normalized := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, name := range names {
		name = NormalizeShareTransferOriginalName(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		normalized = append(normalized, name)
	}
	if len(normalized) == 0 {
		return map[string]bool{}, nil
	}
	var rows []ShareTransferOriginalName
	if err := db.Where("normalized_name IN ?", normalized).Find(&rows).Error; err != nil {
		return nil, err
	}
	existing := make(map[string]bool, len(rows))
	for _, row := range rows {
		existing[row.NormalizedName] = true
	}
	return existing, nil
}

func (s *ShareTransferSnapshotStore) BatchRecordOriginalNames(db *gorm.DB, records []ShareTransferOriginalName) error {
	if len(records) == 0 {
		return nil
	}
	cleaned := make([]ShareTransferOriginalName, 0, len(records))
	seen := map[string]bool{}
	for _, record := range records {
		record.NormalizedName = NormalizeShareTransferOriginalName(record.OriginalName)
		if record.NormalizedName == "" || seen[record.NormalizedName] {
			continue
		}
		seen[record.NormalizedName] = true
		cleaned = append(cleaned, record)
	}
	if len(cleaned) == 0 {
		return nil
	}
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "normalized_name"}},
		DoNothing: true,
	}).CreateInBatches(cleaned, 100).Error
}

func NormalizeShareTransferOriginalName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
