import bz2
import gzip
import hashlib
import inspect
import os
import re
import threading
import time
import uuid
from datetime import datetime, timedelta
from threading import Event
from typing import Any, Dict, List, Optional, Tuple, Union
from urllib.parse import urljoin, urlparse

import pytz
from apscheduler.schedulers.background import BackgroundScheduler
from apscheduler.triggers.cron import CronTrigger
from fastapi import Body
from lxml import etree
from ruamel.yaml import CommentedMap

from app.core.config import settings
from app.core.event import eventmanager
from app.db.site_oper import SiteOper
from app.helper.downloader import DownloaderHelper
from app.helper.torrent import TorrentHelper
from app.log import logger
from app.plugins import _PluginBase
from app.schemas import NotificationType, ServiceInfo
from app.schemas.types import EventType
from app.utils.http import RequestUtils
from app.utils.string import StringUtils

try:
    # MoviePilot NEO 使用 app.helper.site.SitesHelper 合并内置资源与 NEO 站点补充/覆盖注册表
    from app.helper.site import SitesHelper
except ImportError:
    from app.helper.sites import SitesHelper

try:
    from .iyuu_helper import IyuuHelper
except ImportError:
    from app.plugins.iyuuautoseed.iyuu_helper import IyuuHelper

try:
    from app.domain.site import resolve_site_user_agent as _resolve_site_user_agent
except ImportError:  # 旧宿主或未拆出 domain 层时使用同口径解析
    def _resolve_site_user_agent(site_ua, configured_ua, default_ua):
        ua = site_ua.strip() if isinstance(site_ua, str) else ""
        return ua or (configured_ua or "").strip() or default_ua


# 插件独立持久化键（与 plugin.IYUUAutoSeed 配置表隔离，防止配置弹窗传输大缓存或保存时误清空）
CACHE_DATA_KEY = "__seed_caches__"
CACHE_META_KEY = "__cache_meta__"
RECORDS_DATA_KEY = "__seed_records__"
RUN_HISTORY_DATA_KEY = "__run_history__"
SITE_STATUS_DATA_KEY = "__site_status__"

DEFAULT_MAX_RECORDS = 500
MAX_RUN_HISTORY = 30
MAX_CACHE_META = 2000


def _get_tz() -> datetime.tzinfo:
    """获取系统配置的本地时区，无效时回退 Asia/Shanghai。"""
    try:
        return pytz.timezone(settings.TZ)
    except Exception:
        return pytz.timezone("Asia/Shanghai")


def _now_str() -> str:
    """返回本地时区下的标准时间字符串。"""
    return datetime.now(_get_tz()).strftime("%Y-%m-%d %H:%M:%S")


def _ts_to_str(ts: Optional[float]) -> str:
    """将 Unix 时间戳转换为本地时区时间字符串。"""
    if not ts:
        return ""
    try:
        return datetime.fromtimestamp(float(ts), tz=_get_tz()).strftime("%Y-%m-%d %H:%M:%S")
    except (TypeError, ValueError, OSError):
        return ""


class IYUUAutoSeed(_PluginBase):
    """基于 IYUU 官方 API 实现自动辅种（MoviePilot NEO 增强适配版）。"""

    # 插件名称
    plugin_name = "IYUU自动辅种"
    # 插件描述
    plugin_desc = "基于 IYUU 官方 API 实现自动辅种，支持侧栏工作台、仪表盘卡片、实时进度、注入状态与失败诊断。"
    # 插件图标
    plugin_icon = "https://raw.githubusercontent.com/dibin666/MoviePilot-Neo-Plugins/main/icons/IYUU.png"
    # 插件版本
    plugin_version = "3.0.1"
    # 插件作者
    plugin_author = "dibin666,jxxghp,CKun"
    # 作者主页
    author_url = "https://github.com/dibin666/MoviePilot-Neo-Plugins"
    # 插件配置项ID前缀
    plugin_config_prefix = "iyuuautoseed_"
    # 加载顺序
    plugin_order = 17
    # 可使用的用户级别（1 表示所有用户可见，确保添加仓库后立即可见并可安装）
    auth_level = 1

    # 私有属性
    _scheduler: Optional[BackgroundScheduler] = None
    iyuu_helper: Optional[IyuuHelper] = None
    # 开关与基础配置
    _enabled: bool = False
    _cron: str = ""
    _skipverify: bool = False
    _onlyonce: bool = False
    _token: str = ""
    _downloaders: List[str] = []
    # 主辅分离目标下载器
    _auto_downloader: str = ""
    # 自动分类
    _auto_category: bool = False
    _reuse_save_path: bool = True
    _sites: List[Any] = []
    # NEO UI 扩展配置
    _sidebar_nav: bool = True
    _dashboard_size: int = 6
    _max_records: int = DEFAULT_MAX_RECORDS

    # 站点用户ID缓存，按域名索引，取种需要
    _site_user_ids: Dict[str, Any] = {}
    # 已扫描种子的名称与体积，按 info_hash 索引
    _hash_names: Dict[str, str] = {}
    _hash_sizes: Dict[str, int] = {}
    # 站点 RSS 的 rsskey 缓存，按域名索引
    _rss_keys: Dict[str, str] = {}
    # 各站点可用的 API 端点，按域名索引；本次任务内失败的记为空，避免逐个种子重复试探
    _api_bases: Dict[str, Optional[str]] = {}
    # 取种链接获取失败的具体原因，供上层打印可操作的排查指引
    _enclosure_error: str = ""
    # 结构化凭据标记保留给取链接阶段使用，不再参与失败判定
    _enclosure_credential: Optional[bool] = None
    # 站点 API 侧表示凭据或权限不足的状态码，只用于取链接阶段的提示
    _credential_status_codes = (401, 403)
    # 仅失败时读取响应前缀作为原因，供日志与通知展示，不参与判定
    _probe_reason = True
    _probe_timeout = 15
    _probe_bytes = 4096
    _probe_max_chars = 120
    # 展示用的错误关键词，只决定截取正文哪一段
    _reason_hint_pattern = re.compile(
        r"错误|没有|不存在|未找到|无权限|没有权限|权限不足|无法|禁止|已被删除|"
        r"invalid|denied|forbidden|not\s*found|does not exist|no permission|banned", re.I)
    # Cloudflare 托管挑战页跨站同一模板，正文全是 JS，需单独识别；不含页面内嵌的
    # Turnstile 组件，那种是正常登录页
    _cf_challenge_pattern = re.compile(
        r"Just a moment\.\.\.|_cf_chl_opt|cf-browser-verification|cf_chl_", re.I)
    _cf_challenge_reason = "Cloudflare 人机校验拦截"
    # 单站每轮请求上限：只限速，不判死，下一轮重新计数
    _site_round_counts: Dict[str, int] = {}
    _site_round_limit = 100
    # 站点流控按时间窗口计算：冷却中的站点本轮跳过，不原地等待，避免拖住整轮
    _site_cooldown: Dict[str, float] = {}
    _rate_limit_window = 30
    # 本轮站点层面已确认不可用：只跳过本轮剩余候选，不落到种子上
    _site_down: set = set()
    # 本轮停该站的原因类别：只有凭据、整站故障与人机校验参与跨轮熔断
    _site_down_reason: Dict[str, str] = {}
    # 站点级失败连续计数：个别种子失败不连坐整站，连续多次才本轮停手
    _site_fail_streak: Dict[str, int] = {}
    _site_fail_streak_limit = 10
    # 跨轮站点熔断：连续多轮整站失败后跳过后续若干轮，成功一次即清零
    _site_fail_rounds: Dict[str, int] = {}
    _site_hold_until: Dict[str, int] = {}
    _site_alerted: set = set()
    _site_hold_after_rounds = 3
    _site_hold_skip_max = 8
    # 任务轮序号：熔断按轮计数，任务间隔大于冷却时长时也不会空转
    _round_seq = 0

    # 本轮已正常取种成功的站点：其单个失败不累计停站，但也不据此判种子失效
    _site_ok: set = set()
    # 本轮因凭据或配置错误停手的站点，用于通知里提示检查站点配置
    _credential_sites: set = set()
    # 本轮失败原因与站点分布，用于通知汇总
    _failure_reasons: Dict[str, str] = {}
    _site_fail_counts: Dict[str, int] = {}
    _notify: bool = False
    _nolabels: Optional[str] = None
    _nopaths: Optional[str] = None
    _labelsafterseed: str = "已整理,辅种"
    _categoryafterseed: Optional[str] = None
    _addhosttotag: bool = False
    _size: float = 0
    _clearcache: bool = False
    _auto_start: bool = False
    # 退出事件
    _event = Event()
    # 种子链接 xpaths
    _torrent_xpaths = [
        "//form[contains(@action, 'download.php?id=')]/@action",
        "//a[contains(@href, 'download.php?hash=')]/@href",
        "//a[contains(@href, 'download.php?id=')]/@href",
        "//a[@class='index'][contains(@href, '/dl/')]/@href",
    ]
    # 详情页候选种子最多尝试条数，避免同一页面反复下载
    _page_candidate_limit = 8
    # 待校验种子 hash 清单
    _recheck_torrents: Dict[str, List[str]] = {}
    _is_recheck_running: bool = False
    # 已自动补发校验的种子 hash，避免重复补发
    _auto_rechecked: set = set()
    # 辅种缓存，本轮取种或添加失败的种子，单次任务内不再重复处理，下一轮开始时重清
    _error_caches: Dict[str, dict] = {}
    # 辅种缓存，辅种成功的种子，可清除
    _success_caches: Dict[str, dict] = {}
    # 辅种缓存：跨轮保留的退避种子，到期自动重试；expire 与 max 同为 0 才不再请求站点
    _permanent_error_caches: Dict[str, dict] = {}
    # 辅种缓存最大保存条数，避免长期运行时配置缓存无限增长
    _seed_cache_max_items = 10000
    # 宿主取种失败文案里的 HTTP 状态码，用于区分资源缺失与站点暂时异常
    _torrent_status_code_pattern = re.compile(r"状态码[：:]\s*(\d{3})")
    # 站点明确表示资源不存在的状态码
    _permanent_seed_error_codes = (404, 410)
    # 失败重试只按次数判定：两次尝试之间至少间隔 6 小时，覆盖站点 4 小时流控窗口
    _retry_min_gap = 6 * 3600
    # 缓存变更落盘节流：运行被中断时最多丢最近几十秒的计数
    _cache_save_interval = 30.0
    _last_cache_save = 0.0
    # 站点可访问却取不到种子：判删后复验，满次数仍失败即判失效
    _site_missing_max_retries = 3
    # 复核取种时读取的最大字节数
    _refetch_max_bytes = 8 * 1024 * 1024
    # 站点侧暂时异常：不代表种子失效，只在本轮跳过（宿主统一错误串，限流文案不带状态码）
    _transient_markers = ("无法打开链接", "未下载到种子数据",
                          "候选种子与目标 info_hash 不一致", "拒绝添加任务",
                          "站点限流", "触发站点流控")
    # 站点把种子换成错误页或登录页，可能是这个种子也可能是整站凭据
    _content_error_marker = "种子数据有误"
    # 确定性凭据或配置错误，修好前继续请求只会增加站点负担
    _credential_error_markers = ("未获取到站点的下载地址模板", "站点存取令牌未配置",
                                 "站点的apikey未配置", "下载链接接口无响应")
    # 辅种计数
    total = 0
    realtotal = 0
    success = 0
    exist = 0
    fail = 0
    cached = 0
    dead = 0
    skipped = 0

    def __init__(self):
        """初始化插件实例与并发锁、实时遥测状态。"""
        super().__init__()
        self._run_lock = threading.Lock()
        self._state_lock = threading.RLock()
        self._event = Event()
        self._is_seeding_running = False
        self._is_recheck_running = False
        self._config_loaded = False
        self._error_caches = {}
        self._success_caches = {}
        self._permanent_error_caches = {}
        self._cache_meta: Dict[str, dict] = {}
        self._seed_records: List[dict] = []
        self._run_history: List[dict] = []
        self._site_status: Dict[str, dict] = {}
        self._recheck_torrents = {}
        self._auto_rechecked = set()
        self._site_fail_rounds = {}
        self._site_hold_until = {}
        self._site_alerted = set()
        self._site_down = set()
        self._site_down_reason = {}
        self._site_fail_streak = {}
        self._site_cooldown = {}
        self._site_round_counts = {}
        self._site_ok = set()
        self._credential_sites = set()
        self._site_healthy = {}
        self._site_probe_note = {}
        self._precheck_down = set()
        self._failure_reasons = {}
        self._site_fail_counts = {}
        self._skip_reasons = {}
        self._hash_names = {}
        self._hash_sizes = {}
        self._site_user_ids = {}
        self._rss_keys = {}
        self._api_bases = {}
        self._last_records_save = 0.0
        self._current_run_id = ""
        self._current_run_downloaders: Dict[str, dict] = {}
        self._run_state: Dict[str, Any] = self._idle_run_state()

    @staticmethod
    def _idle_run_state() -> Dict[str, Any]:
        """构造空闲态实时运行状态字典。"""
        return {
            "running": False,
            "phase": "idle",
            "phase_label": "空闲",
            "trigger": "",
            "run_id": "",
            "started_at": "",
            "current_downloader": "",
            "target_downloader": "",
            "scanned_torrents": 0,
            "eligible_torrents": 0,
            "processed_batches": 0,
            "total_batches": 0,
            "message": "",
        }

    @staticmethod
    def _to_int(value: Any, default: int, minimum: int, maximum: int) -> int:
        """将配置值安全转换为限定区间整数。"""
        try:
            number = int(float(value))
        except (TypeError, ValueError):
            return default
        return max(minimum, min(maximum, number))

    def init_plugin(self, config: dict = None):
        """
        生效插件配置信息并启动后台校验/一次性任务。

        :param config: 插件配置字典
        """
        # 停止现有任务
        self.stop_service()

        self._error_caches = {}
        self._success_caches = {}
        self._permanent_error_caches = {}
        self._last_cache_save = 0.0
        self._last_records_save = 0.0
        self._config_loaded = False

        # 先从插件数据加载持久化记录、历史与站点状态
        self._load_persisted_telemetry()

        # 读取配置
        if config:
            self._enabled = bool(config.get("enabled"))
            self._skipverify = bool(config.get("skipverify"))
            self._onlyonce = bool(config.get("onlyonce"))
            self._cron = str(config.get("cron") or "").strip()
            self._token = str(config.get("token") or "").strip()
            raw_downloaders = config.get("downloaders") or []
            if isinstance(raw_downloaders, str):
                raw_downloaders = [item.strip() for item in raw_downloaders.split(",") if item.strip()]
            self._downloaders = [str(item).strip() for item in raw_downloaders if str(item).strip()]
            self._auto_downloader = str(config.get("auto_downloader") or "").strip()
            self._sites = list(config.get("sites") or [])
            self._notify = bool(config.get("notify"))
            self._nolabels = str(config.get("nolabels") or "").strip()
            self._nopaths = str(config.get("nopaths") or "").strip()
            labels_raw = str(config.get("labelsafterseed") or "").strip()
            self._labelsafterseed = labels_raw if labels_raw else "已整理,辅种"
            self._categoryafterseed = str(config.get("categoryafterseed") or "").strip()
            self._auto_category = bool(config.get("auto_category"))
            self._auto_start = bool(config.get("auto_start"))
            self._reuse_save_path = bool(config.get("reuse_save_path", True))
            self._addhosttotag = bool(config.get("addhosttotag"))
            self._sidebar_nav = bool(config.get("sidebar_nav", True))
            self._dashboard_size = self._to_int(config.get("dashboard_size"), 6, 4, 12)
            self._max_records = self._to_int(config.get("max_records"), DEFAULT_MAX_RECORDS, 50, 2000)
            try:
                self._size = float(config.get("size")) if config.get("size") not in (None, "") else 0.0
            except (TypeError, ValueError):
                logger.warning(f"辅种体积配置无效：{config.get('size')}，按不限制处理")
                self._size = 0.0
            self._clearcache = bool(config.get("clearcache"))

            # 加载并迁移辅种缓存（独立存储优先，兼容旧版写在 config 里的缓存）
            self._load_all_caches(config=config, clear=self._clearcache)

            # 过滤掉已删除的站点
            try:
                all_sites = [site.id for site in SiteOper().list_order_by_pri() or []] + [
                    site.get("id") for site in self.__custom_sites() if isinstance(site, dict)
                ]
                if all_sites:
                    all_site_set = set(all_sites) | {str(sid) for sid in all_sites}
                    self._sites = [
                        site_id for site_id in self._sites
                        if site_id in all_site_set or str(site_id) in all_site_set
                    ]
            except Exception as err:
                logger.debug(f"校验辅种站点列表时跳过过滤：{err}")

            self._config_loaded = True
            self.__update_config()
            self._save_all_caches()
        else:
            self._load_all_caches(config={}, clear=False)

        # 重新初始化运行期校验队列，避免跨插件重载残留
        self._recheck_torrents = {}
        self._auto_rechecked = set()
        self._iyuu_aborted = False
        self._abort_reason = None
        self._iyuu_soft_fails = 0
        self._site_user_ids = {}
        self._hash_names = {}
        self._hash_sizes = {}
        self._api_bases = {}

        # 初始化 IYUU 客户端
        self.iyuu_helper = IyuuHelper(token=self._token) if self._token else None

        # 启动定时校验服务 & 一次性运行
        if (self._enabled and self._token and self._downloaders) or self._onlyonce:
            self._scheduler = BackgroundScheduler(timezone=settings.TZ)

            if self._onlyonce:
                logger.info("辅种服务启动，立即运行一次")
                self._scheduler.add_job(
                    self.auto_seed,
                    "date",
                    run_date=datetime.now(tz=_get_tz()) + timedelta(seconds=3),
                    kwargs={"trigger": "onlyonce"},
                )
                self._onlyonce = False

            if self._clearcache:
                self._clearcache = False

            self.__update_config()

            # 追加种子校验服务
            self._scheduler.add_job(self.check_recheck, "interval", minutes=3)
            self._scheduler.start()
        elif self._clearcache:
            self._clearcache = False
            self.__update_config()

    # ------------------------------------------------------------------ #
    # 持久化与遥测管理
    # ------------------------------------------------------------------ #

    def _load_persisted_telemetry(self) -> None:
        """从插件数据表恢复历史记录、运行报告、站点诊断与缓存元信息。"""
        try:
            records = self.get_data(key=RECORDS_DATA_KEY)
            self._seed_records = list(records) if isinstance(records, list) else []
        except Exception:
            self._seed_records = []

        try:
            runs = self.get_data(key=RUN_HISTORY_DATA_KEY)
            self._run_history = list(runs) if isinstance(runs, list) else []
        except Exception:
            self._run_history = []

        try:
            site_status = self.get_data(key=SITE_STATUS_DATA_KEY)
            self._site_status = dict(site_status) if isinstance(site_status, dict) else {}
            # 恢复跨轮熔断状态
            for domain, info in self._site_status.items():
                if not isinstance(info, dict):
                    continue
                if info.get("fail_rounds"):
                    self._site_fail_rounds[domain] = int(info.get("fail_rounds") or 0)
                if info.get("hold_until"):
                    self._site_hold_until[domain] = int(info.get("hold_until") or 0)
                if info.get("round_seq"):
                    self._round_seq = max(self._round_seq, int(info.get("round_seq") or 0))
        except Exception:
            self._site_status = {}

        try:
            meta = self.get_data(key=CACHE_META_KEY)
            self._cache_meta = dict(meta) if isinstance(meta, dict) else {}
        except Exception:
            self._cache_meta = {}

    def _load_all_caches(self, config: dict, clear: bool = False) -> None:
        """加载辅种缓存，支持从旧版配置字段无损迁移到独立插件存储。"""
        if clear:
            self._permanent_error_caches = {}
            self._error_caches = {}
            self._success_caches = {}
            self._cache_meta = {}
            return

        stored = {}
        try:
            raw = self.get_data(key=CACHE_DATA_KEY)
            if isinstance(raw, dict):
                stored = raw
        except Exception:
            stored = {}

        perm_merged = self.__load_seed_cache(stored.get("permanent_error"))
        err_merged = self.__load_seed_cache(stored.get("error"))
        ok_merged = self.__load_seed_cache(stored.get("success"))

        # 合并旧版本存在 config 里的缓存（新存储优先，保留历史记录不丢失）
        if isinstance(config, dict):
            for target, legacy_key in (
                (perm_merged, "permanent_error_caches"),
                (err_merged, "error_caches"),
                (ok_merged, "success_caches"),
            ):
                legacy = self.__load_seed_cache(config.get(legacy_key))
                for k, v in legacy.items():
                    target.setdefault(k, v)

        self._permanent_error_caches = perm_merged
        self._error_caches = err_merged
        self._success_caches = ok_merged
        for cache in (self._permanent_error_caches, self._error_caches, self._success_caches):
            self.__trim_seed_cache(cache)

    def _save_all_caches(self) -> None:
        """将三类辅种缓存与缓存元信息写入独立插件数据存储。"""
        try:
            self.save_data(
                key=CACHE_DATA_KEY,
                value={
                    "success": self._success_caches,
                    "error": self._error_caches,
                    "permanent_error": self._permanent_error_caches,
                },
            )
            self._trim_cache_meta()
            self.save_data(key=CACHE_META_KEY, value=self._cache_meta)
        except Exception as err:
            logger.debug(f"持久化辅种缓存失败：{err}")

    def _trim_cache_meta(self) -> None:
        """控制缓存元信息字典大小，仅保留有效或最新条目。"""
        if len(self._cache_meta) <= MAX_CACHE_META:
            return
        active_keys = (
            set(self._permanent_error_caches.keys())
            | set(self._error_caches.keys())
            | set(self._success_caches.keys())
        )
        # 优先清理不在任何缓存桶里的孤立元信息
        for key in list(self._cache_meta.keys()):
            if key not in active_keys:
                self._cache_meta.pop(key, None)
        overflow = len(self._cache_meta) - MAX_CACHE_META
        if overflow > 0:
            ordered = sorted(
                self._cache_meta.items(),
                key=lambda kv: str((kv[1] or {}).get("updated_at") or ""),
            )
            for key, _ in ordered[:overflow]:
                self._cache_meta.pop(key, None)

    def _persist_records(self, force: bool = False) -> None:
        """按节流或强制落盘最近辅种明细与站点状态。"""
        now = time.time()
        if not force and now - self._last_records_save < 10.0:
            return
        self._last_records_save = now
        try:
            with self._state_lock:
                records_snapshot = list(self._seed_records[:self._max_records])
                site_snapshot = dict(self._site_status)
            self.save_data(key=RECORDS_DATA_KEY, value=records_snapshot)
            self.save_data(key=SITE_STATUS_DATA_KEY, value=site_snapshot)
        except Exception as err:
            logger.debug(f"持久化辅种明细失败：{err}")

    def _persist_run_history(self) -> None:
        """落盘最近运行轮次报告。"""
        try:
            with self._state_lock:
                snapshot = list(self._run_history[:MAX_RUN_HISTORY])
            self.save_data(key=RUN_HISTORY_DATA_KEY, value=snapshot)
        except Exception as err:
            logger.debug(f"持久化运行历史失败：{err}")

    def _append_seed_record(self, record: Dict[str, Any]) -> None:
        """写入一条结构化辅种明细记录（最新在前）并同步缓存元信息。"""
        with self._state_lock:
            self._seed_records.insert(0, record)
            if len(self._seed_records) > self._max_records:
                self._seed_records = self._seed_records[:self._max_records]
            target_hash = str(record.get("target_hash") or "").strip()
            if target_hash:
                self._cache_meta[target_hash] = {
                    "torrent_name": record.get("torrent_name") or "",
                    "site_name": record.get("site_name") or "",
                    "site_domain": record.get("site_domain") or "",
                    "source_downloader": record.get("source_downloader") or "",
                    "target_downloader": record.get("target_downloader") or "",
                    "status": record.get("status") or "",
                    "error_brief": record.get("error_brief") or "",
                    "error_reason": record.get("error_reason") or "",
                    "error_detail": record.get("error_detail") or "",
                    "details_url": record.get("details_url") or "",
                    "updated_at": record.get("timestamp") or _now_str(),
                }
        self._persist_records()

    def _update_record_recheck_state(self, hashes: List[str], state: str) -> None:
        """根据下载器校验轮询结果同步更新最近记录中的校验/做种状态。"""
        if not hashes:
            return
        hash_set = {str(h).lower() for h in hashes if h}
        changed = False
        with self._state_lock:
            for item in self._seed_records:
                if item.get("status") != "success":
                    continue
                item_hashes = {
                    str(item.get("actual_hash") or "").lower(),
                    str(item.get("target_hash") or "").lower(),
                }
                if item_hashes & hash_set and item.get("recheck_state") != state:
                    item["recheck_state"] = state
                    item["recheck_updated_at"] = _now_str()
                    changed = True
        if changed:
            self._persist_records(force=True)

    def _update_site_status(self, domain: str, name: str = "", **updates) -> None:
        """更新单个站点的诊断快照。"""
        if not domain:
            return
        with self._state_lock:
            entry = dict(self._site_status.get(domain) or {})
            entry["domain"] = domain
            if name:
                entry["name"] = name
            entry.setdefault("total_success", 0)
            entry.setdefault("total_fail", 0)
            for key, val in updates.items():
                if key == "inc_success":
                    entry["total_success"] = int(entry.get("total_success") or 0) + int(val)
                elif key == "inc_fail":
                    entry["total_fail"] = int(entry.get("total_fail") or 0) + int(val)
                else:
                    entry[key] = val
            entry["round_seq"] = int(getattr(self, "_round_seq", 0))
            entry["fail_rounds"] = int(self._site_fail_rounds.get(domain) or 0)
            entry["hold_until"] = int(self._site_hold_until.get(domain) or 0)
            entry["updated_at"] = _now_str()
            self._site_status[domain] = entry

    def _set_run_state(self, **kwargs) -> None:
        """线程安全地更新实时任务进度。"""
        with self._state_lock:
            self._run_state.update(kwargs)

    # ------------------------------------------------------------------ #
    # NEO 插件契约方法
    # ------------------------------------------------------------------ #

    @property
    def service_infos(self) -> Optional[Dict[str, ServiceInfo]]:
        """获取所有已连接的源下载器服务。"""
        if not self._downloaders:
            logger.warning("尚未配置下载器，请检查配置")
            return None

        services = DownloaderHelper().get_services(name_filters=self._downloaders)
        if not services:
            logger.warning("获取下载器实例失败，请检查配置")
            return None

        active_services = {}
        for service_name, service_info in services.items():
            if service_info.instance.is_inactive():
                logger.warning(f"下载器 {service_name} 未连接，请检查配置")
            else:
                active_services[service_name] = service_info

        if not active_services:
            logger.warning("没有已连接的下载器，请检查配置")
            return None

        return active_services

    @property
    def auto_service_info(self) -> Optional[ServiceInfo]:
        """获取主辅分离目标下载器服务。"""
        if not self._auto_downloader:
            logger.debug("尚未配置主辅分离下载器，辅种不分离")
            return None

        service = DownloaderHelper().get_service(name=self._auto_downloader)
        if not service:
            logger.warning("获取主辅分离下载器实例失败，请检查配置")
            return None

        if service.instance.is_inactive():
            logger.warning(f"下载器 {service.name} 未连接，请检查配置")
            return None
        return service

    def get_state(self) -> bool:
        """获取插件启用状态。"""
        return bool(self._enabled)

    def _is_scheduled_ready(self) -> bool:
        """判断是否满足自动定时辅种所需的全部必要配置。"""
        return bool(self._enabled and self._cron and self._token and self._downloaders)

    @staticmethod
    def get_render_mode() -> Tuple[str, str]:
        """声明使用 Vue 3 模块联邦渲染模式。"""
        return "vue", "dist/assets"

    @staticmethod
    def get_command() -> List[Dict[str, Any]]:
        """注册远程命令（当前不注册）。"""
        return []

    def get_sidebar_nav(self) -> List[Dict[str, Any]]:
        """注册 MoviePilot NEO 主界面侧栏「IYUU辅种」独立工作台入口。"""
        if not self._enabled or not self._sidebar_nav:
            return []
        return [
            {
                "nav_key": "main",
                "title": "IYUU辅种",
                "icon": "mdi-seed-outline",
                "section": "organize",
                "permission": "manage",
                "order": 90,
            }
        ]

    def get_dashboard(self, key: str = "", **kwargs) -> Optional[
        Tuple[Dict[str, Any], Dict[str, Any], Optional[List[dict]]]
    ]:
        """注册 MoviePilot NEO 仪表盘卡片（Vue 联邦模式）。"""
        size = self._to_int(self._dashboard_size, 6, 4, 12)
        return (
            {"cols": 12, "sm": 6, "md": size},
            {
                "refresh": 60,
                "border": True,
                "title": "IYUU自动辅种",
            },
            None,
        )

    def get_api(self) -> List[Dict[str, Any]]:
        """声明由宿主统一注册的插件 REST API（全部走登录鉴权 bear）。"""
        return [
            {
                "path": "/status",
                "endpoint": self.api_status,
                "methods": ["GET"],
                "auth": "bear",
                "summary": "获取辅种实时状态与概览",
                "description": "返回任务运行进度、下载器连接状态、最近一轮统计、缓存与站点健康概览",
            },
            {
                "path": "/records",
                "endpoint": self.api_records,
                "methods": ["GET"],
                "auth": "bear",
                "summary": "查询最近辅种与失败明细",
                "description": "支持按状态、注入下载器、目标站点和关键字筛选分页返回",
            },
            {
                "path": "/records/clear",
                "endpoint": self.api_clear_records,
                "methods": ["POST"],
                "auth": "bear",
                "summary": "清空辅种记录明细",
                "description": "按状态或全量清空已持久化的辅种记录",
            },
            {
                "path": "/runs",
                "endpoint": self.api_runs,
                "methods": ["GET"],
                "auth": "bear",
                "summary": "获取历史辅种轮次报告",
                "description": "返回最近 30 轮辅种任务的统计、下载器分布和异常摘要",
            },
            {
                "path": "/sites",
                "endpoint": self.api_sites,
                "methods": ["GET"],
                "auth": "bear",
                "summary": "获取辅种站点诊断状态",
                "description": "返回各站点的 IYUU 映射、连通性预检、流控、连败与熔断状态",
            },
            {
                "path": "/recheck",
                "endpoint": self.api_recheck,
                "methods": ["GET"],
                "auth": "bear",
                "summary": "获取待校验队列实时状态",
                "description": "查询当前待校验队列中各下载器种子的实时状态与进度",
            },
            {
                "path": "/recheck",
                "endpoint": self.api_recheck_now,
                "methods": ["POST"],
                "auth": "bear",
                "summary": "立即检查校验队列",
                "description": "立即触发一次下载器校验检查并自动开始校验完成的辅种任务",
            },
            {
                "path": "/caches",
                "endpoint": self.api_caches,
                "methods": ["GET"],
                "auth": "bear",
                "summary": "查看辅种缓存明细",
                "description": "返回成功/重试/永久失效/暂态四类缓存统计与分页条目",
            },
            {
                "path": "/cache/clear",
                "endpoint": self.api_clear_cache,
                "methods": ["POST"],
                "auth": "bear",
                "summary": "清理辅种缓存",
                "description": "按桶类型清空或移除单条种子缓存以允许重新尝试辅种",
            },
            {
                "path": "/options",
                "endpoint": self.api_options,
                "methods": ["GET"],
                "auth": "bear",
                "summary": "获取配置可选项",
                "description": "返回当前可用下载器与站点列表供配置弹窗使用",
            },
            {
                "path": "/run",
                "endpoint": self.api_run,
                "methods": ["POST"],
                "auth": "bear",
                "summary": "手动触发一次辅种任务",
                "description": "后台立即启动一轮 IYUU 自动辅种，可选先清空缓存",
            },
            {
                "path": "/stop",
                "endpoint": self.api_stop,
                "methods": ["POST"],
                "auth": "bear",
                "summary": "停止当前运行中的辅种任务",
                "description": "向运行中的辅种任务发送中止信号",
            },
            {
                "path": "/site/unhold",
                "endpoint": self.api_unhold_site,
                "methods": ["POST"],
                "auth": "bear",
                "summary": "解除站点熔断或流控状态",
                "description": "重置指定站点或全部站点的跨轮熔断、连续失败计数与本轮冷却",
            },
            {
                "path": "/site/test",
                "endpoint": self.api_test_site,
                "methods": ["POST"],
                "auth": "bear",
                "summary": "测试站点连通性",
                "description": "调用宿主 SiteChain.test 立即探测指定站点连通性并刷新诊断结果",
            },
            {
                "path": "/iyuu/test",
                "endpoint": self.api_test_iyuu,
                "methods": ["POST"],
                "auth": "bear",
                "summary": "测试 IYUU Token 与站点映射",
                "description": "验证 IYUU Token 有效性并统计本机站点与 IYUU 站点清单的匹配数量",
            },
        ]

    def get_service(self) -> List[Dict[str, Any]]:
        """注册插件定时辅种公共服务（kwargs 仅传 APScheduler 触发器参数，方法入参走 func_kwargs）。"""
        if not self._is_scheduled_ready():
            return []
        try:
            trigger = CronTrigger.from_crontab(self._cron, timezone=settings.TZ)
        except Exception as err:
            logger.error(f"IYUU自动辅种 cron 表达式无效：{self._cron} - {err}")
            return []
        return [{
            "id": "IYUUAutoSeed",
            "name": "IYUU自动辅种服务",
            "trigger": trigger,
            "func": self.auto_seed,
            "kwargs": {},
            "func_kwargs": {"trigger": "cron"},
        }]

    def get_form(self) -> Tuple[Optional[List[dict]], Dict[str, Any]]:
        """Vue 模式下表单由前端 Config 组件渲染，此处仅返回默认数据结构。"""
        return None, {
            "enabled": False,
            "skipverify": False,
            "onlyonce": False,
            "notify": False,
            "clearcache": False,
            "addhosttotag": False,
            "auto_category": False,
            "auto_start": False,
            "reuse_save_path": True,
            "sidebar_nav": True,
            "dashboard_size": 6,
            "max_records": DEFAULT_MAX_RECORDS,
            "cron": "",
            "token": "",
            "downloaders": [],
            "auto_downloader": "",
            "sites": [],
            "nopaths": "",
            "nolabels": "",
            "labelsafterseed": "已整理,辅种",
            "categoryafterseed": "",
            "size": "",
        }

    def get_page(self) -> Optional[List[dict]]:
        """Vue 模式详情页由前端 Page 组件提供（返回 None 使宿主识别 has_page=True）。"""
        return None

    def __update_config(self):
        """保存插件配置到系统配置表（不包含大体积缓存字典）。"""
        self.update_config({
            "enabled": self._enabled,
            "skipverify": self._skipverify,
            "onlyonce": self._onlyonce,
            "clearcache": self._clearcache,
            "cron": self._cron,
            "token": self._token,
            "downloaders": self._downloaders,
            "auto_downloader": self._auto_downloader,
            "sites": self._sites,
            "notify": self._notify,
            "nolabels": self._nolabels,
            "nopaths": self._nopaths,
            "labelsafterseed": self._labelsafterseed,
            "categoryafterseed": self._categoryafterseed,
            "addhosttotag": self._addhosttotag,
            "auto_category": self._auto_category,
            "auto_start": self._auto_start,
            "reuse_save_path": self._reuse_save_path,
            "size": self._size if self._size else "",
            "sidebar_nav": self._sidebar_nav,
            "dashboard_size": self._dashboard_size,
            "max_records": self._max_records,
        })

    # ------------------------------------------------------------------ #
    # REST API 实现
    # ------------------------------------------------------------------ #

    def _compute_next_run_time(self) -> str:
        """根据 cron 表达式推算下一次定时运行时间。"""
        if not self._is_scheduled_ready():
            return ""
        try:
            trigger = CronTrigger.from_crontab(self._cron, timezone=settings.TZ)
            next_fire = trigger.get_next_fire_time(None, datetime.now(_get_tz()))
            return next_fire.strftime("%Y-%m-%d %H:%M:%S") if next_fire else ""
        except Exception:
            return ""

    def _cache_counts(self) -> Dict[str, int]:
        """统计四类缓存条目数量。"""
        retry_count = 0
        dead_count = 0
        for entry in self._permanent_error_caches.values():
            if not isinstance(entry, dict):
                continue
            maxr = int(entry.get("max") or 0)
            tries = int(entry.get("tries") or 0)
            if maxr <= 0 or tries >= maxr:
                dead_count += 1
            else:
                retry_count += 1
        return {
            "success": len(self._success_caches),
            "retry": retry_count,
            "dead": dead_count,
            "temp_error": len(self._error_caches),
            "total": len(self._success_caches) + len(self._permanent_error_caches) + len(self._error_caches),
        }

    def _build_downloader_cards(self) -> List[Dict[str, Any]]:
        """汇总所有涉及的源下载器与主辅分离目标下载器的实时连接状态与统计。"""
        configs = {}
        try:
            configs = DownloaderHelper().get_configs() or {}
        except Exception as err:
            logger.debug(f"读取下载器配置失败：{err}")

        names: List[str] = []
        for name in list(self._downloaders or []):
            if name and name not in names:
                names.append(name)
        if self._auto_downloader and self._auto_downloader not in names:
            names.append(self._auto_downloader)

        latest_run = self._run_history[0] if self._run_history else {}
        latest_dl_map = {
            item.get("name"): item
            for item in (latest_run.get("downloaders") or [])
            if isinstance(item, dict) and item.get("name")
        }

        # 统计各目标下载器历史累计注入数（基于当前保留记录）
        injected_counts: Dict[str, int] = {}
        failed_dl_counts: Dict[str, int] = {}
        with self._state_lock:
            for rec in self._seed_records:
                target = rec.get("target_downloader") or ""
                if not target:
                    continue
                if rec.get("status") == "success":
                    injected_counts[target] = injected_counts.get(target, 0) + 1
                else:
                    failed_dl_counts[target] = failed_dl_counts.get(target, 0) + 1

        cards: List[Dict[str, Any]] = []
        for name in names:
            conf = configs.get(name)
            dl_type = getattr(conf, "type", "") if conf else ""
            active = False
            try:
                service = DownloaderHelper().get_service(name=name)
                if service:
                    dl_type = dl_type or service.type or ""
                    active = not service.instance.is_inactive()
            except Exception:
                active = False

            last_info = latest_dl_map.get(name) or {}
            is_source = name in (self._downloaders or [])
            is_target = (name == self._auto_downloader) if self._auto_downloader else is_source
            cards.append({
                "name": name,
                "type": dl_type or "unknown",
                "active": active,
                "is_source": is_source,
                "is_target": is_target,
                "is_split_target": bool(self._auto_downloader and name == self._auto_downloader),
                "recheck_pending": len(self._recheck_torrents.get(name) or []),
                "last_scanned": int(last_info.get("scanned") or 0),
                "last_eligible": int(last_info.get("eligible") or 0),
                "last_success": int(last_info.get("success") or 0),
                "last_exist": int(last_info.get("exist") or 0),
                "last_fail": int(last_info.get("fail") or 0),
                "recent_injected": injected_counts.get(name, 0),
                "recent_failed": failed_dl_counts.get(name, 0),
            })
        return cards

    def _build_site_items(self) -> List[Dict[str, Any]]:
        """汇总所有已配置及历史遇到的站点状态、IYUU 映射与熔断信息。"""
        now = time.time()
        all_iyuu_sites = {}
        try:
            if self.iyuu_helper and self.iyuu_helper._sites:
                all_iyuu_sites = dict(self.iyuu_helper._sites)
        except Exception:
            all_iyuu_sites = {}

        # 获取本机所有站点
        local_sites: List[dict] = []
        try:
            for s in SiteOper().list_order_by_pri() or []:
                local_sites.append({
                    "id": s.id,
                    "name": s.name,
                    "domain": StringUtils.get_url_domain(s.domain or s.url or ""),
                    "url": s.url or "",
                    "is_active": bool(getattr(s, "is_active", True)),
                    "custom": False,
                })
        except Exception as err:
            logger.debug(f"读取站点列表失败：{err}")

        for cs in self.__custom_sites() or []:
            if not isinstance(cs, dict):
                continue
            local_sites.append({
                "id": cs.get("id"),
                "name": cs.get("name") or cs.get("domain") or "",
                "domain": StringUtils.get_url_domain(cs.get("domain") or cs.get("url") or ""),
                "url": cs.get("url") or "",
                "is_active": True,
                "custom": True,
            })

        selected_set = {str(sid) for sid in (self._sites or [])}
        items: List[Dict[str, Any]] = []
        seen_domains: set = set()

        def match_iyuu(site_entry: dict) -> Optional[dict]:
            if not all_iyuu_sites:
                return None
            domains = {
                body for body in (
                    self.__domain_body(site_entry.get("domain")),
                    self.__domain_body(site_entry.get("url")),
                ) if body
            }
            sname = str(site_entry.get("name") or "").strip().lower()
            scompact = self.__compact(site_entry.get("name"))
            matched = []
            for sid, meta in all_iyuu_sites.items():
                meta_domains = {
                    body for body in (
                        self.__domain_body(meta.get("base_url")),
                        self.__domain_body(meta.get("site")),
                    ) if body
                }
                meta_name = str(meta.get("nickname") or "").strip().lower()
                meta_compact = self.__compact(meta.get("site"))
                if (domains and meta_domains and domains & meta_domains) \
                        or (sname and sname == meta_name) \
                        or (scompact and scompact == meta_compact):
                    matched.append({"sid": sid, "nickname": meta.get("nickname") or meta.get("site")})
            return matched[0] if len(matched) == 1 else None

        def resolve_health(domain: str, persisted: dict) -> Tuple[str, str]:
            hold_until = int(self._site_hold_until.get(domain) or persisted.get("hold_until") or 0)
            remain_rounds = max(0, hold_until - int(getattr(self, "_round_seq", 0)))
            if remain_rounds > 0:
                return "held", f"熔断中（跳过剩余 {remain_rounds} 轮）"
            cooldown_until = float(self._site_cooldown.get(domain) or 0)
            if cooldown_until > now:
                return "rate_limited", f"流控冷却中（剩余 {int(cooldown_until - now)}s）"
            if domain in self._site_down:
                reason_cat = self._site_down_reason.get(domain, "server")
                if reason_cat == "credential":
                    return "credential", "本轮凭据/权限被拒"
                if reason_cat == "block":
                    return "down", "人机校验/拦截"
                return "down", "本轮不可用/预检未通过"
            if domain in self._site_ok:
                return "ok", "正常"
            healthy = self._site_healthy.get(domain)
            if healthy is True:
                return "ok", "连通正常"
            if healthy is False:
                return "down", "连接测试未通过"
            saved_health = persisted.get("health")
            if saved_health in ("ok", "down", "credential", "rate_limited", "held"):
                labels = {
                    "ok": "正常",
                    "down": "异常/不可达",
                    "credential": "凭据异常",
                    "rate_limited": "曾触发流控",
                    "held": "熔断中",
                }
                return saved_health, labels.get(saved_health, "未知")
            return "unknown", "待检测"

        with self._state_lock:
            status_copy = dict(self._site_status)

        for site in local_sites:
            domain = site.get("domain") or ""
            if domain:
                seen_domains.add(domain)
            persisted = status_copy.get(domain) or {}
            health, health_label = resolve_health(domain, persisted)
            hold_until = int(self._site_hold_until.get(domain) or persisted.get("hold_until") or 0)
            hold_remaining = max(0, hold_until - int(getattr(self, "_round_seq", 0)))
            cooldown_until = float(self._site_cooldown.get(domain) or 0)
            cooldown_remaining = max(0, int(cooldown_until - now)) if cooldown_until > now else 0
            iyuu_match = match_iyuu(site)
            enabled_for_seed = (not selected_set) or (str(site.get("id")) in selected_set)
            items.append({
                "id": site.get("id"),
                "name": site.get("name") or domain,
                "domain": domain,
                "url": site.get("url") or "",
                "custom": bool(site.get("custom")),
                "enabled_for_seed": enabled_for_seed,
                "iyuu_matched": iyuu_match is not None if all_iyuu_sites else None,
                "iyuu_sid": iyuu_match.get("sid") if iyuu_match else None,
                "health": health,
                "health_label": health_label,
                "probe_note": self._site_probe_note.get(domain) or persisted.get("probe_note") or "",
                "round_requests": int(self._site_round_counts.get(domain) or 0),
                "round_limit": self._site_round_limit,
                "fail_streak": int(self._site_fail_streak.get(domain) or 0),
                "fail_rounds": int(self._site_fail_rounds.get(domain) or persisted.get("fail_rounds") or 0),
                "hold_remaining_rounds": hold_remaining,
                "cooldown_remaining_sec": cooldown_remaining,
                "total_success": int(persisted.get("total_success") or 0),
                "total_fail": int(persisted.get("total_fail") or 0),
                "last_success_at": persisted.get("last_success_at") or "",
                "last_fail_at": persisted.get("last_fail_at") or "",
                "last_error": persisted.get("last_error") or "",
            })

        # 补充曾出现在历史统计里但不在本地站点表的域名
        for domain, persisted in status_copy.items():
            if not domain or domain in seen_domains or not isinstance(persisted, dict):
                continue
            health, health_label = resolve_health(domain, persisted)
            hold_until = int(self._site_hold_until.get(domain) or persisted.get("hold_until") or 0)
            items.append({
                "id": None,
                "name": persisted.get("name") or domain,
                "domain": domain,
                "url": f"https://{domain}",
                "custom": False,
                "enabled_for_seed": False,
                "iyuu_matched": None,
                "iyuu_sid": None,
                "health": health,
                "health_label": health_label,
                "probe_note": self._site_probe_note.get(domain) or persisted.get("probe_note") or "",
                "round_requests": int(self._site_round_counts.get(domain) or 0),
                "round_limit": self._site_round_limit,
                "fail_streak": int(self._site_fail_streak.get(domain) or 0),
                "fail_rounds": int(self._site_fail_rounds.get(domain) or persisted.get("fail_rounds") or 0),
                "hold_remaining_rounds": max(0, hold_until - int(getattr(self, "_round_seq", 0))),
                "cooldown_remaining_sec": 0,
                "total_success": int(persisted.get("total_success") or 0),
                "total_fail": int(persisted.get("total_fail") or 0),
                "last_success_at": persisted.get("last_success_at") or "",
                "last_fail_at": persisted.get("last_fail_at") or "",
                "last_error": persisted.get("last_error") or "",
            })

        # 问题站点与参与辅种站点优先排前，便于快速定位
        order_rank = {"credential": 0, "held": 1, "down": 2, "rate_limited": 3, "ok": 4, "unknown": 5}
        items.sort(key=lambda x: (
            0 if x["enabled_for_seed"] else 1,
            order_rank.get(x["health"], 9),
            -(x["total_fail"] or 0),
            -(x["total_success"] or 0),
            x["name"],
        ))
        return items

    def api_status(self) -> Dict[str, Any]:
        """返回插件状态、实时运行进度、下载器卡片、缓存及最新一轮概览。"""
        with self._state_lock:
            run_state = dict(self._run_state)
            latest_run = dict(self._run_history[0]) if self._run_history else None
            recent_records = list(self._seed_records[:8])
            total_records = len(self._seed_records)
            recent_success_count = sum(1 for r in self._seed_records if r.get("status") == "success")
            recent_fail_count = total_records - recent_success_count

        downloaders = self._build_downloader_cards()
        sites = self._build_site_items()
        recheck_total = sum(len(v or []) for v in self._recheck_torrents.values())
        cache_counts = self._cache_counts()

        site_summary = {
            "total": len(sites),
            "enabled": sum(1 for s in sites if s["enabled_for_seed"]),
            "ok": sum(1 for s in sites if s["health"] == "ok"),
            "warning": sum(1 for s in sites if s["health"] in ("down", "credential", "held", "rate_limited")),
        }

        return {
            "success": True,
            "data": {
                "enabled": bool(self._enabled),
                "configured": bool(self._token and self._downloaders),
                "has_token": bool(self._token),
                "cron": self._cron or "",
                "next_run_time": self._compute_next_run_time(),
                "round_seq": int(getattr(self, "_round_seq", 0)),
                "split_mode": bool(self._auto_downloader),
                "auto_downloader": self._auto_downloader or "",
                "policy": {
                    "skipverify": bool(self._skipverify),
                    "auto_start": bool(self._auto_start),
                    "auto_category": bool(self._auto_category),
                    "reuse_save_path": bool(self._reuse_save_path),
                    "addhosttotag": bool(self._addhosttotag),
                    "labelsafterseed": self._labelsafterseed or "",
                    "categoryafterseed": self._categoryafterseed or "",
                    "size_gb": self._size or 0,
                },
                "running": bool(self._is_seeding_running),
                "recheck_running": bool(self._is_recheck_running),
                "recheck_pending": recheck_total,
                "live": {
                    **run_state,
                    "counts": {
                        "total": self.total,
                        "realtotal": self.realtotal,
                        "success": self.success,
                        "exist": self.exist,
                        "fail": self.fail,
                        "cached": self.cached,
                        "dead": self.dead,
                        "skipped": self.skipped,
                    },
                },
                "latest_run": latest_run,
                "recent_summary": {
                    "total": total_records,
                    "success": recent_success_count,
                    "fail": recent_fail_count,
                },
                "recent_records": recent_records,
                "downloaders": downloaders,
                "cache_counts": cache_counts,
                "site_summary": site_summary,
            },
        }

    def api_records(
        self,
        status: str = "all",
        downloader: str = "",
        site: str = "",
        keyword: str = "",
        page: int = 1,
        page_size: int = 30,
    ) -> Dict[str, Any]:
        """按状态、注入下载器、目标站点和关键字分页查询辅种与失败明细。"""
        page = max(1, int(page or 1))
        page_size = max(5, min(200, int(page_size or 30)))
        kw = str(keyword or "").strip().lower()
        dl_filter = str(downloader or "").strip()
        site_filter = str(site or "").strip()
        status_filter = str(status or "all").strip()

        with self._state_lock:
            all_records = list(self._seed_records)

        available_downloaders = sorted({
            r.get("target_downloader") for r in all_records if r.get("target_downloader")
        })
        available_sites = sorted({
            r.get("site_name") for r in all_records if r.get("site_name")
        })

        # 状态计数（按当前非状态筛选条件）
        def match_non_status(rec: dict) -> bool:
            if dl_filter and rec.get("target_downloader") != dl_filter and rec.get("source_downloader") != dl_filter:
                return False
            if site_filter and rec.get("site_name") != site_filter:
                return False
            if kw:
                hay = " ".join(str(rec.get(k) or "") for k in (
                    "torrent_name", "source_hash", "target_hash", "actual_hash",
                    "site_name", "site_domain", "source_downloader", "target_downloader",
                    "save_path", "category", "error_brief", "error_reason", "error_detail",
                )).lower()
                tags_str = " ".join(rec.get("tags") or []).lower()
                if kw not in hay and kw not in tags_str:
                    return False
            return True

        base_filtered = [r for r in all_records if match_non_status(r)]
        status_counts = {
            "all": len(base_filtered),
            "success": sum(1 for r in base_filtered if r.get("status") == "success"),
            "failed": sum(1 for r in base_filtered if r.get("status") != "success"),
            "fail_retry": sum(1 for r in base_filtered if r.get("status") == "fail_retry"),
            "fail_dead": sum(1 for r in base_filtered if r.get("status") == "fail_dead"),
            "fail_temp": sum(1 for r in base_filtered if r.get("status") in ("fail_temp", "fail_downloader", "fail_credential")),
        }

        if status_filter == "success":
            filtered = [r for r in base_filtered if r.get("status") == "success"]
        elif status_filter == "failed":
            filtered = [r for r in base_filtered if r.get("status") != "success"]
        elif status_filter == "fail_retry":
            filtered = [r for r in base_filtered if r.get("status") == "fail_retry"]
        elif status_filter == "fail_dead":
            filtered = [r for r in base_filtered if r.get("status") == "fail_dead"]
        elif status_filter == "fail_temp":
            filtered = [r for r in base_filtered if r.get("status") in ("fail_temp", "fail_downloader", "fail_credential")]
        else:
            filtered = base_filtered

        total = len(filtered)
        start = (page - 1) * page_size
        items = filtered[start:start + page_size]

        return {
            "success": True,
            "data": {
                "items": items,
                "total": total,
                "page": page,
                "page_size": page_size,
                "counts": status_counts,
                "filters": {
                    "downloaders": available_downloaders,
                    "sites": available_sites,
                },
            },
        }

    def api_clear_records(self, payload: Optional[Dict[str, Any]] = Body(default=None)) -> Dict[str, Any]:
        """按范围清空已记录的辅种明细。"""
        body = payload if isinstance(payload, dict) else {}
        scope = str(body.get("scope") or "all").strip()
        with self._state_lock:
            if scope == "failed":
                before = len(self._seed_records)
                self._seed_records = [r for r in self._seed_records if r.get("status") == "success"]
                removed = before - len(self._seed_records)
            elif scope == "success":
                before = len(self._seed_records)
                self._seed_records = [r for r in self._seed_records if r.get("status") != "success"]
                removed = before - len(self._seed_records)
            else:
                removed = len(self._seed_records)
                self._seed_records = []
        self._persist_records(force=True)
        return {"success": True, "message": f"已清理 {removed} 条辅种记录", "data": {"removed": removed}}

    def api_runs(self, limit: int = 30) -> Dict[str, Any]:
        """返回最近若干轮辅种运行报告。"""
        limit = max(1, min(MAX_RUN_HISTORY, int(limit or MAX_RUN_HISTORY)))
        with self._state_lock:
            items = list(self._run_history[:limit])
        return {"success": True, "data": {"items": items, "total": len(items)}}

    def api_sites(self) -> Dict[str, Any]:
        """返回辅种站点健康与熔断诊断明细。"""
        items = self._build_site_items()
        return {"success": True, "data": {"items": items, "total": len(items)}}

    def api_recheck(self) -> Dict[str, Any]:
        """返回待校验队列的实时种子状态与进度。"""
        items: List[Dict[str, Any]] = []
        for dl_name, hashes in list(self._recheck_torrents.items()):
            if not hashes:
                continue
            live_map: Dict[str, dict] = {}
            dl_type = ""
            dl_active = False
            try:
                service = DownloaderHelper().get_service(name=dl_name)
                if service and not service.instance.is_inactive():
                    dl_active = True
                    dl_type = service.type or ""
                    torrents, _ = service.instance.get_torrents(ids=list(hashes))
                    for tor in torrents or []:
                        h = self.__get_hash(torrent=tor, dl_type=dl_type)
                        if not h:
                            continue
                        if dl_type == "qbittorrent":
                            state = str(tor.get("state") or "")
                            progress = round(float(tor.get("progress") or 0) * 100, 1)
                        elif dl_type == "rtorrent":
                            state = "seeding" if tor.get("complete") == 1 else ("active" if tor.get("state") == 1 else "stopped")
                            progress = round(float(tor.get("progress") or 0), 1)
                        else:
                            state = str(getattr(tor, "status", ""))
                            progress = round(float(getattr(tor, "percent_done", 0) or 0) * 100, 1)
                        live_map[h.lower()] = {
                            "name": self.__get_torrent_name(torrent=tor, dl_type=dl_type),
                            "save_path": self.__get_save_path(torrent=tor, dl_type=dl_type),
                            "size_bytes": self.__get_torrent_size(torrent=tor, dl_type=dl_type),
                            "state": state,
                            "progress": progress,
                            "can_seeding": self.__can_seeding(torrent=tor, dl_type=dl_type),
                            "is_seeding": self.__is_seeding(torrent=tor, dl_type=dl_type),
                        }
            except Exception as err:
                logger.debug(f"查询下载器 {dl_name} 待校验状态失败：{err}")

            for h in hashes:
                meta = self._cache_meta.get(h) or {}
                live = live_map.get(str(h).lower()) or {}
                items.append({
                    "downloader": dl_name,
                    "downloader_type": dl_type,
                    "downloader_active": dl_active,
                    "hash": h,
                    "name": live.get("name") or meta.get("torrent_name") or self._hash_names.get(h) or h,
                    "site_name": meta.get("site_name") or "",
                    "save_path": live.get("save_path") or "",
                    "size_bytes": live.get("size_bytes") or 0,
                    "state": live.get("state") or ("offline" if not dl_active else "unknown"),
                    "progress": live.get("progress", 0),
                    "can_seeding": live.get("can_seeding", False),
                    "is_seeding": live.get("is_seeding", False),
                    "auto_rechecked": h in self._auto_rechecked,
                })

        return {
            "success": True,
            "data": {
                "items": items,
                "total": len(items),
                "recheck_running": bool(self._is_recheck_running),
            },
        }

    def api_recheck_now(self) -> Dict[str, Any]:
        """立即执行一次校验检查并自动开始校验完成的辅种任务。"""
        if not self._recheck_torrents or not any(self._recheck_torrents.values()):
            return {"success": True, "message": "当前待校验队列为空", "data": self.api_recheck()["data"]}
        if self._is_recheck_running:
            return {"success": True, "message": "校验检查正在进行中，请稍候", "data": self.api_recheck()["data"]}
        self.check_recheck()
        data = self.api_recheck()["data"]
        return {"success": True, "message": f"已完成校验检查，当前队列剩余 {data['total']} 项", "data": data}

    def api_caches(
        self,
        cache_type: str = "retry",
        keyword: str = "",
        page: int = 1,
        page_size: int = 30,
    ) -> Dict[str, Any]:
        """分页查看各缓存桶内容，附带种子名、站点与失败原因元信息。"""
        page = max(1, int(page or 1))
        page_size = max(5, min(200, int(page_size or 30)))
        kw = str(keyword or "").strip().lower()
        ctype = str(cache_type or "retry").strip()
        counts = self._cache_counts()

        rows: List[Dict[str, Any]] = []
        if ctype in ("retry", "dead"):
            for info_hash, entry in self._permanent_error_caches.items():
                if not isinstance(entry, dict):
                    continue
                maxr = int(entry.get("max") or 0)
                tries = int(entry.get("tries") or 0)
                is_dead = maxr <= 0 or tries >= maxr
                if ctype == "dead" and not is_dead:
                    continue
                if ctype == "retry" and is_dead:
                    continue
                meta = self._cache_meta.get(info_hash) or {}
                last_ts = float(entry.get("last") or 0)
                next_retry_at = _ts_to_str(last_ts + self._retry_min_gap) if (not is_dead and last_ts) else ""
                rows.append({
                    "hash": info_hash,
                    "bucket": "dead" if is_dead else "retry",
                    "tries": tries,
                    "max": maxr,
                    "last_at": _ts_to_str(last_ts) or meta.get("updated_at") or "",
                    "next_retry_at": next_retry_at,
                    "torrent_name": meta.get("torrent_name") or "",
                    "site_name": meta.get("site_name") or "",
                    "target_downloader": meta.get("target_downloader") or "",
                    "error_brief": meta.get("error_brief") or "",
                    "error_reason": meta.get("error_reason") or "",
                    "details_url": meta.get("details_url") or "",
                })
        elif ctype == "temp_error":
            for info_hash in self._error_caches.keys():
                meta = self._cache_meta.get(info_hash) or {}
                rows.append({
                    "hash": info_hash,
                    "bucket": "temp_error",
                    "tries": 0,
                    "max": 0,
                    "last_at": meta.get("updated_at") or "",
                    "next_retry_at": "下一轮自动重试",
                    "torrent_name": meta.get("torrent_name") or "",
                    "site_name": meta.get("site_name") or "",
                    "target_downloader": meta.get("target_downloader") or "",
                    "error_brief": meta.get("error_brief") or "",
                    "error_reason": meta.get("error_reason") or "",
                    "details_url": meta.get("details_url") or "",
                })
        elif ctype == "success":
            for info_hash in reversed(list(self._success_caches.keys())):
                meta = self._cache_meta.get(info_hash) or {}
                rows.append({
                    "hash": info_hash,
                    "bucket": "success",
                    "tries": 0,
                    "max": 0,
                    "last_at": meta.get("updated_at") or "",
                    "next_retry_at": "",
                    "torrent_name": meta.get("torrent_name") or "",
                    "site_name": meta.get("site_name") or "",
                    "target_downloader": meta.get("target_downloader") or "",
                    "error_brief": "",
                    "error_reason": "",
                    "details_url": meta.get("details_url") or "",
                })

        if kw:
            rows = [
                r for r in rows
                if kw in " ".join(str(r.get(k) or "") for k in (
                    "hash", "torrent_name", "site_name", "target_downloader", "error_brief", "error_reason"
                )).lower()
            ]

        rows.sort(key=lambda r: str(r.get("last_at") or ""), reverse=True)
        total = len(rows)
        start = (page - 1) * page_size
        return {
            "success": True,
            "data": {
                "counts": counts,
                "items": rows[start:start + page_size],
                "total": total,
                "page": page,
                "page_size": page_size,
            },
        }

    def api_clear_cache(self, payload: Optional[Dict[str, Any]] = Body(default=None)) -> Dict[str, Any]:
        """按范围清空缓存或移除单个种子的缓存条目（用于重新尝试辅种）。"""
        body = payload if isinstance(payload, dict) else {}
        info_hash = str(body.get("info_hash") or "").strip()
        scope = str(body.get("scope") or "all").strip()

        if info_hash:
            removed = 0
            for cache in (self._permanent_error_caches, self._error_caches, self._success_caches):
                if info_hash in cache:
                    cache.pop(info_hash, None)
                    removed += 1
            self._save_all_caches()
            return {
                "success": True,
                "message": "已移出辅种缓存，下轮将重新尝试" if removed else "该种子当前不在缓存中",
                "data": {"counts": self._cache_counts(), "removed": removed},
            }

        removed = 0
        if scope == "success":
            removed = len(self._success_caches)
            self._success_caches = {}
        elif scope == "temp_error" or scope == "error":
            removed = len(self._error_caches)
            self._error_caches = {}
        elif scope == "retry":
            keys = [
                k for k, v in self._permanent_error_caches.items()
                if isinstance(v, dict) and int(v.get("max") or 0) > 0 and int(v.get("tries") or 0) < int(v.get("max") or 0)
            ]
            for k in keys:
                self._permanent_error_caches.pop(k, None)
            removed = len(keys)
        elif scope == "dead":
            keys = [
                k for k, v in self._permanent_error_caches.items()
                if not isinstance(v, dict) or int(v.get("max") or 0) <= 0 or int(v.get("tries") or 0) >= int(v.get("max") or 0)
            ]
            for k in keys:
                self._permanent_error_caches.pop(k, None)
            removed = len(keys)
        else:
            removed = (
                len(self._success_caches)
                + len(self._error_caches)
                + len(self._permanent_error_caches)
            )
            self._success_caches = {}
            self._error_caches = {}
            self._permanent_error_caches = {}
            self._cache_meta = {}

        self._save_all_caches()
        return {
            "success": True,
            "message": f"已清理 {removed} 条缓存",
            "data": {"counts": self._cache_counts(), "removed": removed},
        }

    def api_options(self) -> Dict[str, Any]:
        """返回配置弹窗所需的下载器与站点选项列表。"""
        downloader_options = []
        try:
            configs = DownloaderHelper().get_configs() or {}
            services = DownloaderHelper().get_services() or {}
            for name, conf in configs.items():
                svc = services.get(name)
                active = bool(svc and not svc.instance.is_inactive())
                downloader_options.append({
                    "title": name,
                    "value": name,
                    "type": getattr(conf, "type", "") or (svc.type if svc else ""),
                    "active": active,
                })
        except Exception as err:
            logger.debug(f"获取下载器选项失败：{err}")

        site_options = []
        try:
            for site in SiteOper().list_order_by_pri() or []:
                site_options.append({
                    "title": site.name,
                    "value": site.id,
                    "domain": StringUtils.get_url_domain(site.domain or site.url or ""),
                    "custom": False,
                })
        except Exception as err:
            logger.debug(f"获取内置站点选项失败：{err}")

        for cs in self.__custom_sites() or []:
            if not isinstance(cs, dict):
                continue
            site_options.append({
                "title": cs.get("name"),
                "value": cs.get("id"),
                "domain": StringUtils.get_url_domain(cs.get("domain") or cs.get("url") or ""),
                "custom": True,
            })

        return {
            "success": True,
            "data": {
                "downloaders": downloader_options,
                "sites": site_options,
            },
        }

    def api_run(self, payload: Optional[Dict[str, Any]] = Body(default=None)) -> Dict[str, Any]:
        """后台手动触发一轮辅种任务，可选在启动前清空全部缓存。"""
        body = payload if isinstance(payload, dict) else {}
        clear_cache = bool(body.get("clear_cache"))
        if not self._token:
            return {"success": False, "message": "请先在插件配置中填写 IYUU Token"}
        if not self._downloaders:
            return {"success": False, "message": "请先在插件配置中至少选择一个源下载器"}
        if self._is_seeding_running:
            return {"success": False, "message": "已有辅种任务正在运行中，请等待完成或先停止"}

        if clear_cache:
            self._success_caches = {}
            self._error_caches = {}
            self._permanent_error_caches = {}
            self._cache_meta = {}
            self._save_all_caches()

        if not self.iyuu_helper or self.iyuu_helper._token != self._token:
            self.iyuu_helper = IyuuHelper(token=self._token)

        self._event.clear()
        threading.Thread(
            target=self.auto_seed,
            kwargs={"trigger": "manual"},
            daemon=True,
        ).start()
        return {
            "success": True,
            "message": "已清空缓存并启动辅种任务" if clear_cache else "已启动 IYUU 自动辅种任务",
        }

    def api_stop(self) -> Dict[str, Any]:
        """向正在运行的辅种任务发送停止信号。"""
        if not self._is_seeding_running:
            return {"success": True, "message": "当前没有运行中的辅种任务"}
        self._event.set()
        self._set_run_state(phase_label="正在停止任务…")
        return {"success": True, "message": "已发送停止信号，当前步骤结束后将安全中止"}

    def api_unhold_site(self, payload: Optional[Dict[str, Any]] = Body(default=None)) -> Dict[str, Any]:
        """解除指定站点或全部站点的跨轮熔断、连续失败与冷却状态。"""
        body = payload if isinstance(payload, dict) else {}
        domain = StringUtils.get_url_domain(body.get("domain") or "") if body.get("domain") else ""
        if domain:
            self.__clear_site_failure(domain)
            self._site_down.discard(domain)
            self._site_down_reason.pop(domain, None)
            self._site_cooldown.pop(domain, None)
            self._site_healthy.pop(domain, None)
            self._update_site_status(domain, health="unknown", last_error="")
            self._persist_records(force=True)
            return {"success": True, "message": f"已解除站点 {domain} 的熔断与冷却状态"}

        self._site_fail_streak.clear()
        self._site_fail_rounds.clear()
        self._site_hold_until.clear()
        self._site_alerted.clear()
        self._site_down.clear()
        self._site_down_reason.clear()
        self._site_cooldown.clear()
        self._site_healthy.clear()
        with self._state_lock:
            for d in list(self._site_status.keys()):
                self._site_status[d]["fail_rounds"] = 0
                self._site_status[d]["hold_until"] = 0
                if self._site_status[d].get("health") in ("held", "down", "rate_limited"):
                    self._site_status[d]["health"] = "unknown"
        self._persist_records(force=True)
        return {"success": True, "message": "已解除全部站点的熔断与冷却状态"}

    def api_test_site(self, payload: Optional[Dict[str, Any]] = Body(default=None)) -> Dict[str, Any]:
        """手动测试指定站点连通性并更新诊断缓存。"""
        body = payload if isinstance(payload, dict) else {}
        raw_target = str(body.get("url") or body.get("domain") or "").strip()
        if not raw_target:
            return {"success": False, "message": "请提供站点域名或地址"}
        domain = StringUtils.get_url_domain(raw_target)
        # 清除缓存使本次必测
        self._site_healthy.pop(domain, None)
        site_info = {"url": raw_target if "://" in raw_target else f"https://{domain}", "domain": domain}
        ok = self.__site_healthy(site_info, domain)
        note = self._site_probe_note.get(domain) or ("连接成功" if ok else "测试未通过")
        if ok:
            self._site_down.discard(domain)
            self._site_down_reason.pop(domain, None)
            self._update_site_status(domain, health="ok", probe_note=note)
        else:
            self._update_site_status(domain, health="down", probe_note=note, last_error=note)
        self._persist_records(force=True)
        return {
            "success": bool(ok),
            "message": f"{domain}：{note}",
            "data": {"domain": domain, "healthy": bool(ok), "probe_note": note},
        }

    def api_test_iyuu(self, payload: Optional[Dict[str, Any]] = Body(default=None)) -> Dict[str, Any]:
        """测试 IYUU Token 连通性并返回本机站点的 IYUU 匹配概况。"""
        body = payload if isinstance(payload, dict) else {}
        token = str(body.get("token") or "").strip() or self._token
        if not token:
            return {"success": False, "message": "请先填写 IYUU Token"}

        helper = IyuuHelper(token=token)
        ok, msg, sites = helper.test_connection()
        if not ok:
            return {"success": False, "message": msg, "data": {"iyuu_sites": 0, "matched_sites": 0, "local_sites": 0}}

        # 若测试的是当前已保存令牌，顺便更新内存缓存
        if token == self._token and self.iyuu_helper:
            self.iyuu_helper._sites = sites
            self.iyuu_helper._sites_stale = False

        # 计算与本机站点匹配情况
        indexers = []
        try:
            indexers = SitesHelper().get_indexers() or []
        except Exception:
            indexers = []

        matched_count = 0
        for site in indexers:
            domains = {
                b for b in (self.__domain_body(site.get("domain")), self.__domain_body(site.get("url"))) if b
            }
            sname = str(site.get("name") or "").strip().lower()
            scompact = self.__compact(site.get("name"))
            matched = []
            for sid, meta in sites.items():
                meta_domains = {
                    b for b in (self.__domain_body(meta.get("base_url")), self.__domain_body(meta.get("site"))) if b
                }
                meta_name = str(meta.get("nickname") or "").strip().lower()
                meta_compact = self.__compact(meta.get("site"))
                if (domains and meta_domains and domains & meta_domains) \
                        or (sname and sname == meta_name) \
                        or (scompact and scompact == meta_compact):
                    matched.append(sid)
            if len(matched) == 1:
                matched_count += 1

        return {
            "success": True,
            "message": f"连接成功！IYUU 支持 {len(sites)} 个站点，匹配本机 {matched_count}/{len(indexers)} 个站点",
            "data": {
                "iyuu_sites": len(sites),
                "matched_sites": matched_count,
                "local_sites": len(indexers),
            },
        }

    # ------------------------------------------------------------------ #
    # 辅种缓存管理（完全保留 v2.36 重试与淘汰语义，存储落盘独立化）
    # ------------------------------------------------------------------ #

    def __persist_cache(self, force: bool = False) -> None:
        """缓存变更按节流即时落盘，运行中途被打断也不会把已记次数全部丢掉。"""
        if not getattr(self, "_config_loaded", False):
            # 未走 init_plugin 的实例（初始化前或单测里的裸实例）没有完整配置，跳过落盘
            return
        now = time.time()
        if not force and now - self._last_cache_save < self._cache_save_interval:
            return
        self._last_cache_save = now
        self._save_all_caches()

    def __load_seed_cache(self, raw) -> dict:
        """
        读入缓存，结构为 hash→{"expire": 到期时间, "tries": 已重试次数, "max": 次数上限, "last": 上次尝试时间}；
        expire 与 max 同为 0 表示永久不再请求，次数退避写入的条目 expire 恒为 0；
        __append_seed_cache 写出的简条目只有 expire 与 tries，同样按 expire 判断命中。

        旧版的 3 天退避条目按新规则从零计数，避免升级瞬间把退避中的种子直接判失效。
        """
        if not isinstance(raw, dict):
            return {}
        cache = {}
        for key, value in raw.items():
            if not isinstance(value, dict) or "expire" not in value:
                continue
            try:
                expire = float(value["expire"] or 0)
                tries = max(int(value.get("tries") or 0), 0)
                last = float(value.get("last") or 0)
            except (TypeError, ValueError):
                continue
            if "max" in value:
                try:
                    maxr = int(value["max"] or 0)
                except (TypeError, ValueError):
                    maxr = self._site_missing_max_retries
            elif expire == 0:
                # 旧格式的永久条目保持永久
                maxr, tries, last = 0, 0, 0.0
            else:
                maxr, tries, last = self._site_missing_max_retries, 0, 0.0
            cache[str(key)] = {"expire": expire, "tries": tries, "max": maxr, "last": last}
        return cache

    def __trim_seed_cache(self, cache: dict):
        """
        限制缓存条数，避免长期运行把配置缓存无限撑大。

        计数存在条目里，删除条目等于重置次数，所以只在超出上限时淘汰：
        先淘汰最早尝试过的退避条目，永久条目不参与，最后才按写入顺序淘汰。
        """
        if not cache:
            return
        overflow = len(cache) - self._seed_cache_max_items
        if overflow <= 0:
            return
        # 优先淘汰最早尝试过的退避条目，永久条目与旧格式条目不参与
        expiring = sorted(
            (float(entry.get("last") or 0), item)
            for item, entry in cache.items()
            if float(entry.get("last") or 0) > 0 and int(entry.get("max") or 1) > 0
        )
        for _, key in expiring[:overflow]:
            cache.pop(key, None)
        # 仍然超限时按写入顺序淘汰最早的，保证上限始终生效
        overflow = len(cache) - self._seed_cache_max_items
        if overflow > 0:
            for key in list(cache)[:overflow]:
                cache.pop(key, None)

    def __append_seed_cache(self, cache: dict, value: str):
        """
        写入本轮缓存，命中后本轮不再重复处理，跨轮清理由任务开始时的重置负责。

        :param cache: 目标缓存
        :param value: 种子 hash
        """
        if not value:
            return
        cache[value] = {"expire": 0.0, "tries": 0}
        self.__trim_seed_cache(cache)
        self.__persist_cache()

    @staticmethod
    def __cache_hit(cache: dict, value: str) -> bool:
        """判断缓存是否命中，过期条目视为未命中。"""
        if not value:
            return False
        entry = cache.get(value)
        if not entry:
            return False
        expire = entry.get("expire") or 0
        return not expire or expire > time.time()

    def __retry_blocked(self, info_hash: str) -> bool:
        """失败种子本轮是否跳过：已满次数、旧退避窗口未到，或距上次尝试不足最短间隔。"""
        entry = self._permanent_error_caches.get(info_hash)
        if not entry:
            return False
        try:
            maxr = int(entry.get("max") or 0)
            tries = int(entry.get("tries") or 0)
            last = float(entry.get("last") or 0)
            expire = float(entry.get("expire") or 0)
        except (TypeError, ValueError):
            return True
        if maxr <= 0:
            return True
        if expire and expire > time.time():
            # 旧版写入的绝对过期时间仍生效，过期后才按新规则重新计数
            return True
        if tries >= maxr:
            return True
        return bool(last) and time.time() - last < self._retry_min_gap

    def __write_retry(self, info_hash: str, tries: int, maxr: int) -> None:
        """写入失败重试条目：只记次数与上次尝试时间，不按绝对时间过期。"""
        if not info_hash:
            return
        self._permanent_error_caches[info_hash] = {
            "expire": 0.0, "tries": int(tries), "max": int(maxr), "last": time.time(),
        }
        self.__trim_seed_cache(self._permanent_error_caches)
        self.__persist_cache()

    def __register_seed_failure(
        self,
        info_hash: str,
        site_name: Optional[str],
        reason: str,
        domain: str = "",
        dead: bool = False,
        detail: str = "",
        context: str = "",
        site_based: bool = True,
        record_ctx: Optional[Dict[str, Any]] = None,
    ) -> None:
        """
        记录一次取种失败，只看状态码、站点连接测试结果与尝试次数，并同步输出结构化失败明细。

        :param info_hash: 目标种子 hash
        :param site_name: 站点名称，用于日志与通知
        :param reason: 宿主返回的失败原因，状态码从这里取，不被探测结果覆盖
        :param domain: 站点域名，用于站点可达性与整站停手
        :param dead: 调用方已确认该种子永远用不上（例如只回磁力链接）
        :param detail: 补充了站点原话的可读文案，只进日志与失败详情面板
        :param context: 定位用的目标 hash、站点种子 id 与脱敏链接，只进日志
        :param site_based: 失败是否来自站点取种；下载器自身原因不走站点判定
        :param record_ctx: 附加给前端明细面板的上下文信息
        """
        self.fail += 1
        reason = (reason or "未返回原因").strip() or "未返回原因"
        # 判定串始终带上原始原因：调用方若只传探测页文案，状态码护栏不能丢
        text = (detail or "").strip()
        if reason not in text:
            text = f"{reason} {text}".strip()
        name = site_name or "未知站点"
        # 通知只放短标签，站点整页文案留在日志与明细抽屉里
        brief = self.__reason_brief(text)
        self._failure_reasons.setdefault(brief, name)
        self._site_fail_counts[name] = int(self._site_fail_counts.get(name) or 0) + 1
        status = self.__torrent_status_code(reason)

        if domain:
            self._update_site_status(
                domain,
                name=name,
                inc_fail=1,
                last_fail_at=_now_str(),
                last_error=text[:160],
            )

        def emit_failure_record(outcome_status: str, tries: int = 0, maxr: int = 0) -> None:
            if not record_ctx:
                return
            self._append_seed_record({
                "id": uuid.uuid4().hex[:12],
                "run_id": self._current_run_id,
                "timestamp": _now_str(),
                "status": outcome_status,
                "torrent_name": record_ctx.get("torrent_name") or "",
                "source_hash": record_ctx.get("source_hash") or "",
                "target_hash": info_hash or "",
                "actual_hash": "",
                "site_name": name,
                "site_domain": domain,
                "site_id": record_ctx.get("site_id"),
                "torrent_id": record_ctx.get("torrent_id"),
                "details_url": record_ctx.get("details_url") or "",
                "source_downloader": record_ctx.get("source_downloader") or "",
                "target_downloader": record_ctx.get("target_downloader") or "",
                "downloader_type": record_ctx.get("downloader_type") or "",
                "save_path": record_ctx.get("save_path") or "",
                "category": record_ctx.get("category") or "",
                "tags": [],
                "size_bytes": int(record_ctx.get("size_bytes") or 0),
                "skip_verify": bool(self._skipverify),
                "auto_start": bool(self._auto_start),
                "recheck_state": "",
                "error_stage": record_ctx.get("error_stage") or ("downloader_add" if not site_based else "download_torrent"),
                "error_code": status,
                "error_brief": brief,
                "error_reason": self.__clean_reason(reason),
                "error_detail": self.__clean_reason(detail) if detail and detail != reason else "",
                "masked_url": record_ctx.get("masked_url") or "",
                "retry_tries": tries,
                "retry_max": maxr,
            })

        if dead:
            self.__mark_seed_dead(info_hash, f"{name} {brief}", context=context)
            emit_failure_record("fail_dead", tries=0, maxr=0)
            return

        # 站点自身连不上就不判种子：连不上的站点说明不了任何种子的存亡
        if site_based and domain:
            healthy = self.__dict__.get("_site_healthy", {}).get(domain)
            if healthy is not True:
                note = self.__dict__.get("_site_probe_note", {}).get(domain) or "无返回说明"
                self.__mark_site_down(domain, "server")
                self.__skip_round(info_hash, reason, name, context=context)
                self._update_site_status(domain, name=name, health="down", probe_note=note)
                logger.warning(f"{name} 站点连接测试未通过（{note}），"
                               f"本轮跳过该站剩余候选，不判失效 [{context}]")
                emit_failure_record("fail_temp")
                return

        if status in self._permanent_seed_error_codes:
            outcome, tries, maxr = self.__defer_seed(
                info_hash, reason, name, domain, context=context,
                max_retries=self._site_missing_max_retries
            )
            emit_failure_record(outcome, tries=tries, maxr=maxr)
            return

        if status == 429 or (status and 500 <= status <= 599):
            if status and 500 <= status <= 599:
                self.__note_site_failure(domain, site_wide=True)
            self.__skip_round(info_hash, reason, name, context=context)
            emit_failure_record("fail_temp")
            return

        if status in self._credential_status_codes:
            self.__skip_round(info_hash, reason, name, credential_hint=True, context=context)
            if domain:
                self.__mark_site_down(domain, "credential")
                self._credential_sites.add(name)
                self._update_site_status(domain, name=name, health="credential", last_error=f"HTTP {status} 取种被拒")
            logger.warning(f"{name} 取种被拒（HTTP {status}），本轮跳过该站剩余候选")
            emit_failure_record("fail_credential")
            return

        if self.__transient_error(text):
            self.__skip_round(info_hash, reason, name, context=context)
            emit_failure_record("fail_downloader" if not site_based else "fail_temp")
            return

        # 站点可访问却拿不到种子：首次判删，按次数复验，满次数判失效
        outcome, tries, maxr = self.__defer_seed(
            info_hash, reason, name, domain, context=context,
            max_retries=self._site_missing_max_retries
        )
        emit_failure_record(outcome, tries=tries, maxr=maxr)

    def __skip_round(self, info_hash: str, reason: str, name: str,
                     credential_hint: bool = False, context: str = "") -> None:
        """只在本轮跳过该种子，下一轮重新请求站点。"""
        self.__append_seed_cache(self._error_caches, info_hash)
        self.cached += 1
        hint = "，请检查站点 Cookie 与下载链接配置" if credential_hint else ""
        suffix = f" [{context}]" if context else ""
        logger.error(f"{name} 取种失败：{reason}（本轮跳过，下一轮重试{hint}）{suffix}")

    def __defer_seed(self, info_hash: str, reason: str, name: str, domain: str = "",
                     context: str = "", max_retries: Optional[int] = None) -> Tuple[str, int, int]:
        """
        站点可访问却拿不到种子：按次数退避，满次数判失效。

        :return: (记录状态 fail_retry/fail_dead, 当前次数, 次数上限)
        """
        entry = self._permanent_error_caches.get(info_hash) or {}
        if "max" in entry and int(entry.get("max") or 0) <= 0:
            # 已永久失效的不再被后续失败改写成退避条目
            return "fail_dead", 0, 0
        prev = int(entry.get("tries") or 0)
        limit = int(max_retries or self._site_missing_max_retries)
        tries = prev + 1
        if tries >= limit:
            self.__mark_seed_dead(info_hash, f"{name} 取种失败：{reason}（第 {tries}/{limit} 次）",
                                  context=context)
            return "fail_dead", tries, limit
        self.__write_retry(info_hash, tries, limit)
        self.cached += 1
        suffix = f" [{context}]" if context else ""
        logger.error(f"{name} 取种失败：{reason}（第 {tries}/{limit} 次，待复验）{suffix}")
        return "fail_retry", tries, limit

    def __transient_error(self, reason: str) -> bool:
        """判断是否为站点侧暂时异常：5xx 与传输层失败不代表种子失效。"""
        status = self.__torrent_status_code(reason)
        if status and 500 <= status <= 599:
            return True
        return any(marker in reason for marker in self._transient_markers)

    def __torrent_status_code(self, reason: str) -> Optional[int]:
        """取出宿主文案里的 HTTP 状态码，没有则返回 None。"""
        match = self._torrent_status_code_pattern.search(reason or "")
        return int(match.group(1)) if match else None

    @classmethod
    def __reason_brief(cls, text: str) -> str:
        """通知与样本用的短标签：优先只留状态码，其余压成一行短摘要。"""
        text = text or ""
        if cls._cf_challenge_reason in text:
            return cls._cf_challenge_reason
        match = cls._torrent_status_code_pattern.search(text)
        if not match:
            match = re.search(r"HTTP\s*(\d{3})", text)
        if match:
            return f"HTTP {match.group(1)}"
        short = re.sub(r"「[^」]*」", "", text)
        short = re.sub(r"\b(?:text|application)/[a-z0-9.+-]+", "", short, flags=re.I)
        short = re.sub(r"\s+", " ", short).strip()
        return short[:24] or "取种失败"

    def __credential_error(self, reason: str) -> bool:
        """判断是否为确定性的凭据或配置错误，重试前无法自行恢复。"""
        return any(marker in (reason or "") for marker in self._credential_error_markers)

    def __mark_seed_dead(self, info_hash: str, detail: str, context: str = "") -> None:
        """写入跨轮失效缓存，之后不再请求站点，只有清空缓存才会重新尝试。"""
        if not info_hash:
            return
        existing = self._permanent_error_caches.get(info_hash) or {}
        if "max" in existing and int(existing.get("max") or 0) <= 0:
            return
        self._error_caches.pop(info_hash, None)
        self._permanent_error_caches[info_hash] = {
            "expire": 0.0, "tries": 0, "max": 0, "last": time.time(),
        }
        self.__trim_seed_cache(self._permanent_error_caches)
        self.__persist_cache()
        self.dead += 1
        samples = self.__dict__.setdefault("_dead_samples", [])
        if len(samples) < 3:
            samples.append(detail[:40])
        suffix = f" [{context}]" if context else ""
        logger.error(f"{detail}，不再重试{suffix}")

    def __touch_site_round_limit(self, domain: str) -> bool:
        """累加该站本轮请求数并判断是否超上限；超限只跳过本轮剩余候选，不跨轮、不判死。"""
        if not domain or not self._site_round_limit:
            return False
        count = int(self._site_round_counts.get(domain) or 0) + 1
        self._site_round_counts[domain] = count
        return count > self._site_round_limit

    def __mark_rate_limited(self, domain: str, message: str = "") -> None:
        """记下站点流控的冷却截止时间。"""
        window = self._rate_limit_window
        matched = re.search(r"(\d+)\s*(?:秒|seconds?|s\b)", message or "", re.I)
        if matched:
            window = max(1, int(matched.group(1)))
        self._site_cooldown[domain] = time.time() + window
        self._update_site_status(domain, health="rate_limited", last_error=message or f"触发流控冷却 {window}s")

    def __site_cooldown_ready(self, domain: str) -> bool:
        """该站流控窗口是否已过；未过只跳过本轮，不原地等待。"""
        until = self._site_cooldown.get(domain)
        if not until:
            return True
        if until <= time.time():
            self._site_cooldown.pop(domain, None)
            return True
        return False

    def __note_site_failure(self, domain: str, site_wide: bool = False) -> None:
        """记录一次站点层面失败，连续达到上限才在本轮停手。"""
        if not domain or (domain in self._site_ok and not site_wide):
            return
        count = int(self._site_fail_streak.get(domain) or 0) + 1
        self._site_fail_streak[domain] = count
        if count < self._site_fail_streak_limit:
            logger.debug(f"{domain} 站点级失败累计 {count} 次，本轮继续尝试")
            return
        self.__mark_site_down(domain, "server")
        logger.warning(f"{domain} 站点级失败连续 {count} 次，本轮跳过该站剩余候选")

    def __mark_site_down(self, domain: str, category: str) -> None:
        """本轮停用该站并记下原因类别。"""
        if not domain:
            return
        reasons = self.__dict__.setdefault("_site_down_reason", {})
        self._site_down.add(domain)
        reasons.setdefault(domain, category)
        self._update_site_status(domain, health="credential" if category == "credential" else "down")

    def __site_held(self, domain: str) -> bool:
        """该站是否仍在跨轮熔断区间内；区间结束当轮自动放行。"""
        hold_until = self.__dict__.setdefault("_site_hold_until", {})
        until = hold_until.get(domain)
        if not until:
            return False
        if until > int(getattr(self, "_round_seq", 0)):
            return True
        hold_until.pop(domain, None)
        return False

    def __escalate_site_failures(self) -> None:
        """按连续失败轮数给站点加熔断，别让坏站点每轮都撞一次。"""
        fail_rounds = self.__dict__.setdefault("_site_fail_rounds", {})
        hold_until = self.__dict__.setdefault("_site_hold_until", {})
        alerted = self.__dict__.setdefault("_site_alerted", set())
        notices = self.__dict__.setdefault("_hold_notices", [])
        for domain in sorted(self._site_down):
            if self._site_down_reason.get(domain, "credential") not in ("credential", "server", "block"):
                continue
            rounds = int(fail_rounds.get(domain) or 0) + 1
            fail_rounds[domain] = rounds
            if rounds < self._site_hold_after_rounds:
                self._update_site_status(domain)
                continue
            hold = min(1 << (rounds - self._site_hold_after_rounds), self._site_hold_skip_max)
            hold_until[domain] = int(getattr(self, "_round_seq", 0)) + hold + 1
            self._update_site_status(domain, health="held")
            if domain in alerted:
                continue
            alerted.add(domain)
            notices.append(f"{domain}（连续 {rounds} 轮，跳过后续 {hold} 轮）")
        if notices:
            logger.warning("站点连续失败已暂停请求：" + "、".join(notices))

    def __clear_site_failure(self, domain: str) -> None:
        """该站成功取种后清零连续失败计数与熔断区间。"""
        if domain:
            self._site_fail_streak.pop(domain, None)
            self.__dict__.setdefault("_site_fail_rounds", {}).pop(domain, None)
            self.__dict__.setdefault("_site_hold_until", {}).pop(domain, None)
            self.__dict__.setdefault("_site_alerted", set()).discard(domain)

    def __probe_failure_reason(self, url: Optional[str], site: dict,
                               use_cookie: bool, fallback: str = "") -> str:
        """失败后按同一地址再取一次响应前缀，把站点原话变成可读原因。"""
        if not self._probe_reason or not url:
            return fallback
        try:
            request = RequestUtils(cookies=site.get("cookie") if use_cookie else None,
                                   ua=self.__site_ua(site),
                                   timeout=self._probe_timeout,
                                   proxies=settings.PROXY if site.get("proxy") else None)
            status, content_type, body = self.__read_head(request, url)
        except Exception:
            return fallback
        if not status:
            return fallback
        head = f"HTTP {status}" + (f" {content_type}" if content_type else "")
        body = self.__sanitize_reason(body)
        return f"{head}「{body}」" if body else head

    def __read_head(self, request: RequestUtils, url: str) -> Tuple[int, str, str]:
        """流式读响应前缀，避免站点返回超大页面时白读整个正文。"""
        stream = getattr(request, "get_stream", None)
        if not stream:
            res = request.get_res(url)
            if not res:
                return 0, "", ""
            content_type = (res.headers.get("Content-Type") or "").split(";")[0].strip()
            return res.status_code, content_type, (res.text or "")[:self._probe_bytes]
        with stream(url) as res:
            if res is None:
                return 0, "", ""
            iterator = (res.iter_bytes() if hasattr(res, "iter_bytes")
                        else res.iter_content(chunk_size=2048))
            chunks, size = [], 0
            for chunk in iterator:
                if not chunk:
                    continue
                chunks.append(chunk)
                size += len(chunk)
                if size >= self._probe_bytes:
                    break
            content_type = (res.headers.get("Content-Type") or "").split(";")[0].strip()
            return res.status_code, content_type, b"".join(chunks).decode("utf-8", "ignore")

    @classmethod
    def __sanitize_reason(cls, text: str) -> str:
        """取正文里最像原因的一段并脱敏：JSON message 优先，其次错误关键词附近。"""
        text = text or ""
        if cls._cf_challenge_pattern.search(text):
            return cls._cf_challenge_reason
        message = re.search(r'"(?:message|msg|error)"\s*:\s*"([^"]{1,200})"', text, flags=re.I)
        if message:
            return cls.__clean_reason(message.group(1))
        text = re.sub(r"<script.*?</script>|<style.*?</style>|<!--.*?-->", " ", text,
                      flags=re.S | re.I)
        text = re.sub(r"\s+", " ", re.sub(r"<[^>]+>", " ", text)).strip()
        hint = cls._reason_hint_pattern.search(text)
        if hint:
            return cls.__clean_reason(text[max(0, hint.start() - 10):][:cls._probe_max_chars])
        return cls.__clean_reason(text)

    @classmethod
    def __clean_reason(cls, text: str) -> str:
        """抹掉链接里的凭证与长 hash，再按展示长度截断。"""
        text = re.sub(r"(?i)(passkey|torrent_pass|authkey|downhash|sign|credential|apikey|api_key|token|rsskey)=[^&\s\"'<>]+",
                      r"\1=<redacted>", text or "")
        text = re.sub(r"[0-9a-fA-F]{32,40}", "<redacted>", text)
        return text[:cls._probe_max_chars]

    @classmethod
    def __mask_link(cls, url: str) -> str:
        """只留路径与查询串、凭据值抹掉：能看出种子 id 是否为空，又不带出主机与凭证。"""
        masked = re.sub(
            r"(?i)((?:passkey|torrent_pass|authkey|downhash|sign|credential|rsskey|uid"
            r"|token|apikey|api_key|auth|key)=)[^&\s\"']*",
            r"\1<masked>", url or "")
        masked = re.sub(r"(?i)^(?:https?:)?//[^/]+", "", masked)
        return masked[:180]

    @classmethod
    def __failure_context(cls, seed: dict, url: str = "") -> str:
        """取种失败日志的定位信息：目标 hash、站点种子 id 与脱敏后的请求链接。"""
        parts = []
        if seed.get("info_hash"):
            parts.append(f"target={seed.get('info_hash')}")
        if seed.get("torrent_id"):
            parts.append(f"tid={seed.get('torrent_id')}")
        if url:
            parts.append(f"url={cls.__mask_link(url)}")
        return " ".join(parts)

    def __skip(self, reason: str) -> None:
        """跳过一条候选并按原因归类，通知按实际分布输出而不是固定文案。"""
        self.skipped += 1
        reasons = self.__dict__.setdefault("_skip_reasons", {})
        reasons[reason] = int(reasons.get(reason) or 0) + 1

    @classmethod
    def __probe_worthwhile(cls, reason: str) -> bool:
        """宿主已给出确定结论或网络层失败时不再多打一次请求。"""
        text = (reason or "").lower()
        match = cls._torrent_status_code_pattern.search(text)
        if match and (int(match.group(1)) in cls._credential_status_codes or int(match.group(1)) >= 500):
            return False
        return not any(marker in text for marker in
                       ("无法打开链接", "connection", "timeout", "超时", "info_hash 不一致",
                        "站点限流", "站点流控"))

    @classmethod
    def __maybe_decompress(cls, raw: bytes) -> bytes:
        """按魔数解压 body 级压缩，最多两层；解不开原样返回。"""
        for _ in range(2):
            head = raw[:4]
            try:
                if head[:2] == b"\x1f\x8b":
                    raw = gzip.decompress(raw)
                elif head[:3] == b"BZh":
                    raw = bz2.decompress(raw)
                elif head == b"\x28\xb5\x2f\xfd":
                    import zstandard
                    raw = zstandard.ZstdDecompressor().decompress(raw, max_output_size=64 << 20)
                else:
                    break
            except Exception:
                break
        return raw

    @classmethod
    def __looks_like_error_page(cls, raw: bytes) -> bool:
        """明显是网页、JSON 或空响应时才判定站点没给种子。"""
        data = cls.__maybe_decompress(raw or b"")
        if not data:
            return True
        head = data[:4096].lstrip().lower()
        return head.startswith((b"<!doctype", b"<html", b"<?xml", b"{", b"["))

    def __refetch_torrent(self, url: str, site: dict, use_cookie: bool) -> Optional[bytes]:
        """宿主解析失败后按同一地址重取一次完整内容，用于区分错误页与可解析内容。"""
        if not url:
            return None
        try:
            request = RequestUtils(cookies=site.get("cookie") if use_cookie else None,
                                   ua=self.__site_ua(site), timeout=self._probe_timeout,
                                   proxies=settings.PROXY if site.get("proxy") else None)
            res = request.get_res(url)
            if not res or res.status_code != 200:
                return None
            return (res.content or b"")[:self._refetch_max_bytes] or None
        except Exception:
            return None

    def __site_healthy(self, site: dict, domain: str) -> Optional[bool]:
        """站点自身连接测试，含 API 站专属接口；每站每轮只测一次。"""
        cache = self.__dict__.setdefault("_site_healthy", {})
        if domain in cache:
            return cache[domain]
        notes = self.__dict__.setdefault("_site_probe_note", {})
        ok: Optional[bool] = None
        url = (site.get("url") or site.get("domain") or "").strip()
        if url:
            try:
                from app.chain.site import SiteChain
            except Exception as exc:
                notes[domain] = f"导入失败 {type(exc).__name__}"
                logger.debug(f"{domain} 站点连接测试不可用：{type(exc).__name__}")
                SiteChain = None
            for attempt in range(2 if SiteChain else 0):
                try:
                    status, message = SiteChain().test(url)
                    ok = bool(status)
                    notes[domain] = (str(message or "").strip() or "无返回说明")[:80]
                    break
                except Exception as exc:
                    notes[domain] = f"{type(exc).__name__}: {exc}"[:80]
                    if attempt == 0:
                        logger.debug(f"{domain} 站点连接测试异常，重试一次：{type(exc).__name__}")
            if ok is None:
                logger.debug(f"{domain} 站点连接测试无法给出结果：{notes.get(domain)}")
        cache[domain] = ok
        return ok

    def __precheck_sites(self, seed_list: dict) -> None:
        """批前站点连通性预检：本批涉及的站点各测一次，不可达的整站本轮跳过。"""
        if not seed_list:
            return
        sites_helper = SitesHelper()
        pending: dict = {}
        for seed_info in seed_list.values():
            if not seed_info:
                continue
            items = seed_info.get("torrent")
            if not isinstance(items, list):
                items = [items]
            for seed in items:
                if not isinstance(seed, dict):
                    continue
                site_url, _ = self.iyuu_helper.get_torrent_url(seed.get("sid"))
                if not site_url:
                    continue
                domain = StringUtils.get_url_domain(site_url)
                if (not domain or domain in pending or domain in self._site_healthy
                        or domain in self._site_down or self.__site_held(domain)):
                    continue
                site_info = sites_helper.get_indexer(domain)
                if not site_info or not site_info.get("url"):
                    site_info = self.__get_site_by_iyuu(seed.get("sid"), sites_helper)
                    if site_info and site_info.get("url"):
                        domain = StringUtils.get_url_domain(
                            site_info.get("domain") or site_info.get("url"))
                if not site_info or not site_info.get("url"):
                    continue
                if self._sites and site_info.get("id") not in self._sites:
                    continue
                pending[domain] = site_info
        if not pending:
            return
        down_notices = self.__dict__.setdefault("_precheck_down", set())
        new_down: set = set()
        self._set_run_state(phase="prechecking", phase_label=f"站点连通性预检（{len(pending)} 站）")
        if self.__dict__.get("_precheck_announced"):
            logger.debug(f"站点连通性预检：新增 {len(pending)} 个站点 ...")
        else:
            self._precheck_announced = True
            logger.info(f"站点连通性预检：{len(pending)} 个站点 ...")
        for domain, site_info in pending.items():
            if self._event.is_set():
                return
            name = site_info.get("name") or domain
            if self.__site_held(domain) or domain in self._site_down:
                continue
            if self.__site_healthy(site_info, domain) is not True:
                note = self.__dict__.get("_site_probe_note", {}).get(domain) or "无返回说明"
                self.__mark_site_down(domain, "server")
                self._update_site_status(domain, name=name, health="down", probe_note=note, last_error=note)
                down_notices.add(name)
                new_down.add(name)
                logger.warning(f"{name} 预检未通过（{note}），本轮跳过该站全部种子")
            else:
                note = self.__dict__.get("_site_probe_note", {}).get(domain) or "连通正常"
                self._update_site_status(domain, name=name, health="ok", probe_note=note)
        if new_down:
            logger.info(f"预检完成：{len(new_down)} 站不可达，已整站跳过")

    # ------------------------------------------------------------------ #
    # 辅种核心执行流程
    # ------------------------------------------------------------------ #

    def auto_seed(self, trigger: str = "cron", progress_callback: Optional[Any] = None):
        """
        开始执行一轮 IYUU 自动辅种任务。

        :param trigger: 触发来源（cron / manual / onlyonce）
        :param progress_callback: MoviePilot NEO 定时任务可选进度回调
        """
        def _report_progress(value: float, text: str) -> None:
            if callable(progress_callback):
                try:
                    progress_callback(value=value, text=text)
                except Exception:
                    pass

        if not self._run_lock.acquire(blocking=False):
            logger.info("已有辅种任务正在运行，本次触发已跳过")
            return

        started_ts = time.time()
        started_at = _now_str()
        run_id = f"run_{int(started_ts)}_{uuid.uuid4().hex[:6]}"
        self._current_run_id = run_id
        self._current_run_downloaders = {}
        self._is_seeding_running = True
        stopped_by_user = False
        run_error = ""
        scanned_total = 0
        eligible_total = 0

        try:
            if not self.iyuu_helper and self._token:
                self.iyuu_helper = IyuuHelper(token=self._token)
            if not self.iyuu_helper:
                logger.warning("未配置 IYUU Token，跳过本轮辅种")
                return
            services = self.service_infos
            if not services:
                return

            self._set_run_state(
                running=True,
                phase="scanning",
                phase_label="初始化辅种任务",
                trigger=trigger,
                run_id=run_id,
                started_at=started_at,
                current_downloader="",
                target_downloader=self._auto_downloader or "",
                scanned_torrents=0,
                eligible_torrents=0,
                processed_batches=0,
                total_batches=0,
                message="",
            )

            logger.info("开始辅种任务 ...")
            _report_progress(5, "初始化 IYUU 站点清单…")
            # 站点清单每次任务重拉，IYUU 更新站点地址后无需重载插件
            self.iyuu_helper.reset_sites()
            # 只上报本机已配置的站点，未维护的站点即便上报也取不到种
            self.iyuu_helper.set_report_sids(self.__report_sids())
            # 端点失败与 rsskey 缓存只在单次任务内有效，避免一次失败固化为长期失败
            self._api_bases = {key: value for key, value in self._api_bases.items() if isinstance(value, str)}
            self._rss_keys = {}
            # 暂态失败同样每轮重开，站点恢复后就能重试；确认失效的种子仍留在永久桶
            self._error_caches = {}
            self._iyuu_aborted = False
            self._abort_reason = None
            # 可恢复失败容忍次数每轮清零，避免跨轮累积到直接中止
            self._iyuu_soft_fails = 0
            self._skip_reasons = {}
            self._site_round_counts = {}
            self._site_cooldown = {}
            # 站点连接测试结果按轮缓存，每站每轮最多测一次
            self._site_healthy = {}
            self._site_probe_note = {}
            self._precheck_down = set()
            self._precheck_announced = False
            self._site_down = set()
            self._site_down_reason = {}
            self._dead_samples = []
            self._hold_notices = []
            self.__dict__.setdefault("_site_fail_rounds", {})
            self.__dict__.setdefault("_site_hold_until", {})
            self.__dict__.setdefault("_site_alerted", set())
            self._round_seq = int(getattr(self, "_round_seq", 0)) + 1
            self._site_fail_streak = {}
            self._site_ok = set()
            self._credential_sites = set()
            self._failure_reasons = {}
            self._site_fail_counts = {}

            # 计数器初始化
            self.total = 0
            self.realtotal = 0
            self.success = 0
            self.exist = 0
            self.fail = 0
            self.cached = 0
            self.dead = 0
            self.skipped = 0

            # 扫描下载器辅种
            for service in services.values():
                if self._event.is_set():
                    stopped_by_user = True
                    logger.info("辅种服务收到停止信号，退出本轮任务")
                    break
                if self._iyuu_aborted:
                    logger.warning("IYUU 接口异常，剩余下载器本轮跳过 ...")
                    break

                downloader = service.name
                downloader_obj = service.instance
                target_dl_name = self._auto_downloader or downloader
                dl_stat = {
                    "name": downloader,
                    "type": service.type,
                    "target_downloader": target_dl_name,
                    "scanned": 0,
                    "eligible": 0,
                    "success": 0,
                    "exist": 0,
                    "fail": 0,
                    "skipped": 0,
                }
                self._current_run_downloaders[downloader] = dl_stat

                self._set_run_state(
                    phase="scanning",
                    phase_label=f"扫描下载器 {downloader}",
                    current_downloader=downloader,
                    target_downloader=target_dl_name,
                )
                _report_progress(15, f"扫描下载器 {downloader}…")
                logger.info(f"开始扫描下载器 {downloader} ...")

                # 获取下载器中已完成的种子
                torrents = downloader_obj.get_completed_torrents()
                if torrents:
                    logger.info(f"下载器 {downloader} 已完成种子数：{len(torrents)}")
                    dl_stat["scanned"] = len(torrents)
                    scanned_total += len(torrents)
                    self._set_run_state(scanned_torrents=scanned_total)
                else:
                    logger.info(f"下载器 {downloader} 没有已完成种子")
                    continue

                hash_strs = []
                # 当前下载器中所有已完成种子
                completed_hashes_downloader = set()
                for torrent in torrents:
                    if self._event.is_set():
                        stopped_by_user = True
                        logger.info("辅种服务停止")
                        break
                    # 获取种子 hash
                    hash_str = self.__get_hash(torrent=torrent, dl_type=service.type)
                    completed_hashes_downloader.add(hash_str)
                    # 记录种子名称与体积，供 API 换证与前端展示
                    torrent_name = self.__get_torrent_name(torrent=torrent, dl_type=service.type)
                    size_bytes = self.__get_torrent_size(torrent=torrent, dl_type=service.type)
                    if hash_str and torrent_name:
                        self._hash_names[hash_str] = torrent_name
                    if hash_str and size_bytes:
                        self._hash_sizes[hash_str] = int(size_bytes)

                    if self.__cache_hit(self._error_caches, hash_str) \
                            or self.__retry_blocked(hash_str):
                        logger.info(f"种子 {hash_str} 辅种失败且暂不重试，跳过 ...")
                        continue
                    save_path = self.__get_save_path(torrent=torrent, dl_type=service.type)

                    if self._nopaths and save_path:
                        nopath_skip = False
                        for nopath in self._nopaths.split("\n"):
                            nopath = nopath.strip()
                            if nopath and os.path.normpath(save_path).startswith(os.path.normpath(nopath)):
                                logger.info(f"种子 {hash_str} 保存路径 {save_path} 不需要辅种，跳过 ...")
                                nopath_skip = True
                                break
                        if nopath_skip:
                            continue

                    # 获取种子标签
                    torrent_labels = self.__get_label(torrent=torrent, dl_type=service.type)
                    if torrent_labels and self._nolabels:
                        is_skip = False
                        for label in self._nolabels.split(","):
                            label = label.strip()
                            if label and label in torrent_labels:
                                logger.info(f"种子 {hash_str} 含有不辅种标签 {label}，跳过 ...")
                                is_skip = True
                                break
                        if is_skip:
                            continue

                    # 体积排除辅种
                    torrent_size = float(size_bytes or 0) / 1024 / 1024 / 1024
                    if self._size and torrent_size < self._size:
                        logger.info(f"种子 {hash_str} 大小:{torrent_size:.2f}GB，小于设定 {self._size}GB，跳过 ...")
                        continue

                    # 拆包种子排除辅种：availability 是网络侧副本数，孤本常年为 0，不能用来判本地完整性
                    if service.type == "qbittorrent":
                        t_total = getattr(torrent, "total_size", None) if not isinstance(torrent, dict) else torrent.get("total_size")
                        t_comp = getattr(torrent, "completed", None) if not isinstance(torrent, dict) else torrent.get("completed")
                        if t_total is not None and t_comp is not None and t_total != t_comp:
                            logger.info(f"种子 {hash_str} 完成字节数与总体积不一致，跳过 ...")
                            continue

                    category = self.__get_category(torrent=torrent, dl_type=service.type) if self._auto_category else None
                    hash_strs.append({
                        "hash": hash_str,
                        "save_path": save_path,
                        "category": category or self._categoryafterseed,
                        "name": torrent_name,
                        "size_bytes": int(size_bytes or 0),
                    })

                if stopped_by_user:
                    break

                dl_stat["eligible"] = len(hash_strs)
                eligible_total += len(hash_strs)
                self._set_run_state(eligible_torrents=eligible_total)

                if hash_strs:
                    # 失败过的排到队尾，限额小的站点也能先轮到新种子，避免同一批永远占前面
                    hash_strs.sort(key=lambda item: 1 if self._permanent_error_caches.get(item["hash"]) else 0)
                    logger.info(f"总共需要辅种的种子数：{len(hash_strs)}")
                    # 分组处理，减少 IYUU API 请求次数
                    chunk_size = 200
                    total_batches = (len(hash_strs) + chunk_size - 1) // chunk_size
                    self._set_run_state(processed_batches=0, total_batches=total_batches)
                    for batch_idx, i in enumerate(range(0, len(hash_strs), chunk_size), start=1):
                        if self._event.is_set():
                            stopped_by_user = True
                            break
                        if self._iyuu_aborted:
                            logger.warning(f"IYUU 接口异常，{downloader} 剩余批次本轮跳过 ...")
                            break
                        self._set_run_state(
                            phase="querying",
                            phase_label=f"查询 IYUU（{downloader} 第 {batch_idx}/{total_batches} 批）",
                            processed_batches=batch_idx - 1,
                        )
                        before_s, before_e, before_f, before_sk = self.success, self.exist, self.fail, self.skipped
                        chunk = hash_strs[i:i + chunk_size]
                        self.__seed_torrents(
                            hash_strs=chunk,
                            service=service,
                            completed_hashes_downloader=completed_hashes_downloader,
                        )
                        dl_stat["success"] += self.success - before_s
                        dl_stat["exist"] += self.exist - before_e
                        dl_stat["fail"] += self.fail - before_f
                        dl_stat["skipped"] += self.skipped - before_sk
                        self._set_run_state(processed_batches=batch_idx)

                    if stopped_by_user or self._iyuu_aborted:
                        break
                    # 触发校验检查
                    logger.info(f"下载器 {downloader} 辅种全部完成。")
                    self._set_run_state(phase="rechecking", phase_label=f"检查 {target_dl_name} 校验队列")
                    self.check_recheck()
                else:
                    logger.info("没有需要辅种的种子")

            # 轮末结算站点级失败，给出跨轮熔断
            self.__escalate_site_failures()
            # 保存缓存与遥测数据
            self.__persist_cache(force=True)
            self._persist_records(force=True)
            # 发送消息
            result = self.__build_result_message()
            if result:
                self.post_message(mtype=NotificationType.SiteMessage, title=result[0], text=result[1])
            _report_progress(100, f"辅种完成：成功 {self.success}，失败 {self.fail}，已存在 {self.exist}")
            logger.info("辅种任务执行完成")
        except Exception as exc:
            run_error = f"{type(exc).__name__}: {exc}"
            logger.error(f"辅种任务执行异常：{run_error}")
        finally:
            finished_at = _now_str()
            duration_sec = round(max(0.0, time.time() - started_ts), 1)
            run_status = "error" if run_error else ("stopped" if stopped_by_user else ("aborted" if self._iyuu_aborted else "completed"))
            abort_messages = {
                "empty": "IYUU 未返回可辅种数据或无权限（官方语义视为错误）",
                "auth": "IYUU 鉴权失败，请检查 IYUU 令牌",
                "api": "IYUU 接口异常",
                "soft": "IYUU 接口连续抖动超过容忍次数（2 次）",
            }
            run_entry = {
                "run_id": run_id,
                "round_seq": int(getattr(self, "_round_seq", 0)),
                "trigger": trigger,
                "status": run_status,
                "started_at": started_at,
                "finished_at": finished_at,
                "duration_sec": duration_sec,
                "abort_reason": self._abort_reason or "",
                "abort_message": run_error or abort_messages.get(self._abort_reason or "", ""),
                "iyuu_soft_fails": int(getattr(self, "_iyuu_soft_fails", 0)),
                "counts": {
                    "scanned": scanned_total,
                    "eligible": eligible_total,
                    "total": self.total,
                    "realtotal": self.realtotal,
                    "success": self.success,
                    "exist": self.exist,
                    "fail": self.fail,
                    "cached": self.cached,
                    "dead": self.dead,
                    "skipped": self.skipped,
                },
                "downloaders": list(self._current_run_downloaders.values()),
                "skip_reasons": dict(self._skip_reasons or {}),
                "site_fail_counts": dict(self._site_fail_counts or {}),
                "failure_reasons": [{"reason": r, "site": s} for r, s in list((self._failure_reasons or {}).items())[:8]],
                "precheck_down": sorted(self._precheck_down or []),
                "credential_sites": sorted(self._credential_sites or []),
                "hold_notices": list(getattr(self, "_hold_notices", []) or []),
            }
            with self._state_lock:
                self._run_history.insert(0, run_entry)
                if len(self._run_history) > MAX_RUN_HISTORY:
                    self._run_history = self._run_history[:MAX_RUN_HISTORY]
                self._run_state = self._idle_run_state()
            self._persist_run_history()
            self._persist_records(force=True)
            self._event.clear()
            self._is_seeding_running = False
            self._run_lock.release()

    def __build_result_message(self) -> Optional[Tuple[str, str]]:
        """组装轮末通知文案：返回 (标题, 正文)，无需发送时返回 None。"""
        if not self._notify:
            return None
        # 全站预检未通过时没有任何取种结果，仍要发一条，否则整轮静默看起来像没运行
        if not (self.success or self.fail or self._iyuu_aborted or self._precheck_down
                or getattr(self, "_iyuu_soft_fails", 0)):
            return None
        title = "【IYUU自动辅种任务中止】" if self._iyuu_aborted else "【IYUU自动辅种任务完成】"
        text = (f"服务器返回可辅种总数：{self.total}\n"
                f"实际可辅种数：{self.realtotal}\n"
                f"已存在：{self.exist}\n"
                f"成功：{self.success}\n"
                f"失败：{self.fail}（其中 {self.dead} 条判定失效，"
                f"{self.cached} 条待重试）")
        if self.skipped:
            reasons = self.__dict__.get("_skip_reasons") or {}
            detail = "、".join(f"{name} {count}" for name, count in
                               sorted(reasons.items(), key=lambda item: -item[1]))
            text += f"\n跳过：{self.skipped} 条" + (f"（{detail}）" if detail else "")
        if getattr(self, "_precheck_down", None):
            names = "、".join(sorted(self._precheck_down))
            text += f"\n站点连通性预检未通过：{names}（本轮跳过该站）"
        if self._credential_sites:
            names = "、".join(sorted(self._credential_sites))
            text += f"\n站点取种被拒或链接获取失败：{names}（请检查站点 Cookie、apikey 与下载链接配置）"
        if self._iyuu_aborted:
            reasons = {
                "empty": "本轮 IYUU 未返回可辅种数据或无权限（官方语义视为错误），下一轮重试；"
                         "账号确实没有可辅种数据可忽略本条，否则请检查站点绑定与上报范围",
                "auth": "本轮因 IYUU 鉴权失败中止，请检查插件内的 IYUU 令牌",
                "api": "本轮因 IYUU 接口异常中止，下一轮会重试",
                "soft": "本轮因 IYUU 接口连续抖动超过容忍次数（2 次）中止，下一轮会重试",
            }
            text += "\n" + reasons.get(self._abort_reason, reasons["api"])
        elif getattr(self, "_iyuu_soft_fails", 0):
            text += f"\nIYUU 接口抖动 {self._iyuu_soft_fails} 次，已跳过对应批次，本轮其余批次继续"
        if self._site_fail_counts:
            items = sorted(self._site_fail_counts.items(), key=lambda item: -item[1])
            text += "\n失败站点分布：" + "、".join(f"{name} {count}" for name, count in items)
        if self._failure_reasons:
            samples = list(self._failure_reasons.items())[:3]
            text += "\n失败原因示例：" + "、".join(f"{reason}（{name}）"
                                            for reason, name in samples)
        if getattr(self, "_dead_samples", None):
            text += "\n判定失效示例：" + "；".join(self._dead_samples)
        if getattr(self, "_hold_notices", None):
            text += "\n站点连续失败已暂停请求：" + "、".join(self._hold_notices)
        return title, text

    def check_recheck(self):
        """定时检查下载器中种子是否校验完成，校验完成且完整的自动开始辅种。"""
        if not self._recheck_torrents:
            return
        if self._is_recheck_running:
            return
        self._is_recheck_running = True
        try:
            auto_service = self.auto_service_info if self._auto_downloader else None
            if auto_service:
                self.check_recheck_service(auto_service)
                return
            services = self.service_infos
            if not services:
                return
            for service in services.values():
                self.check_recheck_service(service)
        finally:
            self._is_recheck_running = False

    def check_recheck_service(self, service: ServiceInfo):
        """检查指定下载器中种子是否校验完成，校验完成且完整的自动开始辅种。"""
        downloader = service.name
        downloader_obj = service.instance
        recheck_torrents = self._recheck_torrents.get(downloader) or []
        if not recheck_torrents:
            return
        logger.info(f"开始检查下载器 {downloader} 的校验任务 ...")
        torrents, _ = downloader_obj.get_torrents(ids=recheck_torrents)
        if torrents:
            can_seeding_torrents = []
            already_seeding_torrents = []
            need_recheck_torrents = []
            for torrent in torrents:
                hash_str = self.__get_hash(torrent=torrent, dl_type=service.type)
                if self.__can_seeding(torrent=torrent, dl_type=service.type):
                    can_seeding_torrents.append(hash_str)
                elif self.__is_seeding(torrent=torrent, dl_type=service.type):
                    already_seeding_torrents.append(hash_str)
                elif (service.type == "qbittorrent"
                      and torrent.get("state") in ("stoppedDL", "pausedDL")
                      and not torrent.get("progress")
                      and hash_str not in self._auto_rechecked):
                    need_recheck_torrents.append(hash_str)
            if can_seeding_torrents:
                logger.info(f"共 {len(can_seeding_torrents)} 个任务校验完成，开始辅种 ...")
                downloader_obj.start_torrents(ids=can_seeding_torrents)
            if can_seeding_torrents or already_seeding_torrents:
                finished = list(set(can_seeding_torrents) | set(already_seeding_torrents))
                self._recheck_torrents[downloader] = list(
                    set(recheck_torrents).difference(set(finished))
                )
                self._update_record_recheck_state(finished, "seeding")
            if need_recheck_torrents and hasattr(downloader_obj, "recheck_torrents"):
                logger.info(f"共 {len(need_recheck_torrents)} 个任务未校验，自动补发校验 ...")
                self._auto_rechecked.update(need_recheck_torrents)
                downloader_obj.recheck_torrents(ids=need_recheck_torrents)
                self._update_record_recheck_state(need_recheck_torrents, "rechecking")
        elif torrents is None:
            logger.info(f"下载器 {downloader} 查询校验任务失败，将在下次继续查询 ...")
            return
        else:
            logger.info(f"下载器 {downloader} 中没有需要检查的校验任务，清空待处理列表 ...")
            self._recheck_torrents[downloader] = []

    def __iyuu_recoverable(self, code: Optional[Union[int, str]], msg: Optional[str]) -> bool:
        """判断 IYUU 接口失败是否属于可恢复抖动。"""
        text = str(msg or "")
        recoverable = (code == 400 and "时间戳" in text) \
            or (code is None and "未获取到返回信息" in text)
        if not recoverable:
            return False
        fails = int(getattr(self, "_iyuu_soft_fails", 0)) + 1
        self._iyuu_soft_fails = fails
        if fails > 2:
            return False
        logger.warning(f"IYUU 接口临时失败（本轮第 {fails} 次），本批跳过，下一批继续：{text}")
        return True

    def __seed_torrents(self, hash_strs: list, service: ServiceInfo, completed_hashes_downloader: set[str]):
        """执行一批种子的辅种，排除当前下载器全部已完成种子。"""
        if not hash_strs:
            return
        logger.info(f"下载器 {service.name} 开始查询辅种，数量：{len(hash_strs)} ...")
        # 主辅分离时整批复用一个实例，避免逐种子重复获取，也避免实例为空时中断本批
        auto_service = self.auto_service_info if self._auto_downloader else None
        if self._auto_downloader and not auto_service:
            logger.warning(f"主辅分离下载器 {self._auto_downloader} 不可用，本批 {len(hash_strs)} 个种子本轮跳过 ...")
            return

        hashs = [item.get("hash") for item in hash_strs]
        save_paths = {}
        save_category = {}
        for item in hash_strs:
            h = item.get("hash")
            save_paths[h] = item.get("save_path")
            save_category[h] = item.get("category")

        seed_list, msg, code = self.iyuu_helper.get_seed_info(hashs)
        if not isinstance(seed_list, dict):
            if code in (401, 403) or "缺少token" in (msg or ""):
                logger.error(f"IYUU 鉴权失败（令牌无效或无权限），本轮辅种中止，请检查插件内的 IYUU 令牌：{msg}")
                self._iyuu_aborted = True
                self._abort_reason = "auth"
            elif code == 0:
                logger.warning(f"当前种子列表没有可辅种的站点：{msg}")
            elif code == 404:
                logger.error(f"IYUU 未返回可辅种数据或无权限，本轮中止（官方语义视为错误）：{msg}")
                self._iyuu_aborted = True
                self._abort_reason = "empty"
            elif self.__iyuu_recoverable(code, msg):
                pass
            else:
                logger.error(f"IYUU 接口异常，本轮辅种中止，下一轮重试：{msg}")
                self._iyuu_aborted = True
                self._abort_reason = "soft" if getattr(self, "_iyuu_soft_fails", 0) else "api"
            return
        else:
            logger.info(f"IYUU 返回可辅种数：{len(seed_list)}")

        # 取种前先确认站点连通性，不可达的整站本轮跳过
        self.__precheck_sites(seed_list)
        target_service = auto_service or service
        self._set_run_state(
            phase="seeding",
            phase_label=f"正在向 {target_service.name} 注入辅种",
            target_downloader=target_service.name,
        )

        for current_hash, seed_info in seed_list.items():
            if self._event.is_set():
                return
            if not seed_info:
                continue
            seed_torrents = seed_info.get("torrent")
            if not isinstance(seed_torrents, list):
                seed_torrents = [seed_torrents]

            success_torrents = []

            for seed in seed_torrents:
                if self._event.is_set():
                    return
                if not seed or not isinstance(seed, dict):
                    continue
                if not seed.get("sid") or not seed.get("info_hash"):
                    continue
                if seed.get("info_hash") in completed_hashes_downloader:
                    logger.debug(f"{seed.get('info_hash')} 已在下载器中，跳过 ...")
                    continue
                if self.__cache_hit(self._success_caches, seed.get("info_hash")):
                    logger.debug(f"{seed.get('info_hash')} 已处理过辅种，跳过 ...")
                    continue
                if self.__cache_hit(self._error_caches, seed.get("info_hash")) \
                        or self.__retry_blocked(seed.get("info_hash")):
                    logger.debug(f"种子 {seed.get('info_hash')} 辅种失败且暂不重试，跳过 ...")
                    self.__skip("等待重试")
                    continue
                success = self.__download_torrent(
                    seed=seed,
                    service=target_service,
                    save_path=save_paths.get(current_hash),
                    save_category=save_category.get(current_hash),
                    source_hash=current_hash,
                    source_downloader=service.name,
                )
                if success:
                    success_torrents.append(seed.get("info_hash"))

            if len(success_torrents) > 0:
                self.__save_history(
                    current_hash=current_hash,
                    downloader=service.name,
                    success_torrents=success_torrents,
                )

        logger.info(f"下载器 {service.name} 辅种本批次完成")

    def __save_history(self, current_hash: str, downloader: str, success_torrents: List[str]):
        """按原种 hash 持久化每个下载器对应的辅种成功 hash 列表（保持兼容）。"""
        try:
            seed_history = self.get_data(key=current_hash) or []
            new_history = True
            if len(seed_history) > 0:
                for history in seed_history:
                    if not history or not isinstance(history, dict) or not history.get("downloader"):
                        continue
                    if str(history.get("downloader")) == downloader:
                        history_torrents = history.get("torrents") or []
                        history["torrents"] = list(set(history_torrents + success_torrents))
                        new_history = False
                        break
            if new_history:
                seed_history.append({
                    "downloader": downloader,
                    "torrents": list(set(success_torrents)),
                })
            self.save_data(key=current_hash, value=seed_history)
        except Exception as e:
            logger.error(f"保存辅种历史失败：{e}")

    def __hash_in_downloader(self, service: ServiceInfo, torrent_hash: str) -> bool:
        """按站点种子自身的 hash 查询下载器，判断是否已经添加过。"""
        if not torrent_hash:
            return False
        try:
            result = service.instance.get_torrents(ids=[torrent_hash])
            torrents = result[0] if isinstance(result, tuple) else result
            return bool(torrents)
        except Exception as exc:
            logger.debug(f"{service.name} 查询种子 {torrent_hash} 失败：{type(exc).__name__}")
            return False

    def __effective_tags(self, site_name: Optional[str]) -> List[str]:
        """计算写入下载器的持久化辅种标签列表（不含随机临时标签）。"""
        tags = [t.strip() for t in (self._labelsafterseed or "").split(",") if t.strip()]
        if self._addhosttotag and site_name and site_name not in tags:
            tags.append(site_name)
        return tags

    def __download(self, service: ServiceInfo, content: bytes,
                   save_path: str, save_category: str, site_name: str) -> Tuple[Optional[str], bool]:
        """添加下载任务，返回 (任务标识, 是否已提交到下载器)。"""
        torrent_tags = self.__effective_tags(site_name)

        if service.type == "qbittorrent":
            tag = StringUtils.generate_random_str(10)
            tags_with_temp = list(torrent_tags) + [tag]

            # 沿用原种保存路径：强制关闭 qB 自动种子管理(ATM)。
            force_reuse = bool(self._reuse_save_path)
            added, torrent_ids = service.instance.add_torrent(
                content=content,
                download_dir=save_path,
                is_paused=True,
                tag=tags_with_temp,
                category=None if force_reuse else save_category,
                is_skip_checking=self._skipverify,
                ignore_category_check=not force_reuse,
            )
            if not added:
                logger.error(f"{service.name} 下载任务添加失败")
                return None, False
            torrent_hash = torrent_ids[0] if torrent_ids else ""
            if not torrent_hash:
                torrent_hash = service.instance.get_torrent_id_by_tag(tags=tag)
            if not torrent_hash:
                logger.error(f"{service.name} 下载任务已添加，但获取任务信息失败！")
                self.__drop_temp_tag(service.instance, service.name, "", tag)
                return None, True
            if force_reuse and save_category:
                service.instance.set_torrent_category(
                    hash_string=torrent_hash,
                    category=save_category,
                )
            self.__drop_temp_tag(service.instance, service.name, torrent_hash, tag)
            return torrent_hash, True

        if service.type == "transmission":
            torrent = service.instance.add_torrent(
                content=content,
                download_dir=save_path,
                is_paused=True,
                labels=torrent_tags,
            )
            if not torrent:
                return None, False
            return torrent.hashString, True

        if service.type == "rtorrent":
            added = service.instance.add_torrent(
                content=content,
                download_dir=save_path,
                is_paused=True,
                tags=torrent_tags,
            )
            if not added:
                logger.error(f"{service.name} 下载任务添加失败")
                return None, False
            torrent_hash = self.__torrent_info_hash(content)
            return (torrent_hash or None), True

        logger.error(f"不支持的下载器：{service.type}")
        return None, False

    def __drop_temp_tag(self, instance, name: str, torrent_hash: str, tag: str) -> None:
        """摘除本次添加用的临时标签，无法定位任务时退化为仅删除全局标签定义。"""
        drop = getattr(instance, "delete_torrents_tag", None)
        if drop:
            attempts = ([{"ids": torrent_hash, "tag": tag}, {"ids": None, "tag": tag}]
                        if torrent_hash else [{"ids": None, "tag": tag}])
            for index, kwargs in enumerate(attempts):
                try:
                    if not drop(**kwargs):
                        continue
                except Exception as err:
                    logger.debug(f"{name} 摘除临时标签失败：{err}")
                    continue
                if index == 0 and torrent_hash:
                    try:
                        drop(ids=None, tag=tag)
                    except Exception as err:
                        logger.debug(f"{name} 补删临时标签定义失败：{err}")
                return
            logger.warning(f"{name} 临时标签 {tag} 未能确认删除")
            return
        remove = getattr(instance, "remove_torrents_tag", None)
        if not remove:
            return
        try:
            if not remove(ids=torrent_hash, tag=tag):
                logger.warning(f"{name} 临时标签 {tag} 未能确认移除")
        except Exception as err:
            logger.debug(f"{name} 移除临时标签失败：{err}")

    @staticmethod
    def _download_torrent_with_helper(url: str, cookie: Optional[str], ua: str, proxy: Optional[bool]):
        """调用宿主 TorrentHelper.download_torrent，在 NEO 上禁用短时凭证链接的失败缓存。"""
        helper = TorrentHelper()
        kwargs: Dict[str, Any] = {
            "url": url,
            "cookie": cookie,
            "ua": ua,
            "proxy": proxy,
        }
        try:
            sig = inspect.signature(helper.download_torrent)
            if "cache_invalid" in sig.parameters:
                kwargs["cache_invalid"] = False
        except (TypeError, ValueError):
            pass
        return helper.download_torrent(**kwargs)

    def __download_torrent(
        self,
        seed: dict,
        service: ServiceInfo,
        save_path: str,
        save_category: str,
        source_hash: str = "",
        source_downloader: str = "",
    ) -> bool:
        """下载单个候选种子并注入目标下载器，同时记录详细成功/失败状态。"""
        self.total += 1
        self.__dict__.setdefault("_site_down", set())
        self.__dict__.setdefault("_site_fail_streak", {})
        self.__dict__.setdefault("_site_cooldown", {})
        self.__dict__.setdefault("_site_ok", set())
        self.__dict__.setdefault("_credential_sites", set())

        site_url, download_page = self.iyuu_helper.get_torrent_url(seed.get("sid"))
        if not site_url or not download_page:
            logger.warning(f"IYUU 未返回该站点的下载模板（sid={seed.get('sid')}），跳过：{seed.get('torrent_id')}")
            self.__skip("站点无下载模板")
            return False

        site_domain = StringUtils.get_url_domain(site_url)
        sites_helper = SitesHelper()
        site_info = sites_helper.get_indexer(site_domain)
        if not site_info or not site_info.get("url"):
            site_info = self.__get_site_by_iyuu(seed.get("sid"), sites_helper)
            if site_info and site_info.get("url"):
                site_domain = StringUtils.get_url_domain(site_info.get("domain") or site_info.get("url"))
                logger.debug(f"辅种站点按 IYUU 站点信息匹配：{site_domain}")
            else:
                site_info = None
        if not site_info or not site_info.get("url"):
            logger.debug(f"没有维护种子对应的站点：{site_url}")
            return False
        if self._sites and site_info.get("id") not in self._sites and str(site_info.get("id")) not in {str(s) for s in self._sites}:
            logger.info("当前站点不在选择的辅种站点范围，跳过 ...")
            return False

        if self.__site_held(site_domain):
            self.__skip("站点熔断中")
            logger.debug(f"{site_info.get('name')} 仍在熔断窗口内，跳过剩余候选 ...")
            return False
        if site_domain in self._site_down:
            self.__skip("站点不可用")
            logger.debug(f"{site_info.get('name')} 本轮已判定不可用，跳过剩余候选 ...")
            return False

        self.realtotal += 1
        downloader_obj = service.instance
        torrent_info, _ = downloader_obj.get_torrents(ids=[seed.get("info_hash")])
        if torrent_info:
            logger.info(f"{seed.get('info_hash')} 已在下载器中，跳过 ...")
            self.exist += 1
            self.__adopt_recheck_torrents(service=service, torrent=torrent_info[0])
            return False

        if not self.__site_cooldown_ready(site_domain):
            self.__skip("站点流控冷却")
            logger.info(f"{site_info.get('name')} 站点流控冷却中，本轮跳过剩余候选")
            return False
        check, checkmsg = sites_helper.check(site_domain)
        if check:
            self.__mark_rate_limited(site_domain, checkmsg or "")
            self.__skip("站点流控触发")
            logger.info(f"{site_info.get('name')} 触发站点流控，本轮跳过剩余候选")
            return False

        if self.__touch_site_round_limit(site_domain):
            self.__skip("单站本轮限额")
            logger.debug(f"{site_info.get('name')} 本轮请求数已达上限，剩余候选留到下一轮 ...")
            return False

        site_name = site_info.get("name") or site_domain
        src_hash = source_hash or seed.get("info_hash") or ""
        torrent_name = (
            self._hash_names.get(src_hash)
            or self._hash_names.get(seed.get("info_hash") or "")
            or seed.get("name")
            or ""
        )
        size_bytes = int(self._hash_sizes.get(src_hash) or self._hash_sizes.get(seed.get("info_hash") or "") or 0)
        details_url = self.__details_page_url(seed=seed, site=site_info) if site_info.get("url") else ""

        base_record_ctx = {
            "torrent_name": torrent_name,
            "source_hash": src_hash,
            "site_id": seed.get("sid"),
            "torrent_id": seed.get("torrent_id"),
            "details_url": details_url,
            "source_downloader": source_downloader or service.name,
            "target_downloader": service.name,
            "downloader_type": service.type,
            "save_path": save_path or "",
            "category": save_category or "",
            "size_bytes": size_bytes,
        }

        torrent_url, use_cookie = self.__get_download_url(
            seed=seed,
            site=site_info,
            base_url=download_page,
        )
        if not torrent_url:
            reason = self._enclosure_error or "未获取到取种链接"
            if self._enclosure_credential or self.__credential_error(reason):
                self.__skip("凭据或取种链接")
                self.__mark_site_down(site_domain, "credential")
                self._credential_sites.add(site_name)
                self._update_site_status(site_domain, name=site_name, health="credential", last_error=reason)
                self._append_seed_record({
                    "id": uuid.uuid4().hex[:12],
                    "run_id": self._current_run_id,
                    "timestamp": _now_str(),
                    "status": "fail_credential",
                    "torrent_name": torrent_name,
                    "source_hash": src_hash,
                    "target_hash": str(seed.get("info_hash") or ""),
                    "actual_hash": "",
                    "site_name": site_name,
                    "site_domain": site_domain,
                    "site_id": seed.get("sid"),
                    "torrent_id": seed.get("torrent_id"),
                    "details_url": details_url,
                    "source_downloader": source_downloader or service.name,
                    "target_downloader": service.name,
                    "downloader_type": service.type,
                    "save_path": save_path or "",
                    "category": save_category or "",
                    "tags": [],
                    "size_bytes": size_bytes,
                    "skip_verify": bool(self._skipverify),
                    "auto_start": bool(self._auto_start),
                    "recheck_state": "",
                    "error_stage": "link",
                    "error_code": None,
                    "error_brief": "凭据/链接配置缺失",
                    "error_reason": self.__clean_reason(reason),
                    "error_detail": "本轮已停止该站点剩余候选，请检查站点 Cookie、API Key 或下载链接配置",
                    "masked_url": self.__mask_link(download_page),
                    "retry_tries": 0,
                    "retry_max": 0,
                })
                logger.error(f"{site_name} 取种链接获取失败：{reason}（本轮跳过该站剩余候选）")
                return False
            self.__note_site_failure(site_domain)
            if self.__site_healthy(site_info, site_domain) is not True:
                note = self.__dict__.get("_site_probe_note", {}).get(site_domain) or "无返回说明"
                self.__mark_site_down(site_domain, "server")
                self._update_site_status(site_domain, name=site_name, health="down", probe_note=note, last_error=note)
                self.__skip("站点不可用")
                logger.warning(f"{site_name} 取种链接获取失败且站点连接测试未通过（{note}），本轮跳过该站剩余候选，不判失效")
                return False
            self.__register_seed_failure(
                seed.get("info_hash"),
                site_name,
                reason,
                site_domain,
                context=self.__failure_context(seed, download_page),
                record_ctx={**base_record_ctx, "error_stage": "link", "masked_url": self.__mask_link(download_page)},
            )
            return False

        candidate_urls = torrent_url if isinstance(torrent_url, list) else [torrent_url]
        target_hash = str(seed.get("info_hash") or "").lower()
        if not target_hash:
            self.fail += 1
            logger.warning(f"{site_name} 缺少目标 info_hash，跳过取种")
            return False

        content, error_msg, magnet_only = None, "", False
        fallback, fallback_hash, fallback_url = None, "", ""
        for index, candidate_url in enumerate(candidate_urls):
            if index:
                logger.info(f"{site_name} 换下一条候选取种：{index + 1}/{len(candidate_urls)}")
            _, candidate, _, _, msg = self._download_torrent_with_helper(
                url=candidate_url,
                cookie=site_info.get("cookie") if use_cookie else None,
                ua=self.__site_ua(site_info),
                proxy=site_info.get("proxy"),
            )
            if isinstance(candidate, str):
                magnet_only, error_msg = True, msg or error_msg
                continue
            if not candidate:
                error_msg = msg or error_msg
                continue
            candidate_hash = self.__torrent_info_hash(candidate)
            if candidate_hash == target_hash:
                content = candidate
                break
            if candidate_hash and not fallback:
                fallback, fallback_hash, fallback_url = candidate, candidate_hash, candidate_url
            error_msg = "候选种子与目标 info_hash 不一致"

        used_fallback_hash = ""
        if not content and fallback:
            if self.__hash_in_downloader(service, fallback_hash):
                logger.info(f"{site_name} 站点种子 {fallback_hash} 已在下载器中，跳过重复添加 "
                            f"{self.__failure_context(seed, fallback_url)}")
                self.exist += 1
                self.__append_seed_cache(self._success_caches, target_hash)
                return False
            logger.warning(f"{site_name} 站点种子与目标 hash 不同，仍按站点种子添加 "
                           f"[candidate={fallback_hash} {self.__failure_context(seed, fallback_url)}]")
            content = fallback
            used_fallback_hash = fallback_hash

        if not content and not magnet_only and error_msg and self._content_error_marker in error_msg:
            probe_url = candidate_urls[-1] if candidate_urls else ""
            raw = self.__refetch_torrent(probe_url, site_info, use_cookie)
            if raw and not self.__looks_like_error_page(raw):
                logger.warning(f"{site_name} 宿主解析失败但内容可用，原样交给下载器 "
                               f"{self.__failure_context(seed, probe_url)}")
                content = raw

        if not content:
            reason = "只返回磁力链接，无法匹配文件清单" if magnet_only else (error_msg or "未返回原因")
            detail = reason
            last_url = candidate_urls[-1] if candidate_urls else ""
            if not magnet_only and self.__probe_worthwhile(reason):
                detail = self.__probe_failure_reason(last_url, site_info, use_cookie, reason)
            text = f"{reason} {detail}" if detail != reason else reason
            self.__site_healthy(site_info, site_domain)
            stage = "hash_mismatch" if "info_hash 不一致" in reason else "download_torrent"
            self.__register_seed_failure(
                seed.get("info_hash"),
                site_name,
                reason,
                site_domain,
                dead=magnet_only,
                detail=text,
                context=self.__failure_context(seed, last_url),
                record_ctx={**base_record_ctx, "error_stage": stage, "masked_url": self.__mask_link(last_url)},
            )
            return False

        logger.info(f"{site_name} 开始添加下载任务，种子：{seed.get('torrent_id')} ...")
        download_id, added = self.__download(
            service=service,
            content=content,
            save_path=save_path,
            save_category=save_category,
            site_name=site_name,
        )
        if not download_id:
            if not added:
                self.__register_seed_failure(
                    seed.get("info_hash"),
                    site_name,
                    f"{service.name} 拒绝添加任务",
                    site_domain,
                    context=self.__failure_context(seed),
                    site_based=False,
                    record_ctx={**base_record_ctx, "error_stage": "downloader_add"},
                )
            else:
                self.fail += 1
                logger.warning(f"{site_name} 辅种任务已添加但未取到标识，本条不写入失败缓存")
                self._append_seed_record({
                    "id": uuid.uuid4().hex[:12],
                    "run_id": self._current_run_id,
                    "timestamp": _now_str(),
                    "status": "fail_downloader",
                    "torrent_name": torrent_name,
                    "source_hash": src_hash,
                    "target_hash": target_hash,
                    "actual_hash": "",
                    "site_name": site_name,
                    "site_domain": site_domain,
                    "site_id": seed.get("sid"),
                    "torrent_id": seed.get("torrent_id"),
                    "details_url": details_url,
                    "source_downloader": source_downloader or service.name,
                    "target_downloader": service.name,
                    "downloader_type": service.type,
                    "save_path": save_path or "",
                    "category": save_category or "",
                    "tags": self.__effective_tags(site_name),
                    "size_bytes": size_bytes,
                    "skip_verify": bool(self._skipverify),
                    "auto_start": bool(self._auto_start),
                    "recheck_state": "",
                    "error_stage": "downloader_add",
                    "error_code": None,
                    "error_brief": "已提交但未取到标识",
                    "error_reason": f"{service.name} 下载任务已添加，但未取到任务标识，下轮自动核验",
                    "error_detail": "",
                    "masked_url": "",
                    "retry_tries": 0,
                    "retry_max": 0,
                })
            return False

        self.success += 1
        self.__clear_site_failure(site_domain)
        self._site_ok.add(site_domain)
        self._update_site_status(
            site_domain,
            name=site_name,
            health="ok",
            inc_success=1,
            last_success_at=_now_str(),
        )

        recheck_state = "queued"
        if service.type == "qbittorrent":
            if self._skipverify:
                if self._auto_start:
                    logger.info(f"{download_id} 跳过校验，开启自动开始，注意观察种子的完整性")
                    self.__add_recheck_torrents(service, download_id)
                else:
                    logger.info(f"{download_id} 跳过校验，请自行检查手动开始任务...")
                    recheck_state = "paused_manual"
            else:
                downloader_obj.recheck_torrents(ids=[download_id])
                self.__add_recheck_torrents(service, download_id)
                recheck_state = "rechecking"
        else:
            self.__add_recheck_torrents(service, download_id)

        logger.info(f"成功添加辅种下载，站点：{site_name}，种子：{seed.get('info_hash')}")
        self._permanent_error_caches.pop(seed.get("info_hash"), None)
        self._error_caches.pop(seed.get("info_hash"), None)
        self.__append_seed_cache(self._success_caches, seed.get("info_hash"))

        self._append_seed_record({
            "id": uuid.uuid4().hex[:12],
            "run_id": self._current_run_id,
            "timestamp": _now_str(),
            "status": "success",
            "torrent_name": torrent_name,
            "source_hash": src_hash,
            "target_hash": target_hash,
            "actual_hash": str(download_id or used_fallback_hash or target_hash),
            "repacked": bool(used_fallback_hash and used_fallback_hash != target_hash),
            "site_name": site_name,
            "site_domain": site_domain,
            "site_id": seed.get("sid"),
            "torrent_id": seed.get("torrent_id"),
            "details_url": details_url,
            "source_downloader": source_downloader or service.name,
            "target_downloader": service.name,
            "downloader_type": service.type,
            "save_path": save_path or "",
            "category": save_category or "",
            "tags": self.__effective_tags(site_name),
            "size_bytes": size_bytes,
            "skip_verify": bool(self._skipverify),
            "auto_start": bool(self._auto_start),
            "recheck_state": recheck_state,
            "error_stage": "",
            "error_code": None,
            "error_brief": "",
            "error_reason": "",
            "error_detail": "",
            "masked_url": "",
            "retry_tries": 0,
            "retry_max": 0,
        })
        return True

    def __add_recheck_torrents(self, service: ServiceInfo, download_id: str):
        """追加校验检查队列任务。"""
        logger.info(f"添加校验检查任务：{download_id} ...")
        if not self._recheck_torrents.get(service.name):
            self._recheck_torrents[service.name] = []
        if download_id not in self._recheck_torrents[service.name]:
            self._recheck_torrents[service.name].append(download_id)

    def __adopt_recheck_torrents(self, service: ServiceInfo, torrent: Any):
        """把此前已添加但未纳入校验轮询的辅种任务补回校验队列。"""
        try:
            hash_str = self.__get_hash(torrent=torrent, dl_type=service.type)
            if not hash_str:
                return
            if hash_str in (self._recheck_torrents.get(service.name) or []):
                return
            seed_labels = {label.strip() for label in (self._labelsafterseed or "").split(",") if label.strip()}
            if not seed_labels:
                return
            if not seed_labels.intersection(self.__get_label(torrent=torrent, dl_type=service.type)):
                return
            if self.__is_seeding(torrent=torrent, dl_type=service.type):
                return
            logger.info(f"种子 {hash_str} 带辅种标签且未进入做种状态，补入校验队列 ...")
            self.__add_recheck_torrents(service, hash_str)
        except Exception as err:
            logger.warning(f"补登校验队列失败：{err}")

    # ------------------------------------------------------------------ #
    # 下载器字段适配（支持 qBittorrent / Transmission / rTorrent）
    # ------------------------------------------------------------------ #

    @staticmethod
    def __get_hash(torrent: Any, dl_type: str) -> str:
        """获取种子 hash。"""
        try:
            if dl_type in ("qbittorrent", "rtorrent"):
                return str(torrent.get("hash") or "")
            return str(torrent.hashString or "")
        except Exception as e:
            logger.warning(f"获取种子 hash 失败：{e}")
            return ""

    @staticmethod
    def __get_label(torrent: Any, dl_type: str) -> List[str]:
        """获取种子标签列表。"""
        try:
            if dl_type in ("qbittorrent", "rtorrent"):
                raw = torrent.get("tags") or ""
                return [str(tag).strip() for tag in raw.split(",") if str(tag).strip()]
            return list(torrent.labels or [])
        except Exception as e:
            logger.warning(f"获取种子标签失败：{e}")
            return []

    @staticmethod
    def __get_category(torrent: Any, dl_type: str) -> Optional[str]:
        """获取种子分类。"""
        try:
            return torrent.get("category") if dl_type == "qbittorrent" else None
        except Exception as e:
            logger.warning(f"获取种子分类失败：{e}")
            return None

    @staticmethod
    def __can_seeding(torrent: Any, dl_type: str) -> bool:
        """判断种子是否可以做种并处于暂停状态。"""
        try:
            if dl_type == "qbittorrent":
                return torrent.get("state") in ["pausedUP", "stoppedUP"]
            if dl_type == "rtorrent":
                return bool(torrent.get("complete") == 1 and torrent.get("state") == 0)
            return bool(torrent.status.stopped and torrent.percent_done == 1)
        except Exception as e:
            logger.warning(f"获取种子做种状态失败：{e}")
            return False

    @staticmethod
    def __is_seeding(torrent: Any, dl_type: str) -> bool:
        """判断种子是否已完成下载（含做种中与已暂停的做种），无需再补校验。"""
        try:
            if dl_type == "qbittorrent":
                return torrent.get("state") in ("uploading", "stalledUP", "pausedUP",
                                                "stoppedUP", "queuedUP", "forcedUP")
            if dl_type == "rtorrent":
                return bool(torrent.get("complete") == 1)
            return bool(torrent.percent_done == 1
                        and not getattr(torrent.status, "checking", False))
        except Exception as e:
            logger.warning(f"判断种子做种状态失败：{e}")
            return False

    @staticmethod
    def __get_save_path(torrent: Any, dl_type: str) -> str:
        """获取种子保存路径。"""
        try:
            if dl_type in ("qbittorrent", "rtorrent"):
                return str(torrent.get("save_path") or "")
            return str(torrent.download_dir or "")
        except Exception as e:
            logger.warning(f"获取种子保存路径失败：{e}")
            return ""

    @staticmethod
    def __get_torrent_size(torrent: Any, dl_type: str) -> int:
        """获取种子大小（字节）。"""
        try:
            val = torrent.get("total_size") if dl_type in ("qbittorrent", "rtorrent") else torrent.total_size
            return int(val or 0)
        except Exception as e:
            logger.warning(f"获取种子体积失败：{e}")
            return 0

    @staticmethod
    def __get_torrent_name(torrent: Any, dl_type: str) -> str:
        """获取种子名称。"""
        try:
            if dl_type in ("qbittorrent", "rtorrent"):
                return str(torrent.get("name") or "")
            return str(torrent.name or "")
        except Exception as e:
            logger.warning(f"获取种子名称失败：{e}")
            return ""

    # ------------------------------------------------------------------ #
    # 站点取种链接解析与站点映射（完整保留 v2.36 逻辑并修复元组返回缺陷）
    # ------------------------------------------------------------------ #

    def __get_download_url(self, seed: dict, site: CommentedMap, base_url: str) -> Tuple[Optional[Union[str, list]], bool]:
        """按 IYUU 返回的下载地址模板拼装种子下载链接。"""
        template = base_url or ""
        self._enclosure_error = ""
        self._enclosure_credential = None
        if not template:
            logger.warning(f"未获取到站点 {site.get('name')} 的下载地址模板")
            self._enclosure_error = "未获取到站点的下载地址模板"
            self._enclosure_credential = True
            return None, True

        iyuu_base_url = (self.iyuu_helper.get_torrent_url(seed.get("sid")) or (None, None))[0]
        iyuu_api_base = self.__api_base(iyuu_base_url, seed.get("sid")) if iyuu_base_url else ""

        def __placeholders(text: str) -> set:
            return {found.strip("{}") or "id" for found in re.findall(r"\{\w*\}", text or "")}

        def __fill(values: dict) -> Tuple[str, set]:
            url = template.replace("id={}", "id={id}")
            url = url.replace("/{torrent_key}", "")
            if values.get("id"):
                url = url.replace("{}", str(values.get("id")))
            for key in ("id", "uid", "passkey", "hash", "downHash", "rsskey"):
                url = url.replace("{%s}" % key, str(values.get(key) or ""))
            return url, __placeholders(url)

        def __page_torrent_url():
            return self.__get_torrent_urls_from_page(seed=seed, site=site), True

        def __dedupe(bases: list) -> list:
            uniq = []
            for base in bases:
                if base and base.rstrip("/").lower() not in [item.rstrip("/").lower() for item in uniq]:
                    uniq.append(base)
            return uniq

        def __get_token_enclosure(tid: str, apikey: str, token: str, path: str):
            access_token = (apikey or "").strip() or (token or "").strip()
            if not access_token:
                logger.error("站点存取令牌未配置")
                self._enclosure_error = "站点存取令牌未配置"
                self._enclosure_credential = True
                return None
            site_key = site.get("domain") or site.get("url") or ""
            known_base = self._api_bases.get(site_key)
            if known_base is None and site_key in self._api_bases:
                self._enclosure_error = "本次任务内该站点 API 端点已确认不可用"
                self._enclosure_credential = False
                return None
            for api_base in __dedupe(([known_base] if known_base else [])
                                     + self.__api_base_candidates(site, iyuu_api_base)):
                res = RequestUtils(
                    headers={
                        "Content-Type": "application/json",
                        "Accept": "application/json",
                        "User-Agent": self.__site_ua(site),
                        "Authorization": f"Bearer {access_token}",
                    }
                ).post_res(f"{api_base}/{path.lstrip('/').replace('{}', str(tid))}", json={})
                if not res:
                    logger.warning(f"站点获取签名下载链接失败：{tid}（{api_base}）")
                    self._enclosure_error = f"下载链接接口无响应：{api_base}"
                    self._enclosure_credential = False
                    continue
                try:
                    payload = res.json()
                except ValueError:
                    logger.warning(f"站点获取签名下载链接失败，响应解析失败：{tid}（{api_base}）")
                    self._enclosure_error = f"下载链接接口响应非 JSON：{api_base}（HTTP {res.status_code}）"
                    self._enclosure_credential = res.status_code in self._credential_status_codes
                    continue
                data = (payload.get("data") or {}).get("url")
                if data:
                    self._api_bases[site_key] = api_base
                    return data
                self._enclosure_error = (f"下载链接接口返回异常：code={payload.get('code')} "
                                         f"msg={payload.get('msg')}（{api_base}）")
                self._enclosure_credential = payload.get("code") in self._credential_status_codes
            self._api_bases[site_key] = None
            return None

        def __get_api_enclosure(tid: str, apikey: str, path: str):
            if not apikey:
                logger.error("站点的apikey未配置")
                self._enclosure_error = "站点的apikey未配置"
                self._enclosure_credential = True
                return None
            site_key = site.get("domain") or site.get("url") or ""
            known_base = self._api_bases.get(site_key)
            if known_base is None and site_key in self._api_bases:
                self._enclosure_error = "本次任务内该站点 API 端点已确认不可用"
                self._enclosure_credential = False
                return None
            for api_base in __dedupe(([known_base] if known_base else [])
                                     + self.__api_base_candidates(site, iyuu_api_base)):
                res = RequestUtils(
                    ua=self.__site_ua(site),
                    headers={"Accept": "application/json, text/plain, */*", "x-api-key": apikey},
                ).post_res(f"{api_base}/{path.lstrip('/')}", params={"id": tid})
                if not res:
                    logger.warning(f"获取种子下载链接失败：{tid}（{api_base}）")
                    self._enclosure_error = f"下载链接接口无响应：{api_base}"
                    self._enclosure_credential = False
                    continue
                try:
                    payload = res.json()
                except ValueError:
                    logger.warning(f"获取种子下载链接失败，响应解析失败：{tid}（{api_base}）")
                    self._enclosure_error = f"下载链接接口响应非 JSON：{api_base}（HTTP {res.status_code}）"
                    self._enclosure_credential = res.status_code in self._credential_status_codes
                    continue
                data = payload.get("data")
                if data:
                    self._api_bases[site_key] = api_base
                    return data
                self._enclosure_error = (f"下载链接接口返回异常：code={payload.get('code')} "
                                         f"msg={payload.get('msg')}（{api_base}）")
                self._enclosure_credential = payload.get("code") in self._credential_status_codes
            self._api_bases[site_key] = None
            return None

        try:
            placeholders = __placeholders(template)
            if "download-link" in template:
                return __get_token_enclosure(
                    tid=seed.get("torrent_id"),
                    apikey=site.get("apikey"),
                    token=site.get("token"),
                    path=template,
                ), True
            if not placeholders:
                return __get_api_enclosure(
                    tid=seed.get("torrent_id"),
                    apikey=site.get("apikey"),
                    path=template,
                ), True
            if "rsskey" in placeholders:
                rsskey = self.__get_rss_key(site)
                if not rsskey:
                    logger.info(f"{site.get('name')} 取不到 rsskey，回退详情页取种：{seed.get('torrent_id')}")
                    return __page_torrent_url()
                download_url, rest = __fill({"id": seed.get("torrent_id"), "rsskey": rsskey})
                if rest:
                    return __page_torrent_url()
                return urljoin(site.get("url") or "", download_url), True
            if placeholders & {"hash", "downHash"}:
                if "id" not in placeholders:
                    return __page_torrent_url()
                api_url = self.__get_downhash_torrent_url(seed=seed, site=site, base_url=template)
                if api_url:
                    return api_url, False
                if "uid" in placeholders:
                    download_url, rest = __fill({
                        "id": seed.get("torrent_id"),
                        "uid": self.__get_site_user_id(site),
                        "hash": "",
                        "downHash": "",
                    })
                    if not rest:
                        download_url = re.sub(r"[&?](?:downHash|hash)=(?=&|$)", "", download_url, flags=re.IGNORECASE)
                        logger.info(f"{site.get('name')} 未取得下载凭证，改用站点用户ID取种：{seed.get('torrent_id')}")
                        return urljoin(site.get("url") or "", download_url), True
                return __page_torrent_url()
            if placeholders & {"sign", "cuhash", "authkey", "torrent_pass"}:
                return __page_torrent_url()
            if "passkey" in placeholders and "download" not in template:
                return __page_torrent_url()
            download_url, rest = __fill({
                "id": seed.get("torrent_id"),
                "uid": site.get("uid"),
                "passkey": site.get("passkey"),
            })
            if rest:
                logger.warning(f"当前站点的下载模板不支持，URL 转换失败：{seed}")
                self._enclosure_error = f"站点下载模板含未知占位符：{','.join(sorted(rest))}"
                return None, True
            download_url = re.sub(r"[&?](?:passkey|uid)=(?=&|$)", "", download_url, flags=re.IGNORECASE)
            return urljoin(site.get("url") or "", download_url), True
        except Exception as e:
            logger.warning(
                f"{site.get('name')} URL 转换失败（{str(e)}）：site_url={site.get('url')}，"
                f"base_url={base_url}，seed={seed}")
            return self.__get_torrent_urls_from_page(seed=seed, site=site), True

    def __api_base(self, host: Any, sid: Any = None) -> str:
        """按 IYUU 站点声明拼 API 基地址。"""
        host = str(host or "").strip().strip("/")
        if not host:
            return ""
        if re.match(r"^https?://", host, flags=re.IGNORECASE):
            return host
        meta = self.iyuu_helper.get_site_info(sid) if sid is not None and self.iyuu_helper else {}
        return f"{'http' if (meta or {}).get('is_https') == 0 else 'https'}://{host}"

    def __api_base_candidates(self, site: dict, iyuu_api_base: str) -> list:
        """返回换取下载链接时依次尝试的 API 基地址。"""
        site_url = (site.get("url") or "").rstrip("/")
        registered = self.__registered_domain(site.get("domain") or site_url)
        scheme = iyuu_api_base.split("://")[0].lower() if "://" in (iyuu_api_base or "") else "https"
        candidates = [site_url, iyuu_api_base]
        iyuu_host = re.sub(r"^https?://", "", (iyuu_api_base or "").lower()).strip("/")
        iyuu_registered = self.__registered_domain(iyuu_host)
        prefix = ""
        if iyuu_host and iyuu_registered and iyuu_host != iyuu_registered \
                and iyuu_host.endswith(f".{iyuu_registered}"):
            prefix = iyuu_host[:-len(iyuu_registered) - 1]
        labels = [label for label in re.sub(r"^https?://", "", site_url.lower()).split("/")[0].split(".") if label]
        while len(labels) > 1 and labels[0] in ("api", "www"):
            labels = labels[1:]
        if prefix and registered and ".".join(labels) == registered:
            candidates.append(f"{scheme}://{prefix}.{registered}")
        if registered:
            candidates.append(f"https://{registered}")
            candidates.append(f"https://api.{registered}")
        return candidates

    @staticmethod
    def __registered_domain(url: Optional[str]) -> str:
        """取注册域名，忽略协议与子域并保留多级公共后缀。"""
        labels = [label for label in re.sub(r"^https?://", "", (url or "").lower()).split("/")[0].split(".") if label]
        while len(labels) > 1 and labels[0] in ("api", "www"):
            labels = labels[1:]
        if len(labels) < 2:
            return "".join(labels)
        suffix = 3 if len(labels) >= 3 and len(labels[-1]) == 2 \
            and labels[-2] in ("com", "net", "org", "edu", "co") else 2
        return ".".join(labels[-suffix:])

    @classmethod
    def __domain_body(cls, url: Optional[str]) -> str:
        """取域名主体，忽略协议、子域和公共后缀，便于跨后缀匹配同一站点。"""
        registered = cls.__registered_domain(url)
        return registered.rsplit(".", 1)[0] if "." in registered else registered

    @staticmethod
    def __site_ua(site: Optional[dict]) -> str:
        """按「站点配置 > 通用站点配置 > 全局默认值」解析请求 User-Agent。"""
        return _resolve_site_user_agent(
            (site or {}).get("ua"),
            getattr(settings, "SITE_USER_AGENT", None),
            settings.USER_AGENT,
        )

    def __get_site_by_iyuu(self, sid: Any, sites_helper: Any) -> Optional[dict]:
        """按 IYUU 站点信息匹配 MoviePilot 站点，站点名称不同也能对上。"""
        meta = self.iyuu_helper.get_site_info(sid) or {}
        if not meta:
            return None
        indexers = sites_helper.get_indexers() or []
        base_url = meta.get("base_url") or ""
        slug = meta.get("site") or ""
        keys = {
            "domain": self.__domain_body(base_url),
            "slug": self.__domain_body(slug),
            "name": str(meta.get("nickname") or "").strip().lower(),
            "compact": self.__compact(slug),
        }
        for level, key, getter in (
                ("domain", keys["domain"], lambda site: self.__domain_body(site.get("domain"))),
                ("slug", keys["slug"], lambda site: self.__domain_body(site.get("domain"))),
                ("name", keys["name"], lambda site: str(site.get("name") or "").strip().lower()),
                ("compact", keys["compact"], lambda site: self.__compact(site.get("name"))),
        ):
            if not key:
                continue
            matched = [site for site in indexers if getter(site) == key]
            if len(matched) == 1:
                site = matched[0]
                across_domains = level == "name" and \
                    self.__domain_body(base_url) != self.__domain_body(site.get("domain"))
                logger.debug(f"辅种站点匹配：{meta.get('nickname')} {base_url} -> {site.get('domain')}"
                             + ("（按名称匹配到不同域名）" if across_domains else ""))
                return matched[0]
        return None

    def __report_sids(self) -> list:
        """把本机已启用的站点映射为 IYUU 站点 ID，只上报实际会参与辅种的站点。"""
        all_sites = self.iyuu_helper.get_all_sites() if self.iyuu_helper else {}
        if not all_sites:
            return []
        indexers = SitesHelper().get_indexers() or []
        if self._sites:
            selected = {str(site_id) for site_id in self._sites}
            indexers = [site for site in indexers if str(site.get("id")) in selected]
        sids = []
        for site in indexers:
            domains = {body for body in (self.__domain_body(site.get("domain")),
                                         self.__domain_body(site.get("url"))) if body}
            name = str(site.get("name") or "").strip().lower()
            compact = self.__compact(site.get("name"))
            matched = []
            for sid, meta in all_sites.items():
                meta_domains = {body for body in (self.__domain_body(meta.get("base_url")),
                                                  self.__domain_body(meta.get("site"))) if body}
                meta_name = str(meta.get("nickname") or "").strip().lower()
                meta_compact = self.__compact(meta.get("site"))
                if (domains and meta_domains and domains & meta_domains) \
                        or (name and name == meta_name) \
                        or (compact and compact == meta_compact):
                    matched.append(sid)
            if len(matched) == 1 and matched[0] not in sids:
                sids.append(matched[0])
        logger.debug(f"本次上报 IYUU 站点数：{len(sids)}/{len(indexers)}")
        return sids

    @staticmethod
    def __compact(text: Optional[str]) -> str:
        """压缩空白与分隔符并小写，保留中文等非 ASCII 字符。"""
        return re.sub(r"[\s\-_.·]+", "", (text or "").lower())

    def __get_rss_key(self, site: dict) -> Optional[str]:
        """取站点的 rsskey：优先读配置的 RSS 链接，空白时从站点页面提取。"""
        rssurl = site.get("rss") or ""
        for pattern in (r"/rss/\d+\.(\w+)", r"rsskey=(\w{8,})"):
            match = re.search(pattern, rssurl)
            if match:
                return match.group(1)
        domain = site.get("domain") or ""
        if domain and domain in self._rss_keys:
            return self._rss_keys.get(domain)
        site_url = (site.get("url") or "").rstrip("/")
        if not site_url:
            return None
        res = RequestUtils(
            cookies=site.get("cookie"),
            ua=self.__site_ua(site),
            proxies=settings.PROXY if site.get("proxy") else None,
        ).get_res(url=f"{site_url}/")
        text = getattr(res, "text", "") or ""
        for pattern in (r"/rss/\d+\.(\w+)", r"rsskey=(\w{8,})", r"download/\d+\.(\w{8,})"):
            match = re.search(pattern, text)
            if match:
                if domain:
                    self._rss_keys[domain] = match.group(1)
                return match.group(1)
        return None

    def __get_downhash_torrent_url(self, seed: dict, site: dict, base_url: str) -> Optional[str]:
        """用站点 API 按种子标题换取下载凭证（downhash），换到即可免 Cookie 取种。"""
        apikey = (site.get("apikey") or "").strip()
        site_url = (site.get("url") or "").rstrip("/")
        keyword = self._hash_names.get(seed.get("info_hash") or "") or seed.get("name")
        if not apikey or not site_url or not keyword:
            return None
        keywords = [keyword, keyword[:40], keyword[:24], re.split(r"[.\s\[]", keyword)[0]]
        keywords = [item for item in dict.fromkeys(keywords) if item and len(item) >= 4]
        info_hash = str(seed.get("info_hash") or "").lower()
        for kw in keywords:
            res = RequestUtils(
                headers={
                    "x-api-key": apikey,
                    "Accept": "application/json",
                    "Content-Type": "application/json",
                },
                ua=self.__site_ua(site),
            ).post_res(f"{site_url}/api/v1/torrent/search",
                       json={"keyword": kw, "page_number": 0, "page_size": 50, "visible": 1})
            if not res:
                logger.warning(f"{site.get('name')} 下载凭证接口无响应：{seed.get('torrent_id')}")
                return None
            try:
                torrents = res.json().get("data") or []
            except ValueError:
                logger.warning(f"{site.get('name')} 下载凭证接口响应解析失败：{seed.get('torrent_id')}")
                return None
            for torrent in torrents:
                if str(torrent.get("info_hash") or "").lower() != info_hash or not torrent.get("downhash"):
                    continue
                download_url = (base_url or "").replace("id={}", "id={id}")
                for placeholder, value in (
                    ("{id}", torrent.get("id")),
                    ("{hash}", torrent.get("downhash")),
                    ("{downHash}", torrent.get("downhash")),
                    ("{uid}", ""),
                    ("{passkey}", ""),
                ):
                    download_url = download_url.replace(placeholder, str(value))
                if "{" in download_url:
                    return None
                download_url = re.sub(r"([&?])hash=", r"\1downhash=", download_url, flags=re.IGNORECASE)
                download_url = re.sub(r"[&?](?:uid|passkey)=", "", download_url, flags=re.IGNORECASE)
                return urljoin(f"{site_url}/", download_url)
        return None

    def __get_site_user_id(self, site: dict) -> Optional[str]:
        """取站点的用户ID，优先读站点配置，缺失时按域名查站点数据。"""
        user_id = str(site.get("uid") or "").strip()
        if user_id.isdigit():
            return user_id
        if not self._site_user_ids:
            self._site_user_ids = {
                row.domain: row.userid
                for row in SiteOper().get_userdata_latest() or []
                if row.domain and row.userid
            }
        for host in (site.get("domain"), urlparse(site.get("url") or "").hostname):
            host = str(host or "").strip().lower()
            if not host:
                continue
            for domain, userid in self._site_user_ids.items():
                domain = str(domain or "").strip().lower()
                if domain and (host == domain or host.endswith(f".{domain}") or domain.endswith(f".{host}")):
                    found = str(userid or "").strip()
                    if found.isdigit():
                        return found
        return None

    def __get_torrent_urls_from_page(self, seed: dict, site: dict) -> list:
        """从详情页面获取候选种子链接。"""
        if not site.get("url"):
            logger.warning(f"站点 {site.get('name')} 未获取站点地址，无法获取种子下载链接")
            return []
        try:
            page_url = self.__details_page_url(seed=seed, site=site)
            logger.info(f"正在获取种子下载链接：{page_url} ...")
            res = RequestUtils(
                cookies=site.get("cookie"),
                ua=self.__site_ua(site),
                proxies=settings.PROXY if site.get("proxy") else None,
            ).get_res(url=page_url)
            if res is None or res.status_code not in (200, 500):
                logger.error(f"获取种子下载链接失败，请求失败：{page_url}，{res.status_code if res else ''}")
                return []
            if "charset=utf-8" in res.text or "charset=UTF-8" in res.text:
                res.encoding = "UTF-8"
            else:
                res.encoding = res.apparent_encoding
            if not res.text:
                logger.warning(f"获取种子下载链接失败，页面内容为空：{page_url}")
                return []
            html = etree.HTML(res.text)
            candidates = []
            for xpath in self._torrent_xpaths:
                for found in html.xpath(xpath):
                    download_url = self.__absolute_url(found, site.get("url"))
                    if download_url and download_url not in candidates \
                            and self.__is_torrent_link(download_url, site.get("url")):
                        candidates.append(download_url)
            if not candidates:
                logger.warning(f"获取种子下载链接失败，未找到下载链接：{page_url}")
                return []
            candidates.sort(key=lambda item: 0 if self.__has_download_credential(item) else 1)
            logger.info(f"获取种子下载链接成功，候选 {len(candidates)} 条")
            return candidates[:self._page_candidate_limit]
        except Exception as e:
            logger.warning(f"获取种子下载链接失败：{str(e)}")
            return []

    def __details_page_url(self, seed: dict, site: dict) -> str:
        """按 IYUU 详情页模板拼装详情页地址，模板缺失或残留占位符时回退默认形态。"""
        template = ""
        if self.iyuu_helper:
            template = (self.iyuu_helper.get_site_pages(seed.get("sid")) or {}).get("details_page") or ""
        template = template or "details.php?id={id}&hit=1"
        torrent_id = str(seed.get("torrent_id"))
        url = template.replace("id={}", "id={id}")
        url = url.replace("{}", torrent_id).replace("{id}", torrent_id)
        if "{" in url:
            url = f"details.php?id={torrent_id}&hit=1"
        return urljoin(site.get("url") or "", url)

    @staticmethod
    def __absolute_url(url: str, site_url: str) -> Optional[str]:
        """把页面里的相对链接补成绝对地址，空值与非 http 协议返回 None。"""
        url = str(url or "").strip()
        if not url or url.lower().startswith(("javascript:", "#", "mailto:")):
            return None
        if url.startswith("http"):
            return url
        return urljoin(site_url or "", url)

    @staticmethod
    def __is_torrent_link(url: str, site_url: str) -> bool:
        """排除跨域链接与静态资源，其余交给 info_hash 校验。"""
        host = urlparse(url).hostname or ""
        site_host = urlparse(site_url or "").hostname or ""
        if not host:
            return False
        if site_host and not (host == site_host or host.endswith(f".{site_host}")
                              or site_host.endswith(f".{host}")):
            return False
        return not re.search(r"\.(?:css|js|png|jpe?g|gif|svg|ico|woff2?)$", urlparse(url).path.lower())

    @staticmethod
    def __has_download_credential(url: str) -> bool:
        """判断链接是否带站点下载凭证。"""
        return bool(re.search(r"[?&](?:passkey|authkey|sign|torrent_pass)=", url, flags=re.IGNORECASE))

    @staticmethod
    def __torrent_info_hash(content: bytes) -> str:
        """从种子文件内容计算 info_hash，只认顶层字典里键为 info 的值。"""
        try:
            if content[:1] != b"d":
                return ""
            pos = 1
            while pos < len(content):
                if content[pos:pos + 1] == b"e":
                    return ""
                colon = content.index(b":", pos)
                key_length = int(content[pos:colon])
                key = content[colon + 1:colon + 1 + key_length]
                value_start = colon + 1 + key_length
                value_end = IYUUAutoSeed.__bencode_end(content, value_start)
                if not value_end:
                    return ""
                if key == b"info":
                    return hashlib.sha1(content[value_start:value_end]).hexdigest()
                pos = value_end
            return ""
        except (ValueError, IndexError):
            return ""

    @staticmethod
    def __bencode_end(content: bytes, pos: int) -> int:
        """返回 pos 处 bencode 值结束后的偏移，无法解析时返回 0。"""
        char = content[pos:pos + 1]
        if char == b"i":
            return content.index(b"e", pos) + 1
        if char.isdigit():
            colon = content.index(b":", pos)
            return colon + 1 + int(content[pos:colon])
        if char not in (b"l", b"d"):
            return 0
        depth, index = 0, pos
        while index < len(content):
            current = content[index:index + 1]
            if current in (b"l", b"d"):
                depth += 1
                index += 1
            elif current == b"e":
                depth -= 1
                index += 1
                if depth == 0:
                    return index
            elif current == b"i":
                index = content.index(b"e", index) + 1
            elif current.isdigit():
                colon = content.index(b":", index)
                index = colon + 1 + int(content[index:colon])
            else:
                return 0
        return 0

    def stop_service(self):
        """退出插件并关闭后台调度器。"""
        try:
            if self._scheduler:
                self._scheduler.remove_all_jobs()
                if self._scheduler.running:
                    self._event.set()
                    self._scheduler.shutdown()
                    self._event.clear()
                self._scheduler = None
        except Exception as e:
            logger.warning(f"停止辅种服务异常：{e}")

    def __custom_sites(self) -> List[Any]:
        """获取自定义站点插件配置的站点列表。"""
        custom_sites = []
        custom_sites_config = self.get_config("CustomSites")
        if custom_sites_config and custom_sites_config.get("enabled"):
            custom_sites = custom_sites_config.get("sites") or []
        return custom_sites

    @eventmanager.register(EventType.SiteDeleted)
    def site_deleted(self, event):
        """响应站点删除事件，同步清理已选辅种站点。"""
        site_id = event.event_data.get("site_id")
        config = self.get_config()
        if config:
            sites = config.get("sites")
            if sites:
                if isinstance(sites, str):
                    sites = [sites]
                if site_id:
                    sites = [site for site in sites if str(site) != str(site_id)]
                else:
                    sites = []
                if len(sites) == 0:
                    self._enabled = False
                self._sites = sites
                self.__update_config()
