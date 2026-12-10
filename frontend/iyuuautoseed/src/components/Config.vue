<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import type { DownloaderOption, SiteOption } from '../types'
import {
  downloaderTypeLabel,
  fetchOptions,
  getErrorMessage,
  testIyuuToken,
  useHostToast,
} from '../utils/iyuu'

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

const defaultConfig = {
  enabled: false,
  notify: false,
  onlyonce: false,
  clearcache: false,
  sidebar_nav: true,
  token: '',
  cron: '0 */6 * * *',
  downloaders: [] as string[],
  auto_downloader: '',
  sites: [] as (string | number)[],
  size: '' as string | number,
  nolabels: '',
  nopaths: '',
  labelsafterseed: '已整理,辅种',
  categoryafterseed: '',
  addhosttotag: false,
  skipverify: false,
  auto_start: false,
  auto_category: false,
  reuse_save_path: true,
  dashboard_size: 6,
  max_records: 500,
}

type PluginConfig = typeof defaultConfig

const config = reactive<PluginConfig>({ ...defaultConfig })

const activeTab = ref<'basic' | 'advanced'>('basic')
const form = ref<{ validate: () => Promise<{ valid: boolean }> } | null>(null)
const saving = ref(false)
const showToken = ref(false)
const loadingOptions = ref(false)
const testingToken = ref(false)

const tokenTestResult = reactive({
  status: '' as '' | 'ok' | 'err',
  message: '',
})

const downloaderOptions = ref<DownloaderOption[]>([])
const siteOptions = ref<SiteOption[]>([])

const CRON_PRESETS = [
  { label: '每 2 小时', value: '0 */2 * * *' },
  { label: '每 6 小时', value: '0 */6 * * *' },
  { label: '每 12 小时', value: '0 */12 * * *' },
  { label: '每天 03:30', value: '30 3 * * *' },
]

const DASHBOARD_SIZES = [
  { title: '1/3 宽', value: 4 },
  { title: '1/2 宽', value: 6 },
  { title: '2/3 宽', value: 8 },
  { title: '3/4 宽', value: 9 },
  { title: '全宽', value: 12 },
]

const BASIC_SWITCHES: { key: 'enabled' | 'notify' | 'sidebar_nav' | 'onlyonce' | 'clearcache'; title: string; subtitle: string }[] = [
  { key: 'enabled', title: '启用插件', subtitle: '按周期自动辅种，并启用侧栏与仪表盘入口' },
  { key: 'notify', title: '发送结果通知', subtitle: '有成功、失败、预检异常或中止时发送消息' },
  { key: 'sidebar_nav', title: '侧栏独立入口', subtitle: '在主界面侧栏「整理」分组显示「IYUU辅种」' },
  { key: 'onlyonce', title: '立即运行一次', subtitle: '保存配置后立即在后台启动一轮辅种' },
  { key: 'clearcache', title: '清空缓存后运行', subtitle: '保存时清空成功/失败/失效缓存并重新辅种' },
]

const splitConflict = computed(
  () => Boolean(config.auto_downloader && config.downloaders.includes(config.auto_downloader)),
)

const rules = {
  cron: (value: unknown) => {
    const text = String(value ?? '').trim()
    return !text || text.split(/\s+/).length === 5 || '请输入 5 段 cron 表达式，如 0 */6 * * *'
  },
  size: (value: unknown) => {
    const text = String(value ?? '').trim()
    if (!text) return true
    const num = Number(text)
    return (!Number.isNaN(num) && num >= 0) || '请输入大于等于 0 的数字'
  },
  maxRecords: (value: unknown) => {
    const num = Number(value)
    return (Number.isInteger(num) && num >= 50 && num <= 2000) || '请输入 50-2000 的整数'
  },
}

function applyInitialConfig(raw?: Record<string, any>) {
  Object.assign(config, defaultConfig)
  if (raw) {
    Object.keys(defaultConfig).forEach(key => {
      const value = raw[key]
      if (value !== undefined && value !== null) {
        ;(config as any)[key] = Array.isArray(value) ? [...value] : value
      }
    })
  }
  config.enabled = Boolean(config.enabled)
  config.notify = Boolean(config.notify)
  config.onlyonce = Boolean(config.onlyonce)
  config.clearcache = Boolean(config.clearcache)
  config.sidebar_nav = raw?.sidebar_nav === undefined ? true : Boolean(config.sidebar_nav)
  config.addhosttotag = Boolean(config.addhosttotag)
  config.skipverify = Boolean(config.skipverify)
  config.auto_start = Boolean(config.auto_start)
  config.auto_category = Boolean(config.auto_category)
  config.reuse_save_path = raw?.reuse_save_path === undefined ? true : Boolean(config.reuse_save_path)
  config.downloaders = Array.isArray(config.downloaders) ? [...config.downloaders] : []
  config.sites = Array.isArray(config.sites) ? [...config.sites] : []
  config.auto_downloader = String(config.auto_downloader || '')
  config.dashboard_size = Number(config.dashboard_size) || 6
  config.max_records = Number(config.max_records) || 500
  if (config.size === 0) config.size = ''
}

function normalizeConfig() {
  return {
    ...config,
    token: String(config.token || '').trim(),
    cron: String(config.cron || '').trim(),
    downloaders: Array.isArray(config.downloaders) ? [...config.downloaders] : [],
    auto_downloader: String(config.auto_downloader || '').trim(),
    sites: Array.isArray(config.sites) ? [...config.sites] : [],
    size: String(config.size ?? '').trim(),
    nolabels: String(config.nolabels || '').trim(),
    nopaths: String(config.nopaths || '').trim(),
    labelsafterseed: String(config.labelsafterseed || '').trim() || '已整理,辅种',
    categoryafterseed: String(config.categoryafterseed || '').trim(),
    dashboard_size: Number(config.dashboard_size) || 6,
    max_records: Number(config.max_records) || 500,
    auto_start: config.skipverify ? Boolean(config.auto_start) : false,
  }
}

async function loadOptions() {
  loadingOptions.value = true
  try {
    const data = await fetchOptions(props.api)
    downloaderOptions.value = data.downloaders
    siteOptions.value = data.sites
  } finally {
    loadingOptions.value = false
  }
}

async function handleTestToken() {
  const token = String(config.token || '').trim()
  if (!token) {
    toast.warning('请先填写 IYUU Token')
    return
  }
  testingToken.value = true
  tokenTestResult.status = ''
  tokenTestResult.message = ''
  try {
    const res = await testIyuuToken(props.api, token)
    tokenTestResult.status = res.success ? 'ok' : 'err'
    tokenTestResult.message = res.message || (res.success ? '连接成功' : '测试失败')
    if (res.success) toast.success(tokenTestResult.message)
    else toast.error(tokenTestResult.message)
  } catch (err) {
    const msg = getErrorMessage(err, '测试失败')
    tokenTestResult.status = 'err'
    tokenTestResult.message = msg
    toast.error(msg)
  } finally {
    testingToken.value = false
  }
}

function selectAllSites() {
  config.sites = siteOptions.value.map(s => s.value)
}

function clearSelectedSites() {
  config.sites = []
}

async function handleSave() {
  const validation = await form.value?.validate()
  if (validation && !validation.valid) return
  if (splitConflict.value) {
    toast.warning('主辅分离目标下载器不能同时位于源下载器列表中')
    activeTab.value = 'basic'
    return
  }
  saving.value = true
  try {
    emit('save', normalizeConfig())
  } finally {
    saving.value = false
  }
}

watch(
  () => props.initialConfig,
  next => applyInitialConfig(next),
  { immediate: true, deep: true },
)

onMounted(() => {
  emit('layout', { maxWidth: '48rem' })
  void loadOptions()
})
</script>

<template>
  <div class="iy-config">
    <div class="iy-config__header">
      <div class="iy-config__lead">
        <span class="iy-config__badge">
          <v-icon icon="mdi-seed-outline" size="18" />
        </span>
        <div>
          <div class="iy-config__title">IYUU自动辅种</div>
          <div class="iy-config__subtitle">配置令牌、下载器、辅种站点与校验策略</div>
        </div>
      </div>
    </div>

    <div class="iy-config__tabs-bar">
      <div class="iy-segmented" role="tablist">
        <button
          type="button"
          class="iy-segmented__btn"
          :class="{ 'is-active': activeTab === 'basic' }"
          @click="activeTab = 'basic'"
        >
          <span>基础配置</span>
          <span v-if="splitConflict" class="iy-tab-dot" />
        </button>
        <button
          type="button"
          class="iy-segmented__btn"
          :class="{ 'is-active': activeTab === 'advanced' }"
          @click="activeTab = 'advanced'"
        >
          <span>筛选与策略</span>
        </button>
      </div>
    </div>

    <v-form ref="form" class="iy-config__body" @submit.prevent="handleSave">
      <!-- Tab 1: 基础配置 -->
      <div v-show="activeTab === 'basic'">
        <div class="iy-config__section">
          <div class="iy-list-group">
            <div v-for="item in BASIC_SWITCHES" :key="item.key" class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">{{ item.title }}</div>
                <div class="iy-list-row__desc">{{ item.subtitle }}</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch v-model="config[item.key]" color="primary" density="compact" hide-details inset />
              </div>
            </div>
          </div>
        </div>

        <div class="iy-config__section iy-config__section--divided">
          <div class="iy-section-head">
            <div class="iy-config__section-label iy-config__section-label--inline">IYUU 令牌与执行周期</div>
            <v-btn size="x-small" variant="text" color="primary" :loading="testingToken" @click="handleTestToken">
              测试连通
            </v-btn>
          </div>
          <div class="iy-config__grid">
            <v-text-field
              v-model="config.token"
              label="IYUU Token"
              placeholder="填入 IYUUPlus / 爱语飞飞 Token"
              :type="showToken ? 'text' : 'password'"
              :append-inner-icon="showToken ? 'mdi-eye-off-outline' : 'mdi-eye-outline'"
              variant="outlined"
              density="comfortable"
              hide-details="auto"
              @click:append-inner="showToken = !showToken"
            />
            <v-text-field
              v-model="config.cron"
              label="执行周期（Cron）"
              placeholder="0 */6 * * *"
              :rules="[rules.cron]"
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            />
          </div>
          <div class="iy-preset-row">
            <span class="iy-preset-label">快捷周期：</span>
            <button
              v-for="preset in CRON_PRESETS"
              :key="preset.value"
              type="button"
              class="iy-preset-chip"
              :class="{ 'is-active': config.cron === preset.value }"
              @click="config.cron = preset.value"
            >
              {{ preset.label }}
            </button>
          </div>
          <div
            v-if="tokenTestResult.message"
            class="iy-inline-note"
            :class="tokenTestResult.status === 'ok' ? 'iy-inline-note--ok' : 'iy-inline-note--error'"
          >
            <v-icon
              :icon="tokenTestResult.status === 'ok' ? 'mdi-check-circle-outline' : 'mdi-alert-circle-outline'"
              size="15"
              class="iy-inline-note__icon"
            />
            <span>{{ tokenTestResult.message }}</span>
          </div>
        </div>

        <div class="iy-config__section iy-config__section--divided">
          <div class="iy-config__section-label">下载器与站点</div>
          <div class="iy-config__grid">
            <v-select
              v-model="config.downloaders"
              label="源下载器"
              :items="downloaderOptions"
              item-title="title"
              item-value="value"
              :loading="loadingOptions"
              multiple
              chips
              closable-chips
              clearable
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            >
              <template #item="{ item, props: itemProps }">
                <v-list-item v-bind="itemProps">
                  <template #append>
                    <span class="iy-opt-state" :class="item.raw.active ? 'is-ok' : 'is-err'">
                      {{ downloaderTypeLabel(item.raw.type) }} · {{ item.raw.active ? '在线' : '离线' }}
                    </span>
                  </template>
                </v-list-item>
              </template>
            </v-select>

            <v-select
              v-model="config.auto_downloader"
              label="主辅分离目标下载器（可选）"
              :items="downloaderOptions"
              item-title="title"
              item-value="value"
              :loading="loadingOptions"
              clearable
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            >
              <template #item="{ item, props: itemProps }">
                <v-list-item v-bind="itemProps">
                  <template #append>
                    <span class="iy-opt-state" :class="item.raw.active ? 'is-ok' : 'is-err'">
                      {{ downloaderTypeLabel(item.raw.type) }} · {{ item.raw.active ? '在线' : '离线' }}
                    </span>
                  </template>
                </v-list-item>
              </template>
            </v-select>
          </div>

          <div v-if="splitConflict" class="iy-inline-note iy-inline-note--error">
            <v-icon icon="mdi-alert-outline" size="15" class="iy-inline-note__icon" />
            <span>主辅分离目标「{{ config.auto_downloader }}」不能同时加入源下载器，否则会重复辅种。</span>
          </div>

          <div class="iy-section-head mt-4">
            <div class="iy-config__section-label iy-config__section-label--inline">
              辅种站点（留空表示全部）
            </div>
            <div class="iy-inline-actions">
              <v-btn size="x-small" variant="text" @click="selectAllSites">全选</v-btn>
              <v-btn size="x-small" variant="text" @click="clearSelectedSites">清空</v-btn>
            </div>
          </div>
          <v-autocomplete
            v-model="config.sites"
            placeholder="留空默认参与全部已配置站点"
            :items="siteOptions"
            item-title="title"
            item-value="value"
            :loading="loadingOptions"
            multiple
            chips
            closable-chips
            clearable
            variant="outlined"
            density="comfortable"
            hide-details="auto"
          />
        </div>
      </div>

      <!-- Tab 2: 筛选与策略 -->
      <div v-show="activeTab === 'advanced'">
        <div class="iy-config__section">
          <div class="iy-config__section-label">排除与标签设置</div>
          <div class="iy-config__grid">
            <v-text-field
              v-model="config.size"
              label="辅种体积大于（GB）"
              placeholder="留空不限制"
              :rules="[rules.size]"
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            />
            <v-text-field
              v-model="config.nolabels"
              label="不辅种标签"
              placeholder="英文逗号分隔"
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            />
            <v-text-field
              v-model="config.labelsafterseed"
              label="辅种后增加标签"
              placeholder="已整理,辅种"
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            />
            <v-text-field
              v-model="config.categoryafterseed"
              label="辅种后增加分类"
              placeholder="留空则不指定"
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            />
          </div>
          <v-textarea
            v-model="config.nopaths"
            class="mt-3"
            label="不辅种数据文件目录"
            placeholder="每一行一个目录前缀"
            rows="2"
            auto-grow
            variant="outlined"
            density="comfortable"
            hide-details="auto"
          />
        </div>

        <div class="iy-config__section iy-config__section--divided">
          <div class="iy-config__section-label">下载器注入与校验行为</div>
          <div class="iy-list-group">
            <div class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">将站点名添加到标签</div>
                <div class="iy-list-row__desc">注入成功后自动附加目标站点名标签</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch v-model="config.addhosttotag" color="primary" density="compact" hide-details inset />
              </div>
            </div>
            <div class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">沿用原种保存路径（仅 qB）</div>
                <div class="iy-list-row__desc">关闭 qB 自动种子管理确保落到原种目录（推荐）</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch v-model="config.reuse_save_path" color="primary" density="compact" hide-details inset />
              </div>
            </div>
            <div class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">分类复用（仅 qB）</div>
                <div class="iy-list-row__desc">优先继承原种分类，原种无分类时使用上方默认分类</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch v-model="config.auto_category" color="primary" density="compact" hide-details inset />
              </div>
            </div>
            <div class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">跳过校验（仅 qB）</div>
                <div class="iy-list-row__desc">跳过校验有文件不匹配导致反复下载的风险，请谨慎开启</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch v-model="config.skipverify" color="warning" density="compact" hide-details inset />
              </div>
            </div>
            <div class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">跳过校验后自动开始</div>
                <div class="iy-list-row__desc">仅开启「跳过校验」时生效</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch v-model="config.auto_start" :disabled="!config.skipverify" color="warning" density="compact" hide-details inset />
              </div>
            </div>
          </div>
        </div>

        <div class="iy-config__section iy-config__section--divided">
          <div class="iy-config__section-label">界面设置</div>
          <div class="iy-config__grid">
            <v-select
              v-model="config.dashboard_size"
              label="仪表盘默认宽度"
              :items="DASHBOARD_SIZES"
              item-title="title"
              item-value="value"
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            />
            <v-text-field
              v-model.number="config.max_records"
              type="number"
              label="最近辅种明细保留条数"
              :rules="[rules.maxRecords]"
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            />
          </div>
        </div>
      </div>
    </v-form>

    <div class="iy-config__footer">
      <v-btn size="small" variant="outlined" prepend-icon="mdi-view-list-outline" @click="emit('switch')">
        查看详情
      </v-btn>
      <div class="iy-config__footer-right">
        <v-btn size="small" variant="text" @click="emit('close')">取消</v-btn>
        <v-btn size="small" color="primary" variant="flat" class="px-4" :loading="saving" @click="handleSave">
          保存
        </v-btn>
      </div>
    </div>
  </div>
</template>

<style scoped>
.iy-config {
  display: flex;
  flex-direction: column;
  color: rgb(var(--v-theme-on-surface));
}

.iy-config__header {
  display: flex;
  align-items: center;
  padding: 16px 52px 13px 24px;
  border-block-end: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
}

.iy-config__lead {
  display: flex;
  align-items: center;
  gap: 10px;
}

.iy-config__badge {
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

.iy-config__title {
  font-size: 16px;
  font-weight: 600;
  line-height: 1.3;
}

.iy-config__subtitle {
  margin-block-start: 1px;
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 12px;
}

.iy-config__tabs-bar {
  padding: 12px 24px 0;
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
  gap: 6px;
  block-size: 28px;
  padding-inline: 14px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.65);
  font-size: 12.5px;
  font-weight: 500;
  cursor: pointer;
  transition: all 140ms ease;
}

.iy-segmented__btn.is-active {
  border-color: var(--mp-tab-active-border, rgba(var(--v-theme-on-surface), 0.09));
  background-color: var(--mp-tab-active-bg, rgb(var(--v-theme-surface)));
  box-shadow: var(--mp-tab-active-shadow, 0 1px 2px rgba(0, 0, 0, 0.1));
  color: rgb(var(--v-theme-on-surface));
  font-weight: 600;
}

.iy-tab-dot {
  inline-size: 6px;
  block-size: 6px;
  border-radius: 999px;
  background-color: rgb(var(--v-theme-error));
}

.iy-config__body {
  padding: 16px 24px 20px;
}

.iy-config__section + .iy-config__section {
  margin-block-start: 18px;
}

.iy-config__section--divided {
  padding-block-start: 16px;
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.075));
}

.iy-config__section-label {
  margin-block-end: 10px;
  color: rgba(var(--v-theme-on-surface), 0.64);
  font-size: 12.5px;
  font-weight: 600;
}

.iy-config__section-label--inline {
  margin-block-end: 0;
}

.iy-section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-block-end: 10px;
}

.iy-inline-actions {
  display: inline-flex;
  gap: 4px;
}

.iy-config__grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.iy-list-group {
  overflow: hidden;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
}

.iy-list-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  min-block-size: 44px;
  padding: 8px 14px;
}

.iy-list-row + .iy-list-row {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
}

.iy-list-row__meta {
  flex: 1 1 auto;
  min-inline-size: 0;
}

.iy-list-row__title {
  font-size: 13px;
  font-weight: 500;
}

.iy-list-row__desc {
  margin-block-start: 1px;
  color: rgba(var(--v-theme-on-surface), 0.54);
  font-size: 12px;
}

.iy-list-row__control {
  flex: 0 0 auto;
}

.iy-preset-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-block-start: 10px;
}

.iy-preset-label {
  color: rgba(var(--v-theme-on-surface), 0.52);
  font-size: 12px;
}

.iy-preset-chip {
  padding: 2px 9px;
  border: 1px solid var(--mp-border-subtle, rgba(var(--v-theme-on-surface), 0.1));
  border-radius: 6px;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.72);
  font-size: 11.5px;
  cursor: pointer;
}

.iy-preset-chip.is-active {
  border-color: rgba(var(--v-theme-primary), 0.45);
  background-color: rgba(var(--v-theme-primary), 0.12);
  color: rgb(var(--v-theme-primary));
  font-weight: 600;
}

.iy-opt-state {
  font-size: 11.5px;
}

.iy-opt-state.is-ok {
  color: rgb(var(--v-theme-success));
}

.iy-opt-state.is-err {
  color: rgb(var(--v-theme-error));
}

.iy-inline-note {
  display: flex;
  align-items: flex-start;
  gap: 7px;
  margin-block-start: 10px;
  padding: 8px 11px;
  border-radius: 8px;
  font-size: 12px;
  line-height: 1.45;
}

.iy-inline-note--ok {
  background-color: rgba(var(--v-theme-success), 0.1);
}

.iy-inline-note--ok .iy-inline-note__icon {
  color: rgb(var(--v-theme-success));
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

.iy-config__footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 12px 24px calc(14px + env(safe-area-inset-bottom, 0px));
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
}

.iy-config__footer-right {
  display: flex;
  align-items: center;
  gap: 6px;
}

@media (max-width: 640px) {
  .iy-config__grid {
    grid-template-columns: minmax(0, 1fr);
  }

  .iy-config__header {
    padding: 14px 48px 11px 16px;
  }

  .iy-config__tabs-bar {
    padding: 10px 16px 0;
  }

  .iy-config__body {
    padding: 14px 16px 16px;
  }

  .iy-config__footer {
    padding: 12px 16px calc(14px + env(safe-area-inset-bottom, 0px));
  }
}
</style>
