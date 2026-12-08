# YiJie Plugins

YiJie 媒体服务端的插件仓库，提供可直接安装到 YiJie 管理端的插件包源码与自动打包发布流程（支持 `linux/amd64` 与 `linux/arm64`）。

## 插件列表

| 插件 | ID | 版本 | 说明 | 源码路径 |
|---|---|---|---|---|
| OpenList 桥接插件 | `openlist-bridge` | `0.4.0` | 连接用户自建的 OpenList 实例，提供远程目录浏览与直链播放 | [plugins/openlist](plugins/openlist) |
| 115 网盘插件 | `pan115-storage` | `0.2.0` | 支持扫码登录、目录浏览、直链播放、云端搜索与离线下载 | [plugins/pan115](plugins/pan115) |

## 安装方式

1. 从本仓库 GitHub Releases 下载与服务端架构匹配的插件压缩包（`yijie-*-linux-amd64.tar.gz` 或 `linux-arm64.tar.gz`）。
2. 登录 YiJie Web 管理端，进入 **插件 → 安装插件**，上传压缩包完成安装。
3. 在插件列表中点击 **配置与详情** 填写配置或扫码登录，确认权限后 **启用** 插件。

## 本地构建与打包

```bash
# 打包全部插件（产出位于 dist/*.tar.gz，需在 Linux 环境执行或先构建本机清单工具）
make package-all

# 仅交叉编译 Linux 二进制
make cross-build
```

## 目录结构

- `plugins/openlist/`：OpenList 桥接插件
- `plugins/pan115/`：115 网盘插件
- `sdk/plugin/`：YiJie 插件 Go SDK（v1.2 契约，含出站代理与 UDS gRPC 服务封装）
