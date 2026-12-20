# MoviePilot-Neo-Go Plugins (`runtime: binary`, Plugin API v1)

本目录包含 `SubscribeCal` 与 `IYUUAutoSeed` 的 **MoviePilot-Neo-Go Plugin API v1** 原生 Go 插件源码与插件源索引。

## 目录结构

```text
neo-go-plugins/
├── go.mod / go.sum
├── Makefile
├── registry.json                       # schema_version: 1 去中心化插件源索引
├── plugins/
│   ├── subscribecal/                   # SubscribeCal v2.4.0 (Go binary + iframe UI)
│   └── iyuuautoseed/                   # IYUUAutoSeed v3.2.0 (Go binary + iframe UI)
└── dist/                               # 本地构建产物（gitignored，按插件与版本独立发布到 GitHub Releases）
    ├── SubscribeCal-2.4.0-linux-amd64.tar.gz   # Release: SubscribeCal_v2.4.0
    └── IYUUAutoSeed-3.2.0-linux-amd64.tar.gz   # Release: IYUUAutoSeed_v3.2.0
```

## 构建与测试

```bash
cd neo-go-plugins
make vet
make test
make pack
```

可使用宿主内置工具做一致性校验：

```bash
mp-neo plugin validate <解压后的插件目录>
```

## 与旧版配置/数据的兼容性

- 宿主 `GetPluginConfig` 会先读取 `PluginConfig:<storage_namespace>`，缺失时自动回退读取旧版 `plugin.<storage_namespace>` 并热迁移至新键（同时保留旧键）。
- `plugindata` 表按 `storage_namespace` 精确隔离，两个插件均沿用原有命名空间（`SubscribeCal` / `IYUUAutoSeed`）及内部 KV 键名。
- 所有敏感凭据（GitHub Token、可选 TMDB API Key、IYUU Token、下载器密码/API Key、可选站点覆盖密钥）均隔离写入插件私有 KV 并通过 `__KEEP__` 哨兵值脱敏，不回传明文，也不写入 `PluginConfig:<ns>`。

## 宿主 API v1 说明与配置项

1. **信任等级与权限确认**：第三方本地上传或自建源安装属于 `community` 等级，UI 自动运行在无 `allow-same-origin` 的 `<iframe sandbox="allow-scripts allow-forms">` 中，通过 `/api/v1/plugin/bridge.js` 与宿主通信；安装时需管理员逐项勾选确认 `permissions`（包含 `ui:esm` 以及 `IYUUAutoSeed` 的 `site:fetch`）。
2. **`IYUUAutoSeed` 下载器添加**：宿主 `/host/v1/*` 当前无添加种子接口，请在 `IYUUAutoSeed` 面板「下载器与站点」中配置 qBittorrent（Cookie 或 5.x Bearer API Key）/ Transmission / rTorrent 直连端点（支持主辅分离与路径映射）。
3. **`IYUUAutoSeed` 取种与站点适配（v3.2.0）**：
   - 使用相对路径调用宿主 `/host/v1/sites/fetch`（自动继承宿主站点配置中的 `www.`/`pt.` 子域、Cookie 与代理，避免同源校验 403，且凭据永不出宿主），从详情页 HTML 自动提取带 `passkey`/`downhash` 签名的直链并直接下载原始二进制 `.torrent`，配合轮内临时 `passkey` 缓存大幅减少站点请求。
   - 支持 Neo-Go `v1.0.9` `SiteFetch` 的 `Target="api"` 通道（适配 M-Team 等 API 站点）、IYUU `/reseed/sites/signature` 合作站点签名（`hdhome`/`pthome`/`hddolby`）以及全部 16 类 IYUU 下载模板。
   - 如需显式指定 `passkey` / `uid` / `api_key` / `rss_key` / `url_join`（`https=1`/`ipv4=1`/`ipv6=1`）或单站限额与间隔，可在「下载器与站点」的「站点覆盖」中补充。
4. **`SubscribeCal` 单集播出日与外部订阅**：
   - Bangumi 订阅免 Key 即可获取精确播出日；TMDB 剧集请在设置中填写可选 TMDB API Key；事件统一以 RFC 5545 全天事件（`VALUE=DATE`）输出。
   - 外部日历客户端请使用内置 GitHub Gist 同步（OAuth 设备码或 PAT + 国内加速节点）作为长期订阅地址，或在面板内直接导出 `.ics` 文件。
5. **定时与刷新**：API v1 标准事件不含 `subscribe.added/modified/deleted`，请使用 Cron（默认每 12 小时）或手动触发刷新。
