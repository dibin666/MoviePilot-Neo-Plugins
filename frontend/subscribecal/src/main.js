import { createApp } from 'vue'
import App from './App.vue'
import { createVuetify } from 'vuetify'
import * as components from 'vuetify/components'
import * as directives from 'vuetify/directives'
import 'vuetify/styles'

// 对齐 MoviePilot NEO v2.16.27 Quiet Workbench 亮色 / 中性炭黑暗色主题
const vuetify = createVuetify({
  components,
  directives,
  theme: {
    defaultTheme: 'dark',
    themes: {
      light: {
        dark: false,
        colors: {
          primary: '#6E5DCF',
          'on-primary': '#FFFFFF',
          secondary: '#6E7485',
          'on-secondary': '#FFFFFF',
          success: '#16A34A',
          info: '#2563EB',
          warning: '#D97706',
          error: '#DC2626',
          background: '#F3F4F8',
          'on-background': '#181A22',
          surface: '#FFFFFF',
          'on-surface': '#181A22',
          'surface-variant': '#ECEEF4',
          'on-surface-variant': '#5A6072',
        },
      },
      dark: {
        dark: true,
        colors: {
          primary: '#8B7CF6',
          'on-primary': '#FFFFFF',
          secondary: '#8E95A2',
          'on-secondary': '#0E1014',
          success: '#34D399',
          info: '#4DA3FF',
          warning: '#F5B74F',
          error: '#F87171',
          background: '#131418',
          'on-background': '#F4F4F6',
          surface: '#17181C',
          'on-surface': '#F4F4F6',
          'surface-variant': '#212329',
          'on-surface-variant': '#9B9FA9',
        },
      },
    },
  },
})

const app = createApp(App)
app.use(vuetify)
app.mount('#app')
