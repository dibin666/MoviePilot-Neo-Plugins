<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import type { GistMirrorOption, GistStatus, GithubOAuthSession } from '../types'
import { getErrorMessage, PLUGIN_ID } from '../utils/calendar'
import {
  buildGistRawUrl,
  buildGistSubscribeUrl,
  buildSubscribeUrl,
  copyText,
  CUSTOM_MIRROR_VALUE,
  DEFAULT_GITHUB_GIST_MIRRORS,
  downloadIcs,
  GITHUB_PAT_CREATE_URL,
  loadGistStatus,
  loadSystemEnv,
  logoutGithubOAuth,
  normalizeGistFilename,
  normalizeProxyPrefix,
  pollGithubOAuth,
  startGithubOAuth,
  syncGist,
  TOKEN_KEEP_SENTINEL,
  useHostToast,
  verifyGithubToken,
} from '../utils/actions'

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
  gist_enabled: false,
  github_auth_mode: 'oauth' as 'oauth' | 'token',
  github_user: '',
  github_oauth_client_id: '',
  gist_id: '',
  gist_filename: 'calendar.ics',
  gist_proxy: '',
  gist_public: false,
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

const activeTab = ref<'general' | 'gist'>('general')
const form = ref<{ validate: () => Promise<{ valid: boolean }> } | null>(null)
const saving = ref(false)
const downloading = ref(false)

// 本地订阅链接
const systemEnv = reactive({
  loaded: false,
  available: false,
  domain: '',
  token: '',
})
const showToken = ref(false)

// GitHub Gist 与授权状态
const gistMeta = reactive({
  loaded: false,
  html_url: '',
  last_sync_at: '',
  last_error: '',
  event_count: 0,
  default_oauth_client_id: '',
  system_github_proxy: '',
  mirrors: [...DEFAULT_GITHUB_GIST_MIRRORS] as GistMirrorOption[],
})

const hasSavedToken = ref(false)
const tokenInput = ref('')
const tokenDirty = ref(false)
const showPat = ref(false)
const verifyingToken = ref(false)
const tokenVerifyState = reactive({
  status: '' as '' | 'ok' | 'error',
  message: '',
})

const showCustomClientId = ref(false)
const showAdvancedGist = ref(false)
const syncingGist = ref(false)
const loggingOut = ref(false)

// GitHub OAuth Device Flow 状态
const oauthStarting = ref(false)
const oauthSession = ref<GithubOAuthSession | null>(null)
const oauthRemaining = ref(0)
const oauthStatusText = ref('等待在 GitHub 页面输入授权码确认…')

let oauthPollTimer: ReturnType<typeof setTimeout> | null = null
let oauthCountdownTimer: ReturnType<typeof setInterval> | null = null

// 加速节点下拉框状态
const selectedMirror = ref('')
const customMirrorInput = ref('')

const mirrorOptions = computed<GistMirrorOption[]>(() => {
  const base = gistMeta.mirrors.length ? gistMeta.mirrors : DEFAULT_GITHUB_GIST_MIRRORS
  const list: GistMirrorOption[] = []
  const seen = new Set<string>()

  const pushUnique = (item: GistMirrorOption) => {
    const normalized = item.value === CUSTOM_MIRROR_VALUE ? CUSTOM_MIRROR_VALUE : normalizeProxyPrefix(item.value)
    if (seen.has(normalized)) return
    seen.add(normalized)
    list.push({ title: item.title, value: normalized })
  }

  if (base.length) pushUnique(base[0])
  if (gistMeta.system_github_proxy) {
    pushUnique({
      title: `跟随系统 GITHUB_PROXY（${gistMeta.system_github_proxy.replace(/^https?:\/\//i, '').replace(/\/$/, '')}）`,
      value: gistMeta.system_github_proxy,
    })
  }
  base.slice(1).forEach(pushUnique)
  pushUnique({ title: '自定义加速地址...', value: CUSTOM_MIRROR_VALUE })
  return list
})

const effectiveProxy = computed(() => {
  if (selectedMirror.value === CUSTOM_MIRROR_VALUE) {
    return normalizeProxyPrefix(customMirrorInput.value)
  }
  return normalizeProxyPrefix(selectedMirror.value)
})

const gistRawUrl = computed(() => buildGistRawUrl(config.github_user, config.gist_id, config.gist_filename))

const gistSubscribeUrl = computed(() => buildGistSubscribeUrl(gistRawUrl.value, effectiveProxy.value))

const gistHtmlUrl = computed(() => {
  if (gistMeta.html_url) return gistMeta.html_url
  if (config.github_user && config.gist_id) {
    return `https://gist.github.com/${encodeURIComponent(config.github_user)}/${encodeURIComponent(config.gist_id)}`
  }
  return ''
})

const canSyncGist = computed(() =>
  Boolean(hasSavedToken.value || (config.github_auth_mode === 'token' && tokenInput.value.trim())),
)

const formattedCountdown = computed(() => {
  const sec = Math.max(0, oauthRemaining.value)
  const mins = Math.floor(sec / 60)
  const rem = sec % 60
  return `${String(mins).padStart(2, '0')}:${String(rem).padStart(2, '0')}`
})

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

function syncMirrorSelectorFromConfig(proxyValue?: string) {
  const normalized = normalizeProxyPrefix(proxyValue ?? config.gist_proxy)
  const presets = mirrorOptions.value.map(item => item.value).filter(v => v !== CUSTOM_MIRROR_VALUE)
  if (!normalized || presets.includes(normalized)) {
    selectedMirror.value = normalized
    customMirrorInput.value = ''
  } else {
    selectedMirror.value = CUSTOM_MIRROR_VALUE
    customMirrorInput.value = normalized
  }
}

function applyInitialConfig(raw?: Record<string, any>) {
  Object.assign(config, defaultConfig)
  if (raw) {
    Object.keys(defaultConfig).forEach(key => {
      const value = raw[key]
      if (value !== undefined && value !== null) (config as any)[key] = value
    })
  }
  config.calc_time = Boolean(config.calc_time)
  config.gist_enabled = Boolean(config.gist_enabled)
  config.gist_public = Boolean(config.gist_public)
  config.github_auth_mode = config.github_auth_mode === 'token' ? 'token' : 'oauth'
  config.gist_filename = normalizeGistFilename(config.gist_filename)
  config.gist_proxy = normalizeProxyPrefix(config.gist_proxy)
  if (config.github_oauth_client_id) showCustomClientId.value = true
  syncMirrorSelectorFromConfig(config.gist_proxy)
}

function applyGistStatus(status: Partial<GistStatus> | null) {
  if (!status) return
  gistMeta.loaded = true
  if (typeof status.authenticated === 'boolean') hasSavedToken.value = status.authenticated
  if (status.github_user) config.github_user = status.github_user
  if (status.gist_id) config.gist_id = status.gist_id
  if (status.html_url !== undefined) gistMeta.html_url = status.html_url
  if (status.last_sync_at !== undefined) gistMeta.last_sync_at = status.last_sync_at
  if (status.last_error !== undefined) gistMeta.last_error = status.last_error
  if (status.event_count !== undefined) gistMeta.event_count = Number(status.event_count) || 0
  if (status.default_oauth_client_id) gistMeta.default_oauth_client_id = status.default_oauth_client_id
  if (status.system_github_proxy !== undefined) gistMeta.system_github_proxy = status.system_github_proxy
  if (Array.isArray(status.mirrors) && status.mirrors.length) gistMeta.mirrors = status.mirrors
  syncMirrorSelectorFromConfig(config.gist_proxy)
}

function buildTokenPayloadValue(): string {
  if (tokenDirty.value) return tokenInput.value.trim()
  return hasSavedToken.value ? TOKEN_KEEP_SENTINEL : ''
}

function normalizeConfig() {
  return {
    ...config,
    calname: String(config.calname || '').trim() || defaultConfig.calname,
    cron: String(config.cron || '').trim(),
    interval_minutes: Number(config.interval_minutes) || 0,
    dashboard_size: Number(config.dashboard_size) || defaultConfig.dashboard_size,
    github_auth_mode: config.github_auth_mode === 'token' ? 'token' : 'oauth',
    github_user: String(config.github_user || '').trim(),
    github_oauth_client_id: String(config.github_oauth_client_id || '').trim(),
    gist_id: String(config.gist_id || '').trim(),
    gist_filename: normalizeGistFilename(config.gist_filename),
    gist_proxy: effectiveProxy.value,
    gist_public: Boolean(config.gist_public),
    github_token: buildTokenPayloadValue(),
  }
}

function onTokenInput() {
  tokenDirty.value = true
  tokenVerifyState.status = ''
  tokenVerifyState.message = ''
}

function clearOAuthTimers() {
  if (oauthPollTimer) {
    clearTimeout(oauthPollTimer)
    oauthPollTimer = null
  }
  if (oauthCountdownTimer) {
    clearInterval(oauthCountdownTimer)
    oauthCountdownTimer = null
  }
}

function cancelOAuth() {
  clearOAuthTimers()
  oauthSession.value = null
  oauthRemaining.value = 0
}

async function handleStartOAuth() {
  cancelOAuth()
  oauthStarting.value = true
  try {
    const res = await startGithubOAuth(props.api, String(config.github_oauth_client_id || '').trim())
    if (!res?.success || !res.data?.session_id) {
      toast.error(res?.message || '发起 GitHub OAuth 授权失败')
      return
    }
    oauthSession.value = res.data
    oauthRemaining.value = Number(res.data.expires_in) || 900
    oauthStatusText.value = '等待在 GitHub 页面输入授权码确认…'

    oauthCountdownTimer = setInterval(() => {
      if (oauthRemaining.value <= 1) {
        cancelOAuth()
        toast.warning('GitHub 设备码已过期，请重新发起授权')
        return
      }
      oauthRemaining.value -= 1
    }, 1000)

    scheduleOAuthPoll(res.data.session_id, Math.max(5, Number(res.data.interval) || 5))
  } catch (error) {
    toast.error(getErrorMessage(error, '发起 GitHub OAuth 授权失败'))
  } finally {
    oauthStarting.value = false
  }
}

function scheduleOAuthPoll(sessionId: string, intervalSec: number) {
  if (oauthPollTimer) clearTimeout(oauthPollTimer)
  oauthPollTimer = setTimeout(() => {
    void runOAuthPoll(sessionId, intervalSec)
  }, Math.max(3, intervalSec) * 1000)
}

async function runOAuthPoll(sessionId: string, currentInterval: number) {
  if (!oauthSession.value || oauthSession.value.session_id !== sessionId) return
  try {
    const res = await pollGithubOAuth(props.api, {
      session_id: sessionId,
      gist_proxy: effectiveProxy.value,
      gist_filename: normalizeGistFilename(config.gist_filename),
      gist_id: String(config.gist_id || '').trim(),
      gist_public: Boolean(config.gist_public),
    })
    if (!oauthSession.value || oauthSession.value.session_id !== sessionId) return

    const data = res?.data
    const status = data?.status

    if (status === 'authorized') {
      cancelOAuth()
      hasSavedToken.value = true
      tokenDirty.value = false
      tokenInput.value = ''
      config.github_auth_mode = 'oauth'
      config.gist_enabled = true
      applyGistStatus(data)
      if (data?.sync_ok === false) {
        toast.warning(res?.message || 'GitHub 授权成功，但首次 Gist 同步失败')
      } else {
        toast.success(res?.message || 'GitHub OAuth 授权成功，已自动生成 Gist 订阅链接')
      }
      return
    }

    if (status === 'pending' || status === 'slow_down') {
      const nextInterval = Math.max(5, Number(data?.interval) || currentInterval)
      oauthStatusText.value =
        status === 'slow_down' ? '正在降低轮询频率，等待确认…' : '等待在 GitHub 页面输入授权码确认…'
      scheduleOAuthPoll(sessionId, nextInterval)
      return
    }

    cancelOAuth()
    toast.error(res?.message || 'GitHub OAuth 授权未完成')
  } catch (error) {
    if (!oauthSession.value || oauthSession.value.session_id !== sessionId) return
    oauthStatusText.value = '网络波动，稍后自动重试轮询…'
    scheduleOAuthPoll(sessionId, currentInterval + 2)
  }
}

async function handleCopyCodeAndOpenGitHub() {
  const session = oauthSession.value
  if (!session) return
  const copied = await copyText(session.user_code)
  window.open(session.verification_uri || 'https://github.com/login/device', '_blank', 'noopener,noreferrer')
  if (copied) {
    toast.success(`已复制授权码 ${session.user_code}，请在新打开的 GitHub 页面粘贴确认`)
  } else {
    toast.info(`请在新打开的 GitHub 页面输入授权码：${session.user_code}`)
  }
}

async function handleCopyDeviceCode() {
  if (!oauthSession.value?.user_code) return
  const ok = await copyText(oauthSession.value.user_code)
  if (ok) toast.success(`已复制授权码 ${oauthSession.value.user_code}`)
  else toast.error('复制失败，请手动选中复制')
}

async function handleVerifyToken() {
  const value = tokenDirty.value ? tokenInput.value.trim() : hasSavedToken.value ? TOKEN_KEEP_SENTINEL : ''
  if (!value) {
    toast.warning('请先输入 GitHub Personal Access Token')
    return
  }
  verifyingToken.value = true
  tokenVerifyState.status = ''
  tokenVerifyState.message = ''
  try {
    const res = await verifyGithubToken(props.api, value)
    if (res?.success) {
      hasSavedToken.value = true
      tokenDirty.value = false
      tokenInput.value = ''
      config.github_auth_mode = 'token'
      if (res.data?.login) config.github_user = res.data.login
      tokenVerifyState.status = 'ok'
      tokenVerifyState.message = res.message || `已验证：@${config.github_user}`
      toast.success(tokenVerifyState.message)
    } else {
      tokenVerifyState.status = 'error'
      tokenVerifyState.message = res?.message || 'Token 验证失败'
      toast.error(tokenVerifyState.message)
    }
  } catch (error) {
    tokenVerifyState.status = 'error'
    tokenVerifyState.message = getErrorMessage(error, 'Token 验证失败')
    toast.error(tokenVerifyState.message)
  } finally {
    verifyingToken.value = false
  }
}

async function handleLogout() {
  loggingOut.value = true
  try {
    cancelOAuth()
    const res = await logoutGithubOAuth(props.api)
    if (res?.success) {
      hasSavedToken.value = false
      tokenInput.value = ''
      tokenDirty.value = false
      config.github_user = ''
      tokenVerifyState.status = ''
      tokenVerifyState.message = ''
      applyGistStatus(res.data || null)
      toast.success(res.message || '已解除 GitHub 授权')
    } else {
      toast.error(res?.message || '解除授权失败')
    }
  } catch (error) {
    toast.error(getErrorMessage(error, '解除授权失败'))
  } finally {
    loggingOut.value = false
  }
}

async function handleSyncGist() {
  if (!canSyncGist.value) {
    toast.warning('请先完成 GitHub OAuth 授权或填写 Personal Access Token')
    return
  }
  syncingGist.value = true
  try {
    const res = await syncGist(props.api, {
      calname: String(config.calname || '').trim() || defaultConfig.calname,
      github_auth_mode: config.github_auth_mode,
      gist_enabled: config.gist_enabled,
      gist_id: String(config.gist_id || '').trim(),
      gist_filename: normalizeGistFilename(config.gist_filename),
      gist_proxy: effectiveProxy.value,
      gist_public: Boolean(config.gist_public),
      github_token: buildTokenPayloadValue(),
    })
    if (res?.data) applyGistStatus(res.data)
    if (res?.success) {
      hasSavedToken.value = true
      tokenDirty.value = false
      tokenInput.value = ''
      toast.success(res.message || '已同步到 GitHub Gist')
    } else {
      toast.error(res?.message || '同步到 GitHub Gist 失败')
    }
  } catch (error) {
    toast.error(getErrorMessage(error, '同步到 GitHub Gist 失败'))
  } finally {
    syncingGist.value = false
  }
}

async function handleCopyGistUrl() {
  if (!gistSubscribeUrl.value) {
    toast.warning('请先同步到 GitHub Gist 以生成订阅链接')
    return
  }
  const ok = await copyText(gistSubscribeUrl.value)
  if (ok) toast.success('Gist 订阅链接已复制到剪贴板')
  else toast.error('复制失败，请检查浏览器权限')
}

async function saveConfig() {
  const result = await form.value?.validate()
  if (result && !result.valid) {
    activeTab.value = 'general'
    toast.warning('请检查常规配置项')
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
  cancelOAuth()
  Object.assign(config, defaultConfig)
  selectedMirror.value = ''
  customMirrorInput.value = ''
  tokenInput.value = ''
  tokenDirty.value = true
  hasSavedToken.value = false
  tokenVerifyState.status = ''
  tokenVerifyState.message = ''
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

watch(effectiveProxy, next => {
  config.gist_proxy = next
})

watch(
  () => props.initialConfig,
  next => applyInitialConfig(next),
  { deep: true },
)

onMounted(async () => {
  emit('layout', { maxWidth: '48rem' })
  applyInitialConfig(props.initialConfig)

  const [env, status] = await Promise.all([loadSystemEnv(props.api), loadGistStatus(props.api)])
  systemEnv.loaded = true
  if (env) {
    systemEnv.available = true
    systemEnv.domain = env.domain
    systemEnv.token = env.token
  }
  applyGistStatus(status)
})

onBeforeUnmount(() => {
  clearOAuthTimers()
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
          <div class="sc-config__subtitle">追剧日程、本地与 GitHub Gist 加速 iCal 订阅</div>
        </div>
      </div>
    </div>

    <!-- 分段页签导航（对齐 NEO 分段切换规范） -->
    <div class="sc-config__tabs-bar">
      <div class="sc-segmented" role="tablist" aria-label="配置分组">
        <button
          type="button"
          role="tab"
          :aria-selected="activeTab === 'general'"
          class="sc-segmented__btn"
          :class="{ 'is-active': activeTab === 'general' }"
          @click="activeTab = 'general'"
        >
          <v-icon icon="mdi-tune" size="15" class="sc-segmented__icon" />
          <span>常规与日程</span>
        </button>
        <button
          type="button"
          role="tab"
          :aria-selected="activeTab === 'gist'"
          class="sc-segmented__btn"
          :class="{ 'is-active': activeTab === 'gist' }"
          @click="activeTab = 'gist'"
        >
          <v-icon icon="mdi-github" size="15" class="sc-segmented__icon" />
          <span>GitHub Gist 同步</span>
          <span
            v-if="config.gist_enabled && hasSavedToken"
            class="sc-tab-dot"
            title="已开启 GitHub Gist 自动同步"
          />
        </button>
      </div>
    </div>

    <!-- 主体：无框分层（L2 凹槽列表 + 1px 发丝线分区） -->
    <div class="sc-config__body">
      <v-form ref="form" @submit.prevent="saveConfig">
        <!-- Tab 1: 常规与日程 -->
        <div v-show="activeTab === 'general'">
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
            <div class="sc-config__section-label">本地 iCal 订阅地址</div>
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
                label="本地 iCal 订阅链接"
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
              <span>
                支持导入 iOS / macOS、Outlook、Google 日历；若 NAS 无公网地址，可切换至「GitHub Gist 同步」页一键生成云端加速订阅地址。
              </span>
            </div>
          </div>
        </div>

        <!-- Tab 2: GitHub Gist 同步 -->
        <div v-show="activeTab === 'gist'">
          <!-- 自动同步开关与授权方式 -->
          <div class="sc-config__section">
            <div class="sc-config__section-label">自动同步与 GitHub 认证</div>
            <div class="sc-list-group">
              <div class="sc-list-row">
                <div class="sc-list-row__meta">
                  <div class="sc-list-row__title">自动同步到 GitHub Gist</div>
                  <div class="sc-list-row__desc">订阅变动或定时刷新后自动更新 Gist，无需公网即可云端订阅</div>
                </div>
                <div class="sc-list-row__control">
                  <v-switch
                    v-model="config.gist_enabled"
                    color="primary"
                    density="compact"
                    hide-details
                    aria-label="自动同步到 GitHub Gist"
                  />
                </div>
              </div>
            </div>

            <div class="sc-auth-mode-bar">
              <div class="sc-segmented sc-segmented--stretch" role="radiogroup" aria-label="GitHub 认证方式">
                <button
                  type="button"
                  role="radio"
                  :aria-checked="config.github_auth_mode === 'oauth'"
                  class="sc-segmented__btn sc-segmented__btn--grow"
                  :class="{ 'is-active': config.github_auth_mode === 'oauth' }"
                  @click="config.github_auth_mode = 'oauth'"
                >
                  <v-icon icon="mdi-github" size="15" class="sc-segmented__icon" />
                  <span>GitHub OAuth 授权（推荐）</span>
                </button>
                <button
                  type="button"
                  role="radio"
                  :aria-checked="config.github_auth_mode === 'token'"
                  class="sc-segmented__btn sc-segmented__btn--grow"
                  :class="{ 'is-active': config.github_auth_mode === 'token' }"
                  @click="config.github_auth_mode = 'token'"
                >
                  <v-icon icon="mdi-key-outline" size="15" class="sc-segmented__icon" />
                  <span>Personal Access Token</span>
                </button>
              </div>
            </div>

            <!-- 方式 1：GitHub OAuth Device Flow -->
            <div v-if="config.github_auth_mode === 'oauth'" class="sc-auth-panel">
              <!-- 设备码授权进行中 -->
              <div v-if="oauthSession" class="sc-oauth-box">
                <div class="sc-oauth-box__head">
                  <span class="sc-oauth-box__title">在 GitHub 输入以下设备授权码</span>
                  <span class="sc-oauth-box__timer">剩余 {{ formattedCountdown }}</span>
                </div>
                <div class="sc-oauth-code-row">
                  <code class="sc-oauth-code">{{ oauthSession.user_code }}</code>
                  <v-btn
                    icon="mdi-content-copy"
                    variant="text"
                    size="small"
                    title="复制授权码"
                    @click="handleCopyDeviceCode"
                  />
                </div>
                <div class="sc-oauth-status">
                  <span class="sc-pulse-dot" />
                  <span>{{ oauthStatusText }}</span>
                </div>
                <div class="sc-oauth-actions">
                  <v-btn
                    color="primary"
                    variant="flat"
                    size="small"
                    class="text-none"
                    prepend-icon="mdi-open-in-new"
                    @click="handleCopyCodeAndOpenGitHub"
                  >
                    复制授权码并打开 GitHub
                  </v-btn>
                  <v-btn variant="text" size="small" @click="cancelOAuth">取消</v-btn>
                </div>
              </div>

              <!-- 已授权状态 -->
              <div v-else-if="hasSavedToken" class="sc-account-card">
                <div class="sc-account-card__lead">
                  <span class="sc-account-card__icon">
                    <v-icon icon="mdi-github" size="20" />
                  </span>
                  <div class="sc-account-card__meta">
                    <div class="sc-account-card__name">
                      <span>{{ config.github_user ? `@${config.github_user}` : '已连接 GitHub 账号' }}</span>
                      <span class="sc-status-pill sc-status-pill--ok">已授权</span>
                    </div>
                    <div class="sc-account-card__desc">仅申请 gist 读写权限，授权完成后自动创建并维护日历 Gist</div>
                  </div>
                </div>
                <div class="sc-account-card__actions">
                  <v-btn
                    variant="tonal"
                    size="small"
                    prepend-icon="mdi-sync"
                    :loading="oauthStarting"
                    @click="handleStartOAuth"
                  >
                    重新授权
                  </v-btn>
                  <v-btn
                    variant="text"
                    size="small"
                    prepend-icon="mdi-logout"
                    :loading="loggingOut"
                    @click="handleLogout"
                  >
                    解除
                  </v-btn>
                </div>
              </div>

              <!-- 未授权引导 -->
              <div v-else class="sc-account-card">
                <div class="sc-account-card__lead">
                  <span class="sc-account-card__icon">
                    <v-icon icon="mdi-github" size="20" />
                  </span>
                  <div class="sc-account-card__meta">
                    <div class="sc-account-card__name">连接 GitHub 账号</div>
                    <div class="sc-account-card__desc">官方 OAuth Device Flow，局域网可用，授权后一步生成订阅链接</div>
                  </div>
                </div>
                <div class="sc-account-card__actions">
                  <v-btn
                    color="primary"
                    variant="flat"
                    size="small"
                    prepend-icon="mdi-github"
                    :loading="oauthStarting"
                    @click="handleStartOAuth"
                  >
                    一键授权
                  </v-btn>
                </div>
              </div>

              <!-- 可选自定义 OAuth Client ID -->
              <div class="sc-disclosure">
                <button
                  type="button"
                  class="sc-disclosure__trigger"
                  @click="showCustomClientId = !showCustomClientId"
                >
                  <v-icon :icon="showCustomClientId ? 'mdi-chevron-down' : 'mdi-chevron-right'" size="16" />
                  <span>自定义 OAuth Client ID（可选，默认使用内置应用）</span>
                </button>
                <div v-if="showCustomClientId" class="sc-disclosure__body">
                  <v-text-field
                    v-model="config.github_oauth_client_id"
                    label="OAuth App Client ID"
                    :placeholder="`留空使用内置应用 (${gistMeta.default_oauth_client_id || 'Ov23limvKrKEoBPx3Qf3'})`"
                    hint="如需使用自建 GitHub OAuth App，请确保已在 GitHub 开启 Device Flow"
                    persistent-hint
                    variant="outlined"
                    density="compact"
                    prepend-inner-icon="mdi-identifier"
                  />
                </div>
              </div>
            </div>

            <!-- 方式 2：Personal Access Token -->
            <div v-else class="sc-auth-panel">
              <div class="sc-config__stack">
                <v-text-field
                  v-model="tokenInput"
                  :type="showPat ? 'text' : 'password'"
                  label="GitHub Personal Access Token"
                  :placeholder="
                    hasSavedToken && !tokenDirty
                      ? '已保存 Token（留空保持不变，输入新值可覆盖）'
                      : 'ghp_... 或 github_pat_...（需包含 gist 权限）'
                  "
                  variant="outlined"
                  density="compact"
                  hide-details="auto"
                  prepend-inner-icon="mdi-key-outline"
                  @update:model-value="onTokenInput"
                >
                  <template #append-inner>
                    <v-btn
                      :icon="showPat ? 'mdi-eye-off-outline' : 'mdi-eye-outline'"
                      variant="text"
                      size="x-small"
                      :title="showPat ? '隐藏 Token' : '显示 Token'"
                      @click="showPat = !showPat"
                    />
                  </template>
                </v-text-field>

                <div class="sc-token-bar">
                  <div class="sc-token-bar__actions">
                    <v-btn
                      color="primary"
                      variant="tonal"
                      size="small"
                      prepend-icon="mdi-shield-check-outline"
                      :loading="verifyingToken"
                      @click="handleVerifyToken"
                    >
                      验证并绑定
                    </v-btn>
                    <v-btn
                      variant="text"
                      size="small"
                      class="text-none"
                      prepend-icon="mdi-open-in-new"
                      :href="GITHUB_PAT_CREATE_URL"
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      快速创建 Token
                    </v-btn>
                    <v-btn
                      v-if="hasSavedToken"
                      variant="text"
                      size="small"
                      prepend-icon="mdi-logout"
                      :loading="loggingOut"
                      @click="handleLogout"
                    >
                      清除凭证
                    </v-btn>
                  </div>

                  <span
                    v-if="tokenVerifyState.message"
                    class="sc-status-pill"
                    :class="tokenVerifyState.status === 'ok' ? 'sc-status-pill--ok' : 'sc-status-pill--err'"
                  >
                    {{ tokenVerifyState.message }}
                  </span>
                  <span v-else-if="hasSavedToken && config.github_user" class="sc-status-pill sc-status-pill--ok">
                    已绑定 @{{ config.github_user }}
                  </span>
                </div>
              </div>
            </div>
          </div>

          <!-- 国内加速与一键获取订阅地址 -->
          <div class="sc-config__section sc-config__section--divided">
            <div class="sc-section-head">
              <div class="sc-config__section-label sc-config__section-label--inline">国内加速与订阅地址</div>
              <v-btn
                color="primary"
                variant="tonal"
                size="small"
                prepend-icon="mdi-cloud-upload-outline"
                :loading="syncingGist"
                :disabled="!canSyncGist"
                @click="handleSyncGist"
              >
                {{ gistSubscribeUrl ? '立即同步更新' : '立即同步并获取地址' }}
              </v-btn>
            </div>

            <div class="sc-config__stack">
              <v-select
                v-model="selectedMirror"
                :items="mirrorOptions"
                item-title="title"
                item-value="value"
                label="GitHub 中国大陆加速地址"
                variant="outlined"
                density="compact"
                hide-details="auto"
                prepend-inner-icon="mdi-speedometer"
              />

              <v-text-field
                v-if="selectedMirror === CUSTOM_MIRROR_VALUE"
                v-model="customMirrorInput"
                label="自定义加速地址前缀"
                placeholder="https://gh-proxy.org/"
                hint="自动拼接在 https://gist.githubusercontent.com/... 前，留空表示直连"
                persistent-hint
                variant="outlined"
                density="compact"
                prepend-inner-icon="mdi-earth"
              />

              <v-text-field
                :model-value="
                  gistSubscribeUrl ||
                  (canSyncGist
                    ? '点击右上角「立即同步并获取地址」自动生成 Gist 订阅链接'
                    : '完成 GitHub 授权或配置 Token 后即可一键生成订阅链接')
                "
                label="Gist iCal 订阅链接"
                variant="outlined"
                density="compact"
                hide-details="auto"
                prepend-inner-icon="mdi-link-variant"
                readonly
              >
                <template #append-inner>
                  <v-btn
                    v-if="gistHtmlUrl"
                    icon="mdi-open-in-new"
                    variant="text"
                    size="x-small"
                    title="在 GitHub 查看 Gist"
                    :href="gistHtmlUrl"
                    target="_blank"
                    rel="noopener noreferrer"
                  />
                  <v-btn
                    icon="mdi-content-copy"
                    variant="text"
                    size="x-small"
                    title="一键复制订阅链接"
                    :disabled="!gistSubscribeUrl"
                    @click="handleCopyGistUrl"
                  />
                </template>
              </v-text-field>
            </div>

            <div v-if="gistMeta.last_error" class="sc-inline-note sc-inline-note--error">
              <v-icon icon="mdi-alert-circle-outline" size="16" class="sc-inline-note__icon sc-inline-note__icon--error" />
              <span>{{ gistMeta.last_error }}</span>
            </div>

            <div v-else-if="gistMeta.last_sync_at" class="sc-sync-meta">
              <v-icon icon="mdi-cloud-check-outline" size="15" class="sc-sync-meta__icon" />
              <span>
                上次同步：{{ gistMeta.last_sync_at }} · 共 {{ gistMeta.event_count }} 条日程{{
                  effectiveProxy ? ' · 已启用国内加速' : ' · 直连 GitHub'
                }}
              </span>
            </div>

            <div class="sc-inline-note">
              <v-icon icon="mdi-information-outline" size="16" class="sc-inline-note__icon" />
              <span>
                切换下拉加速节点后订阅链接实时更新，复制即可添加到 Apple / Outlook / Google 日历；授权与写入 Gist 始终直连 GitHub 官方接口，绝不经过第三方加速站。
              </span>
            </div>
          </div>

          <!-- 高级 Gist 选项（折叠收纳） -->
          <div class="sc-config__section sc-config__section--divided">
            <button type="button" class="sc-disclosure__trigger sc-disclosure__trigger--wide" @click="showAdvancedGist = !showAdvancedGist">
              <span class="sc-disclosure__lead">
                <v-icon :icon="showAdvancedGist ? 'mdi-chevron-down' : 'mdi-chevron-right'" size="16" />
                <span>高级 Gist 选项</span>
              </span>
              <span class="sc-disclosure__summary">
                {{ normalizeGistFilename(config.gist_filename) }} · {{ config.gist_public ? '公开' : '私密' }}
              </span>
            </button>

            <div v-if="showAdvancedGist" class="sc-advanced-box">
              <div class="sc-config__grid">
                <v-text-field
                  v-model="config.gist_id"
                  label="Gist ID（留空首次自动创建）"
                  placeholder="自动生成"
                  variant="outlined"
                  density="compact"
                  hide-details="auto"
                  prepend-inner-icon="mdi-identifier"
                />
                <v-text-field
                  v-model="config.gist_filename"
                  label="Gist 文件名"
                  placeholder="calendar.ics"
                  variant="outlined"
                  density="compact"
                  hide-details="auto"
                  prepend-inner-icon="mdi-file-outline"
                />
              </div>

              <div class="sc-list-group sc-advanced-switch">
                <div class="sc-list-row">
                  <div class="sc-list-row__meta">
                    <div class="sc-list-row__title">公开 Gist</div>
                    <div class="sc-list-row__desc">默认创建私密（Secret）Gist；开启后将公开显示在 GitHub 主页</div>
                  </div>
                  <div class="sc-list-row__control">
                    <v-switch
                      v-model="config.gist_public"
                      color="primary"
                      density="compact"
                      hide-details
                      aria-label="公开 Gist"
                    />
                  </div>
                </div>
              </div>
            </div>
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

/* 顶部 NEO 分段页签栏 */
.sc-config__tabs-bar {
  display: flex;
  align-items: center;
  padding: 12px 24px 0;
}

.sc-segmented {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  padding: 3px;
  border: 1px solid var(--mp-border-subtle, rgba(var(--v-theme-on-surface), 0.08));
  border-radius: 9px;
  background-color: var(--mp-tab-groove-bg, rgba(var(--v-theme-on-surface), 0.045));
}

.sc-segmented--stretch {
  display: flex;
  inline-size: 100%;
}

.sc-segmented__btn {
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

.sc-segmented__btn--grow {
  flex: 1 1 0;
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

.sc-tab-dot {
  display: inline-block;
  block-size: 6px;
  inline-size: 6px;
  border-radius: 999px;
  background-color: rgb(var(--v-theme-success));
}

.sc-config__body {
  padding: 16px 24px 20px;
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

.sc-config__section-label--inline {
  margin-block-end: 0;
}

.sc-section-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-block-end: 10px;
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

/* GitHub 认证方式与状态面板 */
.sc-auth-mode-bar {
  margin-block-start: 12px;
}

.sc-auth-panel {
  margin-block-start: 12px;
}

.sc-account-card {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 14px;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
}

.sc-account-card__lead {
  display: flex;
  flex: 1 1 220px;
  align-items: center;
  gap: 10px;
  min-inline-size: 0;
}

.sc-account-card__icon {
  display: inline-flex;
  flex-shrink: 0;
  align-items: center;
  justify-content: center;
  block-size: 36px;
  inline-size: 36px;
  border-radius: 9px;
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.055));
  color: rgb(var(--v-theme-on-surface));
}

.sc-account-card__meta {
  min-inline-size: 0;
}

.sc-account-card__name {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  color: rgba(var(--v-theme-on-surface), 0.94);
  font-size: 13.5px;
  font-weight: 600;
  line-height: 1.35;
}

.sc-account-card__desc {
  margin-block-start: 2px;
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 12px;
  line-height: 1.4;
}

.sc-account-card__actions {
  display: flex;
  flex-shrink: 0;
  align-items: center;
  gap: 6px;
}

/* GitHub OAuth Device Flow 进行中面板 */
.sc-oauth-box {
  padding: 14px 16px;
  border-radius: 10px;
  background-color: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.035));
}

.sc-oauth-box__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.sc-oauth-box__title {
  color: rgba(var(--v-theme-on-surface), 0.9);
  font-size: 13px;
  font-weight: 600;
}

.sc-oauth-box__timer {
  padding: 2px 8px;
  border-radius: 999px;
  background-color: rgba(var(--v-theme-primary), 0.12);
  color: rgb(var(--v-theme-primary));
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  font-weight: 600;
}

.sc-oauth-code-row {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
  margin-block: 12px 10px;
  padding: 10px 14px;
  border-radius: 8px;
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.045));
}

.sc-oauth-code {
  color: rgb(var(--v-theme-on-surface));
  font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  font-size: 22px;
  font-weight: 700;
  letter-spacing: 0.16em;
  user-select: all;
}

.sc-oauth-status {
  display: flex;
  align-items: center;
  gap: 7px;
  color: rgba(var(--v-theme-on-surface), 0.62);
  font-size: 12px;
}

.sc-pulse-dot {
  display: inline-block;
  flex-shrink: 0;
  block-size: 7px;
  inline-size: 7px;
  border-radius: 999px;
  background-color: rgb(var(--v-theme-primary));
  animation: sc-pulse 1.5s ease-in-out infinite;
}

@keyframes sc-pulse {
  0%,
  100% {
    opacity: 0.35;
  }
  50% {
    opacity: 1;
  }
}

.sc-oauth-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-block-start: 12px;
}

/* PAT 操作行与状态胶囊 */
.sc-token-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.sc-token-bar__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.sc-status-pill {
  display: inline-flex;
  align-items: center;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11.5px;
  font-weight: 500;
  line-height: 1.5;
}

.sc-status-pill--ok {
  background-color: rgba(var(--v-theme-success), 0.14);
  color: rgb(var(--v-theme-success));
}

.sc-status-pill--err {
  background-color: rgba(var(--v-theme-error), 0.14);
  color: rgb(var(--v-theme-error));
}

/* 同步状态摘要行 */
.sc-sync-meta {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-block-start: 10px;
  color: rgba(var(--v-theme-on-surface), 0.62);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.sc-sync-meta__icon {
  flex-shrink: 0;
  color: rgb(var(--v-theme-success));
}

/* 折叠区 */
.sc-disclosure {
  margin-block-start: 10px;
}

.sc-disclosure__trigger {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 0;
  border: none;
  background: transparent;
  color: rgba(var(--v-theme-on-surface), 0.62);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: color 140ms ease;
}

.sc-disclosure__trigger:hover {
  color: rgb(var(--v-theme-on-surface));
}

.sc-disclosure__trigger--wide {
  display: flex;
  align-items: center;
  justify-content: space-between;
  inline-size: 100%;
}

.sc-disclosure__lead {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 12.5px;
  font-weight: 600;
}

.sc-disclosure__summary {
  color: rgba(var(--v-theme-on-surface), 0.48);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.sc-disclosure__body {
  margin-block-start: 10px;
}

.sc-advanced-box {
  margin-block-start: 12px;
}

.sc-advanced-switch {
  margin-block-start: 12px;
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

.sc-inline-note--error {
  background-color: rgba(var(--v-theme-error), 0.1);
}

.sc-inline-note__icon {
  flex-shrink: 0;
  margin-block-start: 1px;
  color: rgb(var(--v-theme-info));
}

.sc-inline-note__icon--error {
  color: rgb(var(--v-theme-error));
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

  .sc-config__tabs-bar {
    padding: 10px 16px 0;
  }

  .sc-config__body {
    padding: 14px 16px 16px;
  }

  .sc-config__footer {
    padding: 12px 16px calc(14px + env(safe-area-inset-bottom, 0px));
  }
}
</style>
