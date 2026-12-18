package gcfg

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"
)

var cookieRoundRobin = struct {
	mu       sync.Mutex
	counters map[string]int
}{
	counters: make(map[string]int),
}

type Config struct {
	Cookies      CookiesConfig      `yaml:"cookies" json:"cookies"`
	Open115      Open115Config      `yaml:"open_platform" json:"open_platform"`
	Plugins      PluginsConfig      `yaml:"plugins,omitempty" json:"plugins,omitempty"`
	System       SystemConfig       `yaml:"system" json:"system"`
	Emby         EmbyConfig         `yaml:"emby" json:"emby"`
	EmbyMonitor  EmbyMonitorConfig  `yaml:"emby_monitor" json:"emby_monitor"`
	IPLocation   IPLocationConfig   `yaml:"ip_location" json:"ip_location"`
	Strm         StrmConfig         `yaml:"strm" json:"strm"`
	Organizer    OrganizerConfig    `yaml:"organizer" json:"organizer"`
	Movie        CategoryPolicy     `yaml:"movie" json:"movie"`
	TV           CategoryPolicy     `yaml:"tv" json:"tv"`
	Upload       UploadConfig       `yaml:"upload" json:"upload"`
	FileManager  FileManagerConfig  `yaml:"file_manager" json:"file_manager"`
	Admin        AdminConfig        `yaml:"admin" json:"admin"`
	Profile      ProfileConfig      `yaml:"profile" json:"profile"`
	Notification NotificationConfig `yaml:"notification" json:"notification"`
	Subscription SubscriptionConfig `yaml:"subscription,omitempty" json:"subscription,omitempty"`
	HexPool      HexPoolConfig      `yaml:"hexpool,omitempty" json:"hexpool,omitempty"`
}

// HexPoolConfig holds node-side settings for joining a private HexPool gateway.
type HexPoolConfig struct {
	Enabled              bool     `yaml:"enabled" json:"enabled"`
	PoolURL              string   `yaml:"pool_url,omitempty" json:"pool_url,omitempty"`
	NodeName             string   `yaml:"node_name,omitempty" json:"node_name,omitempty"`
	NodeID               string   `yaml:"node_id,omitempty" json:"node_id,omitempty"`
	NodeToken            string   `yaml:"node_token,omitempty" json:"node_token,omitempty"`
	ApplySecret          string   `yaml:"apply_secret,omitempty" json:"apply_secret,omitempty"`
	ApprovalStatus       string   `yaml:"approval_status,omitempty" json:"approval_status,omitempty"` // "" | "pending" | "approved" | "rejected"
	CallbackURL          string   `yaml:"callback_url,omitempty" json:"callback_url,omitempty"`
	CallbackSecret       string   `yaml:"callback_secret,omitempty" json:"callback_secret,omitempty"`
	PublishDriver        string   `yaml:"publish_driver,omitempty" json:"publish_driver,omitempty"`                 // deprecated: sharing scope is locked to configured 115 STRM task paths
	PublishMode          string   `yaml:"publish_mode,omitempty" json:"publish_mode,omitempty"`                     // deprecated: always "strm"
	PublishDirs          []string `yaml:"publish_dirs,omitempty" json:"publish_dirs,omitempty"`                     // deprecated: derived from Strm.Tasks
	AutoSyncIntervalMin  int      `yaml:"auto_sync_interval_min,omitempty" json:"auto_sync_interval_min,omitempty"` // default 1440 minutes (24h); clamped [15, 10080]
	AssistEnabled        bool     `yaml:"assist_enabled" json:"assist_enabled"`                                     // deprecated: always enabled when HexPool is enabled
	AssistMaxQPS         float64  `yaml:"assist_max_qps,omitempty" json:"assist_max_qps,omitempty"`
	AssistMaxPerHour     int      `yaml:"assist_max_per_hour,omitempty" json:"assist_max_per_hour,omitempty"`
	AssistMaxPerDay      int      `yaml:"assist_max_per_day,omitempty" json:"assist_max_per_day,omitempty"`
	AssistMaxConcurrency int      `yaml:"assist_max_concurrency,omitempty" json:"assist_max_concurrency,omitempty"`
	ReceiveDriver        string   `yaml:"receive_driver,omitempty" json:"receive_driver,omitempty"`
	ReceiveDir           string   `yaml:"receive_dir,omitempty" json:"receive_dir,omitempty"` // deprecated: always locked to DefaultTransferInboxDir ("/HexGate收件箱")
	AutoPipeline         bool     `yaml:"auto_pipeline" json:"auto_pipeline"`
}

// DefaultTransferInboxDir is the single fixed cloud inbox folder for all transfer methods
// (115 share transfer, Dian115/TG/PanSou subscriptions, HexPool rapid receive, cloud offline, etc.).
const DefaultTransferInboxDir = "/HexGate收件箱"

// EffectivePublishMode returns the locked HexPool publishing mode ("strm").
// Sharing scope is automatically derived from all configured 115 STRM task paths.
func (c HexPoolConfig) EffectivePublishMode() string {
	return "strm"
}

// EffectiveAssistEnabled returns whether peer challenge-signing assistance is active.
// Joining HexPool requires reciprocating assistance, so it is always enabled whenever HexPool is enabled.
func (c HexPoolConfig) EffectiveAssistEnabled() bool {
	return c.Enabled
}

// EffectiveAutoSyncIntervalMin returns the periodic fallback reconcile check interval in minutes.
// Non-positive values default to 1440 minutes (24 hours); positive values are clamped to [15, 10080].
func (c HexPoolConfig) EffectiveAutoSyncIntervalMin() int {
	if c.AutoSyncIntervalMin <= 0 {
		return 1440
	}
	if c.AutoSyncIntervalMin < 15 {
		return 15
	}
	if c.AutoSyncIntervalMin > 10080 {
		return 10080
	}
	return c.AutoSyncIntervalMin
}

func (c HexPoolConfig) EffectiveAssistMaxQPS() float64 {
	if c.AssistMaxQPS <= 0 {
		return 0.2
	}
	return c.AssistMaxQPS
}

func (c HexPoolConfig) EffectiveAssistMaxPerHour() int {
	if c.AssistMaxPerHour <= 0 {
		return 60
	}
	return c.AssistMaxPerHour
}

func (c HexPoolConfig) EffectiveAssistMaxPerDay() int {
	if c.AssistMaxPerDay <= 0 {
		return 300
	}
	return c.AssistMaxPerDay
}

func (c HexPoolConfig) EffectiveAssistMaxConcurrency() int {
	if c.AssistMaxConcurrency <= 0 {
		return 2
	}
	return c.AssistMaxConcurrency
}

// EffectiveReceiveDir returns the unified fixed cloud inbox directory for HexPool receives.
func (c HexPoolConfig) EffectiveReceiveDir() string {
	return DefaultTransferInboxDir
}

// SubscriptionConfig holds global settings for the Cloud-First + PT resource subscription engine.
type SubscriptionConfig struct {
	Enabled                     bool                    `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	SchedulerEnabled            *bool                   `yaml:"scheduler_enabled,omitempty" json:"scheduler_enabled,omitempty"`
	DryRun                      bool                    `yaml:"dry_run,omitempty" json:"dry_run,omitempty"`
	FeedPollIntervalMinutes     int                     `yaml:"feed_poll_interval_minutes,omitempty" json:"feed_poll_interval_minutes,omitempty"` // default 20, min 1
	ActiveSearchIntervalMin     int                     `yaml:"active_search_interval_minutes,omitempty" json:"active_search_interval_minutes,omitempty"`
	SearchGroupsPerTick         int                     `yaml:"search_groups_per_tick,omitempty" json:"search_groups_per_tick,omitempty"`
	MovieReleaseGraceDays       int                     `yaml:"movie_release_grace_days,omitempty" json:"movie_release_grace_days,omitempty"`
	CloudOfflineTimeoutMinutes  int                     `yaml:"cloud_offline_timeout_minutes,omitempty" json:"cloud_offline_timeout_minutes,omitempty"`
	ShareWatchIntervalMinutes   int                     `yaml:"share_watch_interval_minutes,omitempty" json:"share_watch_interval_minutes,omitempty"`
	ShareAutoRelink             bool                    `yaml:"share_auto_relink,omitempty" json:"share_auto_relink,omitempty"`
	StagingDir                  string                  `yaml:"staging_dir,omitempty" json:"staging_dir,omitempty"`
	CleanupStagingAfterUpload   bool                    `yaml:"cleanup_staging_after_upload,omitempty" json:"cleanup_staging_after_upload,omitempty"`
	DefaultDownloaderID         string                  `yaml:"default_downloader_id,omitempty" json:"default_downloader_id,omitempty"`
	DefaultStorageID            string                  `yaml:"default_storage_id,omitempty" json:"default_storage_id,omitempty"`
	DefaultDeliveryOrder        []string                `yaml:"default_delivery_order,omitempty" json:"default_delivery_order,omitempty"`
	StalledMinutesBeforeReplace int                     `yaml:"stalled_minutes_before_replace,omitempty" json:"stalled_minutes_before_replace,omitempty"`
	TrialMinBytesGrowth         int64                   `yaml:"trial_min_bytes_growth,omitempty" json:"trial_min_bytes_growth,omitempty"`
	DownloaderPathMappings      []DownloaderPathMapping `yaml:"downloader_path_mappings,omitempty" json:"downloader_path_mappings,omitempty"`
	SeedGuard                   SubscriptionSeedGuard   `yaml:"seed_guard,omitempty" json:"seed_guard,omitempty"`
	PTCookieSync                PTCookieSyncConfig      `yaml:"pt_cookie_sync,omitempty" json:"pt_cookie_sync,omitempty"`
	PTSearchMode                string                  `yaml:"pt_search_mode,omitempty" json:"pt_search_mode,omitempty"` // "initial_then_rss" (default) | "rss_only" | "always_active"
	PTFallback24hEnabled        bool                    `yaml:"pt_fallback_24h_enabled,omitempty" json:"pt_fallback_24h_enabled,omitempty"`
	PTVerifyRSSMetadata         *bool                   `yaml:"pt_verify_rss_metadata,omitempty" json:"pt_verify_rss_metadata,omitempty"`
}

// PTCookieSyncConfig holds CookieCloud and browser-extension cookie auto-sync settings for PT sites.
type PTCookieSyncConfig struct {
	CookieCloudEnabled     bool   `yaml:"cookiecloud_enabled,omitempty" json:"cookiecloud_enabled,omitempty"`
	CookieCloudURL         string `yaml:"cookiecloud_url,omitempty" json:"cookiecloud_url,omitempty"`
	CookieCloudUUID        string `yaml:"cookiecloud_uuid,omitempty" json:"cookiecloud_uuid,omitempty"`
	CookieCloudPassword    string `yaml:"cookiecloud_password,omitempty" json:"cookiecloud_password,omitempty"`
	CookieCloudIntervalMin int    `yaml:"cookiecloud_interval_min,omitempty" json:"cookiecloud_interval_min,omitempty"` // default 60, clamped [15, 1440]
	CookieCloudAutoCreate  bool   `yaml:"cookiecloud_auto_create,omitempty" json:"cookiecloud_auto_create,omitempty"`
	CookieCloudUserAgent   string `yaml:"cookiecloud_user_agent,omitempty" json:"cookiecloud_user_agent,omitempty"`
	ExtensionSyncToken     string `yaml:"extension_sync_token,omitempty" json:"extension_sync_token,omitempty"`
	ExtensionAutoCreate    bool   `yaml:"extension_auto_create,omitempty" json:"extension_auto_create,omitempty"`
}

// EffectiveCookieCloudIntervalMin returns the clamped CookieCloud sync interval in minutes.
func (c PTCookieSyncConfig) EffectiveCookieCloudIntervalMin() int {
	if c.CookieCloudIntervalMin <= 0 {
		return 60
	}
	if c.CookieCloudIntervalMin < 15 {
		return 15
	}
	if c.CookieCloudIntervalMin > 1440 {
		return 1440
	}
	return c.CookieCloudIntervalMin
}

// EffectiveSchedulerEnabled reports whether the background subscription worker
// (PT download completion polling, upload/organize pipeline checks, passive RSS/TG feed polling,
// pinned share watch, and periodic active search) should run.
// Defaults to true unless explicitly disabled via scheduler_enabled: false so legacy configs
// that inadvertently serialized the unexposed zero-value `enabled: false` still work out of the box.
func (c SubscriptionConfig) EffectiveSchedulerEnabled() bool {
	if c.SchedulerEnabled != nil {
		return *c.SchedulerEnabled
	}
	return true
}

// EffectiveFeedPollIntervalMinutes returns the passive feed polling interval in minutes.
// Unset or non-positive values fall back to 20 minutes; explicit positive values allow down to 1 minute.
func (c SubscriptionConfig) EffectiveFeedPollIntervalMinutes() int {
	if c.FeedPollIntervalMinutes <= 0 {
		return 20
	}
	return c.FeedPollIntervalMinutes
}

// EffectiveActiveSearchIntervalMinutes returns the periodic active search interval in minutes.
// Unset or non-positive values fall back to 5 minutes.
func (c SubscriptionConfig) EffectiveActiveSearchIntervalMinutes() int {
	if c.ActiveSearchIntervalMin <= 0 {
		return 5
	}
	return c.ActiveSearchIntervalMin
}

// EffectivePTSearchMode returns the normalized PT active-search policy:
// "initial_then_rss" (default), "rss_only", or "always_active".
func (c SubscriptionConfig) EffectivePTSearchMode() string {
	switch strings.ToLower(strings.TrimSpace(c.PTSearchMode)) {
	case "rss_only", "always_active", "initial_then_rss":
		return strings.ToLower(strings.TrimSpace(c.PTSearchMode))
	default:
		return "initial_then_rss"
	}
}

// EffectivePTVerifyRSSMetadata reports whether RSS-ingested PT candidates missing Free/H&R/seeders
// metadata should be lazily hydrated via detail page inspection when matched by a subscription.
// Defaults to true when omitted.
func (c SubscriptionConfig) EffectivePTVerifyRSSMetadata() bool {
	if c.PTVerifyRSSMetadata == nil {
		return true
	}
	return *c.PTVerifyRSSMetadata
}

type DownloaderPathMapping struct {
	DownloaderID string `yaml:"downloader_id" json:"downloader_id"`
	RemotePrefix string `yaml:"remote_prefix" json:"remote_prefix"`
	LocalPrefix  string `yaml:"local_prefix" json:"local_prefix"`
}

type SubscriptionSeedGuard struct {
	RespectHR                bool    `yaml:"respect_hr" json:"respect_hr"`
	MinSeedHours             int     `yaml:"min_seed_hours,omitempty" json:"min_seed_hours,omitempty"`
	MinSeedRatio             float64 `yaml:"min_seed_ratio,omitempty" json:"min_seed_ratio,omitempty"`
	AutoDeleteAfterSatisfied bool    `yaml:"auto_delete_after_satisfied,omitempty" json:"auto_delete_after_satisfied,omitempty"`
}

type CookiesConfig struct {
	CacheTTL                   int           `yaml:"cache_ttl" json:"cache_ttl"`
	StickyTTL                  int           `yaml:"sticky_ttl" json:"sticky_ttl"`
	QPS                        float64       `yaml:"qps" json:"qps"`
	DownloadQPS                float64       `yaml:"download_qps" json:"download_qps"`
	SignInEnabled              bool          `yaml:"sign_in_enabled" json:"sign_in_enabled"`
	TransferMode               string        `yaml:"transfer_mode" json:"transfer_mode"`
	InstantTransferDir         string        `yaml:"instant_transfer_dir" json:"instant_transfer_dir"`
	CoPlayCopyEnabled          bool          `yaml:"coplay_copy_enabled" json:"coplay_copy_enabled"`
	CoPlayCopyDir              string        `yaml:"coplay_copy_dir" json:"coplay_copy_dir"`
	CoPlaySessionTTL           int           `yaml:"coplay_session_ttl" json:"coplay_session_ttl"`
	DailyBudget                int           `yaml:"daily_budget" json:"daily_budget"`
	MaxReadSlots               int           `yaml:"max_read_slots" json:"max_read_slots"`
	BindingGenerationHighWater int64         `yaml:"binding_generation_high_water,omitempty" json:"binding_generation_high_water,omitempty"`
	MainCookies                []CookieEntry `yaml:"main_cookies" json:"main_cookies"`
	GuestCookies               []CookieEntry `yaml:"guest_cookies" json:"guest_cookies"`
}

type CookieEntry struct {
	Name                    string          `yaml:"name" json:"name"`
	Enabled                 bool            `yaml:"enabled" json:"enabled"`
	Cookie                  string          `yaml:"cookie" json:"cookie"`
	LoadBalanceEnabled      bool            `yaml:"load_balance_enabled,omitempty" json:"load_balance_enabled,omitempty"`
	OwnerEmbyUserID         string          `yaml:"owner_emby_user_id,omitempty" json:"owner_emby_user_id,omitempty"`
	OwnerEmbyUserName       string          `yaml:"owner_emby_user_name,omitempty" json:"owner_emby_user_name,omitempty"`
	PersonalTransferEnabled bool            `yaml:"personal_transfer_enabled,omitempty" json:"personal_transfer_enabled,omitempty"`
	GuestCleanupEnabled     bool            `yaml:"guest_cleanup_enabled,omitempty" json:"guest_cleanup_enabled,omitempty"`
	GuestCleanupLow         int             `yaml:"guest_cleanup_low,omitempty" json:"guest_cleanup_low,omitempty"`
	GuestCleanupHigh        int             `yaml:"guest_cleanup_high,omitempty" json:"guest_cleanup_high,omitempty"`
	BoundEmbyUsers          []BoundEmbyUser `yaml:"bound_emby_users,omitempty" json:"bound_emby_users,omitempty"`
}

type BoundEmbyUser struct {
	ID   string `yaml:"id" json:"id"`
	Name string `yaml:"name" json:"name"`
}

type Open115Config struct {
	ClientID     string         `yaml:"client_id" json:"client_id"`
	ClientSecret string         `yaml:"client_secret" json:"client_secret"`
	RedirectURI  string         `yaml:"redirect_uri" json:"redirect_uri"`
	Accounts     []Open115Entry `yaml:"accounts" json:"accounts"`
}

type Open115Entry struct {
	Name            string `yaml:"name" json:"name"`
	Enabled         bool   `yaml:"enabled" json:"enabled"`
	Role            string `yaml:"role" json:"role"`
	RefreshToken    string `yaml:"refresh_token" json:"refresh_token"`
	AccessToken     string `yaml:"access_token" json:"access_token"`
	ExpiresIn       int64  `yaml:"expires_in" json:"expires_in"`
	TokenObtainedAt int64  `yaml:"token_obtained_at" json:"token_obtained_at"`
}

type SystemConfig struct {
	Host              string   `yaml:"host" json:"host"`
	PublicHost        string   `yaml:"public_host" json:"public_host"`
	Proxy             string   `yaml:"proxy" json:"proxy"`
	WebhookAPIKey     string   `yaml:"webhook_api_key" json:"webhook_api_key"`
	ShortcutToken     string   `yaml:"shortcut_token" json:"shortcut_token"`
	ShareAPIToken     string   `yaml:"share_api_token,omitempty" json:"share_api_token,omitempty"`
	ShareAllowedPaths []string `yaml:"share_allowed_paths,omitempty" json:"share_allowed_paths,omitempty"`
}

type EmbyConfig struct {
	URL                       string                       `yaml:"url" json:"url"`
	APIKey                    string                       `yaml:"api_key" json:"api_key"`
	HexgateStrmPath           string                       `yaml:"hexgate_strm_path" json:"hexgate_strm_path"`
	EmbyStrmPath              string                       `yaml:"emby_strm_path" json:"emby_strm_path"`
	PlaybackPreheatEnabled    *bool                        `yaml:"playback_preheat_enabled" json:"playback_preheat_enabled"`
	DetailPreheatEnabled      *bool                        `yaml:"detail_preheat_enabled,omitempty" json:"detail_preheat_enabled,omitempty"`
	DetailPreheatDelayMs      int                          `yaml:"detail_preheat_delay_ms,omitempty" json:"detail_preheat_delay_ms,omitempty"`
	DeleteSyncEnabled         bool                         `yaml:"delete_sync_enabled" json:"delete_sync_enabled"`
	DeleteRemote115Enabled    bool                         `yaml:"delete_remote_115_enabled" json:"delete_remote_115_enabled"`
	DelayedDeleteEnabled      bool                         `yaml:"delayed_delete_enabled" json:"delayed_delete_enabled"`
	DelayedDeleteDays         int                          `yaml:"delayed_delete_days" json:"delayed_delete_days"`
	AutoDeleteBatchLimitFiles int                          `yaml:"auto_delete_batch_limit_files" json:"auto_delete_batch_limit_files"`
	AutoDeleteBatchLimitGB    int                          `yaml:"auto_delete_batch_limit_gb" json:"auto_delete_batch_limit_gb"`
	EventNotifyEnabled        bool                         `yaml:"event_notify_enabled" json:"event_notify_enabled"`
	EventNotifyEvents         []string                     `yaml:"event_notify_events" json:"event_notify_events"`
	AdditionalServers         []EmbyAdditionalServerConfig `yaml:"additional_servers" json:"additional_servers"`
	MediaSegments             EmbyMediaSegmentsConfig      `yaml:"media_segments,omitempty" json:"media_segments,omitempty"`
}

// EmbyMediaSegmentsConfig 控制 Emby 网关 /MediaSegments/{item_id} 片头片尾透明注入与双源回填。
type EmbyMediaSegmentsConfig struct {
	Enabled        *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	IntroDBEnabled *bool  `yaml:"introdb_enabled,omitempty" json:"introdb_enabled,omitempty"`
	IntroDBBaseURL string `yaml:"introdb_base_url,omitempty" json:"introdb_base_url,omitempty"`
	TODBEnabled    bool   `yaml:"todb_enabled,omitempty" json:"todb_enabled,omitempty"`
	TODBBaseURL    string `yaml:"todb_base_url,omitempty" json:"todb_base_url,omitempty"`
	TODBAPIKey     string `yaml:"todb_api_key,omitempty" json:"todb_api_key,omitempty"`
	MergeChapters  bool   `yaml:"merge_chapters,omitempty" json:"merge_chapters,omitempty"`
}

func (c EmbyMediaSegmentsConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

func (c EmbyMediaSegmentsConfig) IsIntroDBEnabled() bool {
	if !c.IsEnabled() {
		return false
	}
	return c.IntroDBEnabled == nil || *c.IntroDBEnabled
}

func (c EmbyMediaSegmentsConfig) EffectiveIntroDBBaseURL() string {
	base := strings.TrimRight(strings.TrimSpace(c.IntroDBBaseURL), "/")
	if base == "" {
		return "https://api.introdb.app"
	}
	return base
}

func (c EmbyMediaSegmentsConfig) IsTODBEnabled() bool {
	if !c.IsEnabled() {
		return false
	}
	return c.TODBEnabled || strings.TrimSpace(c.TODBAPIKey) != ""
}

func (c EmbyMediaSegmentsConfig) EffectiveTODBBaseURL() string {
	base := strings.TrimRight(strings.TrimSpace(c.TODBBaseURL), "/")
	if base == "" {
		return "https://api.theintrodb.org"
	}
	return base
}

func (e EmbyConfig) IsPlaybackPreheatEnabled() bool {
	return e.PlaybackPreheatEnabled == nil || *e.PlaybackPreheatEnabled
}

func (e EmbyConfig) IsDetailPreheatEnabled() bool {
	if !e.IsPlaybackPreheatEnabled() {
		return false
	}
	return e.DetailPreheatEnabled == nil || *e.DetailPreheatEnabled
}

// EffectiveDetailPreheatDelayMs 返回详情页预热的防抖延迟毫秒数（默认 800ms，范围 100ms–30000ms）。
func (e EmbyConfig) EffectiveDetailPreheatDelayMs() int {
	if e.DetailPreheatDelayMs <= 0 {
		return 800
	}
	if e.DetailPreheatDelayMs < 100 {
		return 100
	}
	if e.DetailPreheatDelayMs > 30000 {
		return 30000
	}
	return e.DetailPreheatDelayMs
}

func (e EmbyConfig) EffectiveDelayedDeleteDays() int {
	if e.DelayedDeleteDays <= 0 {
		return 7
	}
	return e.DelayedDeleteDays
}

func (e EmbyConfig) EffectiveBatchLimitFiles() int {
	if e.AutoDeleteBatchLimitFiles <= 0 {
		return 50
	}
	return e.AutoDeleteBatchLimitFiles
}

func (e EmbyConfig) EffectiveBatchLimitGB() int {
	if e.AutoDeleteBatchLimitGB <= 0 {
		return 200
	}
	return e.AutoDeleteBatchLimitGB
}

func normalizeMonitorRiskAction(action, fallback string) string {
	switch strings.TrimSpace(action) {
	case "audit", "stop_session", "disable_user":
		return strings.TrimSpace(action)
	default:
		return fallback
	}
}

type EmbyAdditionalServerConfig struct {
	Name    string `yaml:"name" json:"name"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
	URL     string `yaml:"url" json:"url"`
	APIKey  string `yaml:"api_key" json:"api_key"`
	Port    int    `yaml:"port,omitempty" json:"port,omitempty"`
}

type EmbyMonitorConfig struct {
	Enabled              bool                          `yaml:"enabled" json:"enabled"`
	CheckIntervalSeconds int                           `yaml:"check_interval" json:"check_interval"`
	AlertThreshold       int                           `yaml:"alert_threshold" json:"alert_threshold"`
	RiskAction           string                        `yaml:"risk_action" json:"risk_action"`
	Whitelist            []string                      `yaml:"whitelist" json:"whitelist"`
	IPv6PrefixLength     int                           `yaml:"ipv6_prefix_length" json:"ipv6_prefix_length"`
	ConcurrentStream     ConcurrentStreamControlConfig `yaml:"concurrent_stream" json:"concurrent_stream"`
	ClientControl        ClientControlConfig           `yaml:"client_control" json:"client_control"`
}

type ConcurrentStreamControlConfig struct {
	Enabled         bool   `yaml:"enabled" json:"enabled"`
	MaxStreams      int    `yaml:"max_streams" json:"max_streams"`
	RiskAction      string `yaml:"risk_action" json:"risk_action"`
	CooldownSeconds int    `yaml:"cooldown_seconds" json:"cooldown_seconds"`
}

type ClientControlConfig struct {
	Enabled         bool                `yaml:"enabled" json:"enabled"`
	RiskAction      string              `yaml:"risk_action" json:"risk_action"`
	CooldownSeconds int                 `yaml:"cooldown_seconds" json:"cooldown_seconds"`
	Rules           []ClientControlRule `yaml:"rules" json:"rules"`
}

type ClientControlRule struct {
	Name    string   `yaml:"name" json:"name"`
	Enabled bool     `yaml:"enabled" json:"enabled"`
	Match   []string `yaml:"match" json:"match"`
}

type IPLocationConfig struct {
	UseGeoCache     bool `yaml:"use_geocache" json:"use_geocache"`
	TimeoutSeconds  int  `yaml:"timeout" json:"timeout"`
	CacheTTLSeconds int  `yaml:"cache_ttl" json:"cache_ttl"`
}

type StrmConfig struct {
	Tasks        []StrmTask           `yaml:"tasks" json:"tasks"`
	OutputDir    string               `yaml:"output_dir" json:"output_dir"`
	APIDelayMs   int                  `yaml:"api_delay_ms" json:"api_delay_ms"`
	StrmExts     []string             `yaml:"strm_exts" json:"strm_exts"`
	MetadataExts []string             `yaml:"metadata_exts" json:"metadata_exts"`
	LifeEvents   StrmLifeEventsConfig `yaml:"life_events,omitempty" json:"life_events,omitempty"`
}

// StrmLifeEventsConfig 控制 115 生活事件（/behavior/detail）增量游标轮询器。
type StrmLifeEventsConfig struct {
	Enabled             bool   `yaml:"enabled" json:"enabled"`
	PollIntervalSeconds int    `yaml:"poll_interval_seconds,omitempty" json:"poll_interval_seconds,omitempty"`
	ErrorBackoffSeconds int    `yaml:"error_backoff_seconds,omitempty" json:"error_backoff_seconds,omitempty"`
	InitMode            string `yaml:"init_mode,omitempty" json:"init_mode,omitempty"`
}

func (c StrmLifeEventsConfig) EffectivePollIntervalSeconds() int {
	if c.PollIntervalSeconds <= 0 {
		return 15
	}
	if c.PollIntervalSeconds < 5 {
		return 5
	}
	if c.PollIntervalSeconds > 3600 {
		return 3600
	}
	return c.PollIntervalSeconds
}

func (c StrmLifeEventsConfig) EffectiveErrorBackoffSeconds() int {
	if c.ErrorBackoffSeconds <= 0 {
		return 30
	}
	if c.ErrorBackoffSeconds < 10 {
		return 10
	}
	if c.ErrorBackoffSeconds > 3600 {
		return 3600
	}
	return c.ErrorBackoffSeconds
}

func (c StrmLifeEventsConfig) EffectiveInitMode() string {
	switch strings.ToLower(strings.TrimSpace(c.InitMode)) {
	case "latest":
		return "latest"
	default:
		return "latest"
	}
}

type StrmTask struct {
	Name             string `yaml:"name" json:"name"`
	Enabled          bool   `yaml:"enabled" json:"enabled"`
	Path             string `yaml:"path" json:"path"`
	Schedule         bool   `yaml:"schedule" json:"schedule"`
	CronExpr         string `yaml:"cron_expr" json:"cron_expr"`
	Mode             string `yaml:"mode" json:"mode"`
	OutputDir        string `yaml:"output_dir" json:"output_dir"`
	StripPrefix      int    `yaml:"strip_prefix" json:"strip_prefix"`
	StrmFormat       string `yaml:"strm_format" json:"strm_format"`
	MediaType        string `yaml:"media_type" json:"media_type"`
	RedirectPort     int    `yaml:"redirect_port" json:"redirect_port"`
	DriverName       string `yaml:"driver_name" json:"driver_name"`
	DownloadMetadata bool   `yaml:"download_metadata" json:"download_metadata"`
}

type OrganizerConfig struct {
	TMDBAPIKey    string                       `yaml:"tmdb_api_key" json:"tmdb_api_key"`
	Language      string                       `yaml:"language" json:"language"`
	Region        string                       `yaml:"region" json:"region"`
	ShareTransfer OrganizerShareTransferConfig `yaml:"share_transfer" json:"share_transfer"`
	Tasks         []OrganizerTask              `yaml:"tasks" json:"tasks"`
}

type OrganizerShareTransferConfig struct {
	Enabled          bool   `yaml:"enabled" json:"enabled"`
	SavePath         string `yaml:"save_path" json:"save_path"` // deprecated: always locked to DefaultTransferInboxDir ("/HexGate收件箱")
	AutoOrganize     bool   `yaml:"auto_organize" json:"auto_organize"`
	AutoGenerateStrm bool   `yaml:"auto_generate_strm" json:"auto_generate_strm"`
}

// EffectiveSavePath returns the unified fixed cloud inbox directory for share transfers.
func (c OrganizerShareTransferConfig) EffectiveSavePath() string {
	return DefaultTransferInboxDir
}

type OrganizerTask struct {
	Name              string              `yaml:"name" json:"name"`
	Enabled           bool                `yaml:"enabled" json:"enabled"`
	TaskType          string              `yaml:"task_type" json:"task_type"`
	LocalMode         string              `yaml:"local_mode" json:"local_mode"`
	Metadata          LocalMetadataConfig `yaml:"metadata" json:"metadata"`
	SourcePath        string              `yaml:"source_path" json:"source_path"`
	MovieDestPath     string              `yaml:"movie_dest_path" json:"movie_dest_path"`
	TVDestPath        string              `yaml:"tv_dest_path" json:"tv_dest_path"`
	DriverName        string              `yaml:"driver_name" json:"driver_name"`
	AutoGenerateStrm  bool                `yaml:"auto_generate_strm" json:"auto_generate_strm"`
	StrmTaskIndex     int                 `yaml:"strm_task_index" json:"strm_task_index"`
	Schedule          bool                `yaml:"schedule" json:"schedule"`
	CronExpr          string              `yaml:"cron_expr" json:"cron_expr"`
	DryRun            bool                `yaml:"dry_run" json:"dry_run"`
	MinVideoSizeMB    int64               `yaml:"min_video_size_mb" json:"min_video_size_mb"`
	MovieNamingFields []string            `yaml:"movie_naming_fields" json:"movie_naming_fields"`
	TVNamingFields    []string            `yaml:"tv_naming_fields" json:"tv_naming_fields"`
}

type LocalMetadataConfig struct {
	Enabled      bool   `yaml:"enabled" json:"enabled"`
	NFO          bool   `yaml:"nfo" json:"nfo"`
	Poster       bool   `yaml:"poster" json:"poster"`
	Backdrop     bool   `yaml:"backdrop" json:"backdrop"`
	Banner       bool   `yaml:"banner" json:"banner"`
	Logo         bool   `yaml:"logo" json:"logo"`
	Thumb        bool   `yaml:"thumb" json:"thumb"`
	Disc         bool   `yaml:"disc" json:"disc"`
	FanartAPIKey string `yaml:"fanart_api_key" json:"fanart_api_key"`
}

type CategoryPolicy []CategoryRule

type CategoryRule struct {
	Name             string `yaml:"-" json:"name"`
	GenreIDs         string `yaml:"genre_ids,omitempty" json:"genre_ids,omitempty"`
	OriginalLanguage string `yaml:"original_language,omitempty" json:"original_language,omitempty"`
	OriginCountry    string `yaml:"origin_country,omitempty" json:"origin_country,omitempty"`
}

func (p *CategoryPolicy) UnmarshalYAML(value *yaml.Node) error {
	if value == nil || value.Kind == yaml.ScalarNode && value.Tag == "!!null" {
		*p = nil
		return nil
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("分类策略必须是映射")
	}
	rules := make([]CategoryRule, 0, len(value.Content)/2)
	for i := 0; i < len(value.Content); i += 2 {
		key := value.Content[i]
		val := value.Content[i+1]
		rule := CategoryRule{Name: strings.TrimSpace(key.Value)}
		if val.Kind != yaml.ScalarNode || val.Tag != "!!null" {
			if err := val.Decode(&rule); err != nil {
				return err
			}
		}
		rule.Name = strings.TrimSpace(key.Value)
		rules = append(rules, rule)
	}
	*p = rules
	return nil
}

func (p CategoryPolicy) MarshalYAML() (interface{}, error) {
	node := &yaml.Node{Kind: yaml.MappingNode}
	for _, rule := range p {
		name := strings.TrimSpace(rule.Name)
		if name == "" {
			continue
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name})
		value := &yaml.Node{Kind: yaml.MappingNode}
		if rule.GenreIDs != "" {
			value.Content = append(value.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "genre_ids"},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: rule.GenreIDs},
			)
		}
		if rule.OriginalLanguage != "" {
			value.Content = append(value.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "original_language"},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: rule.OriginalLanguage},
			)
		}
		if rule.OriginCountry != "" {
			value.Content = append(value.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "origin_country"},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: rule.OriginCountry},
			)
		}
		node.Content = append(node.Content, value)
	}
	return node, nil
}

func (s *StrmConfig) MediaExtMap() map[string]bool {
	m := make(map[string]bool, len(s.StrmExts))
	for _, ext := range s.StrmExts {
		m[strings.ToLower(ext)] = true
	}
	return m
}

func (s *StrmConfig) MetadataExtMap() map[string]bool {
	m := make(map[string]bool, len(s.MetadataExts))
	for _, ext := range s.MetadataExts {
		m[strings.ToLower(ext)] = true
	}
	return m
}

type AdminConfig struct {
	User     string `yaml:"user" json:"user"`
	Password string `yaml:"password" json:"password"`
}

type ProfileConfig struct {
	DisplayName string `yaml:"display_name" json:"display_name"`
	Email       string `yaml:"email" json:"email"`
	AvatarURL   string `yaml:"avatar_url" json:"avatar_url"`
	Theme       string `yaml:"theme" json:"theme"`
	UITheme     string `yaml:"ui_theme" json:"ui_theme"`
}

type NotificationConfig struct {
	Enabled        bool                              `yaml:"enabled" json:"enabled"`
	Type           string                            `yaml:"type" json:"type"`
	Events         []string                          `yaml:"events" json:"events"`
	Email          EmailNotificationConfig           `yaml:"email" json:"email"`
	Barks          []BarkNotificationConfig          `yaml:"barks" json:"barks"`
	Webhooks       []WebhookNotificationConfig       `yaml:"webhooks" json:"webhooks"`
	ServerChans    []ServerChanNotificationConfig    `yaml:"serverchans" json:"serverchans"`
	WeChatWorkApps []WeChatWorkAppNotificationConfig `yaml:"wechat_work_apps" json:"wechat_work_apps"`
}

type EmailNotificationConfig struct {
	Enabled  bool   `yaml:"enabled" json:"enabled"`
	Host     string `yaml:"host" json:"host"`
	Port     string `yaml:"port" json:"port"`
	Username string `yaml:"username" json:"username"`
	Password string `yaml:"password" json:"password"`
	From     string `yaml:"from" json:"from"`
}

type BarkNotificationConfig struct {
	Name    string `yaml:"name" json:"name"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
	URL     string `yaml:"url" json:"url"`
}

type WebhookNotificationConfig struct {
	Name    string `yaml:"name" json:"name"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
	URL     string `yaml:"url" json:"url"`
	Body    string `yaml:"body" json:"body"`
}

type ServerChanNotificationConfig struct {
	Name    string `yaml:"name" json:"name"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
	SendKey string `yaml:"sendkey" json:"sendkey"`
	UID     string `yaml:"uid" json:"uid"`
	Tags    string `yaml:"tags" json:"tags"`
	Short   string `yaml:"short" json:"short"`
}

type WeChatWorkAppNotificationConfig struct {
	Name           string `yaml:"name" json:"name"`
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	CorpID         string `yaml:"corp_id" json:"corp_id"`
	AgentID        string `yaml:"agent_id" json:"agent_id"`
	Secret         string `yaml:"secret" json:"secret"`
	ProxyURL       string `yaml:"proxy_url" json:"proxy_url"`
	Token          string `yaml:"token" json:"token"`
	EncodingAESKey string `yaml:"encoding_aes_key" json:"encoding_aes_key"`
	AdminUsers     string `yaml:"admin_users" json:"admin_users"`
}

type UploadConfig struct {
	Tasks []UploadTask `yaml:"tasks" json:"tasks"`
}

type FileManagerConfig struct {
	LocalRoots []FileManagerRoot `yaml:"local_roots" json:"local_roots"`
}

type FileManagerRoot struct {
	Name string `yaml:"name" json:"name"`
	Path string `yaml:"path" json:"path"`
}

type UploadTask struct {
	Name          string `yaml:"name" json:"name"`
	Enabled       bool   `yaml:"enabled" json:"enabled"`
	LocalPath     string `yaml:"local_path" json:"local_path"`
	RemotePath    string `yaml:"remote_path" json:"remote_path"`
	ConflictMode  string `yaml:"conflict_mode" json:"conflict_mode"`
	DriverName    string `yaml:"driver_name" json:"driver_name"`
	CookieName    string `yaml:"cookie_name" json:"cookie_name"`
	Watch         bool   `yaml:"watch" json:"watch"`
	RapidUpload   bool   `yaml:"rapid_upload" json:"rapid_upload"`
	GenerateStrm  bool   `yaml:"generate_strm" json:"generate_strm"`
	StrmTaskIndex int    `yaml:"strm_task_index" json:"strm_task_index"`
}

func isPlaceholder(s string) bool {
	return s == "" || strings.Contains(s, "请填写")
}

func isActiveCookieEntry(e *CookieEntry) bool {
	return e.Enabled && !isPlaceholder(e.Cookie)
}

func isActiveOpen115Entry(e *Open115Entry) bool {
	return e.Enabled && !isPlaceholder(e.RefreshToken)
}

func (c *Config) hasEnabledStrmPath() bool {
	for _, t := range c.Strm.Tasks {
		if t.Enabled && t.Path != "" {
			return true
		}
	}
	return false
}

func (c *Config) FirstActiveCookie() *CookieEntry {
	for i := range c.Cookies.MainCookies {
		if isActiveCookieEntry(&c.Cookies.MainCookies[i]) {
			return &c.Cookies.MainCookies[i]
		}
	}
	return nil
}

func (c *Config) ActiveCookies() []CookieEntry {
	var result []CookieEntry
	for i := range c.Cookies.MainCookies {
		if isActiveCookieEntry(&c.Cookies.MainCookies[i]) {
			result = append(result, c.Cookies.MainCookies[i])
		}
	}
	return result
}

func taskIndex(index, count int) int {
	if count <= 0 {
		return 0
	}
	if index < 0 {
		index = 0
	}
	return index % count
}

func (c *Config) NextActiveCookieWithIndex(scope string) (*CookieEntry, int) {
	active := c.ActiveCookies()
	if len(active) == 0 {
		return nil, -1
	}
	idx := nextCookieRoundRobinIndex(scope, len(active))
	return &active[idx], idx
}

func nextCookieRoundRobinIndex(scope string, count int) int {
	if count <= 0 {
		return 0
	}
	scope = strings.TrimSpace(scope)
	if scope == "" {
		scope = "default"
	}
	cookieRoundRobin.mu.Lock()
	defer cookieRoundRobin.mu.Unlock()
	idx := cookieRoundRobin.counters[scope] % count
	cookieRoundRobin.counters[scope]++
	return idx
}

func (c *Config) ActiveOpen115AccountForTask(index int) *Open115Entry {
	active := c.ActiveOpen115Accounts()
	if len(active) == 0 {
		return nil
	}
	return &active[taskIndex(index, len(active))]
}

func (c *Config) ActiveAllCookies() []CookieEntry {
	var result []CookieEntry
	for i := range c.Cookies.MainCookies {
		if isActiveCookieEntry(&c.Cookies.MainCookies[i]) {
			result = append(result, c.Cookies.MainCookies[i])
		}
	}
	for i := range c.Cookies.GuestCookies {
		if isActiveCookieEntry(&c.Cookies.GuestCookies[i]) {
			result = append(result, c.Cookies.GuestCookies[i])
		}
	}
	return result
}

func (c *Config) ActiveGuestCookies() []CookieEntry {
	var result []CookieEntry
	for i := range c.Cookies.GuestCookies {
		entry := &c.Cookies.GuestCookies[i]
		if isActiveCookieEntry(entry) && entry.LoadBalanceEnabled {
			result = append(result, *entry)
		}
	}
	return result
}

// ActiveAllGuestCookies 返回全部已启用且 Cookie 非空的客账号（包含仅个人小号、未开启公共均衡的条目），
// 用于签到等账号级全量操作，与 ActiveAllCookies 保持一致。
func (c *Config) ActiveAllGuestCookies() []CookieEntry {
	var result []CookieEntry
	for i := range c.Cookies.GuestCookies {
		entry := &c.Cookies.GuestCookies[i]
		if isActiveCookieEntry(entry) {
			result = append(result, *entry)
		}
	}
	return result
}

func (c *Config) ActivePersonalGuestCookies() []CookieEntry {
	var result []CookieEntry
	for i := range c.Cookies.GuestCookies {
		entry := &c.Cookies.GuestCookies[i]
		if isActiveCookieEntry(entry) && len(entry.PersonalTransferUserIDs()) > 0 {
			result = append(result, *entry)
		}
	}
	return result
}

func (e CookieEntry) PersonalTransferUserIDs() []string {
	seen := make(map[string]bool)
	var ids []string
	for _, user := range e.BoundEmbyUsers {
		id := strings.TrimSpace(user.ID)
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *Config) ActiveOpen115Accounts() []Open115Entry {
	return c.activeOpen115AccountsByRole("")
}

func (c *Config) ActiveOpen115AdminAccounts() []Open115Entry {
	return c.activeOpen115AccountsByRole("admin")
}

func (c *Config) ActiveOpen115GuestAccounts() []Open115Entry {
	return c.activeOpen115AccountsByRole("guest")
}

func (c *Config) activeOpen115AccountsByRole(role string) []Open115Entry {
	var result []Open115Entry
	for i := range c.Open115.Accounts {
		entry := &c.Open115.Accounts[i]
		if !isActiveOpen115Entry(entry) {
			continue
		}
		if role != "" && entry.Role != role {
			continue
		}
		result = append(result, *entry)
	}
	return result
}

func (c *Config) HasActiveDriver() bool {
	return len(c.ActiveCookies()) > 0 || len(c.ActivePluginInstances()) > 0
}

type DriverRef struct {
	Type            string // "cookie" or "open"
	Name            string
	Cookie          string
	RefreshToken    string
	AccessToken     string
	ExpiresIn       int64
	TokenObtainedAt int64
}

type DualDriverRef struct {
	Name   string
	Cookie *CookieRef
	Open   *OpenRef
}

type CookieRef struct {
	Name   string
	Cookie string
}

type OpenRef struct {
	Name            string
	RefreshToken    string
	AccessToken     string
	ExpiresIn       int64
	TokenObtainedAt int64
}

func (c *Config) FirstActiveDriver() *DriverRef {
	for i := range c.Cookies.MainCookies {
		if isActiveCookieEntry(&c.Cookies.MainCookies[i]) {
			entry := &c.Cookies.MainCookies[i]
			return &DriverRef{Type: "cookie", Name: entry.Name, Cookie: entry.Cookie}
		}
	}
	return nil
}

func (c *Config) FindDriverByName(name string) *DriverRef {
	if name == "" {
		return c.FirstActiveDriver()
	}
	for i := range c.Cookies.MainCookies {
		entry := &c.Cookies.MainCookies[i]
		if entry.Name == name && entry.Enabled && entry.Cookie != "" {
			return &DriverRef{Type: "cookie", Name: entry.Name, Cookie: entry.Cookie}
		}
	}
	if acc := c.FindLogicalMain115Account(name); acc != nil {
		entryName := strings.TrimSpace(acc.Entry.Name)
		if entryName == "" {
			entryName = acc.Name
		}
		return &DriverRef{Type: "cookie", Name: entryName, Cookie: acc.Entry.Cookie}
	}
	return nil
}

func (c *Config) FirstActiveDualDriver() *DualDriverRef {
	var cookieRef *CookieRef
	for i := range c.Cookies.MainCookies {
		if isActiveCookieEntry(&c.Cookies.MainCookies[i]) {
			entry := &c.Cookies.MainCookies[i]
			cookieRef = &CookieRef{Name: entry.Name, Cookie: entry.Cookie}
			break
		}
	}

	if cookieRef == nil {
		return nil
	}

	return &DualDriverRef{
		Name:   cookieRef.Name,
		Cookie: cookieRef,
	}
}

func (c *Config) FindDualDriverByName(name string) *DualDriverRef {
	if name == "" {
		return c.FirstActiveDualDriver()
	}

	var cookieRef *CookieRef
	for i := range c.Cookies.MainCookies {
		entry := &c.Cookies.MainCookies[i]
		if entry.Name == name && entry.Enabled && entry.Cookie != "" {
			cookieRef = &CookieRef{Name: entry.Name, Cookie: entry.Cookie}
			break
		}
	}

	if cookieRef == nil {
		if acc := c.FindLogicalMain115Account(name); acc != nil {
			entryName := strings.TrimSpace(acc.Entry.Name)
			if entryName == "" {
				entryName = acc.Name
			}
			cookieRef = &CookieRef{Name: entryName, Cookie: acc.Entry.Cookie}
		}
	}

	if cookieRef == nil {
		return nil
	}

	return &DualDriverRef{
		Name:   name,
		Cookie: cookieRef,
	}
}

func (c *Config) FindIdleDualDriverByName(name string, busy func(string) bool) *DualDriverRef {
	active := c.ActiveCookies()
	if len(active) == 0 {
		return nil
	}

	selectedIdx := -1
	var matchedLogical *Logical115Account
	if strings.TrimSpace(name) == "" {
		selectedIdx = 0
	} else {
		for i := range active {
			if active[i].Name == name {
				selectedIdx = i
				break
			}
		}
		if selectedIdx < 0 {
			matchedLogical = c.FindLogicalMain115Account(name)
			if matchedLogical == nil {
				return nil
			}
			for i := range active {
				if active[i].Cookie == matchedLogical.Entry.Cookie &&
					strings.EqualFold(strings.TrimSpace(active[i].Name), strings.TrimSpace(matchedLogical.Entry.Name)) {
					selectedIdx = i
					break
				}
			}
			if selectedIdx < 0 {
				return activeCookieRef(matchedLogical.Entry, 0)
			}
		}
	}

	selectedName := activeCookieDisplayName(active[selectedIdx], selectedIdx)
	if busy == nil || !busy(selectedName) {
		return activeCookieRef(active[selectedIdx], selectedIdx)
	}
	selectedUID := Extract115CookieUID(active[selectedIdx].Cookie)
	if selectedUID != "" {
		// Prefer another idle cookie belonging to the same 115 UID first.
		for i, entry := range active {
			if i == selectedIdx || Extract115CookieUID(entry.Cookie) != selectedUID {
				continue
			}
			candidateName := activeCookieDisplayName(entry, i)
			if !busy(candidateName) {
				return activeCookieRef(entry, i)
			}
		}
		// When the caller explicitly targeted a logical 115 account with a known UID,
		// do not silently cross over to a completely different 115 UID.
		if strings.TrimSpace(name) != "" {
			return activeCookieRef(active[selectedIdx], selectedIdx)
		}
	}
	for i, entry := range active {
		candidateName := activeCookieDisplayName(entry, i)
		if i == selectedIdx || busy(candidateName) {
			continue
		}
		return activeCookieRef(entry, i)
	}
	return activeCookieRef(active[selectedIdx], selectedIdx)
}

func activeCookieRef(entry CookieEntry, index int) *DualDriverRef {
	name := activeCookieDisplayName(entry, index)
	return &DualDriverRef{
		Name:   name,
		Cookie: &CookieRef{Name: name, Cookie: entry.Cookie},
	}
}

func activeCookieDisplayName(entry CookieEntry, index int) string {
	name := strings.TrimSpace(entry.Name)
	if name != "" {
		return name
	}
	return fmt.Sprintf("admin#%d", index+1)
}

func (c *Config) RedirectHost() string {
	return c.RedirectHostForPort(2083)
}

func (c *Config) RedirectHostForPort(port int) string {
	if port <= 0 {
		port = 2083
	}
	return "http://" + StandardSTRMHostForPort(c.System.Host, port)
}

func StandardSTRMHostForPort(host string, port int) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if port <= 0 {
		port = 2083
	}
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	host = strings.TrimRight(host, "/")
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return net.JoinHostPort(host, fmt.Sprint(port))
}

func (c *Config) CheckStrmReady() []string {
	var missing []string
	if isPlaceholder(c.System.Host) {
		missing = append(missing, "服务器地址未填写（请在「配置」中填写本机 IP 或域名）")
	}
	if !c.HasActiveDriver() {
		missing = append(missing, "没有可用的存储驱动（请启用 115 账号或 WebDAV/OpenList 网盘存储）")
	}
	if !c.hasEnabledStrmPath() {
		missing = append(missing, "还没有可用的 STRM 任务（请添加任务并填写网盘路径）")
	}
	return missing
}

func (c *Config) IsConfigured() bool {
	if !c.HasActiveDriver() {
		return false
	}
	if isPlaceholder(c.System.Host) {
		return false
	}
	return c.hasEnabledStrmPath()
}

func (c *Config) CollectWarnings() []string {
	var warns []string
	if !c.HasActiveDriver() {
		warns = append(warns, "还没有可用的 115 Cookie 账号或 WebDAV/OpenList 存储")
	}
	if isPlaceholder(c.System.Host) {
		warns = append(warns, "本机 IP 或域名未填写")
	}
	if !c.hasEnabledStrmPath() {
		warns = append(warns, "还没有可用的 STRM 任务")
	}
	return warns
}

func (c *Config) applyDefaults() {
	if c.Profile.DisplayName == "" {
		c.Profile.DisplayName = c.Admin.User
	}
	if c.Profile.Theme == "" {
		c.Profile.Theme = "dark"
	}
	if c.Profile.UITheme == "" {
		c.Profile.UITheme = "default"
	}
	if c.Emby.HexgateStrmPath == "" {
		c.Emby.HexgateStrmPath = "/strm"
	}
	if c.Emby.EmbyStrmPath == "" {
		c.Emby.EmbyStrmPath = c.Emby.HexgateStrmPath
	}
	if c.Emby.PlaybackPreheatEnabled == nil {
		enabled := true
		c.Emby.PlaybackPreheatEnabled = &enabled
	}
	if len(c.Emby.EventNotifyEvents) == 0 {
		c.Emby.EventNotifyEvents = []string{
			"playback.start",
			"playback.pause",
			"playback.resume",
			"playback.stop",
			"library.new",
			"library.deleted",
			"library.scan",
		}
	}
	if c.EmbyMonitor.CheckIntervalSeconds <= 0 {
		c.EmbyMonitor.CheckIntervalSeconds = 10
	}
	if c.EmbyMonitor.AlertThreshold <= 0 {
		c.EmbyMonitor.AlertThreshold = 2
	}
	switch strings.TrimSpace(c.EmbyMonitor.RiskAction) {
	case "audit", "stop_session", "disable_user":
	default:
		c.EmbyMonitor.RiskAction = "disable_user"
	}
	if c.EmbyMonitor.IPv6PrefixLength <= 0 || c.EmbyMonitor.IPv6PrefixLength > 128 {
		c.EmbyMonitor.IPv6PrefixLength = 64
	}
	if c.EmbyMonitor.ConcurrentStream.MaxStreams <= 0 {
		c.EmbyMonitor.ConcurrentStream.MaxStreams = 1
	}
	c.EmbyMonitor.ConcurrentStream.RiskAction = normalizeMonitorRiskAction(c.EmbyMonitor.ConcurrentStream.RiskAction, "stop_session")
	if c.EmbyMonitor.ConcurrentStream.CooldownSeconds <= 0 {
		c.EmbyMonitor.ConcurrentStream.CooldownSeconds = 60
	}
	c.EmbyMonitor.ClientControl.RiskAction = normalizeMonitorRiskAction(c.EmbyMonitor.ClientControl.RiskAction, "audit")
	if c.EmbyMonitor.ClientControl.CooldownSeconds <= 0 {
		c.EmbyMonitor.ClientControl.CooldownSeconds = 300
	}
	if c.IPLocation.TimeoutSeconds <= 0 {
		c.IPLocation.TimeoutSeconds = 10
	}
	if c.IPLocation.CacheTTLSeconds <= 0 {
		c.IPLocation.CacheTTLSeconds = 86400
	}
	if c.Cookies.CacheTTL <= 0 {
		c.Cookies.CacheTTL = 1800
	}
	if c.Cookies.StickyTTL <= 0 {
		c.Cookies.StickyTTL = 14400
	}
	if c.Cookies.QPS <= 0 {
		c.Cookies.QPS = 0.8
	}
	if c.Cookies.DownloadQPS <= 0 {
		c.Cookies.DownloadQPS = 1
	}
	c.Cookies.TransferMode = "on"
	if strings.TrimSpace(c.Cookies.InstantTransferDir) == "" {
		c.Cookies.InstantTransferDir = "/Hexgate"
	}
	for i := range c.Cookies.GuestCookies {
		if c.Cookies.GuestCookies[i].GuestCleanupLow <= 0 ||
			c.Cookies.GuestCookies[i].GuestCleanupLow >= 100 ||
			c.Cookies.GuestCookies[i].GuestCleanupHigh <= c.Cookies.GuestCookies[i].GuestCleanupLow ||
			c.Cookies.GuestCookies[i].GuestCleanupHigh > 100 {
			c.Cookies.GuestCookies[i].GuestCleanupLow = 70
			c.Cookies.GuestCookies[i].GuestCleanupHigh = 90
		}
	}
	if c.Strm.APIDelayMs <= 0 {
		c.Strm.APIDelayMs = 2000
	}
	if len(c.Strm.StrmExts) == 0 {
		c.Strm.StrmExts = []string{
			".mkv", ".mp4", ".avi", ".mov", ".wmv", ".webm", ".m4v", ".ts", ".m2ts", ".iso",
			".mp3", ".flac", ".wav", ".aac", ".ogg", ".wma", ".m4a", ".ape",
			".opus", ".alac", ".dsf", ".dff",
		}
	}
	if len(c.Strm.MetadataExts) == 0 {
		c.Strm.MetadataExts = []string{
			".ass", ".srt", ".ssa", ".sub", ".idx", ".vtt", ".nfo", ".jpg", ".jpeg", ".png",
		}
	}
	for i := range c.Strm.Tasks {
		if c.Strm.Tasks[i].OutputDir == "" {
			name := c.Strm.Tasks[i].Name
			if name == "" {
				name = fmt.Sprintf("task_%d", i+1)
			}
			c.Strm.Tasks[i].OutputDir = filepath.Join("/strm", name)
		}
		if c.Strm.Tasks[i].Mode == "" {
			c.Strm.Tasks[i].Mode = "skip"
		}
		switch strings.ToLower(strings.TrimSpace(c.Strm.Tasks[i].Mode)) {
		case "overwrite":
			c.Strm.Tasks[i].Mode = "overwrite"
		default:
			c.Strm.Tasks[i].Mode = "skip"
		}
		switch strings.ToLower(strings.TrimSpace(c.Strm.Tasks[i].StrmFormat)) {
		case "path", "pickcode":
			c.Strm.Tasks[i].StrmFormat = strings.ToLower(strings.TrimSpace(c.Strm.Tasks[i].StrmFormat))
		default:
			c.Strm.Tasks[i].StrmFormat = "pickcode"
		}
		switch strings.ToLower(strings.TrimSpace(c.Strm.Tasks[i].MediaType)) {
		case "movie", "tv":
			c.Strm.Tasks[i].MediaType = strings.ToLower(strings.TrimSpace(c.Strm.Tasks[i].MediaType))
		default:
			c.Strm.Tasks[i].MediaType = "auto"
		}
		if c.Strm.Tasks[i].RedirectPort <= 0 {
			c.Strm.Tasks[i].RedirectPort = 2083
		}
	}
	for i := range c.Upload.Tasks {
		if c.Upload.Tasks[i].ConflictMode == "" {
			c.Upload.Tasks[i].ConflictMode = "skip"
		}
	}
	if len(c.FileManager.LocalRoots) == 0 {
		c.FileManager.LocalRoots = []FileManagerRoot{
			{Name: "媒体目录", Path: "/media"},
			{Name: "STRM目录", Path: "/strm"},
		}
	}
	if c.Organizer.Language == "" {
		c.Organizer.Language = "zh-CN"
	}
	if c.Organizer.Region == "" {
		c.Organizer.Region = "CN"
	}
	if len(c.Movie) == 0 {
		c.Movie = CategoryPolicy{
			{Name: "动画电影", GenreIDs: "16"},
			{Name: "华语电影", OriginalLanguage: "zh,cn,bo,za"},
			{Name: "外语电影"},
		}
	}
	if len(c.TV) == 0 {
		c.TV = CategoryPolicy{
			{Name: "国漫", GenreIDs: "16", OriginCountry: "CN,TW,HK"},
			{Name: "日番", GenreIDs: "16", OriginCountry: "JP"},
			{Name: "纪录片", GenreIDs: "99"},
			{Name: "儿童", GenreIDs: "10762"},
			{Name: "综艺", GenreIDs: "10764,10767"},
			{Name: "国产剧", OriginCountry: "CN,TW,HK"},
			{Name: "欧美剧", OriginCountry: "US,FR,GB,DE,ES,IT,NL,PT,RU,UK"},
			{Name: "日韩剧", OriginCountry: "JP,KP,KR,TH,IN,SG"},
			{Name: "未分类"},
		}
	}
	if !c.Organizer.ShareTransfer.AutoOrganize && !c.Organizer.ShareTransfer.AutoGenerateStrm && c.Organizer.ShareTransfer.SavePath == "" {
		c.Organizer.ShareTransfer.AutoOrganize = true
		c.Organizer.ShareTransfer.AutoGenerateStrm = true
	}
	c.Organizer.ShareTransfer.SavePath = DefaultTransferInboxDir
	c.HexPool.ReceiveDir = DefaultTransferInboxDir
	for i := range c.Organizer.Tasks {
		if c.Organizer.Tasks[i].TaskType == "" {
			c.Organizer.Tasks[i].TaskType = "cloud"
		}
		if c.Organizer.Tasks[i].LocalMode == "" {
			c.Organizer.Tasks[i].LocalMode = "copy"
		}
		if c.Organizer.Tasks[i].CronExpr == "" {
			c.Organizer.Tasks[i].CronExpr = "*/10 * * * *"
		}
		if c.Organizer.Tasks[i].MinVideoSizeMB <= 0 {
			c.Organizer.Tasks[i].MinVideoSizeMB = 100
		}
	}
	for i := range c.Open115.Accounts {
		if c.Open115.Accounts[i].Role == "" {
			c.Open115.Accounts[i].Role = "admin"
		}
	}
	if c.Notification.Type == "" {
		c.Notification.Type = "all"
	}
	if c.Notification.Events == nil {
		c.Notification.Events = []string{"playback", "strm", "organizer", "upload", "resource_subscriber", "account", "emby", "system"}
	}
	if c.Notification.Email.Port == "" {
		c.Notification.Email.Port = "587"
	}
	for i := range c.Notification.Barks {
		if c.Notification.Barks[i].Name == "" {
			c.Notification.Barks[i].Name = fmt.Sprintf("通知 #%d", i+1)
		}
	}
	for i := range c.Notification.Webhooks {
		if c.Notification.Webhooks[i].Name == "" {
			c.Notification.Webhooks[i].Name = fmt.Sprintf("通知 #%d", len(c.Notification.Barks)+i+1)
		}
	}
	for i := range c.Notification.ServerChans {
		if c.Notification.ServerChans[i].Name == "" {
			c.Notification.ServerChans[i].Name = fmt.Sprintf("通知 #%d", len(c.Notification.Barks)+len(c.Notification.Webhooks)+i+1)
		}
	}
	for i := range c.Notification.WeChatWorkApps {
		if c.Notification.WeChatWorkApps[i].Name == "" {
			c.Notification.WeChatWorkApps[i].Name = fmt.Sprintf("通知 #%d", len(c.Notification.Barks)+len(c.Notification.Webhooks)+len(c.Notification.ServerChans)+i+1)
		}
	}
	c.applyPluginDefaults()
}

func Load(path string) (*Config, error) {
	return load(path)
}

func load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件失败: %w\n  请确保 config.yaml 存在于 %s", err, path)
	}

	cfg := &Config{}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}

	cfg.applyDefaults()
	return cfg, nil
}

func Save(path string, cfg *Config) error {
	return withConfigLock(path, func() error { return save(path, cfg) })
}

func Update(path string, update func(*Config) error) error {
	return withConfigLock(path, func() error {
		cfg, err := load(path)
		if err != nil {
			return err
		}
		if err := update(cfg); err != nil {
			return err
		}
		return save(path, cfg)
	})
}

func withConfigLock(path string, fn func() error) error {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("打开配置锁失败: %w", err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return fmt.Errorf("锁定配置失败: %w", err)
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN) //nolint:errcheck
	return fn()
}

func save(path string, cfg *Config) error {
	cfg.applyDefaults()
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("创建配置临时文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("设置配置文件权限失败: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("写入配置临时文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("同步配置临时文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭配置临时文件失败: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("替换配置文件失败: %w", err)
	}
	return nil
}
