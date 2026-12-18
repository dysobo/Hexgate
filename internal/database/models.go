package database

import (
	"time"
)

type File struct {
	ID         string    `gorm:"primaryKey;column:fid" json:"fid"`
	CID        string    `gorm:"column:cid;index:idx_files_cid" json:"cid"`
	Name       string    `gorm:"column:name;index:idx_files_name" json:"name"`
	Path       string    `gorm:"column:path;uniqueIndex:idx_files_path" json:"path"`
	Size       int64     `gorm:"column:size" json:"size"`
	PickCode   string    `gorm:"column:pick_code;index:idx_files_pick_code" json:"pick_code"`
	Sha1       string    `gorm:"column:sha1;index:idx_files_sha1" json:"sha1"`
	IsDir      int       `gorm:"column:is_dir" json:"is_dir"`
	Type       int       `gorm:"column:type" json:"type"`
	ModTime    int64     `gorm:"column:mod_time" json:"mod_time"`
	CreateTime int64     `gorm:"column:create_time" json:"create_time"`
	ThumbURL   string    `gorm:"column:thumb_url" json:"thumb_url"`
	CreatedAt  time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt  time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (File) TableName() string { return "files" }

type RemoteDirCache struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	DriverName string    `gorm:"uniqueIndex:idx_remote_dir_cache_driver_path;size:128" json:"driver_name"`
	DriverType string    `gorm:"size:32" json:"driver_type"`
	Path       string    `gorm:"uniqueIndex:idx_remote_dir_cache_driver_path;size:1024" json:"path"`
	FolderID   string    `gorm:"size:128" json:"folder_id"`
	UpdatedAt  time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (RemoteDirCache) TableName() string { return "remote_dir_cache" }

type RemoteFolderCache struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	DriverName string    `gorm:"uniqueIndex:idx_remote_folder_cache_driver_path;index:idx_remote_folder_cache_parent;size:128" json:"driver_name"`
	DriverType string    `gorm:"size:32" json:"driver_type"`
	ParentPath string    `gorm:"index:idx_remote_folder_cache_parent;size:1024" json:"parent_path"`
	Path       string    `gorm:"uniqueIndex:idx_remote_folder_cache_driver_path;size:1024" json:"path"`
	FolderID   string    `gorm:"size:128" json:"folder_id"`
	Name       string    `gorm:"size:512" json:"name"`
	UpdatedAt  time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (RemoteFolderCache) TableName() string { return "remote_folder_cache" }

type RemoteFileDirCache struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	DriverName string    `gorm:"uniqueIndex:idx_remote_file_dir_cache_driver_path;size:128" json:"driver_name"`
	Path       string    `gorm:"uniqueIndex:idx_remote_file_dir_cache_driver_path;size:1024" json:"path"`
	FolderID   string    `gorm:"size:128" json:"folder_id"`
	UpdatedAt  time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (RemoteFileDirCache) TableName() string { return "remote_file_dir_cache" }

type RemoteFileCache struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	DriverName string    `gorm:"uniqueIndex:idx_remote_file_cache_driver_path;index:idx_remote_file_cache_parent;size:128" json:"driver_name"`
	ParentPath string    `gorm:"index:idx_remote_file_cache_parent;size:1024" json:"parent_path"`
	Path       string    `gorm:"uniqueIndex:idx_remote_file_cache_driver_path;size:1024" json:"path"`
	FileID     string    `gorm:"size:128" json:"file_id"`
	ParentID   string    `gorm:"size:128" json:"parent_id"`
	Name       string    `gorm:"size:512" json:"name"`
	IsDir      bool      `json:"is_dir"`
	Size       int64     `json:"size"`
	ModifiedAt int64     `json:"modified_at"`
	PickCode   string    `gorm:"size:128" json:"pick_code"`
	SHA1       string    `gorm:"size:64" json:"sha1"`
	UpdatedAt  time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (RemoteFileCache) TableName() string { return "remote_file_cache" }

type PathPickCode struct {
	ID                uint      `gorm:"primaryKey" json:"id"`
	Path              string    `gorm:"uniqueIndex:idx_path_pickcode_path;size:1024" json:"path"`
	PickCode          string    `gorm:"index:idx_path_pickcode_pickcode;size:64" json:"pick_code"`
	BindingGeneration int64     `gorm:"index:idx_path_pickcode_gen;default:0" json:"binding_generation"`
	UpdatedAt         time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (PathPickCode) TableName() string { return "path_pickcode" }

type EmbyPathCache struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	ItemID    string    `gorm:"uniqueIndex:idx_emby_path_item_id;size:64" json:"item_id"`
	Path115   string    `gorm:"column:path_115;size:1024" json:"path_115"`
	UpdatedAt time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (EmbyPathCache) TableName() string { return "emby_path_cache" }

type EmbyShadowEpisode struct {
	ID                uint       `gorm:"primaryKey" json:"id"`
	ItemID            string     `gorm:"index:idx_emby_shadow_episode_item;size:64" json:"item_id"`
	SeriesID          string     `gorm:"index:idx_emby_shadow_episode_series;size:64" json:"series_id"`
	SeriesName        string     `gorm:"size:512" json:"series_name"`
	TMDBID            int        `gorm:"index:idx_emby_shadow_episode_tmdb;uniqueIndex:idx_emby_shadow_episode_unique" json:"tmdb_id"`
	SeasonNumber      int        `gorm:"uniqueIndex:idx_emby_shadow_episode_unique" json:"season_number"`
	EpisodeNumber     int        `gorm:"uniqueIndex:idx_emby_shadow_episode_unique" json:"episode_number"`
	Path              string     `gorm:"size:1024" json:"path"`
	EmbyDateCreated   *time.Time `json:"emby_date_created"`
	EmbyDateLastSaved *time.Time `json:"emby_date_last_saved"`
	SeenAt            time.Time  `gorm:"index:idx_emby_shadow_episode_seen" json:"seen_at"`
	CreatedAt         time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt         time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (EmbyShadowEpisode) TableName() string { return "emby_shadow_episodes" }

type EmbyShadowSyncState struct {
	ID         uint       `gorm:"primaryKey" json:"id"`
	Name       string     `gorm:"uniqueIndex:idx_emby_shadow_sync_state_name;size:64" json:"name"`
	LastSynced *time.Time `json:"last_synced"`
	UpdatedAt  time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
	CreatedAt  time.Time  `gorm:"autoCreateTime" json:"created_at"`
}

func (EmbyShadowSyncState) TableName() string { return "emby_shadow_sync_state" }

type TransferLog struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Path      string    `gorm:"index:idx_transfer_logs_path;size:1024" json:"path"`
	Src       string    `gorm:"size:1024" json:"src"`
	Dst       string    `gorm:"size:1024" json:"dst"`
	Status    string    `gorm:"index:idx_transfer_logs_status;size:32" json:"status"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (TransferLog) TableName() string { return "transfer_logs" }

type ShareTransferSnapshot struct {
	ID            uint      `gorm:"primaryKey" json:"id"`
	PipelineJobID uint      `json:"pipeline_job_id"`
	ShareCode     string    `gorm:"index:idx_share_transfer_snapshots_lookup;size:128" json:"share_code"`
	ReceiveCode   string    `gorm:"size:128" json:"receive_code"`
	SavePath      string    `gorm:"index:idx_share_transfer_snapshots_lookup;size:1024" json:"save_path"`
	TaskIndex     int       `gorm:"index:idx_share_transfer_snapshots_task" json:"task_index"`
	TopLevelJSON  string    `gorm:"type:text" json:"top_level_json"`
	FilesJSON     string    `gorm:"type:text" json:"files_json"`
	Status        string    `gorm:"index:idx_share_transfer_snapshots_status;size:32" json:"status"`
	SkippedCount  int       `json:"skipped_count"`
	PendingCount  int       `json:"pending_count"`
	CreatedAt     time.Time `gorm:"autoCreateTime;index:idx_share_transfer_snapshots_created" json:"created_at"`
	UpdatedAt     time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (ShareTransferSnapshot) TableName() string { return "share_transfer_snapshots" }

type ShareTransferOriginalName struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	OriginalName   string    `gorm:"size:512" json:"original_name"`
	NormalizedName string    `gorm:"uniqueIndex:idx_share_transfer_original_names_normalized;size:512" json:"normalized_name"`
	OriginalPath   string    `gorm:"size:1024" json:"original_path"`
	ShareCode      string    `gorm:"index:idx_share_transfer_original_names_share;size:128" json:"share_code"`
	SavePath       string    `gorm:"size:1024" json:"save_path"`
	CreatedAt      time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt      time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (ShareTransferOriginalName) TableName() string { return "share_transfer_original_names" }

type OrganizerRecord struct {
	ID                 uint      `gorm:"primaryKey" json:"id"`
	PipelineJobID      uint      `json:"pipeline_job_id"`
	TaskIndex          int       `gorm:"index:idx_organizer_records_task" json:"task_index"`
	TaskName           string    `gorm:"size:128" json:"task_name"`
	MediaType          string    `gorm:"index:idx_organizer_records_media_type;size:16" json:"media_type"`
	Status             string    `gorm:"index:idx_organizer_records_status;size:32" json:"status"`
	OriginalName       string    `gorm:"size:512" json:"original_name"`
	OriginalPath       string    `gorm:"index:idx_organizer_records_original_path;size:1024" json:"original_path"`
	CurrentPath        string    `gorm:"index:idx_organizer_records_current_path;size:1024" json:"current_path"`
	RemoteFileID       string    `gorm:"size:32" json:"remote_file_id"`
	PickCode           string    `gorm:"size:64" json:"pick_code"`
	SHA1               string    `gorm:"size:64" json:"sha1"`
	FileSize           int64     `json:"file_size"`
	TargetName         string    `gorm:"size:512" json:"target_name"`
	TargetPath         string    `gorm:"size:1024" json:"target_path"`
	TMDBID             int       `gorm:"index:idx_organizer_records_tmdb_id" json:"tmdb_id"`
	TMDBTitle          string    `gorm:"size:512" json:"tmdb_title"`
	TMDBYear           int       `json:"tmdb_year"`
	Season             int       `json:"season"`
	Episode            int       `json:"episode"`
	Quality            string    `gorm:"size:64" json:"quality"`
	Source             string    `gorm:"size:64" json:"source"`
	VideoCodec         string    `gorm:"size:64" json:"video_codec"`
	Message            string    `gorm:"size:1024" json:"message"`
	ManualOverride     bool      `gorm:"index:idx_organizer_records_manual" json:"manual_override"`
	IdentityConfidence string    `gorm:"-" json:"identity_confidence,omitempty"`
	ReviewReason       string    `gorm:"-" json:"review_reason,omitempty"`
	CreatedAt          time.Time `gorm:"autoCreateTime;index:idx_organizer_records_created" json:"created_at"`
	UpdatedAt          time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (OrganizerRecord) TableName() string { return "organizer_records" }

const (
	MediaPipelineStageTransfer  = "transfer"
	MediaPipelineStageOrganize  = "organize"
	MediaPipelineStageSTRM      = "strm"
	MediaPipelineStageCompleted = "completed"

	MediaPipelineStatusPending     = "pending"
	MediaPipelineStatusRunning     = "running"
	MediaPipelineStatusSucceeded   = "succeeded"
	MediaPipelineStatusFailed      = "failed"
	MediaPipelineStatusNeedsReview = "needs_review"
	MediaPipelineStatusCancelled   = "cancelled"
)

// MediaPipelineJob is the durable source of truth for one transfer-to-STRM flow.
// Identity fields are immutable after creation for locked jobs.
type MediaPipelineJob struct {
	ID                  uint       `gorm:"primaryKey" json:"id"`
	CorrelationID       string     `gorm:"uniqueIndex:idx_media_pipeline_jobs_correlation;size:64" json:"correlation_id"`
	IdentityMode        string     `gorm:"size:16" json:"identity_mode"`
	Origin              string     `gorm:"size:32" json:"origin"`
	SubscriptionID      uint       `gorm:"index:idx_media_pipeline_jobs_subscription" json:"subscription_id"`
	MediaRequestID      uint       `gorm:"index:idx_media_pipeline_jobs_media_request" json:"media_request_id"`
	MediaType           string     `gorm:"index:idx_media_pipeline_jobs_media;size:16" json:"media_type"`
	TMDBID              int        `gorm:"index:idx_media_pipeline_jobs_media" json:"tmdb_id"`
	CanonicalTitle      string     `gorm:"size:512" json:"canonical_title"`
	OriginalTitle       string     `gorm:"size:512" json:"original_title"`
	MediaYear           int        `json:"media_year"`
	SeasonNumber        *int       `json:"season_number"`
	StartEpisodeNumber  int        `json:"start_episode_number"`
	TotalEpisodeCount   int        `json:"total_episode_count"`
	OrganizerTaskIndex  int        `json:"organizer_task_index"`
	STRMTaskIndexesJSON string     `gorm:"type:text" json:"strm_task_indexes_json"`
	AutoOrganize        bool       `json:"auto_organize"`
	AutoGenerateSTRM    bool       `json:"auto_generate_strm"`
	OverwriteExisting   bool       `json:"overwrite_existing"`
	SnapshotID          uint       `gorm:"index:idx_media_pipeline_jobs_snapshot" json:"snapshot_id"`
	Stage               string     `gorm:"index:idx_media_pipeline_jobs_state;size:32" json:"stage"`
	Status              string     `gorm:"index:idx_media_pipeline_jobs_state;size:32" json:"status"`
	ErrorCode           string     `gorm:"size:64" json:"error_code"`
	ErrorMessage        string     `gorm:"type:text" json:"error_message"`
	Attempts            int        `json:"attempts"`
	LastAttemptAt       *time.Time `json:"last_attempt_at"`
	CreatedAt           time.Time  `gorm:"autoCreateTime;index:idx_media_pipeline_jobs_created" json:"created_at"`
	UpdatedAt           time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (MediaPipelineJob) TableName() string { return "media_pipeline_jobs" }

type UploadRecord struct {
	ID                uint      `gorm:"primaryKey" json:"id"`
	TaskName          string    `gorm:"index:idx_upload_records_task;size:128" json:"task_name"`
	DriverName        string    `gorm:"size:128" json:"driver_name"`
	BindingGeneration int64     `gorm:"index:idx_upload_records_gen;default:0" json:"binding_generation"`
	FileName          string    `gorm:"size:512" json:"file_name"`
	FilePath          string    `gorm:"size:1024" json:"file_path"`
	RemotePath        string    `gorm:"size:1024" json:"remote_path"`
	FileSize          int64     `json:"file_size"`
	Sha1              string    `gorm:"size:64" json:"sha1"`
	ED2K              string    `gorm:"column:ed2k;size:1024" json:"ed2k"`
	Status            string    `gorm:"index:idx_upload_records_status;size:32" json:"status"`
	UploadType        string    `gorm:"size:32" json:"upload_type"`
	Message           string    `gorm:"size:512" json:"message"`
	CreatedAt         time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt         time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (UploadRecord) TableName() string { return "upload_records" }

type SystemLog struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Level     string    `gorm:"index:idx_system_logs_level;index:idx_system_logs_level_created,priority:1;size:16" json:"level"`
	Category  string    `gorm:"index:idx_system_logs_category;index:idx_system_logs_category_created,priority:1;size:64" json:"category"`
	Message   string    `gorm:"type:text" json:"message"`
	Metadata  string    `gorm:"type:text" json:"metadata"`
	CreatedAt time.Time `gorm:"autoCreateTime;index:idx_system_logs_created;index:idx_system_logs_level_created,priority:2;index:idx_system_logs_category_created,priority:2" json:"created_at"`
}

func (SystemLog) TableName() string { return "system_logs" }

type EmbyRiskEvent struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	RuleType     string    `gorm:"index:idx_emby_risk_events_rule;size:64" json:"rule_type"`
	Action       string    `gorm:"index:idx_emby_risk_events_action;size:32" json:"action"`
	Result       string    `gorm:"index:idx_emby_risk_events_result;size:32" json:"result"`
	EmbyUserID   string    `gorm:"index:idx_emby_risk_events_user;size:128" json:"emby_user_id"`
	EmbyUserName string    `gorm:"size:128" json:"emby_user_name"`
	SessionID    string    `gorm:"size:128" json:"session_id"`
	ItemID       string    `gorm:"size:128" json:"item_id"`
	Media        string    `gorm:"size:512" json:"media"`
	Source       string    `gorm:"size:1024" json:"source"`
	Driver       string    `gorm:"size:128" json:"driver"`
	IP           string    `gorm:"size:64" json:"ip"`
	Network      string    `gorm:"size:128" json:"network"`
	Location     string    `gorm:"size:256" json:"location"`
	Client       string    `gorm:"size:128" json:"client"`
	Device       string    `gorm:"size:128" json:"device"`
	ActiveCount  int       `json:"active_count"`
	Threshold    int       `json:"threshold"`
	Message      string    `gorm:"type:text" json:"message"`
	Details      string    `gorm:"type:text" json:"details"`
	CreatedAt    time.Time `gorm:"autoCreateTime;index:idx_emby_risk_events_created" json:"created_at"`
}

func (EmbyRiskEvent) TableName() string { return "emby_risk_events" }

type EmbyPlaybackSession struct {
	ID                  uint       `gorm:"primaryKey" json:"id"`
	SessionID           string     `gorm:"index:idx_emby_playback_sessions_session;size:128" json:"session_id"`
	EmbyUserID          string     `gorm:"index:idx_emby_playback_sessions_user;size:128" json:"emby_user_id"`
	EmbyUserName        string     `gorm:"size:128" json:"emby_user_name"`
	ItemID              string     `gorm:"index:idx_emby_playback_sessions_item;size:128" json:"item_id"`
	Media               string     `gorm:"size:512" json:"media"`
	Source              string     `gorm:"size:1024" json:"source"`
	Driver              string     `gorm:"size:128" json:"driver"`
	IP                  string     `gorm:"size:64" json:"ip"`
	Network             string     `gorm:"index:idx_emby_playback_sessions_network;size:128" json:"network"`
	Location            string     `gorm:"size:256" json:"location"`
	Client              string     `gorm:"size:128" json:"client"`
	Device              string     `gorm:"size:128" json:"device"`
	StartedAt           time.Time  `gorm:"index:idx_emby_playback_sessions_started" json:"started_at"`
	EndedAt             *time.Time `gorm:"index:idx_emby_playback_sessions_ended" json:"ended_at,omitempty"`
	DurationSeconds     int64      `json:"duration_seconds"`
	LastProgressPercent float64    `json:"last_progress_percent"`
	CreatedAt           time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt           time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (EmbyPlaybackSession) TableName() string { return "emby_playback_sessions" }

type EmbyClientCandidateIgnore struct {
	ID        string    `gorm:"primaryKey;size:40" json:"id"`
	Client    string    `gorm:"size:128" json:"client"`
	Device    string    `gorm:"size:128" json:"device"`
	CreatedAt time.Time `gorm:"autoCreateTime" json:"created_at"`
}

func (EmbyClientCandidateIgnore) TableName() string { return "emby_client_candidate_ignores" }

type StrmTaskRecord struct {
	ID                uint       `gorm:"primaryKey" json:"id"`
	TaskName          string     `gorm:"index:idx_strm_task_records_task;size:128" json:"task_name"`
	BindingGeneration int64      `gorm:"index:idx_strm_task_records_gen;default:0" json:"binding_generation"`
	Status            string     `gorm:"index:idx_strm_task_records_status;size:32" json:"status"`
	TotalFiles        int        `json:"total_files"`
	ProcessedFiles    int        `json:"processed_files"`
	ErrorMessage      string     `gorm:"size:1024" json:"error_message"`
	StartedAt         *time.Time `json:"started_at"`
	CompletedAt       *time.Time `json:"completed_at"`
	CreatedAt         time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt         time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (StrmTaskRecord) TableName() string { return "strm_task_records" }

type ApiRequestLog struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	EventType    string    `gorm:"index:idx_api_request_logs_event_type;size:64" json:"event_type"`
	Category     string    `gorm:"index:idx_api_request_logs_category;size:32" json:"category"`
	Method       string    `gorm:"size:16" json:"method"`
	URL          string    `gorm:"size:512" json:"url"`
	StatusCode   int       `json:"status_code"`
	DriverType   string    `gorm:"index:idx_api_request_logs_driver_type;size:16" json:"driver_type"`
	AccountName  string    `gorm:"index:idx_api_request_logs_account;size:128" json:"account_name"`
	Duration     int64     `json:"duration"`
	IsSuccess    bool      `gorm:"index:idx_api_request_logs_success" json:"is_success"`
	ErrorMsg     string    `gorm:"size:512" json:"error_msg"`
	RequestSize  int64     `json:"request_size"`
	ResponseSize int64     `json:"response_size"`
	ClientIP     string    `gorm:"size:64" json:"client_ip"`
	Extra        string    `gorm:"type:text" json:"extra"`
	CreatedAt    time.Time `gorm:"autoCreateTime;index:idx_api_request_logs_created" json:"created_at"`
}

func (ApiRequestLog) TableName() string { return "api_request_logs" }

type IPLocationCache struct {
	IP         string     `gorm:"primaryKey;size:64" json:"ip"`
	Provider   string     `gorm:"size:64" json:"provider"`
	Location   string     `gorm:"size:256" json:"location"`
	District   string     `gorm:"size:128" json:"district"`
	Street     string     `gorm:"size:256" json:"street"`
	ISP        string     `gorm:"size:128" json:"isp"`
	Latitude   *float64   `json:"latitude"`
	Longitude  *float64   `json:"longitude"`
	Formatted  string     `gorm:"size:512" json:"formatted"`
	UploadedAt *time.Time `gorm:"index" json:"uploaded_at"`
	ExpiresAt  time.Time  `gorm:"index" json:"expires_at"`
	CreatedAt  time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt  time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (IPLocationCache) TableName() string { return "ip_location_cache" }

type EmbyUserAccount struct {
	ID                uint       `gorm:"primaryKey" json:"id"`
	EmbyUserID        string     `gorm:"uniqueIndex:idx_emby_user_accounts_emby_user_id;size:128" json:"emby_user_id"`
	EmbyUserName      string     `gorm:"size:128" json:"emby_user_name"`
	DisplayName       string     `gorm:"size:128" json:"display_name"`
	Email             string     `gorm:"size:254" json:"email"`
	AvatarURL         string     `gorm:"size:2048" json:"avatar_url"`
	Theme             string     `gorm:"size:16" json:"theme"`
	UITheme           string     `gorm:"size:32" json:"ui_theme"`
	Role              string     `gorm:"size:32;default:user" json:"role"`
	Enabled           bool       `gorm:"default:true" json:"enabled"`
	ExpiresAt         *time.Time `gorm:"index" json:"expires_at,omitempty"`
	NeverExpires      bool       `gorm:"default:false" json:"never_expires"`
	IPThreshold       int        `gorm:"default:0" json:"ip_threshold"`
	Granules          int64      `gorm:"default:0" json:"granules"`
	InviteQuota       int        `gorm:"default:0" json:"invite_quota"`
	InviterEmbyUserID string     `gorm:"index;size:128" json:"inviter_emby_user_id"`
	LastCheckinDate   string     `gorm:"size:10" json:"last_checkin_date"`
	CheckinStreak     int        `gorm:"default:0" json:"checkin_streak"`
	Cookie            string     `gorm:"type:text" json:"-"`
	AccountName       string     `gorm:"size:128" json:"account_name"`
	AccountUserID     string     `gorm:"size:128" json:"account_user_id"`
	AccountUserName   string     `gorm:"size:128" json:"account_user_name"`
	BoundAt           *time.Time `json:"bound_at"`
	LastLoginAt       *time.Time `json:"last_login_at"`
	CreatedAt         time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt         time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (EmbyUserAccount) TableName() string { return "emby_user_accounts" }

type EmbyUserBanState struct {
	EmbyUserID   string     `gorm:"primaryKey;size:128" json:"emby_user_id"`
	EmbyUserName string     `gorm:"size:128" json:"emby_user_name"`
	Reason       string     `gorm:"size:64;index" json:"reason"`
	Active       bool       `gorm:"index;default:true" json:"active"`
	Message      string     `gorm:"type:text" json:"message"`
	CreatedAt    time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt    time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
	ClearedAt    *time.Time `json:"cleared_at,omitempty"`
}

func (EmbyUserBanState) TableName() string { return "emby_user_ban_states" }

type EmbyPlaybackOrder struct {
	OrderID         string     `gorm:"primaryKey;size:64" json:"order_id"`
	EmbyUserID      string     `gorm:"index;size:128" json:"emby_user_id"`
	EmbyUserName    string     `gorm:"size:128" json:"emby_user_name"`
	OrderType       string     `gorm:"index;size:32" json:"order_type"`
	PlanKey         string     `gorm:"size:32" json:"plan_key"`
	PlanName        string     `gorm:"size:64" json:"plan_name"`
	DurationDays    int        `json:"duration_days"`
	AmountCents     int        `json:"amount_cents"`
	PayType         string     `gorm:"size:32" json:"pay_type"`
	Provider        string     `gorm:"size:32" json:"provider"`
	ProviderOrderID string     `gorm:"size:128" json:"provider_order_id"`
	Status          string     `gorm:"index;size:32" json:"status"`
	PayURL          string     `gorm:"type:text" json:"pay_url,omitempty"`
	QRCode          string     `gorm:"type:text" json:"qr_code,omitempty"`
	NotifyRaw       string     `gorm:"type:text" json:"notify_raw,omitempty"`
	LastError       string     `gorm:"type:text" json:"last_error,omitempty"`
	CreatedAt       time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt       time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
	PaidAt          *time.Time `json:"paid_at,omitempty"`
	ExpiresAt       time.Time  `gorm:"index" json:"expires_at"`
}

func (EmbyPlaybackOrder) TableName() string { return "emby_playback_orders" }

type EmbyUserGroup struct {
	ID        string    `gorm:"primaryKey;size:64" json:"id"`
	Name      string    `gorm:"size:128;uniqueIndex:idx_emby_user_groups_name" json:"name"`
	CreatedAt time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (EmbyUserGroup) TableName() string { return "emby_user_groups" }

type EmbyUserGroupMember struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	GroupID   string    `gorm:"uniqueIndex:idx_emby_user_group_members_group_user;size:64" json:"group_id"`
	UserID    string    `gorm:"uniqueIndex:idx_emby_user_group_members_group_user;index:idx_emby_user_group_members_user;size:128" json:"user_id"`
	CreatedAt time.Time `gorm:"autoCreateTime" json:"created_at"`
}

func (EmbyUserGroupMember) TableName() string { return "emby_user_group_members" }

type EmbyInvite struct {
	Code                    string     `gorm:"primaryKey;size:32" json:"code"`
	TokenHash               string     `gorm:"index:idx_emby_invites_token_hash;size:64" json:"-"`
	TokenPrefix             string     `gorm:"size:16" json:"token_prefix"`
	ExpiresAt               time.Time  `gorm:"index:idx_emby_invites_expires" json:"expires_at"`
	MaxUses                 int        `json:"max_uses"`
	UsedCount               int        `json:"used_count"`
	GroupID                 string     `gorm:"size:64" json:"group_id"`
	LibraryScope            string     `gorm:"size:16;default:all" json:"library_scope"`
	AllowedLibraryIDsJSON   string     `gorm:"type:text" json:"allowed_library_ids_json"`
	AllowedLibraryNamesJSON string     `gorm:"type:text" json:"allowed_library_names_json"`
	AccountValidDays        int        `json:"account_valid_days"`
	AccountExpiryDate       *time.Time `json:"account_expiry_date,omitempty"`
	InviterEmbyUserID       string     `gorm:"index;size:128" json:"inviter_emby_user_id"`
	InviteeEmbyUserID       string     `gorm:"index;size:128" json:"invitee_emby_user_id"`
	InviteeEmbyUserName     string     `gorm:"size:128" json:"invitee_emby_user_name"`
	CostGranules            int64      `json:"cost_granules"`
	Note                    string     `gorm:"size:255" json:"note"`
	IsActive                bool       `gorm:"default:true" json:"is_active"`
	CreatedBy               string     `gorm:"size:128" json:"created_by"`
	CreatedAt               time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt               time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
	UsedAt                  *time.Time `json:"used_at"`
}

func (EmbyInvite) TableName() string { return "emby_invites" }

type WalletTransaction struct {
	ID             string    `gorm:"primaryKey;size:64" json:"id"`
	EmbyUserID     string    `gorm:"index;size:128" json:"emby_user_id"`
	EmbyUserName   string    `gorm:"size:128" json:"emby_user_name"`
	AmountGranules int64     `json:"amount_granules"`
	BalanceAfter   int64     `json:"balance_after"`
	Type           string    `gorm:"index;size:32" json:"type"`
	RelatedType    string    `gorm:"size:32" json:"related_type"`
	RelatedID      string    `gorm:"index;size:128" json:"related_id"`
	Note           string    `gorm:"type:text" json:"note"`
	Operator       string    `gorm:"size:128" json:"operator"`
	CreatedAt      time.Time `gorm:"autoCreateTime;index" json:"created_at"`
}

func (WalletTransaction) TableName() string { return "wallet_transactions" }

type ShopProduct struct {
	ID            string     `gorm:"primaryKey;size:64" json:"id"`
	Name          string     `gorm:"size:128" json:"name"`
	Description   string     `gorm:"type:text" json:"description"`
	ProductType   string     `gorm:"index;size:32" json:"product_type"`
	PriceGranules int64      `json:"price_granules"`
	DurationDays  int        `json:"duration_days"`
	Enabled       bool       `gorm:"index;default:true" json:"enabled"`
	SortOrder     int        `gorm:"index" json:"sort_order"`
	Stock         int        `json:"stock"`
	Sold          int        `json:"sold"`
	CreatedAt     time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt     time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
	DeletedAt     *time.Time `gorm:"index" json:"deleted_at,omitempty"`
}

func (ShopProduct) TableName() string { return "shop_products" }

type ShopOrder struct {
	OrderID       string     `gorm:"primaryKey;size:64" json:"order_id"`
	EmbyUserID    string     `gorm:"index;size:128" json:"emby_user_id"`
	EmbyUserName  string     `gorm:"size:128" json:"emby_user_name"`
	ProductID     string     `gorm:"index;size:64" json:"product_id"`
	ProductName   string     `gorm:"size:128" json:"product_name"`
	ProductType   string     `gorm:"index;size:32" json:"product_type"`
	PriceGranules int64      `json:"price_granules"`
	DurationDays  int        `json:"duration_days"`
	Status        string     `gorm:"index;size:32" json:"status"`
	GrantResult   string     `gorm:"type:text" json:"grant_result"`
	CreatedAt     time.Time  `gorm:"autoCreateTime;index" json:"created_at"`
	UpdatedAt     time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
	PaidAt        *time.Time `json:"paid_at,omitempty"`
}

func (ShopOrder) TableName() string { return "shop_orders" }

type CheckinRecord struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	EmbyUserID     string    `gorm:"uniqueIndex:idx_checkin_user_date;size:128" json:"emby_user_id"`
	EmbyUserName   string    `gorm:"size:128" json:"emby_user_name"`
	CheckinDate    string    `gorm:"uniqueIndex:idx_checkin_user_date;index;size:10" json:"checkin_date"`
	RewardGranules int64     `json:"reward_granules"`
	Streak         int       `json:"streak"`
	CreatedAt      time.Time `gorm:"autoCreateTime" json:"created_at"`
}

func (CheckinRecord) TableName() string { return "checkin_records" }

type WalletTopupOrder struct {
	OrderID         string     `gorm:"primaryKey;size:64" json:"order_id"`
	EmbyUserID      string     `gorm:"index;size:128" json:"emby_user_id"`
	EmbyUserName    string     `gorm:"size:128" json:"emby_user_name"`
	Granules        int64      `json:"granules"`
	AmountCents     int        `json:"amount_cents"`
	PayType         string     `gorm:"size:32" json:"pay_type"`
	Provider        string     `gorm:"size:32" json:"provider"`
	ProviderOrderID string     `gorm:"size:128" json:"provider_order_id"`
	Status          string     `gorm:"index;size:32" json:"status"`
	PayURL          string     `gorm:"type:text" json:"pay_url,omitempty"`
	QRCode          string     `gorm:"type:text" json:"qr_code,omitempty"`
	NotifyRaw       string     `gorm:"type:text" json:"notify_raw,omitempty"`
	LastError       string     `gorm:"type:text" json:"last_error,omitempty"`
	CreatedAt       time.Time  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt       time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
	PaidAt          *time.Time `json:"paid_at,omitempty"`
	ExpiresAt       time.Time  `gorm:"index" json:"expires_at"`
}

func (WalletTopupOrder) TableName() string { return "wallet_topup_orders" }

type EconomySetting struct {
	Key       string    `gorm:"primaryKey;size:64" json:"key"`
	Value     string    `gorm:"type:text" json:"value"`
	UpdatedAt time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (EconomySetting) TableName() string { return "economy_settings" }

const (
	PendingDeletionStatusPending  = "pending"
	PendingDeletionStatusRestored = "restored"
	PendingDeletionStatusPurged   = "purged"
	PendingDeletionStatusFailed   = "failed"
)

// PendingDeletion 表示进入延迟回收站/待人工确认清理队列的记录（借鉴 MovieClaw 延迟回收 + 批量熔断）。
type PendingDeletion struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	Source       string    `gorm:"size:32;index:idx_pending_deletions_source" json:"source"`
	DriverName   string    `gorm:"size:128" json:"driver_name"`
	RemoteFileID string    `gorm:"size:64;index:idx_pending_deletions_remote_id" json:"remote_file_id"`
	RemotePath   string    `gorm:"size:1024" json:"remote_path"`
	LocalPath    string    `gorm:"size:1024" json:"local_path"`
	SizeBytes    int64     `json:"size_bytes"`
	Reason       string    `gorm:"size:255" json:"reason"`
	Status       string    `gorm:"size:32;index:idx_pending_deletions_status" json:"status"`
	PurgeAfter   time.Time `gorm:"index:idx_pending_deletions_purge_after" json:"purge_after"`
	ErrorMessage string    `gorm:"size:1024" json:"error_message"`
	CreatedAt    time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt    time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (PendingDeletion) TableName() string { return "pending_deletions" }

// OrganizerCorrection 记录人工修正（Reorganize）纠错记忆，防止后续扫描/转存再次命中同一错误 TMDB ID。
type OrganizerCorrection struct {
	ID              uint      `gorm:"primaryKey" json:"id"`
	NormalizedTitle string    `gorm:"size:255;index:idx_org_correction_lookup" json:"normalized_title"`
	MediaYear       int       `gorm:"index:idx_org_correction_lookup" json:"media_year"`
	MediaType       string    `gorm:"size:16;index:idx_org_correction_lookup" json:"media_type"`
	BadTMDBID       int       `gorm:"index:idx_org_correction_bad" json:"bad_tmdb_id"`
	CorrectedTMDBID int       `json:"corrected_tmdb_id"`
	CorrectedTitle  string    `gorm:"size:255" json:"corrected_title"`
	CreatedAt       time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt       time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (OrganizerCorrection) TableName() string { return "organizer_corrections" }

// OrganizerRecordMeta 存储识别整理记录的身份置信度与复核提示（独立表以避免改动历史 organizer_records 表结构）。
type OrganizerRecordMeta struct {
	RecordID           uint      `gorm:"primaryKey" json:"record_id"`
	IdentityConfidence string    `gorm:"size:32" json:"identity_confidence"`
	ReviewReason       string    `gorm:"size:255" json:"review_reason"`
	CreatedAt          time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt          time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (OrganizerRecordMeta) TableName() string { return "organizer_record_metas" }

// UserPreference 持久化用户跨设备前端偏好（如订阅海报墙/详情卡视图、看板布局等）。
type UserPreference struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	UserKey   string    `gorm:"size:128;uniqueIndex:idx_user_pref_key" json:"user_key"`
	PrefKey   string    `gorm:"size:128;uniqueIndex:idx_user_pref_key" json:"pref_key"`
	ValueJSON string    `gorm:"type:text" json:"value_json"`
	UpdatedAt time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (UserPreference) TableName() string { return "user_preferences" }

// LogAnomalyThrottle 持久化异常告警指纹与冷却窗口，避免高频报错引发通知风暴。
type LogAnomalyThrottle struct {
	ID              uint      `gorm:"primaryKey" json:"id"`
	Fingerprint     string    `gorm:"size:128;uniqueIndex:idx_log_anomaly_fingerprint" json:"fingerprint"`
	Category        string    `gorm:"size:64;index:idx_log_anomaly_category" json:"category"`
	SampleTitle     string    `gorm:"size:255" json:"sample_title"`
	SuppressedCount int       `json:"suppressed_count"`
	FirstSeenAt     time.Time `json:"first_seen_at"`
	LastSeenAt      time.Time `json:"last_seen_at"`
	LastNotifiedAt  time.Time `json:"last_notified_at"`
	CooldownUntil   time.Time `gorm:"index:idx_log_anomaly_cooldown" json:"cooldown_until"`
	UpdatedAt       time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (LogAnomalyThrottle) TableName() string { return "log_anomaly_throttle" }

// CustomPTSiteAdapter 存储 .hexgate-site.json v1 自定义 PT 站点脚本适配包与独立密钥配置。
type CustomPTSiteAdapter struct {
	ID                  string    `gorm:"primaryKey;size:64" json:"id"`
	Name                string    `gorm:"size:128" json:"name"`
	Version             string    `gorm:"size:32" json:"version"`
	Description         string    `gorm:"type:text" json:"description"`
	Enabled             bool      `gorm:"default:false;index" json:"enabled"`
	PackageJSON         string    `gorm:"type:text" json:"package_json"`
	PreviousPackageJSON string    `gorm:"type:text" json:"-"`
	PreviousVersion     string    `gorm:"size:32" json:"previous_version"`
	SettingsJSON        string    `gorm:"type:text" json:"-"`
	CreatedAt           time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt           time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (CustomPTSiteAdapter) TableName() string { return "custom_pt_site_adapters" }

// BindingGenerationState 记录 115 账号或 STRM 任务的单调递增绑定代际号（以及全局高水位），
// 当换绑 115 账号或变更根目录时递增，用于隔离旧 CID / PickCode 缓存与过期任务。
type BindingGenerationState struct {
	ScopeKey           string    `gorm:"primaryKey;size:192" json:"scope_key"`
	Generation         int64     `gorm:"not null;default:1" json:"generation"`
	AccountFingerprint string    `gorm:"size:128" json:"account_fingerprint"`
	RootPath           string    `gorm:"size:1024" json:"root_path"`
	LastBumpReason     string    `gorm:"size:255" json:"last_bump_reason"`
	UpdatedAt          time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (BindingGenerationState) TableName() string { return "binding_generation_states" }

// StrmLifeEventState 按 115 账号持久化生活事件增量游标与轮询健康状态。
type StrmLifeEventState struct {
	AccountKey           string     `gorm:"primaryKey;size:192" json:"account_key"`
	BindingGeneration    int64      `gorm:"not null;default:1;index:idx_life_event_state_gen" json:"binding_generation"`
	Cursor               string     `gorm:"size:128" json:"cursor"`
	InitMode             string     `gorm:"size:32;default:'latest'" json:"init_mode"`
	LastPollAt           *time.Time `json:"last_poll_at,omitempty"`
	LastEventAt          *time.Time `json:"last_event_at,omitempty"`
	LastError            string     `gorm:"size:512" json:"last_error"`
	ConsecutiveFailures  int        `json:"consecutive_failures"`
	EventsProcessedTotal int64      `json:"events_processed_total"`
	UpdatedAt            time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (StrmLifeEventState) TableName() string { return "strm_life_event_state" }

// StrmLifeEventProcessed 按 (account_key, event_id) 做生活事件消费的幂等去重。
type StrmLifeEventProcessed struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	AccountKey  string    `gorm:"uniqueIndex:idx_life_event_processed_acct_ev;size:192" json:"account_key"`
	EventID     string    `gorm:"uniqueIndex:idx_life_event_processed_acct_ev;size:128" json:"event_id"`
	EventKind   string    `gorm:"size:32" json:"event_kind"`
	RemoteID    string    `gorm:"size:128" json:"remote_id"`
	FileName    string    `gorm:"size:512" json:"file_name"`
	ProcessedAt time.Time `gorm:"autoCreateTime;index:idx_life_event_processed_at" json:"processed_at"`
}

func (StrmLifeEventProcessed) TableName() string { return "strm_life_event_processed" }

// MediaSegment 缓存剧集/影片的片头片尾跳过时间段（intro / recap / credits / preview）。
type MediaSegment struct {
	ID            uint      `gorm:"primaryKey" json:"id"`
	ItemID        string    `gorm:"uniqueIndex:idx_media_segments_item_type;size:128;not null" json:"item_id"`
	SegmentType   string    `gorm:"uniqueIndex:idx_media_segments_item_type;size:32;not null" json:"segment_type"`
	SeriesID      string    `gorm:"index;size:128" json:"series_id"`
	SeriesKey     string    `gorm:"index:idx_media_segments_series_ep;size:128" json:"series_key"`
	SeriesName    string    `gorm:"size:255" json:"series_name"`
	EpisodeName   string    `gorm:"size:255" json:"episode_name"`
	IMDBID        string    `gorm:"index;size:64" json:"imdb_id"`
	TMDBID        int       `gorm:"index" json:"tmdb_id"`
	SeasonNumber  int       `gorm:"index:idx_media_segments_series_ep" json:"season_number"`
	EpisodeNumber int       `gorm:"index:idx_media_segments_series_ep" json:"episode_number"`
	StartMs       int64     `json:"start_ms"`
	EndMs         int64     `json:"end_ms"`
	Source        string    `gorm:"size:32;index" json:"source"` // manual | introdb | todb | upstream | none
	Confidence    float64   `json:"confidence"`
	Status        string    `gorm:"size:32;index" json:"status"` // ok | missing | anomaly
	AnomalyReason string    `gorm:"size:255" json:"anomaly_reason"`
	CheckedAt     time.Time `gorm:"index" json:"checked_at"`
	CreatedAt     time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt     time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (MediaSegment) TableName() string { return "media_segments" }

// MediaSeasonIntroMark 允许管理员按剧集某季从第 from_episode 集起手工覆盖片头跳过区间。
type MediaSeasonIntroMark struct {
	ID           uint      `gorm:"primaryKey" json:"id"`
	SeriesKey    string    `gorm:"uniqueIndex:idx_media_season_intro_mark;size:128;not null" json:"series_key"`
	SeriesName   string    `gorm:"size:255" json:"series_name"`
	TMDBID       int       `gorm:"index" json:"tmdb_id"`
	SeasonNumber int       `gorm:"uniqueIndex:idx_media_season_intro_mark;not null" json:"season_number"`
	FromEpisode  int       `gorm:"uniqueIndex:idx_media_season_intro_mark;not null;default:1" json:"from_episode"`
	IntroStartMs int64     `json:"intro_start_ms"`
	IntroEndMs   int64     `json:"intro_end_ms"`
	Note         string    `gorm:"size:255" json:"note"`
	CreatedAt    time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt    time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (MediaSeasonIntroMark) TableName() string { return "media_season_intro_marks" }

// SegmentSourceCircuitState 为 introdb / todb 等外部片头数据源独立维护熔断窗口与故障分类。
type SegmentSourceCircuitState struct {
	Source              string     `gorm:"primaryKey;size:32" json:"source"`
	Category            string     `gorm:"size:32" json:"category"` // "" | transient | rate_limit | auth
	ConsecutiveFailures int        `json:"consecutive_failures"`
	OpenUntil           *time.Time `json:"open_until,omitempty"`
	LastError           string     `gorm:"size:512" json:"last_error"`
	LastStatusCode      int        `json:"last_status_code"`
	LastFailureAt       *time.Time `json:"last_failure_at,omitempty"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty"`
	UpdatedAt           time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}

func (SegmentSourceCircuitState) TableName() string { return "segment_source_circuit_state" }

// SegmentBackfillQueue 按需回填队列，仅针对活跃观看、打开详情页、新入库或手工重检的剧集异步拉取分段。
type SegmentBackfillQueue struct {
	ItemID        string    `gorm:"primaryKey;size:128" json:"item_id"`
	SeriesID      string    `gorm:"size:128" json:"series_id"`
	SeriesKey     string    `gorm:"index;size:128" json:"series_key"`
	SeriesName    string    `gorm:"size:255" json:"series_name"`
	EpisodeName   string    `gorm:"size:255" json:"episode_name"`
	IMDBID        string    `gorm:"size:64" json:"imdb_id"`
	TMDBID        int       `json:"tmdb_id"`
	SeasonNumber  int       `json:"season_number"`
	EpisodeNumber int       `json:"episode_number"`
	Reason        string    `gorm:"size:32" json:"reason"` // playback | detail_view | new_item | manual_recheck
	Priority      int       `gorm:"index:idx_seg_backfill_poll" json:"priority"`
	Status        string    `gorm:"index:idx_seg_backfill_poll;size:32" json:"status"` // pending | processing | done | failed
	Attempts      int       `json:"attempts"`
	NextRetryAt   time.Time `gorm:"index:idx_seg_backfill_poll" json:"next_retry_at"`
	LastError     string    `gorm:"size:512" json:"last_error"`
	CreatedAt     time.Time `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt     time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

func (SegmentBackfillQueue) TableName() string { return "segment_backfill_queue" }
