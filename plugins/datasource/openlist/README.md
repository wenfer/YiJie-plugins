# OpenList 网盘桥接插件 (`openlist-bridge`)

- **插件 ID**：`openlist-bridge`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`

## 配置项

| 键 | 说明 | 示例 |
|---|---|---|
| `base_url` | 自建 OpenList 实例地址 | `http://192.168.1.10:5244` |
| `username` / `password` | 登录账号密码（与 `token` 二选一） | — |
| `token` | 静态访问令牌（填写后优先使用） | — |
| `root_path` | 挂载根目录路径 | `/` |
| `mode` | 交付模式：`redirect`（默认）或 `proxy` | `redirect` |
| `ttl_sec` | 直链有效期（秒），默认 `300` | `300` |

> 若 OpenList 部署在局域网 IP 或内网域名，请在 YiJie 系统设置的「局域网白名单」中放行对应主机名/IP。

## 构建打包

```bash
make package-openlist
```
