# 阿里云盘插件 (`alipan-storage`)

- **插件 ID**：`alipan-storage`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`、`auth.qrcode`

## 功能特性

- **扫码与令牌鉴权**：支持使用开放平台应用扫码登录自动获取 `refresh_token`，也支持粘贴现有令牌并配置第三方 OAuth 令牌服务地址进行刷新。
- **目录浏览与增量同步**：支持切换资源库与备份盘，支持分页列举及增量变更检测。
- **原画 / 中转 / 云端转码播放**：支持 `redirect`（客户端直连）、`proxy`（服务端中转）与 `transcoded`（云端 HLS 转码流）。

## 配置项

| 键 | 说明 | 默认值 |
|---|---|---|
| `refresh_token` | 刷新令牌：配置开放平台应用后可扫码获取，或直接粘贴 Refresh Token | — |
| `client_id` | 使用自有开放平台应用时填写 | — |
| `client_secret` | 使用自有开放平台应用时填写 | — |
| `oauth_token_url` | 未填 Client ID 时用于刷新令牌的接口地址 | — |
| `drive_type` | 网盘空间：`resource`（资源库）或 `backup`（备份盘） | `resource` |
| `root_path` | 根目录：留空或 `/` 表示网盘根目录 | `/` |
| `mode` | 播放模式：`redirect`、`proxy` 或 `transcoded` | `redirect` |

## 构建打包

```bash
make package-alipan
```
