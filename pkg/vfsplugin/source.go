package vfsplugin

import "context"

// SourceItem is the unified candidate object emitted by source plugins (cloud shares,
// Telegram channels, anime/public BT RSS sites, PT sites, or HexPool).
type SourceItem struct {
	ExternalID     string   `json:"external_id"`
	SourceKind     string   `json:"source_kind"`        // "hexpool" | "cloud_share" | "torrent" | "magnet"
	Provider       string   `json:"provider"`           // "115" | "quark" | "123" | "aliyun" | "baidu" | "ed2k" | PT site_id | ...
	Category       string   `json:"category,omitempty"` // "movie" | "tv" | "documentary" | "anime" | "other"
	Title          string   `json:"title"`
	Subtitle       string   `json:"subtitle,omitempty"`
	DetailURL      string   `json:"detail_url,omitempty"`
	DownloadURL    string   `json:"download_url,omitempty"`
	ReceiveCode    string   `json:"receive_code,omitempty"`
	SHA1           string   `json:"sha1,omitempty"`
	ED2K           string   `json:"ed2k,omitempty"`
	OnlineHolders  int      `json:"online_holders,omitempty"`
	InfoHash       string   `json:"info_hash,omitempty"`
	IMDbID         string   `json:"imdb_id,omitempty"`
	DoubanID       string   `json:"douban_id,omitempty"`
	TMDBID         int      `json:"tmdb_id,omitempty"`
	Season         int      `json:"season,omitempty"`
	Episode        int      `json:"episode,omitempty"`
	SizeBytes      int64    `json:"size_bytes,omitempty"`
	Seeders        *int     `json:"seeders,omitempty"`
	Leechers       *int     `json:"leechers,omitempty"`
	PublishedAt    int64    `json:"published_at,omitempty"`
	DownloadFactor *float64 `json:"download_factor,omitempty"`
	HitAndRun      *bool    `json:"hit_and_run,omitempty"`
	FilesHint      []string `json:"files_hint,omitempty"`
	RequiresUnlock bool     `json:"requires_unlock,omitempty"`
	UnlockCost     int      `json:"unlock_cost,omitempty"`
	Unlocked       bool     `json:"unlocked,omitempty"`
}

// SourceSearchRequest queries a source plugin instance for matching resources.
type SourceSearchRequest struct {
	Query     string   `json:"query,omitempty"`
	TMDBID    int      `json:"tmdb_id,omitempty"`
	IMDbID    string   `json:"imdb_id,omitempty"`
	DoubanID  string   `json:"douban_id,omitempty"`
	Kind      string   `json:"kind,omitempty"` // "movie" | "tv"
	Year      int      `json:"year,omitempty"`
	Season    int      `json:"season,omitempty"`
	Episode   int      `json:"episode,omitempty"`
	Providers []string `json:"providers,omitempty"`
	Limit     int      `json:"limit,omitempty"`
}

// SourceFeedRequest fetches recent items from a passive feed/channel source.
type SourceFeedRequest struct {
	Limit     int    `json:"limit,omitempty"`
	SinceUnix int64  `json:"since_unix,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
}

// SourceItemsResponse wraps candidate items returned from SearchSources or FetchFeed.
type SourceItemsResponse struct {
	Items      []SourceItem `json:"items"`
	NextCursor string       `json:"next_cursor,omitempty"`
	Warnings   []string     `json:"warnings,omitempty"`
}

// SourceDetailRequest asks a source plugin to hydrate extra metadata for one candidate.
type SourceDetailRequest struct {
	ExternalID string `json:"external_id,omitempty"`
	DetailURL  string `json:"detail_url,omitempty"`
}

// SourcePayloadRequest asks a source plugin to fetch a binary payload (e.g. .torrent bytes)
// or lazily unlock a protected cloud share / offline link.
type SourcePayloadRequest struct {
	ExternalID      string `json:"external_id,omitempty"`
	DownloadURL     string `json:"download_url,omitempty"`
	AllowPaidUnlock bool   `json:"allow_paid_unlock,omitempty"`
}

// SourcePayloadResponse carries a downloaded torrent/magnet payload or lazily unlocked link from a source plugin.
type SourcePayloadResponse struct {
	Kind            string `json:"kind"` // "torrent" | "magnet" | "link"
	PayloadB64      string `json:"payload_b64,omitempty"`
	Magnet          string `json:"magnet,omitempty"`
	URL             string `json:"url,omitempty"`
	ReceiveCode     string `json:"receive_code,omitempty"`
	InfoHash        string `json:"info_hash,omitempty"`
	FileName        string `json:"file_name,omitempty"`
	SizeBytes       int64  `json:"size_bytes,omitempty"`
	CostPoints      int    `json:"cost_points,omitempty"`
	AlreadyUnlocked bool   `json:"already_unlocked,omitempty"`
}

// DiagnoseCheck represents one individual check inside a plugin self-diagnosis report.
type DiagnoseCheck struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
}

// SourceDiagnoseResponse reports a one-shot non-destructive health check of a source instance.
type SourceDiagnoseResponse struct {
	OK          bool            `json:"ok"`
	LatencyMs   int64           `json:"latency_ms"`
	Message     string          `json:"message,omitempty"`
	SampleCount int             `json:"sample_count,omitempty"`
	Checks      []DiagnoseCheck `json:"checks,omitempty"`
}

// SourceSearcher is implemented by source plugin instances supporting active search.
type SourceSearcher interface {
	SearchSources(ctx context.Context, req SourceSearchRequest) (*SourceItemsResponse, error)
}

// SourceFeeder is implemented by source plugin instances supporting passive feed polling.
type SourceFeeder interface {
	FetchFeed(ctx context.Context, req SourceFeedRequest) (*SourceItemsResponse, error)
}

// SourceDetailFetcher is implemented by source plugin instances supporting detail hydration.
type SourceDetailFetcher interface {
	GetSourceDetail(ctx context.Context, req SourceDetailRequest) (*SourceItem, error)
}

// SourcePayloadFetcher is implemented by source plugin instances supporting payload retrieval.
type SourcePayloadFetcher interface {
	FetchSourcePayload(ctx context.Context, req SourcePayloadRequest) (*SourcePayloadResponse, error)
}

// SourceDiagnoser is implemented by source plugin instances supporting one-shot diagnostics.
type SourceDiagnoser interface {
	DiagnoseSource(ctx context.Context) (*SourceDiagnoseResponse, error)
}

// BaseNonStorageInstance provides default ErrCodeUnsupported implementations of storage-only
// Instance methods so source and downloader plugins stay concise and focused.
type BaseNonStorageInstance struct {
	PluginKind Kind
	Name       string
}

func (b BaseNonStorageInstance) Kind() Kind          { return b.PluginKind }
func (b BaseNonStorageInstance) AccountName() string { return b.Name }
func (b BaseNonStorageInstance) List(context.Context, string) ([]Entry, error) {
	return nil, NewError(ErrCodeUnsupported, "list is only supported by storage plugins")
}
func (b BaseNonStorageInstance) StatByPath(context.Context, string) (*Entry, error) {
	return nil, NewError(ErrCodeUnsupported, "stat_path is only supported by storage plugins")
}
func (b BaseNonStorageInstance) StatByID(context.Context, string) (*Entry, error) {
	return nil, NewError(ErrCodeUnsupported, "stat_id is only supported by storage plugins")
}
func (b BaseNonStorageInstance) MakeDir(context.Context, string, string) (*Entry, error) {
	return nil, NewError(ErrCodeUnsupported, "mkdir is only supported by storage plugins")
}
func (b BaseNonStorageInstance) Move(context.Context, string, ...string) error {
	return NewError(ErrCodeUnsupported, "move is only supported by storage plugins")
}
func (b BaseNonStorageInstance) Copy(context.Context, string, ...string) error {
	return NewError(ErrCodeUnsupported, "copy is only supported by storage plugins")
}
func (b BaseNonStorageInstance) Rename(context.Context, string, string) error {
	return NewError(ErrCodeUnsupported, "rename is only supported by storage plugins")
}
func (b BaseNonStorageInstance) Delete(context.Context, ...string) error {
	return NewError(ErrCodeUnsupported, "delete is only supported by storage plugins")
}
func (b BaseNonStorageInstance) ResolveStream(context.Context, string, string) (*StreamResolution, error) {
	return nil, NewError(ErrCodeUnsupported, "stream resolution is only supported by storage plugins")
}
