# PikPak 插件 (`pikpak-storage`)

- **插件 ID**：`pikpak-storage`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`、`transfer`
- **支持协议**：`magnet`、`ed2k`、`http`、`https`、`ftp`

## 功能特性

- **多种登录方式**：支持配置 `refresh_token`（推荐）或账号密码登录。
- **目录浏览与增量同步**：支持分页列举目录、过滤回收站文件与增量变更检测。
- **原画 / 中转 / 云端转码播放**：支持 `redirect`（客户端直连）、`proxy`（服务端中转）与 `transcoded`（云端转码流）。
- **离线下载**：支持磁力、电驴、HTTP(S)/FTP 链接提交、进度轮询与任务取消。

## 配置项

| 键 | 说明 | 默认值 |
|---|---|---|
| `refresh_token` | 刷新令牌：填写后优先于账号密码使用 | — |
| `username` | 账号（邮箱或手机号，与刷新令牌二选一） | — |
| `password` | 密码 | — |
| `root_path` | 根目录：留空或 `/` 表示网盘根目录 | `/` |
| `offline_dir` | 离线保存目录：留空或 `/` 表示网盘根目录 | `/` |
| `mode` | 播放模式：`redirect`、`proxy` 或 `transcoded` | `redirect` |

## 构建打包

```bash
make package-pikpak
```
