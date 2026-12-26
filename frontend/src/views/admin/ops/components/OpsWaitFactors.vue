<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { WaitDimension, WaitScopes } from '@/api/admin/opsDiagnostics'

const props = defineProps<{ data?: WaitScopes }>()
const { t } = useI18n()
const label = (key: string) => t('opsDiagnostics.factors.' + key)
const dimensions: WaitDimension[] = ['uncached', 'active', 'occupancy', 'growth', 'repeat']
const dimension = ref<WaitDimension>('uncached')
const scope = ref<keyof WaitScopes>('large')
const current = computed(() => props.data?.[scope.value])
const startup = computed(() => current.value?.startup)
const startupRows = computed(() => ['frame', 'created', 'progress', 'heartbeat', 'reasoning', 'tool', 'text', 'visible', 'flush', 'max_gap_ms']
  .filter(key => startup.value?.metrics[key]))
const pairs = computed(() => props.data?.large.size_pairs)
const groups = computed(() => current.value?.groups[dimension.value] ?? [])
const measured = computed(() => groups.value.reduce((n, row) => n + (row.metrics.wait_ms?.n ?? 0), 0))
const maxWait = computed(() => Math.max(1, ...groups.value.map(row => row.metrics.wait_ms?.p95 ?? 0)))

function format(value: number) {
  switch (dimension.value) {
    case 'growth': return Math.abs(value) < 10000 ? value + ' B' : +(value / 1e6).toFixed(3) + ' MB'
    case 'occupancy':
    case 'repeat': return value / 100 + '%'
    default: return value.toLocaleString()
  }
}

function interval(index: number) {
  const low = groups.value[index].from
  const high = groups.value[index + 1]?.from
  if (high === 0) return label('shrunk')
  if (high === undefined) return '≥ ' + format(low)
  if (high === low + 1) return format(low)
  return format(low) + ' – < ' + format(high)
}
</script>

<template>
  <section class="space-y-3 text-sm">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h3 class="font-semibold">{{ t('opsDiagnostics.wait_byte') }}</h3>
      <div class="flex gap-1 rounded-lg bg-gray-100 p-1 dark:bg-dark-800">
        <button v-for="key in (['large', 'all'] as const)" :key="key" type="button" :aria-pressed="scope === key"
          class="rounded-md px-3 py-1 text-xs" :class="scope === key && 'bg-white font-medium shadow-sm dark:bg-dark-600'"
          @click="scope = key">{{ key === 'large' ? '> 10 MB' : label('all') }}</button>
      </div>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      <button v-for="key in dimensions" :key="key" type="button" :aria-pressed="dimension === key"
        class="rounded-lg border px-3 py-1.5 text-xs font-medium"
        :class="dimension === key ? 'border-primary-500 text-primary-700 dark:text-primary-300' : 'border-gray-200 dark:border-dark-700'"
        @click="dimension = key">{{ label(key) }}</button>
    </div>
    <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ label(dimension + 'Hint') }}</p>
    <p v-if="current" class="tabular-nums">{{ t('opsDiagnostics.factors.coverage', { measured, total: current.samples }) }}</p>
    <div v-if="measured" class="overflow-x-auto">
      <table class="w-full whitespace-nowrap text-right tabular-nums">
        <thead>
          <tr class="text-xs text-gray-500 dark:text-gray-400">
            <th>{{ label(dimension) }}</th><th>{{ label('samples') }}</th><th>{{ label('median') }}</th>
            <th class="w-1/4">{{ label('wait') }}</th><th>P50 (ms)</th><th>P95 (ms)</th>
            <th>{{ label('change') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="({ from, metrics }, index) in groups" :key="from">
            <td>{{ interval(index) }}</td>
            <td>{{ metrics.wait_ms?.n ?? 0 }}</td>
            <td>{{ metrics.value ? format(metrics.value.p50) : '—' }}</td>
            <td>
              <div v-if="metrics.wait_ms" class="h-2 min-w-24 rounded bg-gray-100 dark:bg-dark-700">
                <div class="h-full rounded bg-primary-200 dark:bg-primary-800" :style="{ width: metrics.wait_ms.p95 / maxWait * 100 + '%' }">
                  <div class="h-full rounded bg-primary-600 dark:bg-primary-400"
                    :style="{ width: metrics.wait_ms.p50 / Math.max(1, metrics.wait_ms.p95) * 100 + '%' }" />
                </div>
              </div>
            </td>
            <td>{{ metrics.wait_ms?.p50 ?? '—' }}</td><td>{{ metrics.wait_ms?.p95 ?? '—' }}</td>
            <td>{{ metrics.change_ms ? (metrics.change_ms.p50 > 0 ? '+' : '') + metrics.change_ms.p50 + ' (' + metrics.change_ms.n + ')' : '—' }}</td>
          </tr>
        </tbody>
      </table>
    </div>
    <p v-else class="py-4 text-center text-gray-500">{{ label('empty') }}</p>
    <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ label('note') }}</p>

    <section v-if="startup" class="space-y-2 border-t border-gray-200 pt-4 dark:border-dark-700">
      <h3 class="font-semibold">{{ label('startupTitle') }}</h3>
      <p class="hint">{{ t('opsDiagnostics.factors.startupCount', { count: startup.samples, heartbeats: startup.with_heartbeat }) }}</p>
      <div v-if="startup.samples" class="overflow-x-auto">
        <table class="w-full whitespace-nowrap text-right tabular-nums">
          <thead><tr><th>{{ label('event') }}</th><th>{{ label('samples') }}</th><th>P50 (ms)</th><th>P95 (ms)</th><th>Max (ms)</th></tr></thead>
          <tbody><tr v-for="key in startupRows" :key="key">
            <td>{{ label(key) }}</td>
            <td v-for="stat in (['n', 'p50', 'p95', 'max'] as const)" :key="stat">{{ startup.metrics[key][stat] }}</td>
          </tr></tbody>
        </table>
      </div>
      <div v-if="startup.samples" class="flex flex-wrap gap-3 text-xs">
        <span>{{ label('beforeSilence') }}</span>
        <span v-for="key in ['created', 'progress', 'reasoning', 'tool', 'heartbeat', 'other']" :key="key">
          {{ label(key) }} <b>{{ startup.long_gaps_after[key] ?? 0 }}</b>
        </span>
      </div>
      <p class="hint">{{ label('startupHint') }}</p>
    </section>

    <section v-if="pairs" class="space-y-2 border-t border-gray-200 pt-4 dark:border-dark-700">
      <h3 class="font-semibold">{{ label('pairedTitle') }}</h3>
      <p>{{ t('opsDiagnostics.factors.pairedCount', { ...pairs }) }}</p>
      <div v-if="pairs.pairs" class="grid gap-3 rounded-lg bg-gray-50 p-3 tabular-nums sm:grid-cols-3 dark:bg-dark-800">
        <div v-for="key in ['small_ms', 'large_ms', 'change_ms']" :key="key">
          <span class="hint">{{ label(key) }} · P50 / P95</span>
          <div class="mt-1 font-semibold">{{ pairs.metrics[key].p50 }} / {{ pairs.metrics[key].p95 }} ms</div>
        </div>
      </div>
      <p v-else class="hint">{{ label('noPairs') }}</p>
      <p v-if="pairs.evicted" class="hint">{{ t('opsDiagnostics.factors.evicted', { count: pairs.evicted }) }}</p>
      <p class="hint">{{ label('pairedHint') }}</p>
    </section>
  </section>
</template>

<style scoped>
.hint { @apply text-xs leading-5 text-gray-500 dark:text-gray-400; }
th, td { @apply border-b border-gray-100 px-3 py-2.5 dark:border-dark-700; }
th { @apply font-medium; }
th:first-child, td:first-child { @apply pl-0 text-left; }
</style>
