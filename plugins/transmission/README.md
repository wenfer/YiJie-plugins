# Transmission 下载器插件 (`transmission-transfer`)

- **插件 ID**：`transmission-transfer`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`transfer`
- **支持协议**：`magnet`、`torrent+base64`、`http`、`https`

## 配置项

| 键 | 说明 | 示例 |
|---|---|---|
| `base_url` | Transmission RPC 地址（可省略 `/transmission/rpc` 后缀） | `http://192.168.1.10:9091` |
| `username` / `password` | HTTP Basic Auth 账号密码（未开启鉴权可留空） | — |
| `download_dir` | 可选覆盖下载目录（下载器视角路径） | `/downloads/complete` |
| `path_mappings` | 下载器路径到宿主机路径映射（每行一条 `下载器前缀=宿主机前缀`） | `/downloads=/mnt/media/downloads` |
| `delete_files_on_cancel` | 取消任务时删除磁盘文件，默认 `false` 保护 PT 保种 | `false` |

## 说明

- 自动处理 Transmission RPC 409 `X-Transmission-Session-Id` 会话握手。
- 自动过滤未勾选文件（`fileStats.wanted=false`）及样本/预告片，仅回传实际视频产物给 YiJie 入库。

## 构建打包

```bash
make package-transmission
```
