import { inject } from 'vue'
import type {
  CachesResponse,
  HostToast,
  OptionsPayload,
  RecheckItem,
  RecordsResponse,
  RecordStatus,
  RunHistoryItem,
  SiteDiagItem,
  StatusPayload,
} from '../types'

export const PLUGIN_ID = 'IYUUAutoSeed'

/** 获取主应用 Toast；独立预览或宿主未注入时降级为控制台输出。 */
export function useHostToast(): HostToast {
  const toast = inject<HostToast | null>('moviepilot:toast', null)
  if (toast) return toast
  return {
    success: (message: string) => console.info(message),
    info: (message: string) => console.info(message),
    warning: (message: string) => console.warn(message),
    error: (message: string) => console.error(message),
  }
}

export function getErrorMessage(error: unknown, fallback = '操作失败'): string {
  if (!error) return fallback
  if (typeof error === 'string') return error
  const err = error as any
  return err?.response?.data?.message || err?.response?.data?.detail || err?.message || fallback
}

export function formatBytes(bytes?: number | null): string {
  const value = Number(bytes || 0)
  if (!value || value <= 0) return '—'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let idx = 0
  let num = value
  while (num >= 1024 && idx < units.length - 1) {
    num /= 1024
    idx += 1
  }
  return `${num >= 100 ? num.toFixed(0) : num >= 10 ? num.toFixed(1) : num.toFixed(2)} ${units[idx]}`
}

export function formatDuration(seconds?: number | null): string {
  const sec = Number(seconds || 0)
  if (!sec || sec < 0) return '< 1s'
  if (sec < 60) return `${sec.toFixed(1)}s`
  const mins = Math.floor(sec / 60)
  const rem = Math.round(sec % 60)
  if (mins < 60) return `${mins}m ${rem}s`
  const hrs = Math.floor(mins / 60)
  return `${hrs}h ${mins % 60}m`
}

export function formatShortTime(ts?: string | null): string {
  if (!ts) return '—'
  const text = String(ts).trim()
  if (text.length >= 16) return text.slice(5, 16)
  return text
}

export function shortHash(hash?: string | null): string {
  const text = String(hash || '').trim()
  if (text.length <= 12) return text || '—'
  return `${text.slice(0, 8)}…${text.slice(-4)}`
}

export function downloaderTypeLabel(type?: string | null): string {
  const norm = String(type || '').toLowerCase()
  if (norm === 'qbittorrent') return 'qB'
  if (norm === 'transmission') return 'TR'
  if (norm === 'rtorrent') return 'rT'
  return norm ? norm.toUpperCase() : 'DL'
}

export function statusMeta(status: RecordStatus | string): {
  label: string
  tone: 'success' | 'warning' | 'error' | 'info' | 'neutral'
  icon: string
} {
  switch (status) {
    case 'success':
      return { label: '辅种成功', tone: 'success', icon: 'mdi-check-circle-outline' }
    case 'fail_retry':
      return { label: '失败待重试', tone: 'warning', icon: 'mdi-clock-outline' }
    case 'fail_dead':
      return { label: '判定失效', tone: 'error', icon: 'mdi-close-circle-outline' }
    case 'fail_credential':
      return { label: '凭据/权限异常', tone: 'error', icon: 'mdi-key-outline' }
    case 'fail_downloader':
      return { label: '下载器注入失败', tone: 'error', icon: 'mdi-server-network-off' }
    case 'fail_temp':
      return { label: '暂态失败', tone: 'warning', icon: 'mdi-alert-outline' }
    default:
      return { label: status || '未知', tone: 'neutral', icon: 'mdi-information-outline' }
  }
}

export function recheckStateMeta(state?: string | null): {
  label: string
  tone: 'success' | 'info' | 'warning' | 'neutral'
} {
  switch (state) {
    case 'seeding':
      return { label: '已做种', tone: 'success' }
    case 'rechecking':
      return { label: '校验中', tone: 'info' }
    case 'queued':
      return { label: '待校验轮询', tone: 'info' }
    case 'paused_manual':
      return { label: '跳过校验(暂停)', tone: 'warning' }
    default:
      return { label: '已注入', tone: 'neutral' }
  }
}

export function errorStageLabel(stage?: string | null): string {
  switch (stage) {
    case 'link':
      return '取种链接解析'
    case 'download_torrent':
      return '站点下载种子'
    case 'hash_mismatch':
      return '种子 Hash 校验'
    case 'downloader_add':
      return '下载器注入'
    case 'site_down':
      return '站点连通性预检'
    case 'credential':
      return '站点凭据鉴权'
    default:
      return stage || '取种阶段'
  }
}

export function triggerLabel(trigger?: string | null): string {
  if (trigger === 'manual') return '手动触发'
  if (trigger === 'onlyonce') return '保存即跑'
  if (trigger === 'cron') return '定时调度'
  return trigger || '定时调度'
}

export function runStatusMeta(status?: string | null): {
  label: string
  tone: 'success' | 'warning' | 'error' | 'neutral'
} {
  switch (status) {
    case 'completed':
      return { label: '完成', tone: 'success' }
    case 'aborted':
      return { label: '中止', tone: 'warning' }
    case 'stopped':
      return { label: '手动停止', tone: 'neutral' }
    case 'error':
      return { label: '异常', tone: 'error' }
    default:
      return { label: '未知', tone: 'neutral' }
  }
}

export function siteHealthMeta(health?: string | null): {
  tone: 'success' | 'warning' | 'error' | 'info' | 'neutral'
  icon: string
} {
  switch (health) {
    case 'ok':
      return { tone: 'success', icon: 'mdi-web-check' }
    case 'credential':
      return { tone: 'error', icon: 'mdi-key-outline' }
    case 'held':
      return { tone: 'error', icon: 'mdi-shield-alert-outline' }
    case 'down':
      return { tone: 'error', icon: 'mdi-alert-circle-outline' }
    case 'rate_limited':
      return { tone: 'warning', icon: 'mdi-timer-sand' }
    default:
      return { tone: 'neutral', icon: 'mdi-web' }
  }
}

export async function copyText(text: string): Promise<boolean> {
  if (!text) return false
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // 回退到 execCommand
  }
  const textarea = document.createElement('textarea')
  textarea.value = text
  textarea.setAttribute('readonly', '')
  textarea.style.position = 'fixed'
  textarea.style.opacity = '0'
  document.body.appendChild(textarea)
  textarea.select()
  let ok = false
  try {
    ok = document.execCommand('copy')
  } catch {
    ok = false
  }
  textarea.remove()
  return ok
}

// ------------------------------------------------------------------ //
// API 请求封装
// ------------------------------------------------------------------ //

export async function fetchStatus(api: any): Promise<StatusPayload | null> {
  const res = await api.get(`plugin/${PLUGIN_ID}/status`)
  return res?.success ? (res.data as StatusPayload) : null
}

export async function fetchRecords(
  api: any,
  params: { status?: string; downloader?: string; site?: string; keyword?: string; page?: number; page_size?: number },
): Promise<RecordsResponse | null> {
  const res = await api.get(`plugin/${PLUGIN_ID}/records`, { params })
  return res?.success ? (res.data as RecordsResponse) : null
}

export async function clearRecords(
  api: any,
  scope: 'all' | 'failed' | 'success' = 'all',
): Promise<{ success: boolean; message?: string }> {
  return (await api.post(`plugin/${PLUGIN_ID}/records/clear`, { scope })) ?? { success: false, message: '请求失败' }
}

export async function fetchRuns(api: any, limit = 30): Promise<RunHistoryItem[]> {
  const res = await api.get(`plugin/${PLUGIN_ID}/runs`, { params: { limit } })
  return res?.success && Array.isArray(res.data?.items) ? (res.data.items as RunHistoryItem[]) : []
}

export async function fetchSites(api: any): Promise<SiteDiagItem[]> {
  const res = await api.get(`plugin/${PLUGIN_ID}/sites`)
  return res?.success && Array.isArray(res.data?.items) ? (res.data.items as SiteDiagItem[]) : []
}

export async function fetchRecheck(api: any): Promise<{ items: RecheckItem[]; total: number; recheck_running: boolean }> {
  const res = await api.get(`plugin/${PLUGIN_ID}/recheck`)
  if (res?.success && res.data) {
    return {
      items: Array.isArray(res.data.items) ? res.data.items : [],
      total: Number(res.data.total || 0),
      recheck_running: Boolean(res.data.recheck_running),
    }
  }
  return { items: [], total: 0, recheck_running: false }
}

export async function triggerRecheck(api: any): Promise<{ success: boolean; message?: string; data?: any }> {
  return (await api.post(`plugin/${PLUGIN_ID}/recheck`)) ?? { success: false, message: '请求失败' }
}

export async function fetchCaches(
  api: any,
  params: { cache_type?: string; keyword?: string; page?: number; page_size?: number },
): Promise<CachesResponse | null> {
  const res = await api.get(`plugin/${PLUGIN_ID}/caches`, { params })
  return res?.success ? (res.data as CachesResponse) : null
}

export async function clearCache(
  api: any,
  payload: { scope?: string; info_hash?: string },
): Promise<{ success: boolean; message?: string; data?: any }> {
  return (await api.post(`plugin/${PLUGIN_ID}/cache/clear`, payload)) ?? { success: false, message: '请求失败' }
}

export async function fetchOptions(api: any): Promise<OptionsPayload> {
  try {
    const res = await api.get(`plugin/${PLUGIN_ID}/options`)
    if (res?.success && res.data) {
      return {
        downloaders: Array.isArray(res.data.downloaders) ? res.data.downloaders : [],
        sites: Array.isArray(res.data.sites) ? res.data.sites : [],
      }
    }
  } catch (err) {
    console.warn('获取配置选项失败', err)
  }
  return { downloaders: [], sites: [] }
}

export async function triggerRun(
  api: any,
  clearCacheFlag = false,
): Promise<{ success: boolean; message?: string }> {
  return (
    (await api.post(`plugin/${PLUGIN_ID}/run`, { clear_cache: clearCacheFlag })) ?? {
      success: false,
      message: '请求失败',
    }
  )
}

export async function triggerStop(api: any): Promise<{ success: boolean; message?: string }> {
  return (await api.post(`plugin/${PLUGIN_ID}/stop`)) ?? { success: false, message: '请求失败' }
}

export async function unholdSite(
  api: any,
  domain = '',
): Promise<{ success: boolean; message?: string }> {
  return (await api.post(`plugin/${PLUGIN_ID}/site/unhold`, { domain })) ?? { success: false, message: '请求失败' }
}

export async function testSite(
  api: any,
  payload: { domain?: string; url?: string },
): Promise<{ success: boolean; message?: string; data?: any }> {
  return (await api.post(`plugin/${PLUGIN_ID}/site/test`, payload)) ?? { success: false, message: '请求失败' }
}

export async function testIyuuToken(
  api: any,
  token = '',
): Promise<{ success: boolean; message?: string; data?: { iyuu_sites: number; matched_sites: number; local_sites: number } }> {
  return (await api.post(`plugin/${PLUGIN_ID}/iyuu/test`, { token })) ?? { success: false, message: '请求失败' }
}
