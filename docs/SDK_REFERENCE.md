# `sdk/pluginv2` API 参考

导入路径：`github.com/wenfer/YiJie-plugins/sdk/pluginv2`

---

## 1. 常量与契约版本

- `ContractVersion = "2.0"`
- **能力槽位**：
  - `CapabilityCatalog = "catalog"`
  - `CapabilityStorage = "storage"`
  - `CapabilityResolver = "resolver"`
  - `CapabilityTransfer = "transfer"`
  - `CapabilityArtwork = "artwork"`
  - `CapabilityQRAuth = "auth.qrcode"`
- **交付与流模式**：
  - `DeliveryModeRedirect = "redirect"`、`DeliveryModeProxy = "proxy"`
  - `StreamKindOriginal = "original"`、`StreamKindTranscoded = "transcoded"`
  - `PlaybackModeLabelRedirect = "客户端直连"`、`PlaybackModeLabelProxy = "服务端中转"`、`PlaybackModeLabelTranscoded = "云端转码"`（用于 `ConfigSchema` 下拉选项）
  - `NormalizePlaybackMode(raw string, allowTranscoded bool, defaultMode string) string`：将中英文播放模式选项统一归一化为协议常量
- **目录变更操作**：`ChangeOpUpsert = "upsert"`、`ChangeOpDelete = "delete"`
- **传输任务状态**：
  - `TransferStateQueued = "queued"`
  - `TransferStateRunning = "running"`
  - `TransferStateCompleted = "completed"`
  - `TransferStateFailed = "failed"`
  - `TransferStateCanceled = "canceled"`
- **产物存储类型**：
  - `StorageKindVirtual = "virtual"`（缺省，云端虚拟源）
  - `StorageKindLocal = "local"`（本地下载文件源，配合 `LocalPath` 使用）
- **扫码状态**：`QRAuthStateWaiting` / `Scanned` / `Confirmed` / `Canceled` / `Expired` / `Failed`

---

## 2. Manifest 与权限校验

- `ValidateManifest(m Manifest) error`：校验 ID 格式、入口相对路径安全性、能力槽位合法性、`TransferSchemes` 合法性与去重、`ConfigSchema` 字段唯一性及 `Permissions`。
- `ExtractResourceTokenScheme(token string) string`：提取 `ResourceToken` 的小写协议前缀（如 `"magnet"`、`"torrent+base64"`、`"https"`、`"ed2k"`），无显式协议前缀时返回 `""`。
- `SupportsTransferScheme(declared []string, scheme string) bool`：判断声明的协议列表是否支持指定协议；空切片与 `"*"` 均视为通配支持。
- `HasCapability(caps []string, want string) bool`、`IsKnownCapability(c string) bool`。
- `CheckNetworkPermission(perms Permissions, targetURL string) error`、`CheckPathPermission(perms Permissions, targetPath string, write bool) error`。

---

## 3. 插件接口定义

### `CorePlugin`（必选）
```go
type CorePlugin interface {
	Configure(ctx context.Context, cfg map[string]string) error
	Health(ctx context.Context) (*HealthResponse, error)
}
```

### `CatalogPlugin`（`CapabilityCatalog`）
```go
type CatalogPlugin interface {
	SearchCatalog(ctx context.Context, req SearchCatalogRequest) (*SearchCatalogResponse, error)
	GetWorkDetail(ctx context.Context, req GetWorkDetailRequest) (*GetWorkDetailResponse, error)
	ListFeed(ctx context.Context, req ListFeedRequest) (*ListFeedResponse, error)
}
```

### `StoragePlugin`（`CapabilityStorage`）
```go
type StoragePlugin interface {
	ListDir(ctx context.Context, req ListDirRequest) (*ListDirResponse, error)
	WatchChanges(ctx context.Context, req WatchChangesRequest) (*WatchChangesResponse, error)
	ResolveStream(ctx context.Context, req ResolveStreamRequest) (*ResolveStreamResponse, error)
}
```

### `ResolverPlugin`（`CapabilityResolver`）
```go
type ResolverPlugin interface {
	ResolveCandidates(ctx context.Context, req ResolveCandidatesRequest) (*ResolveCandidatesResponse, error)
}
```

### `TransferPlugin`（`CapabilityTransfer`）
```go
type TransferPlugin interface {
	SubmitTransfer(ctx context.Context, req SubmitTransferRequest) (*SubmitTransferResponse, error)
	GetTransferStatus(ctx context.Context, req GetTransferStatusRequest) (*GetTransferStatusResponse, error)
	CancelTransfer(ctx context.Context, req CancelTransferRequest) (*CancelTransferResponse, error)
}
```
关键响应字段：
- `GetTransferStatusResponse`：`State`、`ProgressPct`、`TargetProviderID`、`StorageKind`、`LocalPath`、`RemoteRef`、`Artifacts`、`ErrorCode`、`Message`
- `BoundArtifact`：`RemoteRef`、`Path`、`Name`、`SizeBytes`、`StorageKind`、`LocalPath`、`TechProfile`

### `QRAuthPlugin`（`CapabilityQRAuth`）
```go
type QRAuthPlugin interface {
	QRAuthStart(ctx context.Context, req QRAuthStartRequest) (*QRAuthStartResponse, error)
	QRAuthPoll(ctx context.Context, req QRAuthPollRequest) (*QRAuthPollResponse, error)
}
```

### `ArtworkPlugin`（`CapabilityArtwork`）
```go
type ArtworkPlugin interface {
	ListCoverStyles(ctx context.Context, req ListCoverStylesRequest) (*ListCoverStylesResponse, error)
	GenerateCover(ctx context.Context, req GenerateCoverRequest) (*GenerateCoverResponse, error)
}
```

---

## 4. 运行时、客户端与测试辅助

- `Serve(manifest Manifest, impl CorePlugin) error` / `ServeArgs(manifest Manifest, impl CorePlugin, args []string, stdout io.Writer) error`：处理 `--print-manifest` 与 `--socket`（或 `YIJIE_PLUGIN_SOCKET`），监听 UDS/TCP 并处理 SIGINT/SIGTERM 退出信号。
- `NewServer(manifest Manifest, impl CorePlugin, opts ...grpc.ServerOption) (*grpc.Server, error)`：校验 `Manifest` 并仅注册已声明且已实现的槽位服务。
- `Dial(target string, extraOpts ...grpc.DialOption) (*Client, error)`：连接 UDS 或 TCP 插件服务端，提供全部对应类型安全的调用方法。
- `HTTPClient(timeout ...time.Duration) *http.Client` / `HTTPClientWithPermissions(perms Permissions, timeout ...time.Duration) *http.Client`：自动通过 `YIJIE_OUTBOUND_PROXY_SOCK` 出站并在客户端与重定向阶段执行 `network_domains` 白名单拦截。
- `StartTestPlugin(tb testing.TB, manifest Manifest, impl CorePlugin) *Client`：在测试中一键启动短路径 UDS 插件服务并自动在测试结束时清理资源。
