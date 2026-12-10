<script setup lang="ts">
import SeedWorkbench from './SeedWorkbench.vue'

// 主应用侧栏全页：#/plugin-app/IYUUAutoSeed/main
defineProps({
  api: {
    type: Object,
    required: true,
  },
  navKey: {
    type: String,
    default: 'main',
  },
  pluginId: {
    type: String,
    default: 'IYUUAutoSeed',
  },
})

defineEmits(['action'])
</script>

<template>
  <SeedWorkbench :api="api" />
</template>
