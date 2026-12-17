# 光鸭云盘插件 (`guangya-storage`)

- **插件 ID**：`guangya-storage`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`、`transfer`
- **支持协议**：`magnet`、`ed2k`、`http`、`https`、`ftp`

## 功能特性

- **令牌自动续期**：使用 `refresh_token` 或 `access_token` 鉴权并在令牌失效时自动刷新。
- **目录浏览与增量同步**：支持分页列举目录与增量变更检测。
- **直链 / 中转播放**：支持 `redirect`（客户端直连）与 `proxy`（服务端中转）。
- **离线下载**：支持磁力、电驴与 HTTP(S)/FTP 链接提交、进度轮询与任务取消。

## 配置项

| 键 | 说明 | 默认值 |
|---|---|---|
| `refresh_token` | 从网页端或客户端获取的 Refresh Token | — |
| `access_token` | 可选，未填时通过刷新令牌自动获取 | — |
| `client_id` | 留空使用默认网页端标识，如失效可填写抓包值 | — |
| `root_path` | 根目录：留空或 `/` 表示网盘根目录 | `/` |
| `offline_dir` | 离线保存目录：留空或 `/` 表示网盘根目录 | `/` |
| `mode` | 播放模式：`redirect`（客户端直连）或 `proxy`（服务端中转） | `redirect` |

## 构建打包

```bash
make package-guangya
```
