package database

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrSmartMemoryConflict = errors.New("smart subscription memory revision conflict")

type SubscriptionStore struct{}

func NewSubscriptionStore() *SubscriptionStore { return &SubscriptionStore{} }

// ---- MediaItem & MediaSeason ----

func (s *SubscriptionStore) GetMediaItemByID(db *gorm.DB, id uint) (*MediaItem, error) {
	var item MediaItem
	if err := db.First(&item, id).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

func (s *SubscriptionStore) GetMediaItemByTMDB(db *gorm.DB, kind string, tmdbID int) (*MediaItem, error) {
	var item MediaItem
	err := db.Where("kind = ? AND tmdb_id = ?", kind, tmdbID).First(&item).Error
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (s *SubscriptionStore) ListMediaItemsByIDs(db *gorm.DB, ids []uint) (map[uint]MediaItem, error) {
	result := make(map[uint]MediaItem, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	var items []MediaItem
	if err := db.Where("id IN ?", ids).Find(&items).Error; err != nil {
		return nil, err
	}
	for _, it := range items {
		result[it.ID] = it
	}
	return result, nil
}

func (s *SubscriptionStore) UpsertMediaItem(db *gorm.DB, item *MediaItem) (*MediaItem, error) {
	var existing MediaItem
	err := db.Where("kind = ? AND tmdb_id = ?", item.Kind, item.TMDBID).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if err := db.Create(item).Error; err != nil {
			return nil, err
		}
		return item, nil
	}
	if err != nil {
		return nil, err
	}
	item.ID = existing.ID
	item.CreatedAt = existing.CreatedAt
	if item.IdentityTwinsJSON == nil && existing.IdentityTwinsJSON != nil {
		item.IdentityTwinsJSON = existing.IdentityTwinsJSON
	}
	if item.DoubanID == "" && existing.DoubanID != "" {
		item.DoubanID = existing.DoubanID
	}
	if err := db.Save(item).Error; err != nil {
		return nil, err
	}
	return item, nil
}

func (s *SubscriptionStore) UpdateMediaItemTwins(db *gorm.DB, mediaItemID uint, twinsJSON string) error {
	return db.Model(&MediaItem{}).Where("id = ?", mediaItemID).Update("identity_twins_json", twinsJSON).Error
}

func (s *SubscriptionStore) UpsertMediaSeasons(db *gorm.DB, mediaItemID uint, seasons []MediaSeason) error {
	if len(seasons) == 0 {
		return nil
	}
	rows := make([]MediaSeason, len(seasons))
	for i := range seasons {
		rows[i] = seasons[i]
		rows[i].MediaItemID = mediaItemID
	}
	return db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "media_item_id"}, {Name: "season_number"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"name", "air_date", "episode_count", "episodes_json", "updated_at",
		}),
	}).Create(&rows).Error
}

func (s *SubscriptionStore) ListMediaSeasons(db *gorm.DB, mediaItemID uint) ([]MediaSeason, error) {
	var seasons []MediaSeason
	err := db.Where("media_item_id = ?", mediaItemID).Order("season_number ASC").Find(&seasons).Error
	return seasons, err
}

func (s *SubscriptionStore) ListMediaSeasonsByMediaIDs(db *gorm.DB, mediaIDs []uint) (map[uint][]MediaSeason, error) {
	result := make(map[uint][]MediaSeason, len(mediaIDs))
	if len(mediaIDs) == 0 {
		return result, nil
	}
	var seasons []MediaSeason
	if err := db.Where("media_item_id IN ?", mediaIDs).Order("media_item_id ASC, season_number ASC").Find(&seasons).Error; err != nil {
		return nil, err
	}
	for _, sc := range seasons {
		result[sc.MediaItemID] = append(result[sc.MediaItemID], sc)
	}
	return result, nil
}

// ---- Rule Sets ----

func (s *SubscriptionStore) ListRuleSets(db *gorm.DB) ([]SubscriptionRuleSet, error) {
	var rules []SubscriptionRuleSet
	err := db.Order("priority DESC, id ASC").Find(&rules).Error
	return rules, err
}

func (s *SubscriptionStore) GetRuleSetByID(db *gorm.DB, id uint) (*SubscriptionRuleSet, error) {
	var rule SubscriptionRuleSet
	if err := db.First(&rule, id).Error; err != nil {
		return nil, err
	}
	return &rule, nil
}

func (s *SubscriptionStore) SaveRuleSet(db *gorm.DB, rule *SubscriptionRuleSet) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if rule.IsDefault {
			q := tx.Model(&SubscriptionRuleSet{}).Where("is_default = ?", true)
			if rule.ID > 0 {
				q = q.Where("id <> ?", rule.ID)
			}
			if err := q.Update("is_default", false).Error; err != nil {
				return err
			}
		}
		if rule.ID == 0 {
			return tx.Create(rule).Error
		}
		return tx.Save(rule).Error
	})
}

func (s *SubscriptionStore) DeleteRuleSet(db *gorm.DB, id uint) error {
	return db.Delete(&SubscriptionRuleSet{}, id).Error
}

// ---- Smart Subscription Memory (Singleton ID=1, Optimistic Locking) ----

func (s *SubscriptionStore) GetOrInitSmartMemory(db *gorm.DB, defaultWatchable, defaultCfg, defaultHabits string) (*SmartSubscriptionMemory, error) {
	var mem SmartSubscriptionMemory
	err := db.First(&mem, 1).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		mem = SmartSubscriptionMemory{
			ID:                     1,
			WatchableLanguagesJSON: defaultWatchable,
			DefaultsJSON:           defaultCfg,
			HabitsJSON:             defaultHabits,
			Revision:               1,
		}
		if createErr := db.Create(&mem).Error; createErr != nil {
			// Handle concurrent init race
			if retryErr := db.First(&mem, 1).Error; retryErr == nil {
				return &mem, nil
			}
			return nil, createErr
		}
		return &mem, nil
	}
	if err != nil {
		return nil, err
	}
	return &mem, nil
}

func (s *SubscriptionStore) UpdateSmartMemory(db *gorm.DB, expectedRevision int64, watchableJSON, defaultsJSON, habitsJSON string) (*SmartSubscriptionMemory, error) {
	res := db.Model(&SmartSubscriptionMemory{}).
		Where("id = ? AND revision = ?", 1, expectedRevision).
		Updates(map[string]any{
			"watchable_languages_json": watchableJSON,
			"defaults_json":            defaultsJSON,
			"habits_json":              habitsJSON,
			"revision":                 expectedRevision + 1,
			"updated_at":               time.Now().UTC(),
		})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrSmartMemoryConflict
	}
	var updated SmartSubscriptionMemory
	if err := db.First(&updated, 1).Error; err != nil {
		return nil, err
	}
	return &updated, nil
}

// ---- Subscriptions ----

func (s *SubscriptionStore) GetSubscriptionByID(db *gorm.DB, id uint) (*Subscription, error) {
	var sub Subscription
	if err := db.First(&sub, id).Error; err != nil {
		return nil, err
	}
	return &sub, nil
}

func (s *SubscriptionStore) GetSubscriptionByMediaItemID(db *gorm.DB, mediaItemID uint) (*Subscription, error) {
	var sub Subscription
	if err := db.Where("media_item_id = ?", mediaItemID).First(&sub).Error; err != nil {
		return nil, err
	}
	return &sub, nil
}

func (s *SubscriptionStore) ListSubscriptions(db *gorm.DB, status string) ([]Subscription, error) {
	var subs []Subscription
	q := db.Model(&Subscription{})
	if st := strings.TrimSpace(status); st != "" && st != "all" {
		q = q.Where("status = ?", st)
	}
	err := q.Order("last_activity_at DESC, id DESC").Find(&subs).Error
	return subs, err
}

func (s *SubscriptionStore) CreateSubscription(db *gorm.DB, sub *Subscription) error {
	if sub.LastActivityAt.IsZero() {
		sub.LastActivityAt = time.Now().UTC()
	}
	return db.Create(sub).Error
}

func (s *SubscriptionStore) SaveSubscription(db *gorm.DB, sub *Subscription) error {
	return db.Save(sub).Error
}

func (s *SubscriptionStore) DeleteSubscription(db *gorm.DB, id uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("subscription_id = ?", id).Delete(&SubscriptionActivity{}).Error; err != nil {
			return err
		}
		if err := tx.Where("subscription_id = ?", id).Delete(&SubscriptionAttempt{}).Error; err != nil {
			return err
		}
		if err := tx.Where("subscription_id = ?", id).Delete(&SubscriptionWantedItem{}).Error; err != nil {
			return err
		}
		return tx.Delete(&Subscription{}, id).Error
	})
}

// ---- Wanted Items ----

func (s *SubscriptionStore) ListWantedBySubscription(db *gorm.DB, subscriptionID uint, inScopeOnly bool) ([]SubscriptionWantedItem, error) {
	var items []SubscriptionWantedItem
	q := db.Where("subscription_id = ?", subscriptionID)
	if inScopeOnly {
		q = q.Where("in_scope = ?", true)
	}
	err := q.Order("season_number ASC, episode_number ASC").Find(&items).Error
	return items, err
}

func (s *SubscriptionStore) ListWantedBySubscriptions(db *gorm.DB, subscriptionIDs []uint, inScopeOnly bool) ([]SubscriptionWantedItem, error) {
	if len(subscriptionIDs) == 0 {
		return nil, nil
	}
	var items []SubscriptionWantedItem
	q := db.Where("subscription_id IN ?", subscriptionIDs)
	if inScopeOnly {
		q = q.Where("in_scope = ?", true)
	}
	err := q.Order("subscription_id ASC, season_number ASC, episode_number ASC").Find(&items).Error
	return items, err
}

func (s *SubscriptionStore) GetWantedByID(db *gorm.DB, id uint) (*SubscriptionWantedItem, error) {
	var item SubscriptionWantedItem
	if err := db.First(&item, id).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

func (s *SubscriptionStore) SaveWantedItems(db *gorm.DB, items []SubscriptionWantedItem) error {
	if len(items) == 0 {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		for i := range items {
			if items[i].ID == 0 {
				if err := tx.Create(&items[i]).Error; err != nil {
					return err
				}
			} else {
				if err := tx.Save(&items[i]).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ClaimWantedItems atomically claims wanted items whose status is in allowedStatuses,
// preventing passive and active schedulers from double-dispatching the same unit.
func (s *SubscriptionStore) ClaimWantedItems(db *gorm.DB, ids []uint, allowedStatuses []string, nextStatus string) ([]uint, error) {
	if len(ids) == 0 || len(allowedStatuses) == 0 {
		return nil, nil
	}
	claimed := make([]uint, 0, len(ids))
	err := db.Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		for _, id := range ids {
			res := tx.Model(&SubscriptionWantedItem{}).
				Where("id = ? AND in_scope = ? AND status IN ?", id, true, allowedStatuses).
				Updates(map[string]any{
					"status":     nextStatus,
					"updated_at": now,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 1 {
				claimed = append(claimed, id)
			}
		}
		return nil
	})
	return claimed, err
}

// ---- Candidates ----

func (s *SubscriptionStore) UpsertCandidate(db *gorm.DB, c *ResourceCandidate) (*ResourceCandidate, error) {
	var existing ResourceCandidate
	err := db.Where("fingerprint = ?", c.Fingerprint).First(&existing).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if c.ObservedAt.IsZero() {
			c.ObservedAt = time.Now().UTC()
		}
		if c.LastSeenAt.IsZero() {
			c.LastSeenAt = c.ObservedAt
		}
		if err := db.Create(c).Error; err != nil {
			return nil, err
		}
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	c.ID = existing.ID
	c.CreatedAt = existing.CreatedAt
	// Preserve first observation time so release prediction never leaks future info.
	c.ObservedAt = existing.ObservedAt
	// Preserve previously hydrated metadata (e.g. from detail-page verification) when a later RSS poll lacks it.
	if c.DownloadFactor == nil && existing.DownloadFactor != nil {
		c.DownloadFactor = existing.DownloadFactor
	}
	if c.HitAndRun == nil && existing.HitAndRun != nil {
		c.HitAndRun = existing.HitAndRun
	}
	if c.Seeders == nil && existing.Seeders != nil {
		c.Seeders = existing.Seeders
	}
	if c.Leechers == nil && existing.Leechers != nil {
		c.Leechers = existing.Leechers
	}
	if c.DetailURL == "" && existing.DetailURL != "" {
		c.DetailURL = existing.DetailURL
	}
	if c.IMDbID == "" && existing.IMDbID != "" {
		c.IMDbID = existing.IMDbID
	}
	if c.DoubanID == "" && existing.DoubanID != "" {
		c.DoubanID = existing.DoubanID
	}
	// Preserve previously unlocked share/offline links when a subsequent search omits DownloadURL.
	if c.DownloadURL == "" && existing.DownloadURL != "" {
		c.DownloadURL = existing.DownloadURL
		if c.ReceiveCode == "" {
			c.ReceiveCode = existing.ReceiveCode
		}
		if c.ED2K == "" {
			c.ED2K = existing.ED2K
		}
		c.RequiresUnlock = false
		c.UnlockCost = 0
	}
	if c.LastSeenAt.IsZero() {
		c.LastSeenAt = time.Now().UTC()
	}
	if err := db.Save(c).Error; err != nil {
		return nil, err
	}
	return c, nil
}

func (s *SubscriptionStore) ListCandidates(db *gorm.DB, query string, sourceKind string, tmdbID int, limit int) ([]ResourceCandidate, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var items []ResourceCandidate
	q := db.Model(&ResourceCandidate{})
	if k := strings.TrimSpace(sourceKind); k != "" && k != "all" {
		q = q.Where("source_kind = ?", k)
	}
	if tmdbID > 0 {
		q = q.Where("tmdb_id = ?", tmdbID)
	}
	if kw := strings.TrimSpace(query); kw != "" {
		like := "%" + kw + "%"
		q = q.Where("title LIKE ? OR subtitle LIKE ? OR provider LIKE ?", like, like, like)
	}
	err := q.Order("last_seen_at DESC, id DESC").Limit(limit).Find(&items).Error
	return items, err
}

// ---- Activities (with 24h folding & automatic last_activity_at advancement) ----

const activityFoldWindow = 24 * time.Hour

func (s *SubscriptionStore) RecordActivity(db *gorm.DB, act *SubscriptionActivity) error {
	return db.Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		if act.RepeatCount <= 0 {
			act.RepeatCount = 1
		}
		if act.DedupeKey != "" {
			var existing SubscriptionActivity
			cutoff := now.Add(-activityFoldWindow)
			err := tx.Where("subscription_id = ? AND dedupe_key = ? AND updated_at >= ?", act.SubscriptionID, act.DedupeKey, cutoff).
				Order("updated_at DESC").First(&existing).Error
			if err == nil {
				existing.RepeatCount++
				existing.Summary = act.Summary
				if act.DetailsJSON != "" {
					existing.DetailsJSON = act.DetailsJSON
				}
				existing.UpdatedAt = now
				if err := tx.Save(&existing).Error; err != nil {
					return err
				}
				act.ID = existing.ID
				act.RepeatCount = existing.RepeatCount
				return tx.Model(&Subscription{}).Where("id = ?", act.SubscriptionID).
					Update("last_activity_at", now).Error
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}

		act.CreatedAt = now
		act.UpdatedAt = now
		if err := tx.Create(act).Error; err != nil {
			return err
		}
		return tx.Model(&Subscription{}).Where("id = ?", act.SubscriptionID).
			Update("last_activity_at", now).Error
	})
}

func (s *SubscriptionStore) ListActivities(db *gorm.DB, subscriptionID uint, limit, offset int) ([]SubscriptionActivity, int64, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var total int64
	q := db.Model(&SubscriptionActivity{}).Where("subscription_id = ?", subscriptionID)
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var items []SubscriptionActivity
	err := q.Order("updated_at DESC, id DESC").Limit(limit).Offset(offset).Find(&items).Error
	return items, total, err
}

// ---- Notices ----

func (s *SubscriptionStore) ListActiveNotices(db *gorm.DB, scopePrefix string) ([]SubscriptionNotice, error) {
	var items []SubscriptionNotice
	q := db.Where("status = ?", NoticeStatusActive)
	if scopePrefix != "" {
		q = q.Where("scope LIKE ?", scopePrefix+"%")
	}
	err := q.Order("updated_at DESC").Find(&items).Error
	return items, err
}

func (s *SubscriptionStore) UpsertNotice(db *gorm.DB, notice *SubscriptionNotice) error {
	now := time.Now().UTC()
	notice.UpdatedAt = now
	return db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "dedupe_key"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"scope", "severity", "status", "target_id", "payload_json", "updated_at",
		}),
	}).Create(notice).Error
}

// ---- Attempts & Scheduling Queries ----

func (s *SubscriptionStore) CreateAttempt(db *gorm.DB, att *SubscriptionAttempt) error {
	return db.Create(att).Error
}

func (s *SubscriptionStore) SaveAttempt(db *gorm.DB, att *SubscriptionAttempt) error {
	return db.Save(att).Error
}

func (s *SubscriptionStore) GetAttempt(db *gorm.DB, id uint) (*SubscriptionAttempt, error) {
	var att SubscriptionAttempt
	if err := db.First(&att, id).Error; err != nil {
		return nil, err
	}
	return &att, nil
}

func (s *SubscriptionStore) ListAttemptsBySubscription(db *gorm.DB, subscriptionID uint, limit int) ([]SubscriptionAttempt, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var items []SubscriptionAttempt
	err := db.Where("subscription_id = ?", subscriptionID).
		Order("created_at DESC, id DESC").Limit(limit).Find(&items).Error
	return items, err
}

func (s *SubscriptionStore) ListActiveAttemptsByMethod(db *gorm.DB, deliveryMethod string) ([]SubscriptionAttempt, error) {
	var items []SubscriptionAttempt
	q := db.Where("status IN ?", []string{AttemptStatusSubmitting, AttemptStatusActive})
	if deliveryMethod != "" {
		q = q.Where("delivery_method = ?", deliveryMethod)
	}
	err := q.Order("created_at ASC").Find(&items).Error
	return items, err
}

func (s *SubscriptionStore) ListAttemptsByStatuses(db *gorm.DB, deliveryMethod string, statuses []string) ([]SubscriptionAttempt, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	var items []SubscriptionAttempt
	q := db.Where("status IN ?", statuses)
	if deliveryMethod != "" {
		q = q.Where("delivery_method = ?", deliveryMethod)
	}
	err := q.Order("created_at ASC").Find(&items).Error
	return items, err
}

func (s *SubscriptionStore) FindOwnedPackAttempt(db *gorm.DB, subscriptionID uint, infoHash string) (*SubscriptionAttempt, error) {
	hash := strings.ToLower(strings.TrimSpace(infoHash))
	if hash == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var att SubscriptionAttempt
	err := db.Where(
		"subscription_id = ? AND delivery_method = ? AND owned_by_hexgate = ? AND LOWER(info_hash) = ? AND status IN ?",
		subscriptionID,
		"pt_upload",
		true,
		hash,
		[]string{AttemptStatusActive, AttemptStatusCompleted, AttemptStatusImported, AttemptStatusRetained, AttemptStatusCleanupPending},
	).Order("id DESC").First(&att).Error
	if err != nil {
		return nil, err
	}
	return &att, nil
}

// FindActiveAttemptByHash finds any in-flight or active PT attempt for the same subscription and info_hash
// regardless of owned_by_hexgate, preventing duplicate submissions and redundant attempts.
func (s *SubscriptionStore) FindActiveAttemptByHash(db *gorm.DB, subscriptionID uint, infoHash string) (*SubscriptionAttempt, error) {
	hash := strings.ToLower(strings.TrimSpace(infoHash))
	if hash == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var att SubscriptionAttempt
	err := db.Where(
		"subscription_id = ? AND delivery_method = ? AND LOWER(info_hash) = ? AND status IN ?",
		subscriptionID,
		"pt_upload",
		hash,
		[]string{AttemptStatusSubmitting, AttemptStatusActive, AttemptStatusTrial, AttemptStatusReplacementPending, AttemptStatusUploading},
	).Order("id DESC").First(&att).Error
	if err != nil {
		return nil, err
	}
	return &att, nil
}

func (s *SubscriptionStore) ResolveNoticeByDedupeKey(db *gorm.DB, dedupeKey string) error {
	if strings.TrimSpace(dedupeKey) == "" {
		return nil
	}
	return db.Model(&SubscriptionNotice{}).
		Where("dedupe_key = ? AND status = ?", dedupeKey, NoticeStatusActive).
		Updates(map[string]any{
			"status":     NoticeStatusResolved,
			"updated_at": time.Now().UTC(),
		}).Error
}

func (s *SubscriptionStore) IsCandidateBlacklisted(db *gorm.DB, subscriptionID uint, fingerprint string) (bool, error) {
	if fingerprint == "" {
		return false, nil
	}
	var count int64
	err := db.Model(&SubscriptionAttempt{}).
		Where("subscription_id = ? AND candidate_fingerprint = ? AND blacklisted = ?", subscriptionID, fingerprint, true).
		Count(&count).Error
	return count > 0, err
}

func (s *SubscriptionStore) GetCandidateByID(db *gorm.DB, id uint) (*ResourceCandidate, error) {
	var c ResourceCandidate
	if err := db.First(&c, id).Error; err != nil {
		return nil, err
	}
	return &c, nil
}

type MediaCandidateFilter struct {
	TMDBID   int
	IMDbID   string
	DoubanID string
	Titles   []string
	Now      time.Time
}

func compactCandidateSQLKeyword(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	replacer := strings.NewReplacer(".", "", "_", "", "-", "", ":", "", "：", "", "/", "", " ", "", "\t", "")
	return replacer.Replace(s)
}

func containsCJKRunes(s string) bool {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}

func escapeSQLLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func (s *SubscriptionStore) ListRecentCandidates(db *gorm.DB, limit int) ([]ResourceCandidate, error) {
	if limit <= 0 {
		limit = 500
	}
	if limit > 5000 {
		limit = 5000
	}
	var items []ResourceCandidate
	err := db.Order("last_seen_at DESC, id DESC").Limit(limit).Find(&items).Error
	return items, err
}

// ListCandidatesForMedia queries unexpired candidates matching the media's IDs or normalized titles/aliases
// across the entire candidate pool, merged with recent candidates so high-volume feeds never crowd out matches.
func (s *SubscriptionStore) ListCandidatesForMedia(db *gorm.DB, filter MediaCandidateFilter, limit int) ([]ResourceCandidate, error) {
	if limit <= 0 {
		limit = 1000
	}
	if limit > 5000 {
		limit = 5000
	}

	const recentSafetyLimit = 300
	base := func() *gorm.DB {
		q := db.Model(&ResourceCandidate{})
		if !filter.Now.IsZero() {
			q = q.Where("expires_at IS NULL OR expires_at > ?", filter.Now)
		}
		return q
	}

	tmdbCol := db.NamingStrategy.ColumnName("", "TMDBID")
	imdbCol := db.NamingStrategy.ColumnName("", "IMDbID")
	doubanCol := db.NamingStrategy.ColumnName("", "DoubanID")

	var conds []string
	var args []any
	if filter.TMDBID > 0 {
		conds = append(conds, tmdbCol+" = ?")
		args = append(args, filter.TMDBID)
	}
	if imdb := strings.ToLower(strings.TrimSpace(filter.IMDbID)); imdb != "" {
		conds = append(conds, "LOWER("+imdbCol+") = ?")
		args = append(args, imdb)
	}
	if douban := strings.TrimSpace(filter.DoubanID); douban != "" {
		conds = append(conds, doubanCol+" = ?")
		args = append(args, douban)
	}

	const compactTitleExpr = "REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(LOWER(title), '.', ''), '_', ''), '-', ''), ':', ''), '：', ''), '/', ''), ' ', '')"
	const compactSubExpr = "REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(LOWER(subtitle), '.', ''), '_', ''), '-', ''), ':', ''), '：', ''), '/', ''), ' ', '')"
	seenKW := map[string]struct{}{}
	for _, rawTitle := range filter.Titles {
		kw := compactCandidateSQLKeyword(rawTitle)
		if kw == "" {
			continue
		}
		runeLen := len([]rune(kw))
		if containsCJKRunes(kw) {
			if runeLen < 2 {
				continue
			}
		} else if runeLen < 4 {
			continue
		}
		if _, dup := seenKW[kw]; dup {
			continue
		}
		seenKW[kw] = struct{}{}
		pattern := "%" + escapeSQLLike(kw) + "%"
		conds = append(conds, compactTitleExpr+` LIKE ? ESCAPE '\'`, compactSubExpr+` LIKE ? ESCAPE '\'`)
		args = append(args, pattern, pattern)
	}

	var matched []ResourceCandidate
	if len(conds) > 0 {
		if err := base().Where("("+strings.Join(conds, " OR ")+")", args...).
			Order("last_seen_at DESC, id DESC").
			Limit(limit).
			Find(&matched).Error; err != nil {
			return nil, err
		}
	}

	var recent []ResourceCandidate
	recentCap := recentSafetyLimit
	if len(conds) == 0 {
		recentCap = limit
	}
	if err := base().Order("last_seen_at DESC, id DESC").Limit(recentCap).Find(&recent).Error; err != nil {
		if len(matched) > 0 {
			return matched, nil
		}
		return nil, err
	}

	if len(matched) == 0 {
		return recent, nil
	}
	seenID := make(map[uint]struct{}, len(matched)+len(recent))
	out := make([]ResourceCandidate, 0, len(matched)+len(recent))
	for _, c := range matched {
		seenID[c.ID] = struct{}{}
		out = append(out, c)
	}
	for _, c := range recent {
		if _, ok := seenID[c.ID]; ok {
			continue
		}
		seenID[c.ID] = struct{}{}
		out = append(out, c)
	}
	return out, nil
}

func (s *SubscriptionStore) ListWantedByStatus(db *gorm.DB, status string, limit int) ([]SubscriptionWantedItem, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var items []SubscriptionWantedItem
	err := db.Where("in_scope = ? AND status = ?", true, status).
		Order("updated_at ASC, id ASC").Limit(limit).Find(&items).Error
	return items, err
}

func (s *SubscriptionStore) ListUpgradeEnabledSubscriptions(db *gorm.DB) ([]Subscription, error) {
	var subs []Subscription
	err := db.Where("upgrade_enabled = ? AND status IN ?", true, []string{SubscriptionStatusActive, SubscriptionStatusCompleted}).
		Order("last_activity_at DESC, id DESC").Find(&subs).Error
	return subs, err
}

// ListDueSubscriptionIDs returns active subscription IDs having at least one in-scope
// wanted/waiting/awaiting_subtitles item whose next_search_at is due.
func (s *SubscriptionStore) ListDueSubscriptionIDs(db *gorm.DB, now time.Time, limit int) ([]uint, error) {
	if limit <= 0 {
		limit = 3
	}
	var ids []uint
	err := db.Table("subscription_wanted_items AS w").
		Select("DISTINCT w.subscription_id").
		Joins("JOIN subscriptions AS s ON s.id = w.subscription_id").
		Where("s.status = ? AND w.in_scope = ? AND w.status IN ? AND (w.next_search_at IS NULL OR w.next_search_at <= ?)",
			SubscriptionStatusActive,
			true,
			[]string{WantedStatusWanted, WantedStatusWaiting, WantedStatusAwaitingSubtitles},
			now,
		).
		Order("s.last_activity_at ASC, w.subscription_id ASC").
		Limit(limit).
		Pluck("w.subscription_id", &ids).Error
	return ids, err
}
