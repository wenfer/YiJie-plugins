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

`cookie` 是用户唯一需要提供的 115 凭据（支持扫码登录，或直接粘贴浏览器复制的完整 Cookie 请求头）；其余配置项均通过交互选择器完成（旧版 `root_cid`、`offline_dir_cid`、`user_agent`、`qr_app` 仍保持向后兼容）：

| 键 | 说明 | 默认值 |
|---|---|---|
| `cookie` | 登录 Cookie（唯一需要提供的 115 凭据：扫码自动写入或粘贴浏览器完整 Cookie） | — |
| `root_path` | 浏览与挂载起始目录（`remote_dir` 选择器按 Cookie 自动拉取） | `/` |
| `offline_dir` | 离线任务保存目录（`remote_dir` 选择器按 Cookie 自动拉取） | `/` |
| `mode` | 默认交付模式：`proxy`（服务端中转）或 `redirect`（客户端 302 直连 115 CDN，需客户端与服务端同网络出口） | `proxy` |

## 构建打包

```bash
make package-pan115
```
