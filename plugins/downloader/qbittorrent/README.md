# qBittorrent 插件 (`qbittorrent-transfer`)

- **插件 ID**：`qbittorrent-transfer`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`transfer`
- **支持协议**：`magnet`、`torrent+base64`、`http`、`https`

## 配置项

| 键 | 说明 | 示例 |
|---|---|---|
| `base_url` | qBittorrent WebUI 地址 | `http://192.168.1.10:8080` |
| `username` / `password` | WebUI 登录账号与密码（本地免密时可留空） | — |
| `category` | 任务分类，默认 `yijie` | `yijie` |
| `save_path` | 下载目录（留空使用下载器默认目录，填写下载器内可见的路径） | `/downloads/yijie` |
| `path_mappings` | 路径映射（每行一条：`下载器路径=宿主机路径`） | `/downloads=/mnt/media/downloads` |
| `delete_files_on_cancel` | 取消任务时删除文件（开启后会删除本地文件，PT 保种建议关闭） | `false` |

## 配合 YiJie 入库 checklist

1. 若 qBittorrent 在局域网/本机运行，在 YiJie 系统设置的「局域网白名单」添加对应 IP 或域名。
2. 在 YiJie 系统设置的「媒体目录白名单」添加宿主机下载根目录（经 `path_mappings` 映射后的路径）。
3. 在 YiJie 系统设置中选择「本地下载入库方式」（推荐默认硬链到媒体库，跨盘自动回退原地只读挂载）。

## 构建打包

```bash
make package-qbittorrent
```
