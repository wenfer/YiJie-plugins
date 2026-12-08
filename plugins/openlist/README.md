# YiJie OpenList 桥接插件

- **插件 ID**：`openlist-bridge`
- **契约版本**：`1.2`（`L1.ListDir`、`L1.GetPlayURL`）
- **支持平台**：`linux/amd64`、`linux/arm64`

## 使用说明

1. 插件仅连接用户自行搭建的 OpenList 服务（`base_url`），支持用户名密码或令牌认证。
2. 所有出站请求均通过主服务出站代理，受插件 `network_domains` 与主服务局域网主机白名单约束；若 OpenList 部署在自定义域名或局域网 IP，需在 `manifest.json` 权限白名单及主服务系统设置中放行对应地址。

## 构建与打包

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o bin/openlist-plugin ./plugins/openlist
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o bin/openlist-plugin-arm64 ./plugins/openlist

./bin/openlist-plugin --print-manifest > manifest.json
tar -czf yijie-openlist-bridge-0.4.0-linux-amd64.tar.gz manifest.json -C bin openlist-plugin
```
