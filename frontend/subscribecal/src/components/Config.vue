<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { PLUGIN_ID } from '../utils/calendar'
import { buildSubscribeUrl, copyText, downloadIcs, loadSystemEnv, useHostToast } from '../utils/actions'

const props = defineProps({
  api: {
    type: Object,
    required: true,
  },
  initialConfig: {
    type: Object,
    default: () => ({}),
  },
})

const emit = defineEmits(['close', 'save', 'switch', 'layout'])

const toast = useHostToast()

// 插件默认配置
const defaultConfig = {
  enabled: false,
  onlyonce: false,
  calc_time: false,
  sidebar_nav: true,
  calname: '追剧日历',
  interval_minutes: 15,
  cron: '',
  dashboard_size: 6,
}

type PluginConfig = typeof defaultConfig

const config = reactive<PluginConfig>({ ...defaultConfig })

const DASHBOARD_SIZES = [
  { title: '1/3 宽', value: 4 },
  { title: '1/2 宽', value: 6 },
  { title: '2/3 宽', value: 8 },
  { title: '3/4 宽', value: 9 },
  { title: '全宽', value: 12 },
]

const SWITCHES: { key: 'enabled' | 'onlyonce' | 'calc_time' | 'sidebar_nav'; title: string; subtitle: string }[] = [
  { key: 'enabled', title: '启用插件', subtitle: '生成追剧日程并开放 iCal 订阅' },
  { key: 'onlyonce', title: '立即刷新一次', subtitle: '保存后全量同步订阅播出信息' },
  { key: 'calc_time', title: '推算播出时间', subtitle: '按下载记录推算具体播出时刻' },
  { key: 'sidebar_nav', title: '侧栏月历入口', subtitle: '在侧栏「订阅」分组显示入口' },
]

const form = ref<{ validate: () => Promise<{ valid: boolean }> } | null>(null)
const saving = ref(false)
const downloading = ref(false)

// 订阅链接
const systemEnv = reactive({
  loaded: false,
  available: false,
  domain: '',
  token: '',
})
const showToken = ref(false)

const subscribeUrl = computed(() =>
  systemEnv.available ? buildSubscribeUrl(systemEnv.domain || window.location.origin, systemEnv.token) : '',
)

const displayUrl = computed(() => {
  if (!subscribeUrl.value) return ''
  if (showToken.value || !systemEnv.token) return subscribeUrl.value
  return subscribeUrl.value.replace(encodeURIComponent(systemEnv.token), '••••••')
})

const rules = {
  interval: (value: unknown) => {
    const number = Number(value)
    return (Number.isInteger(number) && number >= 0 && number <= 1440) || '请输入 0-1440 的整数'
  },
  cron: (value: unknown) => {
    const text = String(value ?? '').trim()
    return !text || text.split(/\s+/).length === 5 || '请输入 5 段 cron 表达式，如 0 */6 * * *'
  },
}

function applyInitialConfig(raw?: Record<string, any>) {
  Object.assign(config, defaultConfig)
  if (!raw) return
  Object.keys(defaultConfig).forEach(key => {
    const value = raw[key]
    if (value !== undefined && value !== null) (config as any)[key] = value
  })
  config.calc_time = Boolean(config.calc_time)
}

function normalizeConfig(): PluginConfig {
  return {
    ...config,
    calname: String(config.calname || '').trim() || defaultConfig.calname,
    cron: String(config.cron || '').trim(),
    interval_minutes: Number(config.interval_minutes) || 0,
    dashboard_size: Number(config.dashboard_size) || defaultConfig.dashboard_size,
  }
}

async function saveConfig() {
  const result = await form.value?.validate()
  if (result && !result.valid) {
    toast.warning('请检查配置项')
    return
  }
  saving.value = true
  try {
    emit('save', normalizeConfig())
  } finally {
    saving.value = false
  }
}

function resetForm() {
  Object.assign(config, defaultConfig)
}

async function handleDownload() {
  downloading.value = true
  try {
    await downloadIcs(props.api, config.calname)
    toast.success('ICS 文件已下载')
  } catch (error) {
    console.error(error)
    toast.error('ICS 文件下载失败，请确认插件已启用')
  } finally {
    downloading.value = false
  }
}

async function handleCopy() {
  if (!subscribeUrl.value) {
    toast.warning('无法获取订阅链接，请确认当前账号为管理员')
    return
  }
  const ok = await copyText(subscribeUrl.value)
  if (ok) toast.success('已复制到剪贴板')
  else toast.error('复制失败，请检查浏览器权限')
}

function openCalendar() {
  emit('close')
  window.location.hash = `/plugin-app/${PLUGIN_ID}/main`
}

watch(
  () => props.initialConfig,
  next => applyInitialConfig(next),
  { deep: true },
)

onMounted(async () => {
  emit('layout', { maxWidth: '48rem' })
  applyInitialConfig(props.initialConfig)

  const env = await loadSystemEnv(props.api)
  systemEnv.loaded = true
  if (env) {
    systemEnv.available = true
    systemEnv.domain = env.domain
    systemEnv.token = env.token
  }
})
</script>

<template>
  <div class="sc-config">
    <!-- 顶部标题栏（右侧预留宿主 VDialogCloseBtn 位置，避免双关闭按钮） -->
    <div class="sc-config__header">
      <div class="sc-config__lead">
        <span class="sc-config__badge">
          <v-icon icon="mdi-calendar" size="17" />
        </span>
        <div class="sc-config__heading">
          <div class="sc-config__title">订阅日历</div>
          <div class="sc-config__subtitle">追剧日程、iCal 订阅与月历视图</div>
        </div>
      </div>
    </div>

    <!-- 主体：无框分层（L2 凹槽列表 + 1px 发丝线分区） -->
    <div class="sc-config__body">
      <v-form ref="form" @submit.prevent="saveConfig">
        <div class="sc-config__section">
          <div class="sc-config__section-label">功能开关</div>
          <div class="sc-list-group">
            <div v-for="item in SWITCHES" :key="item.key" class="sc-list-row">
              <div class="sc-list-row__meta">
                <div class="sc-list-row__title">{{ item.title }}</div>
                <div class="sc-list-row__desc">{{ item.subtitle }}</div>
              </div>
              <div class="sc-list-row__control">
                <v-switch
                  v-model="config[item.key]"
                  color="primary"
                  density="compact"
                  hide-details
                  :aria-label="item.title"
                />
              </div>
            </div>
          </div>
        </div>

        <div class="sc-config__section sc-config__section--divided">
          <div class="sc-config__section-label">日历与调度</div>
          <div class="sc-config__grid">
            <v-text-field
              v-model="config.calname"
              label="日历名称"
              placeholder="追剧日历"
              variant="outlined"
              density="compact"
              hide-details="auto"
              prepend-inner-icon="mdi-format-title"
            />
            <v-text-field
              v-model="config.cron"
              label="刷新周期（留空每 12 小时）"
              placeholder="0 */6 * * *"
              variant="outlined"
              density="compact"
              hide-details="auto"
              prepend-inner-icon="mdi-timer-outline"
              :rules="[rules.cron]"
            />
            <v-text-field
              v-model.number="config.interval_minutes"
              label="时间取整间隔（分钟）"
              placeholder="15"
              type="number"
              variant="outlined"
              density="compact"
              hide-details="auto"
              prepend-inner-icon="mdi-clock-outline"
              :disabled="!config.calc_time"
              :rules="[rules.interval]"
            />
            <v-select
              v-model="config.dashboard_size"
              :items="DASHBOARD_SIZES"
              label="仪表盘默认宽度"
              variant="outlined"
              density="compact"
              hide-details="auto"
              prepend-inner-icon="mdi-view-dashboard-outline"
            />
          </div>
        </div>

        <div class="sc-config__section sc-config__section--divided">
          <div class="sc-config__section-label">iCal 订阅地址</div>
          <div class="sc-config__stack">
            <v-text-field
              v-model="systemEnv.domain"
              label="外部访问域名"
              placeholder="https://mp.example.com"
              variant="outlined"
              density="compact"
              hide-details="auto"
              prepend-inner-icon="mdi-web"
              :disabled="!systemEnv.available"
            />
            <v-text-field
              :model-value="systemEnv.loaded && !systemEnv.available ? '仅管理员可查看订阅链接' : displayUrl"
              label="iCal 订阅链接"
              hint="包含 API 令牌，请妥善保管"
              persistent-hint
              variant="outlined"
              density="compact"
              prepend-inner-icon="mdi-link-variant"
              readonly
            >
              <template #append-inner>
                <v-btn
                  v-if="systemEnv.token"
                  :icon="showToken ? 'mdi-eye-off-outline' : 'mdi-eye-outline'"
                  variant="text"
                  size="x-small"
                  :title="showToken ? '隐藏令牌' : '显示令牌'"
                  @click="showToken = !showToken"
                />
                <v-btn
                  icon="mdi-content-copy"
                  variant="text"
                  size="x-small"
                  title="复制链接"
                  @click="handleCopy"
                />
              </template>
            </v-text-field>
          </div>

          <div class="sc-inline-note">
            <v-icon icon="mdi-information-outline" size="16" class="sc-inline-note__icon" />
            <span>支持导入 iOS / macOS、Outlook、Google 日历；未开启时间推算时为全天事件，洗版订阅不生成日程。</span>
          </div>
        </div>
      </v-form>
    </div>

    <!-- 底部操作栏 -->
    <div class="sc-config__footer">
      <div class="sc-config__footer-left">
        <v-btn
          variant="tonal"
          size="small"
          prepend-icon="mdi-download"
          :loading="downloading"
          @click="handleDownload"
        >
          下载 ICS
        </v-btn>
        <v-btn variant="tonal" size="small" prepend-icon="mdi-calendar" @click="openCalendar">
          打开月历
        </v-btn>
      </div>
      <div class="sc-config__footer-right">
        <v-btn variant="text" size="small" prepend-icon="mdi-restore" @click="resetForm">恢复默认</v-btn>
        <v-btn
          color="primary"
          variant="flat"
          size="small"
          prepend-icon="mdi-check"
          class="px-4"
          :loading="saving"
          @click="saveConfig"
        >
          保存
        </v-btn>
      </div>
    </div>
  </div>
</template>

<style scoped>
.sc-config {
  display: flex;
  flex-direction: column;
  color: rgb(var(--v-theme-on-surface));
}

.sc-config__header {
  display: flex;
  align-items: center;
  padding: 16px 52px 13px 24px;
  border-block-end: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
}

.sc-config__lead {
  display: flex;
  align-items: center;
  gap: 10px;
  min-inline-size: 0;
}

.sc-config__badge {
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

.sc-config__heading {
  min-inline-size: 0;
}

.sc-config__title {
  color: rgb(var(--v-theme-on-surface));
  font-size: 16px;
  font-weight: 600;
  line-height: 1.3;
}

.sc-config__subtitle {
  margin-block-start: 1px;
  color: rgba(var(--v-theme-on-surface), 0.58);
  font-size: 12px;
  line-height: 1.35;
}

.sc-config__body {
  padding: 18px 24px 20px;
}

.sc-config__section + .sc-config__section {
  margin-block-start: 18px;
}

.sc-config__section--divided {
  padding-block-start: 16px;
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.075));
}

.sc-config__section-label {
  margin-block-end: 10px;
  color: rgba(var(--v-theme-on-surface), 0.66);
  font-size: 12.5px;
  font-weight: 600;
  line-height: 1.3;
}

.sc-config__grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.sc-config__stack {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

/* L2 无框凹槽分组列表（对齐 NEO .mp-list-group / .mp-list-row） */
.sc-list-group {
  overflow: hidden;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
}

.sc-list-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  min-block-size: 46px;
  padding: 9px 14px;
}

.sc-list-row + .sc-list-row {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
}

.sc-list-row__meta {
  flex: 1 1 auto;
  min-inline-size: 0;
}

.sc-list-row__title {
  color: rgba(var(--v-theme-on-surface), 0.92);
  font-size: 13px;
  font-weight: 500;
  line-height: 1.38;
}

.sc-list-row__desc {
  margin-block-start: 1px;
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 12px;
  line-height: 1.4;
}

.sc-list-row__control {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
}

/* 轻量无框内联说明条（对齐 NEO .mp-inline-note--info） */
.sc-inline-note {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  margin-block-start: 12px;
  padding: 9px 12px;
  border-radius: 8px;
  background-color: rgba(var(--v-theme-info), 0.1);
  color: rgba(var(--v-theme-on-surface), 0.84);
  font-size: 12.5px;
  line-height: 1.48;
}

.sc-inline-note__icon {
  flex-shrink: 0;
  margin-block-start: 1px;
  color: rgb(var(--v-theme-info));
}

.sc-config__footer {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 12px 24px calc(14px + env(safe-area-inset-bottom, 0px));
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
}

.sc-config__footer-left,
.sc-config__footer-right {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

@media (max-width: 600px) {
  .sc-config__grid {
    grid-template-columns: minmax(0, 1fr);
  }

  .sc-config__header {
    padding: 14px 48px 11px 16px;
  }

  .sc-config__body {
    padding: 14px 16px 16px;
  }

  .sc-config__footer {
    padding: 12px 16px calc(14px + env(safe-area-inset-bottom, 0px));
  }
}
</style>
