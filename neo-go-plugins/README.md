# MoviePilot-Neo-Go Plugins (`runtime: binary`, Plugin API v1)

本目录包含 `SubscribeCal` 与 `IYUUAutoSeed` 的 **MoviePilot-Neo-Go Plugin API v1** 原生 Go 移植版，与仓库根目录中的旧版 Python/Vue 插件（`plugins.v2/`、`frontend/`、`package.v2.json`、`tests/`）完全隔离共存。

## 目录结构

```text
neo-go-plugins/
├── go.mod / go.sum
├── Makefile
├── registry.json                       # schema_version: 1 去中心化插件源索引
├── plugins/
│   ├── subscribecal/                   # SubscribeCal v2.3.0 (Go binary + iframe UI)
│   └── iyuuautoseed/                   # IYUUAutoSeed v3.1.0 (Go binary + iframe UI)
└── dist/
    ├── SubscribeCal-2.3.0-linux-amd64.tar.gz
    └── IYUUAutoSeed-3.1.0-linux-amd64.tar.gz
```

## 构建与测试

```bash
cd neo-go-plugins
make vet
make test
make pack
```

## 与旧版配置/数据的兼容性

- 宿主 `internal/api/adapters.go` 的 `GetPluginConfig` 会先读取 `PluginConfig:<storage_namespace>`，缺失时自动回退读取旧版 `plugin.<storage_namespace>` 并热迁移至新键（同时保留旧键）。
- `plugindata` 表按 `storage_namespace` 精确隔离，两个插件均沿用原有命名空间（`SubscribeCal` / `IYUUAutoSeed`）及内部 KV 键名。
- 所有敏感凭据（GitHub Token、可选 TMDB API Key、IYUU Token、下载器密码/API Key、可选站点覆盖密钥）均隔离写入插件私有 KV 并通过 `__KEEP__` 哨兵值脱敏，不回传明文，也不写入 `PluginConfig:<ns>`。

## 宿主 API v1 已知限制与人工配置项

1. **信任等级与权限确认**：第三方本地上传或自建源安装属于 `community` 等级，UI 自动运行在无 `allow-same-origin` 的 `<iframe sandbox="allow-scripts allow-forms">` 中，通过 `/api/v1/plugin/bridge.js` 与宿主通信；安装时需管理员逐项勾选确认 `permissions`（包含高危标记的 `ui:esm`，以及 `IYUUAutoSeed` 的 `site:fetch`）。
2. **`IYUUAutoSeed` 下载器添加**：宿主 `/host/v1/*` 当前仅提供 `/host/v1/downloaders`（快照）与 `/host/v1/downloaders/delete`，无添加种子接口。请在 `IYUUAutoSeed` 面板「下载器与站点」中配置 qBittorrent（Cookie 或 5.x Bearer API Key）/ Transmission / rTorrent 直连端点。
3. **`IYUUAutoSeed` 二进制取种**：宿主 `/host/v1/sites/fetch` 当前以 Go `string`（JSON UTF-8）返回响应体，遇到非 UTF-8 的二进制 `.torrent` 会产生 `U+FFFD` 损坏。插件会严格校验 bencode 与替换字节并输出明确提示；建议在「下载器与站点」为站点补充 `passkey` / `api_key` / `rss_key` 覆盖项走直下签名链接（插件绝不读取宿主站点 Cookie）。
4. **`SubscribeCal` 单集播出日与 `calc_time`**：宿主 `/host/v1/metadata/tmdb/{type}/{id}` 当前仅返回季号与集号统计（无单集 `air_date`），且无 `/host/v1/downloadhistory` 接口。Bangumi 订阅免 Key 可直接获取精确播出日；TMDB 剧集请在设置中填写可选 TMDB API Key；事件统一以 RFC 5545 全天事件（`VALUE=DATE`）输出。
5. **`SubscribeCal` 外部 iCal 订阅**：宿主透明代理 `/api/v1/plugin/proxy/<id>/*` 仅支持登录会话 Bearer/Cookie 或 60–300s 短时 `?sig=`，外部日历客户端无法长期直连代理地址。请使用内置 GitHub Gist 同步（OAuth 设备码或 PAT + 国内加速节点）作为长期订阅地址，并在面板内通过 `.ics` 下载按钮导出文件。
6. **订阅事件钩子**：API v1 标准事件不含 `subscribe.added/modified/deleted`，请使用 Cron（默认每 12 小时）或手动刷新同步。
