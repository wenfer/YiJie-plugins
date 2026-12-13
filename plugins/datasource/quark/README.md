# 夸克网盘插件 (`quark-storage`)

- **插件 ID**：`quark-storage`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`、`auth.qrcode`

## 功能特性

- **扫码登录**：对接夸克 UOP 登录接口，支持管理端一键生成二维码并自动保存鉴权 Cookie，同时支持粘贴浏览器完整 Cookie 请求头。
- **动态 `__puus` 刷新**：自动捕获夸克接口响应头中的 `Set-Cookie` 并合并更新内存会话，确保直链拉流时 Cookie 始终有效。
- **目录浏览与增量同步**：支持 `remote_dir` 目录选择器按当前 Cookie 自动拉取云端目录，支持分页列举与增量变更检测。
- **服务端代理直链 / 云端转码播放**：原画模式通过服务端代理携带 `Cookie`、`Referer` 与 PC 客户端 `User-Agent` 拉流，遇到大文件下载限制（错误码 `23018`）时自动回退至云端 HLS 转码流（`/1/clouddrive/file/v2/play`）。

## 配置项

`cookie` 是用户唯一需要提供的夸克凭据，其余配置项均通过交互组件完成：

| 键 | 说明 | 默认值 |
|---|---|---|
| `cookie` | 登录 Cookie（唯一需要提供的凭据：扫码自动写入或粘贴浏览器完整 Cookie） | — |
| `root_path` | 浏览与挂载起始目录（`remote_dir` 选择器按 Cookie 自动拉取） | `/` |
| `mode` | 默认播放模式：`proxy`（原画服务端代理，大文件自动回退转码）或 `transcoded`（云端 HLS 转码流） | `proxy` |

## 构建打包

```bash
make package-quark
```
