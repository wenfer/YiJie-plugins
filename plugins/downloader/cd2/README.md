# CloudDrive2 插件 (`cd2-transfer`)

- **插件 ID**：`cd2-transfer`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`transfer`
- **支持协议**：`magnet`、`ed2k`、`http`、`https`、`ftp`、`thunder`

## 配置项

| 键 | 说明 | 示例 |
|---|---|---|
| `base_url` | CloudDrive2 服务地址 | `http://192.168.1.10:19798` |
| `api_token` | API 令牌（填写后优先于用户名和密码使用） | — |
| `username` / `password` | 登录账号密码（与 API 令牌二选一） | — |
| `save_path` | CloudDrive2 内的云下载保存路径 | `/115/downloads` |
| `path_mappings` | 将 CloudDrive2 路径映射为宿主机挂载路径（每行一条：`CD2路径=宿主机路径`） | `/115=/mnt/cd2/115` |
| `delete_files_on_cancel` | 取消任务时删除云端文件，默认 `false` | `false` |

## 说明

- 通过 CloudDrive2 gRPC-Web 接口提交与轮询云下载任务，并在完成后自动过滤样本视频，按 `path_mappings` 映射本地挂载路径交给 YiJie 入库。

## 构建打包

```bash
make package-cd2
```
