<template>
  <div
    v-if="rows.length"
    ref="trigger"
    :data-testid="`account-cache-rate-${variant}`"
    class="grid cursor-help items-baseline gap-x-1.5 text-xs text-gray-500 focus-visible:outline-primary-500 dark:text-gray-400"
    :class="variant === 'list'
      ? 'mt-[5px] grid-cols-[max-content_max-content_max-content_minmax(max-content,1fr)] gap-y-0.5 border-t border-gray-100 pt-1 dark:border-dark-700'
      : hasSuffixColumn
        ? 'grid-cols-[minmax(0,1fr)_max-content_auto] gap-y-2'
        : 'grid-cols-[minmax(0,1fr)_max-content] gap-y-2'"
    tabindex="0"
    :aria-describedby="visible ? tooltipId : undefined"
    @mouseenter="hovered = true; open()"
    @mouseleave="hovered = false; if (!focused) close()"
    @focus="focused = true; open()"
    @blur="focused = false; if (!hovered) close()"
    @keydown.esc="onEscape"
  >
    <template v-for="row in rows" :key="row.title">
      <span>{{ row.label }}</span>
      <span class="font-semibold tabular-nums" :class="[accountCacheRateTone(row.stats), { 'text-sm': variant !== 'list', 'justify-self-end': variant !== 'list' && !hasSuffixColumn }]">
        {{ row.average ?? t('admin.accounts.cacheRate.notCollected') }}
      </span>
      <span v-if="variant === 'list'" class="whitespace-nowrap tabular-nums">
        <template v-if="row.weighted">
          <span class="pl-1.5 text-gray-400 dark:text-gray-500">{{ t('admin.accounts.cacheRate.weightedShort') }}</span>{{ ' ' }}<span class="font-medium" :class="accountCacheRateTone(row.stats, 'weighted_pct')">{{ row.weighted }}</span>
        </template>
      </span>
      <span v-if="hasSuffixColumn" class="justify-self-end text-[11px] tabular-nums text-gray-400 dark:text-gray-500">
        <template v-if="variant === 'period'">
          {{ row.weighted ? t('admin.accounts.stats.weightedCacheHint', { rate: row.weighted }) : '' }}
        </template>
        <template v-else-if="row.stats.n > 0">n={{ row.stats.n.toLocaleString() }}</template>
      </span>
    </template>
    <Teleport v-if="visible" to="body">
      <div
        :id="tooltipId"
        ref="tooltip"
        role="tooltip"
        class="pointer-events-none fixed z-[99999] space-y-3 whitespace-normal break-words rounded-lg bg-gray-900 p-3 text-xs text-white shadow-lg"
        :style="{ left: `${position.left}px`, top: `${position.top}px`, maxWidth: 'min(22rem, calc(100vw - 16px))' }"
      >
        <p v-if="stale" class="text-amber-300">{{ t('admin.accounts.cacheRate.stale') }}</p>
        <div v-for="row in rows" :key="row.title" class="space-y-1 tabular-nums">
          <p class="font-semibold">{{ row.title }}</p>
          <template v-if="row.stats.n > 0">
            <p>{{ t('admin.accounts.cacheRate.average') }}: {{ row.average ?? t('admin.accounts.cacheRate.notCollected') }}</p>
            <p>{{ t('admin.accounts.cacheRate.weighted') }}: {{ row.weighted ?? t('admin.accounts.cacheRate.notCollected') }}</p>
            <p>{{ t('admin.accounts.cacheRate.samples', { count: row.stats.n.toLocaleString() }) }}</p>
            <p>{{ t('admin.accounts.cacheRate.tokenTotals') }}:
              {{ row.stats.cache_read_tokens.toLocaleString() }} /
              {{ row.stats.cache_creation_tokens.toLocaleString() }} /
              {{ row.stats.input_tokens.toLocaleString() }}
            </p>
          </template>
          <p v-else>{{ t('admin.accounts.cacheRate.noSamples') }}</p>
        </div>
      </div>
    </Teleport>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AccountCacheRate, CacheRateStats } from '@/types'
import { accountCacheRateTone, formatAccountCacheRate } from '@/utils/cacheRate'
import { getTooltipPosition } from '@/utils/floatingPanel'

const props = defineProps<{
  cacheRate: AccountCacheRate
  variant: 'list' | 'overview' | 'period'
  stale?: boolean
}>()

const { t } = useI18n()
const tooltipId = useId()
const trigger = ref<HTMLElement | null>(null)
const tooltip = ref<HTMLElement | null>(null)
const visible = ref(false)
const position = ref({ left: 0, top: 0 })
const hovered = ref(false)
const focused = ref(false)

function makeRow(stats: CacheRateStats, label: string, title: string) {
  return {
    stats, label, title,
    average: formatAccountCacheRate(stats, 'avg_pct'),
    weighted: formatAccountCacheRate(stats, 'weighted_pct')
  }
}

const rows = computed(() => {
  const { last_60m, today, period } = props.cacheRate
  if (props.variant === 'period') {
    return period ? [makeRow(period, t('admin.accounts.stats.periodAvgCache'), t('admin.accounts.cacheRate.periodWindow'))] : []
  }
  const list = props.variant === 'list'
  return [
    makeRow(last_60m, list ? t('admin.accounts.cacheRate.last60m') : t('admin.accounts.stats.last60mAvgCache'), t('admin.accounts.cacheRate.last60mWindow')),
    makeRow(today, list ? t('admin.accounts.cacheRate.today') : t('admin.accounts.stats.todayAvgCache'), t('admin.accounts.cacheRate.todayWindow'))
  ]
})

const hasSuffixColumn = computed(() =>
  props.variant === 'list' || rows.value.some(row => (props.variant === 'period' ? !!row.weighted : row.stats.n > 0))
)

async function open() {
  if (visible.value) return
  visible.value = true
  position.value = { left: 0, top: 0 }
  window.addEventListener('scroll', close, true)
  window.addEventListener('resize', close)
  await nextTick()
  if (!visible.value || !trigger.value || !tooltip.value) return
  position.value = getTooltipPosition(
    trigger.value.getBoundingClientRect(), tooltip.value.getBoundingClientRect(),
    document.documentElement.clientWidth || window.innerWidth, window.innerHeight, 'right'
  )
}

function close() {
  if (!visible.value) return
  visible.value = false
  window.removeEventListener('scroll', close, true)
  window.removeEventListener('resize', close)
}

function onEscape(e: KeyboardEvent) {
  if (!visible.value) return
  e.stopPropagation()
  close()
}

watch(() => rows.value.length, len => {
  if (!len) close()
})

onBeforeUnmount(close)
</script>
