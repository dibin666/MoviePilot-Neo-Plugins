<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import DayEventsDialog from './cards/DayEventsDialog.vue'
import EventRow from './cards/EventRow.vue'
import type { GistStatus, TimeLineItem } from '../types'
import {
  addDays,
  compareItems,
  ensureImageSettings,
  formatDateWeekday,
  formatEpisode,
  formatTimeRange,
  getDaypartKey,
  getErrorMessage,
  getImageUrl,
  normalizeItems,
  openMediaDetail,
  PLUGIN_ID,
  startOfToday,
  toDateKey,
} from '../utils/calendar'
import { buildSubscribeUrl, copyText, downloadIcs, loadGistStatus, loadSystemEnv, syncGist, useHostToast } from '../utils/actions'

const props = defineProps({
  api: {
    type: Object,
    required: true,
  },
  // 是否嵌入在插件详情弹窗中（宿主 PluginDataDialog 已自带标题栏与关闭/配置按钮）
  embedded: {
    type: Boolean,
    default: false,
  },
  // 兼容旧宿主或独立预览时可选显示切换配置按钮
  showSwitch: {
    type: Boolean,
    default: false,
  },
})

const emit = defineEmits(['close', 'switch'])

const toast = useHostToast()

const WEEK_LABELS = ['一', '二', '三', '四', '五', '六', '日']
const TYPE_FILTERS = [
  { value: 'all', title: '全部', icon: 'mdi-view-grid-outline' },
  { value: '电视剧', title: '剧集', icon: 'mdi-television-play' },
  { value: '电影', title: '电影', icon: 'mdi-movie-open-outline' },
]
const LEGENDS = [
  { key: 'morning', text: '上午' },
  { key: 'afternoon', text: '下午' },
  { key: 'evening', text: '晚间' },
  { key: 'late', text: '深夜' },
  { key: 'allday', text: '时间待定' },
]

// 当前月份（1 号）
const today = ref(startOfToday())
const cursor = ref(new Date(today.value.getFullYear(), today.value.getMonth(), 1))
const typeFilter = ref<string>('all')
const hideObtained = ref(false)

const items = ref<TimeLineItem[]>([])
const loading = ref(false)
const loadError = ref('')
const refreshing = ref(false)
const gistStatus = ref<GistStatus | null>(null)
const syncingGist = ref(false)

// 屏幕宽度，窄屏使用列表视图
const viewportWidth = ref(typeof window !== 'undefined' ? window.innerWidth : 1280)
const compact = computed(() => viewportWidth.value < 760)

const dialog = reactive({
  show: false,
  date: '',
  items: [] as TimeLineItem[],
})

let requestId = 0
let refreshTimers: ReturnType<typeof setTimeout>[] = []

const monthLabel = computed(() => `${cursor.value.getFullYear()}年${cursor.value.getMonth() + 1}月`)

const isCurrentMonth = computed(
  () => cursor.value.getFullYear() === today.value.getFullYear() && cursor.value.getMonth() === today.value.getMonth(),
)

// 月历网格：周一为每周第一天
const gridRange = computed(() => {
  const first = cursor.value
  const offset = (first.getDay() + 6) % 7
  const start = addDays(first, -offset)
  const daysInMonth = new Date(first.getFullYear(), first.getMonth() + 1, 0).getDate()
  const weeks = Math.ceil((offset + daysInMonth) / 7)
  return { start, end: addDays(start, weeks * 7 - 1), weeks }
})

const filteredItems = computed(() =>
  items.value.filter(item => {
    if (typeFilter.value !== 'all' && item.type !== typeFilter.value) return false
    if (hideObtained.value && item.downloaded) return false
    return true
  }),
)

const itemsByDate = computed(() => {
  const map = new Map<string, TimeLineItem[]>()
  for (const item of filteredItems.value) {
    if (!map.has(item.date)) map.set(item.date, [])
    map.get(item.date)!.push(item)
  }
  map.forEach(list => list.sort(compareItems))
  return map
})

const weeks = computed(() => {
  const result: {
    key: string
    days: {
      key: string
      day: number
      inMonth: boolean
      isToday: boolean
      isPast: boolean
      weekend: boolean
      items: TimeLineItem[]
    }[]
  }[] = []
  const todayKey = toDateKey(today.value)
  const month = cursor.value.getMonth()
  for (let w = 0; w < gridRange.value.weeks; w++) {
    const days = []
    for (let d = 0; d < 7; d++) {
      const date = addDays(gridRange.value.start, w * 7 + d)
      const key = toDateKey(date)
      days.push({
        key,
        day: date.getDate(),
        inMonth: date.getMonth() === month,
        isToday: key === todayKey,
        isPast: key < todayKey,
        weekend: d >= 5,
        items: itemsByDate.value.get(key) ?? [],
      })
    }
    result.push({ key: days[0].key, days })
  }
  return result
})

// 窄屏列表：本月有播出的日期
const agendaDays = computed(() => {
  const month = cursor.value.getMonth()
  return Array.from(itemsByDate.value.entries())
    .filter(([key]) => Number(key.slice(5, 7)) - 1 === month)
    .sort(([a], [b]) => (a < b ? -1 : 1))
    .map(([key, list]) => ({ key, items: list }))
})

// 本月统计
const stats = computed(() => {
  const month = cursor.value.getMonth()
  const monthItems = filteredItems.value.filter(item => Number(item.date.slice(5, 7)) - 1 === month)
  const todayKey = toDateKey(today.value)
  return {
    total: monthItems.length,
    shows: new Set(monthItems.map(item => item.id)).size,
    today: (itemsByDate.value.get(todayKey) ?? []).length,
  }
})

async function loadEvents() {
  const current = ++requestId
  loading.value = true
  loadError.value = ''
  try {
    const response = await props.api.get(`plugin/${PLUGIN_ID}/events`, {
      params: { start: toDateKey(gridRange.value.start), end: toDateKey(gridRange.value.end) },
    })
    if (current !== requestId) return
    items.value = normalizeItems(response)
  } catch (error) {
    if (current !== requestId) return
    console.error(error)
    loadError.value = getErrorMessage(error, '日历数据加载失败')
  } finally {
    if (current === requestId) loading.value = false
  }
}

function shiftMonth(delta: number) {
  cursor.value = new Date(cursor.value.getFullYear(), cursor.value.getMonth() + delta, 1)
}

function goToday() {
  today.value = startOfToday()
  cursor.value = new Date(today.value.getFullYear(), today.value.getMonth(), 1)
}

function openDay(key: string, list: TimeLineItem[]) {
  dialog.date = key
  dialog.items = list
  dialog.show = true
}

function handleOpenMedia(item: TimeLineItem) {
  dialog.show = false
  if (props.embedded) emit('close')
  openMediaDetail(item)
}

function cellTitle(item: TimeLineItem): string {
  const episode = formatEpisode(item)
  return [item.name || item.summary, episode, item.episode_name, formatTimeRange(item)].filter(Boolean).join(' · ')
}

function clearRefreshTimers() {
  refreshTimers.forEach(timer => clearTimeout(timer))
  refreshTimers = []
}

async function refreshData() {
  refreshing.value = true
  try {
    const result = await props.api.post(`plugin/${PLUGIN_ID}/refresh`)
    if (result?.success === false) {
      toast.error(result?.message || '刷新失败')
      return
    }
    toast.info(result?.message || '已开始刷新日历数据')
    clearRefreshTimers()
    // 刷新在后台进行，分几次拉取最新结果
    refreshTimers = [5000, 15000, 40000].map(delay => setTimeout(() => void loadEvents(), delay))
  } catch (error) {
    toast.error(getErrorMessage(error, '刷新失败'))
  } finally {
    refreshing.value = false
  }
}

async function handleDownload() {
  try {
    await downloadIcs(props.api)
    toast.success('ICS 文件已下载')
  } catch (error) {
    console.error(error)
    toast.error('ICS 文件下载失败')
  }
}

async function handleCopyUrl() {
  const env = await loadSystemEnv(props.api)
  if (!env) {
    toast.warning('仅管理员可获取订阅链接，请在插件配置中复制')
    return
  }
  const ok = await copyText(buildSubscribeUrl(env.domain, env.token))
  if (ok) toast.success('iCal 订阅链接已复制，请妥善保管（包含 API 令牌）')
  else toast.error('复制失败，请检查浏览器权限')
}

async function fetchGistStatus() {
  gistStatus.value = await loadGistStatus(props.api)
}

async function handleCopyGistUrl() {
  const url = gistStatus.value?.subscribe_url
  if (!url) {
    toast.warning('尚未生成 GitHub Gist 订阅链接，请先在插件配置中完成授权同步')
    return
  }
  const ok = await copyText(url)
  if (ok) toast.success('GitHub Gist 订阅链接已复制')
  else toast.error('复制失败，请检查浏览器权限')
}

async function handleSyncGist() {
  if (syncingGist.value) return
  syncingGist.value = true
  try {
    const res = await syncGist(props.api)
    if (res?.data) gistStatus.value = res.data
    if (res?.success) toast.success(res.message || '已同步到 GitHub Gist')
    else toast.error(res?.message || '同步到 GitHub Gist 失败')
  } catch (error) {
    toast.error(getErrorMessage(error, '同步到 GitHub Gist 失败'))
  } finally {
    syncingGist.value = false
  }
}

function handleResize() {
  viewportWidth.value = window.innerWidth
}

watch(gridRange, () => void loadEvents())

onMounted(() => {
  window.addEventListener('resize', handleResize, { passive: true })
  void ensureImageSettings(props.api)
  void loadEvents()
  void fetchGistStatus()
})

onBeforeUnmount(() => {
  window.removeEventListener('resize', handleResize)
  clearRefreshTimers()
})
</script>

<template>
  <div class="sc-calendar" :class="{ 'sc-calendar--embedded': embedded, 'sc-calendar--compact': compact }">
    <!-- 全页页头（对齐 NEO Quiet Workbench 页头节奏；嵌入详情弹窗时由宿主标题栏承载） -->
    <div v-if="!embedded" class="sc-header">
      <div class="sc-header__lead">
        <span class="sc-header__icon">
          <v-icon icon="mdi-calendar" size="18" />
        </span>
        <div class="sc-header__copy">
          <div class="sc-header__title">订阅日历</div>
          <div class="sc-header__stats">
            本月 {{ stats.shows }} 部 · {{ stats.total }} 次播出 · 今日 {{ stats.today }}
          </div>
        </div>
      </div>

      <div class="sc-header__actions">
        <v-btn
          icon="mdi-refresh"
          variant="text"
          size="small"
          title="重新获取播出信息"
          :loading="refreshing"
          @click="refreshData"
        />
        <v-menu location="bottom end">
          <template #activator="{ props: menuProps }">
            <v-btn icon="mdi-dots-vertical" variant="text" size="small" title="更多操作" v-bind="menuProps" />
          </template>
          <v-list density="compact" min-width="200">
            <v-list-item
              v-if="gistStatus?.subscribe_url"
              prepend-icon="mdi-github"
              title="复制 Gist 订阅链接"
              @click="handleCopyGistUrl"
            />
            <v-list-item
              v-if="gistStatus?.authenticated"
              prepend-icon="mdi-cloud-upload-outline"
              :title="syncingGist ? '正在同步到 Gist…' : '同步到 GitHub Gist'"
              :disabled="syncingGist"
              @click="handleSyncGist"
            />
            <v-list-item prepend-icon="mdi-link-variant" title="复制本地 iCal 订阅链接" @click="handleCopyUrl" />
            <v-list-item prepend-icon="mdi-download" title="下载 ICS 文件" @click="handleDownload" />
          </v-list>
        </v-menu>
      </div>
    </div>

    <!-- 控制栏：月份导航 + NEO 分段筛选与无框开关胶囊 -->
    <div class="sc-controls">
      <div class="sc-controls__nav">
        <div class="sc-month-stepper">
          <button type="button" class="sc-icon-btn" title="上个月" aria-label="上个月" @click="shiftMonth(-1)">
            <v-icon icon="mdi-chevron-left" size="18" />
          </button>
          <span class="sc-month-label">{{ monthLabel }}</span>
          <button type="button" class="sc-icon-btn" title="下个月" aria-label="下个月" @click="shiftMonth(1)">
            <v-icon icon="mdi-chevron-right" size="18" />
          </button>
        </div>

        <button
          type="button"
          class="sc-today-btn"
          :class="{ 'is-emphasized': !isCurrentMonth }"
          @click="goToday"
        >
          今天
        </button>

        <span v-if="embedded" class="sc-embedded-stats">
          本月 {{ stats.shows }} 部 · {{ stats.total }} 次 · 今日 {{ stats.today }}
        </span>
      </div>

      <div class="sc-controls__filters">
        <div class="sc-segmented" role="tablist" aria-label="媒体类型筛选">
          <button
            v-for="filter in TYPE_FILTERS"
            :key="filter.value"
            type="button"
            role="tab"
            :aria-selected="typeFilter === filter.value"
            class="sc-segmented__btn"
            :class="{ 'is-active': typeFilter === filter.value }"
            @click="typeFilter = filter.value"
          >
            <v-icon :icon="filter.icon" size="14" class="sc-segmented__icon" />
            <span>{{ filter.title }}</span>
          </button>
        </div>

        <button
          type="button"
          role="switch"
          :aria-checked="hideObtained"
          class="sc-toggle-pill"
          :class="{ 'is-active': hideObtained }"
          :title="hideObtained ? '显示已获取的剧集' : '隐藏已获取的剧集'"
          @click="hideObtained = !hideObtained"
        >
          <v-icon :icon="hideObtained ? 'mdi-eye-off-outline' : 'mdi-eye-outline'" size="14" />
          <span>隐藏已获取</span>
        </button>

        <template v-if="embedded">
          <v-btn
            icon="mdi-refresh"
            variant="text"
            size="small"
            title="重新获取播出信息"
            :loading="refreshing"
            @click="refreshData"
          />
          <v-menu location="bottom end">
            <template #activator="{ props: menuProps }">
              <v-btn icon="mdi-dots-vertical" variant="text" size="small" title="更多操作" v-bind="menuProps" />
            </template>
            <v-list density="compact" min-width="200">
              <v-list-item
                v-if="gistStatus?.subscribe_url"
                prepend-icon="mdi-github"
                title="复制 Gist 订阅链接"
                @click="handleCopyGistUrl"
              />
              <v-list-item
                v-if="gistStatus?.authenticated"
                prepend-icon="mdi-cloud-upload-outline"
                :title="syncingGist ? '正在同步到 Gist…' : '同步到 GitHub Gist'"
                :disabled="syncingGist"
                @click="handleSyncGist"
              />
              <v-list-item prepend-icon="mdi-link-variant" title="复制本地 iCal 订阅链接" @click="handleCopyUrl" />
              <v-list-item prepend-icon="mdi-download" title="下载 ICS 文件" @click="handleDownload" />
            </v-list>
          </v-menu>
        </template>
      </div>
    </div>

    <!-- 无框内联错误提示 -->
    <div v-if="loadError" class="sc-inline-error" role="alert">
      <v-icon icon="mdi-alert-circle-outline" size="17" />
      <span class="sc-inline-error__text">{{ loadError }}</span>
      <v-btn size="x-small" variant="tonal" color="error" @click="loadEvents">重试</v-btn>
    </div>

    <!-- 桌面端月历视图（L1 唯一主容器） -->
    <div v-if="!compact" class="sc-board" :class="{ 'sc-board--embedded': embedded }">
      <v-progress-linear v-if="loading" indeterminate color="primary" height="2" class="sc-board__progress" />

      <div class="sc-board__weekdays">
        <div
          v-for="(label, index) in WEEK_LABELS"
          :key="label"
          class="sc-board__weekday"
          :class="{ 'sc-board__weekday--weekend': index >= 5 }"
        >
          周{{ label }}
        </div>
      </div>

      <div class="sc-board__grid" :style="{ gridTemplateRows: `repeat(${gridRange.weeks}, minmax(7.25rem, 1fr))` }">
        <template v-for="week in weeks" :key="week.key">
          <div
            v-for="day in week.days"
            :key="day.key"
            class="sc-cell"
            :class="{
              'sc-cell--outside': !day.inMonth,
              'sc-cell--today': day.isToday,
              'sc-cell--past': day.isPast,
              'sc-cell--weekend': day.weekend,
              'sc-cell--has-items': day.items.length > 0,
            }"
            :role="day.items.length ? 'button' : undefined"
            :tabindex="day.items.length ? 0 : undefined"
            @click="day.items.length && openDay(day.key, day.items)"
            @keydown.enter="day.items.length && openDay(day.key, day.items)"
          >
            <div class="sc-cell__head">
              <span class="sc-cell__day">{{ day.day }}</span>
              <span v-if="day.items.length > 3" class="sc-cell__count">{{ day.items.length }} 部</span>
            </div>

            <div class="sc-cell__events">
              <div
                v-for="item in day.items.slice(0, 3)"
                :key="item.uid"
                class="sc-cell-event"
                :class="{ 'sc-cell-event--obtained': item.downloaded }"
                :title="cellTitle(item)"
              >
                <v-img
                  :src="getImageUrl(api, item.poster)"
                  class="sc-cell-event__poster"
                  width="20"
                  height="30"
                  cover
                >
                  <template #error>
                    <div class="sc-cell-event__fallback" />
                  </template>
                </v-img>
                <div class="sc-cell-event__text">
                  <div class="sc-cell-event__name">{{ item.name || item.summary }}</div>
                  <div class="sc-cell-event__meta">
                    <span class="sc-dot" :class="`sc-dot--${getDaypartKey(item)}`" />
                    <span class="sc-cell-event__ep">{{ formatEpisode(item) || '上映' }}</span>
                    <span v-if="!item.all_day" class="sc-cell-event__time">{{ formatTimeRange(item).split(' - ')[0] }}</span>
                    <v-icon v-if="item.downloaded" icon="mdi-check-circle" size="12" color="success" />
                  </div>
                </div>
              </div>
              <div v-if="day.items.length > 3" class="sc-cell__more">还有 {{ day.items.length - 3 }} 个</div>
            </div>
          </div>
        </template>
      </div>
    </div>

    <!-- 窄屏 / 移动端列表视图（单层容器 + 发丝线日期分组） -->
    <div v-else class="sc-agenda" :class="{ 'sc-agenda--embedded': embedded }">
      <v-progress-linear v-if="loading" indeterminate color="primary" height="2" class="sc-board__progress" />

      <div v-if="!loading && !agendaDays.length" class="sc-agenda__empty">
        <v-icon icon="mdi-calendar-blank-outline" size="32" />
        <span>本月没有播出的订阅</span>
      </div>

      <template v-else>
        <div v-for="day in agendaDays" :key="day.key" class="sc-agenda__group">
          <div class="sc-agenda__day-head">
            <div class="sc-agenda__day-title" :class="{ 'is-today': day.key === toDateKey(today) }">
              <span>{{ formatDateWeekday(day.key) }}</span>
              <span v-if="day.key === toDateKey(today)" class="sc-agenda__today-tag">今天</span>
            </div>
            <span class="sc-agenda__day-count">{{ day.items.length }} 个播出</span>
          </div>
          <div class="sc-agenda__items">
            <div v-for="item in day.items" :key="item.uid" class="sc-agenda__row">
              <EventRow :item="item" :api="api" @open-media="handleOpenMedia" />
            </div>
          </div>
        </div>
      </template>
    </div>

    <!-- 图例 -->
    <div class="sc-legend">
      <span v-for="legend in LEGENDS" :key="legend.key" class="sc-legend__item">
        <span class="sc-dot" :class="`sc-dot--${legend.key}`" />
        <span>{{ legend.text }}</span>
      </span>
      <span class="sc-legend__item">
        <v-icon icon="mdi-check-circle" size="12" color="success" />
        <span>已获取</span>
      </span>
    </div>

    <DayEventsDialog
      v-model="dialog.show"
      :date="dialog.date"
      :items="dialog.items"
      :api="api"
      @open-media="handleOpenMedia"
    />
  </div>
</template>

<style scoped>
.sc-calendar {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding: 2px 0 18px;
}

.sc-calendar--embedded {
  padding: 0;
}

@media (max-width: 768px) {
  .sc-calendar:not(.sc-calendar--embedded) {
    /* 移动端预留 NEO 底部悬浮导航空间 */
    padding-block-end: calc(5.5rem + env(safe-area-inset-bottom, 0px));
  }
}

/* 全页页头：Quiet Workbench 无框发丝线分隔 */
.sc-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px;
  padding-block-end: 12px;
  border-block-end: 1px solid var(--mp-border-subtle, rgba(var(--v-theme-on-surface), 0.08));
}

.sc-header__lead {
  display: flex;
  align-items: center;
  gap: 10px;
  min-inline-size: 0;
}

.sc-header__icon {
  display: inline-flex;
  flex-shrink: 0;
  align-items: center;
  justify-content: center;
  block-size: 34px;
  inline-size: 34px;
  border-radius: 9px;
  background-color: rgba(var(--v-theme-primary), 0.12);
  color: rgb(var(--v-theme-primary));
}

.sc-header__copy {
  min-inline-size: 0;
}

.sc-header__title {
  color: rgb(var(--v-theme-on-surface));
  font-size: 18px;
  font-weight: 600;
  letter-spacing: -0.01em;
  line-height: 1.3;
}

.sc-header__stats {
  margin-block-start: 2px;
  color: rgba(var(--v-theme-on-surface), 0.58);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  line-height: 1.35;
}

.sc-header__actions {
  display: flex;
  align-items: center;
  gap: 2px;
}

/* 控制栏 */
.sc-controls {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
}

.sc-controls__nav,
.sc-controls__filters {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.sc-month-stepper {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 2px;
  border-radius: 9px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.036));
}

.sc-icon-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  block-size: 28px;
  inline-size: 28px;
  border: none;
  border-radius: 7px;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.72);
  cursor: pointer;
  transition: background-color 140ms ease, color 140ms ease;
}

.sc-icon-btn:hover {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.07));
  color: rgb(var(--v-theme-on-surface));
}

.sc-month-label {
  min-inline-size: 6.25rem;
  padding-inline: 4px;
  color: rgb(var(--v-theme-on-surface));
  font-size: 14.5px;
  font-variant-numeric: tabular-nums;
  font-weight: 600;
  text-align: center;
}

.sc-today-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  block-size: 32px;
  padding-inline: 11px;
  border: 1px solid transparent;
  border-radius: 8px;
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.04));
  color: rgba(var(--v-theme-on-surface), 0.74);
  font-size: 12.5px;
  font-weight: 500;
  cursor: pointer;
  transition: background-color 150ms ease, color 150ms ease, border-color 150ms ease;
}

.sc-today-btn:hover {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.075));
  color: rgb(var(--v-theme-on-surface));
}

.sc-today-btn.is-emphasized {
  border-color: var(--mp-tile-selected-border, rgba(var(--v-theme-primary), 0.36));
  background-color: var(--mp-tile-selected-bg, rgba(var(--v-theme-primary), 0.12));
  color: rgb(var(--v-theme-primary));
  font-weight: 600;
}

.sc-embedded-stats {
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

/* NEO 风格分段切换器 */
.sc-segmented {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 3px;
  border: 1px solid var(--mp-border-subtle, rgba(var(--v-theme-on-surface), 0.08));
  border-radius: 9px;
  background-color: var(--mp-tab-groove-bg, rgba(var(--v-theme-on-surface), 0.045));
}

.sc-segmented__btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  block-size: 26px;
  padding-inline: 10px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.66);
  font-size: 12.5px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color 140ms ease, border-color 140ms ease, color 140ms ease;
}

.sc-segmented__btn:hover:not(.is-active) {
  color: rgba(var(--v-theme-on-surface), 0.92);
}

.sc-segmented__btn.is-active {
  border-color: var(--mp-tab-active-border, rgba(var(--v-theme-on-surface), 0.09));
  background-color: var(--mp-tab-active-bg, rgb(var(--v-theme-surface)));
  box-shadow: var(--mp-tab-active-shadow, 0 1px 2px rgba(0, 0, 0, 0.1));
  color: rgb(var(--v-theme-on-surface));
  font-weight: 600;
}

.sc-segmented__btn.is-active .sc-segmented__icon {
  color: rgb(var(--v-theme-primary));
}

/* 无框开关胶囊（对齐 NEO .mp-toggle-pill） */
.sc-toggle-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  block-size: 32px;
  padding-inline: 10px;
  border: 1px solid transparent;
  border-radius: 8px;
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.04));
  color: rgba(var(--v-theme-on-surface), 0.72);
  font-size: 12.5px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  transition: background-color 150ms ease, border-color 150ms ease, color 150ms ease;
}

.sc-toggle-pill:hover:not(.is-active) {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.075));
  color: rgb(var(--v-theme-on-surface));
}

.sc-toggle-pill.is-active {
  border-color: var(--mp-tile-selected-border, rgba(var(--v-theme-primary), 0.4));
  background-color: var(--mp-tile-selected-bg, rgba(var(--v-theme-primary), 0.12));
  color: rgb(var(--v-theme-primary));
  font-weight: 600;
}

/* 无框错误条 */
.sc-inline-error {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 9px 12px;
  border-radius: 9px;
  background-color: rgba(var(--v-theme-error), 0.1);
  color: rgb(var(--v-theme-error));
  font-size: 12.5px;
}

.sc-inline-error__text {
  flex: 1 1 auto;
  color: rgba(var(--v-theme-on-surface), 0.9);
}

/* L1 月历主表面 */
.sc-board {
  position: relative;
  overflow: hidden;
  border: var(--app-surface-border, 1px solid var(--mp-border-card, rgba(var(--v-theme-on-surface), 0.09)));
  border-radius: var(--app-surface-radius, 12px);
  background-color: rgb(var(--v-theme-surface));
  box-shadow: var(--app-card-rest-shadow, none);
}

/* 嵌入弹窗时去除嵌套卡片阴影与粗边框 */
.sc-board--embedded {
  border: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
  border-radius: 10px;
  background-color: transparent;
  box-shadow: none;
}

.sc-board__progress {
  position: absolute;
  inset-block-start: 0;
  inset-inline: 0;
  z-index: 3;
}

.sc-board__weekdays {
  display: grid;
  grid-template-columns: repeat(7, minmax(0, 1fr));
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.03));
  border-block-end: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
}

.sc-board__weekday {
  padding-block: 8px;
  color: rgba(var(--v-theme-on-surface), 0.62);
  font-size: 12px;
  font-weight: 600;
  text-align: center;
}

.sc-board__weekday--weekend {
  color: rgba(var(--v-theme-primary), 0.88);
}

.sc-board__grid {
  display: grid;
  grid-template-columns: repeat(7, minmax(0, 1fr));
}

.sc-cell {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-inline-size: 0;
  padding: 6px;
  border-block-end: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
  border-inline-end: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
  outline: none;
  transition: background-color 150ms var(--mp-motion-ease-standard, cubic-bezier(0.2, 0.8, 0.2, 1));
}

.sc-cell:nth-child(7n) {
  border-inline-end: 0;
}

.sc-cell:nth-last-child(-n + 7) {
  border-block-end: 0;
}

.sc-cell--weekend {
  background-color: rgba(var(--v-theme-on-surface), 0.012);
}

.sc-cell--has-items {
  cursor: pointer;
}

.sc-cell--has-items:hover {
  background-color: rgba(var(--v-theme-primary), 0.045);
}

.sc-cell--has-items:focus-visible {
  box-shadow: inset 0 0 0 2px rgba(var(--v-theme-primary), 0.55);
}

.sc-cell--outside {
  opacity: 0.4;
}

.sc-cell--today {
  background-color: rgba(var(--v-theme-primary), 0.06);
  box-shadow: inset 0 2px 0 0 rgba(var(--v-theme-primary), 0.7);
}

.sc-cell__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  min-block-size: 24px;
}

.sc-cell__day {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  block-size: 24px;
  min-inline-size: 24px;
  padding-inline: 4px;
  border-radius: 999px;
  color: rgba(var(--v-theme-on-surface), 0.88);
  font-size: 12.5px;
  font-variant-numeric: tabular-nums;
  font-weight: 600;
}

.sc-cell--today .sc-cell__day {
  background-color: rgb(var(--v-theme-primary));
  color: rgb(var(--v-theme-on-primary));
}

.sc-cell--past:not(.sc-cell--today) .sc-cell__day {
  color: rgba(var(--v-theme-on-surface), 0.46);
}

.sc-cell__count {
  padding: 1px 6px;
  border-radius: 999px;
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.05));
  color: rgba(var(--v-theme-on-surface), 0.58);
  font-size: 10.5px;
  font-variant-numeric: tabular-nums;
  font-weight: 500;
}

.sc-cell__events {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-block-size: 0;
}

/* L3 格子内无框条目单元 */
.sc-cell-event {
  display: flex;
  align-items: center;
  gap: 6px;
  min-inline-size: 0;
  padding: 4px 6px;
  border-radius: 7px;
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.04));
  transition: background-color 140ms ease;
}

.sc-cell--has-items:hover .sc-cell-event {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.07));
}

.sc-cell-event--obtained {
  opacity: 0.68;
}

.sc-cell-event__poster {
  flex: 0 0 auto;
  block-size: 30px;
  inline-size: 20px;
  border-radius: 4px;
  overflow: hidden;
}

.sc-cell-event__fallback {
  block-size: 100%;
  background-color: rgba(var(--v-theme-on-surface), 0.1);
}

.sc-cell-event__text {
  flex: 1 1 auto;
  min-inline-size: 0;
}

.sc-cell-event__name {
  overflow: hidden;
  color: rgb(var(--v-theme-on-surface));
  font-size: 12px;
  font-weight: 600;
  line-height: 1.25;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.sc-cell-event__meta {
  display: flex;
  align-items: center;
  gap: 4px;
  overflow: hidden;
  margin-block-start: 1px;
  color: rgba(var(--v-theme-on-surface), 0.72);
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  line-height: 1.2;
  white-space: nowrap;
}

.sc-cell-event__time {
  color: rgba(var(--v-theme-on-surface), 0.52);
}

.sc-dot {
  display: inline-block;
  flex: 0 0 auto;
  block-size: 7px;
  inline-size: 7px;
  border-radius: 999px;
}

.sc-dot--morning {
  background-color: rgb(var(--v-theme-warning));
}

.sc-dot--afternoon {
  background-color: rgb(var(--v-theme-info));
}

.sc-dot--evening {
  background-color: rgb(var(--v-theme-primary));
}

.sc-dot--late {
  background-color: #6366f1;
}

:global(html[data-theme='dark']) .sc-dot--late {
  background-color: #818cf8;
}

.sc-dot--allday {
  background-color: rgb(var(--v-theme-secondary));
}

.sc-cell__more {
  padding-inline: 4px;
  color: rgb(var(--v-theme-primary));
  font-size: 11px;
  font-variant-numeric: tabular-nums;
  font-weight: 500;
}

/* 窄屏单层列表容器 */
.sc-agenda {
  position: relative;
  overflow: hidden;
  border: var(--app-surface-border, 1px solid var(--mp-border-card, rgba(var(--v-theme-on-surface), 0.09)));
  border-radius: var(--app-surface-radius, 12px);
  background-color: rgb(var(--v-theme-surface));
  box-shadow: var(--app-card-rest-shadow, none);
}

.sc-agenda--embedded {
  border: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
  border-radius: 10px;
  background-color: transparent;
  box-shadow: none;
}

.sc-agenda__empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  padding-block: 44px;
  color: rgba(var(--v-theme-on-surface), 0.54);
  font-size: 13px;
}

.sc-agenda__group + .sc-agenda__group {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
}

.sc-agenda__day-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 9px 14px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.03));
  border-block-end: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.06));
}

.sc-agenda__day-title {
  display: flex;
  align-items: center;
  gap: 6px;
  color: rgb(var(--v-theme-on-surface));
  font-size: 13.5px;
  font-variant-numeric: tabular-nums;
  font-weight: 600;
}

.sc-agenda__day-title.is-today {
  color: rgb(var(--v-theme-primary));
}

.sc-agenda__today-tag {
  display: inline-flex;
  align-items: center;
  padding: 1px 6px;
  border-radius: 5px;
  background-color: rgba(var(--v-theme-primary), 0.14);
  color: rgb(var(--v-theme-primary));
  font-size: 11px;
  font-weight: 600;
}

.sc-agenda__day-count {
  color: rgba(var(--v-theme-on-surface), 0.54);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.sc-agenda__items {
  padding: 4px 6px 6px;
}

.sc-agenda__row + .sc-agenda__row {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.06));
  margin-block-start: 2px;
  padding-block-start: 2px;
}

/* 图例 */
.sc-legend {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 14px;
  padding-inline: 2px;
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 12px;
}

.sc-legend__item {
  display: inline-flex;
  align-items: center;
  gap: 5px;
}
</style>
