package database

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// HexPoolPublishedFile is the local explicit allowlist of cloud files authorized for
// HexPool collaborative status=7 Range SHA1 assistance.
type HexPoolPublishedFile struct {
	ID            uint      `gorm:"primaryKey" json:"id"`
	DriverName    string    `gorm:"uniqueIndex:idx_hexpool_pub_driver_sha1;index:idx_hexpool_pub_driver;size:128" json:"driver_name"`
	SHA1          string    `gorm:"uniqueIndex:idx_hexpool_pub_driver_sha1;index:idx_hexpool_pub_sha1;size:40" json:"sha1"`
	FileSize      int64     `json:"file_size"`
	FileName      string    `gorm:"size:512" json:"file_name"`
	FilePath      string    `gorm:"size:1024" json:"file_path"`
	PickCode      string    `gorm:"size:128" json:"pick_code"`
	MediaType     string    `gorm:"size:16" json:"media_type"`
	TMDBID        int       `gorm:"index:idx_hexpool_pub_tmdb" json:"tmdb_id"`
	TMDBTitle     string    `gorm:"size:512" json:"tmdb_title"`
	TMDBYear      int       `json:"tmdb_year"`
	Season        int       `json:"season"`
	Episode       int       `json:"episode"`
	Quality       string    `gorm:"size:64" json:"quality"`
	Source        string    `gorm:"size:64" json:"source"`
	VideoCodec    string    `gorm:"size:64" json:"video_codec"`
	PublishOrigin string    `gorm:"index:idx_hexpool_pub_origin;size:24" json:"publish_origin"` // "strm" (legacy: "dirs" | "organizer" | "manual" | "")
	PublishedAt   time.Time `json:"published_at"`
	Enabled       bool      `gorm:"index:idx_hexpool_pub_enabled" json:"enabled"`
	CreatedAt     time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt     time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (HexPoolPublishedFile) TableName() string { return "hexpool_published_files" }

// HexPoolTransferLog records every assist challenge and receive rapid-transfer audit entry.
type HexPoolTransferLog struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	Direction    string    `gorm:"index:idx_hexpool_log_dir;size:16" json:"direction"` // "assist" | "receive"
	SHA1         string    `gorm:"index:idx_hexpool_log_sha1;size:40" json:"sha1"`
	FileName     string    `gorm:"size:512" json:"file_name"`
	PeerNodeID   string    `gorm:"size:128" json:"peer_node_id"`
	Status       string    `gorm:"index:idx_hexpool_log_status;size:32" json:"status"` // "success" | "failed" | "skipped"
	FallbackUsed string    `gorm:"size:16" json:"fallback_used"`                       // "rapid" | ""
	LatencyMs    int64     `json:"latency_ms"`
	ErrorMessage string    `gorm:"size:1024" json:"error_message"`
	CreatedAt    time.Time `gorm:"autoCreateTime;index:idx_hexpool_log_created" json:"created_at"`
}

func (HexPoolTransferLog) TableName() string { return "hexpool_transfer_logs" }

type HexPoolStore struct{}

func NewHexPoolStore() *HexPoolStore { return &HexPoolStore{} }

func (s *HexPoolStore) UpsertPublished(db *gorm.DB, item *HexPoolPublishedFile) error {
	if db == nil || item == nil {
		return nil
	}
	item.SHA1 = strings.ToUpper(strings.TrimSpace(item.SHA1))
	item.DriverName = strings.TrimSpace(item.DriverName)
	item.PublishOrigin = strings.ToLower(strings.TrimSpace(item.PublishOrigin))
	var existing HexPoolPublishedFile
	err := db.Where("driver_name = ? AND sha1 = ?", item.DriverName, item.SHA1).First(&existing).Error
	if err == nil {
		item.ID = existing.ID
		item.CreatedAt = existing.CreatedAt
		if item.TMDBID == 0 {
			item.TMDBID = existing.TMDBID
			if existing.TMDBTitle != "" {
				item.TMDBTitle = existing.TMDBTitle
			}
			if existing.TMDBYear != 0 {
				item.TMDBYear = existing.TMDBYear
			}
			if existing.MediaType != "" {
				item.MediaType = existing.MediaType
			}
		}
		if item.PublishOrigin == "" && existing.PublishOrigin != "" {
			item.PublishOrigin = existing.PublishOrigin
		}
		return db.Save(item).Error
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	return db.Create(item).Error
}

func (s *HexPoolStore) FindEnabledBySHA1(db *gorm.DB, sha1 string) (*HexPoolPublishedFile, error) {
	var out HexPoolPublishedFile
	err := db.Where("sha1 = ? AND enabled = ?", strings.ToUpper(strings.TrimSpace(sha1)), true).
		Order("updated_at DESC").First(&out).Error
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *HexPoolStore) ListPublished(db *gorm.DB, q string, enabledOnly bool, page, pageSize int) ([]HexPoolPublishedFile, int64, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 50
	}
	tx := db.Model(&HexPoolPublishedFile{})
	if enabledOnly {
		tx = tx.Where("enabled = ?", true)
	}
	if s := strings.TrimSpace(q); s != "" {
		like := "%" + s + "%"
		tx = tx.Where("file_name LIKE ? OR tmdb_title LIKE ? OR sha1 LIKE ?", like, like, like)
	}
	var total int64
	if err := tx.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var items []HexPoolPublishedFile
	err := tx.Order("updated_at DESC").Offset((page - 1) * pageSize).Limit(pageSize).Find(&items).Error
	return items, total, err
}

func (s *HexPoolStore) ListAllEnabledPublished(db *gorm.DB) ([]HexPoolPublishedFile, error) {
	var items []HexPoolPublishedFile
	err := db.Where("enabled = ?", true).Order("id ASC").Find(&items).Error
	return items, err
}

func (s *HexPoolStore) ListEnabledPublishedByOrigins(db *gorm.DB, driverName string, origins []string) ([]HexPoolPublishedFile, error) {
	tx := db.Where("enabled = ?", true)
	if dn := strings.TrimSpace(driverName); dn != "" {
		tx = tx.Where("driver_name = ? OR driver_name = ''", dn)
	}
	if len(origins) > 0 {
		tx = tx.Where("publish_origin IN ?", origins)
	}
	var items []HexPoolPublishedFile
	err := tx.Order("id ASC").Find(&items).Error
	return items, err
}

func (s *HexPoolStore) ListEnabledPublishedExcludingDrivers(db *gorm.DB, keepDrivers []string) ([]HexPoolPublishedFile, error) {
	tx := db.Where("enabled = ?", true)
	if len(keepDrivers) > 0 {
		tx = tx.Where("driver_name NOT IN ?", keepDrivers)
	}
	var items []HexPoolPublishedFile
	err := tx.Order("id ASC").Find(&items).Error
	return items, err
}

func (s *HexPoolStore) HasEnabledSHA1(db *gorm.DB, sha1 string) (bool, error) {
	var count int64
	err := db.Model(&HexPoolPublishedFile{}).Where("sha1 = ? AND enabled = ?", strings.ToUpper(strings.TrimSpace(sha1)), true).Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (s *HexPoolStore) CountEnabledPublished(db *gorm.DB) int64 {
	var count int64
	db.Model(&HexPoolPublishedFile{}).Where("enabled = ?", true).Count(&count)
	return count
}

func (s *HexPoolStore) SetPublishedEnabled(db *gorm.DB, id uint, enabled bool) (*HexPoolPublishedFile, error) {
	var item HexPoolPublishedFile
	if err := db.First(&item, id).Error; err != nil {
		return nil, err
	}
	item.Enabled = enabled
	if err := db.Save(&item).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

func (s *HexPoolStore) DeletePublished(db *gorm.DB, id uint) (*HexPoolPublishedFile, error) {
	var item HexPoolPublishedFile
	if err := db.First(&item, id).Error; err != nil {
		return nil, err
	}
	if err := db.Delete(&item).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

func (s *HexPoolStore) RecordLog(db *gorm.DB, entry *HexPoolTransferLog) error {
	if db == nil || entry == nil {
		return nil
	}
	entry.SHA1 = strings.ToUpper(strings.TrimSpace(entry.SHA1))
	return db.Create(entry).Error
}

func (s *HexPoolStore) ListLogs(db *gorm.DB, direction string, limit int) ([]HexPoolTransferLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	tx := db.Model(&HexPoolTransferLog{})
	if d := strings.TrimSpace(direction); d != "" {
		tx = tx.Where("direction = ?", d)
	}
	var items []HexPoolTransferLog
	err := tx.Order("created_at DESC").Limit(limit).Find(&items).Error
	return items, err
}

func (s *HexPoolStore) CountAssistsSince(db *gorm.DB, since time.Time) int64 {
	var count int64
	db.Model(&HexPoolTransferLog{}).Where("direction = ? AND created_at >= ?", "assist", since).Count(&count)
	return count
}
