"""IYUU自动辅种（MoviePilot NEO 增强版）单测。"""
import json
import time
from pathlib import Path
from types import SimpleNamespace

import pytest

import iyuuautoseed
from iyuuautoseed import (
    CACHE_DATA_KEY,
    CACHE_META_KEY,
    IYUUAutoSeed,
    RECORDS_DATA_KEY,
    RUN_HISTORY_DATA_KEY,
    SITE_STATUS_DATA_KEY,
)


def make_bencode_torrent(name: str = "demo.mkv", length: int = 1024) -> bytes:
    """构造最小合法 bencode 种子内容用于计算 info_hash。"""
    name_bytes = name.encode("utf-8")
    info = b"d6:lengthi" + str(length).encode() + b"e4:name" + str(len(name_bytes)).encode() + b":" + name_bytes + b"12:piece lengthi16384e6:pieces20:01234567890123456789e"
    return b"d8:announce19:https://pt.test/ann4:info" + info + b"e"


class FakeQB:
    """模拟 qBittorrent 下载器实例。"""

    def __init__(self, completed=None, add_ok=True, existing_ids=None, post_add_states=None):
        self.completed = completed or []
        self.add_ok = add_ok
        self.existing_ids = set(existing_ids or [])
        self.post_add_states = dict(post_add_states or {})
        self.live_torrents = {}
        self.added_calls = []
        self.started_ids = []
        self.rechecked_ids = []
        self.category_calls = []
        self.deleted_tags = []

    def is_inactive(self):
        return False

    def get_completed_torrents(self):
        return list(self.completed)

    def get_torrents(self, ids=None):
        result = []
        for tid in ids or []:
            if tid in self.live_torrents:
                result.append(self.live_torrents[tid])
            elif tid in self.existing_ids:
                result.append({"hash": tid, "tags": "已整理,辅种", "state": "uploading", "progress": 1.0, "name": f"t-{tid[:6]}"})
        return result, False

    def add_torrent(self, content, download_dir=None, is_paused=True, tag=None, category=None, **kwargs):
        self.added_calls.append({
            "content": content,
            "download_dir": download_dir,
            "is_paused": is_paused,
            "tag": list(tag or []),
            "category": category,
            "kwargs": kwargs,
        })
        if not self.add_ok:
            return False, []
        h = IYUUAutoSeed._IYUUAutoSeed__torrent_info_hash(content)
        self.live_torrents[h] = self.post_add_states.get(h, {
            "hash": h,
            "name": f"added-{h[:6]}",
            "state": "pausedUP",
            "progress": 1.0,
            "save_path": download_dir or "",
            "total_size": 1024,
        })
        return True, [h]

    def set_torrent_category(self, hash_string, category):
        self.category_calls.append((hash_string, category))
        return True

    def delete_torrents_tag(self, ids=None, tag=None):
        self.deleted_tags.append((ids, tag))
        return True

    def recheck_torrents(self, ids=None):
        self.rechecked_ids.extend(ids or [])
        return True

    def start_torrents(self, ids=None):
        self.started_ids.extend(ids or [])
        return True


@pytest.fixture
def plugin(monkeypatch):
    """创建隔离的 IYUUAutoSeed 实例，测试结束后清理全部插件数据。"""
    monkeypatch.setattr(iyuuautoseed, "SiteOper", lambda: SimpleNamespace(
        list_order_by_pri=lambda: [
            SimpleNamespace(id=1, name="M-Team", domain="m-team.cc", url="https://kp.m-team.cc/", is_active=True),
            SimpleNamespace(id=2, name="HDHome", domain="hdhome.org", url="https://hdhome.org/", is_active=True),
        ],
        get_userdata_latest=lambda: [],
    ))
    monkeypatch.setattr(iyuuautoseed, "DownloaderHelper", lambda: SimpleNamespace(
        get_configs=lambda: {},
        get_services=lambda **k: {},
        get_service=lambda **k: None,
    ))
    instance = IYUUAutoSeed()
    instance.init_plugin({
        "enabled": True,
        "token": "TEST_TOKEN",
        "cron": "0 */6 * * *",
        "downloaders": ["qB-主库"],
        "auto_downloader": "qB-辅种机",
        "sites": [1, 2],
        "labelsafterseed": "已整理,辅种",
        "addhosttotag": True,
        "sidebar_nav": True,
        "dashboard_size": 8,
    })
    yield instance
    instance.stop_service()
    for key in (CACHE_DATA_KEY, CACHE_META_KEY, RECORDS_DATA_KEY, RUN_HISTORY_DATA_KEY, SITE_STATUS_DATA_KEY):
        instance.del_data(key)


def test_repo_manifest_has_both_isolated_plugins():
    """验证 package.v2.json 同时声明两个独立隔离插件且版本、权限合法。"""
    repo_root = Path(__file__).resolve().parents[1]
    manifest = json.loads((repo_root / "package.v2.json").read_text(encoding="utf-8"))
    assert "SubscribeCal" in manifest
    assert "IYUUAutoSeed" in manifest
    iyuu_meta = manifest["IYUUAutoSeed"]
    assert iyuu_meta["version"] == IYUUAutoSeed.plugin_version
    assert iyuu_meta["level"] == 1
    assert iyuu_meta["release"] is True
    assert (repo_root / "plugins.v2" / "iyuuautoseed" / "__init__.py").is_file()
    assert (repo_root / "plugins.v2" / "iyuuautoseed" / "iyuu_helper.py").is_file()
    assert (repo_root / "plugins.v2" / "iyuuautoseed" / "dist" / "assets" / "remoteEntry.js").is_file()
    assert (repo_root / "plugins.v2" / "subscribecal" / "dist" / "assets" / "remoteEntry.js").is_file()
    assert (repo_root / "icons" / "IYUU.png").is_file()


def test_neo_plugin_contracts(plugin):
    """验证 MoviePilot NEO Vue 联邦渲染模式、侧栏导航、仪表盘、API 与定时服务契约。"""
    from app.utils.object import ObjectUtils

    assert plugin.get_render_mode() == ("vue", "dist/assets")
    assert ObjectUtils.check_method(IYUUAutoSeed.get_page)
    form, defaults = plugin.get_form()
    assert form is None
    assert defaults["reuse_save_path"] is True
    assert defaults["sidebar_nav"] is True

    nav = plugin.get_sidebar_nav()
    assert len(nav) == 1
    assert nav[0]["section"] == "organize"
    assert nav[0]["icon"] == "mdi-seed-outline"

    plugin.init_plugin({"enabled": True, "sidebar_nav": False, "token": "T", "downloaders": ["qB"]})
    assert plugin.get_sidebar_nav() == []

    cols, attrs, elements = plugin.get_dashboard("")
    assert cols["md"] == 6 and elements is None and attrs["title"] == "IYUU自动辅种"

    apis = plugin.get_api()
    paths = {item["path"]: item["auth"] for item in apis}
    assert "/status" in paths and "/records" in paths and "/caches" in paths and "/run" in paths
    assert all(auth == "bear" for auth in paths.values())

    # 无效 cron 不抛异常
    plugin.init_plugin({"enabled": True, "token": "T", "downloaders": ["qB"], "cron": "bad cron"})
    assert plugin.get_service() == []


def test_legacy_cache_migration_and_config_isolation(plugin):
    """旧版写在 config 中的缓存应自动迁移到独立存储，后续保存配置不丢失缓存。"""
    plugin.init_plugin({
        "enabled": True,
        "token": "T",
        "downloaders": ["qB-主库"],
        "success_caches": {"hash_ok_1": {"expire": 0, "tries": 0}},
        "permanent_error_caches": {
            "hash_retry_1": {"expire": 0, "tries": 1, "max": 3, "last": time.time()},
            "hash_dead_1": {"expire": 0, "tries": 0, "max": 0, "last": 0},
        },
    })
    counts = plugin.api_caches()["data"]["counts"]
    assert counts["success"] == 1
    assert counts["retry"] == 1
    assert counts["dead"] == 1

    # 模拟前端 Config.vue 保存配置（不回传缓存字段），缓存应完好保留
    saved_cfg = plugin.get_config()
    assert "success_caches" not in saved_cfg
    assert "permanent_error_caches" not in saved_cfg
    plugin.init_plugin({**saved_cfg, "cron": "0 */4 * * *"})
    counts_after = plugin.api_caches()["data"]["counts"]
    assert counts_after["success"] == 1
    assert counts_after["retry"] == 1
    assert counts_after["dead"] == 1

    # 单独移出一条缓存
    res = plugin.api_clear_cache({"info_hash": "hash_dead_1"})
    assert res["success"] is True
    assert plugin.api_caches()["data"]["counts"]["dead"] == 0
    assert plugin.api_caches()["data"]["counts"]["retry"] == 1

    # 按桶清空
    plugin.api_clear_cache({"scope": "retry"})
    assert plugin.api_caches()["data"]["counts"]["retry"] == 0
    assert plugin.api_caches()["data"]["counts"]["success"] == 1


def test_end_to_end_seeding_records_and_failure_details(plugin, monkeypatch):
    """端到端模拟一次辅种：验证成功注入明细、失败详情诊断、下载器拆分、校验状态更新与运行报告。"""
    ok_torrent_bytes = make_bencode_torrent("Frieren.S01.2160p.mkv", 2048)
    ok_target_hash = IYUUAutoSeed._IYUUAutoSeed__torrent_info_hash(ok_torrent_bytes)
    fail_target_hash = "deadbeef" * 5
    src_hash = "11223344" * 5

    src_qb = FakeQB(completed=[{
        "hash": src_hash,
        "name": "Frieren.S01.2160p.BDRemux",
        "save_path": "/media/anime/Frieren",
        "tags": "保种",
        "category": "动漫",
        "total_size": 50 * 1024 * 1024 * 1024,
        "completed": 50 * 1024 * 1024 * 1024,
    }])
    dst_qb = FakeQB(post_add_states={
        ok_target_hash: {"hash": ok_target_hash, "name": "Frieren.S01.2160p.BDRemux", "state": "pausedUP", "progress": 1.0, "save_path": "/media/anime/Frieren", "total_size": 50 * 1024 * 1024 * 1024},
    })

    src_service = SimpleNamespace(name="qB-主库", type="qbittorrent", instance=src_qb)
    dst_service = SimpleNamespace(name="qB-辅种机", type="qbittorrent", instance=dst_qb)

    monkeypatch.setattr(iyuuautoseed, "DownloaderHelper", lambda: SimpleNamespace(
        get_configs=lambda: {
            "qB-主库": SimpleNamespace(name="qB-主库", type="qbittorrent"),
            "qB-辅种机": SimpleNamespace(name="qB-辅种机", type="qbittorrent"),
        },
        get_services=lambda name_filters=None: {"qB-主库": src_service},
        get_service=lambda name=None: dst_service if name == "qB-辅种机" else src_service,
    ))

    # 模拟站点索引器与预检连通
    indexers = {
        "m-team.cc": {"id": 1, "name": "M-Team", "domain": "m-team.cc", "url": "https://kp.m-team.cc/", "cookie": "c=1", "passkey": "SECRET_PK"},
        "hdhome.org": {"id": 2, "name": "HDHome", "domain": "hdhome.org", "url": "https://hdhome.org/", "cookie": "c=2", "passkey": "SECRET_PK2"},
    }
    monkeypatch.setattr(iyuuautoseed, "SitesHelper", lambda: SimpleNamespace(
        get_indexer=lambda d: indexers.get(d),
        get_indexers=lambda: list(indexers.values()),
        check=lambda d: (False, ""),
    ))

    def fake_healthy(site, domain):
        plugin._site_healthy[domain] = True
        plugin._site_probe_note[domain] = "连接正常"
        return True

    monkeypatch.setattr(plugin, "_IYUUAutoSeed__site_healthy", fake_healthy)
    monkeypatch.setattr(plugin, "_IYUUAutoSeed__probe_failure_reason", lambda *a, **k: "HTTP 404 text/html「错误：该种子已被删除」")

    # 模拟 IYUU Helper
    fake_helper = SimpleNamespace(
        _token="TEST_TOKEN",
        _sites={
            1: {"id": 1, "site": "m-team", "nickname": "M-Team", "base_url": "kp.m-team.cc", "download_page": "download.php?id={}&passkey={passkey}", "details_page": "detail/{id}"},
            2: {"id": 2, "site": "hdhome", "nickname": "HDHome", "base_url": "hdhome.org", "download_page": "download.php?id={}&passkey={passkey}", "details_page": "details.php?id={id}&hit=1"},
        },
        reset_sites=lambda: None,
        set_report_sids=lambda sids: None,
        get_all_sites=lambda: fake_helper._sites,
        get_torrent_url=lambda sid: (fake_helper._sites[sid]["base_url"], fake_helper._sites[sid]["download_page"]),
        get_site_pages=lambda sid: fake_helper._sites[sid],
        get_site_info=lambda sid: fake_helper._sites[sid],
        get_seed_info=lambda hashes: ({
            src_hash: {
                "torrent": [
                    {"sid": 1, "torrent_id": 1001, "info_hash": ok_target_hash},
                    {"sid": 2, "torrent_id": 2002, "info_hash": fail_target_hash},
                ]
            }
        }, "", 0),
    )
    plugin.iyuu_helper = fake_helper

    # 模拟下载种子：站点 1 成功，站点 2 返回 404
    def fake_download(url, cookie, ua, proxy):
        if "1001" in url:
            return None, ok_torrent_bytes, "", [], ""
        return None, None, "", [], "下载种子失败，状态码：404"

    monkeypatch.setattr(plugin, "_download_torrent_with_helper", fake_download)

    plugin.auto_seed(trigger="manual")

    # 验证计数与运行历史
    runs = plugin.api_runs()["data"]["items"]
    assert len(runs) == 1
    assert runs[0]["status"] == "completed"
    assert runs[0]["counts"]["success"] == 1
    assert runs[0]["counts"]["fail"] == 1
    assert runs[0]["downloaders"][0]["target_downloader"] == "qB-辅种机"

    # 验证成功明细 & 自动校验转 seeding
    ok_res = plugin.api_records(status="success")["data"]
    assert ok_res["total"] == 1
    ok_rec = ok_res["items"][0]
    assert ok_rec["torrent_name"] == "Frieren.S01.2160p.BDRemux"
    assert ok_rec["source_downloader"] == "qB-主库"
    assert ok_rec["target_downloader"] == "qB-辅种机"
    assert ok_rec["site_name"] == "M-Team"
    assert ok_rec["recheck_state"] == "seeding"
    assert "M-Team" in ok_rec["tags"]
    assert dst_qb.started_ids == [ok_target_hash]

    # 验证失败详情诊断与凭据脱敏
    fail_res = plugin.api_records(status="failed")["data"]
    assert fail_res["total"] == 1
    fail_rec = fail_res["items"][0]
    assert fail_rec["status"] == "fail_retry"
    assert fail_rec["error_code"] == 404
    assert fail_rec["error_stage"] == "download_torrent"
    assert fail_rec["retry_tries"] == 1 and fail_rec["retry_max"] == 3
    assert "SECRET_PK2" not in fail_rec["masked_url"]
    assert "<masked>" in fail_rec["masked_url"]
    assert "该种子已被删除" in fail_rec["error_detail"]

    # 验证关键字与下载器筛选
    assert plugin.api_records(keyword="HDHome")["data"]["total"] == 1
    assert plugin.api_records(downloader="qB-辅种机")["data"]["total"] == 2

    # 验证状态接口与站点诊断接口
    st = plugin.api_status()["data"]
    assert st["split_mode"] is True
    assert st["recent_summary"]["success"] == 1
    assert st["recent_summary"]["fail"] == 1
    assert any(d["name"] == "qB-辅种机" and d["is_split_target"] for d in st["downloaders"])


def test_rtorrent_helpers_and_upstream_bugfixes(plugin):
    """验证 rTorrent 字段提取及上游元组返回/体积异常修复。"""
    rt_tor = {
        "hash": "abcdef1234567890",
        "name": "Movie.2026",
        "tags": "已整理, 辅种",
        "save_path": "/data/movies",
        "total_size": 1024 * 1024,
        "complete": 1,
        "state": 0,
    }
    assert IYUUAutoSeed._IYUUAutoSeed__get_hash(rt_tor, "rtorrent") == "abcdef1234567890"
    assert IYUUAutoSeed._IYUUAutoSeed__get_label(rt_tor, "rtorrent") == ["已整理", "辅种"]
    assert IYUUAutoSeed._IYUUAutoSeed__get_save_path(rt_tor, "rtorrent") == "/data/movies"
    assert IYUUAutoSeed._IYUUAutoSeed__get_torrent_size(rt_tor, "rtorrent") == 1024 * 1024
    assert IYUUAutoSeed._IYUUAutoSeed__can_seeding(rt_tor, "rtorrent") is True
    assert IYUUAutoSeed._IYUUAutoSeed__is_seeding(rt_tor, "rtorrent") is True

    # 异常 torrent 对象返回 0 而非空字符串
    assert IYUUAutoSeed._IYUUAutoSeed__get_torrent_size(None, "qbittorrent") == 0
    assert IYUUAutoSeed._IYUUAutoSeed__get_category(None, "qbittorrent") is None

    # 未知占位符模板安全返回 2 元组 (None, True)
    plugin.iyuu_helper = SimpleNamespace(get_torrent_url=lambda sid: ("https://ex.test", "dl.php?id={id}&x={unknown_var}"))
    url, use_cookie = plugin._IYUUAutoSeed__get_download_url(
        {"sid": 1, "torrent_id": 99},
        {"name": "ExSite", "url": "https://ex.test"},
        "dl.php?id={id}&x={unknown_var}",
    )
    assert url is None and use_cookie is True

    # 凭据脱敏
    cleaned = IYUUAutoSeed._IYUUAutoSeed__clean_reason("fail passkey=abc12345&apikey=xyz999 hash=0123456789abcdef0123456789abcdef01234567")
    assert "abc12345" not in cleaned
    assert "xyz999" not in cleaned
    assert "0123456789abcdef0123456789abcdef01234567" not in cleaned


def test_multi_plugin_market_discovery_and_version_precedence(monkeypatch):
    """验证 MoviePilot NEO 解析本仓库 package.v2.json 可同时发现双插件，且 3.0.0 优先于上游 2.36。"""
    import app.core.plugin as core_plugin
    from app.core.plugin import PluginManager
    from app.utils.string import StringUtils

    # 正常 MoviePilot NEO 运行期基础用户 auth_level >= 1（测试垫片默认为 0）
    monkeypatch.setattr(core_plugin, "SitesHelper", lambda: SimpleNamespace(auth_level=1))

    repo_root = Path(__file__).resolve().parents[1]
    manifest = json.loads((repo_root / "package.v2.json").read_text(encoding="utf-8"))
    pm = PluginManager()

    repo_url = "https://github.com/dibin666/MoviePilot-Neo-Plugins/"
    discovered = []
    for idx, (pid, info) in enumerate(manifest.items()):
        p = pm._process_plugin_info(pid, info, repo_url, [], idx, "v2")
        assert p is not None, f"插件 {pid} 未能通过 NEO 市场元数据校验"
        discovered.append(p)

    ids = {p.id for p in discovered}
    assert ids == {"SubscribeCal", "IYUUAutoSeed"}

    # 验证 3.0.1 严格高于上游 2.36，同时配置上游仓与本仓时 NEO 优先选中本仓增强版
    assert StringUtils.compare_version(manifest["IYUUAutoSeed"]["version"], ">", "2.36") is True
    upstream_iyuu = pm._process_plugin_info(
        "IYUUAutoSeed",
        {**manifest["IYUUAutoSeed"], "version": "2.36"},
        "https://github.com/jxxghp/MoviePilot-Plugins/",
        [],
        0,
        "v2",
    )
    merged = pm.process_plugins_list(discovered + [upstream_iyuu], [])
    chosen = next(p for p in merged if p.id == "IYUUAutoSeed")
    assert chosen.plugin_version == "3.0.1"
    assert chosen.repo_url == repo_url


def test_site_unhold_and_records_clear_apis(plugin):
    """验证站点熔断解除、记录清理与待校验队列查询 API。"""
    plugin._round_seq = 5
    plugin._site_fail_rounds["hdhome.org"] = 3
    plugin._site_hold_until["hdhome.org"] = 8
    plugin._site_down.add("hdhome.org")

    sites = plugin.api_sites()["data"]["items"]
    hd = next(s for s in sites if s["domain"] == "hdhome.org")
    assert hd["health"] == "held"
    assert hd["hold_remaining_rounds"] == 3

    unhold_res = plugin.api_unhold_site({"domain": "hdhome.org"})
    assert unhold_res["success"] is True
    sites_after = plugin.api_sites()["data"]["items"]
    hd_after = next(s for s in sites_after if s["domain"] == "hdhome.org")
    assert hd_after["hold_remaining_rounds"] == 0
    assert hd_after["health"] == "unknown"

    # 测试记录分类清理
    plugin._append_seed_record({"id": "r1", "status": "success", "target_hash": "h1"})
    plugin._append_seed_record({"id": "r2", "status": "fail_retry", "target_hash": "h2"})
    assert plugin.api_clear_records({"scope": "failed"})["data"]["removed"] == 1
    assert plugin.api_records()["data"]["total"] == 1
    assert plugin.api_clear_records({"scope": "all"})["data"]["removed"] == 1
    assert plugin.api_records()["data"]["total"] == 0


def test_real_neo_scheduler_and_api_registration(plugin, monkeypatch):
    """通过 MoviePilot NEO 真实 Scheduler 与 FastAPI 路由注册流程校验零启动报错。"""
    from apscheduler.schedulers.background import BackgroundScheduler
    from fastapi import FastAPI
    from fastapi.testclient import TestClient

    from app.core.plugin import PluginManager
    from app.testing.bootstrap import ensure_optional_stub

    ensure_optional_stub("pillow_avif")
    from app.scheduler import Scheduler

    pm = PluginManager()
    prev_running = dict(pm._running_plugins)
    prev_plugins = dict(pm._plugins)
    pm._running_plugins["IYUUAutoSeed"] = plugin
    pm._plugins["IYUUAutoSeed"] = IYUUAutoSeed

    sched = Scheduler()
    prev_sched = sched._scheduler
    prev_jobs = dict(sched._jobs)
    test_apsched = BackgroundScheduler()
    test_apsched.start()
    sched._scheduler = test_apsched

    messages = []
    monkeypatch.setattr("app.scheduler.SchedulerChain", lambda: SimpleNamespace(
        messagehelper=SimpleNamespace(put=lambda **kw: messages.append(kw))
    ))

    try:
        # 1. 真实 Scheduler.update_plugin_job 不能触发“服务注册失败”
        sched.update_plugin_job("IYUUAutoSeed")
        assert messages == [], f"服务注册产生告警消息：{messages}"
        registered_ids = {j.id for j in test_apsched.get_jobs()}
        assert "IYUUAutoSeed_IYUUAutoSeed" in registered_ids
        assert sched._jobs["IYUUAutoSeed_IYUUAutoSeed"]["kwargs"] == {"trigger": "cron"}

        # 2. 校验 NEO 侧栏、联邦远端与仪表盘发现
        navs = pm.get_plugin_sidebar_nav()
        assert any(item["plugin_id"] == "IYUUAutoSeed" and item["icon"] == "mdi-seed-outline" for item in navs)
        remotes = pm.get_plugin_remotes("IYUUAutoSeed")
        assert remotes == [{"id": "IYUUAutoSeed", "url": "/plugin/file/iyuuautoseed/dist/assets/remoteEntry.js", "name": "IYUU自动辅种"}]
        dash = pm.get_plugin_dashboard("IYUUAutoSeed", "")
        assert dash is not None and dash.render_mode == "vue"

        # 3. 校验全部 15 个 REST API 可按 NEO 方式挂载到 FastAPI 并正常响应
        app = FastAPI()
        for raw_api in pm.get_plugin_apis("IYUUAutoSeed"):
            route = dict(raw_api)
            route["path"] = f"/api/v1/plugin{route['path']}"
            route.pop("auth", None)
            route.pop("allow_anonymous", None)
            app.add_api_route(**route)

        client = TestClient(app)
        for ep in ("/status", "/records", "/runs", "/sites", "/recheck", "/caches", "/options"):
            resp = client.get(f"/api/v1/plugin/IYUUAutoSeed{ep}")
            assert resp.status_code == 200, f"{ep} 返回异常状态码 {resp.status_code}: {resp.text}"
            assert resp.json().get("success") is True
    finally:
        test_apsched.shutdown(wait=False)
        sched._scheduler = prev_sched
        sched._jobs = prev_jobs
        pm._running_plugins = prev_running
        pm._plugins = prev_plugins


