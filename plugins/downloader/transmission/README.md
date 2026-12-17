# Transmission 插件 (`transmission-transfer`)

- **插件 ID**：`transmission-transfer`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`transfer`
- **支持协议**：`magnet`、`torrent+base64`、`http`、`https`

## 配置项

| 键 | 说明 | 示例 |
|---|---|---|
| `base_url` | Transmission RPC 地址（可省略 `/transmission/rpc` 后缀） | `http://192.168.1.10:9091` |
| `username` / `password` | HTTP Basic Auth 账号密码（未开启鉴权可留空） | — |
| `download_dir` | 下载目录（留空使用下载器默认目录，填写下载器内可见的路径） | `/downloads/complete` |
| `path_mappings` | 路径映射（每行一条：`下载器路径=宿主机路径`） | `/downloads=/mnt/media/downloads` |
| `delete_files_on_cancel` | 取消任务时删除文件（开启后会删除本地文件，PT 保种建议关闭） | `false` |

## 说明

- 自动处理 Transmission RPC 409 `X-Transmission-Session-Id` 会话握手。
- 自动过滤未勾选文件（`fileStats.wanted=false`）及样本/预告片，仅将视频文件交给 YiJie 入库。

## 构建打包

```bash
make package-transmission
```
