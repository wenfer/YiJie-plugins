# YiJie Plugins & SDK (`yijie.plugin.v2`)

[YiJie](https://github.com/wenfer/YiJie) 媒体服务端的官方插件仓库与 `yijie.plugin.v2` Go SDK。所有插件均基于能力槽位构建，通过 Unix Domain Socket JSON-gRPC 与主服务通信，并在 Linux 沙箱及出站代理白名单约束下运行。

## 官方插件列表（`YY.WW.N` 同步发版，契约 `yijie.plugin.v2`）

### 数据源（`datasource`）

| 插件 | ID | 能力槽位 | 支持协议 | 说明 | 文档 |
|---|---|---|---|---|---|
| 115 网盘 | `pan115-storage` | `storage`、`transfer`、`auth.qrcode` | `magnet`、`ed2k`、`http`、`https`、`ftp`、`thunder` | 挂载 115 网盘目录并播放，支持扫码登录与离线下载 | [plugins/datasource/pan115](plugins/datasource/pan115) |
| 123 云盘 | `pan123-storage` | `storage` | — | 挂载 123 云盘目录并播放，支持直链与服务端中转 | [plugins/datasource/pan123](plugins/datasource/pan123) |
| 阿里云盘 | `alipan-storage` | `storage`、`auth.qrcode` | — | 挂载阿里云盘目录并播放，支持扫码登录、原画直链与云端转码 | [plugins/datasource/alipan](plugins/datasource/alipan) |
| PikPak | `pikpak-storage` | `storage`、`transfer` | `magnet`、`ed2k`、`http`、`https`、`ftp` | 挂载 PikPak 目录并播放，支持原画直链、云端转码与离线下载 | [plugins/datasource/pikpak](plugins/datasource/pikpak) |
| 光鸭云盘 | `guangya-storage` | `storage`、`transfer` | `magnet`、`ed2k`、`http`、`https`、`ftp` | 挂载光鸭云盘目录并播放，支持直链、中转与离线下载 | [plugins/datasource/guangya](plugins/datasource/guangya) |
| 清真云 | `halalcloud-storage` | `storage`、`transfer`、`auth.qrcode` | `magnet`、`ed2k`、`http`、`https`、`ftp` | 挂载清真云目录并播放，支持扫码登录、直链中转与离线下载 | [plugins/datasource/halalcloud](plugins/datasource/halalcloud) |
| 夸克网盘 | `quark-storage` | `storage`、`auth.qrcode` | — | 挂载夸克网盘目录并播放，支持 TV 直连、扫码登录与云端转码 | [plugins/datasource/quark](plugins/datasource/quark) |
| OpenList | `openlist-bridge` | `storage` | — | 连接 OpenList，浏览目录并支持直链或中转播放 | [plugins/datasource/openlist](plugins/datasource/openlist) |

### 下载器（`downloader`）

| 插件 | ID | 能力槽位 | 支持协议 | 说明 | 文档 |
|---|---|---|---|---|---|
| qBittorrent | `qbittorrent-transfer` | `transfer` | `magnet`、`torrent+base64`、`http`、`https` | 连接 qBittorrent 接收下载任务，完成后自动入库 | [plugins/downloader/qbittorrent](plugins/downloader/qbittorrent) |
| Transmission | `transmission-transfer` | `transfer` | `magnet`、`torrent+base64`、`http`、`https` | 连接 Transmission 接收下载任务，完成后自动入库 | [plugins/downloader/transmission](plugins/downloader/transmission) |
| Aria2 | `aria2-transfer` | `transfer` | `magnet`、`torrent+base64`、`http`、`https` | 连接 Aria2 接收下载任务，完成后自动入库 | [plugins/downloader/aria2](plugins/downloader/aria2) |
| CloudDrive2 | `cd2-transfer` | `transfer` | `magnet`、`ed2k`、`http`、`https`、`ftp`、`thunder` | 连接 CloudDrive2 提交云下载任务，完成后自动入库 | [plugins/downloader/cd2](plugins/downloader/cd2) |

### 封面与视觉（`artwork`）

| 插件 | ID | 能力槽位 | 支持协议 | 说明 | 文档 |
|---|---|---|---|---|---|
| 媒体库封面生成 | `covergen-artwork` | `artwork` | — | 根据影视海报和标题生成多种风格的媒体库封面 | [plugins/artwork/covergen](plugins/artwork/covergen) |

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
│   ├── dlutil/                 # 下载器插件共用工具（路径映射、影片过滤、磁力/种子哈希解析）
│   └── grpcweb/                # 轻量 gRPC-Web 协议客户端
├── plugins/
│   ├── artwork/
│   │   └── covergen/           # 媒体库封面生成插件（内置开源中文字体与 6 套封面风格）
│   ├── datasource/
│   │   ├── alipan/             # 阿里云盘插件
│   │   ├── guangya/            # 光鸭云盘插件
│   │   ├── halalcloud/         # 清真云插件
│   │   ├── openlist/           # OpenList 插件
│   │   ├── pan115/             # 115 网盘插件
│   │   ├── pan123/             # 123 云盘插件
│   │   ├── pikpak/             # PikPak 插件
│   │   └── quark/              # 夸克网盘插件
│   └── downloader/
│       ├── aria2/              # Aria2 下载器插件
│       ├── cd2/                # CloudDrive2 云下载插件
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
