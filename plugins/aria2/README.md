# Aria2 下载器插件 (`aria2-transfer`)

- **插件 ID**：`aria2-transfer`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`transfer`
- **支持协议**：`magnet`、`torrent+base64`、`http`、`https`

## 配置项

| 键 | 说明 | 示例 |
|---|---|---|
| `base_url` | Aria2 JSON-RPC 地址（可省略 `/jsonrpc` 后缀） | `http://192.168.1.10:6800` |
| `rpc_secret` | 对应 Aria2 启动参数 `--rpc-secret` 的密钥（未设置可留空） | — |
| `download_dir` | 可选覆盖下载目录（下载器视角路径） | `/downloads/aria2` |
| `path_mappings` | 下载器路径到宿主机路径映射（每行一条 `下载器前缀=宿主机前缀`） | `/downloads=/mnt/media/downloads` |

## 说明

- 自动追踪磁力任务 `followedBy` GID 跳转，从元数据解析阶段无缝衔接实际内容下载进度。
- 自动忽略未选中文件及样本/预告片，并将完成产物以 `local` 存储类型交由 YiJie 按配置的入库方式整理挂载。

## 构建打包

```bash
make package-aria2
```
