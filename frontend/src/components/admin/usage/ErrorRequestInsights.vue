<template>
  <section aria-live="polite" :aria-busy="loading" class="space-y-3">
    <div v-if="loading" class="card p-4">
      <p>{{ t(key('loading')) }}</p>
      <div aria-hidden="true" class="mt-3 h-16 animate-pulse rounded-lg bg-gray-100 motion-reduce:animate-none dark:bg-dark-700"></div>
    </div>
    <div v-else-if="failed || !insights" class="card flex items-center justify-between gap-3 p-4">
      <p>{{ t(key('failed')) }}</p>
      <button type="button" class="btn btn-secondary" @click="emit('retry')">{{ t(key('retry')) }}</button>
    </div>
    <p v-else-if="insights.raw_total === 0" class="card p-4">{{ t(key('empty')) }}</p>
    <template v-else>
      <div class="text-sm text-gray-600 dark:text-gray-300">
        <p>{{ t(key('rawTotal'), { count: insights.raw_total }) }}</p>
        <p v-if="visibleTotal < insights.raw_total">{{ t(key('scopeHint')) }}</p>
      </div>
      <div class="grid gap-4 lg:grid-cols-2">
        <article v-for="chart in charts" :key="chart.dimension" class="card min-w-0 space-y-3 p-4">
          <h2 class="font-medium text-gray-900 dark:text-gray-100">{{ t(key(chart.dimension)) }}</h2>
          <div class="relative h-44">
            <Doughnut :data="chart.data" :options="options" aria-hidden="true" />
          </div>
          <ul class="space-y-1 text-sm text-gray-700 dark:text-gray-300">
            <li v-for="item in chart.items" :key="item.id" class="flex items-center justify-between gap-2">
              <span class="flex min-w-0 items-center gap-2">
                <span class="h-2.5 w-2.5 shrink-0 rounded-full" :style="{ backgroundColor: item.color }"></span>
                <span class="truncate" :title="item.label">{{ item.label }}</span>
              </span>
              <span class="shrink-0 tabular-nums">{{ t(key('countShare'), { count: item.count, percent: item.percent }) }}</span>
            </li>
          </ul>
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
  ['byErrorType', 'by_error_type'],
  ['byAccount', 'by_account'],
  ['byGroup', 'by_group'],
  ['byModel', 'by_model'],
] as const
const colors = ['#3b82f6', '#10b981', '#f59e0b', '#ef4444', '#8b5cf6', '#ec4899', '#14b8a6', '#f97316', '#6366f1', '#84cc16']
const options: ChartOptions<'doughnut'> = { responsive: true, maintainAspectRatio: false, animation: false, plugins: { legend: { display: false } } }

const charts = computed(() => {
  const insights = props.insights
  if (!insights?.raw_total) return []
  return dimensions.map(([dimension, field]) => {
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
        id: `${dimension}:${bucket.kind}:${bucket.key}`, label, color, count: bucket.count,
        percent: (100 * bucket.count / insights.raw_total).toFixed(1),
      }
    })
    return {
      dimension,
      items,
      data: {
        labels: items.map(item => item.label),
        datasets: [{ data: items.map(item => item.count), backgroundColor: items.map(item => item.color), borderWidth: 0 }],
      },
    }
  })
})
</script>
