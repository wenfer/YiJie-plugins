# 123 云盘插件 (`pan123-storage`)

- **插件 ID**：`pan123-storage`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`

## 功能特性

- **开放平台鉴权**：使用 `client_id` 与 `client_secret` 自动换取并刷新 `access_token`。
- **目录浏览与增量同步**：支持分页列举目录、过滤回收站文件与增量变更检测。
- **直链 / 中转播放**：支持 `redirect`（客户端直连）与 `proxy`（服务端中转）。

## 配置项

| 键 | 说明 | 默认值 |
|---|---|---|
| `client_id` | 123 云盘开放平台应用的 Client ID | — |
| `client_secret` | 123 云盘开放平台应用的 Client Secret | — |
| `root_path` | 根目录：留空或 `/` 表示网盘根目录 | `/` |
| `mode` | 播放模式：`redirect`（客户端直连）或 `proxy`（服务端中转） | `redirect` |

## 构建打包

```bash
make package-pan123
```
