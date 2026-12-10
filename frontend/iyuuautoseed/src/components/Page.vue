<script setup lang="ts">
import SeedWorkbench from './SeedWorkbench.vue'

// 插件详情弹窗
defineProps({
  api: {
    type: Object,
    required: true,
  },
  show_switch: {
    type: Boolean,
    default: true,
  },
})

const emit = defineEmits(['action', 'switch', 'close'])
</script>

<template>
  <SeedWorkbench :api="api" embedded :show-switch="show_switch" @close="emit('close')" @switch="emit('switch')" />
</template>
