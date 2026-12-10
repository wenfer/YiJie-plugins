# 115 网盘插件 (`pan115-storage`)

- **插件 ID**：`pan115-storage`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`、`transfer`、`auth.qrcode`
- **支持协议**：`magnet`、`ed2k`、`http`、`https`、`ftp`、`thunder`

## 功能特性

- **扫码登录**：支持管理端一键生成二维码并自动保存鉴权 Cookie，支持多种客户端标识（`web` / `tv` / `android` / `ios` 等）。
- **云端目录浏览与增量同步**：支持虚拟挂载分页列举与文件变动检测。
- **直链解析与中转交付**：按交付策略返回直链及必需的 `User-Agent` / `Cookie` 请求头（推荐使用 `proxy` 模式由 YiJie 统一中转）。
- **离线下载**：接入 YiJie 待入库流程，支持磁力、电驴、HTTP(S)/FTP/迅雷链接提交、进度轮询、多集产物拆分与取消。

## 配置项

| 键 | 说明 | 默认值 |
|---|---|---|
| `cookie` | 登录 Cookie（扫码后自动写入，也可手动填写） | — |
| `root_cid` | 浏览与挂载起始目录 CID | `0` |
| `offline_dir_cid` | 离线任务保存目录 CID | `0` |
| `user_agent` | 请求与拉流使用的 User-Agent | 内置桌面端 UA |
| `mode` | 默认交付模式（`proxy` / `redirect`） | `proxy` |
| `qr_app` | 扫码登录端类型 | `web` |

## 构建打包

```bash
make package-pan115
```
