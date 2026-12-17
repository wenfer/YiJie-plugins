# OpenList 插件 (`openlist-bridge`)

- **插件 ID**：`openlist-bridge`
- **发布版本**：跟随仓库 `YY.WW.N`（契约 `yijie.plugin.v2`）
- **能力槽位**：`storage`

## 配置项

| 键 | 说明 | 示例 |
|---|---|---|
| `base_url` | OpenList 服务地址 | `http://192.168.1.10:5244` |
| `username` / `password` | 登录账号密码（与访问令牌二选一） | — |
| `token` | 访问令牌（填写后优先于用户名和密码使用） | — |
| `root_path` | 根目录（支持目录选择器） | `/` |
| `mode` | 播放模式：`redirect`（客户端直连）或 `proxy`（服务端中转） | `redirect` |
| `ttl_sec` | 直链缓存时长（秒），留空默认 `300` | `300` |

> 若 OpenList 部署在局域网 IP 或内网域名，请在 YiJie 系统设置的「局域网白名单」中放行对应主机名/IP。

## 构建打包

```bash
make package-openlist
```
