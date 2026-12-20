# MoviePilot-Neo-Plugins

[MoviePilot-Neo-Go](https://github.com/4Nest/moviepilot-neo-go) 原生 Go 插件库（Plugin API v1，`runtime: binary`），包含两个独立插件：

- **`SubscribeCal`（订阅日历，v2.4.0）**
- **`IYUUAutoSeed`（IYUU 自动辅种，v3.2.0）**

## 插件源地址

在 MoviePilot-Neo-Go「插件市场 - 插件源」中添加以下索引 URL：

```text
https://raw.githubusercontent.com/dibin666/MoviePilot-Neo-Plugins/main/neo-go-plugins/registry.json
```

或从 [GitHub Releases](https://github.com/dibin666/MoviePilot-Neo-Plugins/releases) 下载对应插件独立版本的预编译 `linux/amd64` 压缩包离线上传安装（每个插件、每个版本独立发布：`SubscribeCal_v{版本号}` / `IYUUAutoSeed_v{版本号}`）。

## 插件一览

| 插件 ID | 名称 | 当前版本 | 最低宿主版本 | 说明 |
| --- | --- | --- | --- | --- |
| `SubscribeCal` | 订阅日历 | `2.4.0` | `1.0.0` | 对齐官方播出日历 7 天滚动条与 2:3 海报卡片、月历视图、RFC 5545 iCal 导出与 GitHub Gist 云端加速同步 |
| `IYUUAutoSeed` | IYUU自动辅种 | `3.2.0` | `1.0.0` | 基于 IYUU 官方 API 自动辅种，完整适配 Neo-Go `v1.0.9`（Web/API 双通道 `SiteFetch`、qB 4.x/5.x 流式解析与 BEP-52、全 16 类下载模板、合作站签名、Dry-Run 模拟诊断与站点熔断管理） |

## 仓库结构

```text
.
├── LICENSE
├── README.md
└── neo-go-plugins/
    ├── go.mod / go.sum
    ├── Makefile
    ├── README.md
    ├── registry.json                   # schema_version: 1 插件源索引
    └── plugins/
        ├── subscribecal/               # SubscribeCal Go 源码 + ui/panel.html + manifest.yaml
        └── iyuuautoseed/               # IYUUAutoSeed Go 源码 + ui/panel.html + manifest.yaml
```

## 构建与测试

```bash
cd neo-go-plugins
make vet
make test
make pack
```

更多关于 Neo-Go Plugin API v1 权限、配置迁移与安全隔离的说明，请见 [neo-go-plugins/README.md](neo-go-plugins/README.md)。
