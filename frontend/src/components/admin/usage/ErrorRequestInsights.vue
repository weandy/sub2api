<template>
  <section aria-live="polite" :aria-busy="loading" class="space-y-4">
    <div v-if="loading" class="grid grid-cols-1 gap-6 lg:grid-cols-2">
      <span class="sr-only">{{ t(key('loading')) }}</span>
      <div v-for="[dimension] in dimensions" :key="dimension" class="card p-4">
        <div class="mb-4 flex items-center justify-between gap-3">
          <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
            {{ t(key(dimension)) }}
          </h3>
        </div>
        <div class="flex h-48 items-center justify-center">
          <LoadingSpinner />
        </div>
      </div>
    </div>

    <div v-else-if="failed || !insights" class="card p-4">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <p class="text-sm text-gray-600 dark:text-gray-300">{{ t(key('failed')) }}</p>
        <button type="button" class="btn btn-secondary btn-sm" @click="emit('retry')">
          {{ t(key('retry')) }}
        </button>
      </div>
    </div>

    <div v-else-if="insights.raw_total === 0" class="card p-4">
      <div class="flex h-48 items-center justify-center text-sm text-gray-500 dark:text-gray-400">
        {{ t(key('empty')) }}
      </div>
    </div>

    <template v-else>
      <div class="card px-4 py-3">
        <div class="flex flex-wrap items-center justify-between gap-2 text-sm">
          <div class="flex items-center gap-2 font-medium text-gray-900 dark:text-white">
            <span class="h-2 w-2 shrink-0 rounded-full bg-red-500" aria-hidden="true"></span>
            <span class="tabular-nums">{{ t(key('rawTotal'), { count: insights.raw_total }) }}</span>
          </div>
          <p
            v-if="visibleTotal < insights.raw_total"
            class="rounded-md bg-amber-50 px-2.5 py-1 text-xs text-amber-700 dark:bg-amber-900/20 dark:text-amber-300"
          >
            {{ t(key('scopeHint')) }}
          </p>
        </div>
      </div>

      <div class="grid grid-cols-1 gap-6 lg:grid-cols-2">
        <article v-for="chart in charts" :key="chart.dimension" class="card min-w-0 p-4">
          <div class="mb-4 flex items-center justify-between gap-3">
            <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
              {{ t(key(chart.dimension)) }}
            </h3>
          </div>
          <div class="flex flex-col items-center gap-4 sm:flex-row sm:gap-6">
            <div class="h-48 w-48 shrink-0">
              <Doughnut :data="chart.data" :options="options" aria-hidden="true" />
            </div>
            <div class="max-h-48 w-full min-w-0 flex-1 overflow-auto">
              <table class="w-full text-xs">
                <thead>
                  <tr class="text-gray-500 dark:text-gray-400">
                    <th class="pb-2 text-left">{{ t(chart.headerKey) }}</th>
                    <th class="pb-2 text-right">{{ t('admin.dashboard.requests') }}</th>
                  </tr>
                </thead>
                <tbody>
                  <tr
                    v-for="item in chart.items"
                    :key="item.id"
                    class="border-t border-gray-100 transition-colors hover:bg-gray-50 dark:border-dark-700 dark:hover:bg-dark-700/40"
                  >
                    <td
                      class="max-w-[160px] truncate py-1.5 font-medium text-gray-900 dark:text-white"
                      :title="item.label"
                    >
                      <span class="inline-flex max-w-full items-center gap-2">
                        <span
                          class="h-2.5 w-2.5 shrink-0 rounded-full"
                          :style="{ backgroundColor: item.color }"
                        ></span>
                        <span class="truncate">{{ item.label }}</span>
                      </span>
                    </td>
                    <td class="whitespace-nowrap py-1.5 pl-3 text-right tabular-nums text-gray-600 dark:text-gray-400">
                      {{ t(key('countShare'), { count: item.count, percent: item.percent }) }}
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
          </div>
        </article>
      </div>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Chart as ChartJS, ArcElement, Tooltip, Legend, type ChartOptions } from 'chart.js'
import { Doughnut } from 'vue-chartjs'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import type { OpsUsageInsights } from '@/api/admin/ops'

ChartJS.register(ArcElement, Tooltip, Legend)

const props = defineProps<{
  insights: OpsUsageInsights | null
  loading: boolean
  failed: boolean
  visibleTotal: number
}>()
const emit = defineEmits<{ retry: [] }>()
const { t } = useI18n()
const key = (name: string) => `admin.usage.errorInsights.${name}`

const dimensions = [
  ['byErrorType', 'by_error_type', 'admin.ops.errorLog.type'],
  ['byAccount', 'by_account', 'admin.usage.account'],
  ['byGroup', 'by_group', 'admin.dashboard.group'],
  ['byModel', 'by_model', 'admin.dashboard.model'],
] as const

const colors = [
  '#3b82f6',
  '#10b981',
  '#f59e0b',
  '#ef4444',
  '#8b5cf6',
  '#ec4899',
  '#14b8a6',
  '#f97316',
  '#6366f1',
  '#84cc16',
]

const options: ChartOptions<'doughnut'> = {
  responsive: true,
  maintainAspectRatio: false,
  animation: false,
  plugins: {
    legend: { display: false },
    tooltip: {
      callbacks: {
        label: (context) => {
          const value = Number(context.raw) || 0
          const data = (context.dataset.data as number[]) || []
          const total = data.reduce((sum, item) => sum + (Number(item) || 0), 0)
          const percentage = total > 0 ? ((value / total) * 100).toFixed(1) : '0.0'
          return `${context.label}: ${value.toLocaleString()} (${percentage}%)`
        },
      },
    },
  },
}

const charts = computed(() => {
  const insights = props.insights
  if (!insights?.raw_total) return []
  return dimensions.map(([dimension, field, headerKey]) => {
    const buckets = insights[field]
    let rank = 0
    const items = buckets.map(bucket => {
      const duplicate = (field === 'by_account' || field === 'by_group') &&
        buckets.some(other => other.kind === 'value' && other.key !== bucket.key && other.label === bucket.label)
      const label = bucket.kind === 'value'
        ? (duplicate ? `${bucket.label} #${bucket.key}` : bucket.label)
        : t(key(bucket.kind))
      const color = bucket.kind === 'other' ? '#737373'
        : bucket.kind === 'unassigned' ? '#94a3b8'
          : colors[rank++ % colors.length]
      return {
        id: `${dimension}:${bucket.kind}:${bucket.key}`,
        label,
        color,
        count: bucket.count,
        percent: (100 * bucket.count / insights.raw_total).toFixed(1),
      }
    })
    return {
      dimension,
      headerKey,
      items,
      data: {
        labels: items.map(item => item.label),
        datasets: [{ data: items.map(item => item.count), backgroundColor: items.map(item => item.color), borderWidth: 0 }],
      },
    }
  })
})
</script>
