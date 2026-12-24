# 媒体库封面生成（`covergen-artwork`）

根据影视海报与媒体库标题生成多种风格的媒体库封面图，支持 PNG 与 JPEG 输出，内置站酷庆科黄油体，无需在宿主机安装字体。

## 内置风格

| 风格 ID | 名称 | 说明 | 推荐海报数 |
|---|---|---|---|
| `poster-collage` | 影院拼贴 | 主图模糊暗化铺底，右侧多张圆角海报扇形叠放，搭配左侧标题 | 4 |
| `glass-blur` | 流光玻璃 | 主图模糊铺底，上方海报展示搭配底部通栏磨砂标题条 | 3 |
| `film-strip` | 胶片复古 | 上下 35mm 电影胶片齿孔边框，搭配暖色暗角与微颗粒质感 | 3 |
| `duotone-split` | 斜切双色 | 左侧标题色块与右侧双色调海报斜切分割 | 1 |
| `neon-frame` | 霓虹暗夜 | 深色放映室底板搭配极细画框、上方三联海报与底部居中标题 | 3 |
| `minimal-grid` | 极简杂志 | 暖纸白画册底板搭配左侧色条与 2:3 比例多图海报墙 | 6 |

## 配置项

| 配置键 | 标签 | 类型 | 默认值 | 说明 |
|---|---|---|---|---|
| `default_style` | 默认风格 | `select` | `poster-collage` | 未指定风格时使用的封面样式 |
| `output_format` | 图片格式 | `select` | `png` | 支持 `png` / `jpeg` |
| `width` | 默认宽度 | `number` | `1280` | 单位为像素 |
| `height` | 默认高度 | `number` | `720` | 单位为像素 |
| `font_path` | 中文字体路径 | `string` | 空 | 本地 TTF 或 OTF 字体路径，留空使用内置中文字体 |
| `subtitle_font_path` | 英文字体路径 | `string` | 空 | 副标题专用字体，留空与主字体一致 |
| `jpeg_quality` | JPEG 质量 | `number` | `90` | 1 到 100，仅输出 JPEG 时生效 |
| `poster_timeout_sec` | 拉图超时（秒） | `number` | `15` | 下载远程海报图片的最长等待时间 |

## 内置字体协议

插件默认内嵌开源中文字体 **站酷庆科黄油体（ZCOOL QingKe HuangYou）**，遵循 [SIL Open Font License 1.1](style/assets/OFL.txt)。
