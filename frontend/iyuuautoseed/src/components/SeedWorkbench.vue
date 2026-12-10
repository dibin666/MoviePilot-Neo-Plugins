<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import type {
  CachesResponse,
  RecheckItem,
  RecordStatus,
  RecordsResponse,
  RunHistoryItem,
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
  triggerLabel,
  triggerRecheck,
  triggerRun,
  triggerStop,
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

type WorkbenchTab = 'records' | 'infra' | 'history'
const activeTab = ref<WorkbenchTab>('records')

// 核心状态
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

// Tab 1: 辅种记录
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

// Tab 2: 下载器与站点
const recheckItems = ref<RecheckItem[]>([])
const recheckLoading = ref(false)
const sites = ref<SiteDiagItem[]>([])
const sitesLoading = ref(false)
const siteFilterMode = ref<'all' | 'warning'>('all')
const siteKeyword = ref('')
const testingDomain = ref('')
const unholdingDomain = ref('')

// Tab 3: 历史与缓存
const runs = ref<RunHistoryItem[]>([])
const runsLoading = ref(false)
const expandedRunIds = reactive(new Set<string>())
const cacheFilters = reactive({
  bucket: 'retry' as 'retry' | 'dead' | 'temp_error' | 'success',
  keyword: '',
  page: 1,
  pageSize: 20,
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

const onlineDownloaders = computed(() => (status.value?.downloaders || []).filter(d => d.active).length)

const headerSubtitle = computed(() => {
  const s = status.value
  if (!s) return '正在加载辅种状态…'
  if (s.running) return `运行中 · ${s.live.phase_label || '正在执行辅种'}`
  if (!s.enabled) return '插件未启用'
  if (!s.configured) return '待完善配置'
  const parts: string[] = []
  parts.push(s.cron ? `周期 ${s.cron}` : '手动模式')
  if (s.next_run_time) parts.push(`下次 ${formatShortTime(s.next_run_time)}`)
  if (s.split_mode && s.auto_downloader) parts.push(`主辅分离 → ${s.auto_downloader}`)
  return parts.join(' · ')
})

const policySummary = computed(() => {
  const s = status.value
  if (!s) return ''
  const parts: string[] = []
  parts.push(s.split_mode && s.auto_downloader ? `主辅分离 → ${s.auto_downloader}` : '同下载器辅种')
  parts.push(s.policy.reuse_save_path ? '沿用原种路径' : '跟随分类路径')
  parts.push(s.policy.skipverify ? '跳过校验' : '标准校验')
  if (s.policy.auto_category) parts.push('分类复用')
  if (s.policy.size_gb > 0) parts.push(`>${s.policy.size_gb}GB`)
  return parts.join(' · ')
})

const infraBadgeCount = computed(() => {
  const s = status.value
  if (!s) return 0
  return (s.site_summary?.warning || 0) + (s.recheck_pending || 0)
})

const isFailFilterActive = computed(() =>
  ['failed', 'fail_retry', 'fail_dead', 'fail_temp'].includes(recordFilters.status),
)

const recordTotalPages = computed(() => {
  const total = recordsData.value?.total || 0
  return Math.max(1, Math.ceil(total / recordFilters.pageSize))
})

const cacheTotalPages = computed(() => {
  const total = cachesData.value?.total || 0
  return Math.max(1, Math.ceil(total / cacheFilters.pageSize))
})

const warningSitesCount = computed(
  () => sites.value.filter(s => ['down', 'credential', 'held', 'rate_limited'].includes(s.health)).length,
)

const filteredSites = computed(() => {
  const kw = siteKeyword.value.trim().toLowerCase()
  return sites.value.filter(s => {
    if (siteFilterMode.value === 'warning' && !['down', 'credential', 'held', 'rate_limited'].includes(s.health)) {
      return false
    }
    if (kw) {
      const hay = `${s.name} ${s.domain} ${s.probe_note} ${s.last_error}`.toLowerCase()
      if (!hay.includes(kw)) return false
    }
    return true
  })
})

const FAIL_SUBFILTERS = [
  { key: 'failed', label: '全部失败' },
  { key: 'fail_retry', label: '待重试' },
  { key: 'fail_dead', label: '永久失效' },
  { key: 'fail_temp', label: '暂态/凭据/下载器' },
]

const CACHE_BUCKETS: { key: 'retry' | 'dead' | 'temp_error' | 'success'; label: string }[] = [
  { key: 'retry', label: '待重试' },
  { key: 'dead', label: '永久失效' },
  { key: 'temp_error', label: '本轮跳过' },
  { key: 'success', label: '已成功' },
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
      if (justFinished) void refreshActiveTab(true)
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
    if (!silent) toast.error(getErrorMessage(err, '加载辅种记录失败'))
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
    if (!silent) toast.error(getErrorMessage(err, '加载站点状态失败'))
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
    if (!silent) toast.error(getErrorMessage(err, '加载缓存失败'))
  } finally {
    if (!silent) cachesLoading.value = false
  }
}

async function refreshActiveTab(silent = false) {
  if (activeTab.value === 'records') {
    await loadRecords(silent)
  } else if (activeTab.value === 'infra') {
    await Promise.all([loadRecheck(silent), loadSites(silent)])
  } else if (activeTab.value === 'history') {
    await Promise.all([loadRuns(silent), loadCaches(silent)])
  }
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
      if (activeTab.value === 'history') await loadCaches(true)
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
    await loadStatus(true)
    if (activeTab.value === 'infra') await loadSites(true)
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

function filterByDownloader(name: string) {
  recordFilters.downloader = name
  recordFilters.status = 'all'
  recordFilters.page = 1
  activeTab.value = 'records'
  void loadRecords()
}

function selectCacheBucket(bucket: 'retry' | 'dead' | 'temp_error' | 'success') {
  cacheFilters.bucket = bucket
  cacheFilters.page = 1
  void loadCaches()
}

function jumpToRecords(statusKey: string) {
  activeTab.value = 'records'
  recordFilters.status = statusKey
  recordFilters.page = 1
  void loadRecords()
}

function countForStatus(key: string): number {
  const c = recordsData.value?.counts
  if (!c) return 0
  return (c as any)[key] ?? 0
}

function cacheCountFor(bucket: 'retry' | 'dead' | 'temp_error' | 'success'): number {
  const c = status.value?.cache_counts
  if (!c) return 0
  return c[bucket] ?? 0
}

function isFailedStatus(st: RecordStatus | string): boolean {
  return st !== 'success'
}

function recordRowIcon(st: RecordStatus | string): string {
  if (st === 'success') return 'mdi-check-circle'
  if (st === 'fail_retry') return 'mdi-clock-outline'
  return 'mdi-alert-circle'
}

function recordRowColor(st: RecordStatus | string): string {
  if (st === 'success') return 'success'
  if (st === 'fail_retry' || st === 'fail_temp') return 'warning'
  return 'error'
}

function bucketLabel(bucket: 'retry' | 'dead' | 'temp_error' | 'success'): string {
  return CACHE_BUCKETS.find(b => b.key === bucket)?.label || '缓存'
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
    <!-- 侧栏全页页头（嵌入弹窗时不重复绘制标题） -->
    <div v-if="!embedded" class="iy-head">
      <div class="iy-head__lead">
        <span class="iy-head__icon">
          <v-icon icon="mdi-seed-outline" size="18" />
        </span>
        <div class="iy-head__copy">
          <div class="iy-head__title-row">
            <span class="iy-head__title">IYUU自动辅种</span>
            <span
              v-if="status"
              class="iy-dot"
              :class="
                status.running
                  ? 'is-primary'
                  : status.enabled && status.configured
                    ? 'is-success'
                    : 'is-muted'
              "
            />
          </div>
          <div class="iy-head__sub">{{ headerSubtitle }}</div>
        </div>
      </div>

      <div class="iy-head__actions">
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
          icon="mdi-refresh"
          variant="text"
          size="small"
          title="刷新"
          :loading="refreshing"
          @click="refreshAll"
        />
        <v-menu location="bottom end">
          <template #activator="{ props: menuProps }">
            <v-btn icon="mdi-dots-vertical" variant="text" size="small" title="更多操作" v-bind="menuProps" />
          </template>
          <v-list density="compact" min-width="180">
            <v-list-item
              prepend-icon="mdi-broom"
              title="清空缓存并立即辅种"
              :disabled="!status?.configured || status?.running"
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
      </div>
    </div>

    <!-- 加载态 -->
    <div v-if="initialLoading" class="iy-loading">
      <v-progress-circular indeterminate color="primary" size="24" width="2" />
      <span>正在加载…</span>
    </div>

    <template v-else-if="status">
      <!-- 顶部导航 + 轻量摘要单行条 -->
      <div class="iy-topbar">
        <div class="iy-segmented" role="tablist">
          <button
            type="button"
            class="iy-segmented__btn"
            :class="{ 'is-active': activeTab === 'records' }"
            @click="activeTab = 'records'"
          >
            辅种记录
            <span v-if="status.recent_summary.total > 0" class="iy-tab-num">{{ status.recent_summary.total }}</span>
          </button>
          <button
            type="button"
            class="iy-segmented__btn"
            :class="{ 'is-active': activeTab === 'infra' }"
            @click="activeTab = 'infra'"
          >
            下载器与站点
            <span
              v-if="infraBadgeCount > 0"
              class="iy-tab-num"
              :class="status.site_summary.warning > 0 ? 'is-err' : 'is-info'"
            >
              {{ infraBadgeCount }}
            </span>
          </button>
          <button
            type="button"
            class="iy-segmented__btn"
            :class="{ 'is-active': activeTab === 'history' }"
            @click="activeTab = 'history'"
          >
            历史与缓存
          </button>
        </div>

        <div class="iy-topbar__right">
          <!-- 嵌入模式下的主操作按钮 -->
          <template v-if="embedded">
            <v-btn
              v-if="status.running"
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
              :disabled="!status.configured"
              @click="handleRun(false)"
            >
              立即辅种
            </v-btn>
            <v-btn
              icon="mdi-refresh"
              variant="text"
              size="small"
              title="刷新"
              :loading="refreshing"
              @click="refreshAll"
            />
            <v-menu location="bottom end">
              <template #activator="{ props: menuProps }">
                <v-btn icon="mdi-dots-vertical" variant="text" size="small" title="更多操作" v-bind="menuProps" />
              </template>
              <v-list density="compact" min-width="180">
                <v-list-item
                  prepend-icon="mdi-broom"
                  title="清空缓存并立即辅种"
                  :disabled="!status.configured || status.running"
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

          <!-- 全页模式下直接放单行可点击关键指标 -->
          <div v-else class="iy-summary-inline">
            <button type="button" class="iy-metric-link" @click="jumpToRecords('success')">
              成功 <strong class="is-success">{{ liveCounts.success }}</strong>
            </button>
            <span class="iy-sep">·</span>
            <button type="button" class="iy-metric-link" @click="jumpToRecords('failed')">
              失败 <strong :class="{ 'is-error': liveCounts.fail > 0 }">{{ liveCounts.fail }}</strong>
            </button>
            <span class="iy-sep">·</span>
            <span>存在 {{ liveCounts.exist }}</span>
            <span class="iy-sep">·</span>
            <button type="button" class="iy-metric-link" @click="activeTab = 'infra'">
              待校验 <strong :class="{ 'is-info': status.recheck_pending > 0 }">{{ status.recheck_pending }}</strong>
            </button>
            <span class="iy-sep">·</span>
            <button type="button" class="iy-metric-link" @click="activeTab = 'infra'">
              下载器 {{ onlineDownloaders }}/{{ status.downloaders.length }}
            </button>
          </div>
        </div>
      </div>

      <!-- 嵌入模式下的单行状态 + 摘要栏 -->
      <div v-if="embedded" class="iy-subbar">
        <div class="iy-subbar__left">
          <span
            class="iy-dot"
            :class="
              status.running
                ? 'is-primary'
                : status.enabled && status.configured
                  ? 'is-success'
                  : 'is-muted'
            "
          />
          <span>{{ headerSubtitle }}</span>
        </div>
        <div class="iy-summary-inline">
          <button type="button" class="iy-metric-link" @click="jumpToRecords('success')">
            成功 <strong class="is-success">{{ liveCounts.success }}</strong>
          </button>
          <span class="iy-sep">·</span>
          <button type="button" class="iy-metric-link" @click="jumpToRecords('failed')">
            失败 <strong :class="{ 'is-error': liveCounts.fail > 0 }">{{ liveCounts.fail }}</strong>
          </button>
          <span class="iy-sep">·</span>
          <button type="button" class="iy-metric-link" @click="activeTab = 'infra'">
            待校验 <strong :class="{ 'is-info': status.recheck_pending > 0 }">{{ status.recheck_pending }}</strong>
          </button>
          <span class="iy-sep">·</span>
          <button type="button" class="iy-metric-link" @click="activeTab = 'infra'">
            在线 {{ onlineDownloaders }}/{{ status.downloaders.length }}
          </button>
        </div>
      </div>

      <!-- 未配置提示 -->
      <div v-if="!status.configured" class="iy-notice iy-notice--warn">
        <v-icon icon="mdi-alert-outline" size="16" />
        <span>
          尚未完成配置（{{ !status.has_token ? '缺少 IYUU Token' : '未选择源下载器' }}），请先在插件配置中补充。
        </span>
        <v-btn
          v-if="embedded && showSwitch"
          size="x-small"
          variant="text"
          color="warning"
          @click="emit('switch')"
        >
          去配置
        </v-btn>
      </div>

      <!-- 实时进度条（仅运行中显示） -->
      <div v-if="status.running" class="iy-live">
        <div class="iy-live__row">
          <div class="iy-live__phase">
            <span class="iy-dot is-primary" />
            <span>{{ status.live.phase_label || '正在执行辅种任务' }}</span>
            <span v-if="status.live.current_downloader" class="iy-muted">
              · {{ status.live.current_downloader }}
              <template v-if="status.live.target_downloader && status.live.target_downloader !== status.live.current_downloader">
                → {{ status.live.target_downloader }}
              </template>
            </span>
          </div>
          <div class="iy-live__meta">
            <span v-if="status.live.total_batches > 0">
              批次 {{ status.live.processed_batches }}/{{ status.live.total_batches }}
            </span>
            <span>扫描 {{ status.live.scanned_torrents }}</span>
            <span class="is-success">成功 {{ status.live.counts.success }}</span>
            <span :class="{ 'is-error': status.live.counts.fail > 0 }">失败 {{ status.live.counts.fail }}</span>
          </div>
        </div>
        <v-progress-linear
          :indeterminate="!status.live.total_batches"
          :model-value="status.live.total_batches ? (status.live.processed_batches / status.live.total_batches) * 100 : 0"
          color="primary"
          height="3"
          rounded
        />
      </div>

      <!-- ============================================================== -->
      <!-- Tab 1: 辅种记录 -->
      <!-- ============================================================== -->
      <div v-if="activeTab === 'records'" class="iy-section-stack">
        <!-- 单行筛选条 -->
        <div class="iy-toolbar">
          <div class="iy-segmented iy-segmented--sm">
            <button
              type="button"
              class="iy-segmented__btn"
              :class="{ 'is-active': recordFilters.status === 'all' }"
              @click="selectRecordStatus('all')"
            >
              全部 <span class="iy-tab-num">{{ countForStatus('all') }}</span>
            </button>
            <button
              type="button"
              class="iy-segmented__btn"
              :class="{ 'is-active': recordFilters.status === 'success' }"
              @click="selectRecordStatus('success')"
            >
              成功 <span class="iy-tab-num">{{ countForStatus('success') }}</span>
            </button>
            <button
              type="button"
              class="iy-segmented__btn"
              :class="{ 'is-active': isFailFilterActive }"
              @click="selectRecordStatus('failed')"
            >
              失败 <span class="iy-tab-num" :class="{ 'is-err': countForStatus('failed') > 0 }">{{ countForStatus('failed') }}</span>
            </button>
          </div>

          <div class="iy-toolbar__inputs">
            <v-select
              v-model="recordFilters.downloader"
              :items="recordsData?.filters.downloaders || []"
              placeholder="下载器"
              clearable
              density="compact"
              variant="outlined"
              hide-details
              class="iy-input-select"
            />
            <v-select
              v-model="recordFilters.site"
              :items="recordsData?.filters.sites || []"
              placeholder="站点"
              clearable
              density="compact"
              variant="outlined"
              hide-details
              class="iy-input-select"
            />
            <v-text-field
              v-model="recordFilters.keyword"
              placeholder="搜索种子名 / Hash / 错误"
              prepend-inner-icon="mdi-magnify"
              clearable
              density="compact"
              variant="outlined"
              hide-details
              class="iy-input-search"
            />
            <v-menu location="bottom end">
              <template #activator="{ props: menuProps }">
                <v-btn icon="mdi-delete-sweep-outline" size="small" variant="text" title="清理记录" v-bind="menuProps" />
              </template>
              <v-list density="compact" min-width="150">
                <v-list-item title="清空失败记录" @click="handleClearRecords('failed')" />
                <v-list-item title="清空成功记录" @click="handleClearRecords('success')" />
                <v-list-item title="清空全部记录" @click="handleClearRecords('all')" />
              </v-list>
            </v-menu>
          </div>
        </div>

        <!-- 仅在查看「失败」时展示极简细分筛选 -->
        <div v-if="isFailFilterActive" class="iy-subfilters">
          <button
            v-for="sf in FAIL_SUBFILTERS"
            :key="sf.key"
            type="button"
            class="iy-text-tab"
            :class="{ 'is-active': recordFilters.status === sf.key }"
            @click="selectRecordStatus(sf.key)"
          >
            {{ sf.label }} ({{ countForStatus(sf.key) }})
          </button>
        </div>

        <div v-if="recordsLoading && !recordsData" class="iy-empty">
          <v-progress-circular indeterminate color="primary" size="22" width="2" />
        </div>

        <div v-else-if="!recordsData?.items.length" class="iy-empty">
          <v-icon icon="mdi-seed-outline" size="24" />
          <span>
            {{ recordFilters.status !== 'all' || recordFilters.keyword || recordFilters.downloader || recordFilters.site
              ? '当前筛选条件下无辅种记录'
              : '暂无辅种记录，点击「立即辅种」后将展示每个种子的注入与失败详情' }}
          </span>
        </div>

        <div v-else class="iy-list">
          <div v-for="rec in recordsData.items" :key="rec.id" class="iy-row-wrap">
            <!-- 主行：单图标 + 2行纯净文字 + 时间箭头 -->
            <div class="iy-row" @click="toggleRecordExpand(rec.id)">
              <v-icon :icon="recordRowIcon(rec.status)" :color="recordRowColor(rec.status)" size="16" class="iy-row__icon" />

              <div class="iy-row__body">
                <div class="iy-row__title">
                  <span class="iy-row__name" :title="rec.torrent_name || rec.target_hash">
                    {{ rec.torrent_name || shortHash(rec.target_hash) }}
                  </span>
                  <span v-if="rec.repacked" class="iy-inline-flag">重打包</span>
                </div>

                <div class="iy-row__meta">
                  <span>{{ rec.site_name || rec.site_domain || '未知站点' }}</span>
                  <span class="iy-sep">·</span>
                  <span>
                    <template v-if="rec.source_downloader && rec.source_downloader !== rec.target_downloader">
                      {{ rec.source_downloader }} → {{ rec.target_downloader }}
                    </template>
                    <template v-else>{{ rec.target_downloader || rec.source_downloader }}</template>
                  </span>
                  <template v-if="rec.size_bytes">
                    <span class="iy-sep">·</span>
                    <span>{{ formatBytes(rec.size_bytes) }}</span>
                  </template>
                  <template v-if="rec.status === 'success'">
                    <span class="iy-sep">·</span>
                    <span :class="`is-${recheckStateMeta(rec.recheck_state).tone}`">
                      {{ recheckStateMeta(rec.recheck_state).label }}
                    </span>
                    <template v-if="rec.category">
                      <span class="iy-sep">·</span>
                      <span>{{ rec.category }}</span>
                    </template>
                  </template>
                  <template v-else>
                    <span class="iy-sep">·</span>
                    <span :class="rec.status === 'fail_retry' ? 'is-warning' : 'is-error'">
                      {{ statusMeta(rec.status).label
                      }}<template v-if="rec.status === 'fail_retry' && rec.retry_max > 0">
                        ({{ rec.retry_tries }}/{{ rec.retry_max }})
                      </template>
                      <template v-if="rec.error_brief"> · {{ rec.error_brief }}</template>
                    </span>
                  </template>
                </div>
              </div>

              <div class="iy-row__right">
                <span class="iy-time">{{ formatShortTime(rec.timestamp) }}</span>
                <v-icon
                  :icon="expandedRecordIds.has(rec.id) ? 'mdi-chevron-up' : 'mdi-chevron-down'"
                  size="16"
                  class="iy-chevron"
                />
              </div>
            </div>

            <!-- 展开详情抽屉 -->
            <div v-if="expandedRecordIds.has(rec.id)" class="iy-drawer">
              <!-- 失败诊断区 -->
              <div v-if="isFailedStatus(rec.status)" class="iy-diag">
                <div class="iy-diag__head">
                  <span class="iy-diag__title">
                    失败诊断 · {{ errorStageLabel(rec.error_stage) }}
                    <template v-if="rec.error_code"> · HTTP {{ rec.error_code }}</template>
                  </span>
                  <v-btn
                    v-if="rec.target_hash"
                    size="x-small"
                    variant="text"
                    color="primary"
                    prepend-icon="mdi-backup-restore"
                    :loading="clearingHash === rec.target_hash"
                    @click.stop="handleClearSingleHash(rec.target_hash)"
                  >
                    移出缓存重试
                  </v-btn>
                </div>
                <div class="iy-kv-list">
                  <div class="iy-kv">
                    <span class="iy-kv__k">错误原因</span>
                    <span class="iy-kv__v is-error">{{ rec.error_reason || '未返回原因' }}</span>
                  </div>
                  <div v-if="rec.error_detail" class="iy-kv">
                    <span class="iy-kv__k">站点探测</span>
                    <span class="iy-kv__v">{{ rec.error_detail }}</span>
                  </div>
                  <div v-if="rec.masked_url" class="iy-kv">
                    <span class="iy-kv__k">脱敏路径</span>
                    <span class="iy-kv__v iy-mono">{{ rec.masked_url }}</span>
                  </div>
                  <div class="iy-kv">
                    <span class="iy-kv__k">重试策略</span>
                    <span class="iy-kv__v">
                      <template v-if="rec.status === 'fail_dead'">已判定永久失效，不再自动请求（可点击右上角移出缓存重试）</template>
                      <template v-else-if="rec.status === 'fail_retry'">
                        已试 {{ rec.retry_tries }}/{{ rec.retry_max }} 次，至少间隔 6 小时后自动复验
                      </template>
                      <template v-else-if="rec.status === 'fail_credential'">
                        凭据/权限被拒，本轮已停用该站，修复后下轮恢复
                      </template>
                      <template v-else>暂态异常，下轮自动重试</template>
                    </span>
                  </div>
                </div>
              </div>

              <!-- 种子与下载器详情 -->
              <div class="iy-detail-grid">
                <div class="iy-kv">
                  <span class="iy-kv__k">注入下载器</span>
                  <span class="iy-kv__v">
                    {{ rec.source_downloader || '—' }}
                    <template v-if="rec.target_downloader && rec.target_downloader !== rec.source_downloader">
                      → {{ rec.target_downloader }}
                    </template>
                    ({{ downloaderTypeLabel(rec.downloader_type) }})
                  </span>
                </div>

                <div class="iy-kv">
                  <span class="iy-kv__k">站点与详情</span>
                  <span class="iy-kv__v">
                    {{ rec.site_name || rec.site_domain }}
                    <template v-if="rec.torrent_id"> #{{ rec.torrent_id }}</template>
                    <a
                      v-if="rec.details_url"
                      :href="rec.details_url"
                      target="_blank"
                      rel="noopener noreferrer"
                      class="iy-ext-link"
                      @click.stop
                    >
                      详情页 <v-icon icon="mdi-open-in-new" size="11" />
                    </a>
                  </span>
                </div>

                <div class="iy-kv">
                  <span class="iy-kv__k">保存路径</span>
                  <span class="iy-kv__v iy-mono">{{ rec.save_path || '下载器默认路径' }}</span>
                </div>

                <div class="iy-kv">
                  <span class="iy-kv__k">目标 Hash</span>
                  <span class="iy-kv__v iy-mono">
                    {{ shortHash(rec.target_hash) }}
                    <button
                      v-if="rec.target_hash"
                      type="button"
                      class="iy-icon-btn"
                      title="复制完整 Hash"
                      @click.stop="handleCopy(rec.target_hash, '目标 InfoHash')"
                    >
                      <v-icon icon="mdi-content-copy" size="12" />
                    </button>
                  </span>
                </div>

                <div v-if="rec.actual_hash && rec.actual_hash !== rec.target_hash" class="iy-kv">
                  <span class="iy-kv__k">实际注入 Hash</span>
                  <span class="iy-kv__v iy-mono">
                    {{ shortHash(rec.actual_hash) }}
                    <button
                      type="button"
                      class="iy-icon-btn"
                      title="复制实际注入 Hash"
                      @click.stop="handleCopy(rec.actual_hash, '实际注入 Hash')"
                    >
                      <v-icon icon="mdi-content-copy" size="12" />
                    </button>
                  </span>
                </div>

                <div v-if="rec.status === 'success'" class="iy-kv">
                  <span class="iy-kv__k">校验与标签</span>
                  <span class="iy-kv__v">
                    {{ recheckStateMeta(rec.recheck_state).label }}
                    <template v-if="rec.skip_verify"> · 跳过校验{{ rec.auto_start ? '(自动开始)' : '(手动开始)' }}</template>
                    <template v-if="rec.tags?.length"> · {{ rec.tags.join(', ') }}</template>
                  </span>
                </div>
              </div>
            </div>
          </div>

          <div v-if="recordTotalPages > 1" class="iy-pager">
            <span>共 {{ recordsData.total }} 条 · {{ recordFilters.page }}/{{ recordTotalPages }}</span>
            <div class="iy-pager__btns">
              <v-btn
                size="x-small"
                variant="text"
                icon="mdi-chevron-left"
                :disabled="recordFilters.page <= 1"
                @click="recordFilters.page -= 1; void loadRecords()"
              />
              <v-btn
                size="x-small"
                variant="text"
                icon="mdi-chevron-right"
                :disabled="recordFilters.page >= recordTotalPages"
                @click="recordFilters.page += 1; void loadRecords()"
              />
            </div>
          </div>
        </div>
      </div>

      <!-- ============================================================== -->
      <!-- Tab 2: 下载器与站点 -->
      <!-- ============================================================== -->
      <div v-else-if="activeTab === 'infra'" class="iy-section-stack">
        <!-- 1. 下载器列表 -->
        <div class="iy-group">
          <div class="iy-group__head">
            <span class="iy-group__title">下载器 ({{ status.downloaders.length }})</span>
            <span class="iy-group__hint">{{ policySummary }}</span>
          </div>

          <div v-if="!status.downloaders.length" class="iy-empty iy-empty--sm">尚未配置下载器</div>
          <div v-else class="iy-list">
            <div
              v-for="dl in status.downloaders"
              :key="dl.name"
              class="iy-row iy-row--compact"
              title="点击查看该下载器相关辅种记录"
              @click="filterByDownloader(dl.name)"
            >
              <span class="iy-dot" :class="dl.active ? 'is-success' : 'is-error'" />
              <div class="iy-row__body">
                <div class="iy-row__title">
                  <span class="iy-row__name">{{ dl.name }}</span>
                  <span class="iy-muted iy-text-xs">{{ downloaderTypeLabel(dl.type) }}</span>
                  <span v-if="dl.is_split_target" class="iy-inline-flag is-primary-text">辅种目标</span>
                  <span v-else-if="dl.is_source" class="iy-muted iy-text-xs">源下载器</span>
                </div>
                <div class="iy-row__meta">
                  <span>{{ dl.active ? '在线' : '离线' }}</span>
                  <span class="iy-sep">·</span>
                  <span>上次扫描 {{ dl.last_scanned }}</span>
                  <span class="iy-sep">·</span>
                  <span>近期注入 <strong class="is-success">{{ dl.recent_injected }}</strong></span>
                  <span class="iy-sep">·</span>
                  <span>失败 <strong :class="{ 'is-error': dl.recent_failed > 0 }">{{ dl.recent_failed }}</strong></span>
                  <template v-if="dl.recheck_pending > 0">
                    <span class="iy-sep">·</span>
                    <span class="is-info">待校验 {{ dl.recheck_pending }}</span>
                  </template>
                </div>
              </div>
              <v-icon icon="mdi-chevron-right" size="16" class="iy-chevron" />
            </div>
          </div>
        </div>

        <!-- 2. 待校验队列 -->
        <div class="iy-group">
          <div class="iy-group__head">
            <span class="iy-group__title">待校验队列 ({{ recheckItems.length }})</span>
            <v-btn
              size="x-small"
              variant="text"
              color="primary"
              prepend-icon="mdi-clock-check-outline"
              :loading="actionBusy.recheck"
              @click="handleRecheckNow"
            >
              立即检查
            </v-btn>
          </div>

          <div v-if="recheckLoading" class="iy-empty iy-empty--sm">
            <v-progress-circular indeterminate color="primary" size="18" width="2" />
          </div>
          <div v-else-if="!recheckItems.length" class="iy-empty iy-empty--sm">
            当前待校验队列为空（新注入任务每 3 分钟自动轮询并在校验完整后启动做种）
          </div>
          <div v-else class="iy-list">
            <div v-for="item in recheckItems" :key="`${item.downloader}-${item.hash}`" class="iy-row iy-row--static">
              <div class="iy-row__body">
                <div class="iy-row__title">
                  <span class="iy-row__name" :title="item.name || item.hash">{{ item.name || shortHash(item.hash) }}</span>
                </div>
                <div class="iy-row__meta">
                  <span>{{ item.downloader }}</span>
                  <template v-if="item.site_name">
                    <span class="iy-sep">·</span>
                    <span>{{ item.site_name }}</span>
                  </template>
                  <span class="iy-sep">·</span>
                  <span :class="item.is_seeding ? 'is-success' : 'is-info'">{{ item.state }}</span>
                  <template v-if="item.size_bytes">
                    <span class="iy-sep">·</span>
                    <span>{{ formatBytes(item.size_bytes) }}</span>
                  </template>
                </div>
              </div>
              <div class="iy-prog">
                <span class="iy-time">{{ item.progress }}%</span>
                <v-progress-linear :model-value="item.progress" color="info" height="3" rounded style="inline-size: 72px" />
              </div>
            </div>
          </div>
        </div>

        <!-- 3. 站点健康 -->
        <div class="iy-group">
          <div class="iy-group__head">
            <span class="iy-group__title">站点健康 ({{ sites.length }})</span>
            <div class="iy-group__actions">
              <button
                type="button"
                class="iy-text-tab"
                :class="{ 'is-active': siteFilterMode === 'all' }"
                @click="siteFilterMode = 'all'"
              >
                全部
              </button>
              <button
                type="button"
                class="iy-text-tab"
                :class="{ 'is-active': siteFilterMode === 'warning' }"
                @click="siteFilterMode = 'warning'"
              >
                仅异常 ({{ warningSitesCount }})
              </button>
              <v-btn
                v-if="warningSitesCount > 0"
                size="x-small"
                variant="text"
                color="warning"
                :loading="actionBusy.unholdAll"
                @click="handleUnholdSite('')"
              >
                解除全部熔断
              </v-btn>
            </div>
          </div>

          <div class="iy-inline-search">
            <v-text-field
              v-model="siteKeyword"
              placeholder="搜索站点名 / 域名 / 异常信息"
              prepend-inner-icon="mdi-magnify"
              clearable
              density="compact"
              variant="outlined"
              hide-details
            />
          </div>

          <div v-if="sitesLoading && !sites.length" class="iy-empty iy-empty--sm">
            <v-progress-circular indeterminate color="primary" size="18" width="2" />
          </div>
          <div v-else-if="!filteredSites.length" class="iy-empty iy-empty--sm">无匹配站点</div>
          <div v-else class="iy-list">
            <div v-for="site in filteredSites" :key="`${site.domain}-${site.id}`" class="iy-row iy-row--static">
              <v-icon
                :icon="siteHealthMeta(site.health).icon"
                size="16"
                class="iy-row__icon"
                :class="`is-${siteHealthMeta(site.health).tone}`"
              />
              <div class="iy-row__body">
                <div class="iy-row__title">
                  <span class="iy-row__name">{{ site.name }}</span>
                  <span class="iy-mono iy-muted iy-text-xs">{{ site.domain }}</span>
                  <span
                    v-if="site.health !== 'ok' && site.health !== 'unknown'"
                    class="iy-text-xs"
                    :class="`is-${siteHealthMeta(site.health).tone}`"
                  >
                    {{ site.health_label }}
                  </span>
                </div>
                <div class="iy-row__meta">
                  <span>成功 {{ site.total_success }}</span>
                  <span class="iy-sep">·</span>
                  <span>失败 {{ site.total_fail }}</span>
                  <span class="iy-sep">·</span>
                  <span>额度 {{ site.round_requests }}/{{ site.round_limit }}</span>
                  <template v-if="site.last_error || site.probe_note">
                    <span class="iy-sep">·</span>
                    <span :class="{ 'is-error': Boolean(site.last_error) }">{{ site.last_error || site.probe_note }}</span>
                  </template>
                </div>
              </div>
              <div class="iy-row__actions">
                <v-btn
                  v-if="site.hold_remaining_rounds > 0 || site.health === 'down' || site.health === 'credential' || site.cooldown_remaining_sec > 0"
                  size="x-small"
                  variant="text"
                  color="warning"
                  :loading="unholdingDomain === site.domain"
                  @click="handleUnholdSite(site.domain)"
                >
                  解熔断
                </v-btn>
                <v-btn
                  size="x-small"
                  variant="text"
                  :loading="testingDomain === site.domain"
                  @click="handleTestSite(site)"
                >
                  测试
                </v-btn>
              </div>
            </div>
          </div>
        </div>
      </div>

      <!-- ============================================================== -->
      <!-- Tab 3: 历史与缓存 -->
      <!-- ============================================================== -->
      <div v-else-if="activeTab === 'history'" class="iy-section-stack">
        <!-- 1. 最近运行历史 -->
        <div class="iy-group">
          <div class="iy-group__head">
            <span class="iy-group__title">运行历史 (最近 {{ runs.length }} 轮)</span>
          </div>

          <div v-if="runsLoading && !runs.length" class="iy-empty iy-empty--sm">
            <v-progress-circular indeterminate color="primary" size="18" width="2" />
          </div>
          <div v-else-if="!runs.length" class="iy-empty iy-empty--sm">暂无运行历史记录</div>
          <div v-else class="iy-list">
            <div v-for="run in runs" :key="run.run_id" class="iy-row-wrap">
              <div class="iy-row iy-row--compact" @click="toggleRunExpand(run.run_id)">
                <span class="iy-dot" :class="`is-${runStatusMeta(run.status).tone}`" />
                <div class="iy-row__body">
                  <div class="iy-row__title">
                    <span class="iy-row__name iy-mono">{{ run.started_at }}</span>
                    <span class="iy-muted iy-text-xs">
                      {{ runStatusMeta(run.status).label }} · {{ triggerLabel(run.trigger) }} · {{ formatDuration(run.duration_sec) }}
                    </span>
                  </div>
                  <div class="iy-row__meta">
                    <span>扫描 {{ run.counts.scanned || 0 }}</span>
                    <span class="iy-sep">·</span>
                    <span class="is-success">成功 {{ run.counts.success }}</span>
                    <span class="iy-sep">·</span>
                    <span>存在 {{ run.counts.exist }}</span>
                    <span class="iy-sep">·</span>
                    <span :class="{ 'is-error': run.counts.fail > 0 }">失败 {{ run.counts.fail }}</span>
                    <span class="iy-sep">·</span>
                    <span>跳过 {{ run.counts.skipped }}</span>
                  </div>
                </div>
                <v-icon
                  :icon="expandedRunIds.has(run.run_id) ? 'mdi-chevron-up' : 'mdi-chevron-down'"
                  size="16"
                  class="iy-chevron"
                />
              </div>

              <div v-if="expandedRunIds.has(run.run_id)" class="iy-drawer">
                <div v-if="run.abort_message" class="iy-kv-line is-error">中止原因：{{ run.abort_message }}</div>
                <div v-if="run.iyuu_soft_fails > 0" class="iy-kv-line is-warning">
                  IYUU 接口抖动 {{ run.iyuu_soft_fails }} 次，已跳过异常批次继续执行。
                </div>

                <div v-if="run.downloaders?.length" class="iy-sublist">
                  <div v-for="dl in run.downloaders" :key="dl.name" class="iy-sublist__row">
                    <strong>
                      {{ dl.name
                      }}<template v-if="dl.target_downloader && dl.target_downloader !== dl.name"> → {{ dl.target_downloader }}</template>
                    </strong>
                    <span class="iy-muted">
                      扫描 {{ dl.scanned }} · 待查 {{ dl.eligible }} · 成功 {{ dl.success }} · 存在 {{ dl.exist }} · 失败 {{ dl.fail }}
                    </span>
                  </div>
                </div>

                <div v-if="Object.keys(run.skip_reasons || {}).length" class="iy-kv-line">
                  <span class="iy-muted">跳过分布：</span>
                  {{ Object.entries(run.skip_reasons).map(([k, v]) => `${k} ${v}`).join(' · ') }}
                </div>
                <div v-if="Object.keys(run.site_fail_counts || {}).length" class="iy-kv-line">
                  <span class="iy-muted">失败站点：</span>
                  <span class="is-error">
                    {{ Object.entries(run.site_fail_counts).map(([k, v]) => `${k} ${v}`).join(' · ') }}
                  </span>
                </div>
                <div v-if="run.hold_notices?.length" class="iy-kv-line is-warning">
                  跨轮熔断：{{ run.hold_notices.join('；') }}
                </div>
              </div>
            </div>
          </div>
        </div>

        <!-- 2. 缓存管理 -->
        <div class="iy-group">
          <div class="iy-group__head">
            <span class="iy-group__title">辅种缓存 ({{ status.cache_counts.total }})</span>
            <div class="iy-group__actions">
              <v-btn
                size="x-small"
                variant="text"
                :disabled="!cacheCountFor(cacheFilters.bucket) || actionBusy.clearCache"
                @click="handleClearCacheBucket(cacheFilters.bucket, `${bucketLabel(cacheFilters.bucket)}缓存`)"
              >
                清空当前桶
              </v-btn>
              <v-btn
                size="x-small"
                variant="text"
                color="error"
                :loading="actionBusy.clearCache"
                :disabled="!status.cache_counts.total"
                @click="handleClearCacheBucket('all', '全部缓存')"
              >
                清空全部
              </v-btn>
            </div>
          </div>

          <div class="iy-toolbar">
            <div class="iy-segmented iy-segmented--sm">
              <button
                v-for="b in CACHE_BUCKETS"
                :key="b.key"
                type="button"
                class="iy-segmented__btn"
                :class="{ 'is-active': cacheFilters.bucket === b.key }"
                @click="selectCacheBucket(b.key)"
              >
                {{ b.label }} <span class="iy-tab-num">{{ cacheCountFor(b.key) }}</span>
              </button>
            </div>

            <v-text-field
              v-model="cacheFilters.keyword"
              placeholder="搜索 Hash / 种子名 / 站点"
              prepend-inner-icon="mdi-magnify"
              clearable
              density="compact"
              variant="outlined"
              hide-details
              class="iy-input-search"
            />
          </div>

          <div v-if="cachesLoading && !cachesData" class="iy-empty iy-empty--sm">
            <v-progress-circular indeterminate color="primary" size="18" width="2" />
          </div>
          <div v-else-if="!cachesData?.items.length" class="iy-empty iy-empty--sm">该缓存桶为空</div>
          <div v-else class="iy-list">
            <div v-for="row in cachesData.items" :key="row.hash" class="iy-row iy-row--static">
              <div class="iy-row__body">
                <div class="iy-row__title">
                  <span class="iy-row__name" :title="row.torrent_name || row.hash">{{ row.torrent_name || row.hash }}</span>
                </div>
                <div class="iy-row__meta">
                  <span class="iy-mono">{{ shortHash(row.hash) }}</span>
                  <button
                    type="button"
                    class="iy-icon-btn"
                    title="复制完整 Hash"
                    @click="handleCopy(row.hash, 'InfoHash')"
                  >
                    <v-icon icon="mdi-content-copy" size="11" />
                  </button>
                  <template v-if="row.site_name">
                    <span class="iy-sep">·</span>
                    <span>{{ row.site_name }}</span>
                  </template>
                  <template v-if="row.target_downloader">
                    <span class="iy-sep">·</span>
                    <span>{{ row.target_downloader }}</span>
                  </template>
                  <template v-if="row.bucket === 'retry'">
                    <span class="iy-sep">·</span>
                    <span class="is-warning">已试 {{ row.tries }}/{{ row.max }}</span>
                  </template>
                  <template v-if="row.error_brief">
                    <span class="iy-sep">·</span>
                    <span class="is-error">{{ row.error_brief }}</span>
                  </template>
                  <template v-if="row.next_retry_at">
                    <span class="iy-sep">·</span>
                    <span>复验 {{ formatShortTime(row.next_retry_at) }}</span>
                  </template>
                </div>
              </div>
              <v-btn
                size="x-small"
                variant="text"
                :loading="clearingHash === row.hash"
                @click="handleClearSingleHash(row.hash)"
              >
                移出
              </v-btn>
            </div>

            <div v-if="cacheTotalPages > 1" class="iy-pager">
              <span>共 {{ cachesData.total }} 条 · {{ cacheFilters.page }}/{{ cacheTotalPages }}</span>
              <div class="iy-pager__btns">
                <v-btn
                  size="x-small"
                  variant="text"
                  icon="mdi-chevron-left"
                  :disabled="cacheFilters.page <= 1"
                  @click="cacheFilters.page -= 1; void loadCaches()"
                />
                <v-btn
                  size="x-small"
                  variant="text"
                  icon="mdi-chevron-right"
                  :disabled="cacheFilters.page >= cacheTotalPages"
                  @click="cacheFilters.page += 1; void loadCaches()"
                />
              </div>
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
}

.iy-wb:not(.iy-wb--embedded) {
  max-inline-size: 1120px;
  margin-inline: auto;
  padding: 6px 4px 28px;
}

/* 顶栏（全页） */
.iy-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.iy-head__lead {
  display: flex;
  align-items: center;
  gap: 10px;
  min-inline-size: 0;
}

.iy-head__icon {
  display: inline-flex;
  flex-shrink: 0;
  align-items: center;
  justify-content: center;
  block-size: 32px;
  inline-size: 32px;
  border-radius: 8px;
  background-color: rgba(var(--v-theme-primary), 0.12);
  color: rgb(var(--v-theme-primary));
}

.iy-head__copy {
  min-inline-size: 0;
}

.iy-head__title-row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.iy-head__title {
  font-size: 16px;
  font-weight: 600;
  line-height: 1.3;
}

.iy-head__sub {
  margin-block-start: 1px;
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 12px;
}

.iy-head__actions {
  display: flex;
  align-items: center;
  gap: 4px;
}

/* 状态圆点 */
.iy-dot {
  flex-shrink: 0;
  inline-size: 7px;
  block-size: 7px;
  border-radius: 999px;
}

.iy-dot.is-success {
  background-color: rgb(var(--v-theme-success));
}

.iy-dot.is-primary {
  background-color: rgb(var(--v-theme-primary));
  animation: iy-pulse 1.4s ease-in-out infinite;
}

.iy-dot.is-warning {
  background-color: rgb(var(--v-theme-warning));
}

.iy-dot.is-error {
  background-color: rgb(var(--v-theme-error));
}

.iy-dot.is-muted,
.iy-dot.is-neutral {
  background-color: rgba(var(--v-theme-on-surface), 0.3);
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

/* 导航 + 指标单行栏 */
.iy-topbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.iy-topbar__right {
  display: flex;
  align-items: center;
  gap: 4px;
}

.iy-subbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding-block: 6px;
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
  border-block-end: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
  color: rgba(var(--v-theme-on-surface), 0.6);
  font-size: 12px;
}

.iy-subbar__left {
  display: inline-flex;
  align-items: center;
  gap: 7px;
}

.iy-summary-inline {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  color: rgba(var(--v-theme-on-surface), 0.6);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.iy-metric-link {
  padding: 0;
  border: 0;
  background: transparent;
  color: inherit;
  font: inherit;
  cursor: pointer;
}

.iy-metric-link:hover {
  color: rgb(var(--v-theme-on-surface));
}

.iy-metric-link strong {
  color: rgb(var(--v-theme-on-surface));
  font-weight: 600;
}

/* NEO 分段控件 */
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
  gap: 5px;
  block-size: 28px;
  padding-inline: 12px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.64);
  font-size: 12.5px;
  font-weight: 500;
  cursor: pointer;
  white-space: nowrap;
  transition: all 140ms ease;
}

.iy-segmented--sm .iy-segmented__btn {
  block-size: 26px;
  padding-inline: 10px;
  font-size: 12px;
}

.iy-segmented__btn:hover {
  color: rgb(var(--v-theme-on-surface));
}

.iy-segmented__btn.is-active {
  border-color: var(--mp-tab-active-border, rgba(var(--v-theme-on-surface), 0.09));
  background-color: var(--mp-tab-active-bg, rgb(var(--v-theme-surface)));
  box-shadow: var(--mp-tab-active-shadow, 0 1px 2px rgba(0, 0, 0, 0.1));
  color: rgb(var(--v-theme-on-surface));
  font-weight: 600;
}

.iy-tab-num {
  color: rgba(var(--v-theme-on-surface), 0.5);
  font-size: 11px;
  font-variant-numeric: tabular-nums;
}

.iy-tab-num.is-err {
  color: rgb(var(--v-theme-error));
}

.iy-tab-num.is-info {
  color: rgb(var(--v-theme-info));
}

/* 提示与运行条 */
.iy-notice {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border-radius: 8px;
  font-size: 12.5px;
}

.iy-notice--warn {
  background-color: rgba(var(--v-theme-warning), 0.1);
  color: rgba(var(--v-theme-on-surface), 0.86);
}

.iy-live {
  display: flex;
  flex-direction: column;
  gap: 7px;
  padding: 10px 14px;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
}

.iy-live__row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
}

.iy-live__phase {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  font-weight: 500;
}

.iy-live__meta {
  display: inline-flex;
  align-items: center;
  gap: 10px;
  color: rgba(var(--v-theme-on-surface), 0.64);
  font-variant-numeric: tabular-nums;
}

/* 主体布局 */
.iy-section-stack {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.iy-group {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.iy-group__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.iy-group__title {
  color: rgba(var(--v-theme-on-surface), 0.68);
  font-size: 12.5px;
  font-weight: 600;
}

.iy-group__hint {
  color: rgba(var(--v-theme-on-surface), 0.48);
  font-size: 11.5px;
}

.iy-group__actions {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

/* 筛选条 */
.iy-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.iy-toolbar__inputs {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.iy-input-select {
  inline-size: 128px;
}

.iy-input-search {
  inline-size: 210px;
}

.iy-inline-search {
  max-inline-size: 280px;
}

.iy-subfilters {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 14px;
  margin-block-start: -6px;
  padding-inline: 2px;
}

.iy-text-tab {
  padding: 2px 0;
  border: 0;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.54);
  font-size: 12px;
  cursor: pointer;
}

.iy-text-tab:hover {
  color: rgb(var(--v-theme-on-surface));
}

.iy-text-tab.is-active {
  color: rgb(var(--v-theme-primary));
  font-weight: 600;
}

/* 无框凹槽极简列表 */
.iy-list {
  overflow: hidden;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.032));
}

.iy-row-wrap + .iy-row-wrap,
.iy-row + .iy-row {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
}

.iy-row {
  display: flex;
  align-items: center;
  gap: 11px;
  padding: 10px 14px;
  cursor: pointer;
  transition: background-color 140ms ease;
}

.iy-row:hover {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.035));
}

.iy-row--static {
  cursor: default;
}

.iy-row--static:hover {
  background-color: transparent;
}

.iy-row--compact {
  padding-block: 9px;
}

.iy-row__icon {
  flex-shrink: 0;
}

.iy-row__body {
  flex: 1 1 auto;
  min-inline-size: 0;
}

.iy-row__title {
  display: flex;
  align-items: baseline;
  gap: 7px;
  min-inline-size: 0;
}

.iy-row__name {
  overflow: hidden;
  color: rgba(var(--v-theme-on-surface), 0.92);
  font-size: 13px;
  font-weight: 500;
  line-height: 1.35;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.iy-inline-flag {
  flex-shrink: 0;
  color: rgb(var(--v-theme-info));
  font-size: 11px;
  font-weight: 500;
}

.iy-row__meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 5px;
  margin-block-start: 2px;
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 11.5px;
  line-height: 1.35;
}

.iy-row__right {
  display: inline-flex;
  flex-shrink: 0;
  align-items: center;
  gap: 6px;
}

.iy-row__actions {
  display: inline-flex;
  flex-shrink: 0;
  align-items: center;
  gap: 2px;
}

.iy-time {
  color: rgba(var(--v-theme-on-surface), 0.48);
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.iy-chevron {
  color: rgba(var(--v-theme-on-surface), 0.42);
}

/* 展开抽屉 */
.iy-drawer {
  display: flex;
  flex-direction: column;
  gap: 10px;
  padding: 10px 14px 12px 41px;
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.06));
  background-color: rgba(var(--v-theme-on-surface), 0.018);
  font-size: 12px;
}

.iy-diag {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 11px;
  border-radius: 8px;
  background-color: rgba(var(--v-theme-error), 0.06);
}

.iy-diag__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.iy-diag__title {
  color: rgb(var(--v-theme-error));
  font-size: 12px;
  font-weight: 600;
}

.iy-kv-list {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.iy-detail-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px 16px;
}

.iy-kv {
  display: flex;
  align-items: baseline;
  gap: 8px;
  min-inline-size: 0;
  line-height: 1.45;
}

.iy-kv__k {
  flex-shrink: 0;
  color: rgba(var(--v-theme-on-surface), 0.48);
  font-size: 11.5px;
}

.iy-kv__v {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 5px;
  min-inline-size: 0;
  color: rgba(var(--v-theme-on-surface), 0.86);
  word-break: break-all;
}

.iy-kv-line {
  line-height: 1.45;
}

.iy-sublist {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.iy-sublist__row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-variant-numeric: tabular-nums;
}

.iy-prog {
  display: inline-flex;
  flex-shrink: 0;
  align-items: center;
  gap: 8px;
}

.iy-ext-link {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  color: rgb(var(--v-theme-primary));
  text-decoration: none;
}

.iy-ext-link:hover {
  text-decoration: underline;
}

.iy-icon-btn {
  display: inline-flex;
  align-items: center;
  padding: 1px;
  border: 0;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.5);
  cursor: pointer;
}

.iy-icon-btn:hover {
  color: rgb(var(--v-theme-primary));
}

/* 分页与空态 */
.iy-pager {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 6px 14px;
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
  color: rgba(var(--v-theme-on-surface), 0.54);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.iy-pager__btns {
  display: inline-flex;
  gap: 2px;
}

.iy-loading,
.iy-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 36px 16px;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.032));
  color: rgba(var(--v-theme-on-surface), 0.52);
  font-size: 12.5px;
  text-align: center;
}

.iy-empty--sm {
  flex-direction: row;
  padding: 16px;
}

/* 文本辅助色 */
.iy-sep {
  opacity: 0.4;
}

.iy-muted {
  color: rgba(var(--v-theme-on-surface), 0.52);
}

.iy-text-xs {
  font-size: 11.5px;
}

.iy-mono {
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
}

.is-success {
  color: rgb(var(--v-theme-success)) !important;
}

.is-error {
  color: rgb(var(--v-theme-error)) !important;
}

.is-warning {
  color: rgb(var(--v-theme-warning)) !important;
}

.is-info {
  color: rgb(var(--v-theme-info)) !important;
}

.is-primary-text {
  color: rgb(var(--v-theme-primary)) !important;
}

@media (max-width: 720px) {
  .iy-detail-grid {
    grid-template-columns: 1fr;
  }

  .iy-drawer {
    padding-inline-start: 14px;
  }

  .iy-input-select,
  .iy-input-search {
    inline-size: 100%;
  }
}
</style>
