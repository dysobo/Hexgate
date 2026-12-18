package vfsplugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

const (
	// APIVersion identifies the wire contract version between Hexgate core and external VFS plugins.
	APIVersion = "vfs.v1"

	// PluginMagicEnv is injected when core spawns a driver plugin binary.
	PluginMagicEnv   = "HEXGATE_PLUGIN_MAGIC"
	PluginMagicValue = "hexgate.vfs.v1"
)

// Kind identifies a plugin type (for example "webdav", "openlist", "115", "pansou", "tg", "anime", "pt").
type Kind string

const (
	Kind115        Kind = "115"
	KindWebDAV     Kind = "webdav"
	KindOpenList   Kind = "openlist"
	Kind123Pan     Kind = "123pan"
	KindGuangyaPan Kind = "guangyapan"
	KindAlipan     Kind = "alipan"
	KindCloud189   Kind = "cloud189"
)

// PluginCategory classifies an external plugin into one of Hexgate's three domains.
type PluginCategory string

const (
	CategoryStorage    PluginCategory = "storage"
	CategorySource     PluginCategory = "source"
	CategoryDownloader PluginCategory = "downloader"
)

// NormalizeCategory returns a canonical PluginCategory, defaulting empty values to CategoryStorage.
func NormalizeCategory(raw PluginCategory) PluginCategory {
	switch raw {
	case CategorySource:
		return CategorySource
	case CategoryDownloader:
		return CategoryDownloader
	default:
		return CategoryStorage
	}
}

// StreamMode controls how redir302 delivers a resolved media stream.
type StreamMode string

const (
	StreamModeRedirect StreamMode = "redirect"
	StreamModeProxy    StreamMode = "proxy"
)

// Capability declares optional or core features supported by a plugin.
type Capability string

const (
	CapVFSRead         Capability = "vfs_read"
	CapVFSWrite        Capability = "vfs_write"
	CapTreeExport      Capability = "tree_export"
	CapSearch          Capability = "search"
	CapUploadStream    Capability = "upload_stream"
	CapSpaceInfo       Capability = "space_info"
	CapStreamResolve   Capability = "stream_resolve"
	CapRapidUpload     Capability = "rapid_upload"
	CapShareTransfer   Capability = "share_transfer"
	CapOfflineDownload Capability = "offline_download"
	CapPlaybackLease   Capability = "playback_lease"
	CapPickCodeLookup  Capability = "pickcode_lookup"

	// Source domain capabilities
	CapSourceSearch     Capability = "source_search"
	CapSourceFeed       Capability = "source_feed"
	CapSourceDetail     Capability = "source_detail"
	CapSourcePayload    Capability = "source_payload"
	CapSourceProfile    Capability = "source_profile"
	CapSourceDiagnose   Capability = "source_diagnose"
	CapSourceCloudShare Capability = "source_cloud_share"
	CapSourceTorrent    Capability = "source_torrent"
	CapSourceRapidPool  Capability = "source_rapid_pool"

	// Downloader domain capabilities
	CapDownloadSubmit     Capability = "download_submit"
	CapDownloadQuery      Capability = "download_query"
	CapDownloadDelete     Capability = "download_delete"
	CapDownloadFileSelect Capability = "download_file_select"
	CapDownloadMove       Capability = "download_move"
	CapDownloadLimits     Capability = "download_limits"
)

// ErrorCode classifies structured RPC errors across plugin boundaries.
type ErrorCode string

const (
	ErrCodeBadRequest  ErrorCode = "bad_request"
	ErrCodeNotFound    ErrorCode = "not_found"
	ErrCodeAuth        ErrorCode = "unauthorized"
	ErrCodeRateLimited ErrorCode = "rate_limited"
	ErrCodeRiskBlocked ErrorCode = "risk_blocked"
	ErrCodeUnsupported ErrorCode = "unsupported"
	ErrCodeTimeout     ErrorCode = "timeout"
	ErrCodeCanceled    ErrorCode = "canceled"
	ErrCodeInternal    ErrorCode = "internal"
)

// PluginError is a structured error returned over plugin RPC calls.
type PluginError struct {
	Code       ErrorCode      `json:"code"`
	Message    string         `json:"message"`
	Details    map[string]any `json:"details,omitempty"`
	HTTPStatus int            `json:"-"`
}

func (e *PluginError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// Unwrap bridges structured RPC timeout/cancel codes back to standard context sentinels.
func (e *PluginError) Unwrap() error {
	if e == nil {
		return nil
	}
	switch e.Code {
	case ErrCodeTimeout:
		return context.DeadlineExceeded
	case ErrCodeCanceled:
		return context.Canceled
	default:
		return nil
	}
}

// HTTPStatusForCode maps a structured plugin error code to an HTTP status code.
func HTTPStatusForCode(code ErrorCode) int {
	switch code {
	case ErrCodeBadRequest:
		return http.StatusBadRequest
	case ErrCodeNotFound:
		return http.StatusNotFound
	case ErrCodeAuth:
		return http.StatusUnauthorized
	case ErrCodeRateLimited:
		return http.StatusTooManyRequests
	case ErrCodeRiskBlocked:
		return http.StatusForbidden
	case ErrCodeUnsupported:
		return http.StatusNotImplemented
	case ErrCodeTimeout:
		return http.StatusGatewayTimeout
	case ErrCodeCanceled:
		return 499
	default:
		return http.StatusInternalServerError
	}
}

// NewError builds a PluginError with HTTP status mapping.
func NewError(code ErrorCode, format string, args ...any) *PluginError {
	return &PluginError{
		Code:       code,
		Message:    fmt.Sprintf(format, args...),
		HTTPStatus: HTTPStatusForCode(code),
	}
}

func hasErrorCode(err error, code ErrorCode) bool {
	var pe *PluginError
	return errors.As(err, &pe) && pe != nil && pe.Code == code
}

func IsNotFound(err error) bool    { return hasErrorCode(err, ErrCodeNotFound) }
func IsRateLimited(err error) bool { return hasErrorCode(err, ErrCodeRateLimited) }
func IsAuthExpired(err error) bool { return hasErrorCode(err, ErrCodeAuth) }
func IsRiskBlocked(err error) bool { return hasErrorCode(err, ErrCodeRiskBlocked) }
func IsTimeout(err error) bool {
	return hasErrorCode(err, ErrCodeTimeout) || errors.Is(err, context.DeadlineExceeded)
}
func IsCanceled(err error) bool {
	return hasErrorCode(err, ErrCodeCanceled) || errors.Is(err, context.Canceled)
}

// SchemaPreset describes a one-click recommended value preset for a SchemaField.
type SchemaPreset struct {
	Label       string `json:"label"`
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

// SchemaOption describes a labeled choice for select / multiselect fields.
type SchemaOption struct {
	Label       string `json:"label"`
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
	Group       string `json:"group,omitempty"`
}

// SchemaField describes one dynamic configuration field for plugin UI rendering.
type SchemaField struct {
	Key              string         `json:"key"`
	Label            string         `json:"label"`
	Type             string         `json:"type"` // "text" | "textarea" | "password" | "url" | "select" | "multiselect" | "switch" | "boolean" | "number" | "hidden"
	Required         bool           `json:"required,omitempty"`
	Secret           bool           `json:"secret,omitempty"`
	Placeholder      string         `json:"placeholder,omitempty"`
	Default          any            `json:"default,omitempty"`
	Options          []string       `json:"options,omitempty"`
	OptionItems      []SchemaOption `json:"option_items,omitempty"`
	OptionsAction    string         `json:"options_action,omitempty"`
	OptionsDependsOn []string       `json:"options_depends_on,omitempty"`
	Presets          []SchemaPreset `json:"presets,omitempty"`
	Min              *float64       `json:"min,omitempty"`
	Max              *float64       `json:"max,omitempty"`
	Step             *float64       `json:"step,omitempty"`
	Pattern          string         `json:"pattern,omitempty"`
	ReadOnly         bool           `json:"read_only,omitempty"`
	Hidden           bool           `json:"hidden,omitempty"`
	Help             string         `json:"help,omitempty"`
}

// IsSecret reports whether this field carries sensitive credential material.
func (f SchemaField) IsSecret() bool {
	return f.Secret || f.Type == "password"
}

// SchemaForm groups dynamic configuration fields exposed by a plugin manifest.
type SchemaForm struct {
	Fields []SchemaField `json:"fields"`
}

// SettingsSection groups related SchemaFields into a visual form section.
type SettingsSection struct {
	ID          string        `json:"id"`
	Title       string        `json:"title"`
	Description string        `json:"description,omitempty"`
	Collapsible bool          `json:"collapsible,omitempty"`
	Collapsed   bool          `json:"collapsed,omitempty"`
	Fields      []SchemaField `json:"fields"`
}

// SettingsSchema declares a structured, sectioned settings form for a plugin.
type SettingsSchema struct {
	Version  int               `json:"version,omitempty"`
	Sections []SettingsSection `json:"sections"`
}

// PluginUIEntry declares an optional sandboxed custom UI bundle provided by a plugin.
type PluginUIEntry struct {
	Enabled     bool     `json:"enabled,omitempty"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Icon        string   `json:"icon,omitempty"`
	EntryPath   string   `json:"entry_path"`
	StaticDir   string   `json:"static_dir,omitempty"`
	Width       string   `json:"width,omitempty"`
	Height      int      `json:"height,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
}

// FormOptionsRequest requests dynamic select/multiselect options from a plugin.
type FormOptionsRequest struct {
	FieldKey      string         `json:"field_key"`
	InstanceID    string         `json:"instance_id,omitempty"`
	CurrentValues map[string]any `json:"current_values,omitempty"`
	Query         string         `json:"query,omitempty"`
}

// FormOptionsResponse returns dynamically resolved options for a schema field.
type FormOptionsResponse struct {
	OK       bool           `json:"ok"`
	FieldKey string         `json:"field_key,omitempty"`
	Options  []SchemaOption `json:"options"`
	Message  string         `json:"message,omitempty"`
}

// UIAsset holds a static asset served by a plugin for its sandboxed UI iframe.
type UIAsset struct {
	ContentType string `json:"content_type"`
	Data        []byte `json:"data"`
}

// AuthFlowSpec describes an interactive auth wizard (such as QR login or OAuth2).
type AuthFlowSpec struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Kind  string `json:"kind"` // "qrcode" | "oauth" | "form"
}

// HostPolicyDefaults suggests host-enforced rate-limiting defaults for instances of this plugin.
// Hexgate core owns and enforces QPS, concurrency limits, and Emby user routing uniformly.
type HostPolicyDefaults struct {
	APIQPS         float64 `json:"api_qps,omitempty"`
	DownloadQPS    float64 `json:"download_qps,omitempty"`
	MinIntervalSec float64 `json:"min_interval_sec,omitempty"`
	JitterRatio    float64 `json:"jitter_ratio,omitempty"`
	MaxConcurrent  int     `json:"max_concurrent,omitempty"`
}

// ActionSpec describes a custom action supported by a plugin instance.
type ActionSpec struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	InputSchema SchemaForm `json:"input_schema,omitempty"`
}

// AuthStartRequest passes optional inputs when starting an interactive plugin auth flow.
type AuthStartRequest struct {
	Params map[string]any `json:"params,omitempty"`
}

// AuthStartResponse describes an initialized auth session (QR image/URL, OAuth URL, etc.).
type AuthStartResponse struct {
	SessionID string         `json:"session_id"`
	Status    string         `json:"status"` // "pending" | "completed" | "failed"
	QRCodeURL string         `json:"qrcode_url,omitempty"`
	QRCodePNG string         `json:"qrcode_png,omitempty"`
	AuthURL   string         `json:"auth_url,omitempty"`
	Message   string         `json:"message,omitempty"`
	Result    map[string]any `json:"result,omitempty"`
}

// AuthStatusResponse reports polling state for an active auth flow session.
type AuthStatusResponse struct {
	SessionID string         `json:"session_id"`
	Status    string         `json:"status"` // "pending" | "scanned" | "completed" | "expired" | "failed"
	Message   string         `json:"message,omitempty"`
	Result    map[string]any `json:"result,omitempty"`
}

// ActionRequest invokes a manifest-declared action on an instance.
type ActionRequest struct {
	Params map[string]any `json:"params,omitempty"`
}

// ActionResponse returns a structured result (or async task ID) from a plugin action.
type ActionResponse struct {
	OK      bool           `json:"ok"`
	Message string         `json:"message,omitempty"`
	TaskID  string         `json:"task_id,omitempty"`
	Data    map[string]any `json:"data,omitempty"`
}

// Manifest self-describes an external plugin binary.
type Manifest struct {
	ID             string              `json:"id"`
	Category       PluginCategory      `json:"category,omitempty"` // ""|"storage"|"source"|"downloader"
	DisplayName    string              `json:"display_name"`
	Version        string              `json:"version"`
	APIVersion     string              `json:"api_version"`
	Capabilities   []Capability        `json:"capabilities"`
	ConfigSchema   SchemaForm          `json:"config_schema,omitempty"`
	SettingsSchema *SettingsSchema     `json:"settings_schema,omitempty"`
	UIEntry        *PluginUIEntry      `json:"ui_entry,omitempty"`
	DefaultPolicy  *HostPolicyDefaults `json:"default_policy,omitempty"`
	AuthFlows      []AuthFlowSpec      `json:"auth_flows,omitempty"`
	Actions        []ActionSpec        `json:"actions,omitempty"`
}

// EffectiveSettingsSchema returns the manifest's structured SettingsSchema when present,
// or synthesizes a default single-section schema from legacy ConfigSchema.Fields.
func (m Manifest) EffectiveSettingsSchema() SettingsSchema {
	if m.SettingsSchema != nil && len(m.SettingsSchema.Sections) > 0 {
		return *m.SettingsSchema
	}
	if len(m.ConfigSchema.Fields) == 0 {
		return SettingsSchema{Version: 1}
	}
	fields := make([]SchemaField, len(m.ConfigSchema.Fields))
	copy(fields, m.ConfigSchema.Fields)
	return SettingsSchema{
		Version: 1,
		Sections: []SettingsSection{
			{
				ID:     "general",
				Title:  "基础配置",
				Fields: fields,
			},
		},
	}
}

// SecretFieldKeys returns a set of field keys marked as secret or password across both schemas.
func (m Manifest) SecretFieldKeys() map[string]bool {
	out := make(map[string]bool)
	for _, f := range m.ConfigSchema.Fields {
		if f.Key != "" && f.IsSecret() {
			out[f.Key] = true
		}
	}
	if m.SettingsSchema != nil {
		for _, sec := range m.SettingsSchema.Sections {
			for _, f := range sec.Fields {
				if f.Key != "" && f.IsSecret() {
					out[f.Key] = true
				}
			}
		}
	}
	return out
}

// HasUIEntry reports whether this plugin declares an enabled sandboxed UI entry.
func (m Manifest) HasUIEntry() bool {
	if m.UIEntry == nil {
		return false
	}
	if !m.UIEntry.Enabled && m.UIEntry.EntryPath == "" {
		return false
	}
	return m.UIEntry.EntryPath != ""
}

// NormalizedCategory returns the plugin's canonical category (empty defaults to storage).
func (m Manifest) NormalizedCategory() PluginCategory {
	return NormalizeCategory(m.Category)
}

// HasCapability reports whether the manifest declares cap.
func (m Manifest) HasCapability(cap Capability) bool {
	for _, c := range m.Capabilities {
		if c == cap {
			return true
		}
	}
	return false
}

// InstanceConfig contains normalized connection settings pushed from Hexgate core.
type InstanceConfig struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Type        string         `json:"type"`
	Enabled     bool           `json:"enabled"`
	BaseURL     string         `json:"base_url,omitempty"`
	RootPath    string         `json:"root_path,omitempty"`
	Username    string         `json:"username,omitempty"`
	Password    string         `json:"password,omitempty"`
	Token       string         `json:"token,omitempty"`
	StreamMode  string         `json:"stream_mode,omitempty"`
	InsecureTLS bool           `json:"insecure_tls,omitempty"`
	Extra       map[string]any `json:"extra,omitempty"`
}

// Entry represents a normalized file or directory across plugins.
type Entry struct {
	ID         string `json:"id"`
	ParentID   string `json:"parent_id,omitempty"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	IsDir      bool   `json:"is_dir"`
	ModTime    int64  `json:"mod_time,omitempty"`
	CreateTime int64  `json:"create_time,omitempty"`
	Hash       string `json:"hash,omitempty"`
	Ref        string `json:"ref,omitempty"`
	ThumbURL   string `json:"thumb_url,omitempty"`
}

// StreamResolution describes a resolved playback URL and delivery mode.
type StreamResolution struct {
	URL               string      `json:"url"`
	FileName          string      `json:"file_name,omitempty"`
	FileSize          int64       `json:"file_size,omitempty"`
	Ref               string      `json:"ref,omitempty"`
	Header            http.Header `json:"header,omitempty"`
	Mode              StreamMode  `json:"mode"`
	InsecureTLS       bool        `json:"insecure_tls,omitempty"`
	CacheTTLSec       int         `json:"cache_ttl_sec,omitempty"`
	LeaseID           string      `json:"lease_id,omitempty"`
	Account           string      `json:"account,omitempty"`
	DriverType        string      `json:"driver_type,omitempty"`
	CacheHit          bool        `json:"cache_hit,omitempty"`
	Trace             string      `json:"trace,omitempty"`
	DisabledInstances []string    `json:"disabled_instances,omitempty"`
}

// StreamRequest provides anonymous playback context for resolving direct or proxied streams.
// Plugins never inspect Emby user identities; Hexgate core passes only an opaque UserKey
// when protocol-internal per-user routing is configured.
type StreamRequest struct {
	InstanceID   string `json:"instance_id,omitempty"`
	Ref          string `json:"ref"`
	PickCode     string `json:"pick_code,omitempty"`
	UserAgent    string `json:"user_agent,omitempty"`
	ClientIP     string `json:"client_ip,omitempty"`
	UserKey      string `json:"user_key,omitempty"`
	ForceRefresh bool   `json:"force_refresh,omitempty"`
}

// StreamPoolConfig synchronizes pool-wide playback settings and instances from Hexgate core.
type StreamPoolConfig struct {
	Instances          []InstanceConfig    `json:"instances,omitempty"`
	CacheTTLSec        int                 `json:"cache_ttl_sec,omitempty"`
	StickyTTLSec       int                 `json:"sticky_ttl_sec,omitempty"`
	TransferMode       string              `json:"transfer_mode,omitempty"`
	InstantTransferDir string              `json:"instant_transfer_dir,omitempty"`
	CoPlayCopy         bool                `json:"coplay_copy,omitempty"`
	CoPlayCopyDir      string              `json:"coplay_copy_dir,omitempty"`
	CoPlaySessionTTL   int                 `json:"coplay_session_ttl,omitempty"`
	UserKeyMap         map[string]string   `json:"user_key_map,omitempty"`
	UserKeyGroups      map[string][]string `json:"user_key_groups,omitempty"`
	SeedPickCodes      map[string]string   `json:"seed_pick_codes,omitempty"`
	Extra              map[string]any      `json:"extra,omitempty"`
}

// StreamInvalidateRequest invalidates cached stream links inside a plugin.
type StreamInvalidateRequest struct {
	InstanceID  string `json:"instance_id,omitempty"`
	Ref         string `json:"ref,omitempty"`
	PickCode    string `json:"pick_code,omitempty"`
	AccountName string `json:"account_name,omitempty"`
	All         bool   `json:"all,omitempty"`
}

// StreamInvalidateResponse reports how many cached stream links were invalidated.
type StreamInvalidateResponse struct {
	Removed int    `json:"removed"`
	Status  string `json:"status"`
}

// StreamLeaseRequest refreshes or registers an active playback lease for pool routing.
type StreamLeaseRequest struct {
	Account   string `json:"account,omitempty"`
	SourceKey string `json:"source_key"`
	ClientIP  string `json:"client_ip,omitempty"`
	UserAgent string `json:"user_agent,omitempty"`
	TTLSec    int    `json:"ttl_sec,omitempty"`
}

// StreamLeaseResponse reports playback lease registration state.
type StreamLeaseResponse struct {
	OK        bool   `json:"ok"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
	Account   string `json:"account,omitempty"`
}

// SpaceInfo reports storage capacity statistics.
type SpaceInfo struct {
	TotalSize int64 `json:"total_size"`
	UsedSize  int64 `json:"used_size"`
}

// HealthResponse reports basic readiness from /v1/health.
type HealthResponse struct {
	Status     string `json:"status"`
	PluginID   string `json:"plugin_id"`
	APIVersion string `json:"api_version"`
	BootID     string `json:"boot_id,omitempty"`
	Instances  int    `json:"instances"`
}

type pathRequest struct {
	Path string `json:"path"`
}

type dirRefRequest struct {
	DirRef string `json:"dir_ref"`
}

type makeDirRequest struct {
	ParentRef string `json:"parent_ref"`
	DirName   string `json:"dir_name"`
}

type transferRequest struct {
	DstDirRef string   `json:"dst_dir_ref"`
	Refs      []string `json:"refs"`
}

type renameRequest struct {
	Ref     string `json:"ref"`
	NewName string `json:"new_name"`
}

type deleteRequest struct {
	Refs []string `json:"refs"`
}

type searchRequest struct {
	Keyword string `json:"keyword"`
	DirRef  string `json:"dir_ref"`
}

type resolveStreamRequest = StreamRequest

type exportTreeRequest struct {
	DirRef    string `json:"dir_ref"`
	RootPath  string `json:"root_path,omitempty"`
	TimeoutMs int64  `json:"timeout_ms,omitempty"`
}

type entriesResponse struct {
	Entries []Entry `json:"entries"`
}

type entryResponse struct {
	Entry *Entry `json:"entry"`
}

type exportTreeFrame struct {
	Entry *Entry       `json:"entry,omitempty"`
	Error *PluginError `json:"error,omitempty"`
}

type errorEnvelope struct {
	Error PluginError `json:"error"`
}
