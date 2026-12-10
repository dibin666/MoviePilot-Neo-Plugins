<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import type {
  CachesResponse,
  RecheckItem,
  RecordStatus,
  RecordsResponse,
  RunHistoryItem,
  SeedRecord,
  SiteDiagItem,
  StatusPayload,
} from '../types'
import {
  clearCache,
  clearRecords,
  copyText,
  downloaderTypeLabel,
  errorStageLabel,
  fetchCaches,
  fetchRecheck,
  fetchRecords,
  fetchRuns,
  fetchSites,
  fetchStatus,
  formatBytes,
  formatDuration,
  formatShortTime,
  getErrorMessage,
  recheckStateMeta,
  runStatusMeta,
  shortHash,
  siteHealthMeta,
  statusMeta,
  testSite,
  triggerRecheck,
  triggerRun,
  triggerStop,
  triggerLabel,
  unholdSite,
  useHostToast,
} from '../utils/iyuu'

const props = defineProps({
  api: {
    type: Object,
    required: true,
  },
  embedded: {
    type: Boolean,
    default: false,
  },
  showSwitch: {
    type: Boolean,
    default: false,
  },
})

const emit = defineEmits(['close', 'switch'])
const toast = useHostToast()

type WorkbenchTab = 'records' | 'downloaders' | 'sites' | 'runs' | 'caches'
const activeTab = ref<WorkbenchTab>('records')

// 核心概览状态
const status = ref<StatusPayload | null>(null)
const initialLoading = ref(true)
const refreshing = ref(false)
const actionBusy = reactive({
  run: false,
  stop: false,
  recheck: false,
  clearCache: false,
  unholdAll: false,
})

// Tab 1: 辅种明细
const recordFilters = reactive({
  status: 'all',
  downloader: '',
  site: '',
  keyword: '',
  page: 1,
  pageSize: 25,
})
const recordsData = ref<RecordsResponse | null>(null)
const recordsLoading = ref(false)
const expandedRecordIds = reactive(new Set<string>())
const clearingHash = ref('')

// Tab 2: 校验队列
const recheckItems = ref<RecheckItem[]>([])
const recheckLoading = ref(false)

// Tab 3: 站点诊断
const sites = ref<SiteDiagItem[]>([])
const sitesLoading = ref(false)
const siteFilterMode = ref<'all' | 'warning' | 'enabled'>('all')
const siteKeyword = ref('')
const testingDomain = ref('')
const unholdingDomain = ref('')

// Tab 4: 运行历史
const runs = ref<RunHistoryItem[]>([])
const runsLoading = ref(false)
const expandedRunIds = reactive(new Set<string>())

// Tab 5: 缓存管理
const cacheFilters = reactive({
  bucket: 'retry' as 'retry' | 'dead' | 'temp_error' | 'success',
  keyword: '',
  page: 1,
  pageSize: 25,
})
const cachesData = ref<CachesResponse | null>(null)
const cachesLoading = ref(false)

let pollTimer: ReturnType<typeof setInterval> | null = null
let searchDebounce: ReturnType<typeof setTimeout> | null = null
let cacheSearchDebounce: ReturnType<typeof setTimeout> | null = null
let wasRunning = false

const liveCounts = computed(() => {
  if (status.value?.running) return status.value.live.counts
  return (
    status.value?.latest_run?.counts || {
      scanned: 0,
      eligible: 0,
      total: 0,
      realtotal: 0,
      success: 0,
      exist: 0,
      fail: 0,
      cached: 0,
      dead: 0,
      skipped: 0,
    }
  )
})

const headerSubtitle = computed(() => {
  const s = status.value
  if (!s) return '正在加载辅种工作台…'
  if (s.running) {
    return `运行中 · ${s.live.phase_label || '正在执行辅种'}`
  }
  if (!s.enabled) return '插件当前未启用'
  if (!s.configured) return '已启用 · 缺少 IYUU Token 或下载器配置'
  const parts: string[] = []
  if (s.cron) parts.push(`周期 ${s.cron}`)
  else parts.push('手动模式')
  if (s.next_run_time) parts.push(`下次 ${formatShortTime(s.next_run_time)}`)
  if (s.split_mode) parts.push(`主辅分离 → ${s.auto_downloader}`)
  return parts.join(' · ')
})

const recordTotalPages = computed(() => {
  const total = recordsData.value?.total || 0
  return Math.max(1, Math.ceil(total / recordFilters.pageSize))
})

const cacheTotalPages = computed(() => {
  const total = cachesData.value?.total || 0
  return Math.max(1, Math.ceil(total / cacheFilters.pageSize))
})

const filteredSites = computed(() => {
  const kw = siteKeyword.value.trim().toLowerCase()
  return sites.value.filter(s => {
    if (siteFilterMode.value === 'warning' && !['down', 'credential', 'held', 'rate_limited'].includes(s.health)) {
      return false
    }
    if (siteFilterMode.value === 'enabled' && !s.enabled_for_seed) return false
    if (kw) {
      const hay = `${s.name} ${s.domain} ${s.probe_note} ${s.last_error}`.toLowerCase()
      if (!hay.includes(kw)) return false
    }
    return true
  })
})

const RECORD_STATUS_PILLS = [
  { key: 'all', label: '全部' },
  { key: 'success', label: '辅种成功' },
  { key: 'failed', label: '全部失败' },
  { key: 'fail_retry', label: '待重试' },
  { key: 'fail_dead', label: '判定失效' },
  { key: 'fail_temp', label: '暂态/凭据/下载器' },
]

// ------------------------------------------------------------------ //
// 数据加载
// ------------------------------------------------------------------ //

async function loadStatus(silent = false) {
  if (!silent) refreshing.value = true
  try {
    const data = await fetchStatus(props.api)
    if (data) {
      const justFinished = wasRunning && !data.running
      wasRunning = data.running
      status.value = data
      syncPolling()
      if (justFinished) {
        void refreshActiveTab(true)
      }
    }
  } catch (err) {
    if (!silent) toast.error(getErrorMessage(err, '获取辅种状态失败'))
  } finally {
    initialLoading.value = false
    if (!silent) refreshing.value = false
  }
}

async function loadRecords(silent = false) {
  if (!silent) recordsLoading.value = true
  try {
    const data = await fetchRecords(props.api, {
      status: recordFilters.status,
      downloader: recordFilters.downloader || undefined,
      site: recordFilters.site || undefined,
      keyword: recordFilters.keyword.trim() || undefined,
      page: recordFilters.page,
      page_size: recordFilters.pageSize,
    })
    if (data) recordsData.value = data
  } catch (err) {
    if (!silent) toast.error(getErrorMessage(err, '加载辅种明细失败'))
  } finally {
    if (!silent) recordsLoading.value = false
  }
}

async function loadRecheck(silent = false) {
  if (!silent) recheckLoading.value = true
  try {
    const data = await fetchRecheck(props.api)
    recheckItems.value = data.items
  } catch (err) {
    if (!silent) toast.error(getErrorMessage(err, '加载校验队列失败'))
  } finally {
    if (!silent) recheckLoading.value = false
  }
}

async function loadSites(silent = false) {
  if (!silent) sitesLoading.value = true
  try {
    sites.value = await fetchSites(props.api)
  } catch (err) {
    if (!silent) toast.error(getErrorMessage(err, '加载站点诊断失败'))
  } finally {
    if (!silent) sitesLoading.value = false
  }
}

async function loadRuns(silent = false) {
  if (!silent) runsLoading.value = true
  try {
    runs.value = await fetchRuns(props.api, 30)
  } catch (err) {
    if (!silent) toast.error(getErrorMessage(err, '加载运行历史失败'))
  } finally {
    if (!silent) runsLoading.value = false
  }
}

async function loadCaches(silent = false) {
  if (!silent) cachesLoading.value = true
  try {
    const data = await fetchCaches(props.api, {
      cache_type: cacheFilters.bucket,
      keyword: cacheFilters.keyword.trim() || undefined,
      page: cacheFilters.page,
      page_size: cacheFilters.pageSize,
    })
    if (data) cachesData.value = data
  } catch (err) {
    if (!silent) toast.error(getErrorMessage(err, '加载缓存列表失败'))
  } finally {
    if (!silent) cachesLoading.value = false
  }
}

async function refreshActiveTab(silent = false) {
  if (activeTab.value === 'records') await loadRecords(silent)
  else if (activeTab.value === 'downloaders') await loadRecheck(silent)
  else if (activeTab.value === 'sites') await loadSites(silent)
  else if (activeTab.value === 'runs') await loadRuns(silent)
  else if (activeTab.value === 'caches') await loadCaches(silent)
}

async function refreshAll() {
  refreshing.value = true
  try {
    await Promise.all([loadStatus(true), refreshActiveTab(true)])
  } finally {
    refreshing.value = false
  }
}

function stopPolling() {
  if (pollTimer) {
    clearInterval(pollTimer)
    pollTimer = null
  }
}

function syncPolling() {
  stopPolling()
  if (status.value?.running) {
    pollTimer = setInterval(() => {
      void loadStatus(true)
      if (activeTab.value === 'records') void loadRecords(true)
    }, 2500)
  }
}

// ------------------------------------------------------------------ //
// 操作响应
// ------------------------------------------------------------------ //

async function handleRun(clearCacheFlag = false) {
  if (actionBusy.run) return
  actionBusy.run = true
  try {
    const res = await triggerRun(props.api, clearCacheFlag)
    if (res.success) {
      toast.success(res.message || '已启动辅种任务')
      setTimeout(() => void loadStatus(true), 400)
    } else {
      toast.warning(res.message || '启动失败')
    }
  } catch (err) {
    toast.error(getErrorMessage(err, '触发辅种失败'))
  } finally {
    actionBusy.run = false
  }
}

async function handleStop() {
  if (actionBusy.stop) return
  actionBusy.stop = true
  try {
    const res = await triggerStop(props.api)
    if (res.success) toast.info(res.message || '已发送停止信号')
    else toast.warning(res.message || '停止失败')
    setTimeout(() => void loadStatus(true), 500)
  } catch (err) {
    toast.error(getErrorMessage(err, '停止任务失败'))
  } finally {
    actionBusy.stop = false
  }
}

async function handleRecheckNow() {
  if (actionBusy.recheck) return
  actionBusy.recheck = true
  try {
    const res = await triggerRecheck(props.api)
    if (res.success) toast.success(res.message || '已完成校验检查')
    else toast.warning(res.message || '检查失败')
    await Promise.all([loadStatus(true), loadRecheck(true)])
    if (activeTab.value === 'records') void loadRecords(true)
  } catch (err) {
    toast.error(getErrorMessage(err, '检查校验队列失败'))
  } finally {
    actionBusy.recheck = false
  }
}

async function handleClearSingleHash(hash: string) {
  if (!hash || clearingHash.value) return
  clearingHash.value = hash
  try {
    const res = await clearCache(props.api, { info_hash: hash })
    if (res.success) {
      toast.success(res.message || '已移出缓存，下轮将重试')
      await loadStatus(true)
      if (activeTab.value === 'caches') await loadCaches(true)
    } else {
      toast.warning(res.message || '操作失败')
    }
  } catch (err) {
    toast.error(getErrorMessage(err, '移除缓存失败'))
  } finally {
    clearingHash.value = ''
  }
}

async function handleClearCacheBucket(scope: string, label: string) {
  if (actionBusy.clearCache) return
  actionBusy.clearCache = true
  try {
    const res = await clearCache(props.api, { scope })
    if (res.success) {
      toast.success(res.message || `已清理${label}`)
      await Promise.all([loadStatus(true), loadCaches(true)])
    } else {
      toast.warning(res.message || '清理缓存失败')
    }
  } catch (err) {
    toast.error(getErrorMessage(err, '清理缓存失败'))
  } finally {
    actionBusy.clearCache = false
  }
}

async function handleClearRecords(scope: 'all' | 'failed' | 'success') {
  try {
    const res = await clearRecords(props.api, scope)
    if (res.success) {
      toast.success(res.message || '已清理辅种记录')
      recordFilters.page = 1
      await Promise.all([loadStatus(true), loadRecords(true)])
    }
  } catch (err) {
    toast.error(getErrorMessage(err, '清理记录失败'))
  }
}

async function handleTestSite(site: SiteDiagItem) {
  if (testingDomain.value) return
  testingDomain.value = site.domain
  try {
    const res = await testSite(props.api, { domain: site.domain, url: site.url })
    if (res.success) toast.success(res.message || `${site.name} 连通正常`)
    else toast.error(res.message || `${site.name} 连接失败`)
    await Promise.all([loadSites(true), loadStatus(true)])
  } catch (err) {
    toast.error(getErrorMessage(err, '测试站点失败'))
  } finally {
    testingDomain.value = ''
  }
}

async function handleUnholdSite(domain = '') {
  if (domain) unholdingDomain.value = domain
  else actionBusy.unholdAll = true
  try {
    const res = await unholdSite(props.api, domain)
    if (res.success) toast.success(res.message || '已解除熔断')
    else toast.warning(res.message || '解除失败')
    await Promise.all([loadSites(true), loadStatus(true)])
  } catch (err) {
    toast.error(getErrorMessage(err, '解除站点熔断失败'))
  } finally {
    unholdingDomain.value = ''
    actionBusy.unholdAll = false
  }
}

function toggleRecordExpand(id: string) {
  if (expandedRecordIds.has(id)) expandedRecordIds.delete(id)
  else expandedRecordIds.add(id)
}

function toggleRunExpand(id: string) {
  if (expandedRunIds.has(id)) expandedRunIds.delete(id)
  else expandedRunIds.add(id)
}

async function handleCopy(text: string, label: string) {
  const ok = await copyText(text)
  if (ok) toast.success(`已复制${label}`)
  else toast.error('复制失败，请检查剪贴板权限')
}

function selectRecordStatus(key: string) {
  recordFilters.status = key
  recordFilters.page = 1
  void loadRecords()
}

function selectCacheBucket(bucket: 'retry' | 'dead' | 'temp_error' | 'success') {
  cacheFilters.bucket = bucket
  cacheFilters.page = 1
  void loadCaches()
}

function jumpToTab(tab: WorkbenchTab, filterStatus?: string) {
  activeTab.value = tab
  if (tab === 'records' && filterStatus) {
    recordFilters.status = filterStatus
    recordFilters.page = 1
    void loadRecords()
  }
}

function countForStatusPill(key: string): number {
  const c = recordsData.value?.counts
  if (!c) return 0
  return (c as any)[key] ?? 0
}

function isFailedStatus(st: RecordStatus | string): boolean {
  return st !== 'success'
}

watch(activeTab, () => {
  void refreshActiveTab(false)
})

watch(
  () => [recordFilters.downloader, recordFilters.site],
  () => {
    recordFilters.page = 1
    void loadRecords()
  },
)

watch(
  () => recordFilters.keyword,
  () => {
    if (searchDebounce) clearTimeout(searchDebounce)
    searchDebounce = setTimeout(() => {
      recordFilters.page = 1
      void loadRecords()
    }, 260)
  },
)

watch(
  () => cacheFilters.keyword,
  () => {
    if (cacheSearchDebounce) clearTimeout(cacheSearchDebounce)
    cacheSearchDebounce = setTimeout(() => {
      cacheFilters.page = 1
      void loadCaches()
    }, 260)
  },
)

onMounted(() => {
  void loadStatus(false)
  void loadRecords(false)
})

onBeforeUnmount(() => {
  stopPolling()
  if (searchDebounce) clearTimeout(searchDebounce)
  if (cacheSearchDebounce) clearTimeout(cacheSearchDebounce)
})
</script>

<template>
  <div class="iy-wb" :class="{ 'iy-wb--embedded': embedded }">
    <!-- 侧栏全页页头（嵌入详情弹窗时不重复绘制标题栏） -->
    <div v-if="!embedded" class="iy-header">
      <div class="iy-header__lead">
        <span class="iy-header__icon">
          <v-icon icon="mdi-seed-outline" size="18" />
        </span>
        <div class="iy-header__copy">
          <div class="iy-header__title-row">
            <span class="iy-header__title">IYUU自动辅种</span>
            <span
              v-if="status"
              class="iy-pill"
              :class="
                status.running
                  ? 'iy-pill--primary'
                  : status.enabled && status.configured
                    ? 'iy-pill--success'
                    : 'iy-pill--neutral'
              "
            >
              <span v-if="status.running" class="iy-pulse-dot" />
              {{ status.running ? '运行中' : status.enabled && status.configured ? '已就绪' : status.enabled ? '待完善配置' : '未启用' }}
            </span>
          </div>
          <div class="iy-header__sub">{{ headerSubtitle }}</div>
        </div>
      </div>

      <div class="iy-header__actions">
        <v-btn
          v-if="status?.running"
          size="small"
          color="error"
          variant="tonal"
          prepend-icon="mdi-stop"
          :loading="actionBusy.stop"
          @click="handleStop"
        >
          停止任务
        </v-btn>
        <template v-else>
          <v-btn
            size="small"
            color="primary"
            variant="flat"
            prepend-icon="mdi-play"
            :loading="actionBusy.run"
            :disabled="!status?.configured"
            @click="handleRun(false)"
          >
            立即辅种
          </v-btn>
          <v-menu location="bottom end">
            <template #activator="{ props: menuProps }">
              <v-btn icon="mdi-dots-vertical" variant="text" size="small" title="更多操作" v-bind="menuProps" />
            </template>
            <v-list density="compact" min-width="190">
              <v-list-item
                prepend-icon="mdi-broom"
                title="清空缓存并立即辅种"
                :disabled="!status?.configured"
                @click="handleRun(true)"
              />
              <v-list-item
                prepend-icon="mdi-clock-check-outline"
                title="立即检查校验队列"
                @click="handleRecheckNow"
              />
              <v-list-item
                prepend-icon="mdi-shield-check-outline"
                title="解除全部站点熔断"
                @click="handleUnholdSite('')"
              />
            </v-list>
          </v-menu>
        </template>
        <v-btn
          size="small"
          variant="tonal"
          prepend-icon="mdi-clock-check-outline"
          :loading="actionBusy.recheck"
          @click="handleRecheckNow"
        >
          检查校验
          <span v-if="status && status.recheck_pending > 0" class="iy-btn-badge">{{ status.recheck_pending }}</span>
        </v-btn>
        <v-btn
          icon="mdi-refresh"
          variant="text"
          size="small"
          title="刷新数据"
          :loading="refreshing"
          @click="refreshAll"
        />
      </div>
    </div>

    <!-- 详情弹窗内的轻量操作条（无重复大标题） -->
    <div v-else class="iy-embedded-bar">
      <div class="iy-embedded-bar__status">
        <span
          class="iy-dot"
          :class="
            status?.running
              ? 'is-primary'
              : status?.enabled && status?.configured
                ? 'is-success'
                : 'is-neutral'
          "
        />
        <span class="iy-embedded-bar__text">{{ headerSubtitle }}</span>
      </div>
      <div class="iy-embedded-bar__actions">
        <v-btn
          v-if="status?.running"
          size="small"
          color="error"
          variant="tonal"
          prepend-icon="mdi-stop"
          :loading="actionBusy.stop"
          @click="handleStop"
        >
          停止
        </v-btn>
        <v-btn
          v-else
          size="small"
          color="primary"
          variant="flat"
          prepend-icon="mdi-play"
          :loading="actionBusy.run"
          :disabled="!status?.configured"
          @click="handleRun(false)"
        >
          立即辅种
        </v-btn>
        <v-btn
          size="small"
          variant="tonal"
          prepend-icon="mdi-clock-check-outline"
          :loading="actionBusy.recheck"
          @click="handleRecheckNow"
        >
          检查校验
          <span v-if="status && status.recheck_pending > 0" class="iy-btn-badge">{{ status.recheck_pending }}</span>
        </v-btn>
        <v-btn
          icon="mdi-refresh"
          variant="text"
          size="small"
          title="刷新"
          :loading="refreshing"
          @click="refreshAll"
        />
      </div>
    </div>

    <!-- 加载骨架 -->
    <div v-if="initialLoading" class="iy-loading-box">
      <v-progress-circular indeterminate color="primary" size="28" width="2" />
      <span>正在读取 IYUU 辅种状态与明细…</span>
    </div>

    <template v-else-if="status">
      <!-- 未配置完整提示条 -->
      <div v-if="!status.configured" class="iy-inline-note iy-inline-note--warn">
        <v-icon icon="mdi-alert-outline" size="17" class="iy-inline-note__icon" />
        <div class="iy-inline-note__body">
          <span>
            尚未完成基础配置（{{ !status.has_token ? '缺少 IYUU Token' : '未选择源下载器' }}），请先在插件配置中补充后即可开始辅种。
          </span>
          <v-btn
            v-if="embedded && showSwitch"
            size="x-small"
            variant="tonal"
            color="warning"
            class="ms-2"
            @click="emit('switch')"
          >
            去配置
          </v-btn>
        </div>
      </div>

      <!-- 实时运行进度条 -->
      <div v-if="status.running" class="iy-live-banner">
        <div class="iy-live-banner__head">
          <div class="iy-live-banner__lead">
            <span class="iy-pulse-dot iy-pulse-dot--lg" />
            <span class="iy-live-banner__phase">{{ status.live.phase_label || '正在执行辅种任务' }}</span>
            <span v-if="status.live.current_downloader" class="iy-flow-chip">
              {{ status.live.current_downloader }}
              <template v-if="status.live.target_downloader && status.live.target_downloader !== status.live.current_downloader">
                <v-icon icon="mdi-arrow-right" size="13" />
                {{ status.live.target_downloader }}
              </template>
            </span>
          </div>
          <div class="iy-live-banner__meta">
            <span v-if="status.live.total_batches > 0">
              批次 {{ status.live.processed_batches }}/{{ status.live.total_batches }}
            </span>
            <span>开始于 {{ formatShortTime(status.live.started_at) }}</span>
          </div>
        </div>
        <v-progress-linear
          :indeterminate="!status.live.total_batches"
          :model-value="status.live.total_batches ? (status.live.processed_batches / status.live.total_batches) * 100 : 0"
          color="primary"
          height="5"
          rounded
          class="my-2"
        />
        <div class="iy-live-banner__stats">
          <span>已扫描 {{ status.live.scanned_torrents }}</span>
          <span>待查 {{ status.live.eligible_torrents }}</span>
          <span class="is-ok">成功 {{ status.live.counts.success }}</span>
          <span>已存在 {{ status.live.counts.exist }}</span>
          <span :class="{ 'is-err': status.live.counts.fail > 0 }">失败 {{ status.live.counts.fail }}</span>
          <span>跳过 {{ status.live.counts.skipped }}</span>
        </div>
      </div>

      <!-- 顶部 5 宫格 KPI 概览 -->
      <div class="iy-kpi-grid">
        <button type="button" class="iy-kpi-card" @click="jumpToTab('records', 'success')">
          <div class="iy-kpi-card__top">
            <span class="iy-kpi-card__label">{{ status.running ? '本轮成功' : '最近一轮成功' }}</span>
            <v-icon icon="mdi-check-circle-outline" size="16" class="is-success" />
          </div>
          <div class="iy-kpi-card__val is-success">{{ liveCounts.success }}</div>
          <div class="iy-kpi-card__sub">最近留存成功 {{ status.recent_summary.success }} 条</div>
        </button>

        <button type="button" class="iy-kpi-card" @click="jumpToTab('records', 'failed')">
          <div class="iy-kpi-card__top">
            <span class="iy-kpi-card__label">{{ status.running ? '本轮失败' : '最近一轮失败' }}</span>
            <v-icon icon="mdi-alert-circle-outline" size="16" :class="liveCounts.fail > 0 ? 'is-error' : 'is-muted'" />
          </div>
          <div class="iy-kpi-card__val" :class="{ 'is-error': liveCounts.fail > 0 }">{{ liveCounts.fail }}</div>
          <div class="iy-kpi-card__sub">
            待重试 {{ liveCounts.cached }} · 判定失效 {{ liveCounts.dead }}
          </div>
        </button>

        <button type="button" class="iy-kpi-card" @click="jumpToTab('runs')">
          <div class="iy-kpi-card__top">
            <span class="iy-kpi-card__label">已存在 / 跳过</span>
            <v-icon icon="mdi-format-list-checks" size="16" class="is-muted" />
          </div>
          <div class="iy-kpi-card__val">
            {{ liveCounts.exist }}<span class="iy-kpi-card__slash"> / {{ liveCounts.skipped }}</span>
          </div>
          <div class="iy-kpi-card__sub">
            IYUU 返回 {{ liveCounts.total }} · 实际匹配 {{ liveCounts.realtotal }}
          </div>
        </button>

        <button type="button" class="iy-kpi-card" @click="jumpToTab('downloaders')">
          <div class="iy-kpi-card__top">
            <span class="iy-kpi-card__label">待校验队列</span>
            <v-icon
              icon="mdi-clock-check-outline"
              size="16"
              :class="status.recheck_pending > 0 ? 'is-info' : 'is-muted'"
            />
          </div>
          <div class="iy-kpi-card__val" :class="{ 'is-info': status.recheck_pending > 0 }">
            {{ status.recheck_pending }}
          </div>
          <div class="iy-kpi-card__sub">
            在线下载器 {{ status.downloaders.filter(d => d.active).length }}/{{ status.downloaders.length }}
          </div>
        </button>

        <button type="button" class="iy-kpi-card" @click="jumpToTab('sites')">
          <div class="iy-kpi-card__top">
            <span class="iy-kpi-card__label">站点与缓存</span>
            <v-icon
              :icon="status.site_summary.warning > 0 ? 'mdi-shield-alert-outline' : 'mdi-web-check'"
              size="16"
              :class="status.site_summary.warning > 0 ? 'is-warning' : 'is-success'"
            />
          </div>
          <div class="iy-kpi-card__val" :class="{ 'is-warning': status.site_summary.warning > 0 }">
            {{ status.site_summary.warning > 0 ? `${status.site_summary.warning} 异常` : '全部正常' }}
          </div>
          <div class="iy-kpi-card__sub">
            缓存 {{ status.cache_counts.success }} 成 / {{ status.cache_counts.retry }} 试 / {{ status.cache_counts.dead }} 死
          </div>
        </button>
      </div>

      <!-- NEO 分段主导航 -->
      <div class="iy-nav-row">
        <div class="iy-segmented" role="tablist">
          <button
            type="button"
            class="iy-segmented__btn"
            :class="{ 'is-active': activeTab === 'records' }"
            @click="activeTab = 'records'"
          >
            <v-icon icon="mdi-view-list-outline" size="15" class="iy-segmented__icon" />
            <span>辅种明细</span>
            <span v-if="status.recent_summary.total > 0" class="iy-tab-count">{{ status.recent_summary.total }}</span>
          </button>

          <button
            type="button"
            class="iy-segmented__btn"
            :class="{ 'is-active': activeTab === 'downloaders' }"
            @click="activeTab = 'downloaders'"
          >
            <v-icon icon="mdi-server-outline" size="15" class="iy-segmented__icon" />
            <span>下载器与校验</span>
            <span v-if="status.recheck_pending > 0" class="iy-tab-count iy-tab-count--info">
              {{ status.recheck_pending }}
            </span>
          </button>

          <button
            type="button"
            class="iy-segmented__btn"
            :class="{ 'is-active': activeTab === 'sites' }"
            @click="activeTab = 'sites'"
          >
            <v-icon icon="mdi-web" size="15" class="iy-segmented__icon" />
            <span>站点诊断</span>
            <span v-if="status.site_summary.warning > 0" class="iy-tab-count iy-tab-count--err">
              {{ status.site_summary.warning }}
            </span>
          </button>

          <button
            type="button"
            class="iy-segmented__btn"
            :class="{ 'is-active': activeTab === 'runs' }"
            @click="activeTab = 'runs'"
          >
            <v-icon icon="mdi-history" size="15" class="iy-segmented__icon" />
            <span>运行历史</span>
          </button>

          <button
            type="button"
            class="iy-segmented__btn"
            :class="{ 'is-active': activeTab === 'caches' }"
            @click="activeTab = 'caches'"
          >
            <v-icon icon="mdi-database-outline" size="15" class="iy-segmented__icon" />
            <span>缓存管理</span>
            <span v-if="status.cache_counts.retry + status.cache_counts.dead > 0" class="iy-tab-count">
              {{ status.cache_counts.retry + status.cache_counts.dead }}
            </span>
          </button>
        </div>
      </div>

      <!-- ============================================================== -->
      <!-- Tab 1: 辅种明细（最近辅种种子、注入下载器、失败详情诊断） -->
      <!-- ============================================================== -->
      <div v-if="activeTab === 'records'" class="iy-panel">
        <!-- 筛选条 -->
        <div class="iy-toolbar">
          <div class="iy-filter-pills">
            <button
              v-for="pill in RECORD_STATUS_PILLS"
              :key="pill.key"
              type="button"
              class="iy-filter-pill"
              :class="{ 'is-active': recordFilters.status === pill.key }"
              @click="selectRecordStatus(pill.key)"
            >
              <span>{{ pill.label }}</span>
              <span class="iy-filter-pill__num">{{ countForStatusPill(pill.key) }}</span>
            </button>
          </div>

          <div class="iy-toolbar__inputs">
            <v-select
              v-model="recordFilters.downloader"
              :items="recordsData?.filters.downloaders || []"
              placeholder="全部下载器"
              clearable
              density="compact"
              variant="outlined"
              hide-details
              class="iy-toolbar__select"
            />
            <v-select
              v-model="recordFilters.site"
              :items="recordsData?.filters.sites || []"
              placeholder="全部站点"
              clearable
              density="compact"
              variant="outlined"
              hide-details
              class="iy-toolbar__select"
            />
            <v-text-field
              v-model="recordFilters.keyword"
              placeholder="搜索种子名 / Hash / 路径 / 错误原因"
              prepend-inner-icon="mdi-magnify"
              clearable
              density="compact"
              variant="outlined"
              hide-details
              class="iy-toolbar__search"
            />
            <v-menu location="bottom end">
              <template #activator="{ props: menuProps }">
                <v-btn icon="mdi-delete-sweep-outline" size="small" variant="text" title="清理记录" v-bind="menuProps" />
              </template>
              <v-list density="compact" min-width="160">
                <v-list-item title="仅清空失败记录" @click="handleClearRecords('failed')" />
                <v-list-item title="仅清空成功记录" @click="handleClearRecords('success')" />
                <v-list-item title="清空全部记录" @click="handleClearRecords('all')" />
              </v-list>
            </v-menu>
          </div>
        </div>

        <div v-if="recordsLoading && !recordsData" class="iy-empty-panel">
          <v-progress-circular indeterminate color="primary" size="24" width="2" />
        </div>

        <div v-else-if="!recordsData?.items.length" class="iy-empty-panel">
          <v-icon icon="mdi-seed-outline" size="30" />
          <div class="iy-empty-panel__title">暂无匹配的辅种记录</div>
          <div class="iy-empty-panel__desc">
            {{ recordFilters.status !== 'all' || recordFilters.keyword || recordFilters.downloader || recordFilters.site
              ? '尝试放宽筛选条件，或等待下一轮辅种任务产生新记录。'
              : '点击右上角「立即辅种」执行一轮任务后，这里将展示每个种子的注入状态与失败详情。' }}
          </div>
        </div>

        <div v-else class="iy-record-list">
          <div
            v-for="rec in recordsData.items"
            :key="rec.id"
            class="iy-record"
            :class="{
              'is-expanded': expandedRecordIds.has(rec.id),
              'is-failed': isFailedStatus(rec.status),
            }"
          >
            <!-- 主行（点击展开详情） -->
            <div class="iy-record__head" @click="toggleRecordExpand(rec.id)">
              <span class="iy-record__status-icon" :class="`is-${statusMeta(rec.status).tone}`">
                <v-icon :icon="statusMeta(rec.status).icon" size="17" />
              </span>

              <div class="iy-record__main">
                <div class="iy-record__title-line">
                  <span class="iy-record__name" :title="rec.torrent_name || rec.target_hash">
                    {{ rec.torrent_name || shortHash(rec.target_hash) }}
                  </span>
                  <span v-if="rec.repacked" class="iy-tag iy-tag--info" title="站点重打包种子，实际 Hash 与原目标不同">
                    重打包
                  </span>
                  <span v-if="rec.size_bytes" class="iy-record__size">{{ formatBytes(rec.size_bytes) }}</span>
                </div>

                <div class="iy-record__meta-line">
                  <!-- 状态徽章 -->
                  <span class="iy-badge" :class="`iy-badge--${statusMeta(rec.status).tone}`">
                    {{ statusMeta(rec.status).label }}
                    <template v-if="rec.status === 'fail_retry' && rec.retry_max > 0">
                      ({{ rec.retry_tries }}/{{ rec.retry_max }})
                    </template>
                  </span>

                  <!-- 站点 -->
                  <span class="iy-meta-chip">
                    <v-icon icon="mdi-web" size="12" />
                    {{ rec.site_name || rec.site_domain || '未知站点' }}
                  </span>

                  <!-- 注入下载器流向 -->
                  <span class="iy-meta-chip iy-meta-chip--dl">
                    <v-icon icon="mdi-server-outline" size="12" />
                    <template v-if="rec.source_downloader && rec.source_downloader !== rec.target_downloader">
                      <span>{{ rec.source_downloader }}</span>
                      <v-icon icon="mdi-arrow-right" size="11" />
                      <strong>{{ rec.target_downloader }}</strong>
                    </template>
                    <template v-else>
                      <strong>{{ rec.target_downloader || rec.source_downloader }}</strong>
                    </template>
                    <span class="iy-dl-kind">{{ downloaderTypeLabel(rec.downloader_type) }}</span>
                  </span>

                  <!-- 成功时：校验/做种状态 + 分类 + 标签 -->
                  <template v-if="rec.status === 'success'">
                    <span class="iy-badge" :class="`iy-badge--${recheckStateMeta(rec.recheck_state).tone}`">
                      {{ recheckStateMeta(rec.recheck_state).label }}
                    </span>
                    <span v-if="rec.category" class="iy-meta-chip">
                      <v-icon icon="mdi-folder-outline" size="12" />
                      {{ rec.category }}
                    </span>
                    <span v-for="t in (rec.tags || []).slice(0, 3)" :key="t" class="iy-tag">
                      {{ t }}
                    </span>
                  </template>

                  <!-- 失败时：阶段 + 简短错误原因 -->
                  <template v-else>
                    <span class="iy-meta-chip">{{ errorStageLabel(rec.error_stage) }}</span>
                    <span v-if="rec.error_brief" class="iy-err-summary">
                      {{ rec.error_brief }}
                    </span>
                  </template>
                </div>
              </div>

              <div class="iy-record__right">
                <span class="iy-record__time">{{ formatShortTime(rec.timestamp) }}</span>
                <v-icon
                  :icon="expandedRecordIds.has(rec.id) ? 'mdi-chevron-up' : 'mdi-chevron-down'"
                  size="18"
                  class="iy-record__chevron"
                />
              </div>
            </div>

            <!-- 展开详情抽屉 -->
            <div v-if="expandedRecordIds.has(rec.id)" class="iy-record__detail">
              <!-- 失败详情诊断框 -->
              <div v-if="isFailedStatus(rec.status)" class="iy-fail-box">
                <div class="iy-fail-box__head">
                  <div class="iy-fail-box__title">
                    <v-icon icon="mdi-alert-octagon-outline" size="15" />
                    <span>失败诊断详情</span>
                    <span v-if="rec.error_code" class="iy-badge iy-badge--error">HTTP {{ rec.error_code }}</span>
                    <span class="iy-meta-chip">{{ errorStageLabel(rec.error_stage) }}</span>
                  </div>
                  <v-btn
                    v-if="rec.target_hash"
                    size="x-small"
                    variant="tonal"
                    color="primary"
                    prepend-icon="mdi-backup-restore"
                    :loading="clearingHash === rec.target_hash"
                    @click.stop="handleClearSingleHash(rec.target_hash)"
                  >
                    移出缓存以便下轮重试
                  </v-btn>
                </div>

                <div class="iy-fail-grid">
                  <div class="iy-kv">
                    <span class="iy-kv__k">原始原因</span>
                    <span class="iy-kv__v iy-kv__v--err">{{ rec.error_reason || '未返回原因' }}</span>
                  </div>
                  <div v-if="rec.error_detail" class="iy-kv">
                    <span class="iy-kv__k">站点探测/说明</span>
                    <span class="iy-kv__v">{{ rec.error_detail }}</span>
                  </div>
                  <div v-if="rec.masked_url" class="iy-kv">
                    <span class="iy-kv__k">请求路径（已脱敏）</span>
                    <span class="iy-kv__v iy-mono">{{ rec.masked_url }}</span>
                  </div>
                  <div class="iy-kv">
                    <span class="iy-kv__k">重试处置</span>
                    <span class="iy-kv__v">
                      <template v-if="rec.status === 'fail_dead'">已判定永久失效，不再自动请求（可点击右侧按钮移出缓存强制重试）</template>
                      <template v-else-if="rec.status === 'fail_retry'">
                        已尝试 {{ rec.retry_tries }}/{{ rec.retry_max }} 次，距上次至少间隔 6 小时后自动复验
                      </template>
                      <template v-else-if="rec.status === 'fail_credential'">
                        疑似凭据/Cookie/API Key 异常，本轮已停用该站，修复站点配置后下轮恢复
                      </template>
                      <template v-else>暂态异常，仅本轮跳过，下一轮自动重试</template>
                    </span>
                  </div>
                </div>
              </div>

              <!-- 种子与注入明细网格 -->
              <div class="iy-detail-grid">
                <div class="iy-kv">
                  <span class="iy-kv__k">目标 InfoHash</span>
                  <span class="iy-kv__v iy-mono">
                    {{ rec.target_hash || '—' }}
                    <button
                      v-if="rec.target_hash"
                      type="button"
                      class="iy-copy-btn"
                      title="复制目标 Hash"
                      @click.stop="handleCopy(rec.target_hash, '目标 InfoHash')"
                    >
                      <v-icon icon="mdi-content-copy" size="13" />
                    </button>
                  </span>
                </div>

                <div v-if="rec.source_hash && rec.source_hash !== rec.target_hash" class="iy-kv">
                  <span class="iy-kv__k">源种子 InfoHash</span>
                  <span class="iy-kv__v iy-mono">
                    {{ rec.source_hash }}
                    <button
                      type="button"
                      class="iy-copy-btn"
                      title="复制源 Hash"
                      @click.stop="handleCopy(rec.source_hash, '源种子 Hash')"
                    >
                      <v-icon icon="mdi-content-copy" size="13" />
                    </button>
                  </span>
                </div>

                <div v-if="rec.actual_hash && rec.actual_hash !== rec.target_hash" class="iy-kv">
                  <span class="iy-kv__k">实际注入 Hash</span>
                  <span class="iy-kv__v iy-mono">
                    {{ rec.actual_hash }}
                    <button
                      type="button"
                      class="iy-copy-btn"
                      title="复制实际注入 Hash"
                      @click.stop="handleCopy(rec.actual_hash, '实际注入 Hash')"
                    >
                      <v-icon icon="mdi-content-copy" size="13" />
                    </button>
                  </span>
                </div>

                <div class="iy-kv">
                  <span class="iy-kv__k">注入下载器</span>
                  <span class="iy-kv__v">
                    {{ rec.source_downloader || '—' }}
                    <template v-if="rec.target_downloader && rec.target_downloader !== rec.source_downloader">
                      → {{ rec.target_downloader }}（主辅分离）
                    </template>
                    · {{ rec.downloader_type || 'unknown' }}
                  </span>
                </div>

                <div class="iy-kv">
                  <span class="iy-kv__k">保存路径</span>
                  <span class="iy-kv__v iy-mono">{{ rec.save_path || '下载器默认路径' }}</span>
                </div>

                <div class="iy-kv">
                  <span class="iy-kv__k">站点与种子 ID</span>
                  <span class="iy-kv__v">
                    {{ rec.site_name }} ({{ rec.site_domain || '—' }})
                    <template v-if="rec.torrent_id"> · #{{ rec.torrent_id }}</template>
                    <a
                      v-if="rec.details_url"
                      :href="rec.details_url"
                      target="_blank"
                      rel="noopener noreferrer"
                      class="iy-ext-link"
                      @click.stop
                    >
                      打开详情页
                      <v-icon icon="mdi-open-in-new" size="12" />
                    </a>
                  </span>
                </div>

                <div v-if="rec.status === 'success'" class="iy-kv">
                  <span class="iy-kv__k">校验与标签</span>
                  <span class="iy-kv__v">
                    {{ recheckStateMeta(rec.recheck_state).label }}
                    <template v-if="rec.skip_verify"> · 跳过校验{{ rec.auto_start ? '(自动开始)' : '(需手动开始)' }}</template>
                    <template v-if="rec.category"> · 分类：{{ rec.category }}</template>
                    <template v-if="rec.tags?.length"> · 标签：{{ rec.tags.join(', ') }}</template>
                  </span>
                </div>

                <div class="iy-kv">
                  <span class="iy-kv__k">记录时间 / 轮次</span>
                  <span class="iy-kv__v iy-mono">{{ rec.timestamp }} · {{ rec.run_id || '—' }}</span>
                </div>
              </div>
            </div>
          </div>

          <!-- 分页 -->
          <div v-if="recordTotalPages > 1" class="iy-pager">
            <span class="iy-pager__info">共 {{ recordsData.total }} 条 · 第 {{ recordFilters.page }}/{{ recordTotalPages }} 页</span>
            <div class="iy-pager__btns">
              <v-btn
                size="x-small"
                variant="outlined"
                icon="mdi-chevron-left"
                :disabled="recordFilters.page <= 1"
                @click="recordFilters.page -= 1; void loadRecords()"
              />
              <v-btn
                size="x-small"
                variant="outlined"
                icon="mdi-chevron-right"
                :disabled="recordFilters.page >= recordTotalPages"
                @click="recordFilters.page += 1; void loadRecords()"
              />
            </div>
          </div>
        </div>
      </div>

      <!-- ============================================================== -->
      <!-- Tab 2: 下载器与校验队列 -->
      <!-- ============================================================== -->
      <div v-else-if="activeTab === 'downloaders'" class="iy-panel">
        <div class="iy-subhead">
          <div class="iy-subhead__title">下载器状态与注入统计</div>
          <div class="iy-policy-tags">
            <span class="iy-tag">{{ status.split_mode ? `主辅分离 → ${status.auto_downloader}` : '同下载器辅种' }}</span>
            <span class="iy-tag">{{ status.policy.reuse_save_path ? '沿用原种路径' : '跟随分类路径' }}</span>
            <span class="iy-tag">{{ status.policy.skipverify ? '跳过校验' : '标准校验' }}</span>
            <span v-if="status.policy.auto_category" class="iy-tag">分类复用</span>
            <span v-if="status.policy.size_gb > 0" class="iy-tag">&gt; {{ status.policy.size_gb }} GB</span>
          </div>
        </div>

        <div v-if="!status.downloaders.length" class="iy-empty-panel">
          <v-icon icon="mdi-server-network-off" size="28" />
          <div class="iy-empty-panel__title">尚未配置下载器</div>
        </div>

        <div v-else class="iy-dl-grid">
          <div v-for="dl in status.downloaders" :key="dl.name" class="iy-dl-card">
            <div class="iy-dl-card__head">
              <div class="iy-dl-card__lead">
                <span class="iy-dot" :class="dl.active ? 'is-success' : 'is-error'" />
                <span class="iy-dl-card__name">{{ dl.name }}</span>
                <span class="iy-dl-kind">{{ downloaderTypeLabel(dl.type) }}</span>
              </div>
              <div class="iy-dl-card__roles">
                <span v-if="dl.is_source" class="iy-tag">源下载器</span>
                <span v-if="dl.is_split_target" class="iy-tag iy-tag--primary">主辅分离目标</span>
                <span class="iy-badge" :class="dl.active ? 'iy-badge--success' : 'iy-badge--error'">
                  {{ dl.active ? '在线' : '离线' }}
                </span>
              </div>
            </div>

            <div class="iy-dl-metrics">
              <div class="iy-dl-metric">
                <span class="iy-dl-metric__v">{{ dl.last_scanned }}</span>
                <span class="iy-dl-metric__k">上次扫描</span>
              </div>
              <div class="iy-dl-metric">
                <span class="iy-dl-metric__v">{{ dl.last_eligible }}</span>
                <span class="iy-dl-metric__k">参与查询</span>
              </div>
              <div class="iy-dl-metric">
                <span class="iy-dl-metric__v is-success">{{ dl.recent_injected }}</span>
                <span class="iy-dl-metric__k">近期注入成功</span>
              </div>
              <div class="iy-dl-metric">
                <span class="iy-dl-metric__v" :class="{ 'is-error': dl.recent_failed > 0 }">{{ dl.recent_failed }}</span>
                <span class="iy-dl-metric__k">近期失败</span>
              </div>
              <div class="iy-dl-metric">
                <span class="iy-dl-metric__v" :class="{ 'is-info': dl.recheck_pending > 0 }">{{ dl.recheck_pending }}</span>
                <span class="iy-dl-metric__k">待校验</span>
              </div>
            </div>
          </div>
        </div>

        <!-- 校验队列明细 -->
        <div class="iy-subhead mt-5">
          <div class="iy-subhead__title">
            待校验种子实时队列（{{ recheckItems.length }}）
          </div>
          <v-btn
            size="x-small"
            variant="tonal"
            color="primary"
            prepend-icon="mdi-clock-check-outline"
            :loading="actionBusy.recheck"
            @click="handleRecheckNow"
          >
            立即检查并启动已完成任务
          </v-btn>
        </div>

        <div v-if="recheckLoading" class="iy-empty-panel">
          <v-progress-circular indeterminate color="primary" size="24" width="2" />
        </div>

        <div v-else-if="!recheckItems.length" class="iy-empty-panel iy-empty-panel--compact">
          <v-icon icon="mdi-check-all" size="24" />
          <div class="iy-empty-panel__title">当前待校验队列为空</div>
          <div class="iy-empty-panel__desc">新注入的辅种任务会自动进入此队列，每 3 分钟自动轮询并在校验完整后启动做种。</div>
        </div>

        <div v-else class="iy-recheck-list">
          <div v-for="item in recheckItems" :key="`${item.downloader}-${item.hash}`" class="iy-recheck-row">
            <div class="iy-recheck-row__main">
              <div class="iy-recheck-row__title">
                <span>{{ item.name || shortHash(item.hash) }}</span>
                <span v-if="item.size_bytes" class="iy-record__size">{{ formatBytes(item.size_bytes) }}</span>
              </div>
              <div class="iy-recheck-row__meta">
                <span class="iy-meta-chip">
                  <v-icon icon="mdi-server-outline" size="12" />
                  {{ item.downloader }}
                </span>
                <span v-if="item.site_name" class="iy-meta-chip">{{ item.site_name }}</span>
                <span class="iy-badge" :class="item.is_seeding ? 'iy-badge--success' : 'iy-badge--info'">
                  {{ item.state }}
                </span>
                <span v-if="item.auto_rechecked" class="iy-tag">已补发校验</span>
                <span class="iy-mono iy-muted-sm">{{ shortHash(item.hash) }}</span>
              </div>
            </div>
            <div class="iy-recheck-row__prog">
              <div class="iy-recheck-row__pct">{{ item.progress }}%</div>
              <v-progress-linear :model-value="item.progress" color="info" height="4" rounded style="inline-size: 96px" />
            </div>
          </div>
        </div>
      </div>

      <!-- ============================================================== -->
      <!-- Tab 3: 站点诊断与熔断管理 -->
      <!-- ============================================================== -->
      <div v-else-if="activeTab === 'sites'" class="iy-panel">
        <div class="iy-toolbar">
          <div class="iy-filter-pills">
            <button
              type="button"
              class="iy-filter-pill"
              :class="{ 'is-active': siteFilterMode === 'all' }"
              @click="siteFilterMode = 'all'"
            >
              全部站点 <span class="iy-filter-pill__num">{{ sites.length }}</span>
            </button>
            <button
              type="button"
              class="iy-filter-pill"
              :class="{ 'is-active': siteFilterMode === 'warning' }"
              @click="siteFilterMode = 'warning'"
            >
              异常/熔断 <span class="iy-filter-pill__num">{{ sites.filter(s => ['down', 'credential', 'held', 'rate_limited'].includes(s.health)).length }}</span>
            </button>
            <button
              type="button"
              class="iy-filter-pill"
              :class="{ 'is-active': siteFilterMode === 'enabled' }"
              @click="siteFilterMode = 'enabled'"
            >
              参与辅种 <span class="iy-filter-pill__num">{{ sites.filter(s => s.enabled_for_seed).length }}</span>
            </button>
          </div>

          <div class="iy-toolbar__inputs">
            <v-text-field
              v-model="siteKeyword"
              placeholder="搜索站点名 / 域名 / 诊断说明"
              prepend-inner-icon="mdi-magnify"
              clearable
              density="compact"
              variant="outlined"
              hide-details
              class="iy-toolbar__search"
            />
            <v-btn
              size="small"
              variant="tonal"
              prepend-icon="mdi-shield-check-outline"
              :loading="actionBusy.unholdAll"
              @click="handleUnholdSite('')"
            >
              解除全部熔断
            </v-btn>
          </div>
        </div>

        <div v-if="sitesLoading && !sites.length" class="iy-empty-panel">
          <v-progress-circular indeterminate color="primary" size="24" width="2" />
        </div>

        <div v-else-if="!filteredSites.length" class="iy-empty-panel">
          <v-icon icon="mdi-web" size="28" />
          <div class="iy-empty-panel__title">没有匹配的站点记录</div>
        </div>

        <div v-else class="iy-site-list">
          <div v-for="site in filteredSites" :key="`${site.domain}-${site.id}`" class="iy-site-row">
            <div class="iy-site-row__main">
              <div class="iy-site-row__head">
                <v-icon
                  :icon="siteHealthMeta(site.health).icon"
                  size="17"
                  :class="`is-${siteHealthMeta(site.health).tone}`"
                />
                <span class="iy-site-row__name">{{ site.name }}</span>
                <span class="iy-mono iy-muted-sm">{{ site.domain }}</span>
                <span class="iy-badge" :class="`iy-badge--${siteHealthMeta(site.health).tone}`">
                  {{ site.health_label }}
                </span>
                <span v-if="!site.enabled_for_seed" class="iy-tag">未勾选辅种</span>
                <span v-if="site.iyuu_matched === true" class="iy-tag iy-tag--info">IYUU #{{ site.iyuu_sid }}</span>
                <span v-else-if="site.iyuu_matched === false" class="iy-tag">未匹配 IYUU</span>
              </div>

              <div class="iy-site-row__stats">
                <span>成功 <strong class="is-success">{{ site.total_success }}</strong></span>
                <span>失败 <strong :class="{ 'is-error': site.total_fail > 0 }">{{ site.total_fail }}</strong></span>
                <span>本轮额度 {{ site.round_requests }}/{{ site.round_limit }}</span>
                <span v-if="site.fail_streak > 0">连败 {{ site.fail_streak }}</span>
                <span v-if="site.fail_rounds > 0">连败轮次 {{ site.fail_rounds }}</span>
                <span v-if="site.last_success_at">最近成功 {{ formatShortTime(site.last_success_at) }}</span>
              </div>

              <div v-if="site.probe_note || site.last_error" class="iy-site-row__note">
                <span v-if="site.probe_note">探测：{{ site.probe_note }}</span>
                <span v-if="site.last_error && site.last_error !== site.probe_note" class="iy-err-summary">
                  最近异常：{{ site.last_error }}
                </span>
              </div>
            </div>

            <div class="iy-site-row__actions">
              <v-btn
                v-if="site.hold_remaining_rounds > 0 || site.health === 'down' || site.health === 'credential' || site.cooldown_remaining_sec > 0"
                size="x-small"
                variant="tonal"
                color="warning"
                prepend-icon="mdi-lock-open-variant-outline"
                :loading="unholdingDomain === site.domain"
                @click="handleUnholdSite(site.domain)"
              >
                解除熔断
              </v-btn>
              <v-btn
                size="x-small"
                variant="outlined"
                prepend-icon="mdi-web-refresh"
                :loading="testingDomain === site.domain"
                @click="handleTestSite(site)"
              >
                测试连通
              </v-btn>
            </div>
          </div>
        </div>
      </div>

      <!-- ============================================================== -->
      <!-- Tab 4: 运行历史报告 -->
      <!-- ============================================================== -->
      <div v-else-if="activeTab === 'runs'" class="iy-panel">
        <div v-if="runsLoading && !runs.length" class="iy-empty-panel">
          <v-progress-circular indeterminate color="primary" size="24" width="2" />
        </div>

        <div v-else-if="!runs.length" class="iy-empty-panel">
          <v-icon icon="mdi-history" size="28" />
          <div class="iy-empty-panel__title">暂无历史辅种报告</div>
          <div class="iy-empty-panel__desc">每次辅种任务结束后都会生成一份完整统计报告，保留最近 30 轮。</div>
        </div>

        <div v-else class="iy-run-list">
          <div v-for="run in runs" :key="run.run_id" class="iy-run-card">
            <div class="iy-run-card__head" @click="toggleRunExpand(run.run_id)">
              <div class="iy-run-card__lead">
                <span class="iy-badge" :class="`iy-badge--${runStatusMeta(run.status).tone}`">
                  {{ runStatusMeta(run.status).label }}
                </span>
                <span class="iy-tag">{{ triggerLabel(run.trigger) }}</span>
                <span class="iy-run-card__time">{{ run.started_at }}</span>
                <span class="iy-muted-sm">耗时 {{ formatDuration(run.duration_sec) }}</span>
                <span v-if="run.round_seq" class="iy-muted-sm">第 {{ run.round_seq }} 轮</span>
              </div>

              <div class="iy-run-card__nums">
                <span>扫描 {{ run.counts.scanned || 0 }}</span>
                <span class="is-success">成功 {{ run.counts.success }}</span>
                <span>已存在 {{ run.counts.exist }}</span>
                <span :class="{ 'is-error': run.counts.fail > 0 }">失败 {{ run.counts.fail }}</span>
                <span>跳过 {{ run.counts.skipped }}</span>
                <v-icon
                  :icon="expandedRunIds.has(run.run_id) ? 'mdi-chevron-up' : 'mdi-chevron-down'"
                  size="17"
                  class="iy-record__chevron"
                />
              </div>
            </div>

            <div v-if="expandedRunIds.has(run.run_id)" class="iy-run-card__detail">
              <div v-if="run.abort_message" class="iy-inline-note iy-inline-note--error mb-3">
                <v-icon icon="mdi-alert-circle-outline" size="16" class="iy-inline-note__icon" />
                <span>{{ run.abort_message }}</span>
              </div>

              <div v-if="run.iyuu_soft_fails > 0" class="iy-inline-note iy-inline-note--warn mb-3">
                <v-icon icon="mdi-alert-outline" size="16" class="iy-inline-note__icon" />
                <span>IYUU 接口抖动 {{ run.iyuu_soft_fails }} 次，已自动跳过对应批次并继续其余批次。</span>
              </div>

              <!-- 下载器拆分表 -->
              <div v-if="run.downloaders?.length" class="iy-run-section">
                <div class="iy-run-section__title">各下载器执行明细</div>
                <div class="iy-mini-table">
                  <div v-for="dl in run.downloaders" :key="dl.name" class="iy-mini-table__row">
                    <span class="iy-mini-table__name">
                      {{ dl.name }}
                      <template v-if="dl.target_downloader && dl.target_downloader !== dl.name">
                        → {{ dl.target_downloader }}
                      </template>
                    </span>
                    <span>扫描 {{ dl.scanned }} / 待查 {{ dl.eligible }}</span>
                    <span class="is-success">成功 {{ dl.success }}</span>
                    <span>存在 {{ dl.exist }}</span>
                    <span :class="{ 'is-error': dl.fail > 0 }">失败 {{ dl.fail }}</span>
                    <span>跳过 {{ dl.skipped }}</span>
                  </div>
                </div>
              </div>

              <!-- 跳过原因与失败站点分布 -->
              <div class="iy-run-tags-grid">
                <div v-if="Object.keys(run.skip_reasons || {}).length" class="iy-run-section">
                  <div class="iy-run-section__title">跳过原因分布</div>
                  <div class="iy-tag-wrap">
                    <span v-for="(cnt, reason) in run.skip_reasons" :key="reason" class="iy-tag">
                      {{ reason }} · {{ cnt }}
                    </span>
                  </div>
                </div>

                <div v-if="Object.keys(run.site_fail_counts || {}).length" class="iy-run-section">
                  <div class="iy-run-section__title">失败站点分布</div>
                  <div class="iy-tag-wrap">
                    <span v-for="(cnt, sname) in run.site_fail_counts" :key="sname" class="iy-tag iy-tag--error">
                      {{ sname }} · {{ cnt }}
                    </span>
                  </div>
                </div>

                <div v-if="run.precheck_down?.length" class="iy-run-section">
                  <div class="iy-run-section__title">预检未通过站点</div>
                  <div class="iy-tag-wrap">
                    <span v-for="s in run.precheck_down" :key="s" class="iy-tag iy-tag--error">{{ s }}</span>
                  </div>
                </div>

                <div v-if="run.credential_sites?.length" class="iy-run-section">
                  <div class="iy-run-section__title">凭据/权限异常站点</div>
                  <div class="iy-tag-wrap">
                    <span v-for="s in run.credential_sites" :key="s" class="iy-tag iy-tag--error">{{ s }}</span>
                  </div>
                </div>

                <div v-if="run.hold_notices?.length" class="iy-run-section">
                  <div class="iy-run-section__title">触发跨轮熔断</div>
                  <div class="iy-tag-wrap">
                    <span v-for="n in run.hold_notices" :key="n" class="iy-tag iy-tag--warn">{{ n }}</span>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- ============================================================== -->
      <!-- Tab 5: 缓存管理 -->
      <!-- ============================================================== -->
      <div v-else-if="activeTab === 'caches'" class="iy-panel">
        <div class="iy-cache-cards">
          <div
            class="iy-cache-card"
            :class="{ 'is-active': cacheFilters.bucket === 'retry' }"
            @click="selectCacheBucket('retry')"
          >
            <div class="iy-cache-card__top">
              <span>待复验重试</span>
              <v-btn
                size="x-small"
                variant="text"
                :disabled="!status.cache_counts.retry"
                @click.stop="handleClearCacheBucket('retry', '待重试缓存')"
              >
                清空
              </v-btn>
            </div>
            <div class="iy-cache-card__val is-warning">{{ status.cache_counts.retry }}</div>
            <div class="iy-cache-card__desc">间隔 6 小时自动复验，满 3 次判失效</div>
          </div>

          <div
            class="iy-cache-card"
            :class="{ 'is-active': cacheFilters.bucket === 'dead' }"
            @click="selectCacheBucket('dead')"
          >
            <div class="iy-cache-card__top">
              <span>判定永久失效</span>
              <v-btn
                size="x-small"
                variant="text"
                :disabled="!status.cache_counts.dead"
                @click.stop="handleClearCacheBucket('dead', '永久失效缓存')"
              >
                清空
              </v-btn>
            </div>
            <div class="iy-cache-card__val is-error">{{ status.cache_counts.dead }}</div>
            <div class="iy-cache-card__desc">删种或仅磁力，清空后可强制重试</div>
          </div>

          <div
            class="iy-cache-card"
            :class="{ 'is-active': cacheFilters.bucket === 'temp_error' }"
            @click="selectCacheBucket('temp_error')"
          >
            <div class="iy-cache-card__top">
              <span>本轮暂态跳过</span>
              <v-btn
                size="x-small"
                variant="text"
                :disabled="!status.cache_counts.temp_error"
                @click.stop="handleClearCacheBucket('temp_error', '暂态失败缓存')"
              >
                清空
              </v-btn>
            </div>
            <div class="iy-cache-card__val">{{ status.cache_counts.temp_error }}</div>
            <div class="iy-cache-card__desc">网络/5xx/限流，下一轮自动重试</div>
          </div>

          <div
            class="iy-cache-card"
            :class="{ 'is-active': cacheFilters.bucket === 'success' }"
            @click="selectCacheBucket('success')"
          >
            <div class="iy-cache-card__top">
              <span>已辅种成功</span>
              <v-btn
                size="x-small"
                variant="text"
                :disabled="!status.cache_counts.success"
                @click.stop="handleClearCacheBucket('success', '成功缓存')"
              >
                清空
              </v-btn>
            </div>
            <div class="iy-cache-card__val is-success">{{ status.cache_counts.success }}</div>
            <div class="iy-cache-card__desc">避免重复拉取已处理过的辅种任务</div>
          </div>
        </div>

        <div class="iy-toolbar mt-3">
          <v-text-field
            v-model="cacheFilters.keyword"
            placeholder="按 Hash / 种子名 / 站点 / 错误原因筛选缓存"
            prepend-inner-icon="mdi-magnify"
            clearable
            density="compact"
            variant="outlined"
            hide-details
            class="iy-toolbar__search"
          />
          <v-btn
            size="small"
            color="error"
            variant="tonal"
            prepend-icon="mdi-database-remove-outline"
            :loading="actionBusy.clearCache"
            :disabled="!status.cache_counts.total"
            @click="handleClearCacheBucket('all', '全部辅种缓存')"
          >
            清空全部缓存
          </v-btn>
        </div>

        <div v-if="cachesLoading && !cachesData" class="iy-empty-panel">
          <v-progress-circular indeterminate color="primary" size="24" width="2" />
        </div>

        <div v-else-if="!cachesData?.items.length" class="iy-empty-panel iy-empty-panel--compact">
          <v-icon icon="mdi-database-outline" size="24" />
          <div class="iy-empty-panel__title">该缓存桶为空</div>
        </div>

        <div v-else class="iy-cache-list">
          <div v-for="row in cachesData.items" :key="row.hash" class="iy-cache-row">
            <div class="iy-cache-row__main">
              <div class="iy-cache-row__title">
                <span>{{ row.torrent_name || row.hash }}</span>
                <span v-if="row.bucket === 'retry'" class="iy-badge iy-badge--warning">
                  已试 {{ row.tries }}/{{ row.max }}
                </span>
                <span v-else-if="row.bucket === 'dead'" class="iy-badge iy-badge--error">永久失效</span>
                <span v-else-if="row.bucket === 'temp_error'" class="iy-badge iy-badge--neutral">本轮跳过</span>
                <span v-else class="iy-badge iy-badge--success">已成功</span>
              </div>
              <div class="iy-cache-row__meta">
                <span class="iy-mono">{{ shortHash(row.hash) }}</span>
                <button
                  type="button"
                  class="iy-copy-btn"
                  title="复制完整 Hash"
                  @click="handleCopy(row.hash, 'InfoHash')"
                >
                  <v-icon icon="mdi-content-copy" size="12" />
                </button>
                <span v-if="row.site_name" class="iy-meta-chip">{{ row.site_name }}</span>
                <span v-if="row.target_downloader" class="iy-meta-chip">{{ row.target_downloader }}</span>
                <span v-if="row.error_brief" class="iy-err-summary">{{ row.error_brief }}</span>
                <span v-if="row.next_retry_at" class="iy-muted-sm">下次复验 {{ formatShortTime(row.next_retry_at) }}</span>
              </div>
            </div>
            <v-btn
              size="x-small"
              variant="outlined"
              prepend-icon="mdi-trash-can-outline"
              :loading="clearingHash === row.hash"
              @click="handleClearSingleHash(row.hash)"
            >
              移出缓存
            </v-btn>
          </div>

          <div v-if="cacheTotalPages > 1" class="iy-pager">
            <span class="iy-pager__info">共 {{ cachesData.total }} 条 · 第 {{ cacheFilters.page }}/{{ cacheTotalPages }} 页</span>
            <div class="iy-pager__btns">
              <v-btn
                size="x-small"
                variant="outlined"
                icon="mdi-chevron-left"
                :disabled="cacheFilters.page <= 1"
                @click="cacheFilters.page -= 1; void loadCaches()"
              />
              <v-btn
                size="x-small"
                variant="outlined"
                icon="mdi-chevron-right"
                :disabled="cacheFilters.page >= cacheTotalPages"
                @click="cacheFilters.page += 1; void loadCaches()"
              />
            </div>
          </div>
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.iy-wb {
  display: flex;
  flex-direction: column;
  gap: 14px;
  color: rgb(var(--v-theme-on-surface));
  min-inline-size: 0;
}

.iy-wb--embedded {
  gap: 12px;
}

/* 全页页头（对齐 NEO Quiet Workbench） */
.iy-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding-block-end: 12px;
  border-block-end: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
}

.iy-header__lead {
  display: flex;
  align-items: center;
  gap: 11px;
  min-inline-size: 0;
}

.iy-header__icon {
  display: inline-flex;
  flex-shrink: 0;
  align-items: center;
  justify-content: center;
  block-size: 36px;
  inline-size: 36px;
  border-radius: 10px;
  background-color: rgba(var(--v-theme-primary), 0.13);
  color: rgb(var(--v-theme-primary));
}

.iy-header__copy {
  min-inline-size: 0;
}

.iy-header__title-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.iy-header__title {
  color: rgb(var(--v-theme-on-surface));
  font-size: 17px;
  font-weight: 600;
  line-height: 1.3;
}

.iy-header__sub {
  margin-block-start: 2px;
  color: rgba(var(--v-theme-on-surface), 0.58);
  font-size: 12.5px;
  line-height: 1.35;
}

.iy-header__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

/* 详情弹窗轻量控制条 */
.iy-embedded-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 12px;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
}

.iy-embedded-bar__status {
  display: flex;
  align-items: center;
  gap: 8px;
  min-inline-size: 0;
}

.iy-embedded-bar__text {
  color: rgba(var(--v-theme-on-surface), 0.72);
  font-size: 12.5px;
  line-height: 1.4;
}

.iy-embedded-bar__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.iy-btn-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-inline-size: 17px;
  block-size: 17px;
  margin-inline-start: 5px;
  padding-inline: 4px;
  border-radius: 999px;
  background-color: rgba(var(--v-theme-info), 0.18);
  color: rgb(var(--v-theme-info));
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  font-weight: 600;
}

.iy-dot {
  display: inline-block;
  flex-shrink: 0;
  block-size: 8px;
  inline-size: 8px;
  border-radius: 999px;
}

.iy-dot.is-success {
  background-color: rgb(var(--v-theme-success));
}

.iy-dot.is-error {
  background-color: rgb(var(--v-theme-error));
}

.iy-dot.is-primary {
  background-color: rgb(var(--v-theme-primary));
}

.iy-dot.is-neutral {
  background-color: rgba(var(--v-theme-on-surface), 0.32);
}

.iy-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  block-size: 20px;
  padding-inline: 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
}

.iy-pill--primary {
  background-color: rgba(var(--v-theme-primary), 0.14);
  color: rgb(var(--v-theme-primary));
}

.iy-pill--success {
  background-color: rgba(var(--v-theme-success), 0.14);
  color: rgb(var(--v-theme-success));
}

.iy-pill--neutral {
  background-color: rgba(var(--v-theme-on-surface), 0.08);
  color: rgba(var(--v-theme-on-surface), 0.6);
}

.iy-pulse-dot {
  display: inline-block;
  flex-shrink: 0;
  block-size: 6px;
  inline-size: 6px;
  border-radius: 999px;
  background-color: currentColor;
  animation: iy-pulse 1.4s ease-in-out infinite;
}

.iy-pulse-dot--lg {
  block-size: 8px;
  inline-size: 8px;
  color: rgb(var(--v-theme-primary));
}

@keyframes iy-pulse {
  0%,
  100% {
    opacity: 0.35;
  }
  50% {
    opacity: 1;
  }
}

/* 运行中实时条 */
.iy-live-banner {
  padding: 12px 14px;
  border: 1px solid rgba(var(--v-theme-primary), 0.25);
  border-radius: 10px;
  background-color: rgba(var(--v-theme-primary), 0.07);
}

.iy-live-banner__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.iy-live-banner__lead {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.iy-live-banner__phase {
  color: rgb(var(--v-theme-primary));
  font-size: 13px;
  font-weight: 600;
}

.iy-flow-chip {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border-radius: 6px;
  background-color: rgba(var(--v-theme-on-surface), 0.06);
  font-size: 11.5px;
  font-weight: 500;
}

.iy-live-banner__meta {
  display: flex;
  align-items: center;
  gap: 10px;
  color: rgba(var(--v-theme-on-surface), 0.62);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.iy-live-banner__stats {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  color: rgba(var(--v-theme-on-surface), 0.72);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

/* 5 宫格 KPI */
.iy-kpi-grid {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: 10px;
}

.iy-kpi-card {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  padding: 11px 13px;
  border: 1px solid transparent;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
  text-align: start;
  cursor: pointer;
  transition: background-color 140ms ease, border-color 140ms ease;
}

.iy-kpi-card:hover {
  border-color: var(--mp-border-subtle, rgba(var(--v-theme-on-surface), 0.1));
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.055));
}

.iy-kpi-card__top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  inline-size: 100%;
  gap: 6px;
}

.iy-kpi-card__label {
  color: rgba(var(--v-theme-on-surface), 0.58);
  font-size: 12px;
  font-weight: 500;
}

.iy-kpi-card__val {
  margin-block-start: 4px;
  color: rgb(var(--v-theme-on-surface));
  font-size: 21px;
  font-variant-numeric: tabular-nums;
  font-weight: 700;
  line-height: 1.2;
}

.iy-kpi-card__slash {
  color: rgba(var(--v-theme-on-surface), 0.5);
  font-size: 15px;
  font-weight: 500;
}

.iy-kpi-card__sub {
  margin-block-start: 4px;
  color: rgba(var(--v-theme-on-surface), 0.5);
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  line-height: 1.35;
}

/* 主分段导航 */
.iy-nav-row {
  display: flex;
  align-items: center;
  overflow-x: auto;
}

.iy-segmented {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 3px;
  border: 1px solid var(--mp-border-subtle, rgba(var(--v-theme-on-surface), 0.08));
  border-radius: 9px;
  background-color: var(--mp-tab-groove-bg, rgba(var(--v-theme-on-surface), 0.045));
}

.iy-segmented__btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  block-size: 30px;
  padding-inline: 12px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.66);
  font-size: 12.5px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  transition: all 140ms ease;
}

.iy-segmented__btn:hover:not(.is-active) {
  color: rgba(var(--v-theme-on-surface), 0.92);
}

.iy-segmented__btn.is-active {
  border-color: var(--mp-tab-active-border, rgba(var(--v-theme-on-surface), 0.09));
  background-color: var(--mp-tab-active-bg, rgb(var(--v-theme-surface)));
  box-shadow: var(--mp-tab-active-shadow, 0 1px 2px rgba(0, 0, 0, 0.1));
  color: rgb(var(--v-theme-on-surface));
  font-weight: 600;
}

.iy-segmented__btn.is-active .iy-segmented__icon {
  color: rgb(var(--v-theme-primary));
}

.iy-tab-count {
  padding: 0 6px;
  border-radius: 999px;
  background-color: rgba(var(--v-theme-on-surface), 0.08);
  color: rgba(var(--v-theme-on-surface), 0.72);
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  font-weight: 600;
  line-height: 1.5;
}

.iy-tab-count--info {
  background-color: rgba(var(--v-theme-info), 0.16);
  color: rgb(var(--v-theme-info));
}

.iy-tab-count--err {
  background-color: rgba(var(--v-theme-error), 0.16);
  color: rgb(var(--v-theme-error));
}

/* 面板与筛选条 */
.iy-panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.iy-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.iy-filter-pills {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.iy-filter-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  block-size: 28px;
  padding-inline: 10px;
  border: 1px solid var(--mp-border-subtle, rgba(var(--v-theme-on-surface), 0.09));
  border-radius: 999px;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.7);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: all 140ms ease;
}

.iy-filter-pill:hover {
  border-color: rgba(var(--v-theme-primary), 0.4);
  color: rgb(var(--v-theme-on-surface));
}

.iy-filter-pill.is-active {
  border-color: rgba(var(--v-theme-primary), 0.45);
  background-color: rgba(var(--v-theme-primary), 0.13);
  color: rgb(var(--v-theme-primary));
  font-weight: 600;
}

.iy-filter-pill__num {
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  opacity: 0.75;
}

.iy-toolbar__inputs {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.iy-toolbar__select {
  inline-size: 148px;
}

.iy-toolbar__search {
  min-inline-size: 220px;
  max-inline-size: 320px;
  flex: 1 1 220px;
}

/* 记录列表 */
.iy-record-list {
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.032));
}

.iy-record + .iy-record {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
}

.iy-record__head {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 11px 14px;
  cursor: pointer;
  transition: background-color 140ms ease;
}

.iy-record__head:hover {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.045));
}

.iy-record__status-icon {
  display: inline-flex;
  flex-shrink: 0;
  margin-block-start: 2px;
}

.iy-record__main {
  flex: 1 1 auto;
  min-inline-size: 0;
}

.iy-record__title-line {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 7px;
}

.iy-record__name {
  overflow: hidden;
  color: rgba(var(--v-theme-on-surface), 0.94);
  font-size: 13.5px;
  font-weight: 500;
  line-height: 1.4;
  text-overflow: ellipsis;
  word-break: break-all;
}

.iy-record__size {
  flex-shrink: 0;
  color: rgba(var(--v-theme-on-surface), 0.5);
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
}

.iy-record__meta-line {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-block-start: 5px;
}

.iy-record__right {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  gap: 6px;
  padding-block-start: 2px;
}

.iy-record__time {
  color: rgba(var(--v-theme-on-surface), 0.48);
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.iy-record__chevron {
  color: rgba(var(--v-theme-on-surface), 0.45);
}

/* 展开详情 */
.iy-record__detail {
  padding: 12px 14px 14px 41px;
  border-block-start: 1px dashed var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
  background-color: rgba(var(--v-theme-on-surface), 0.02);
}

.iy-fail-box {
  margin-block-end: 12px;
  padding: 10px 12px;
  border-radius: 8px;
  background-color: rgba(var(--v-theme-error), 0.08);
}

.iy-fail-box__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-block-end: 8px;
}

.iy-fail-box__title {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  color: rgb(var(--v-theme-error));
  font-size: 12.5px;
  font-weight: 600;
}

.iy-fail-grid,
.iy-detail-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px 16px;
}

.iy-kv {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-inline-size: 0;
}

.iy-kv__k {
  color: rgba(var(--v-theme-on-surface), 0.5);
  font-size: 11px;
}

.iy-kv__v {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 5px;
  color: rgba(var(--v-theme-on-surface), 0.88);
  font-size: 12.5px;
  line-height: 1.4;
  word-break: break-all;
}

.iy-kv__v--err {
  color: rgb(var(--v-theme-error));
  font-weight: 500;
}

.iy-copy-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  padding: 2px 4px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.55);
  cursor: pointer;
}

.iy-copy-btn:hover {
  background-color: rgba(var(--v-theme-on-surface), 0.08);
  color: rgb(var(--v-theme-primary));
}

.iy-ext-link {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  color: rgb(var(--v-theme-primary));
  font-size: 12px;
  text-decoration: none;
}

.iy-ext-link:hover {
  text-decoration: underline;
}

/* 徽章与标签 */
.iy-badge {
  display: inline-flex;
  align-items: center;
  padding: 1px 7px;
  border-radius: 5px;
  font-size: 11px;
  font-weight: 600;
  line-height: 1.55;
  white-space: nowrap;
}

.iy-badge--success {
  background-color: rgba(var(--v-theme-success), 0.14);
  color: rgb(var(--v-theme-success));
}

.iy-badge--warning {
  background-color: rgba(var(--v-theme-warning), 0.16);
  color: rgb(var(--v-theme-warning));
}

.iy-badge--error {
  background-color: rgba(var(--v-theme-error), 0.14);
  color: rgb(var(--v-theme-error));
}

.iy-badge--info {
  background-color: rgba(var(--v-theme-info), 0.14);
  color: rgb(var(--v-theme-info));
}

.iy-badge--neutral {
  background-color: rgba(var(--v-theme-on-surface), 0.08);
  color: rgba(var(--v-theme-on-surface), 0.65);
}

.iy-meta-chip {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 1px 7px;
  border-radius: 5px;
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.055));
  color: rgba(var(--v-theme-on-surface), 0.78);
  font-size: 11.5px;
  line-height: 1.5;
}

.iy-meta-chip--dl strong {
  color: rgb(var(--v-theme-on-surface));
  font-weight: 600;
}

.iy-dl-kind {
  color: rgba(var(--v-theme-on-surface), 0.5);
  font-size: 10.5px;
  font-weight: 600;
}

.iy-tag {
  display: inline-flex;
  align-items: center;
  padding: 1px 7px;
  border-radius: 5px;
  background-color: rgba(var(--v-theme-on-surface), 0.065);
  color: rgba(var(--v-theme-on-surface), 0.72);
  font-size: 11px;
  line-height: 1.5;
}

.iy-tag--primary {
  background-color: rgba(var(--v-theme-primary), 0.14);
  color: rgb(var(--v-theme-primary));
  font-weight: 600;
}

.iy-tag--info {
  background-color: rgba(var(--v-theme-info), 0.13);
  color: rgb(var(--v-theme-info));
}

.iy-tag--warn {
  background-color: rgba(var(--v-theme-warning), 0.15);
  color: rgb(var(--v-theme-warning));
}

.iy-tag--error {
  background-color: rgba(var(--v-theme-error), 0.13);
  color: rgb(var(--v-theme-error));
}

.iy-err-summary {
  color: rgb(var(--v-theme-error));
  font-size: 12px;
}

.iy-mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
}

.iy-muted-sm {
  color: rgba(var(--v-theme-on-surface), 0.52);
  font-size: 11.5px;
}

/* 语义色 */
.is-success,
.is-ok {
  color: rgb(var(--v-theme-success));
}

.is-error,
.is-err {
  color: rgb(var(--v-theme-error));
}

.is-warning {
  color: rgb(var(--v-theme-warning));
}

.is-info {
  color: rgb(var(--v-theme-info));
}

.is-muted {
  color: rgba(var(--v-theme-on-surface), 0.45);
}

/* 下载器卡片与校验队列 */
.iy-subhead {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.iy-subhead__title {
  color: rgba(var(--v-theme-on-surface), 0.78);
  font-size: 13px;
  font-weight: 600;
}

.iy-policy-tags {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.iy-dl-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(300px, 1fr));
  gap: 10px;
}

.iy-dl-card {
  padding: 13px 15px;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
}

.iy-dl-card__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-block-end: 12px;
}

.iy-dl-card__lead,
.iy-dl-card__roles {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.iy-dl-card__name {
  font-size: 14px;
  font-weight: 600;
}

.iy-dl-metrics {
  display: grid;
  grid-template-columns: repeat(5, minmax(0, 1fr));
  gap: 6px;
}

.iy-dl-metric {
  display: flex;
  flex-direction: column;
  padding: 6px 8px;
  border-radius: 7px;
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.04));
}

.iy-dl-metric__v {
  font-size: 15px;
  font-variant-numeric: tabular-nums;
  font-weight: 700;
  line-height: 1.25;
}

.iy-dl-metric__k {
  margin-block-start: 2px;
  color: rgba(var(--v-theme-on-surface), 0.52);
  font-size: 10.5px;
}

.iy-recheck-list,
.iy-site-list,
.iy-cache-list {
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.032));
}

.iy-recheck-row,
.iy-site-row,
.iy-cache-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 11px 14px;
}

.iy-recheck-row + .iy-recheck-row,
.iy-site-row + .iy-site-row,
.iy-cache-row + .iy-cache-row {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
}

.iy-recheck-row__main,
.iy-site-row__main,
.iy-cache-row__main {
  flex: 1 1 260px;
  min-inline-size: 0;
}

.iy-recheck-row__title,
.iy-cache-row__title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 500;
  word-break: break-all;
}

.iy-recheck-row__meta,
.iy-cache-row__meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-block-start: 4px;
}

.iy-recheck-row__prog {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 4px;
}

.iy-recheck-row__pct {
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  font-weight: 600;
}

/* 站点诊断 */
.iy-site-row__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 7px;
}

.iy-site-row__name {
  font-size: 13.5px;
  font-weight: 600;
}

.iy-site-row__stats {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  margin-block-start: 5px;
  color: rgba(var(--v-theme-on-surface), 0.6);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.iy-site-row__note {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  margin-block-start: 4px;
  color: rgba(var(--v-theme-on-surface), 0.62);
  font-size: 12px;
}

.iy-site-row__actions {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  gap: 6px;
}

/* 运行历史 */
.iy-run-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.iy-run-card {
  overflow: hidden;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
}

.iy-run-card__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 11px 14px;
  cursor: pointer;
}

.iy-run-card__head:hover {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.045));
}

.iy-run-card__lead,
.iy-run-card__nums {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  font-size: 12.5px;
  font-variant-numeric: tabular-nums;
}

.iy-run-card__time {
  font-weight: 600;
}

.iy-run-card__detail {
  padding: 12px 14px;
  border-block-start: 1px dashed var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
}

.iy-run-section + .iy-run-section {
  margin-block-start: 10px;
}

.iy-run-section__title {
  margin-block-end: 6px;
  color: rgba(var(--v-theme-on-surface), 0.58);
  font-size: 11.5px;
  font-weight: 600;
}

.iy-mini-table {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.iy-mini-table__row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
  padding: 6px 10px;
  border-radius: 7px;
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.04));
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.iy-mini-table__name {
  font-weight: 600;
}

.iy-run-tags-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: 10px;
  margin-block-start: 10px;
}

.iy-tag-wrap {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

/* 缓存卡片 */
.iy-cache-cards {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px;
}

.iy-cache-card {
  padding: 11px 13px;
  border: 1px solid transparent;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
  cursor: pointer;
  transition: all 140ms ease;
}

.iy-cache-card:hover {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.055));
}

.iy-cache-card.is-active {
  border-color: var(--mp-tile-selected-border, rgba(var(--v-theme-primary), 0.45));
  background-color: var(--mp-tile-selected-bg, rgba(var(--v-theme-primary), 0.1));
}

.iy-cache-card__top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  color: rgba(var(--v-theme-on-surface), 0.72);
  font-size: 12.5px;
  font-weight: 600;
}

.iy-cache-card__val {
  margin-block: 4px 2px;
  font-size: 20px;
  font-variant-numeric: tabular-nums;
  font-weight: 700;
}

.iy-cache-card__desc {
  color: rgba(var(--v-theme-on-surface), 0.5);
  font-size: 11px;
  line-height: 1.35;
}

/* 通用辅助容器 */
.iy-inline-note {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 9px 12px;
  border-radius: 8px;
  background-color: rgba(var(--v-theme-info), 0.1);
  color: rgba(var(--v-theme-on-surface), 0.85);
  font-size: 12.5px;
  line-height: 1.48;
}

.iy-inline-note--warn {
  background-color: rgba(var(--v-theme-warning), 0.12);
}

.iy-inline-note--warn .iy-inline-note__icon {
  color: rgb(var(--v-theme-warning));
}

.iy-inline-note--error {
  background-color: rgba(var(--v-theme-error), 0.1);
}

.iy-inline-note--error .iy-inline-note__icon {
  color: rgb(var(--v-theme-error));
}

.iy-inline-note__icon {
  flex-shrink: 0;
  margin-block-start: 1px;
}

.iy-inline-note__body {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.iy-loading-box,
.iy-empty-panel {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 40px 20px;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.03));
  color: rgba(var(--v-theme-on-surface), 0.56);
  text-align: center;
}

.iy-empty-panel--compact {
  padding: 26px 16px;
}

.iy-empty-panel__title {
  color: rgba(var(--v-theme-on-surface), 0.82);
  font-size: 13.5px;
  font-weight: 600;
}

.iy-empty-panel__desc {
  max-inline-size: 460px;
  font-size: 12px;
  line-height: 1.5;
}

.iy-pager {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 10px 14px;
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
}

.iy-pager__info {
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.iy-pager__btns {
  display: flex;
  gap: 6px;
}

@media (max-width: 1024px) {
  .iy-kpi-grid {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .iy-cache-cards {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 680px) {
  .iy-kpi-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  .iy-fail-grid,
  .iy-detail-grid {
    grid-template-columns: minmax(0, 1fr);
  }

  .iy-record__detail {
    padding-inline-start: 14px;
  }

  .iy-dl-metrics {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }

  .iy-toolbar__select {
    inline-size: 100%;
  }

  .iy-toolbar__search {
    max-inline-size: none;
  }
}
</style>
