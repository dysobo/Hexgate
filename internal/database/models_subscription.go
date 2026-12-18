package database

import "time"

const (
	SubscriptionStatusActive    = "active"
	SubscriptionStatusPaused    = "paused"
	SubscriptionStatusCompleted = "completed"

	SelectionModeSmart = "smart"
	SelectionModeRule  = "rule"

	WantedStatusWanted            = "wanted"
	WantedStatusWaiting           = "waiting"
	WantedStatusAwaitingSubtitles = "awaiting_subtitles"
	WantedStatusGrabbed           = "grabbed"
	WantedStatusDownloading       = "downloading"
	WantedStatusUploading         = "uploading"
	WantedStatusOrganizing        = "organizing"
	WantedStatusFulfilled         = "fulfilled"
	WantedStatusFailed            = "failed"

	AttemptStatusSubmitting         = "submitting"
	AttemptStatusActive             = "active"
	AttemptStatusReplacementPending = "replacement_pending"
	AttemptStatusTrial              = "trial"
	AttemptStatusCleanupPending     = "cleanup_pending"
	AttemptStatusSuperseded         = "superseded"
	AttemptStatusRetained           = "retained"
	AttemptStatusCompleted          = "completed"
	AttemptStatusUploading          = "uploading"
	AttemptStatusImported           = "imported"
	AttemptStatusFailed             = "failed"
	AttemptStatusCancelled          = "cancelled"

	NoticeStatusActive   = "active"
	NoticeStatusResolved = "resolved"
)

// MediaItem stores the minimal TMDB-anchored identity closure needed for
// subscription matching, release-schedule tracking, and on-demand twin checks.
type MediaItem struct {
	ID                  uint   `gorm:"primaryKey" json:"id"`
	Kind                string `gorm:"size:16;not null;uniqueIndex:uniq_media_item_kind_tmdb" json:"kind"`
	TMDBID              int    `gorm:"not null;uniqueIndex:uniq_media_item_kind_tmdb" json:"tmdb_id"`
	IMDbID              string `gorm:"size:32;index:idx_media_items_imdb" json:"imdb_id"`
	DoubanID            string `gorm:"size:32;index:idx_media_items_douban" json:"douban_id"`
	Title               string `gorm:"size:512;not null" json:"title"`
	OriginalTitle       string `gorm:"size:512" json:"original_title"`
	Year                int    `json:"year"`
	OriginalLanguage    string `gorm:"size:16" json:"original_language"`
	OriginCountriesJSON string `gorm:"type:text" json:"origin_countries_json"`
	GenreIDsJSON        string `gorm:"type:text" json:"genre_ids_json"`
	StudiosJSON         string `gorm:"type:text" json:"studios_json"`
	AliasesJSON         string `gorm:"type:text" json:"aliases_json"`
	// IdentityTwinsJSON uses three-state semantics:
	// nil = not probed yet; "[]" = probed with no twins; "[...]" = same-title same-year twins.
	IdentityTwinsJSON   *string    `gorm:"type:text" json:"identity_twins_json"`
	Status              string     `gorm:"size:64" json:"status"`
	ReleaseDate         string     `gorm:"size:32" json:"release_date"`
	PosterPath          string     `gorm:"size:512" json:"poster_path"`
	BackdropPath        string     `gorm:"size:512" json:"backdrop_path"`
	MetadataRefreshedAt *time.Time `json:"metadata_refreshed_at"`
	NextRefreshAt       *time.Time `gorm:"index:idx_media_items_next_refresh" json:"next_refresh_at"`
	CreatedAt           time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt           time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (MediaItem) TableName() string { return "media_items" }

// MediaSeason stores season title (used for alias+season-name matching on variety shows)
// and per-episode air dates.
type MediaSeason struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	MediaItemID  uint      `gorm:"not null;uniqueIndex:uniq_media_season_item_num" json:"media_item_id"`
	SeasonNumber int       `gorm:"not null;uniqueIndex:uniq_media_season_item_num" json:"season_number"`
	Name         string    `gorm:"size:256" json:"name"`
	AirDate      string    `gorm:"size:32" json:"air_date"`
	EpisodeCount int       `json:"episode_count"`
	EpisodesJSON string    `gorm:"type:text" json:"episodes_json"`
	CreatedAt    time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt    time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (MediaSeason) TableName() string { return "media_seasons" }

// SubscriptionRuleSet defines a scoped quality/source/upgrade rule set.
type SubscriptionRuleSet struct {
	ID                uint      `gorm:"primaryKey" json:"id"`
	Name              string    `gorm:"size:128;not null;uniqueIndex:uniq_subscription_rule_set_name" json:"name"`
	IsDefault         bool      `gorm:"index:idx_subscription_rule_sets_default" json:"is_default"`
	Priority          int       `gorm:"index:idx_subscription_rule_sets_priority" json:"priority"`
	MatchRulesJSON    string    `gorm:"type:text" json:"match_rules_json"`
	SpecJSON          string    `gorm:"type:text" json:"spec_json"`
	UpgradeEnabled    bool      `json:"upgrade_enabled"`
	UpgradeLadderJSON string    `gorm:"type:text" json:"upgrade_ladder_json"`
	CutoffJSON        string    `gorm:"type:text" json:"cutoff_json"`
	CreatedAt         time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt         time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (SubscriptionRuleSet) TableName() string { return "subscription_rule_sets" }

// SmartSubscriptionMemory is a singleton (ID=1) storing transparent user preferences
// and learned habits with optimistic locking via Revision.
type SmartSubscriptionMemory struct {
	ID                     uint      `gorm:"primaryKey" json:"id"`
	WatchableLanguagesJSON string    `gorm:"type:text" json:"watchable_languages_json"`
	DefaultsJSON           string    `gorm:"type:text" json:"defaults_json"`
	HabitsJSON             string    `gorm:"type:text" json:"habits_json"`
	Revision               int64     `gorm:"not null;default:1" json:"revision"`
	CreatedAt              time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt              time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (SmartSubscriptionMemory) TableName() string { return "smart_subscription_memory" }

// Subscription defines the expected unit set E and delivery routing for one MediaItem.
type Subscription struct {
	ID                  uint      `gorm:"primaryKey" json:"id"`
	MediaItemID         uint      `gorm:"not null;uniqueIndex:uniq_subscription_media_item" json:"media_item_id"`
	Status              string    `gorm:"size:32;not null;default:active;index:idx_subscriptions_status" json:"status"`
	SelectionMode       string    `gorm:"size:16;not null;default:smart" json:"selection_mode"`
	RuleSetID           *uint     `gorm:"index:idx_subscriptions_rule_set" json:"rule_set_id"`
	SmartPolicyJSON     string    `gorm:"type:text" json:"smart_policy_json"`
	SeasonsJSON         string    `gorm:"type:text" json:"seasons_json"`
	FollowFuture        bool      `json:"follow_future"`
	EpisodeCapsJSON     string    `gorm:"type:text" json:"episode_caps_json"`
	EpisodeFloorsJSON   string    `gorm:"type:text" json:"episode_floors_json"`
	EpisodeEvidenceJSON string    `gorm:"type:text" json:"episode_evidence_json"`
	TargetStorageID     string    `gorm:"size:128;index:idx_subscriptions_target_storage" json:"target_storage_id"`
	PlaybackStorageID   string    `gorm:"size:128" json:"playback_storage_id"`
	OrganizerTaskIndex  *int      `json:"organizer_task_index"`
	StrmTaskIndexesJSON string    `gorm:"type:text" json:"strm_task_indexes_json"`
	DeliveryOrderJSON   string    `gorm:"type:text" json:"delivery_order_json"`
	UpgradeEnabled      bool      `json:"upgrade_enabled"`
	PinnedSharesJSON    string    `gorm:"type:text" json:"pinned_shares_json"`
	SourceIDsJSON       string    `gorm:"type:text" json:"source_ids_json"`
	DownloaderID        string    `gorm:"size:128" json:"downloader_id"`
	LastActivityAt      time.Time `gorm:"index:idx_subscriptions_last_activity" json:"last_activity_at"`
	CreatedBy           string    `gorm:"size:64" json:"created_by"`
	Origin              string    `gorm:"size:64" json:"origin"`
	CreatedAt           time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt           time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (Subscription) TableName() string { return "subscriptions" }

// SubscriptionWantedItem is the atomic scheduling unit (movie=S0E0, tv=SxxExx).
type SubscriptionWantedItem struct {
	ID                 uint       `gorm:"primaryKey" json:"id"`
	SubscriptionID     uint       `gorm:"not null;uniqueIndex:uniq_wanted_sub_season_ep;index:idx_wanted_sub_scope_status" json:"subscription_id"`
	MediaItemID        uint       `gorm:"not null;index:idx_wanted_media_item" json:"media_item_id"`
	Kind               string     `gorm:"size:16;not null" json:"kind"`
	SeasonNumber       int        `gorm:"not null;uniqueIndex:uniq_wanted_sub_season_ep" json:"season_number"`
	EpisodeNumber      int        `gorm:"not null;uniqueIndex:uniq_wanted_sub_season_ep" json:"episode_number"`
	InScope            bool       `gorm:"not null;default:true;index:idx_wanted_sub_scope_status;index:idx_wanted_due_search" json:"in_scope"`
	AirDate            string     `gorm:"size:32" json:"air_date"`
	Status             string     `gorm:"size:32;not null;default:wanted;index:idx_wanted_sub_scope_status;index:idx_wanted_due_search" json:"status"`
	SelectionStateJSON string     `gorm:"type:text" json:"selection_state_json"`
	NextSearchAt       *time.Time `gorm:"index:idx_wanted_due_search" json:"next_search_at"`
	SearchAttempts     int        `json:"search_attempts"`
	// CurrentQualityJSON uses three-state full-key versioned snapshot semantics:
	// nil = not filled; "{}" = unidentifiable sentinel; non-empty = full-key QualitySnapshot with v.
	CurrentQualityJSON *string    `gorm:"type:text" json:"current_quality_json"`
	CurrentFilePath    string     `gorm:"size:1024" json:"current_file_path"`
	CurrentStorageID   string     `gorm:"size:128" json:"current_storage_id"`
	LockedSeriesKey    string     `gorm:"size:256" json:"locked_series_key"`
	ActiveAttemptID    *uint      `gorm:"index:idx_wanted_active_attempt" json:"active_attempt_id"`
	ActiveInfoHash     string     `gorm:"size:64;index:idx_wanted_active_hash" json:"active_info_hash"`
	PipelineJobID      *uint      `gorm:"index:idx_wanted_pipeline_job" json:"pipeline_job_id"`
	EmbySynced         bool       `json:"emby_synced"`
	GrabbedAt          *time.Time `json:"grabbed_at"`
	FulfilledAt        *time.Time `json:"fulfilled_at"`
	CreatedAt          time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt          time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (SubscriptionWantedItem) TableName() string { return "subscription_wanted_items" }

// ResourceCandidate is the unified candidate pool shared by HexPool, cloud share sources, and PT sources.
type ResourceCandidate struct {
	ID               uint       `gorm:"primaryKey" json:"id"`
	Fingerprint      string     `gorm:"size:128;not null;uniqueIndex:uniq_resource_candidate_fp" json:"fingerprint"`
	SourceInstanceID string     `gorm:"size:128;index:idx_candidates_source" json:"source_instance_id"`
	SourceKind       string     `gorm:"size:32;not null;index:idx_candidates_kind" json:"source_kind"`
	Provider         string     `gorm:"size:64;index:idx_candidates_provider" json:"provider"`
	Category         string     `gorm:"size:32" json:"category"`
	ExternalID       string     `gorm:"size:256" json:"external_id"`
	Title            string     `gorm:"size:512;not null" json:"title"`
	Subtitle         string     `gorm:"size:512" json:"subtitle"`
	DetailURL        string     `gorm:"size:1024" json:"detail_url"`
	DownloadURL      string     `gorm:"size:2048" json:"download_url"`
	ReceiveCode      string     `gorm:"size:64" json:"receive_code"`
	SHA1             string     `gorm:"size:64;index:idx_candidates_sha1" json:"sha1"`
	ED2K             string     `gorm:"size:2048" json:"ed2k"`
	InfoHash         string     `gorm:"size:64;index:idx_candidates_info_hash" json:"info_hash"`
	IMDbID           string     `gorm:"size:32;index:idx_candidates_imdb" json:"imdb_id"`
	DoubanID         string     `gorm:"size:32;index:idx_candidates_douban" json:"douban_id"`
	TMDBID           int        `gorm:"index:idx_candidates_tmdb" json:"tmdb_id"`
	SizeBytes        int64      `json:"size_bytes"`
	Seeders          *int       `json:"seeders"`
	Leechers         *int       `json:"leechers"`
	DownloadFactor   *float64   `json:"download_factor"`
	HitAndRun        *bool      `json:"hit_and_run"`
	RequiresUnlock   bool       `json:"requires_unlock"`
	UnlockCost       int        `json:"unlock_cost"`
	PublishedAt      *time.Time `gorm:"index:idx_candidates_published" json:"published_at"`
	ObservedAt       time.Time  `gorm:"index:idx_candidates_observed" json:"observed_at"`
	ParsedJSON       string     `gorm:"type:text" json:"parsed_json"`
	ParseVersion     int        `json:"parse_version"`
	LastSeenAt       time.Time  `json:"last_seen_at"`
	ExpiresAt        *time.Time `gorm:"index:idx_candidates_expires" json:"expires_at"`
	CreatedAt        time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt        time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (ResourceCandidate) TableName() string { return "resource_candidates" }

// SubscriptionAttempt tracks delivery attempts, pack extensions, parallel trial replacements, and blacklisting.
type SubscriptionAttempt struct {
	ID                   uint       `gorm:"primaryKey" json:"id"`
	SubscriptionID       uint       `gorm:"not null;index:idx_attempts_subscription" json:"subscription_id"`
	CandidateID          *uint      `gorm:"index:idx_attempts_candidate" json:"candidate_id"`
	CandidateFingerprint string     `gorm:"size:128;index:idx_attempts_fingerprint" json:"candidate_fingerprint"`
	UnitsJSON            string     `gorm:"type:text" json:"units_json"`
	DeliveryMethod       string     `gorm:"size:32;not null" json:"delivery_method"`
	OwnedByHexgate       bool       `json:"owned_by_hexgate"`
	TargetStorageID      string     `gorm:"size:128" json:"target_storage_id"`
	DownloaderID         string     `gorm:"size:128" json:"downloader_id"`
	InfoHash             string     `gorm:"size:64;index:idx_attempts_info_hash" json:"info_hash"`
	OfflineTaskID        string     `gorm:"size:128" json:"offline_task_id"`
	SavePath             string     `gorm:"size:1024" json:"save_path"`
	SelectedFilesJSON    string     `gorm:"type:text" json:"selected_files_json"`
	StageLocalPath       string     `gorm:"size:1024" json:"stage_local_path"`
	RemotePath           string     `gorm:"size:1024" json:"remote_path"`
	PipelineJobID        *uint      `gorm:"index:idx_attempts_pipeline" json:"pipeline_job_id"`
	Status               string     `gorm:"size:32;not null;index:idx_attempts_status" json:"status"`
	ReplacedAttemptID    *uint      `gorm:"index:idx_attempts_replaced" json:"replaced_attempt_id"`
	LastDownloadedBytes  int64      `json:"last_downloaded_bytes"`
	StalledSince         *time.Time `json:"stalled_since"`
	QualityJSON          string     `gorm:"type:text" json:"quality_json"`
	FailureReason        string     `gorm:"size:512" json:"failure_reason"`
	Blacklisted          bool       `gorm:"index:idx_attempts_blacklisted" json:"blacklisted"`
	CreatedAt            time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt            time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (SubscriptionAttempt) TableName() string { return "subscription_attempts" }

// SubscriptionActivity records explainable matching/waiting/delivery events with 24h folding support.
type SubscriptionActivity struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	SubscriptionID uint      `gorm:"not null;index:idx_activities_sub_created" json:"subscription_id"`
	WantedItemID   *uint     `gorm:"index:idx_activities_wanted" json:"wanted_item_id"`
	EventType      string    `gorm:"size:48;not null" json:"event_type"`
	DedupeKey      string    `gorm:"size:256;index:idx_activities_dedupe" json:"dedupe_key"`
	RepeatCount    int       `gorm:"not null;default:1" json:"repeat_count"`
	Summary        string    `gorm:"size:512;not null" json:"summary"`
	DetailsJSON    string    `gorm:"type:text" json:"details_json"`
	CreatedAt      time.Time `gorm:"autoCreateTime;index:idx_activities_sub_created" json:"created_at"`
	UpdatedAt      time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (SubscriptionActivity) TableName() string { return "subscription_activities" }

// SubscriptionNotice stores root-cause health alerts (used for directory-level landing_brake).
type SubscriptionNotice struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	DedupeKey   string    `gorm:"size:256;not null;uniqueIndex:uniq_subscription_notice_key" json:"dedupe_key"`
	Scope       string    `gorm:"size:64;not null;index:idx_notices_scope_status" json:"scope"`
	Severity    string    `gorm:"size:16;not null" json:"severity"`
	Status      string    `gorm:"size:16;not null;default:active;index:idx_notices_scope_status" json:"status"`
	TargetID    string    `gorm:"size:128" json:"target_id"`
	PayloadJSON string    `gorm:"type:text" json:"payload_json"`
	CreatedAt   time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt   time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (SubscriptionNotice) TableName() string { return "subscription_notices" }

const (
	ScheduleObligationStatusScheduled   = "scheduled"
	ScheduleObligationStatusRescheduled = "rescheduled"
	ScheduleObligationStatusAired       = "aired"
	ScheduleObligationStatusFulfilled   = "fulfilled"
	ScheduleObligationStatusCancelled   = "cancelled"

	MovieSearchPhasePendingRelease = "pending_release"
	MovieSearchPhaseReleaseWindow  = "release_window"
	MovieSearchPhaseActive         = "active"
	MovieSearchPhaseCompleted      = "completed"

	EpisodeClaimStatusActive    = "active"
	EpisodeClaimStatusFulfilled = "fulfilled"

	EpisodePlanStatusPlanned    = "planned"
	EpisodePlanStatusSkipped    = "skipped"
	EpisodePlanStatusOrganizing = "organizing"
	EpisodePlanStatusCompleted  = "completed"
	EpisodePlanStatusFailed     = "failed"
)

// SubscriptionScheduleObligation tracks per-episode air schedule obligations and
// records air-date reschedule history (old_air_at -> new_air_at) across refreshes.
type SubscriptionScheduleObligation struct {
	ID                    uint       `gorm:"primaryKey" json:"id"`
	SubscriptionID        uint       `gorm:"not null;uniqueIndex:uniq_sched_ob_sub_se;index:idx_sched_ob_sub" json:"subscription_id"`
	MediaItemID           uint       `gorm:"not null;index:idx_sched_ob_media" json:"media_item_id"`
	SeasonNumber          int        `gorm:"not null;uniqueIndex:uniq_sched_ob_sub_se" json:"season_number"`
	EpisodeNumber         int        `gorm:"not null;uniqueIndex:uniq_sched_ob_sub_se" json:"episode_number"`
	EpisodeName           string     `gorm:"size:256" json:"episode_name"`
	AirDate               string     `gorm:"size:32;index:idx_sched_ob_air_date" json:"air_date"`
	AirAt                 *time.Time `gorm:"index:idx_sched_ob_air_at" json:"air_at"`
	PreviousAirDate       string     `gorm:"size:32" json:"previous_air_date"`
	PreviousAirAt         *time.Time `json:"previous_air_at"`
	Platform              string     `gorm:"size:128" json:"platform"`
	Confidence            string     `gorm:"size:32;not null;default:tmdb" json:"confidence"`
	Status                string     `gorm:"size:32;not null;default:scheduled;index:idx_sched_ob_status" json:"status"`
	RescheduledCount      int        `gorm:"not null;default:0" json:"rescheduled_count"`
	RescheduleHistoryJSON string     `gorm:"type:text" json:"reschedule_history_json"`
	LastRescheduledAt     *time.Time `gorm:"index:idx_sched_ob_rescheduled" json:"last_rescheduled_at"`
	CreatedAt             time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt             time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (SubscriptionScheduleObligation) TableName() string {
	return "subscription_schedule_obligations"
}

// MovieSearchSchedule tracks phased search scheduling for movie subscriptions:
// pending_release -> release_window -> active -> completed.
type MovieSearchSchedule struct {
	ID                  uint       `gorm:"primaryKey" json:"id"`
	SubscriptionID      uint       `gorm:"not null;uniqueIndex:uniq_movie_search_sched_sub" json:"subscription_id"`
	MediaItemID         uint       `gorm:"not null;index:idx_movie_search_sched_media" json:"media_item_id"`
	ReleaseDate         string     `gorm:"size:32" json:"release_date"`
	PreviousReleaseDate string     `gorm:"size:32" json:"previous_release_date"`
	Phase               string     `gorm:"size:32;not null;default:pending_release;index:idx_movie_search_sched_phase" json:"phase"`
	GraceDays           int        `gorm:"not null;default:14" json:"grace_days"`
	NextSearchAt        *time.Time `gorm:"index:idx_movie_search_sched_next" json:"next_search_at"`
	LastSearchedAt      *time.Time `json:"last_searched_at"`
	SearchCount         int        `gorm:"not null;default:0" json:"search_count"`
	RescheduledCount    int        `gorm:"not null;default:0" json:"rescheduled_count"`
	LastRescheduledAt   *time.Time `json:"last_rescheduled_at"`
	CreatedAt           time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt           time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (MovieSearchSchedule) TableName() string { return "movie_search_schedules" }

// DownloadEpisodeClaim enforces a database-level UNIQUE(scope_key, episode) lock so
// concurrent multi-source dispatches (PT / TG / PanSou / HexPool / manual link) never
// grab the same episode simultaneously; automatically released on failure or expiry.
type DownloadEpisodeClaim struct {
	ID             uint       `gorm:"primaryKey" json:"id"`
	ScopeKey       string     `gorm:"size:128;not null;uniqueIndex:uniq_episode_claim_scope_ep;index:idx_episode_claim_scope" json:"scope_key"`
	Episode        int        `gorm:"not null;uniqueIndex:uniq_episode_claim_scope_ep" json:"episode"`
	SubscriptionID uint       `gorm:"index:idx_episode_claim_sub" json:"subscription_id"`
	WantedItemID   *uint      `gorm:"index:idx_episode_claim_wanted" json:"wanted_item_id"`
	AttemptID      *uint      `gorm:"index:idx_episode_claim_attempt" json:"attempt_id"`
	TaskID         string     `gorm:"size:128;index:idx_episode_claim_task" json:"task_id"`
	SourceType     string     `gorm:"size:32;not null" json:"source_type"`
	Owner          string     `gorm:"size:128" json:"owner"`
	Status         string     `gorm:"size:32;not null;default:active;index:idx_episode_claim_status" json:"status"`
	ExpiresAt      *time.Time `gorm:"index:idx_episode_claim_expires" json:"expires_at"`
	CreatedAt      time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt      time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (DownloadEpisodeClaim) TableName() string { return "download_episode_claims" }

// DownloadEpisodePlan stores the 3-coordinate per-file organizer mapping
// (source -> library -> canonical) plus selection state and split-package detection.
type DownloadEpisodePlan struct {
	ID                   uint      `gorm:"primaryKey" json:"id"`
	PlanKey              string    `gorm:"size:128;not null;uniqueIndex:uniq_episode_plan_key_file;index:idx_episode_plan_key" json:"plan_key"`
	SubscriptionID       *uint     `gorm:"index:idx_episode_plan_sub" json:"subscription_id"`
	AttemptID            *uint     `gorm:"index:idx_episode_plan_attempt" json:"attempt_id"`
	PipelineJobID        *uint     `gorm:"index:idx_episode_plan_pipeline" json:"pipeline_job_id"`
	OrganizerRecordID    *uint     `gorm:"index:idx_episode_plan_record" json:"organizer_record_id"`
	TMDBID               int       `gorm:"index:idx_episode_plan_tmdb" json:"tmdb_id"`
	MediaType            string    `gorm:"size:16;not null;default:tv" json:"media_type"`
	MediaTitle           string    `gorm:"size:256" json:"media_title"`
	FileIndex            int       `json:"file_index"`
	FilePath             string    `gorm:"size:1024;not null;uniqueIndex:uniq_episode_plan_key_file" json:"file_path"`
	FileSize             int64     `json:"file_size"`
	SourceSeason         int       `json:"source_season"`
	SourceEpisode        int       `json:"source_episode"`
	LibrarySeason        int       `json:"library_season"`
	LibraryEpisode       int       `json:"library_episode"`
	CanonicalSeason      int       `json:"canonical_season"`
	CanonicalEpisode     int       `json:"canonical_episode"`
	Selected             bool      `gorm:"not null;default:true" json:"selected"`
	OrganizeStatus       string    `gorm:"size:32;not null;default:planned;index:idx_episode_plan_status" json:"organize_status"`
	TargetPath           string    `gorm:"size:1024" json:"target_path"`
	SplitPackageDetected bool      `gorm:"not null;default:false" json:"split_package_detected"`
	SplitPackageReason   string    `gorm:"size:256" json:"split_package_reason"`
	Note                 string    `gorm:"size:512" json:"note"`
	CreatedAt            time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt            time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (DownloadEpisodePlan) TableName() string { return "download_episode_plans" }
