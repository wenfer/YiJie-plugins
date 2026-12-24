# YiJie 插件开发指南（`yijie.plugin.v2`）

YiJie 采用进程级沙箱与基于 Unix Domain Socket（JSON-encoded gRPC）的插件契约 `yijie.plugin.v2`。开发者只需引入 `github.com/wenfer/YiJie-plugins/sdk/pluginv2`，实现对应的 Go 接口（类似特性 trait）并声明 `Manifest`，即可打包上传到 YiJie 管理端运行。

---

## 1. 能力槽位（正交接口设计）

每个插件必须实现核心接口 `CorePlugin`，并按需组合以下一个或多个能力槽位（同一个结构体可同时实现多个接口）：

| 能力常量 | 接口类型 | 核心 RPC 方法 | 典型用途 |
|---|---|---|---|
| `CapabilityCatalog` (`"catalog"`) | `CatalogPlugin` | `SearchCatalog` / `GetWorkDetail` / `ListFeed` | 第三方榜单、片单聚合、扩展元数据 |
| `CapabilityStorage` (`"storage"`) | `StoragePlugin` | `ListDir` / `WatchChanges` / `ResolveStream` | 云盘 / OpenList 等存储挂载与直链/中转解析 |
| `CapabilityResolver` (`"resolver"`) | `ResolverPlugin` | `ResolveCandidates` | 站内搜索、PT/BT 索引、字幕与种子资源解析 |
| `CapabilityTransfer` (`"transfer"`) | `TransferPlugin` | `SubmitTransfer` / `GetTransferStatus` / `CancelTransfer` | 下载器（qBittorrent / Transmission / Aria2）或云盘离线转存 |
| `CapabilityArtwork` (`"artwork"`) | `ArtworkPlugin` | `ListCoverStyles` / `GenerateCover` | 媒体库特效封面渲染与视觉风格封装 |
| `CapabilityQRAuth` (`"auth.qrcode"`) | `QRAuthPlugin` | `QRAuthStart` / `QRAuthPoll` | 可选扩展能力：扫码登录并在确认后持久化敏感配置 |

> **强约束**：`pluginv2.NewServer` 在启动时会校验证书声明的 `Capabilities` 是否均已在实现结构体上实现（例如声明 `"transfer"` 必须实现 `TransferPlugin`），未实现会直接拒绝启动；未在 Manifest 中声明的能力 RPC 会返回 `codes.Unimplemented`。

---

## 2. 快速上手：最小下载器插件（5 分钟示例）

下面演示如何用纯 Go 实现一个最小 `TransferPlugin`：

```go
package main

import (
	"context"
	"net/http"
	"os"
	"time"

	"github.com/wenfer/YiJie-plugins/sdk/pluginv2"
)

type myDownloader struct {
	httpCli *http.Client
	baseURL string
}

func manifest() pluginv2.Manifest {
	return pluginv2.Manifest{
		ID:              "my-downloader",
		Name:            "我的下载器",
		Version:         "1.0.0",
		ContractVersion: pluginv2.ContractVersion, // "2.0"
		Entrypoint:      "my-downloader",
		Capabilities:    []string{pluginv2.CapabilityTransfer},
		TransferSchemes: []string{"magnet", "torrent+base64", "http", "https"},
		ConfigSchema: []pluginv2.ConfigField{
			{Key: "base_url", Label: "服务地址", Type: "string", Description: "例如 http://192.168.1.10:8080"},
			{Key: "api_key", Label: "API 密钥", Type: "secret"},
		},
		Permissions: pluginv2.Permissions{
			NetworkDomains: []string{"*"},
			ResourceLimits: &pluginv2.ResourceLimits{
				MaxMemoryMB:  128,
				MaxCPUMilli:  500,
				MaxOpenFiles: 256,
				MaxPids:      32,
			},
		},
		Sandbox: &pluginv2.SandboxMeta{RequireOutboundProxy: true},
	}
}

func (d *myDownloader) Configure(_ context.Context, cfg map[string]string) error {
	d.baseURL = cfg["base_url"]
	return nil
}

func (d *myDownloader) Health(ctx context.Context) (*pluginv2.HealthResponse, error) {
	if d.baseURL == "" {
		// 未填写配置时返回 Healthy=true (awaiting_config)，避免宿主守护循环重启插件
		return &pluginv2.HealthResponse{Healthy: true, Message: "awaiting_config"}, nil
	}
	return &pluginv2.HealthResponse{Healthy: true, Message: "ok"}, nil
}

func (d *myDownloader) SubmitTransfer(ctx context.Context, req pluginv2.SubmitTransferRequest) (*pluginv2.SubmitTransferResponse, error) {
	return &pluginv2.SubmitTransferResponse{TransferID: "task-1", State: pluginv2.TransferStateQueued}, nil
}

func (d *myDownloader) GetTransferStatus(ctx context.Context, req pluginv2.GetTransferStatusRequest) (*pluginv2.GetTransferStatusResponse, error) {
	return &pluginv2.GetTransferStatusResponse{
		TransferID:       req.TransferID,
		State:            pluginv2.TransferStateCompleted,
		ProgressPct:      100,
		StorageKind:      pluginv2.StorageKindLocal,
		LocalPath:        "/downloads/Movie.2024.mkv",
		TargetProviderID: "my-downloader",
	}, nil
}

func (d *myDownloader) CancelTransfer(ctx context.Context, req pluginv2.CancelTransferRequest) (*pluginv2.CancelTransferResponse, error) {
	return &pluginv2.CancelTransferResponse{TransferID: req.TransferID, Canceled: true, State: pluginv2.TransferStateCanceled}, nil
}

func main() {
	d := &myDownloader{httpCli: pluginv2.HTTPClientWithPermissions(manifest().Permissions, 15*time.Second)}
	if err := pluginv2.ServeArgs(manifest(), d, os.Args[1:], os.Stdout); err != nil {
		os.Exit(1)
	}
}
```

---

## 3. Manifest 规范与多插件路由

### 3.1 `transfer_schemes` 协议声明
同时启用多个 `transfer` 插件时（例如同时安装 115 网盘与 qBittorrent），宿主会根据候选资源的 `resource_token` 前缀（如 `magnet`、`torrent+base64`、`ed2k`、`http`、`https`）过滤支持的插件，结合全局「默认下载器」配置完成路由：
- BT 下载器建议声明：`[]string{"magnet", "torrent+base64", "http", "https"}`
- 离线网盘建议声明：如 `[]string{"magnet", "ed2k", "http", "https", "ftp", "thunder"}`
- 留空或 `"*"` 表示通配兼容（建议显式声明以防止错配）

### 3.2 `storage_kind` 与本地/云端产物区分
`GetTransferStatus` 在完成（`TransferStateCompleted`）时支持两类产物模式：
- **云端虚拟源**（默认 / `StorageKindVirtual`）：返回 `RemoteRef`（及多文件 `Artifacts`），由 YiJie 挂载为虚拟源并在播放时调用本插件的 `StoragePlugin.ResolveStream`。
- **本地文件源**（`StorageKindLocal`）：将 `StorageKind` 设为 `pluginv2.StorageKindLocal` 并填充 `LocalPath`（宿主机可见路径，通常通过插件 `path_mappings` 将容器内路径转为宿主机路径）。宿主收到后会自动按用户配置的入库模式（硬链/原地只读挂载/复制/移动）并经目录白名单安全校验后挂载入库。

### 3.3 私有 PT `.torrent` 安全约定
资源索引插件（`ResolverPlugin`）严禁将站点 Cookie 或带私密 Passkey 的下载方式跨插件透传。建议在自己沙箱内拉取 `.torrent` 字节后编码为：
```
torrent+base64:<base64 编码的 .torrent 原文>
```
交给 `SubmitTransferRequest.ResourceToken`，由下载器插件解析上传。

---

## 4. 沙箱、网络与安全红线

1. **必须走沙箱出站代理**：所有外网/内网 HTTP 请求务必使用 `pluginv2.HTTPClient(timeout)` 或 `pluginv2.HTTPClientWithPermissions(perms, timeout)`。宿主启动插件时会注入环境变量 `YIJIE_OUTBOUND_PROXY_SOCK`，并在代理层同时校验 `permissions.network_domains`、管理员系统设置的「局域网白名单（`allowed_lan_hosts`）」以及云元数据 IP 屏蔽。
2. **禁止泄露敏感凭据**：`Configure` 收到的密钥（`password`、`token`、`cookie`、`rpc_secret`）严禁打印到标准输出/错误日志或拼进 gRPC 错误返回体中。
3. **健康检查保护（`awaiting_config`）**：刚安装尚未配置连接地址或密钥时，`Health()` 应返回 `&HealthResponse{Healthy: true, Message: "awaiting_config"}` 并对远端探测结果做短 TTL 缓存（建议成功 2 分钟、失败 15 秒），避免宿主 5 秒探活高频刷接口或误判重启。
4. **保种只读安全**：BT 下载器插件在 `CancelTransfer` 时默认应传 `deleteFiles=false`（仅从下载器移除任务，通过开关选项由用户显式开启才删除磁盘文件）。

---

## 5. 本地测试与发布打包

### 5.1 使用 `pluginv2.StartTestPlugin` 编写集成测试
```go
func TestMyPluginRoundTrip(t *testing.T) {
	cli := pluginv2.StartTestPlugin(t, manifest(), newMyPlugin())
	ctx := context.Background()

	hs, err := cli.Handshake(ctx, pluginv2.HandshakeRequest{
		CoreVersion:     "test",
		ContractVersion: pluginv2.ContractVersion,
	})
	// 断言 Capabilities、Health 与业务 RPC ...
	_ = hs
}
```
运行测试（含竞态检查）：
```bash
go test -v -race -count=1 ./...
go vet ./...
```

### 5.2 打包格式要求
YiJie 管理端上传的 `.tar.gz` 压缩包根目录须直接包含两项：
1. `manifest.json`（可通过 `-ldflags "-s -w -X main.pluginVersion=<YY.WW.N>"` 注入版本号后，运行 `./<entrypoint> --print-manifest > manifest.json` 生成）
2. 与 `manifest.json` 中 `entrypoint` 同名的静态可执行 Linux 二进制（`CGO_ENABLED=0 GOOS=linux`）

本仓库统一采用与 YiJie 主仓一致的 `YY.WW.N` 周构建版本号规范，根目录 `Makefile` 与 CI 已集成 `-ldflags` 注入与一键打包目标：
```bash
make package-all    # 生成 linux/amd64 与 linux/arm64 全部插件包到 dist/
make test           # 运行全仓单元与 gRPC 集成测试
make clean          # 清理 bin/ 与 dist/
```
