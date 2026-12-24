package pluginv2

import "context"

const (
	// Service names matching proto/yijie/plugin/v2/plugin.proto.
	CoreServiceName     = "yijie.plugin.v2.PluginCore"
	CatalogServiceName  = "yijie.plugin.v2.CatalogPlugin"
	StorageServiceName  = "yijie.plugin.v2.StoragePlugin"
	ResolverServiceName = "yijie.plugin.v2.ResolverPlugin"
	TransferServiceName = "yijie.plugin.v2.TransferPlugin"
	ArtworkServiceName  = "yijie.plugin.v2.ArtworkPlugin"
)

const (
	// DeliveryMode values for StoragePlugin.ResolveStream.
	DeliveryModeRedirect = "redirect"
	DeliveryModeProxy    = "proxy"

	// StreamKind values for StoragePlugin.ResolveStream.
	StreamKindOriginal   = "original"
	StreamKindTranscoded = "transcoded"

	// PlaybackModeLabel values for ConfigSchema select options.
	PlaybackModeLabelRedirect   = "客户端直连"
	PlaybackModeLabelProxy      = "服务端中转"
	PlaybackModeLabelTranscoded = "云端转码"

	// ChangeOp values for StoragePlugin.WatchChanges.
	ChangeOpUpsert = "upsert"
	ChangeOpDelete = "delete"

	// TransferState values for TransferPlugin RPCs.
	TransferStateQueued    = "queued"
	TransferStateRunning   = "running"
	TransferStateCompleted = "completed"
	TransferStateFailed    = "failed"
	TransferStateCanceled  = "canceled"

	// StorageKind values for TransferPlugin completion responses.
	StorageKindVirtual = "virtual"
	StorageKindLocal   = "local"

	// QRAuthState values for PluginCore.QRAuthPoll.
	QRAuthStateWaiting   = "waiting"
	QRAuthStateScanned   = "scanned"
	QRAuthStateConfirmed = "confirmed"
	QRAuthStateCanceled  = "canceled"
	QRAuthStateExpired   = "expired"
	QRAuthStateFailed    = "failed"
)

// -----------------------------------------------------------------------------
// Shared Domain Types
// -----------------------------------------------------------------------------

type CanonicalKeys struct {
	TMDB    string            `json:"tmdb,omitempty"`
	IMDB    string            `json:"imdb,omitempty"`
	Douban  string            `json:"douban,omitempty"`
	Bangumi string            `json:"bangumi,omitempty"`
	Extra   map[string]string `json:"extra,omitempty"`
}

type TechProfile struct {
	Resolution   string   `json:"resolution,omitempty"`
	VideoCodec   string   `json:"video_codec,omitempty"`
	HDR          string   `json:"hdr,omitempty"`
	AudioCodec   string   `json:"audio_codec,omitempty"`
	SubtitleTags []string `json:"subtitle_tags,omitempty"`
	SourceType   string   `json:"source_type,omitempty"`
	Container    string   `json:"container,omitempty"`
	SizeBytes    int64    `json:"size_bytes,omitempty"`
	DurationSec  int64    `json:"duration_sec,omitempty"`
}

// -----------------------------------------------------------------------------
// PluginCore RPC Messages
// -----------------------------------------------------------------------------

type HandshakeRequest struct {
	CoreVersion     string            `json:"core_version"`
	ContractVersion string            `json:"contract_version"`
	Config          map[string]string `json:"config,omitempty"`
}

type HandshakeResponse struct {
	PluginID        string            `json:"plugin_id"`
	PluginVersion   string            `json:"plugin_version"`
	ContractVersion string            `json:"contract_version"`
	Capabilities    []string          `json:"capabilities"`
	Metadata        map[string]string `json:"metadata,omitempty"`
}

type HealthRequest struct{}

type HealthResponse struct {
	Healthy            bool   `json:"healthy"`
	Message            string `json:"message,omitempty"`
	RateLimitResetUnix int64  `json:"rate_limit_reset_unix,omitempty"`
}

type QRAuthStartRequest struct {
	App string `json:"app,omitempty"`
}

type QRAuthStartResponse struct {
	SessionID    string `json:"session_id"`
	QRCodeData   string `json:"qrcode_data"`
	QRCodeImage  string `json:"qrcode_image,omitempty"`
	ExpiresInSec int64  `json:"expires_in_sec,omitempty"`
	Message      string `json:"message,omitempty"`
}

type QRAuthPollRequest struct {
	SessionID string `json:"session_id"`
}

type QRAuthPollResponse struct {
	State         string            `json:"state"`
	Message       string            `json:"message,omitempty"`
	ConfigUpdates map[string]string `json:"config_updates,omitempty"`
}

// -----------------------------------------------------------------------------
// CatalogPlugin RPC Messages
// -----------------------------------------------------------------------------

type WorkCandidate struct {
	Kind          string            `json:"kind"`
	CanonicalKeys CanonicalKeys     `json:"canonical_keys"`
	Title         string            `json:"title"`
	OriginalTitle string            `json:"original_title,omitempty"`
	Year          int32             `json:"year,omitempty"`
	Overview      string            `json:"overview,omitempty"`
	PosterURL     string            `json:"poster_url,omitempty"`
	BackdropURL   string            `json:"backdrop_url,omitempty"`
	Rating        float64           `json:"rating,omitempty"`
	Genres        []string          `json:"genres,omitempty"`
	SeasonCount   int32             `json:"season_count,omitempty"`
	EpisodeCount  int32             `json:"episode_count,omitempty"`
	Extra         map[string]string `json:"extra,omitempty"`
}

type EpisodeSummary struct {
	SeasonNumber  int32  `json:"season_number"`
	EpisodeNumber int32  `json:"episode_number"`
	Title         string `json:"title"`
	Overview      string `json:"overview,omitempty"`
	AirDate       string `json:"air_date,omitempty"`
	RuntimeSec    int64  `json:"runtime_sec,omitempty"`
}

type SearchCatalogRequest struct {
	Query    string `json:"query"`
	Kind     string `json:"kind,omitempty"`
	Year     int32  `json:"year,omitempty"`
	Page     int32  `json:"page,omitempty"`
	PageSize int32  `json:"page_size,omitempty"`
	Language string `json:"language,omitempty"`
}

type SearchCatalogResponse struct {
	Items   []WorkCandidate `json:"items"`
	Total   int32           `json:"total"`
	HasMore bool            `json:"has_more"`
}

type GetWorkDetailRequest struct {
	CanonicalKeys CanonicalKeys `json:"canonical_keys"`
	Kind          string        `json:"kind,omitempty"`
	Language      string        `json:"language,omitempty"`
}

type GetWorkDetailResponse struct {
	Work     WorkCandidate    `json:"work"`
	Episodes []EpisodeSummary `json:"episodes,omitempty"`
}

type ListFeedRequest struct {
	FeedID   string `json:"feed_id"`
	Kind     string `json:"kind,omitempty"`
	Page     int32  `json:"page,omitempty"`
	PageSize int32  `json:"page_size,omitempty"`
	Language string `json:"language,omitempty"`
}

type ListFeedResponse struct {
	FeedID  string          `json:"feed_id"`
	Title   string          `json:"title,omitempty"`
	Items   []WorkCandidate `json:"items"`
	HasMore bool            `json:"has_more"`
}

// -----------------------------------------------------------------------------
// StoragePlugin RPC Messages
// -----------------------------------------------------------------------------

type StorageEntry struct {
	RemoteRef    string       `json:"remote_ref"`
	Path         string       `json:"path,omitempty"`
	Name         string       `json:"name"`
	IsDir        bool         `json:"is_dir"`
	SizeBytes    int64        `json:"size_bytes"`
	ModifiedUnix int64        `json:"modified_unix"`
	SHA1         string       `json:"sha1,omitempty"`
	MimeType     string       `json:"mime_type,omitempty"`
	TechProfile  *TechProfile `json:"tech_profile,omitempty"`
}

type ListDirRequest struct {
	Path      string `json:"path"`
	RemoteRef string `json:"remote_ref,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
	PageSize  int32  `json:"page_size,omitempty"`
}

type ListDirResponse struct {
	Entries      []StorageEntry `json:"entries"`
	NextCursor   string         `json:"next_cursor,omitempty"`
	HasMore      bool           `json:"has_more"`
	ChangeCursor string         `json:"change_cursor,omitempty"`
}

type WatchChangesRequest struct {
	RootPath string `json:"root_path,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
	Limit    int32  `json:"limit,omitempty"`
}

type StorageChange struct {
	Op        string        `json:"op"`
	Entry     *StorageEntry `json:"entry,omitempty"`
	RemoteRef string        `json:"remote_ref"`
	EventUnix int64         `json:"event_unix"`
}

type WatchChangesResponse struct {
	Changes       []StorageChange `json:"changes"`
	NextCursor    string          `json:"next_cursor,omitempty"`
	HasMore       bool            `json:"has_more"`
	ResetRequired bool            `json:"reset_required,omitempty"`
}

type ResolveStreamRequest struct {
	RemoteRef     string `json:"remote_ref"`
	ClientName    string `json:"client_name,omitempty"`
	RemoteIP      string `json:"remote_ip,omitempty"`
	UserAgent     string `json:"user_agent,omitempty"`
	PreferredMode string `json:"preferred_mode,omitempty"`
}

type ResolveStreamResponse struct {
	URL           string            `json:"url"`
	ExpiresAtUnix int64             `json:"expires_at_unix"`
	Headers       map[string]string `json:"headers,omitempty"`
	DeliveryMode  string            `json:"delivery_mode"`
	StreamKind    string            `json:"stream_kind"`
	SizeBytes     int64             `json:"size_bytes,omitempty"`
	ContentType   string            `json:"content_type,omitempty"`
}

// -----------------------------------------------------------------------------
// ResolverPlugin RPC Messages
// -----------------------------------------------------------------------------

type EpisodeRange struct {
	Season       int32 `json:"season,omitempty"`
	EpisodeStart int32 `json:"episode_start,omitempty"`
	EpisodeEnd   int32 `json:"episode_end,omitempty"`
}

type ResolveCandidatesRequest struct {
	WorkID        string        `json:"work_id"`
	Kind          string        `json:"kind"`
	CanonicalKeys CanonicalKeys `json:"canonical_keys"`
	Title         string        `json:"title"`
	OriginalTitle string        `json:"original_title,omitempty"`
	Year          int32         `json:"year,omitempty"`
	EpisodeRange  *EpisodeRange `json:"episode_range,omitempty"`
	MaxResults    int32         `json:"max_results,omitempty"`
}

type ResourceCandidate struct {
	CandidateID   string            `json:"candidate_id"`
	Title         string            `json:"title"`
	ResourceToken string            `json:"resource_token"`
	ProviderHint  string            `json:"provider_hint,omitempty"`
	TechProfile   TechProfile       `json:"tech_profile"`
	Confidence    float64           `json:"confidence"`
	Seeders       int32             `json:"seeders,omitempty"`
	ReleaseGroup  string            `json:"release_group,omitempty"`
	Extra         map[string]string `json:"extra,omitempty"`
}

type ResolveCandidatesResponse struct {
	Candidates []ResourceCandidate `json:"candidates"`
}

// -----------------------------------------------------------------------------
// TransferPlugin RPC Messages
// -----------------------------------------------------------------------------

type SubmitTransferRequest struct {
	WorkID           string            `json:"work_id"`
	ResourceToken    string            `json:"resource_token"`
	TargetProviderID string            `json:"target_provider_id"`
	TargetDir        string            `json:"target_dir,omitempty"`
	Title            string            `json:"title,omitempty"`
	Options          map[string]string `json:"options,omitempty"`
}

type SubmitTransferResponse struct {
	TransferID string `json:"transfer_id"`
	State      string `json:"state"`
	Message    string `json:"message,omitempty"`
}

type GetTransferStatusRequest struct {
	TransferID string `json:"transfer_id"`
}

type BoundArtifact struct {
	RemoteRef   string       `json:"remote_ref"`
	Path        string       `json:"path,omitempty"`
	Name        string       `json:"name"`
	SizeBytes   int64        `json:"size_bytes"`
	StorageKind string       `json:"storage_kind,omitempty"` // "virtual" (default) | "local"
	LocalPath   string       `json:"local_path,omitempty"`   // host filesystem path when StorageKind == "local"
	TechProfile *TechProfile `json:"tech_profile,omitempty"`
}

type GetTransferStatusResponse struct {
	TransferID       string          `json:"transfer_id"`
	WorkID           string          `json:"work_id"`
	State            string          `json:"state"`
	ProgressPct      float64         `json:"progress_pct"`
	Message          string          `json:"message,omitempty"`
	RemoteRef        string          `json:"remote_ref,omitempty"`
	TargetProviderID string          `json:"target_provider_id,omitempty"`
	StorageKind      string          `json:"storage_kind,omitempty"` // "virtual" (default) | "local"
	LocalPath        string          `json:"local_path,omitempty"`   // host filesystem path when StorageKind == "local"
	Artifacts        []BoundArtifact `json:"artifacts,omitempty"`
	ErrorCode        string          `json:"error_code,omitempty"`
}

type CancelTransferRequest struct {
	TransferID string `json:"transfer_id"`
}

type CancelTransferResponse struct {
	TransferID string `json:"transfer_id"`
	Canceled   bool   `json:"canceled"`
	State      string `json:"state"`
	Message    string `json:"message,omitempty"`
}

// -----------------------------------------------------------------------------
// ArtworkPlugin RPC Messages
// -----------------------------------------------------------------------------

type CoverStyleOption struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type"` // "string", "number", "bool", "select"
	Default     string   `json:"default,omitempty"`
	Description string   `json:"description,omitempty"`
	Options     []string `json:"options,omitempty"`
}

type CoverStyle struct {
	ID                 string             `json:"id"`
	Name               string             `json:"name"`
	Description        string             `json:"description,omitempty"`
	RecommendedPosters int32              `json:"recommended_posters,omitempty"`
	DefaultWidth       int32              `json:"default_width,omitempty"`
	DefaultHeight      int32              `json:"default_height,omitempty"`
	Options            []CoverStyleOption `json:"options,omitempty"`
}

type ListCoverStylesRequest struct{}

type ListCoverStylesResponse struct {
	Styles []CoverStyle `json:"styles"`
}

type CoverPosterInput struct {
	URL         string            `json:"url,omitempty"`
	ImageBase64 string            `json:"image_base64,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
}

type GenerateCoverRequest struct {
	LibraryName string             `json:"library_name"`
	Subtitle    string             `json:"subtitle,omitempty"`
	Badge       string             `json:"badge,omitempty"`
	StyleID     string             `json:"style_id,omitempty"`
	Posters     []CoverPosterInput `json:"posters,omitempty"`
	Width       int32              `json:"width,omitempty"`
	Height      int32              `json:"height,omitempty"`
	AccentColor string             `json:"accent_color,omitempty"`
	Format      string             `json:"format,omitempty"`
	Options     map[string]string  `json:"options,omitempty"`
}

type GenerateCoverResponse struct {
	ImageBase64 string            `json:"image_base64"`
	ContentType string            `json:"content_type"`
	Width       int32             `json:"width"`
	Height      int32             `json:"height"`
	StyleID     string            `json:"style_id"`
	AccentColor string            `json:"accent_color,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// -----------------------------------------------------------------------------
// Plugin Author Interfaces
// -----------------------------------------------------------------------------

// CorePlugin must be implemented by every yijie.plugin.v2 plugin.
type CorePlugin interface {
	Configure(ctx context.Context, cfg map[string]string) error
	Health(ctx context.Context) (*HealthResponse, error)
}

// QRAuthPlugin is an optional interface enabled by declaring CapabilityQRAuth ("auth.qrcode").
type QRAuthPlugin interface {
	QRAuthStart(ctx context.Context, req QRAuthStartRequest) (*QRAuthStartResponse, error)
	QRAuthPoll(ctx context.Context, req QRAuthPollRequest) (*QRAuthPollResponse, error)
}

// CatalogPlugin implements the "catalog" capability slot.
type CatalogPlugin interface {
	SearchCatalog(ctx context.Context, req SearchCatalogRequest) (*SearchCatalogResponse, error)
	GetWorkDetail(ctx context.Context, req GetWorkDetailRequest) (*GetWorkDetailResponse, error)
	ListFeed(ctx context.Context, req ListFeedRequest) (*ListFeedResponse, error)
}

// StoragePlugin implements the "storage" capability slot.
type StoragePlugin interface {
	ListDir(ctx context.Context, req ListDirRequest) (*ListDirResponse, error)
	WatchChanges(ctx context.Context, req WatchChangesRequest) (*WatchChangesResponse, error)
	ResolveStream(ctx context.Context, req ResolveStreamRequest) (*ResolveStreamResponse, error)
}

// ResolverPlugin implements the "resolver" capability slot.
type ResolverPlugin interface {
	ResolveCandidates(ctx context.Context, req ResolveCandidatesRequest) (*ResolveCandidatesResponse, error)
}

// TransferPlugin implements the "transfer" capability slot.
type TransferPlugin interface {
	SubmitTransfer(ctx context.Context, req SubmitTransferRequest) (*SubmitTransferResponse, error)
	GetTransferStatus(ctx context.Context, req GetTransferStatusRequest) (*GetTransferStatusResponse, error)
	CancelTransfer(ctx context.Context, req CancelTransferRequest) (*CancelTransferResponse, error)
}

// ArtworkPlugin implements the "artwork" capability slot.
type ArtworkPlugin interface {
	ListCoverStyles(ctx context.Context, req ListCoverStylesRequest) (*ListCoverStylesResponse, error)
	GenerateCover(ctx context.Context, req GenerateCoverRequest) (*GenerateCoverResponse, error)
}
