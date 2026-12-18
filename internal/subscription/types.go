package subscription

import (
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/subscription/matcher"
)

// DefaultDeliveryOrder prefers free public cloud shares first, then falls back to private
// HexPool assist, then paid lazy-unlock cloud shares (e.g. Dian115 points), before offline/PT.
var DefaultDeliveryOrder = []string{
	"cloud_share",
	"hexpool_rapid",
	"cloud_offline",
	"pt_upload",
}

type EpisodeSchedule struct {
	Number  int    `json:"number"`
	Name    string `json:"name"`
	AirDate string `json:"air_date"`
}

// EpisodeCap defines an optional per-season tracking window [Start, End] (End=nil means open-ended).
type EpisodeCap struct {
	Start int  `json:"start"`
	End   *int `json:"end,omitempty"`
}

func (c EpisodeCap) Covers(ep int) bool {
	start := c.Start
	if start <= 0 {
		start = 1
	}
	if ep < start {
		return false
	}
	if c.End != nil && ep > *c.End {
		return false
	}
	return true
}

// EpisodeEvidence records observed episode counts exceeding TMDB metadata (e.g., domestic dramas).
type EpisodeEvidence struct {
	SiteEpisode  int    `json:"site_episode,omitempty"`
	SiteTitle    string `json:"site_title,omitempty"`
	DoubanCount  int    `json:"douban_count,omitempty"`
	DismissedAt  string `json:"dismissed_at,omitempty"`
	DismissedMax int    `json:"dismissed_max,omitempty"`
}

// EpisodeHint is a pending user prompt saying a season has more episodes than TMDB knows.
type EpisodeHint struct {
	SeasonNumber int    `json:"season_number"`
	KnownCount   int    `json:"known_count"`
	Floor        int    `json:"floor,omitempty"`
	Suggested    int    `json:"suggested"`
	SiteEpisode  int    `json:"site_episode,omitempty"`
	SiteTitle    string `json:"site_title,omitempty"`
	DoubanCount  int    `json:"douban_count,omitempty"`
}

// PinnedShare binds a long-running share link (plus backups) to a subscription for L1 tracking.
type PinnedShare struct {
	URL           string `json:"url"`
	ReceiveCode   string `json:"receive_code,omitempty"`
	Provider      string `json:"provider,omitempty"` // "115"|"quark"|"123"|...
	Status        string `json:"status,omitempty"`   // "active"|"backup"|"expired"
	LastCheckedAt string `json:"last_checked_at,omitempty"`
	LastFileCount int    `json:"last_file_count,omitempty"`
}

// IdentityTwin records a same-title same-year movie twin discovered on demand.
type IdentityTwin struct {
	TMDBID        int    `json:"tmdb_id"`
	Title         string `json:"title"`
	OriginalTitle string `json:"original_title,omitempty"`
	Year          int    `json:"year"`
}

// SmartHabit stores a single user-visible learned preference in SmartSubscriptionMemory.
type SmartHabit struct {
	ID         string `json:"id"`
	ScopeLabel string `json:"scope_label"`
	Kind       string `json:"kind,omitempty"`
	Country    string `json:"country,omitempty"`
	GenreID    int    `json:"genre_id,omitempty"`
	Resolution string `json:"resolution,omitempty"`
	SourceTier string `json:"source_tier,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

// SmartMemoryView is the JSON payload for GET/PATCH /api/subscriptions/smart-memory.
type SmartMemoryView struct {
	WatchableLanguages []string            `json:"watchable_languages"`
	Defaults           matcher.SmartPolicy `json:"defaults"`
	Habits             []SmartHabit        `json:"habits"`
	Revision           int64               `json:"revision"`
}

// RuleSetView is the JSON payload for rule set CRUD endpoints.
type RuleSetView struct {
	ID             uint                `json:"id"`
	Name           string              `json:"name"`
	IsDefault      bool                `json:"is_default"`
	Priority       int                 `json:"priority"`
	Scope          matcher.RuleScope   `json:"scope"`
	Spec           matcher.RuleSetSpec `json:"spec"`
	UpgradeEnabled bool                `json:"upgrade_enabled"`
	UpgradeLadder  []string            `json:"upgrade_ladder"`
	UpdatedAt      time.Time           `json:"updated_at"`
}

// DiscoverCard combines TMDB/Douban search results with local Hexgate subscription & Emby status.
type DiscoverCard struct {
	Kind              string   `json:"kind"`
	TMDBID            int      `json:"tmdb_id"`
	DoubanID          string   `json:"douban_id,omitempty"`
	Title             string   `json:"title"`
	OriginalTitle     string   `json:"original_title,omitempty"`
	Year              int      `json:"year"`
	ReleaseDate       string   `json:"release_date,omitempty"`
	Overview          string   `json:"overview,omitempty"`
	PosterPath        string   `json:"poster_path,omitempty"`
	OriginalLanguage  string   `json:"original_language,omitempty"`
	OriginCountries   []string `json:"origin_countries,omitempty"`
	GenreIDs          []int    `json:"genre_ids,omitempty"`
	VoteAverage       float64  `json:"vote_average,omitempty"`
	Subscribed        bool     `json:"subscribed"`
	SubscriptionID    uint     `json:"subscription_id,omitempty"`
	SubscriptionState string   `json:"subscription_state,omitempty"`
	EmbyEpisodeCount  int      `json:"emby_episode_count,omitempty"`
}

// PrepareSeasonSummary describes one season in /api/subscriptions/prepare.
type PrepareSeasonSummary struct {
	SeasonNumber int    `json:"season_number"`
	Name         string `json:"name"`
	AirDate      string `json:"air_date,omitempty"`
	EpisodeCount int    `json:"episode_count"`
	AiredCount   int    `json:"aired_count"`
	EmbyOwned    int    `json:"emby_owned"`
}

// PrepareSourceOption describes one enabled subscription source selectable during preflight or editing.
type PrepareSourceOption struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	PluginType   string   `json:"plugin_type"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// PrepareSubscriptionResult returns everything the Create Subscription modal needs.
type PrepareSubscriptionResult struct {
	Kind                 string                 `json:"kind"`
	TMDBID               int                    `json:"tmdb_id"`
	Title                string                 `json:"title"`
	OriginalTitle        string                 `json:"original_title,omitempty"`
	Year                 int                    `json:"year"`
	OriginalLanguage     string                 `json:"original_language,omitempty"`
	OriginCountries      []string               `json:"origin_countries,omitempty"`
	GenreIDs             []int                  `json:"genre_ids,omitempty"`
	Status               string                 `json:"status,omitempty"`
	ReleaseDate          string                 `json:"release_date,omitempty"`
	PosterPath           string                 `json:"poster_path,omitempty"`
	ExistingSubscription uint                   `json:"existing_subscription_id,omitempty"`
	Seasons              []PrepareSeasonSummary `json:"seasons"`
	EmbyOwnedTotal       int                    `json:"emby_owned_total"`
	MatchedRuleSetID     uint                   `json:"matched_rule_set_id,omitempty"`
	MatchedRuleSetName   string                 `json:"matched_rule_set_name,omitempty"`
	SmartPolicy          matcher.SmartPolicy    `json:"smart_policy"`
	SmartExplanation     string                 `json:"smart_explanation"`
	DefaultStorageID     string                 `json:"default_storage_id"`
	DefaultDeliveryOrder []string               `json:"default_delivery_order"`
	AvailableSources     []PrepareSourceOption  `json:"available_sources,omitempty"`
}

type CreateSubscriptionRequest struct {
	Kind               string               `json:"kind"`
	TMDBID             int                  `json:"tmdb_id"`
	DoubanID           string               `json:"douban_id,omitempty"`
	SelectionMode      string               `json:"selection_mode"` // "smart" | "rule"
	RuleSetID          *uint                `json:"rule_set_id,omitempty"`
	SmartPolicy        *matcher.SmartPolicy `json:"smart_policy,omitempty"`
	Seasons            []int                `json:"seasons,omitempty"`
	FollowFuture       *bool                `json:"follow_future,omitempty"`
	EpisodeCaps        map[int]EpisodeCap   `json:"episode_caps,omitempty"`
	TargetStorageID    string               `json:"target_storage_id,omitempty"`
	PlaybackStorageID  string               `json:"playback_storage_id,omitempty"`
	OrganizerTaskIndex *int                 `json:"organizer_task_index,omitempty"`
	StrmTaskIndexes    []int                `json:"strm_task_indexes,omitempty"`
	DeliveryOrder      []string             `json:"delivery_order,omitempty"`
	UpgradeEnabled     bool                 `json:"upgrade_enabled"`
	PinnedShares       []PinnedShare        `json:"pinned_shares,omitempty"`
	SourceIDs          []string             `json:"source_ids,omitempty"`
	DownloaderID       string               `json:"downloader_id,omitempty"`
	CreatedBy          string               `json:"created_by,omitempty"`
	Origin             string               `json:"origin,omitempty"`
}

type UpdateSubscriptionRequest struct {
	SelectionMode      *string              `json:"selection_mode,omitempty"`
	RuleSetID          *uint                `json:"rule_set_id,omitempty"`
	SmartPolicy        *matcher.SmartPolicy `json:"smart_policy,omitempty"`
	Seasons            []int                `json:"seasons,omitempty"`
	HasSeasons         bool                 `json:"-"`
	FollowFuture       *bool                `json:"follow_future,omitempty"`
	EpisodeCaps        map[int]EpisodeCap   `json:"episode_caps,omitempty"`
	HasEpisodeCaps     bool                 `json:"-"`
	TargetStorageID    *string              `json:"target_storage_id,omitempty"`
	PlaybackStorageID  *string              `json:"playback_storage_id,omitempty"`
	OrganizerTaskIndex *int                 `json:"organizer_task_index,omitempty"`
	StrmTaskIndexes    []int                `json:"strm_task_indexes,omitempty"`
	DeliveryOrder      []string             `json:"delivery_order,omitempty"`
	UpgradeEnabled     *bool                `json:"upgrade_enabled,omitempty"`
	PinnedShares       []PinnedShare        `json:"pinned_shares,omitempty"`
	HasPinnedShares    bool                 `json:"-"`
	SourceIDs          []string             `json:"source_ids,omitempty"`
	HasSourceIDs       bool                 `json:"-"`
	DownloaderID       *string              `json:"downloader_id,omitempty"`
}

// WantedSelectionState persists smart-waiting countdowns, release predictions,
// and in-flight upgrade replacement metadata inside SubscriptionWantedItem.SelectionStateJSON.
type WantedSelectionState struct {
	Phase                string                     `json:"phase,omitempty"` // "waiting" | "awaiting_subtitles" | "upgrading" | "ready"
	AnchorAt             *time.Time                 `json:"anchor_at,omitempty"`
	WaitUntil            *time.Time                 `json:"wait_until,omitempty"`
	ExpectedImportAt     *time.Time                 `json:"expected_import_at,omitempty"`
	Reason               string                     `json:"reason,omitempty"`
	BestCandidateTitle   string                     `json:"best_candidate_title,omitempty"`
	BestCandidateQuality string                     `json:"best_candidate_quality,omitempty"`
	BestSeriesKey        string                     `json:"best_series_key,omitempty"`
	Prediction           *matcher.ReleasePrediction `json:"prediction,omitempty"`

	// Upgrade metadata: old cloud file is ONLY queued into PendingDeletion after new Cloud STRM succeeds.
	UpgradePending       bool                     `json:"upgrade_pending,omitempty"`
	UpgradeFromStorageID string                   `json:"upgrade_from_storage_id,omitempty"`
	UpgradeFromFilePath  string                   `json:"upgrade_from_file_path,omitempty"`
	UpgradeFromQuality   *matcher.QualitySnapshot `json:"upgrade_from_quality,omitempty"`
	UpgradeTargetQuality *matcher.QualitySnapshot `json:"upgrade_target_quality,omitempty"`
	PendingDeletionID    uint                     `json:"pending_deletion_id,omitempty"`
}

type WantedItemView struct {
	ID               uint                     `json:"id"`
	SeasonNumber     int                      `json:"season_number"`
	EpisodeNumber    int                      `json:"episode_number"`
	EpisodeName      string                   `json:"episode_name,omitempty"`
	InScope          bool                     `json:"in_scope"`
	AirDate          string                   `json:"air_date,omitempty"`
	Status           string                   `json:"status"`
	SelectionState   *WantedSelectionState    `json:"selection_state,omitempty"`
	NextSearchAt     *time.Time               `json:"next_search_at,omitempty"`
	SearchAttempts   int                      `json:"search_attempts"`
	CurrentQuality   *matcher.QualitySnapshot `json:"current_quality,omitempty"`
	CurrentFilePath  string                   `json:"current_file_path,omitempty"`
	CurrentStorageID string                   `json:"current_storage_id,omitempty"`
	LockedSeriesKey  string                   `json:"locked_series_key,omitempty"`
	EmbySynced       bool                     `json:"emby_synced"`
	GrabbedAt        *time.Time               `json:"grabbed_at,omitempty"`
	FulfilledAt      *time.Time               `json:"fulfilled_at,omitempty"`
}

// NextEpisodeSummary describes the nearest upcoming or today airing episode for a subscription card.
type NextEpisodeSummary struct {
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	Name          string `json:"name,omitempty"`
	AirDate       string `json:"air_date"`
}

// ScheduleEntry represents one scheduled unit in the cross-subscription release calendar.
type ScheduleEntry struct {
	SubscriptionID     uint                               `json:"subscription_id"`
	MediaItemID        uint                               `json:"media_item_id"`
	Kind               string                             `json:"kind"`
	TMDBID             int                                `json:"tmdb_id"`
	Title              string                             `json:"title"`
	PosterPath         string                             `json:"poster_path,omitempty"`
	SubscriptionStatus string                             `json:"subscription_status"`
	WantedID           uint                               `json:"wanted_id"`
	SeasonNumber       int                                `json:"season_number"`
	EpisodeNumber      int                                `json:"episode_number"`
	EpisodeName        string                             `json:"episode_name,omitempty"`
	AirDate            string                             `json:"air_date"`
	Platform           string                             `json:"platform,omitempty"`
	Confidence         string                             `json:"confidence,omitempty"`
	RescheduledCount   int                                `json:"rescheduled_count,omitempty"`
	PreviousAirDate    string                             `json:"previous_air_date,omitempty"`
	LastRescheduledAt  *time.Time                         `json:"last_rescheduled_at,omitempty"`
	RescheduleHistory  []database.ScheduleRescheduleEvent `json:"reschedule_history,omitempty"`
	MoviePhase         string                             `json:"movie_phase,omitempty"`
	Status             string                             `json:"status"`
	InScope            bool                               `json:"in_scope"`
	EmbySynced         bool                               `json:"emby_synced"`
	SelectionState     *WantedSelectionState              `json:"selection_state,omitempty"`
}

type SubscriptionSummary struct {
	ID                   uint                `json:"id"`
	MediaItemID          uint                `json:"media_item_id"`
	Kind                 string              `json:"kind"`
	TMDBID               int                 `json:"tmdb_id"`
	Title                string              `json:"title"`
	OriginalTitle        string              `json:"original_title,omitempty"`
	Year                 int                 `json:"year"`
	PosterPath           string              `json:"poster_path,omitempty"`
	MediaStatus          string              `json:"media_status,omitempty"`
	Status               string              `json:"status"`
	SelectionMode        string              `json:"selection_mode"`
	RuleSetID            *uint               `json:"rule_set_id,omitempty"`
	RuleSetName          string              `json:"rule_set_name,omitempty"`
	TargetStorageID      string              `json:"target_storage_id"`
	PlaybackStorageID    string              `json:"playback_storage_id,omitempty"`
	DeliveryOrder        []string            `json:"delivery_order"`
	UpgradeEnabled       bool                `json:"upgrade_enabled"`
	FollowFuture         bool                `json:"follow_future"`
	TotalUnits           int                 `json:"total_units"`
	FulfilledUnits       int                 `json:"fulfilled_units"`
	WaitingUnits         int                 `json:"waiting_units"`
	MissingUnits         int                 `json:"missing_units"`
	UpgradingUnits       int                 `json:"upgrading_units,omitempty"`
	NextExpectedImportAt *time.Time          `json:"next_expected_import_at,omitempty"`
	NextEpisode          *NextEpisodeSummary `json:"next_episode,omitempty"`
	PendingHints         []EpisodeHint       `json:"pending_hints,omitempty"`
	LastActivityAt       time.Time           `json:"last_activity_at"`
	CreatedAt            time.Time           `json:"created_at"`
}

type SubscriptionDetail struct {
	SubscriptionSummary
	OriginalLanguage string                 `json:"original_language,omitempty"`
	OriginCountries  []string               `json:"origin_countries,omitempty"`
	GenreIDs         []int                  `json:"genre_ids,omitempty"`
	Seasons          []int                  `json:"seasons"`
	AvailableSeasons []PrepareSeasonSummary `json:"available_seasons,omitempty"`
	EpisodeCaps      map[int]EpisodeCap     `json:"episode_caps,omitempty"`
	EpisodeFloors    map[int]int            `json:"episode_floors,omitempty"`
	SmartPolicy      *matcher.SmartPolicy   `json:"smart_policy,omitempty"`
	PinnedShares     []PinnedShare          `json:"pinned_shares,omitempty"`
	SourceIDs        []string               `json:"source_ids,omitempty"`
	DownloaderID     string                 `json:"downloader_id,omitempty"`
	WantedItems      []WantedItemView       `json:"wanted_items"`
}

type HealthCheckItem struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	Status     string `json:"status"` // "ok" | "warn" | "error"
	Detail     string `json:"detail"`
	FixSection string `json:"fix_section,omitempty"`
}

type HealthReport struct {
	Status    string            `json:"status"` // worst of Checks
	Narrative string            `json:"narrative"`
	Checks    []HealthCheckItem `json:"checks"`
}

type CandidateEvaluationResult struct {
	SubscriptionID uint                    `json:"subscription_id"`
	MediaTitle     string                  `json:"media_title"`
	Identity       matcher.IdentityMatch   `json:"identity"`
	Parsed         matcher.ParsedCandidate `json:"parsed"`
	Verdict        *matcher.RuleVerdict    `json:"verdict,omitempty"`
	Watchable      bool                    `json:"watchable"`
	SmartEligible  bool                    `json:"smart_eligible"`
	SmartReason    string                  `json:"smart_reason,omitempty"`
}
