# YiJie Plugins & SDK (`yijie.plugin.v2`)

[YiJie](https://github.com/wenfer/YiJie) 媒体服务端的官方插件仓库与 `yijie.plugin.v2` Go SDK。所有插件均基于正交能力槽位构建，通过 Unix Domain Socket JSON-gRPC 与主服务通信，并在 Linux 5 层 OS 沙箱及出站代理白名单约束下运行。

## 官方插件列表（`YY.WW.N` 同步发版，契约 `yijie.plugin.v2`）

### 数据源（`datasource`）

| 插件 | ID | 能力槽位 | 支持协议 | 说明 | 文档 |
|---|---|---|---|---|---|
| 115 网盘 | `pan115-storage` | `storage`、`transfer`、`auth.qrcode` | `magnet`、`ed2k`、`http`、`https`、`ftp`、`thunder` | 扫码登录、目录浏览、增量同步、直链/中转解析与离线下载 | [plugins/datasource/pan115](plugins/datasource/pan115) |
| 夸克网盘 | `quark-storage` | `storage`、`auth.qrcode` | — | 扫码登录、目录浏览、增量同步、服务端代理原画直链与云端转码流 | [plugins/datasource/quark](plugins/datasource/quark) |
| OpenList 桥接 | `openlist-bridge` | `storage` | — | 连接自建 OpenList 实例，提供目录浏览、增量变更枚举与直链/中转播放 | [plugins/datasource/openlist](plugins/datasource/openlist) |

### 下载器（`downloader`）

| 插件 | ID | 能力槽位 | 支持协议 | 说明 | 文档 |
|---|---|---|---|---|---|
| qBittorrent | `qbittorrent-transfer` | `transfer` | `magnet`、`torrent+base64`、`http`、`https` | 对接 WebUI v2，支持磁力/种子/链接提交、保种保护与路径映射 | [plugins/downloader/qbittorrent](plugins/downloader/qbittorrent) |
| Transmission | `transmission-transfer` | `transfer` | `magnet`、`torrent+base64`、`http`、`https` | 对接 Transmission RPC（自动 409 会话握手）、过滤未选文件与路径映射 | [plugins/downloader/transmission](plugins/downloader/transmission) |
| Aria2 | `aria2-transfer` | `transfer` | `magnet`、`torrent+base64`、`http`、`https` | 对接 JSON-RPC、磁力 `followedBy` GID 追踪与本地产物路径映射 | [plugins/downloader/aria2](plugins/downloader/aria2) |

## 安装与使用

1. 前往本仓库 [Releases](https://github.com/wenfer/YiJie-plugins/releases) 下载对应平台安装包（支持 `linux/amd64` 与 `linux/arm64`，可用 `SHA256SUMS.txt` 校验完整性）。
2. 进入 YiJie 管理端 **插件 → 安装插件** 上传 `.tar.gz` 压缩包。
3. 点击 **配置与详情** 填写服务地址/凭据（或扫码登录），确认权限后 **启用** 插件。

> **本地下载器（qBittorrent / Transmission / Aria2）配置提示**：
> - 若下载器部署在局域网或本机，请在 YiJie **系统设置 → 高级网络与播放参数 → 局域网白名单** 中放行对应 IP/主机名；
> - 若下载器容器路径与 YiJie 宿主机路径不同，请在插件配置中填写 `path_mappings`（如 `/downloads=/mnt/media/downloads`）；
> - 将宿主机下载根目录加入 YiJie **系统设置 → 媒体目录白名单**，并在 **系统设置 → 基础设置** 按需配置「本地下载入库方式」（硬链 / 原地只读挂载 / 复制 / 移动）与「默认下载器」。

## 开发文档与 SDK

- [插件开发指南（PLUGIN_DEVELOPMENT.md）](docs/PLUGIN_DEVELOPMENT.md)：正交能力槽位模型、5 分钟最小示例、`transfer_schemes` 与沙箱安全约定、测试打包规范
- [SDK API 参考（SDK_REFERENCE.md）](docs/SDK_REFERENCE.md)：`github.com/wenfer/YiJie-plugins/sdk/pluginv2` 完整接口、消息字段与测试辅助函数说明

## 本地构建与测试

```bash
# 运行全部单元测试与 gRPC 集成测试
make test

# 静态检查
go vet ./...

# 生成全部插件 linux/amd64 与 linux/arm64 安装包（产出至 dist/*.tar.gz）
make package-all

# 单独打包某个插件（示例）
make package-qbittorrent

# 清理构建产物
make clean
```

## 目录结构

```
.
├── docs/
│   ├── PLUGIN_DEVELOPMENT.md   # 第三方插件开发指南
│   └── SDK_REFERENCE.md        # sdk/pluginv2 API 参考
├── internal/
│   └── dlutil/                 # 下载器插件共用工具（路径映射、影片过滤、磁力/种子哈希解析）
├── plugins/
│   ├── datasource/
│   │   ├── openlist/           # OpenList 桥接插件
│   │   ├── pan115/             # 115 网盘插件
│   │   └── quark/              # 夸克网盘插件
│   └── downloader/
│       ├── aria2/              # Aria2 下载器插件
│       ├── qbittorrent/        # qBittorrent 下载器插件
│       └── transmission/       # Transmission 下载器插件
├── sdk/
│   └── pluginv2/               # yijie.plugin.v2 Go SDK
├── Makefile
├── LICENSE
└── go.mod
```

## 开源协议

本项目基于 [MIT License](LICENSE) 开源。
