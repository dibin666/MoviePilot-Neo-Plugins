<script setup lang="ts">
import { computed } from 'vue'
import type { TimeLineItem } from '../../types'
import {
  formatEpisode,
  formatTimeRange,
  getDaypartKey,
  getImageUrl,
  getMediaId,
  getStateMeta,
  getTypeIcon,
} from '../../utils/calendar'

const props = defineProps({
  item: {
    type: Object as () => TimeLineItem,
    required: true,
  },
  api: {
    type: Object,
    default: () => ({}),
  },
})

const emit = defineEmits(['open-media'])

const linkable = computed(() => !!getMediaId(props.item))
const episode = computed(() => formatEpisode(props.item))
const state = computed(() => getStateMeta(props.item.state))
const daypart = computed(() => getDaypartKey(props.item))

function open() {
  if (linkable.value) emit('open-media', props.item)
}
</script>

<template>
  <div
    class="sc-event-row"
    :class="{ 'sc-event-row--link': linkable, 'sc-event-row--obtained': item.downloaded }"
    :role="linkable ? 'button' : undefined"
    :tabindex="linkable ? 0 : undefined"
    @click="open"
    @keydown.enter="open"
    @keydown.space.prevent="open"
  >
    <div class="sc-event-row__poster">
      <v-img
        :src="getImageUrl(api, item.poster)"
        width="46"
        height="69"
        cover
        class="sc-event-row__img"
      >
        <template #placeholder>
          <div class="sc-event-row__placeholder">
            <v-icon :icon="getTypeIcon(item.type)" size="18" />
          </div>
        </template>
        <template #error>
          <div class="sc-event-row__placeholder">
            <v-icon :icon="getTypeIcon(item.type)" size="18" />
          </div>
        </template>
      </v-img>
    </div>

    <div class="sc-event-row__body">
      <div class="sc-event-row__title">
        <span class="sc-event-row__name">{{ item.name || item.summary }}</span>
        <span v-if="item.year" class="sc-event-row__year">{{ item.year }}</span>
      </div>

      <div class="sc-event-row__subtitle">
        <template v-if="episode">
          <span class="sc-event-row__ep">{{ episode }}</span>
          <span v-if="item.total_episodes"> / 共 {{ item.total_episodes }} 集</span>
          <span v-if="item.episode_name"> · {{ item.episode_name }}</span>
        </template>
        <span v-else-if="item.type === '电影'">电影上映</span>
      </div>

      <div class="sc-event-row__badges">
        <span class="sc-badge" :class="`sc-badge--${daypart}`">
          <v-icon icon="mdi-clock-outline" size="12" />
          <span>{{ formatTimeRange(item) }}</span>
        </span>
        <span v-if="state" class="sc-badge" :class="`sc-badge--state-${state.color}`">
          {{ state.text }}
        </span>
        <span v-if="item.downloaded" class="sc-badge sc-badge--obtained">
          <v-icon icon="mdi-check" size="12" />
          <span>已获取</span>
        </span>
        <span v-if="item.vote" class="sc-event-row__vote">
          <v-icon icon="mdi-star" size="13" color="warning" />
          <span>{{ Number(item.vote).toFixed(1) }}</span>
        </span>
      </div>
    </div>

    <v-icon v-if="linkable" icon="mdi-chevron-right" size="18" class="sc-event-row__arrow" />
  </div>
</template>

<style scoped>
.sc-event-row {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 9px 10px;
  border-radius: 9px;
  outline: none;
  transition: background-color 150ms var(--mp-motion-ease-standard, cubic-bezier(0.2, 0.8, 0.2, 1));
}

.sc-event-row--link {
  cursor: pointer;
}

.sc-event-row--link:hover {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.055));
}

.sc-event-row--link:focus-visible {
  background-color: var(--mp-tile-hover-bg, rgba(var(--v-theme-on-surface), 0.055));
  box-shadow: 0 0 0 2px rgba(var(--v-theme-primary), 0.5);
}

.sc-event-row--obtained .sc-event-row__poster {
  opacity: 0.82;
}

.sc-event-row__poster {
  flex: 0 0 auto;
  block-size: 69px;
  inline-size: 46px;
}

.sc-event-row__img {
  border-radius: 7px;
  overflow: hidden;
}

.sc-event-row__placeholder {
  display: flex;
  align-items: center;
  justify-content: center;
  block-size: 100%;
  inline-size: 100%;
  background: var(--mp-surface-recessed, rgba(var(--v-theme-on-surface), 0.05));
  color: rgba(var(--v-theme-on-surface), 0.44);
}

.sc-event-row__body {
  flex: 1 1 auto;
  min-inline-size: 0;
}

.sc-event-row__title {
  display: flex;
  align-items: baseline;
  gap: 6px;
  min-inline-size: 0;
  line-height: 1.35;
}

.sc-event-row__name {
  overflow: hidden;
  color: rgb(var(--v-theme-on-surface));
  font-size: 13.5px;
  font-weight: 600;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.sc-event-row__year {
  flex: 0 0 auto;
  color: rgba(var(--v-theme-on-surface), 0.52);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.sc-event-row__subtitle {
  overflow: hidden;
  margin-block: 2px 6px;
  color: rgba(var(--v-theme-on-surface), 0.62);
  font-size: 12.5px;
  font-variant-numeric: tabular-nums;
  line-height: 1.4;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.sc-event-row__ep {
  color: rgba(var(--v-theme-on-surface), 0.82);
  font-weight: 500;
}

.sc-event-row__badges {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 5px;
}

.sc-badge {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  block-size: 20px;
  padding-inline: 7px;
  border-radius: 6px;
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  font-weight: 500;
  line-height: 1;
  white-space: nowrap;
}

.sc-badge--morning {
  background-color: rgba(var(--v-theme-warning), 0.13);
  color: rgb(var(--v-theme-warning));
}

.sc-badge--afternoon {
  background-color: rgba(var(--v-theme-info), 0.13);
  color: rgb(var(--v-theme-info));
}

.sc-badge--evening {
  background-color: rgba(var(--v-theme-primary), 0.14);
  color: rgb(var(--v-theme-primary));
}

.sc-badge--late {
  background-color: rgba(99, 102, 241, 0.15);
  color: #6366f1;
}

:global(html[data-theme='dark']) .sc-badge--late {
  background-color: rgba(129, 140, 248, 0.16);
  color: #a5b4fc;
}

.sc-badge--allday {
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.06));
  color: rgba(var(--v-theme-on-surface), 0.68);
}

.sc-badge--state-success {
  background-color: rgba(var(--v-theme-success), 0.12);
  color: rgb(var(--v-theme-success));
}

.sc-badge--state-info {
  background-color: rgba(var(--v-theme-info), 0.12);
  color: rgb(var(--v-theme-info));
}

.sc-badge--state-warning {
  background-color: rgba(var(--v-theme-warning), 0.13);
  color: rgb(var(--v-theme-warning));
}

.sc-badge--state-grey {
  background-color: var(--mp-tile-bg, rgba(var(--v-theme-on-surface), 0.06));
  color: rgba(var(--v-theme-on-surface), 0.6);
}

.sc-badge--obtained {
  background-color: rgba(var(--v-theme-success), 0.13);
  color: rgb(var(--v-theme-success));
}

.sc-event-row__vote {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  margin-inline-start: 2px;
  color: rgba(var(--v-theme-on-surface), 0.68);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  font-weight: 500;
}

.sc-event-row__arrow {
  flex: 0 0 auto;
  color: rgba(var(--v-theme-on-surface), 0.36);
  transition: color 150ms ease, transform 150ms ease;
}

.sc-event-row--link:hover .sc-event-row__arrow {
  color: rgba(var(--v-theme-on-surface), 0.72);
  transform: translateX(2px);
}
</style>
