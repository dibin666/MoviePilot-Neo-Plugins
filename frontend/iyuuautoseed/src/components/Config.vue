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

const activeTab = ref<'basic' | 'scope' | 'strategy'>('basic')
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
  { key: 'enabled', title: '启用插件', subtitle: '开启后按周期执行辅种，并开放侧栏与仪表盘入口' },
  { key: 'notify', title: '发送任务结果通知', subtitle: '辅种有成功、失败、预检异常或中止时推送通知' },
  { key: 'sidebar_nav', title: '侧栏工作台入口', subtitle: '在主界面侧栏「整理」分组显示「IYUU辅种」页面' },
  { key: 'onlyonce', title: '立即运行一次', subtitle: '保存配置后立即在后台启动一轮辅种任务' },
  { key: 'clearcache', title: '清空缓存后运行', subtitle: '保存时清理已成功/失败/失效缓存，全量重新辅种' },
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
    return (!Number.isNaN(num) && num >= 0) || '请输入大于等于 0 的数字（GB）'
  },
  maxRecords: (value: unknown) => {
    const num = Number(value)
    return (Number.isInteger(num) && num >= 50 && num <= 2000) || '请输入 50-2000 之间的整数'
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
    const msg = getErrorMessage(err, '测试 IYUU 连通性失败')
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
    toast.warning('主辅分离目标下载器不能同时在源下载器列表中，请先调整')
    activeTab.value = 'scope'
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
  emit('layout', { maxWidth: '50rem' })
  void loadOptions()
})
</script>

<template>
  <div class="iy-config">
    <!-- 顶部标题栏（右侧留白避开宿主关闭按钮） -->
    <div class="iy-config__header">
      <div class="iy-config__lead">
        <span class="iy-config__badge">
          <v-icon icon="mdi-seed-outline" size="18" />
        </span>
        <div class="iy-config__heading">
          <div class="iy-config__title">IYUU自动辅种</div>
          <div class="iy-config__subtitle">配置 IYUU 令牌、下载器、站点范围与校验注入策略</div>
        </div>
      </div>
    </div>

    <!-- NEO 分段页签 -->
    <div class="iy-config__tabs-bar">
      <div class="iy-segmented" role="tablist">
        <button
          type="button"
          class="iy-segmented__btn"
          :class="{ 'is-active': activeTab === 'basic' }"
          @click="activeTab = 'basic'"
        >
          <v-icon icon="mdi-cog-outline" size="15" class="iy-segmented__icon" />
          <span>基础与调度</span>
        </button>
        <button
          type="button"
          class="iy-segmented__btn"
          :class="{ 'is-active': activeTab === 'scope' }"
          @click="activeTab = 'scope'"
        >
          <v-icon icon="mdi-server-outline" size="15" class="iy-segmented__icon" />
          <span>下载器与站点</span>
          <span v-if="splitConflict" class="iy-tab-dot iy-tab-dot--err" />
        </button>
        <button
          type="button"
          class="iy-segmented__btn"
          :class="{ 'is-active': activeTab === 'strategy' }"
          @click="activeTab = 'strategy'"
        >
          <v-icon icon="mdi-tune-variant" size="15" class="iy-segmented__icon" />
          <span>标签与校验策略</span>
        </button>
      </div>
    </div>

    <!-- 表单主体 -->
    <v-form ref="form" class="iy-config__body" @submit.prevent="handleSave">
      <!-- Tab 1: 基础与调度 -->
      <div v-show="activeTab === 'basic'">
        <div class="iy-config__section">
          <div class="iy-config__section-label">运行开关</div>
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
            <div class="iy-config__section-label iy-config__section-label--inline">IYUU 令牌与连通测试</div>
            <v-btn
              size="x-small"
              variant="tonal"
              color="primary"
              prepend-icon="mdi-web-check"
              :loading="testingToken"
              @click="handleTestToken"
            >
              测试连通与站点映射
            </v-btn>
          </div>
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
          <div
            v-if="tokenTestResult.message"
            class="iy-inline-note"
            :class="tokenTestResult.status === 'ok' ? 'iy-inline-note--ok' : 'iy-inline-note--error'"
          >
            <v-icon
              :icon="tokenTestResult.status === 'ok' ? 'mdi-check-circle-outline' : 'mdi-alert-circle-outline'"
              size="16"
              class="iy-inline-note__icon"
            />
            <span>{{ tokenTestResult.message }}</span>
          </div>
        </div>

        <div class="iy-config__section iy-config__section--divided">
          <div class="iy-config__section-label">执行周期与展示设置</div>
          <div class="iy-config__grid">
            <v-text-field
              v-model="config.cron"
              label="执行周期（5 段 Cron）"
              placeholder="0 */6 * * *"
              hint="留空则仅手动触发；例：0 */6 * * * 表示每 6 小时"
              persistent-hint
              :rules="[rules.cron]"
              variant="outlined"
              density="comfortable"
            />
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
        </div>
      </div>

      <!-- Tab 2: 下载器与站点 -->
      <div v-show="activeTab === 'scope'">
        <div class="iy-config__section">
          <div class="iy-config__section-label">下载器选择</div>
          <div class="iy-config__grid">
            <v-select
              v-model="config.downloaders"
              label="源下载器（扫描已完成种子）"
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
                    <span class="iy-opt-badge" :class="item.raw.active ? 'is-ok' : 'is-err'">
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
              hint="留空则直接注入回原下载器"
              persistent-hint
            >
              <template #item="{ item, props: itemProps }">
                <v-list-item v-bind="itemProps">
                  <template #append>
                    <span class="iy-opt-badge" :class="item.raw.active ? 'is-ok' : 'is-err'">
                      {{ downloaderTypeLabel(item.raw.type) }} · {{ item.raw.active ? '在线' : '离线' }}
                    </span>
                  </template>
                </v-list-item>
              </template>
            </v-select>
          </div>

          <div v-if="splitConflict" class="iy-inline-note iy-inline-note--error">
            <v-icon icon="mdi-alert-outline" size="16" class="iy-inline-note__icon" />
            <span>
              主辅分离下载器「{{ config.auto_downloader }}」同时出现在源下载器列表中，会导致重复扫描与重复做种，请将其从源下载器中移除。
            </span>
          </div>
          <div v-else-if="config.auto_downloader" class="iy-inline-note">
            <v-icon icon="mdi-swap-horizontal" size="16" class="iy-inline-note__icon" />
            <span>
              已启用主辅分离：所有源下载器命中的辅种将统一注入至「{{ config.auto_downloader }}」。
            </span>
          </div>
        </div>

        <div class="iy-config__section iy-config__section--divided">
          <div class="iy-section-head">
            <div class="iy-config__section-label iy-config__section-label--inline">
              辅种站点范围（已选 {{ config.sites.length }}/{{ siteOptions.length }}，留空表示全部站点）
            </div>
            <div class="iy-inline-actions">
              <v-btn size="x-small" variant="text" @click="selectAllSites">全选</v-btn>
              <v-btn size="x-small" variant="text" @click="clearSelectedSites">清空</v-btn>
            </div>
          </div>
          <v-autocomplete
            v-model="config.sites"
            label="选择参与辅种的站点"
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

        <div class="iy-config__section iy-config__section--divided">
          <div class="iy-config__section-label">种子过滤与排除规则</div>
          <div class="iy-config__grid">
            <v-text-field
              v-model="config.size"
              label="辅种体积大于（GB）"
              placeholder="留空不限制体积"
              :rules="[rules.size]"
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            />
            <v-text-field
              v-model="config.nolabels"
              label="不辅种标签"
              placeholder="多个标签使用英文逗号 , 分隔"
              variant="outlined"
              density="comfortable"
              hide-details="auto"
            />
          </div>
          <v-textarea
            v-model="config.nopaths"
            class="mt-3"
            label="不辅种数据文件目录"
            placeholder="每一行填写一个需要跳过的下载器保存目录前缀"
            rows="3"
            auto-grow
            variant="outlined"
            density="comfortable"
            hide-details="auto"
          />
        </div>
      </div>

      <!-- Tab 3: 标签与校验策略 -->
      <div v-show="activeTab === 'strategy'">
        <div class="iy-config__section">
          <div class="iy-config__section-label">注入后标签与分类</div>
          <div class="iy-config__grid">
            <v-text-field
              v-model="config.labelsafterseed"
              label="辅种后增加标签"
              placeholder="已整理,辅种"
              hint="多个标签用英文逗号分隔，默认：已整理,辅种"
              persistent-hint
              variant="outlined"
              density="comfortable"
            />
            <v-text-field
              v-model="config.categoryafterseed"
              label="辅种后增加分类"
              placeholder="留空则不指定默认分类"
              hint="开启「分类复用」时优先复用原种分类，原种无分类时回退此值"
              persistent-hint
              variant="outlined"
              density="comfortable"
            />
          </div>
        </div>

        <div class="iy-config__section iy-config__section--divided">
          <div class="iy-config__section-label">下载器注入与校验行为</div>
          <div class="iy-list-group">
            <div class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">将站点名添加到标签中</div>
                <div class="iy-list-row__desc">辅种注入成功后自动将目标站点名写入种子标签，便于按站筛选</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch v-model="config.addhosttotag" color="primary" density="compact" hide-details inset />
              </div>
            </div>

            <div class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">沿用原种保存路径（仅 qBittorrent）</div>
                <div class="iy-list-row__desc">关闭 qB 自动种子管理(ATM)确保辅种落在原种目录，避免文件丢失（推荐开启）</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch v-model="config.reuse_save_path" color="primary" density="compact" hide-details inset />
              </div>
            </div>

            <div class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">分类复用（仅 qBittorrent）</div>
                <div class="iy-list-row__desc">自动继承原种子的分类，原种无分类时使用上方默认辅种分类</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch v-model="config.auto_category" color="primary" density="compact" hide-details inset />
              </div>
            </div>

            <div class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">跳过校验（仅 qBittorrent）</div>
                <div class="iy-list-row__desc">直接按已完成标记添加；qB 5.3+ 下若停在未校验会自动补发一次校验</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch v-model="config.skipverify" color="warning" density="compact" hide-details inset />
              </div>
            </div>

            <div class="iy-list-row">
              <div class="iy-list-row__meta">
                <div class="iy-list-row__title">跳过校验后自动开始</div>
                <div class="iy-list-row__desc">仅开启「跳过校验」时生效；如文件不一致可能产生误下载，请谨慎启用</div>
              </div>
              <div class="iy-list-row__control">
                <v-switch
                  v-model="config.auto_start"
                  :disabled="!config.skipverify"
                  color="warning"
                  density="compact"
                  hide-details
                  inset
                />
              </div>
            </div>
          </div>

          <div v-if="config.skipverify" class="iy-inline-note iy-inline-note--warn">
            <v-icon icon="mdi-alert-outline" size="16" class="iy-inline-note__icon" />
            <span>
              风险提示：开启跳过校验且目录/文件名存在差异时，可能导致重新下载消耗上传量或触发站点异常，建议先关闭自动开始人工抽检。
            </span>
          </div>
        </div>

        <div class="iy-config__section iy-config__section--divided">
          <div class="iy-config__section-label">工作台明细保留策略</div>
          <div class="iy-config__grid">
            <v-text-field
              v-model.number="config.max_records"
              type="number"
              label="最近辅种明细保留条数"
              hint="范围 50 - 2000，默认 500 条"
              persistent-hint
              :rules="[rules.maxRecords]"
              variant="outlined"
              density="comfortable"
            />
          </div>
        </div>
      </div>
    </v-form>

    <!-- 底部操作栏 -->
    <div class="iy-config__footer">
      <div class="iy-config__footer-left">
        <v-btn size="small" variant="outlined" prepend-icon="mdi-view-list-outline" @click="emit('switch')">
          查看辅种详情
        </v-btn>
      </div>
      <div class="iy-config__footer-right">
        <v-btn size="small" variant="text" @click="emit('close')">取消</v-btn>
        <v-btn size="small" color="primary" variant="flat" class="px-4" :loading="saving" @click="handleSave">
          保存配置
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
  min-inline-size: 0;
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

.iy-config__heading {
  min-inline-size: 0;
}

.iy-config__title {
  color: rgb(var(--v-theme-on-surface));
  font-size: 16px;
  font-weight: 600;
  line-height: 1.3;
}

.iy-config__subtitle {
  margin-block-start: 1px;
  color: rgba(var(--v-theme-on-surface), 0.58);
  font-size: 12px;
  line-height: 1.35;
}

.iy-config__tabs-bar {
  display: flex;
  align-items: center;
  padding: 12px 24px 0;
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
  block-size: 28px;
  padding-inline: 12px;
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

.iy-tab-dot {
  display: inline-block;
  block-size: 6px;
  inline-size: 6px;
  border-radius: 999px;
}

.iy-tab-dot--err {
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
  color: rgba(var(--v-theme-on-surface), 0.66);
  font-size: 12.5px;
  font-weight: 600;
  line-height: 1.3;
}

.iy-config__section-label--inline {
  margin-block-end: 0;
}

.iy-section-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-block-end: 10px;
}

.iy-inline-actions {
  display: inline-flex;
  align-items: center;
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
  min-block-size: 46px;
  padding: 9px 14px;
}

.iy-list-row + .iy-list-row {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
}

.iy-list-row__meta {
  flex: 1 1 auto;
  min-inline-size: 0;
}

.iy-list-row__title {
  color: rgba(var(--v-theme-on-surface), 0.92);
  font-size: 13px;
  font-weight: 500;
  line-height: 1.38;
}

.iy-list-row__desc {
  margin-block-start: 1px;
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 12px;
  line-height: 1.4;
}

.iy-list-row__control {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
}

.iy-preset-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-block-start: 10px;
}

.iy-preset-label {
  color: rgba(var(--v-theme-on-surface), 0.54);
  font-size: 12px;
}

.iy-preset-chip {
  padding: 3px 9px;
  border: 1px solid var(--mp-border-subtle, rgba(var(--v-theme-on-surface), 0.1));
  border-radius: 6px;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.72);
  font-size: 11.5px;
  cursor: pointer;
  transition: all 140ms ease;
}

.iy-preset-chip:hover {
  border-color: rgba(var(--v-theme-primary), 0.45);
  color: rgb(var(--v-theme-primary));
}

.iy-preset-chip.is-active {
  border-color: rgba(var(--v-theme-primary), 0.5);
  background-color: rgba(var(--v-theme-primary), 0.12);
  color: rgb(var(--v-theme-primary));
  font-weight: 600;
}

.iy-opt-badge {
  padding: 2px 7px;
  border-radius: 5px;
  font-size: 11px;
  font-weight: 500;
}

.iy-opt-badge.is-ok {
  background-color: rgba(var(--v-theme-success), 0.12);
  color: rgb(var(--v-theme-success));
}

.iy-opt-badge.is-err {
  background-color: rgba(var(--v-theme-error), 0.12);
  color: rgb(var(--v-theme-error));
}

.iy-inline-note {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  margin-block-start: 10px;
  padding: 9px 12px;
  border-radius: 8px;
  background-color: rgba(var(--v-theme-info), 0.1);
  color: rgba(var(--v-theme-on-surface), 0.84);
  font-size: 12.5px;
  line-height: 1.48;
}

.iy-inline-note--ok {
  background-color: rgba(var(--v-theme-success), 0.1);
}

.iy-inline-note--ok .iy-inline-note__icon {
  color: rgb(var(--v-theme-success));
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
  color: rgb(var(--v-theme-info));
}

.iy-config__footer {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 12px 24px calc(14px + env(safe-area-inset-bottom, 0px));
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
}

.iy-config__footer-left,
.iy-config__footer-right {
  display: flex;
  flex-wrap: wrap;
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
