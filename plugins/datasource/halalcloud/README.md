# 清真云插件 (`halalcloud-storage`)

- **插件 ID**：`halalcloud-storage`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`、`transfer`、`auth.qrcode`
- **支持协议**：`magnet`、`ed2k`、`http`、`https`、`ftp`

## 功能特性

- **扫码与令牌鉴权**：支持扫码授权获取 `refresh_token`，并在访问令牌失效时自动续期。
- **目录浏览与增量同步**：支持分页列举目录与增量变更检测。
- **直链 / 中转播放**：支持 `redirect`（客户端直连）与 `proxy`（服务端中转）。
- **离线下载**：支持磁力、电驴与 HTTP(S)/FTP 链接提交、进度轮询与任务取消。

## 配置项

| 键 | 说明 | 默认值 |
|---|---|---|
| `refresh_token` | 刷新令牌：支持扫码登录，或粘贴 Refresh Token | — |
| `root_path` | 根目录：留空或 `/` 表示网盘根目录 | `/` |
| `offline_dir` | 离线保存目录：留空或 `/` 表示网盘根目录 | `/` |
| `mode` | 播放模式：`redirect`（客户端直连）或 `proxy`（服务端中转） | `redirect` |
| `app_id` | App ID，留空使用默认值 | — |
| `app_secret` | App Secret，留空使用默认值 | — |

## 构建打包

```bash
make package-halalcloud
```
