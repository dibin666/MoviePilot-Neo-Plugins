<script setup lang="ts">
import { computed } from 'vue'
import EventRow from './EventRow.vue'
import type { TimeLineItem } from '../../types'
import { compareItems, formatDateLabel } from '../../utils/calendar'

const props = defineProps({
  modelValue: {
    type: Boolean,
    default: false,
  },
  date: {
    type: String,
    default: '',
  },
  items: {
    type: Array as () => TimeLineItem[],
    default: () => [],
  },
  api: {
    type: Object,
    default: () => ({}),
  },
})

const emit = defineEmits(['update:modelValue', 'open-media'])

const visible = computed({
  get: () => props.modelValue,
  set: value => emit('update:modelValue', value),
})

const sortedItems = computed(() => [...props.items].sort(compareItems))

const title = computed(() => (props.date ? formatDateLabel(props.date) : ''))
</script>

<template>
  <v-dialog v-model="visible" max-width="38rem" scrollable>
    <v-card class="sc-day-dialog">
      <div class="sc-day-dialog__header">
        <div class="sc-day-dialog__lead">
          <span class="sc-day-dialog__badge">
            <v-icon icon="mdi-calendar" size="16" />
          </span>
          <div class="sc-day-dialog__heading">
            <div class="sc-day-dialog__title">{{ title }}</div>
            <div class="sc-day-dialog__subtitle">共 {{ sortedItems.length }} 个播出</div>
          </div>
        </div>
        <v-btn icon="mdi-close" variant="text" size="small" aria-label="关闭" @click="visible = false" />
      </div>

      <v-card-text class="sc-day-dialog__body">
        <div v-if="!sortedItems.length" class="sc-day-dialog__empty">
          <v-icon icon="mdi-calendar-blank-outline" size="30" />
          <span>当天没有播出</span>
        </div>
        <div v-else class="sc-day-dialog__list">
          <div v-for="item in sortedItems" :key="item.uid" class="sc-day-dialog__item">
            <EventRow :item="item" :api="api" @open-media="emit('open-media', $event)" />
          </div>
        </div>
      </v-card-text>
    </v-card>
  </v-dialog>
</template>

<style scoped>
.sc-day-dialog {
  overflow: hidden;
}

.sc-day-dialog__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 14px 12px 20px;
  border-block-end: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.08));
}

.sc-day-dialog__lead {
  display: flex;
  align-items: center;
  gap: 10px;
  min-inline-size: 0;
}

.sc-day-dialog__badge {
  display: inline-flex;
  flex-shrink: 0;
  align-items: center;
  justify-content: center;
  block-size: 30px;
  inline-size: 30px;
  border-radius: 8px;
  background-color: rgba(var(--v-theme-primary), 0.12);
  color: rgb(var(--v-theme-primary));
}

.sc-day-dialog__heading {
  min-inline-size: 0;
}

.sc-day-dialog__title {
  color: rgb(var(--v-theme-on-surface));
  font-size: 16px;
  font-variant-numeric: tabular-nums;
  font-weight: 600;
  line-height: 1.3;
}

.sc-day-dialog__subtitle {
  margin-block-start: 1px;
  color: rgba(var(--v-theme-on-surface), 0.58);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  line-height: 1.3;
}

.sc-day-dialog__body {
  max-block-size: 70vh;
  padding: 8px 12px 12px !important;
}

.sc-day-dialog__list {
  display: flex;
  flex-direction: column;
}

.sc-day-dialog__item + .sc-day-dialog__item {
  border-block-start: 1px solid var(--mp-hairline, rgba(var(--v-theme-on-surface), 0.07));
  padding-block-start: 2px;
  margin-block-start: 2px;
}

.sc-day-dialog__empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  padding-block: 36px;
  color: rgba(var(--v-theme-on-surface), 0.56);
  font-size: 13px;
}
</style>
