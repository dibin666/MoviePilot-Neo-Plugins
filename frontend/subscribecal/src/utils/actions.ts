import { inject } from 'vue'
import type {
  GistMirrorOption,
  GistStatus,
  GithubOAuthPollResult,
  GithubOAuthSession,
  GithubTokenVerifyResult,
  HostToast,
} from '../types'
import { PLUGIN_ID } from './calendar'

export const TOKEN_KEEP_SENTINEL = '__KEEP__'
export const CUSTOM_MIRROR_VALUE = '__custom__'
export const GITHUB_GIST_RAW_BASE = 'https://gist.githubusercontent.com'
export const GITHUB_PAT_CREATE_URL =
  'https://github.com/settings/tokens/new?scopes=gist&description=MoviePilot%20SubscribeCal'

/** 经实测支持 gist.githubusercontent.com 的中国大陆加速节点预设 */
export const DEFAULT_GITHUB_GIST_MIRRORS: GistMirrorOption[] = [
  { title: '直连 GitHub（不加速）', value: '' },
  { title: 'Tencent EdgeOne（edgeone.gh-proxy.org · 推荐）', value: 'https://edgeone.gh-proxy.org/' },
  { title: '香港直连节点（hk.gh-proxy.org）', value: 'https://hk.gh-proxy.org/' },
  { title: 'Fastly CDN（cdn.gh-proxy.org）', value: 'https://cdn.gh-proxy.org/' },
  { title: 'GH-Proxy 主站（gh-proxy.org）', value: 'https://gh-proxy.org/' },
  { title: 'GH-Proxy 全球（gh-proxy.com）', value: 'https://gh-proxy.com/' },
  { title: 'GHFast 加速（ghfast.top）', value: 'https://ghfast.top/' },
  { title: 'YYLX 加速（git.yylx.win）', value: 'https://git.yylx.win/' },
]

/** 获取主应用 Toast；宿主不支持时静默降级为控制台输出。 */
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

/** 规整 GitHub 加速地址前缀（带协议与尾部斜杠，留空表示直连）。 */
export function normalizeProxyPrefix(value?: string | null): string {
  let text = String(value ?? '').trim()
  if (!text) return ''
  if (!/^https?:\/\//i.test(text)) text = `https://${text}`
  return `${text.replace(/\/+$/, '')}/`
}

/** 规整 Gist 文件名，禁止路径穿越并确保以 .ics 结尾。 */
export function normalizeGistFilename(value?: string | null): string {
  let name = String(value ?? '')
    .trim()
    .replace(/\\/g, '/')
    .split('/')
    .pop() || ''
  name = name.replace(/[^A-Za-z0-9._\-\u4e00-\u9fff]+/g, '_').replace(/^[._]+|[._]+$/g, '')
  if (!name) return 'calendar.ics'
  if (!name.toLowerCase().endsWith('.ics')) name = `${name}.ics`
  return name
}

/** 构造不含 commit SHA 的 Gist 稳定 Raw 订阅地址（始终指向最新版本）。 */
export function buildGistRawUrl(owner?: string | null, gistId?: string | null, filename = 'calendar.ics'): string {
  const cleanOwner = String(owner ?? '').trim()
  const cleanId = String(gistId ?? '').trim()
  if (!cleanOwner || !cleanId) return ''
  const cleanFile = normalizeGistFilename(filename)
  return `${GITHUB_GIST_RAW_BASE}/${encodeURIComponent(cleanOwner)}/${encodeURIComponent(cleanId)}/raw/${encodeURIComponent(cleanFile)}`
}

/** 按加速前缀拼接最终可订阅的 Gist iCal 链接。 */
export function buildGistSubscribeUrl(rawUrl?: string | null, proxyPrefix?: string | null): string {
  const cleanRaw = String(rawUrl ?? '').trim()
  if (!cleanRaw) return ''
  const prefix = normalizeProxyPrefix(proxyPrefix)
  return prefix ? `${prefix}${cleanRaw}` : cleanRaw
}

/** 读取 GitHub Gist 同步状态与加速节点预设。 */
export async function loadGistStatus(api: any): Promise<GistStatus | null> {
  try {
    const result = await api.get(`plugin/${PLUGIN_ID}/gist/status`)
    if (!result?.success || !result.data) return null
    return result.data as GistStatus
  } catch (error) {
    console.warn('读取 GitHub Gist 状态失败', error)
    return null
  }
}

/** 立即手动同步日历到 GitHub Gist。 */
export async function syncGist(
  api: any,
  payload: Record<string, any> = {},
): Promise<{ success: boolean; message?: string; data?: GistStatus }> {
  return (await api.post(`plugin/${PLUGIN_ID}/gist/sync`, payload)) ?? { success: false, message: '请求失败' }
}

/** 校验 GitHub Personal Access Token。 */
export async function verifyGithubToken(
  api: any,
  token: string,
): Promise<{ success: boolean; message?: string; data?: GithubTokenVerifyResult }> {
  return (await api.post(`plugin/${PLUGIN_ID}/github/token/verify`, { token })) ?? { success: false, message: '请求失败' }
}

/** 发起 GitHub OAuth Device Flow 授权。 */
export async function startGithubOAuth(
  api: any,
  clientId?: string,
): Promise<{ success: boolean; message?: string; data?: GithubOAuthSession }> {
  const body = clientId ? { client_id: clientId } : {}
  return (await api.post(`plugin/${PLUGIN_ID}/github/oauth/start`, body)) ?? { success: false, message: '请求失败' }
}

/** 轮询 GitHub OAuth 授权状态。 */
export async function pollGithubOAuth(
  api: any,
  payload: Record<string, any>,
): Promise<{ success: boolean; message?: string; data?: GithubOAuthPollResult }> {
  return (await api.post(`plugin/${PLUGIN_ID}/github/oauth/poll`, payload)) ?? { success: false, message: '请求失败' }
}

/** 解除 GitHub 授权。 */
export async function logoutGithubOAuth(
  api: any,
): Promise<{ success: boolean; message?: string; data?: GistStatus }> {
  return (await api.post(`plugin/${PLUGIN_ID}/github/oauth/logout`)) ?? { success: false, message: '请求失败' }
}

/** 下载 ICS 文件。 */
export async function downloadIcs(api: any, calname = '追剧日历') {
  const content = await api.get(`plugin/${PLUGIN_ID}/download/calendar.ics`, { responseType: 'text' })
  const blob = new Blob([typeof content === 'string' ? content : String(content ?? '')], {
    type: 'text/calendar;charset=utf-8',
  })
  const url = window.URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.setAttribute('download', `${calname || '追剧日历'}.ics`)
  document.body.appendChild(link)
  link.click()
  link.remove()
  setTimeout(() => window.URL.revokeObjectURL(url), 1000)
}

/** 读取系统域名与 API 令牌（仅管理员可用）。 */
export async function loadSystemEnv(api: any): Promise<{ domain: string; token: string } | null> {
  try {
    const result = await api.get('system/env')
    if (!result?.success) return null
    return {
      domain: result.data?.APP_DOMAIN || window.location.origin,
      token: result.data?.API_TOKEN || '',
    }
  } catch (error) {
    console.warn('读取系统设置失败', error)
    return null
  }
}

/** 构造 iCal 订阅链接。 */
export function buildSubscribeUrl(domain: string, token: string): string {
  let base = (domain || window.location.origin).trim().replace(/\/+$/, '')
  if (!/^https?:\/\//i.test(base)) base = `http://${base}`
  const url = new URL(`${base}/api/v1/plugin/${PLUGIN_ID}/subscribe`)
  if (token) url.searchParams.append('apikey', token)
  return url.toString()
}

/** 复制文本，非安全上下文（HTTP）下回退到 execCommand。 */
export async function copyText(text: string): Promise<boolean> {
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
