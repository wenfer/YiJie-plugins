# 夸克网盘插件 (`quark-storage`)

- **插件 ID**：`quark-storage`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`、`auth.qrcode`

## 功能特性

- **扫码登录**：对接夸克 UOP 登录接口，支持管理端一键生成二维码并自动保存鉴权 Cookie，同时支持粘贴浏览器完整 Cookie 请求头。
- **动态 `__puus` 刷新**：自动捕获夸克接口响应头中的 `Set-Cookie` 并合并更新内存会话，确保直链拉流时 Cookie 始终有效。
- **目录浏览与增量同步**：支持浏览云端目录、分页列举与增量变更检测。
- **原画代理 / 云端转码播放**：原画模式通过服务端代理携带 `Cookie`、`Referer` 与 PC 客户端 `User-Agent` 拉流，遇到大文件下载限制（错误码 `23018`）时自动回退至云端 HLS 转码流（`/1/clouddrive/file/v2/play`）。

## 配置项

| 键 | 说明 | 默认值 |
|---|---|---|
| `cookie` | 登录 Cookie：支持扫码登录，或粘贴浏览器中的完整 Cookie | — |
| `root_path` | 根目录：留空或 `/` 表示网盘根目录 | `/` |
| `mode` | 播放模式：`proxy`（服务端代理播原画，大文件受限时自动切转码）或 `transcoded`（云端转码流） | `proxy` |

## 构建打包

```bash
make package-quark
```
