<template>
  <v-app :theme="dark ? 'dark' : 'light'">
    <v-app-bar flat class="preview-bar">
      <v-app-bar-title class="text-subtitle-1 font-weight-semibold">IYUU自动辅种 · MoviePilot NEO 预览</v-app-bar-title>
      <v-btn size="small" variant="tonal" class="me-2" @click="toggleMockRunning">
        {{ mockRunning ? '切换为空闲态' : '模拟辅种运行中' }}
      </v-btn>
      <v-btn
        :icon="dark ? 'mdi-weather-sunny' : 'mdi-weather-night'"
        variant="text"
        size="small"
        @click="dark = !dark"
      />
    </v-app-bar>

    <v-main class="preview-main">
      <div class="preview-shell">
        <v-tabs v-model="activeTab" color="primary" density="compact" show-arrows class="mb-4">
          <v-tab value="apppage">侧栏工作台</v-tab>
          <v-tab value="dashboard">仪表盘</v-tab>
          <v-tab value="config">配置弹窗</v-tab>
          <v-tab value="page">详情弹窗</v-tab>
        </v-tabs>

        <v-window v-model="activeTab">
          <v-window-item value="apppage">
            <AppPage :api="mockApi" />
          </v-window-item>
          <v-window-item value="dashboard">
            <div style="max-width: 760px">
              <Dashboard :api="mockApi" :config="dashboardConfig" :allow-refresh="true" />
            </div>
          </v-window-item>
          <v-window-item value="config">
            <v-card class="preview-dialog-card" style="max-width: 50rem">
              <v-btn icon="mdi-close" variant="text" size="small" class="preview-host-close" @click="log('close')" />
              <Config :api="mockApi" :initial-config="mockConfig" @save="onSave" @close="log('close')" @switch="activeTab = 'page'" />
            </v-card>
          </v-window-item>
          <v-window-item value="page">
            <v-card class="preview-dialog-card" style="max-width: 78rem">
              <div class="preview-data-header">
                <div class="d-flex align-center ga-2">
                  <v-icon icon="mdi-seed-outline" size="20" color="primary" />
                  <span class="text-subtitle-1 font-weight-semibold">IYUU自动辅种</span>
                </div>
                <div class="d-flex align-center ga-2">
                  <v-btn size="small" variant="outlined" prepend-icon="mdi-cog-outline" @click="activeTab = 'config'">
                    切换配置
                  </v-btn>
                  <v-btn icon="mdi-close" variant="text" size="small" @click="log('close')" />
                </div>
              </div>
              <div style="padding: 20px 26px">
                <Page :api="mockApi" @close="log('close')" @switch="activeTab = 'config'" />
              </div>
            </v-card>
          </v-window-item>
        </v-window>
      </div>
    </v-main>

    <v-snackbar v-model="snackbar.show" :color="snackbar.color" location="bottom end" timeout="2800">
      {{ snackbar.text }}
    </v-snackbar>
  </v-app>
</template>

<script setup>
import { provide, reactive, ref, watchEffect } from 'vue'
import AppPage from './components/AppPage.vue'
import Config from './components/Config.vue'
import Dashboard from './components/Dashboard.vue'
import Page from './components/Page.vue'

const activeTab = ref('apppage')
const dark = ref(true)
const mockRunning = ref(false)

const snackbar = reactive({ show: false, color: 'primary', text: '' })

function showToast(text, color) {
  snackbar.text = text
  snackbar.color = color
  snackbar.show = true
}

provide('moviepilot:toast', {
  success: msg => showToast(msg, 'success'),
  info: msg => showToast(msg, 'info'),
  warning: msg => showToast(msg, 'warning'),
  error: msg => showToast(msg, 'error'),
})

watchEffect(() => {
  document.documentElement.setAttribute('data-theme', dark.value ? 'dark' : 'light')
})

const mockRecords = reactive([
  {
    id: 'rec-1',
    run_id: 'run_1733836800_a1b2c3',
    timestamp: '2026-12-10 21:48:12',
    status: 'success',
    torrent_name: 'Frieren.Beyond.Journeys.End.S01.2023.2160p.BDRemux.HEVC.FLAC-CTRLHD',
    source_hash: 'a1b2c3d4e5f60718293a4b5c6d7e8f9011223344',
    target_hash: 'b2c3d4e5f60718293a4b5c6d7e8f901122334455',
    actual_hash: 'b2c3d4e5f60718293a4b5c6d7e8f901122334455',
    site_name: 'M-Team',
    site_domain: 'm-team.cc',
    site_id: 1,
    torrent_id: 948271,
    details_url: 'https://kp.m-team.cc/detail/948271',
    source_downloader: 'qB-主库',
    target_downloader: 'qB-辅种机',
    downloader_type: 'qbittorrent',
    save_path: '/media/anime/Frieren (2023)/Season 1',
    category: '动漫',
    tags: ['已整理', '辅种', 'M-Team'],
    size_bytes: 128450912256,
    skip_verify: false,
    auto_start: false,
    recheck_state: 'seeding',
    error_stage: '',
    error_code: null,
    error_brief: '',
    error_reason: '',
    error_detail: '',
    masked_url: '',
    retry_tries: 0,
    retry_max: 0,
  },
  {
    id: 'rec-2',
    run_id: 'run_1733836800_a1b2c3',
    timestamp: '2026-12-10 21:47:50',
    status: 'success',
    torrent_name: 'Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DV.HDR10+.TrueHD.7.1.Atmos-CiNEPHiLES',
    source_hash: 'c3d4e5f60718293a4b5c6d7e8f90112233445566',
    target_hash: 'd4e5f60718293a4b5c6d7e8f9011223344556677',
    actual_hash: 'e5f60718293a4b5c6d7e8f901122334455667788',
    repacked: true,
    site_name: 'Audiences',
    site_domain: 'audiences.me',
    site_id: 92,
    torrent_id: 412038,
    details_url: 'https://audiences.me/details.php?id=412038&hit=1',
    source_downloader: 'qB-主库',
    target_downloader: 'qB-辅种机',
    downloader_type: 'qbittorrent',
    save_path: '/media/movies/Dune Part Two (2024)',
    category: '电影',
    tags: ['已整理', '辅种', 'Audiences'],
    size_bytes: 82463372083,
    skip_verify: false,
    auto_start: false,
    recheck_state: 'rechecking',
    error_stage: '',
    error_code: null,
    error_brief: '',
    error_reason: '',
    error_detail: '',
    masked_url: '',
    retry_tries: 0,
    retry_max: 0,
  },
  {
    id: 'rec-3',
    run_id: 'run_1733836800_a1b2c3',
    timestamp: '2026-12-10 21:47:19',
    status: 'fail_retry',
    torrent_name: 'Oppenheimer.2023.2160p.UHD.BluRay.x265.10bit.HDR.DTS-HD.MA.5.1-WiKi',
    source_hash: '11223344556677889900aabbccddeeff11223344',
    target_hash: '223344556677889900aabbccddeeff1122334455',
    actual_hash: '',
    site_name: 'HDHome',
    site_domain: 'hdhome.org',
    site_id: 14,
    torrent_id: 583920,
    details_url: 'https://hdhome.org/details.php?id=583920&hit=1',
    source_downloader: 'qB-主库',
    target_downloader: 'qB-辅种机',
    downloader_type: 'qbittorrent',
    save_path: '/media/movies/Oppenheimer (2023)',
    category: '电影',
    tags: [],
    size_bytes: 34896609280,
    skip_verify: false,
    auto_start: false,
    recheck_state: '',
    error_stage: 'download_torrent',
    error_code: 404,
    error_brief: 'HTTP 404',
    error_reason: '下载种子失败，状态码：404',
    error_detail: 'HTTP 404 text/html「错误：该种子不存在或已被管理员删除」',
    masked_url: '/download.php?id=583920&passkey=<masked>',
    retry_tries: 1,
    retry_max: 3,
  },
  {
    id: 'rec-4',
    run_id: 'run_1733836800_a1b2c3',
    timestamp: '2026-12-10 21:46:41',
    status: 'fail_credential',
    torrent_name: 'Three-Body.2023.S01.2160p.WEB-DL.H265.DDP5.1-HHWEB',
    source_hash: '3344556677889900aabbccddeeff112233445566',
    target_hash: '44556677889900aabbccddeeff11223344556677',
    actual_hash: '',
    site_name: 'HDChina',
    site_domain: 'hdchina.org',
    site_id: 4,
    torrent_id: 309112,
    details_url: 'https://hdchina.org/details.php?id=309112&hit=1',
    source_downloader: 'TR-保种',
    target_downloader: 'qB-辅种机',
    downloader_type: 'qbittorrent',
    save_path: '/media/tv/Three-Body (2023)',
    category: '剧集',
    tags: [],
    size_bytes: 91268055040,
    skip_verify: false,
    auto_start: false,
    recheck_state: '',
    error_stage: 'download_torrent',
    error_code: 403,
    error_brief: 'HTTP 403',
    error_reason: '下载种子失败，状态码：403',
    error_detail: 'HTTP 403 text/html「Cloudflare 人机校验拦截」',
    masked_url: '/download.php?id=309112&hash=<masked>',
    retry_tries: 0,
    retry_max: 0,
  },
  {
    id: 'rec-5',
    run_id: 'run_1733815200_d4e5f6',
    timestamp: '2026-12-10 15:42:05',
    status: 'fail_dead',
    torrent_name: 'Interstellar.2014.IMAX.2160p.BluRay.REMUX.HEVC.DTS-HD.MA.5.1-FGT',
    source_hash: '556677889900aabbccddeeff1122334455667788',
    target_hash: '6677889900aabbccddeeff112233445566778899',
    actual_hash: '',
    site_name: 'CHDBits',
    site_domain: 'chdbits.co',
    site_id: 6,
    torrent_id: 192831,
    details_url: 'https://chdbits.co/details.php?id=192831&hit=1',
    source_downloader: 'qB-主库',
    target_downloader: 'qB-辅种机',
    downloader_type: 'qbittorrent',
    save_path: '/media/movies/Interstellar (2014)',
    category: '电影',
    tags: [],
    size_bytes: 71940702208,
    skip_verify: false,
    auto_start: false,
    recheck_state: '',
    error_stage: 'download_torrent',
    error_code: 410,
    error_brief: 'HTTP 410',
    error_reason: '下载种子失败，状态码：410',
    error_detail: '连续 3/3 次取种失败，站点可正常访问，已判定失效',
    masked_url: '/download.php?id=192831',
    retry_tries: 3,
    retry_max: 3,
  },
])

const mockSites = reactive([
  {
    id: 1,
    name: 'M-Team',
    domain: 'm-team.cc',
    url: 'https://kp.m-team.cc/',
    custom: false,
    enabled_for_seed: true,
    iyuu_matched: true,
    iyuu_sid: 1,
    health: 'ok',
    health_label: '正常',
    probe_note: '连接成功（API v2）',
    round_requests: 18,
    round_limit: 100,
    fail_streak: 0,
    fail_rounds: 0,
    hold_remaining_rounds: 0,
    cooldown_remaining_sec: 0,
    total_success: 42,
    total_fail: 0,
    last_success_at: '2026-12-10 21:48:12',
    last_fail_at: '',
    last_error: '',
  },
  {
    id: 2,
    name: 'HDChina',
    domain: 'hdchina.org',
    url: 'https://hdchina.org/',
    custom: false,
    enabled_for_seed: true,
    iyuu_matched: true,
    iyuu_sid: 4,
    health: 'credential',
    health_label: '本轮凭据/权限被拒',
    probe_note: 'HTTP 403 Forbidden',
    round_requests: 2,
    round_limit: 100,
    fail_streak: 1,
    fail_rounds: 1,
    hold_remaining_rounds: 0,
    cooldown_remaining_sec: 0,
    total_success: 8,
    total_fail: 3,
    last_success_at: '2026-12-09 09:12:00',
    last_fail_at: '2026-12-10 21:46:41',
    last_error: 'HTTP 403 取种被拒（Cloudflare 人机校验拦截）',
  },
  {
    id: 3,
    name: 'Audiences',
    domain: 'audiences.me',
    url: 'https://audiences.me/',
    custom: false,
    enabled_for_seed: true,
    iyuu_matched: true,
    iyuu_sid: 92,
    health: 'ok',
    health_label: '正常',
    probe_note: '连接正常',
    round_requests: 9,
    round_limit: 100,
    fail_streak: 0,
    fail_rounds: 0,
    hold_remaining_rounds: 0,
    cooldown_remaining_sec: 0,
    total_success: 19,
    total_fail: 1,
    last_success_at: '2026-12-10 21:47:50',
    last_fail_at: '',
    last_error: '',
  },
  {
    id: 4,
    name: 'HDHome',
    domain: 'hdhome.org',
    url: 'https://hdhome.org/',
    custom: false,
    enabled_for_seed: true,
    iyuu_matched: true,
    iyuu_sid: 14,
    health: 'held',
    health_label: '熔断中（跳过剩余 2 轮）',
    probe_note: '连接超时',
    round_requests: 0,
    round_limit: 100,
    fail_streak: 0,
    fail_rounds: 4,
    hold_remaining_rounds: 2,
    cooldown_remaining_sec: 0,
    total_success: 5,
    total_fail: 11,
    last_success_at: '2026-12-08 18:00:00',
    last_fail_at: '2026-12-10 21:47:19',
    last_error: 'HTTP 404 该种子不存在',
  },
])

const mockRuns = reactive([
  {
    run_id: 'run_1733836800_a1b2c3',
    round_seq: 18,
    trigger: 'cron',
    status: 'completed',
    started_at: '2026-12-10 21:45:00',
    finished_at: '2026-12-10 21:48:32',
    duration_sec: 212.4,
    abort_reason: '',
    abort_message: '',
    iyuu_soft_fails: 0,
    counts: { scanned: 642, eligible: 580, total: 96, realtotal: 81, success: 12, exist: 64, fail: 3, cached: 2, dead: 1, skipped: 9 },
    downloaders: [
      { name: 'qB-主库', type: 'qbittorrent', target_downloader: 'qB-辅种机', scanned: 420, eligible: 390, success: 9, exist: 46, fail: 2, skipped: 6 },
      { name: 'TR-保种', type: 'transmission', target_downloader: 'qB-辅种机', scanned: 222, eligible: 190, success: 3, exist: 18, fail: 1, skipped: 3 },
    ],
    skip_reasons: { 等待重试: 5, 站点不可用: 4 },
    site_fail_counts: { HDHome: 2, HDChina: 1 },
    failure_reasons: [{ reason: 'HTTP 404', site: 'HDHome' }, { reason: 'HTTP 403', site: 'HDChina' }],
    precheck_down: [],
    credential_sites: ['HDChina'],
    hold_notices: ['hdhome.org（连续 4 轮，跳过后续 2 轮）'],
  },
])

function toggleMockRunning() {
  mockRunning.value = !mockRunning.value
}

function buildMockStatus() {
  return {
    enabled: true,
    configured: true,
    has_token: true,
    cron: '0 */6 * * *',
    next_run_time: '2026-12-11 00:00:00',
    round_seq: 18,
    split_mode: true,
    auto_downloader: 'qB-辅种机',
    policy: {
      skipverify: false,
      auto_start: false,
      auto_category: true,
      reuse_save_path: true,
      addhosttotag: true,
      labelsafterseed: '已整理,辅种',
      categoryafterseed: '辅种',
      size_gb: 1,
    },
    running: mockRunning.value,
    recheck_running: false,
    recheck_pending: 2,
    live: {
      running: mockRunning.value,
      phase: mockRunning.value ? 'seeding' : 'idle',
      phase_label: mockRunning.value ? '正在向 qB-辅种机 注入辅种' : '空闲',
      trigger: 'manual',
      run_id: 'run_live_demo',
      started_at: '2026-12-10 22:20:00',
      current_downloader: 'qB-主库',
      target_downloader: 'qB-辅种机',
      scanned_torrents: 420,
      eligible_torrents: 390,
      processed_batches: 1,
      total_batches: 2,
      message: '',
      counts: { total: 48, realtotal: 40, success: 5, exist: 31, fail: 1, cached: 1, dead: 0, skipped: 3 },
    },
    latest_run: mockRuns[0],
    recent_summary: {
      total: mockRecords.length,
      success: mockRecords.filter(r => r.status === 'success').length,
      fail: mockRecords.filter(r => r.status !== 'success').length,
    },
    recent_records: mockRecords.slice(0, 6),
    downloaders: [
      { name: 'qB-主库', type: 'qbittorrent', active: true, is_source: true, is_target: false, is_split_target: false, recheck_pending: 0, last_scanned: 420, last_eligible: 390, last_success: 9, last_exist: 46, last_fail: 2, recent_injected: 0, recent_failed: 0 },
      { name: 'TR-保种', type: 'transmission', active: true, is_source: true, is_target: false, is_split_target: false, recheck_pending: 0, last_scanned: 222, last_eligible: 190, last_success: 3, last_exist: 18, last_fail: 1, recent_injected: 0, recent_failed: 0 },
      { name: 'qB-辅种机', type: 'qbittorrent', active: true, is_source: false, is_target: true, is_split_target: true, recheck_pending: 2, last_scanned: 0, last_eligible: 0, last_success: 12, last_exist: 0, last_fail: 0, recent_injected: 2, recent_failed: 3 },
    ],
    cache_counts: { success: 128, retry: 4, dead: 7, temp_error: 2, total: 141 },
    site_summary: { total: mockSites.length, enabled: 4, ok: 2, warning: 2 },
  }
}

const mockApi = {
  get: async (url, options = {}) => {
    const params = options.params || {}
    if (url.endsWith('/status')) return { success: true, data: buildMockStatus() }
    if (url.endsWith('/records')) {
      let items = [...mockRecords]
      if (params.downloader) items = items.filter(r => r.target_downloader === params.downloader || r.source_downloader === params.downloader)
      if (params.site) items = items.filter(r => r.site_name === params.site)
      if (params.keyword) {
        const kw = String(params.keyword).toLowerCase()
        items = items.filter(r => `${r.torrent_name} ${r.target_hash} ${r.site_name} ${r.error_reason}`.toLowerCase().includes(kw))
      }
      const counts = {
        all: items.length,
        success: items.filter(r => r.status === 'success').length,
        failed: items.filter(r => r.status !== 'success').length,
        fail_retry: items.filter(r => r.status === 'fail_retry').length,
        fail_dead: items.filter(r => r.status === 'fail_dead').length,
        fail_temp: items.filter(r => ['fail_temp', 'fail_downloader', 'fail_credential'].includes(r.status)).length,
      }
      if (params.status === 'success') items = items.filter(r => r.status === 'success')
      else if (params.status === 'failed') items = items.filter(r => r.status !== 'success')
      else if (params.status && params.status !== 'all') items = items.filter(r => r.status === params.status)
      return {
        success: true,
        data: {
          items,
          total: items.length,
          page: 1,
          page_size: 25,
          counts,
          filters: { downloaders: ['qB-辅种机', 'qB-主库', 'TR-保种'], sites: ['M-Team', 'Audiences', 'HDHome', 'HDChina', 'CHDBits'] },
        },
      }
    }
    if (url.endsWith('/recheck')) {
      return {
        success: true,
        data: {
          total: 2,
          recheck_running: false,
          items: [
            { downloader: 'qB-辅种机', downloader_type: 'qbittorrent', downloader_active: true, hash: 'e5f60718293a4b5c6d7e8f901122334455667788', name: 'Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX', site_name: 'Audiences', save_path: '/media/movies/Dune Part Two (2024)', size_bytes: 82463372083, state: 'checkingUP', progress: 64.5, can_seeding: false, is_seeding: false, auto_rechecked: false },
            { downloader: 'qB-辅种机', downloader_type: 'qbittorrent', downloader_active: true, hash: '77889900aabbccddeeff11223344556677889900', name: 'Arcane.S02.2024.2160p.NF.WEB-DL.DV.DDP5.1', site_name: 'M-Team', save_path: '/media/tv/Arcane (2021)', size_bytes: 41200120000, state: 'pausedUP', progress: 100, can_seeding: true, is_seeding: true, auto_rechecked: true },
          ],
        },
      }
    }
    if (url.endsWith('/sites')) return { success: true, data: { items: mockSites, total: mockSites.length } }
    if (url.endsWith('/runs')) return { success: true, data: { items: mockRuns, total: mockRuns.length } }
    if (url.endsWith('/caches')) {
      const bucket = params.cache_type || 'retry'
      const rows = [
        { hash: '223344556677889900aabbccddeeff1122334455', bucket: 'retry', tries: 1, max: 3, last_at: '2026-12-10 21:47:19', next_retry_at: '2026-12-11 03:47:19', torrent_name: 'Oppenheimer.2023.2160p.UHD.BluRay', site_name: 'HDHome', target_downloader: 'qB-辅种机', error_brief: 'HTTP 404', error_reason: '下载种子失败，状态码：404', details_url: '' },
        { hash: '6677889900aabbccddeeff112233445566778899', bucket: 'dead', tries: 3, max: 3, last_at: '2026-12-10 15:42:05', next_retry_at: '', torrent_name: 'Interstellar.2014.IMAX.2160p.BluRay.REMUX', site_name: 'CHDBits', target_downloader: 'qB-辅种机', error_brief: 'HTTP 410', error_reason: '下载种子失败，状态码：410', details_url: '' },
        { hash: 'b2c3d4e5f60718293a4b5c6d7e8f901122334455', bucket: 'success', tries: 0, max: 0, last_at: '2026-12-10 21:48:12', next_retry_at: '', torrent_name: 'Frieren.Beyond.Journeys.End.S01.2023', site_name: 'M-Team', target_downloader: 'qB-辅种机', error_brief: '', error_reason: '', details_url: '' },
      ].filter(r => r.bucket === bucket)
      return { success: true, data: { counts: { success: 128, retry: 4, dead: 7, temp_error: 2, total: 141 }, items: rows, total: rows.length, page: 1, page_size: 25 } }
    }
    if (url.endsWith('/options')) {
      return {
        success: true,
        data: {
          downloaders: [
            { title: 'qB-主库', value: 'qB-主库', type: 'qbittorrent', active: true },
            { title: 'TR-保种', value: 'TR-保种', type: 'transmission', active: true },
            { title: 'qB-辅种机', value: 'qB-辅种机', type: 'qbittorrent', active: true },
          ],
          sites: mockSites.map(s => ({ title: s.name, value: s.id, domain: s.domain, custom: false })),
        },
      }
    }
    return { success: true, data: {} }
  },
  post: async (url, body = {}) => {
    if (url.endsWith('/iyuu/test')) {
      return { success: true, message: '连接成功！IYUU 支持 112 个站点，匹配本机 4/4 个站点', data: { iyuu_sites: 112, matched_sites: 4, local_sites: 4 } }
    }
    if (url.endsWith('/run')) {
      mockRunning.value = true
      return { success: true, message: body.clear_cache ? '已清空缓存并启动辅种任务' : '已启动 IYUU 自动辅种任务' }
    }
    if (url.endsWith('/stop')) {
      mockRunning.value = false
      return { success: true, message: '已发送停止信号' }
    }
    return { success: true, message: '操作成功（本地预览）', data: {} }
  },
}

const mockConfig = ref({
  enabled: true,
  notify: true,
  onlyonce: false,
  clearcache: false,
  sidebar_nav: true,
  token: 'IYUU_DEMO_TOKEN_123456',
  cron: '0 */6 * * *',
  downloaders: ['qB-主库', 'TR-保种'],
  auto_downloader: 'qB-辅种机',
  sites: [1, 2, 3, 4],
  size: '1',
  nolabels: '不辅种,刷流',
  nopaths: '/downloads/temp',
  labelsafterseed: '已整理,辅种',
  categoryafterseed: '辅种',
  addhosttotag: true,
  skipverify: false,
  auto_start: false,
  auto_category: true,
  reuse_save_path: true,
  dashboard_size: 6,
  max_records: 500,
})

const dashboardConfig = {
  id: 'IYUUAutoSeed',
  name: 'IYUU自动辅种',
  attrs: { title: 'IYUU自动辅种', border: true, refresh: 60 },
}

function log(message) {
  console.log(message)
}

function onSave(config) {
  mockConfig.value = { ...mockConfig.value, ...config }
  showToast('配置已保存（本地预览）', 'success')
}
</script>

<style>
html[data-theme='dark'] {
  --mp-shell-bg: #0d0e11;
  --mp-canvas-bg: #131418;
  --mp-elevated-bg: #212329;
  --mp-border-subtle: rgba(255, 255, 255, 0.07);
  --mp-border-card: rgba(255, 255, 255, 0.09);
  --mp-border-hover: rgba(255, 255, 255, 0.16);
  --mp-tab-groove-bg: rgba(0, 0, 0, 0.3);
  --mp-tab-active-bg: #24262d;
  --mp-tab-active-border: rgba(255, 255, 255, 0.1);
  --mp-tab-active-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.075), 0 2px 6px rgba(0, 0, 0, 0.38);
  --mp-surface-recessed: rgba(255, 255, 255, 0.03);
  --mp-hairline: rgba(255, 255, 255, 0.065);
  --mp-tile-bg: rgba(255, 255, 255, 0.035);
  --mp-tile-hover-bg: rgba(255, 255, 255, 0.068);
  --mp-tile-selected-bg: rgba(139, 124, 246, 0.14);
  --mp-tile-selected-border: rgba(139, 124, 246, 0.42);
  --app-surface-radius: 12px;
  --app-surface-border: 1px solid var(--mp-border-card);
  --app-card-rest-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.055), 0 2px 6px rgba(0, 0, 0, 0.24), 0 10px 24px -6px rgba(0, 0, 0, 0.22);
}

html[data-theme='light'] {
  --mp-shell-bg: #eceef4;
  --mp-canvas-bg: #f3f4f8;
  --mp-elevated-bg: #ffffff;
  --mp-border-subtle: rgba(15, 23, 42, 0.08);
  --mp-border-card: rgba(15, 23, 42, 0.095);
  --mp-border-hover: rgba(15, 23, 42, 0.175);
  --mp-tab-groove-bg: rgba(15, 23, 42, 0.055);
  --mp-tab-active-bg: #ffffff;
  --mp-tab-active-border: rgba(15, 23, 42, 0.09);
  --mp-tab-active-shadow: 0 1px 2px rgba(15, 23, 42, 0.09), 0 2px 6px -1px rgba(15, 23, 42, 0.05);
  --mp-surface-recessed: rgba(15, 23, 42, 0.035);
  --mp-hairline: rgba(15, 23, 42, 0.075);
  --mp-tile-bg: rgba(15, 23, 42, 0.035);
  --mp-tile-hover-bg: rgba(15, 23, 42, 0.068);
  --mp-tile-selected-bg: rgba(110, 93, 207, 0.1);
  --mp-tile-selected-border: rgba(110, 93, 207, 0.36);
  --app-surface-radius: 12px;
  --app-surface-border: 1px solid var(--mp-border-card);
  --app-card-rest-shadow: 0 1px 2px rgba(15, 23, 42, 0.05), 0 4px 12px -2px rgba(15, 23, 42, 0.045);
}

.preview-bar {
  background-color: var(--mp-shell-bg) !important;
  border-bottom: 1px solid var(--mp-hairline);
}

.preview-main {
  background-color: var(--mp-canvas-bg);
}

.preview-shell {
  max-width: 1440px;
  margin: 0 auto;
  padding: 20px 24px 40px;
}

.preview-dialog-card {
  position: relative;
  border: var(--app-surface-border);
  border-radius: 14px !important;
  box-shadow: var(--app-card-rest-shadow) !important;
}

.preview-host-close {
  position: absolute !important;
  top: 12px;
  right: 12px;
  z-index: 10;
}

.preview-data-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 14px 16px 12px 24px;
  border-bottom: 1px solid var(--mp-hairline);
}
</style>
