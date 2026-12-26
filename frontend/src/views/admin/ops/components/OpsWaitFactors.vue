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
  </section>
</template>

<style scoped>
th, td { @apply border-b border-gray-100 px-3 py-2.5 dark:border-dark-700; }
th { @apply font-medium; }
th:first-child, td:first-child { @apply pl-0 text-left; }
</style>
