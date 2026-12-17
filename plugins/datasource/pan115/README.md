# 115 网盘插件 (`pan115-storage`)

- **插件 ID**：`pan115-storage`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`、`transfer`、`auth.qrcode`
- **支持协议**：`magnet`、`ed2k`、`http`、`https`、`ftp`、`thunder`

## 功能特性

- **扫码登录**：支持管理端一键生成二维码并自动保存鉴权 Cookie，支持多种客户端标识（`web` / `tv` / `android` / `ios` 等）。
- **云端目录浏览与增量同步**：支持虚拟挂载分页列举与文件变动检测。
- **直链解析与 302 / 中转交付**：支持 `proxy`（服务端携带请求头中转）与 `redirect`（透传客户端 `User-Agent` 申请直链，返回 302 让客户端直连 115 CDN）。
- **离线下载**：接入 YiJie 待入库流程，支持磁力、电驴、HTTP(S)/FTP/迅雷链接提交、进度轮询、多集产物拆分与取消。

## 配置项

| 键 | 说明 | 默认值 |
|---|---|---|
| `cookie` | 登录 Cookie：支持扫码登录，或粘贴浏览器中的完整 Cookie | — |
| `root_path` | 根目录：留空或 `/` 表示网盘根目录 | `/` |
| `offline_dir` | 离线保存目录：留空或 `/` 表示使用账号默认离线目录 | `/` |
| `mode` | 播放模式：`proxy`（服务端中转）或 `redirect`（客户端直连，需与服务端同网络出口） | `proxy` |

## 构建打包

```bash
make package-pan115
```
