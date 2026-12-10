<template>
  <v-app :theme="dark ? 'dark' : 'light'">
    <v-app-bar flat class="preview-bar">
      <v-app-bar-title class="text-subtitle-1 font-weight-semibold">订阅日历 · MoviePilot NEO 预览</v-app-bar-title>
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
          <v-tab value="apppage">侧栏月历</v-tab>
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
            <!-- 模拟 NEO PluginConfigDialog 宿主卡片与右上角关闭按钮 -->
            <v-card class="preview-dialog-card" style="max-width: 48rem">
              <v-btn
                icon="mdi-close"
                variant="text"
                size="small"
                class="preview-host-close"
                @click="log('close')"
              />
              <Config :api="mockApi" :initial-config="mockConfig" @save="onSave" @close="log('close')" />
            </v-card>
          </v-window-item>
          <v-window-item value="page">
            <!-- 模拟 NEO PluginDataDialog 宿主标题栏与外框 -->
            <v-card class="preview-dialog-card" style="max-width: 76rem">
              <div class="preview-data-header">
                <div class="d-flex align-center ga-2">
                  <v-icon icon="mdi-calendar" size="20" color="primary" />
                  <span class="text-subtitle-1 font-weight-semibold">订阅日历</span>
                </div>
                <div class="d-flex align-center ga-2">
                  <v-btn size="small" variant="outlined" prepend-icon="mdi-cog-outline" @click="log('switch')">
                    切换配置
                  </v-btn>
                  <v-btn icon="mdi-close" variant="text" size="small" @click="log('close')" />
                </div>
              </div>
              <div style="padding: 20px 26px">
                <Page :api="mockApi" @close="log('close')" @switch="log('switch')" />
              </div>
            </v-card>
          </v-window-item>
        </v-window>
      </div>
    </v-main>
  </v-app>
</template>

<script setup>
import { ref, watchEffect } from 'vue'
import AppPage from './components/AppPage.vue'
import Config from './components/Config.vue'
import Dashboard from './components/Dashboard.vue'
import Page from './components/Page.vue'

const activeTab = ref('apppage')
const dark = ref(true)

watchEffect(() => {
  document.documentElement.setAttribute('data-theme', dark.value ? 'dark' : 'light')
})

// 本地预览使用内联 SVG 海报，避免依赖后端图片代理
function mockPoster(hue) {
  const svg = `<svg xmlns='http://www.w3.org/2000/svg' width='200' height='300'><defs><linearGradient id='g' x1='0' y1='0' x2='1' y2='1'><stop offset='0' stop-color='hsl(${hue},68%,55%)'/><stop offset='1' stop-color='hsl(${hue + 40},65%,30%)'/></linearGradient></defs><rect width='200' height='300' fill='url(#g)'/></svg>`
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`
}

function utc(date) {
  return date.toISOString().replace(/[-:]/g, '').replace(/\.\d{3}/, '')
}

function localKey(date) {
  return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')}`
}

// 生成模拟数据：今天前后 40 天
function buildMockItems() {
  const shows = [
    { id: 1, name: '葬送的芙莉莲', year: '2023', type: '电视剧', tmdbid: 209867, hour: 23, minute: 0, step: 7, offset: -21, total: 28, state: 'R' },
    { id: 2, name: '间谍过家家', year: '2022', type: '电视剧', tmdbid: 120089, hour: 20, minute: 30, step: 7, offset: -14, total: 12, state: 'R' },
    { id: 3, name: '三体', year: '2023', type: '电视剧', tmdbid: 108545, hour: null, step: 1, offset: -5, total: 30, state: 'R' },
    { id: 4, name: '沙丘：第二部', year: '2024', type: '电影', tmdbid: 693134, hour: null, step: 0, offset: 0, total: 1, state: 'S' },
    { id: 5, name: '迷宫饭', year: '2024', type: '电视剧', tmdbid: 219246, hour: 9, minute: 0, step: 7, offset: -14, total: 24, state: 'P' },
    { id: 6, name: '药屋少女的呢喃', year: '2023', type: '电视剧', tmdbid: 220542, hour: 15, minute: 30, step: 7, offset: -7, total: 24, state: 'R' },
  ]
  const today = new Date()
  today.setHours(0, 0, 0, 0)
  const items = []
  for (const show of shows) {
    const count = show.type === '电影' ? 1 : show.total
    for (let ep = 1; ep <= count; ep++) {
      const day = new Date(today)
      day.setDate(day.getDate() + show.offset + (ep - 1) * show.step)
      const start = new Date(day)
      const end = new Date(day)
      if (show.hour == null) {
        end.setHours(23, 59)
      } else {
        start.setHours(show.hour, show.minute)
        end.setHours(show.hour, show.minute + 24)
      }
      items.push({
        id: show.id,
        name: show.name,
        year: show.year,
        type: show.type,
        tmdbid: show.tmdbid,
        state: show.state,
        poster: mockPoster(show.id * 59),
        backdrop: mockPoster(show.id * 59 + 24),
        vote: 8.6,
        uid: `${show.id}-${ep}`,
        date: localKey(day),
        dtstart: utc(start),
        dtend: utc(end),
        all_day: show.hour == null,
        summary: show.type === '电影' ? `${show.name} (${show.year})` : `[${ep}/${show.total}]${show.name} (${show.year})`,
        season: show.type === '电影' ? null : 1,
        episode: show.type === '电影' ? null : ep,
        total_episodes: show.type === '电影' ? null : show.total,
        episode_name: show.type === '电影' ? null : `第 ${ep} 话`,
        downloaded: day < today,
      })
    }
  }
  return items
}

const mockItems = buildMockItems()

function inRange(item, start, end) {
  return item.date >= start && item.date <= end
}

const mockApi = {
  defaults: { baseURL: '/api/v1/' },
  get: async (url, options = {}) => {
    const params = options.params || {}
    if (url.endsWith('/grouped_events')) {
      const today = new Date()
      const start = new Date(today)
      start.setDate(start.getDate() - (params.before_days || 0))
      const end = new Date(today)
      end.setDate(end.getDate() + (params.after_days || 0))
      return mockItems.filter(item => inRange(item, localKey(start), localKey(end)))
    }
    if (url.endsWith('/events')) {
      return mockItems.filter(item => inRange(item, params.start, params.end))
    }
    if (url === 'system/env') {
      return { success: true, data: { APP_DOMAIN: 'https://mp.example.com', API_TOKEN: 'demo-token' } }
    }
    if (url.endsWith('calendar.ics')) {
      return 'BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n'
    }
    return []
  },
  post: async () => ({ success: true, message: '已开始刷新日历数据' }),
}

const mockConfig = ref({
  enabled: true,
  calc_time: true,
  onlyonce: false,
  sidebar_nav: true,
  interval_minutes: 15,
  calname: '追剧日历',
  cron: '0 */6 * * *',
  dashboard_size: 6,
})

const dashboardConfig = {
  id: 'SubscribeCal',
  name: '订阅日历',
  attrs: { title: '订阅日历', border: true, refresh: 1800 },
}

function log(message) {
  console.log(message)
}

function onSave(config) {
  console.log('save', config)
}
</script>

<style>
/* 模拟 NEO v2.16.27 全局外观 token（仅本地预览使用，不打入联邦产物） */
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
  --mp-motion-ease-standard: cubic-bezier(0.2, 0.8, 0.2, 1);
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
  --mp-motion-ease-standard: cubic-bezier(0.2, 0.8, 0.2, 1);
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
