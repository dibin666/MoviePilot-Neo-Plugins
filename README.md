# MoviePilot-Neo-Plugins

[MoviePilot NEO](https://github.com/4Nest/moviepilot-neo) 第三方插件库，包含两个相互独立隔离的插件，添加本仓库地址后可在插件市场中同时发现并安装。

插件库地址（在 MoviePilot「设定 - 插件 - 插件市场」中添加）：

```
https://github.com/dibin666/MoviePilot-Neo-Plugins/
```

## 插件一览

| 插件 ID | 名称 | 说明 | 侧栏入口 | 仪表盘 |
| --- | --- | --- | --- | --- |
| `SubscribeCal` | 订阅日历 | 根据订阅生成追剧日历，支持本地与 GitHub Gist 加速 iCal 订阅、仪表盘时间轴与侧栏月历视图 | 订阅 → 订阅日历 | 支持 |
| `IYUUAutoSeed` | IYUU自动辅种 | 基于 IYUU 官方 API 自动辅种（基于上游 v2.36 适配 NEO），提供实时进度、最近辅种与注入下载器明细、失败诊断、站点熔断与精细缓存管理 | 整理 → IYUU辅种 | 支持 |

---

## 订阅日历 SubscribeCal

根据订阅生成追剧日历，可导入到设备日历，同时提供仪表盘时间轴与侧栏月历视图。

- **本地 iCal 订阅**：在插件配置中复制订阅链接，添加到 iOS / macOS 日历、Outlook、Google Calendar 等；也可直接下载 `.ics` 文件。
- **GitHub Gist 云端同步与国内加速**：在配置弹窗「GitHub Gist 同步」页支持 **GitHub OAuth 一键设备码授权（Device Flow，无需公网回调地址）** 或 **Personal Access Token（需 `gist` 权限）**，自动创建并持续同步私密/公开 Gist；内置多条经实测稳定的中国大陆 GitHub 加速节点下拉切换（含 EdgeOne、香港直连、Fastly、GH-Proxy 等），亦支持自定义加速前缀，一键复制云端订阅链接即可在任意设备订阅，无需暴露 NAS 公网。
- **侧栏月历**：启用后在主界面侧栏「订阅」分组显示「订阅日历」，按月查看每日播出，点击条目跳转媒体详情；窄屏自动切换为列表视图。也可在插件卡片「查看详情」中打开，右上角菜单支持一键复制 Gist 订阅链接与立即同步。
- **仪表盘**：横向时间轴展示近期播出，适配 NEO 网格仪表盘（自适应高度，编辑模式下可拖拽、调整尺寸）。
- **播出时间推算**：开启后根据订阅下载记录推算具体播出时刻，否则以全天事件显示。
- **数据来源**：优先使用 TMDB（支持剧集组），仅有 Bangumi 身份的订阅使用 Bangumi 放送数据；洗版订阅不生成日历。
- **自动更新**：订阅新增、调整、删除、完成时自动更新；另按设定周期（默认每 12 小时）全量刷新。

---

## IYUU自动辅种 IYUUAutoSeed

基于上游 `jxxghp/MoviePilot-Plugins` 的 `IYUUAutoSeed v2.36` 完整核心能力，深度适配 **MoviePilot NEO（v2.16.27+）**，提供增强型 Vue 3 联邦工作台、仪表盘卡片与分组配置界面：

- **NEO 深度适配**：优先接入 NEO `app.helper.site.SitesHelper` 站点补充/覆盖注册表，兼容 qBittorrent（含 5.3+ 自动补发校验）、Transmission 与 rTorrent，短时签名取种链接自动关闭宿主失败缓存；辅种缓存迁移至独立插件数据存储并自动兼容旧版配置。
- **实时任务进度与控制**：任务运行中实时展示当前阶段、源/目标下载器、批次进度与动态计数，支持一键触发、清缓存运行、安全中止与立即检查校验队列。
- **最近辅种与注入明细**：持久化保留最近 500 条（可调 50–2000）成功与失败记录，支持按状态、注入下载器、目标站点和关键字筛选；每条明细可展开查看源/目标/实际注入 Hash（一键复制）、源→注入下载器流向、保存路径、分类标签、校验与做种状态及站点详情页直达。
- **失败详情诊断**：结构化呈现失败阶段、HTTP 状态码、原始原因、脱敏站点探测原文、脱敏请求路径与复验进度（`1/3` / 永久失效），支持单条移出失败缓存以便下轮立即重试。
- **下载器、站点与缓存管理**：实时查看下载器在线状态与待校验队列进度；诊断各站点 IYUU 映射、连通性预检与跨轮熔断状态并支持手动测试连通或一键解除熔断；保留最近 30 轮运行历史报告并支持按桶精准清理缓存。

---

## 目录隔离结构

```text
├── package.v2.json                 # 双插件仓库清单（SubscribeCal / IYUUAutoSeed）
├── icons/
│   ├── calendar_a.png              # SubscribeCal 图标
│   └── IYUU.png                    # IYUUAutoSeed 图标
├── plugins.v2/
│   ├── subscribecal/               # SubscribeCal 后端 + 编译产物 dist/
│   └── iyuuautoseed/               # IYUUAutoSeed 后端 + 编译产物 dist/
├── frontend/
│   ├── subscribecal/               # SubscribeCal 独立 Vue 3 联邦前端工程 (port 5001)
│   └── iyuuautoseed/               # IYUUAutoSeed 独立 Vue 3 联邦前端工程 (port 5002)
└── tests/
    ├── conftest.py
    ├── test_subscribecal.py
    └── test_iyuuautoseed.py
```

## 发布

两个插件在 `package.v2.json` 中均声明 `"release": true`，NEO 会优先从 GitHub Release 安装：
- `SubscribeCal`：Release 标签为 `SubscribeCal_v{版本号}`，资产为 `subscribecal_v{版本号}.zip`
- `IYUUAutoSeed`：Release 标签为 `IYUUAutoSeed_v{版本号}`，资产为 `iyuuautoseed_v{版本号}.zip`

Release 不可用时自动回退为按 `plugins.v2/<插件目录>` 文件列表安装（本仓库已内置编译后的 `dist/` 产物，添加仓库即可直接安装）。

## 开发

```bash
# SubscribeCal 前端预览（http://localhost:5001）与构建
./finalize-dist.sh dev frontend/subscribecal
./finalize-dist.sh build frontend/subscribecal

# IYUUAutoSeed 前端预览（http://localhost:5002）与构建
./finalize-dist.sh dev frontend/iyuuautoseed
./finalize-dist.sh build frontend/iyuuautoseed

# 后端单测（需要 moviepilot-neo 后端源码及其依赖）
MOVIEPILOT_BACKEND=/path/to/moviepilot-neo pytest tests
```
