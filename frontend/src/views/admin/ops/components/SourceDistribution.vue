<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { SourceGroup } from '@/api/admin/opsDiagnostics'

const props = defineProps<{ rows: SourceGroup[]; total: number }>()
const { t, te, locale } = useI18n()
const label = (key: string) => t('opsDiagnostics.sources.' + key)
const safeLabel = (key: string) => {
  const fullKey = 'opsDiagnostics.sources.' + key
  return te(fullKey) ? t(fullKey) : key
}
const selected = ref('cdn')
const colors: Record<string, string> = {
  cloudflare: '#f59e42',
  dooki: '#0dafa1',
  axisnow: '#637add',
  direct: '#ac80db'
}

function rank(field: 'province' | 'isp' | 'cdn') {
  const counts = new Map<string, number>()
  for (const row of props.rows) {
    const key = row[field] || (field === 'province' && row.country) || 'unknown'
    counts.set(key, (counts.get(key) ?? 0) + row.requests)
  }
  return Array.from(counts, ([key, count]) => ({
    key, count, share: props.total ? 100 * count / props.total : 0
  })).sort((a, b) => b.count - a.count).slice(0, 5)
}

const networks = computed(() => rank('cdn').map(item => ({
  ...item,
  name: safeLabel(item.key),
  color: colors[item.key] || '#94a3b8'
})))
const ring = computed(() => {
  let start = 0
  const segments = networks.value.map(item => {
    const end = start + item.share
    const segment = item.color + ' ' + start + '% ' + end + '%'
    start = end
    return segment
  })
  return 'conic-gradient(' + segments.join(',') + ')'
})
const rankings = computed(() => (['province', 'isp'] as const).map(field => ({ field, entries: rank(field) })))
const share = (value: number) => value > 0 && value < 0.1 ? '<0.1%' : value.toFixed(1) + '%'
</script>

<template>
  <div class="distribution grid gap-4">
    <div class="chart-tabs" role="group" :aria-label="label('groups')">
      <button v-for="field in ['cdn', 'province', 'isp']" :key="field" :aria-pressed="selected === field"
        @click="selected = field">{{ label(field) }}</button>
    </div>
    <section class="card min-w-0 p-5" :class="{ selected: selected === 'cdn' }">
      <h2 class="text-sm font-semibold text-gray-900 dark:text-gray-100">{{ label('cdn') }}</h2>
      <div v-if="networks.length" class="networks mt-4 flex items-center gap-5">
        <div class="donut grid shrink-0 place-items-center rounded-full" :style="{ background: ring }" aria-hidden="true">
          <div class="grid h-[76%] w-[76%] place-content-center rounded-full bg-white text-center shadow-sm dark:bg-dark-800">
            <b class="text-lg font-semibold text-gray-900 dark:text-white">{{ share(networks[0].share) }}</b>
            <span class="max-w-[5.5rem] truncate text-[11px] text-gray-500 dark:text-dark-300">{{ networks[0].name }}</span>
          </div>
        </div>
        <ul class="min-w-0 flex-1 space-y-2.5">
          <li v-for="item in networks" :key="item.key" class="flex items-center justify-between gap-2">
            <span class="flex min-w-0 items-center gap-2">
              <span class="h-2.5 w-2.5 shrink-0 rounded-full" :style="{ backgroundColor: item.color }"></span>
              <span class="truncate text-[13px] text-gray-700 dark:text-gray-200">{{ item.name }}</span>
            </span>
            <span class="text-right font-medium text-gray-900 dark:text-gray-100">{{ item.count.toLocaleString(locale) }}
              <span class="block text-xs font-normal text-gray-500 dark:text-dark-400">{{ share(item.share) }}</span>
            </span>
          </li>
        </ul>
      </div>
    </section>
    <section v-for="{ field, entries } in rankings" :key="field" class="card min-w-0 p-5" :class="{ selected: selected === field }">
      <h2 class="text-sm font-semibold text-gray-900 dark:text-gray-100">{{ label(field) }}</h2>
      <ul class="ranking mt-4 space-y-2.5">
        <li v-for="item in entries" :key="item.key" class="grid items-center gap-2 text-[13px]">
          <div class="relative isolate flex min-w-0 items-center">
            <div class="absolute inset-y-0 left-0 -z-10 rounded-md" :class="field === 'province' ? 'region' : 'isp'"
              :style="{ width: entries[0]?.count ? (item.count / entries[0].count * 100) + '%' : '0%' }"></div>
            <span class="truncate px-2.5 leading-7 text-gray-800 dark:text-gray-100" :title="item.key">{{ item.key === 'unknown' ? label('unknown') : item.key }}</span>
          </div>
          <span class="text-right font-medium text-gray-900 dark:text-gray-100">{{ item.count.toLocaleString(locale) }}</span>
          <span class="text-right text-xs text-gray-500 dark:text-dark-400">{{ share(item.share) }}</span>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.networks { min-height: 10.5rem; }
.chart-tabs { display: none; }
.ranking { display: grid; grid-template-columns: minmax(0, 1fr) auto 3.25rem; }
.ranking li { grid-column: 1 / -1; grid-template-columns: subgrid; }
.donut { width: 42%; max-width: 9rem; aspect-ratio: 1; }
.region { @apply bg-primary-100/80 dark:bg-primary-900/35; }
.isp { @apply bg-sky-100/80 dark:bg-sky-900/30; }
@container (min-width: 36rem) {
  .distribution { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .distribution > :first-child { grid-column: 1 / -1; }
  .networks { min-height: auto; }
  .networks ul { @apply flex flex-wrap justify-around gap-4 space-y-0; }
  .donut { max-width: 7rem; }
}
@container (min-width: 59rem) {
  .distribution { grid-template-columns: 1.12fr 1fr 1fr; }
  .distribution > :first-child { grid-column: auto; }
  .networks { min-height: 10.5rem; }
  .networks ul { @apply block space-y-3; }
  .donut { max-width: 9rem; }
}
@container (max-width: 35.99rem) {
  .distribution { @apply gap-0; }
  .chart-tabs { @apply flex rounded-t-2xl border border-b-0 border-gray-100 bg-white px-3 dark:border-dark-700/50 dark:bg-dark-800/50; }
  .chart-tabs button { @apply flex-1 border-b-2 border-transparent py-3 text-sm font-medium text-gray-500 dark:text-dark-300; }
  .chart-tabs button[aria-pressed=true] { @apply border-primary-500 text-primary-700 dark:text-primary-300; }
  section:not(.selected), h2 { display: none; }
  section { @apply rounded-t-none px-4 py-4; }
  .networks, .ranking { margin-top: 0; }
}
@container (max-width: 22rem) {
  .networks { @apply gap-3; }
  .donut { width: 38%; }
  .donut b { @apply text-sm; }
}
</style>
