package subscription

import (
	"context"
	"errors"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

// Sentinel errors returned by DeliveryBackend so L1/L2/L3/L4 routing reacts deterministically.
var (
	ErrShareExpired  = errors.New("share_expired")
	ErrShareBanned   = errors.New("share_banned")
	ErrQuotaExceeded = errors.New("quota_exceeded")
	ErrDeliveryUnsup = errors.New("delivery_unsupported")
	ErrLandingBrake  = errors.New("landing_brake_active")
)

// SourceInstanceDescriptor describes an active configured external source plugin instance.
type SourceInstanceDescriptor struct {
	ID           string
	Name         string
	PluginType   string
	Capabilities []vfsplugin.Capability
}

// SourceCatalog abstracts access to external UDS source plugins (PanSou, TG, Anime/Public BT, PT).
type SourceCatalog interface {
	ListActiveSources() []SourceInstanceDescriptor
	SearchSource(ctx context.Context, instanceID string, req vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error)
	FetchSourceFeed(ctx context.Context, instanceID string, req vfsplugin.SourceFeedRequest) (*vfsplugin.SourceItemsResponse, error)
	FetchSourcePayload(ctx context.Context, instanceID string, req vfsplugin.SourcePayloadRequest) (*vfsplugin.SourcePayloadResponse, error)
}

// SourceDetailCatalog is an optional extension of SourceCatalog for lazy per-candidate detail hydration.
type SourceDetailCatalog interface {
	GetSourceDetail(ctx context.Context, instanceID string, req vfsplugin.SourceDetailRequest) (*vfsplugin.SourceItem, error)
}

// DownloaderInstanceDescriptor describes an active configured external downloader plugin instance.
type DownloaderInstanceDescriptor struct {
	ID           string
	Name         string
	PluginType   string
	Capabilities []vfsplugin.Capability
}

// DownloaderCatalog abstracts access to external UDS downloader plugins (qBittorrent, Transmission).
type DownloaderCatalog interface {
	ListActiveDownloaders() []DownloaderInstanceDescriptor
	GetStatus(ctx context.Context, downloaderID string) (*vfsplugin.DownloaderStatusResponse, error)
	Submit(ctx context.Context, downloaderID string, req vfsplugin.DownloaderSubmitRequest) (*vfsplugin.DownloaderSubmitResponse, error)
	GetTorrent(ctx context.Context, downloaderID string, req vfsplugin.DownloaderGetRequest) (*vfsplugin.DownloaderTask, error)
	ListTasks(ctx context.Context, downloaderID string, req vfsplugin.DownloaderListRequest) (*vfsplugin.DownloaderListResponse, error)
	SetFileSelection(ctx context.Context, downloaderID string, req vfsplugin.DownloaderSelectFilesRequest) (*vfsplugin.DownloaderSelectFilesResponse, error)
	Resume(ctx context.Context, downloaderID, infoHash string) error
	SetLocation(ctx context.Context, downloaderID, infoHash, savePath string) error
	DeleteTasks(ctx context.Context, downloaderID string, req vfsplugin.DownloaderDeleteRequest) (*vfsplugin.DownloaderDeleteResponse, error)
	GetLimits(ctx context.Context, downloaderID string) (*vfsplugin.DownloaderLimits, error)
	SetLimits(ctx context.Context, downloaderID string, req vfsplugin.DownloaderLimits) (*vfsplugin.DownloaderLimits, error)
}

// DownloaderRecheckerCatalog is an optional extension of DownloaderCatalog for triggering
// local hash rechecks (used by reverse-probe path auto-detection).
type DownloaderRecheckerCatalog interface {
	Recheck(ctx context.Context, downloaderID, infoHash string) error
}

// ShareFileEntry represents one file inside a cloud share directory returned by share_list.
type ShareFileEntry struct {
	ID       string `json:"id"`
	ParentID string `json:"parent_id,omitempty"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	IsDir    bool   `json:"is_dir"`
	SHA1     string `json:"sha1,omitempty"`
}

// MediaPipelineHint passes locked TMDB identity and playback routing to Hexgate's organize/STRM pipeline.
type MediaPipelineHint struct {
	SubscriptionID     uint
	MediaType          string // "movie" | "tv"
	TMDBID             int
	CanonicalTitle     string
	OriginalTitle      string
	Year               int
	SeasonNumber       *int
	OrganizerTaskIndex *int
	StrmTaskIndexes    []int
	PlaybackStorageID  string
	Origin             string
	OverwriteExisting  bool
}

// ShareTransferRequest requests L1/L2 cloud share transfer on a target storage instance.
type ShareTransferRequest struct {
	StorageID    string
	ShareURL     string
	ReceiveCode  string
	Provider     string
	SavePath     string
	FileIDs      []string // optional: selective incremental transfer when supported
	FileNames    []string // optional: exact filenames corresponding to FileIDs for locked top-level snapshot
	PipelineHint MediaPipelineHint
}

// ShareTransferOutcome summarizes a completed L1/L2 cloud share transfer.
type ShareTransferOutcome struct {
	SavePath        string
	ReceivedFileIDs []string
	AlreadyReceived bool
	PipelineJobID   uint
	RemotePath      string
}

// CloudOfflineRequest submits a magnet/ed2k URL to a cloud storage's offline download queue.
type CloudOfflineRequest struct {
	StorageID    string
	URL          string
	SavePath     string
	PipelineHint MediaPipelineHint
}

// CloudOfflineStatus describes the polled state of a cloud offline download task.
type CloudOfflineStatus struct {
	State   string // "pending" | "running" | "completed" | "failed"
	Percent float64
	Message string
}

// CloudOfflineCompleteRequest triggers locked media pipeline organization after a cloud offline task completes.
type CloudOfflineCompleteRequest struct {
	StorageID    string
	TaskID       string
	SavePath     string
	ItemName     string // top-level file/folder name reported by the cloud offline task
	PipelineHint MediaPipelineHint
}

// CloudOfflinePipelineBackend is optionally implemented by DeliveryBackend to wire completed
// cloud offline tasks into Hexgate's locked MediaPipelineJob -> Organizer -> STRM pipeline.
type CloudOfflinePipelineBackend interface {
	CompleteCloudOfflinePipeline(ctx context.Context, req CloudOfflineCompleteRequest) (uint, error)
}

// StagedFilePlan describes a single locally staged file that has already been
// renamed according to Hexgate's organizer rules for direct cloud upload.
type StagedFilePlan struct {
	SourcePath       string
	StagedLocalPath  string
	StageRelPath     string
	RemoteDir        string
	RemoteFileName   string
	RemoteTargetPath string
	Skip             bool
	SkipReason       string
	MediaType        string
	TMDBID           int
	TMDBTitle        string
	TMDBYear         int
	Season           int
	Episode          int
	Quality          string
	Source           string
	VideoCodec       string
	Confidence       string
}

// StageRenamePlan describes the pre-upload local hardlink rename plan for an attempt.
type StageRenamePlan struct {
	DirectUpload bool
	TaskIndex    int
	RemoteRoot   string
	Files        []StagedFilePlan
}

// StageRenamePlanner is optionally implemented by DeliveryBackend so PT staging can
// hardlink files directly under their final canonical organizer paths and upload
// straight to the final cloud directory (skipping cloud staging & secondary move/rename).
type StageRenamePlanner interface {
	PlanStagedRename(ctx context.Context, req StageUploadRequest) (*StageRenamePlan, error)
}

// StageUploadRequest requests uploading a locally staged hardlink directory into cloud storage
// and chaining Hexgate's organizer + Cloud STRM pipeline.
type StageUploadRequest struct {
	StorageID       string
	LocalStageDir   string
	RemoteDir       string
	Files           []string // relative or absolute file paths inside LocalStageDir
	PipelineHint    MediaPipelineHint
	DirectUpload    bool
	DirectTaskIndex int
	PlannedFiles    []StagedFilePlan
}

// StageUploadOutcome summarizes a completed L4 staged upload into cloud storage.
type StageUploadOutcome struct {
	UploadedFiles int
	RemotePath    string
	PipelineJobID uint
}

// PipelineJobState reports the status and organized target paths of a MediaPipelineJob.
type PipelineJobState struct {
	Status         string // "pending" | "running" | "succeeded" | "failed" | "needs_review" | "cancelled"
	Stage          string
	ErrorMessage   string
	UsedOrganizer  bool
	OrganizedPaths []string
}

// SubscriptionCleanupBackend is optionally implemented by DeliveryBackend to cancel
// in-flight MediaPipelineJobs, snapshots, and downloader tasks when a subscription is deleted.
type SubscriptionCleanupBackend interface {
	CancelSubscriptionInflight(ctx context.Context, subscriptionID uint)
}

// LibraryLookupBackend is optionally implemented by DeliveryBackend to check existing
// Emby movie library ownership during subscription reconciliation.
type LibraryLookupBackend interface {
	MovieInEmbyLibrary(ctx context.Context, tmdbID int) (bool, error)
}

// UpgradeDeletionRequest asks the host to move a superseded cloud file into PendingDeletion
// (delayed recycle bin) rather than deleting it immediately.
type UpgradeDeletionRequest struct {
	StorageID     string
	RemotePath    string
	NewRemotePath string
	Reason        string
}

// UpgradeDeliveryBackend is optionally implemented by DeliveryBackend so subscriptions can verify
// MediaPipelineJob completion and safely recycle superseded cloud files into PendingDeletion.
type UpgradeDeliveryBackend interface {
	CheckMediaPipelineJob(ctx context.Context, jobID uint) (PipelineJobState, error)
	EnqueueUpgradeDeletion(ctx context.Context, req UpgradeDeletionRequest) (uint, error)
}

// HexPoolRapidRequest requests HexPool collaborative rapid-transfer into target cloud storage.
type HexPoolRapidRequest struct {
	StorageID    string
	SHA1         string
	FileName     string
	FileSize     int64
	SavePath     string
	PipelineHint MediaPipelineHint
}

// HexPoolDeliveryBackend is optionally implemented by DeliveryBackend to support HexPool search & rapid delivery.
type HexPoolDeliveryBackend interface {
	SearchHexPool(ctx context.Context, tmdbID int, mediaType, title string) ([]vfsplugin.SourceItem, error)
	ReceiveHexPool(ctx context.Context, req HexPoolRapidRequest) (*ShareTransferOutcome, error)
}

// DeliveryBackend abstracts concrete cloud storage delivery actions (L1/L2/L3/L4 upload) so subscription
// scheduling stays decoupled from concrete driver SDKs and easily testable with fakes.
type DeliveryBackend interface {
	StorageProvider(storageID string) string
	SupportsShareTransfer(storageID string) bool
	SupportsOfflineDownload(storageID string) bool
	ListShareFiles(ctx context.Context, storageID, shareURL, receiveCode string) ([]ShareFileEntry, string, error)
	TransferShare(ctx context.Context, req ShareTransferRequest) (*ShareTransferOutcome, error)
	SubmitCloudOffline(ctx context.Context, req CloudOfflineRequest) (taskID string, err error)
	CheckCloudOffline(ctx context.Context, storageID, taskID, rawURL string) (CloudOfflineStatus, error)
	UploadStagedDir(ctx context.Context, req StageUploadRequest) (*StageUploadOutcome, error)
}
