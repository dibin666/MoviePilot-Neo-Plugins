<script setup lang="ts">
import { computed, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from 'vue'
import type { StatusPayload } from '../types'
import {
  downloaderTypeLabel,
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
        <v-icon icon="mdi-seed-outline" size="18" class="iy-dash__title-icon" />
        <span>{{ title }}</span>
        <span
          v-if="!loading && status"
          class="iy-dash__state-pill"
          :class="
            status.running
              ? 'iy-dash__state-pill--running'
              : status.enabled && status.configured
                ? 'iy-dash__state-pill--ready'
                : 'iy-dash__state-pill--muted'
          "
        >
          <span v-if="status.running" class="iy-dash__pulse-dot" />
          {{ status.running ? '辅种中' : status.enabled && status.configured ? '就绪' : status.enabled ? '待配置' : '已停用' }}
        </span>
      </v-card-title>
      <template #append>
        <div class="iy-dash__actions dashboard-grid-no-drag">
          <v-btn
            v-if="status && status.configured && !status.running"
            icon="mdi-play"
            size="small"
            variant="text"
            title="立即执行一次辅种"
            :loading="triggering"
            @click="handleRun"
          />
          <v-btn
            prepend-icon="mdi-view-list-outline"
            size="small"
            variant="text"
            @click="openWorkbench"
          >
            工作台
          </v-btn>
        </div>
      </template>
    </v-card-item>

    <v-card-text class="iy-dash__body">
      <div v-if="loading" class="iy-dash__state" data-layout-size-source>
        <v-progress-circular indeterminate color="primary" size="24" width="2" />
      </div>

      <div v-else-if="loadError || !status" class="iy-dash__state" data-layout-size-source>
        <v-icon icon="mdi-alert-circle-outline" size="26" />
        <span>辅种状态加载失败</span>
      </div>

      <!-- 声明真实尺寸源，NEO 仪表盘据此自动调整卡片高度 -->
      <div v-else class="iy-dash__content dashboard-grid-no-drag" data-layout-size-source>
        <!-- 运行中实时进度条 -->
        <div v-if="status.running" class="iy-dash__live">
          <div class="iy-dash__live-row">
            <span class="iy-dash__live-label">{{ status.live.phase_label || '辅种执行中' }}</span>
            <span v-if="status.live.total_batches > 0" class="iy-dash__live-meta">
              批次 {{ status.live.processed_batches }}/{{ status.live.total_batches }}
            </span>
          </div>
          <v-progress-linear
            :indeterminate="!status.live.total_batches"
            :model-value="status.live.total_batches ? (status.live.processed_batches / status.live.total_batches) * 100 : 0"
            color="primary"
            height="4"
            rounded
          />
        </div>

        <!-- 四项紧凑 KPI -->
        <div class="iy-dash__kpis">
          <div class="iy-dash__kpi">
            <span class="iy-dash__kpi-val iy-dash__kpi-val--ok">{{ latestCounts.success }}</span>
            <span class="iy-dash__kpi-label">{{ status.running ? '本轮成功' : '最近成功' }}</span>
          </div>
          <div class="iy-dash__kpi">
            <span class="iy-dash__kpi-val" :class="{ 'iy-dash__kpi-val--err': latestCounts.fail > 0 }">
              {{ latestCounts.fail }}
            </span>
            <span class="iy-dash__kpi-label">最近失败</span>
          </div>
          <div class="iy-dash__kpi">
            <span class="iy-dash__kpi-val" :class="{ 'iy-dash__kpi-val--info': status.recheck_pending > 0 }">
              {{ status.recheck_pending }}
            </span>
            <span class="iy-dash__kpi-label">待校验</span>
          </div>
          <div class="iy-dash__kpi">
            <span class="iy-dash__kpi-val">{{ onlineDownloaders }}/{{ status.downloaders.length }}</span>
            <span class="iy-dash__kpi-label">在线下载器</span>
          </div>
        </div>

        <!-- 下载器状态条 -->
        <div v-if="status.downloaders.length" class="iy-dash__dl-strip">
          <span
            v-for="dl in status.downloaders"
            :key="dl.name"
            class="iy-dash__dl-chip"
            :class="{ 'is-offline': !dl.active }"
          >
            <span class="iy-dash__dl-dot" :class="dl.active ? 'is-ok' : 'is-err'" />
            <span class="iy-dash__dl-type">{{ downloaderTypeLabel(dl.type) }}</span>
            <span class="iy-dash__dl-name">{{ dl.name }}</span>
            <span v-if="dl.is_split_target" class="iy-dash__dl-tag">辅种目标</span>
            <span v-if="dl.recheck_pending > 0" class="iy-dash__dl-pending">校验 {{ dl.recheck_pending }}</span>
          </span>
        </div>

        <!-- 最近辅种动态 -->
        <div v-if="recentItems.length" class="iy-dash__feed">
          <div v-for="rec in recentItems" :key="rec.id" class="iy-dash__row" @click="openWorkbench">
            <v-icon
              :icon="statusMeta(rec.status).icon"
              size="15"
              class="iy-dash__row-icon"
              :class="`is-${statusMeta(rec.status).tone}`"
            />
            <div class="iy-dash__row-main">
              <div class="iy-dash__row-title" :title="rec.torrent_name || rec.target_hash">
                {{ rec.torrent_name || rec.target_hash }}
              </div>
              <div class="iy-dash__row-sub">
                <span>{{ rec.site_name }}</span>
                <span class="iy-dash__sep">·</span>
                <span>{{ rec.target_downloader }}</span>
                <template v-if="rec.status === 'success'">
                  <span class="iy-dash__sep">·</span>
                  <span>{{ recheckStateMeta(rec.recheck_state).label }}</span>
                </template>
                <template v-else-if="rec.error_brief">
                  <span class="iy-dash__sep">·</span>
                  <span class="iy-dash__row-err">{{ rec.error_brief }}</span>
                </template>
              </div>
            </div>
            <span class="iy-dash__row-time">{{ formatShortTime(rec.timestamp) }}</span>
          </div>
        </div>

        <div v-else class="iy-dash__empty">
          <v-icon icon="mdi-seed-outline" size="20" />
          <span>{{ status.configured ? '暂无最近辅种记录' : '请先配置 IYUU Token 与下载器' }}</span>
        </div>

        <!-- 底部调度提示 -->
        <div class="iy-dash__foot">
          <span v-if="status.latest_run">
            上次：{{ formatShortTime(status.latest_run.finished_at) }}
          </span>
          <span v-else>尚未执行过辅种</span>
          <span v-if="status.next_run_time">下次：{{ formatShortTime(status.next_run_time) }}</span>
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
  padding-block-end: 6px;
}

.iy-dash__title-row {
  display: flex;
  align-items: center;
  gap: 7px;
  font-size: 15px;
}

.iy-dash__title-icon {
  color: rgb(var(--v-theme-primary));
}

.iy-dash__actions {
  display: inline-flex;
  align-items: center;
  gap: 2px;
}

.iy-dash__state-pill {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  block-size: 20px;
  padding-inline: 7px;
  border-radius: 6px;
  font-size: 11px;
  font-weight: 600;
  line-height: 1;
}

.iy-dash__state-pill--running {
  background-color: rgba(var(--v-theme-primary), 0.14);
  color: rgb(var(--v-theme-primary));
}

.iy-dash__state-pill--ready {
  background-color: rgba(var(--v-theme-success), 0.14);
  color: rgb(var(--v-theme-success));
}

.iy-dash__state-pill--muted {
  background-color: rgba(var(--v-theme-on-surface), 0.08);
  color: rgba(var(--v-theme-on-surface), 0.58);
}

.iy-dash__pulse-dot {
  display: inline-block;
  block-size: 6px;
  inline-size: 6px;
  border-radius: 999px;
  background-color: currentColor;
  animation: iy-dash-pulse 1.4s ease-in-out infinite;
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

.iy-dash__body {
  display: flex;
  flex: 1 1 auto;
  flex-direction: column;
  min-block-size: 0;
  padding-block-start: 6px;
}

.iy-dash__state {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  min-block-size: 180px;
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 13px;
}

.iy-dash__content {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.iy-dash__live {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border-radius: 8px;
  background-color: rgba(var(--v-theme-primary), 0.08);
}

.iy-dash__live-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  font-size: 12px;
}

.iy-dash__live-label {
  color: rgb(var(--v-theme-primary));
  font-weight: 600;
}

.iy-dash__live-meta {
  color: rgba(var(--v-theme-on-surface), 0.65);
  font-variant-numeric: tabular-nums;
}

.iy-dash__kpis {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 6px;
}

.iy-dash__kpi {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  padding: 8px 10px;
  border-radius: 8px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
}

.iy-dash__kpi-val {
  color: rgb(var(--v-theme-on-surface));
  font-size: 17px;
  font-variant-numeric: tabular-nums;
  font-weight: 700;
  line-height: 1.2;
}

.iy-dash__kpi-val--ok {
  color: rgb(var(--v-theme-success));
}

.iy-dash__kpi-val--err {
  color: rgb(var(--v-theme-error));
}

.iy-dash__kpi-val--info {
  color: rgb(var(--v-theme-info));
}

.iy-dash__kpi-label {
  margin-block-start: 2px;
  color: rgba(var(--v-theme-on-surface), 0.54);
  font-size: 11px;
  line-height: 1.3;
}

.iy-dash__dl-strip {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.iy-dash__dl-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 3px 8px;
  border-radius: 6px;
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.04));
  color: rgba(var(--v-theme-on-surface), 0.85);
  font-size: 11.5px;
  line-height: 1.35;
}

.iy-dash__dl-chip.is-offline {
  opacity: 0.72;
}

.iy-dash__dl-dot {
  block-size: 6px;
  inline-size: 6px;
  border-radius: 999px;
}

.iy-dash__dl-dot.is-ok {
  background-color: rgb(var(--v-theme-success));
}

.iy-dash__dl-dot.is-err {
  background-color: rgb(var(--v-theme-error));
}

.iy-dash__dl-type {
  color: rgba(var(--v-theme-on-surface), 0.5);
  font-size: 10.5px;
  font-weight: 600;
}

.iy-dash__dl-name {
  font-weight: 500;
}

.iy-dash__dl-tag {
  padding: 0 5px;
  border-radius: 4px;
  background-color: rgba(var(--v-theme-primary), 0.14);
  color: rgb(var(--v-theme-primary));
  font-size: 10px;
  font-weight: 600;
}

.iy-dash__dl-pending {
  color: rgb(var(--v-theme-info));
  font-size: 10.5px;
  font-variant-numeric: tabular-nums;
}

.iy-dash__feed {
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border-radius: 9px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.032));
}

.iy-dash__row {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 7px 10px;
  cursor: pointer;
  transition: background-color 140ms ease;
}

.iy-dash__row + .iy-dash__row {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.065));
}

.iy-dash__row:hover {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.05));
}

.iy-dash__row-icon {
  flex-shrink: 0;
}

.iy-dash__row-icon.is-success {
  color: rgb(var(--v-theme-success));
}

.iy-dash__row-icon.is-warning {
  color: rgb(var(--v-theme-warning));
}

.iy-dash__row-icon.is-error {
  color: rgb(var(--v-theme-error));
}

.iy-dash__row-icon.is-info {
  color: rgb(var(--v-theme-info));
}

.iy-dash__row-main {
  flex: 1 1 auto;
  min-inline-size: 0;
}

.iy-dash__row-title {
  overflow: hidden;
  color: rgba(var(--v-theme-on-surface), 0.92);
  font-size: 12.5px;
  font-weight: 500;
  line-height: 1.35;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.iy-dash__row-sub {
  display: flex;
  align-items: center;
  gap: 4px;
  overflow: hidden;
  color: rgba(var(--v-theme-on-surface), 0.55);
  font-size: 11px;
  line-height: 1.35;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.iy-dash__sep {
  opacity: 0.45;
}

.iy-dash__row-err {
  color: rgb(var(--v-theme-error));
}

.iy-dash__row-time {
  flex-shrink: 0;
  color: rgba(var(--v-theme-on-surface), 0.45);
  font-size: 11px;
  font-variant-numeric: tabular-nums;
}

.iy-dash__empty {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  padding: 20px 12px;
  border-radius: 9px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.03));
  color: rgba(var(--v-theme-on-surface), 0.5);
  font-size: 12.5px;
}

.iy-dash__foot {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  color: rgba(var(--v-theme-on-surface), 0.48);
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
}

@media (max-width: 480px) {
  .iy-dash__kpis {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
</style>
