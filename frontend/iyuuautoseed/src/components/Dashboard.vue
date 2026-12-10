<script setup lang="ts">
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from 'vue'
import type { StatusPayload } from '../types'
import {
  fetchStatus,
  formatShortTime,
  getErrorMessage,
  PLUGIN_ID,
  recheckStateMeta,
  statusMeta,
  triggerRun,
  useHostToast,
} from '../utils/iyuu'

const props = defineProps({
  config: {
    type: Object,
    default: () => ({}),
  },
  allowRefresh: {
    type: Boolean,
    default: true,
  },
  api: {
    type: Object,
    required: true,
  },
})

const toast = useHostToast()

const status = ref<StatusPayload | null>(null)
const loading = ref(true)
const loadError = ref(false)
const triggering = ref(false)

let pollTimer: ReturnType<typeof setInterval> | null = null
let active = true

const title = computed(() => props.config?.attrs?.title || 'IYUU自动辅种')

const latestCounts = computed(() => {
  if (status.value?.running) return status.value.live.counts
  return (
    status.value?.latest_run?.counts || {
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

const recentItems = computed(() => (status.value?.recent_records || []).slice(0, 5))

const onlineDownloaders = computed(() => (status.value?.downloaders || []).filter(d => d.active).length)

async function loadStatus(silent = false) {
  if (!silent) loading.value = true
  try {
    const data = await fetchStatus(props.api)
    status.value = data
    loadError.value = !data
    syncPolling()
  } catch (error) {
    console.error(error)
    if (!silent) loadError.value = true
  } finally {
    if (!silent) loading.value = false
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
  if (!active || !props.allowRefresh) return
  const interval = status.value?.running ? 4000 : 30000
  pollTimer = setInterval(() => {
    void loadStatus(true)
  }, interval)
}

async function handleRun() {
  if (triggering.value) return
  triggering.value = true
  try {
    const res = await triggerRun(props.api, false)
    if (res.success) {
      toast.success(res.message || '已启动辅种任务')
      setTimeout(() => void loadStatus(true), 600)
    } else {
      toast.warning(res.message || '无法启动辅种')
    }
  } catch (err) {
    toast.error(getErrorMessage(err, '触发辅种失败'))
  } finally {
    triggering.value = false
  }
}

function openWorkbench() {
  window.location.hash = `/plugin-app/${PLUGIN_ID}/main`
}

watch(
  () => props.config,
  () => {
    if (props.allowRefresh && !loading.value) void loadStatus(true)
  },
)

onMounted(() => {
  active = true
  void loadStatus(false)
})

onActivated(() => {
  active = true
  void loadStatus(true)
})

onDeactivated(() => {
  active = false
  stopPolling()
})

onBeforeUnmount(() => {
  active = false
  stopPolling()
})
</script>

<template>
  <v-card class="iy-dash dashboard-grid-fill">
    <v-card-item class="iy-dash__header">
      <v-card-title class="iy-dash__title-row">
        <span>{{ title }}</span>
        <span
          v-if="!loading && status"
          class="iy-dash__dot"
          :class="
            status.running
              ? 'is-primary'
              : status.enabled && status.configured
                ? 'is-success'
                : 'is-muted'
          "
          :title="status.running ? '运行中' : status.enabled && status.configured ? '已就绪' : '未启用或待配置'"
        />
      </v-card-title>
      <template #append>
        <div class="iy-dash__actions dashboard-grid-no-drag">
          <v-btn
            v-if="status && status.configured && !status.running"
            icon="mdi-play"
            size="small"
            variant="text"
            title="立即执行辅种"
            :loading="triggering"
            @click="handleRun"
          />
          <v-btn size="small" variant="text" @click="openWorkbench">查看全部</v-btn>
        </div>
      </template>
    </v-card-item>

    <v-card-text class="iy-dash__body">
      <div v-if="loading" class="iy-dash__state" data-layout-size-source>
        <v-progress-circular indeterminate color="primary" size="22" width="2" />
      </div>

      <div v-else-if="loadError || !status" class="iy-dash__state" data-layout-size-source>
        <v-icon icon="mdi-alert-circle-outline" size="24" />
        <span>辅种状态加载失败</span>
      </div>

      <div v-else class="iy-dash__content dashboard-grid-no-drag" data-layout-size-source>
        <!-- 运行中轻量进度 -->
        <div v-if="status.running" class="iy-dash__live">
          <div class="iy-dash__live-text">
            <span>{{ status.live.phase_label || '正在执行辅种…' }}</span>
            <span v-if="status.live.total_batches > 0">
              {{ status.live.processed_batches }}/{{ status.live.total_batches }}
            </span>
          </div>
          <v-progress-linear
            :indeterminate="!status.live.total_batches"
            :model-value="status.live.total_batches ? (status.live.processed_batches / status.live.total_batches) * 100 : 0"
            color="primary"
            height="3"
            rounded
          />
        </div>

        <!-- 单行极简统计条 -->
        <div class="iy-dash__summary">
          <span>
            成功 <strong class="is-success">{{ latestCounts.success }}</strong>
          </span>
          <span class="iy-dash__sep">·</span>
          <span>
            失败 <strong :class="{ 'is-error': latestCounts.fail > 0 }">{{ latestCounts.fail }}</strong>
          </span>
          <span class="iy-dash__sep">·</span>
          <span>
            待校验 <strong :class="{ 'is-info': status.recheck_pending > 0 }">{{ status.recheck_pending }}</strong>
          </span>
          <span class="iy-dash__sep">·</span>
          <span>下载器 {{ onlineDownloaders }}/{{ status.downloaders.length }}</span>
        </div>

        <!-- 对齐 NEO DashboardRecentImports 的极简记录列表 -->
        <div v-if="recentItems.length" class="iy-dash__list">
          <div v-for="rec in recentItems" :key="rec.id" class="iy-dash__item" @click="openWorkbench">
            <div class="iy-dash__copy">
              <div class="iy-dash__name" :title="rec.torrent_name || rec.target_hash">
                {{ rec.torrent_name || rec.target_hash }}
              </div>
              <div class="iy-dash__meta">
                <span>{{ rec.site_name || rec.site_domain }}</span>
                <span class="iy-dash__sep">·</span>
                <span>{{ rec.target_downloader }}</span>
                <span class="iy-dash__sep">·</span>
                <span v-if="rec.status === 'success'">{{ recheckStateMeta(rec.recheck_state).label }}</span>
                <span v-else class="is-error">{{ rec.error_brief || statusMeta(rec.status).label }}</span>
              </div>
            </div>
            <div class="iy-dash__right">
              <span class="iy-dash__time">{{ formatShortTime(rec.timestamp) }}</span>
              <v-icon
                :icon="rec.status === 'success' ? 'mdi-check-circle' : 'mdi-alert-circle'"
                :color="rec.status === 'success' ? 'success' : rec.status === 'fail_retry' ? 'warning' : 'error'"
                size="16"
              />
            </div>
          </div>
        </div>

        <div v-else class="iy-dash__empty">
          <v-icon icon="mdi-seed-outline" size="22" />
          <span>{{ status.configured ? '暂无最近辅种记录' : '请先在插件配置中填写 Token 与下载器' }}</span>
        </div>
      </div>
    </v-card-text>
  </v-card>
</template>

<style scoped>
.iy-dash {
  display: flex;
  flex-direction: column;
  block-size: 100%;
  min-block-size: 0;
}

.iy-dash__header {
  padding: 14px 16px 8px !important;
}

.iy-dash__title-row {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 13.5px;
  font-weight: 600;
  line-height: 1.35;
}

.iy-dash__dot {
  inline-size: 7px;
  block-size: 7px;
  border-radius: 999px;
}

.iy-dash__dot.is-success {
  background-color: rgb(var(--v-theme-success));
}

.iy-dash__dot.is-primary {
  background-color: rgb(var(--v-theme-primary));
  animation: iy-dash-pulse 1.4s ease-in-out infinite;
}

.iy-dash__dot.is-muted {
  background-color: rgba(var(--v-theme-on-surface), 0.3);
}

@keyframes iy-dash-pulse {
  0%,
  100% {
    opacity: 0.35;
  }
  50% {
    opacity: 1;
  }
}

.iy-dash__actions {
  display: inline-flex;
  align-items: center;
  gap: 2px;
}

.iy-dash__body {
  display: flex;
  flex: 1 1 auto;
  flex-direction: column;
  min-block-size: 0;
  padding: 2px 16px 14px !important;
}

.iy-dash__state {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  min-block-size: 160px;
  color: rgba(var(--v-theme-on-surface), 0.54);
  font-size: 12.5px;
}

.iy-dash__content {
  display: flex;
  flex-direction: column;
}

.iy-dash__live {
  display: flex;
  flex-direction: column;
  gap: 5px;
  margin-block-end: 8px;
}

.iy-dash__live-text {
  display: flex;
  justify-content: space-between;
  color: rgb(var(--v-theme-primary));
  font-size: 11.5px;
  font-weight: 500;
  font-variant-numeric: tabular-nums;
}

.iy-dash__summary {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  padding-block: 4px 10px;
  border-block-end: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
  color: rgba(var(--v-theme-on-surface), 0.62);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.iy-dash__summary strong {
  color: rgb(var(--v-theme-on-surface));
  font-weight: 600;
}

.iy-dash__sep {
  opacity: 0.4;
}

.iy-dash__list {
  display: flex;
  flex-direction: column;
}

.iy-dash__item {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 12px;
  padding-block: 9px;
  cursor: pointer;
  transition: opacity 140ms ease;
}

.iy-dash__item + .iy-dash__item {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
}

.iy-dash__item:hover .iy-dash__name {
  color: rgb(var(--v-theme-primary));
}

.iy-dash__copy {
  min-inline-size: 0;
}

.iy-dash__name {
  overflow: hidden;
  color: rgba(var(--v-theme-on-surface), 0.92);
  font-size: 13px;
  font-weight: 500;
  line-height: 1.35;
  text-overflow: ellipsis;
  white-space: nowrap;
  transition: color 140ms ease;
}

.iy-dash__meta {
  display: flex;
  align-items: center;
  gap: 5px;
  overflow: hidden;
  margin-block-start: 3px;
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 11.5px;
  line-height: 1.3;
  white-space: nowrap;
  text-overflow: ellipsis;
}

.iy-dash__right {
  display: flex;
  align-items: center;
  gap: 6px;
  white-space: nowrap;
}

.iy-dash__time {
  color: rgba(var(--v-theme-on-surface), 0.48);
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
}

.iy-dash__empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 6px;
  padding-block: 28px;
  color: rgba(var(--v-theme-on-surface), 0.5);
  font-size: 12.5px;
}

.is-success {
  color: rgb(var(--v-theme-success)) !important;
}

.is-error {
  color: rgb(var(--v-theme-error)) !important;
}

.is-info {
  color: rgb(var(--v-theme-info)) !important;
}
</style>
