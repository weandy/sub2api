<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { getDiagnostics, type DiagnosticSnapshot, type SourceGroup, type SourceReport } from '@/api/admin/opsDiagnostics'
import OpsAccessLog from './OpsAccessLog.vue'
import SourceDistribution from './SourceDistribution.vue'

const props = defineProps<{ initialUser?: string }>()
const { t, locale } = useI18n()
const label = (key: string) => t('opsDiagnostics.sources.' + key)
const user = ref(props.initialUser ?? '')
const analysisRange = ref('24h')
const logRange = ref('24h')
const size = ref('')
const traffic = ref('business')
const keyword = ref('')
const sort = ref('requests')
const source = ref('')
const host = ref('')
const hosts = ref<string[]>([])
const showLog = ref(false)
const range = computed(() => showLog.value ? logRange.value : analysisRange.value)
const ranges = computed(() => showLog.value ? ['1h','6h','24h','7d','30d'] : ['1h','6h','24h','7d','30d','60d'])
function updateHosts(values: string[]) {
  hosts.value = [...new Set([...values, host.value].filter(Boolean))].sort()
}
const snapshot = ref<DiagnosticSnapshot<SourceReport>>()
const appliedUser = ref('')
const busy = ref(false)
const error = ref('')
const limit = ref(50)
const expanded = ref<SourceGroup>()
const changedUser = computed(() => appliedUser.value !== user.value.trim())
let controller: AbortController | undefined
let timer: ReturnType<typeof setInterval>

async function load() {
  if (showLog.value) return
  controller?.abort()
  const id = user.value.trim()
  const current = new AbortController()
  controller = current
  error.value = ''
  busy.value = false
  if (changedUser.value) snapshot.value = undefined
  if (id && (!/^[1-9]\d{0,18}$/.test(id) || (id.length === 19 && id > '9223372036854775807'))) {
    error.value = t('opsDiagnostics.invalidLink')
    return
  }
  busy.value = true
  try {
    const params: Record<string, string> = { time_range: range.value }
    if (host.value) params.host = host.value
    if (id) params.user_id = id
    const result = await getDiagnostics(id ? 'user-sources' : 'sources', params, current.signal)
    if (current.signal.aborted) return
    updateHosts(result.hosts ?? result.data.groups.map(row => row.host))
    appliedUser.value = id
    snapshot.value = result
  } catch {
    if (!current.signal.aborted) error.value = t('opsDiagnostics.failed')
  } finally {
    if (!current.signal.aborted) busy.value = false
  }
}

function reload() {
  controller?.abort()
  busy.value = false
  error.value = ''
  snapshot.value = undefined
  void load()
}

function switchView(log: boolean) {
  if (showLog.value === log) return
  showLog.value = log
  reload()
}

function changeRange(value: string) {
  if (range.value === value) return
  if (showLog.value) logRange.value = value
  else analysisRange.value = value
  reload()
}

onMounted(() => {
  void load()
  timer = setInterval(() => {
    if (!document.hidden && !busy.value && !changedUser.value) void load()
  }, 300000)
})
onUnmounted(() => {
  controller?.abort()
  clearInterval(timer)
})

const filtered = computed(() => Boolean(keyword.value || source.value || size.value || traffic.value !== 'business'))
function resetFilters() {
  keyword.value = ''
  size.value = ''
  source.value = ''
  traffic.value = 'business'
}

const rows = computed(() => {
  const query = keyword.value.toLowerCase().trim()
  return snapshot.value?.data.groups.filter(row =>
    (!size.value || row.size === size.value) &&
    (!source.value || row.source === source.value) &&
    (traffic.value === 'all' || row.automation === (traffic.value === 'automation')) &&
    [row.host, row.cdn, row.edge, row.country, row.province, row.city, row.isp,
      row.exit, 'AS' + row.asn].join(' ').toLowerCase().includes(query)
  ) ?? []
})
const visibleRows = computed(() => {
  const groups = rows.value.slice()
  if (sort.value === 'last') groups.sort((a, b) => b.last - a.last)
  if (sort.value === 'slow') groups.sort((a, b) => b.slow - a.slow)
  return groups.slice(0, limit.value)
})
watch([rows, sort], () => {
  limit.value = 50
  expanded.value = undefined
})

const totals = computed(() => rows.value.reduce((sum, row) => ({
  n: sum.n + row.requests,
  large: sum.large + (row.size === '>10MB' ? row.requests : 0),
  verified: sum.verified + (row.source === 'verified' ? row.requests : 0),
  timed: sum.timed + (row.metrics.read?.n ?? 0),
  slow: sum.slow + row.slow,
  errors: sum.errors + row.non_200
}), { n: 0, large: 0, verified: 0, timed: 0, slow: 0, errors: 0 }))

const number = (n: number) => n.toLocaleString(locale.value)
const percent = (n: number, total: number) => total ? (n / total).toLocaleString(locale.value, {
  style: 'percent', maximumFractionDigits: 2
}) : '—'
const time = (seconds: number) => new Date(seconds * 1000).toLocaleString(locale.value, {
  month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false
})
const stats = computed(() => {
  const { n, large, verified, timed, slow, errors } = totals.value
  return [
    { icon: 'chart', tone: 'text-primary-600 dark:text-primary-400', title: t('opsDiagnostics.total'),
      count: n, detail: t('opsDiagnostics.sources.unknownCount', { n: number(n - verified) }) },
    { icon: 'upload', tone: 'text-blue-600 dark:text-blue-400', title: label('large'),
      count: large, detail: t('opsDiagnostics.sources.share', { value: percent(large, n) }) },
    { icon: 'clock', tone: 'text-amber-600 dark:text-amber-400', title: label('slowCount'),
      count: slow, detail: t('opsDiagnostics.sources.timed', { n: number(timed), value: percent(slow, timed) }) },
    { icon: 'exclamationCircle', tone: 'text-rose-600 dark:text-rose-400', title: label('non200'),
      count: errors, detail: t('opsDiagnostics.sources.share', { value: percent(errors, n) }) }
  ] as const
})
function metric(row: SourceGroup, name: string, stat: 'p50' | 'p95' = 'p50') {
  const value = row.metrics[name]?.[stat]
  return value === undefined ? '—' : (value / 1000).toFixed(2)
}
function bucket(value: string) {
  if (value === 'unknown') return label('unknown')
  if (value === '0') return '0 B'
  return value.replace('>', '> ').replace('-', '–').replace('MB', ' MB')
}
</script>

<template>
  <section class="sources space-y-4 pb-6 text-sm tabular-nums">
    <header class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <h1 class="text-xl font-semibold tracking-tight">{{ label('title') }}</h1>
        <div v-if="!showLog" class="hint mt-1 flex flex-wrap items-center gap-x-2">
          <span v-if="snapshot">{{ t('opsDiagnostics.updated', { time: time(snapshot.until) }) }}</span>
          <span v-if="snapshot" aria-hidden="true">·</span>
          {{ t('opsDiagnostics.autoRefresh') }}
        </div>
      </div>
      <form class="query flex flex-wrap items-center justify-end gap-2" @submit.prevent="load">
        <div class="segment" role="group" :aria-label="t('opsDiagnostics.range')">
          <button v-for="r in ranges" :key="r" type="button"
            :aria-pressed="range === r" @click="changeRange(r)">{{ r }}</button>
        </div>
        <label v-if="!showLog" class="relative min-w-0 flex-1">
          <Icon name="user" size="sm" class="field-icon" />
          <input v-model="user" class="input !pl-8" inputmode="numeric" :aria-label="t('opsDiagnostics.users')"
            :placeholder="label('optional')" />
        </label>
        <button v-if="!showLog" class="btn btn-primary !h-9 !gap-1.5 !px-3" :disabled="busy">
          <Icon :name="busy || !changedUser ? 'refresh' : 'search'" size="sm" :class="{ 'animate-spin': busy }" />
          {{ label(changedUser ? 'query' : 'refresh') }}
        </button>
      </form>
    </header>
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex gap-5">
        <button v-for="tab in ['analysis','logs']" :key="tab" class="view-tab" :aria-pressed="showLog === (tab === 'logs')"
          @click="switchView(tab === 'logs')">{{ label(tab) }}</button>
      </div>
      <label class="flex max-w-full items-center gap-2">
        <span class="shrink-0 text-gray-500 dark:text-dark-300">{{ label('endpoint') }}</span>
        <select v-model="host" class="input min-w-0" :aria-label="label('endpoint')" @change="reload">
          <option value="">{{ label('allEndpoints') }}</option>
          <option v-for="name in hosts" :key="name" :value="name">{{ name }}</option>
        </select>
      </label>
    </div>
    <OpsAccessLog v-if="showLog" :host="host" :range="range" @hosts="updateHosts" />
    <p v-if="error" class="notice" role="alert">{{ error }}</p>
    <div v-if="busy && !snapshot" class="card p-10 text-center" role="status">{{ t('opsDiagnostics.loading') }}</div>
    <template v-if="snapshot">
      <p v-if="appliedUser" class="font-medium text-primary-700 dark:text-primary-300">
        {{ t('opsDiagnostics.sources.switches', { id: appliedUser, n: snapshot.data.switches }) }}
      </p>
      <p v-if="snapshot.partial && !snapshot.outside" class="notice">
        {{ t('opsDiagnostics.partial', { time: time(snapshot.start) + ' – ' + time(snapshot.end) }) }}
      </p>
      <p v-if="snapshot.data.truncated" class="notice">{{ label('truncated') }}</p>
      <p v-if="snapshot.parse_errors" class="notice">{{ t('opsDiagnostics.parse', { n: snapshot.parse_errors }) }}</p>
      <div class="card overflow-hidden">
        <div class="filters flex flex-wrap items-center gap-3 border-b px-4 py-3">
          <label class="relative min-w-0 flex-1">
            <Icon name="search" size="sm" class="field-icon" />
            <input v-model="keyword" type="search" class="input !pl-8" :placeholder="label('search')" :aria-label="label('search')" />
          </label>
          <div class="selects flex gap-3">
            <select v-model="traffic" class="input" :aria-label="label('traffic')">
              <option v-for="key in ['business','automation','all']" :key="key" :value="key">{{ label(key) }}</option>
            </select>
            <select v-model="size" class="input" :aria-label="t('opsDiagnostics.sizeBucket')">
              <option value="">{{ label('sizes') }}</option>
              <option v-for="key in ['>10MB','5-10MB','1-5MB','0-1MB','0','unknown']" :key="key" :value="key">{{ bucket(key) }}</option>
            </select>
          </div>
          <button class="filter-chip" :aria-pressed="size === '>10MB'" @click="size = size === '>10MB' ? '' : '>10MB'">
            &gt; 10 MB
          </button>
          <select v-model="source" class="input" :aria-label="label('ipSource')">
            <option value="">{{ label('allOrigins') }}</option>
            <option value="verified">{{ label('confirmed') }}</option>
            <option value="unknown">{{ label('unconfirmed') }}</option>
          </select>
          <button v-if="filtered" class="action" @click="resetFilters">{{ label('reset') }}</button>
        </div>
        <dl class="stats grid grid-cols-2">
          <div v-for="stat in stats" :key="stat.icon" class="px-5 py-4">
            <dt class="flex items-center gap-2 font-medium text-gray-600 dark:text-dark-300">
              <Icon :name="stat.icon" size="sm" :class="stat.tone" :stroke-width="2" />{{ stat.title }}
            </dt>
            <dd class="mt-1.5 text-[1.75rem] font-semibold leading-tight tracking-tight">{{ number(stat.count) }}</dd>
            <dd class="hint mt-1">{{ stat.detail }}</dd>
          </div>
        </dl>
      </div>

      <SourceDistribution v-if="rows.length" :rows="rows" :total="totals.n" />

      <div class="card overflow-hidden">
        <div class="flex flex-wrap items-center justify-between gap-3 px-5 py-3.5">
          <h2 class="flex items-center gap-2 text-base font-semibold">
            {{ label('groups') }} <span class="hint font-normal">{{ number(rows.length) }}</span>
          </h2>
          <div class="flex flex-wrap items-center gap-3">
            <details class="hint">
              <summary class="cursor-pointer">{{ label('method') }}</summary>
              <p class="mt-2 max-w-lg leading-5">{{ label('note') }}</p>
              <p v-if="!snapshot.outside" class="mt-1">{{ time(snapshot.start) }} – {{ time(snapshot.end) }}</p>
            </details>
            <select v-model="sort" class="input" :aria-label="label('order')">
              <option v-for="key in ['requests','slow','last']" :key="key" :value="key">{{ label(key) }}</option>
            </select>
          </div>
        </div>
        <div v-if="!rows.length" class="flex flex-col items-center gap-3 border-t py-12 text-gray-500 dark:text-dark-400">
          <Icon name="inbox" size="xl" />
          <p role="status">{{ t('opsDiagnostics.empty') }}</p>
          <button v-if="filtered" class="action" @click="resetFilters">{{ label('reset') }}</button>
        </div>
        <table v-else class="w-full table-fixed text-left">
          <thead class="bg-gray-50 text-xs text-gray-500 dark:bg-dark-900/60 dark:text-dark-300">
            <tr>
              <th class="w-[23%]">{{ label('origin') }}</th>
              <th class="w-[20%]">{{ label('route') }}</th>
              <th>{{ label('volume') }}</th>
              <th>{{ label('read') }}</th>
              <th>{{ label('speed') }}</th>
              <th>{{ label('visible') }}</th>
              <th class="w-12"><span class="sr-only">{{ label('details') }}</span></th>
            </tr>
          </thead>
          <tbody v-for="(row, index) in visibleRows" :key="index">
            <tr class="group-row" :class="{ active: expanded === row }">
              <td>
                <div class="flex items-center gap-2">
                  <span class="font-medium">{{ [row.country,row.province,row.city].filter(Boolean).join(' · ') || '—' }}</span>
                  <span v-if="row.source === 'unknown'" class="source">{{ label('unconfirmed') }}</span>
                </div>
                <small>{{ row.isp || '—' }} {{ row.asn ? '· AS' + row.asn : '' }}</small>
                <small v-if="row.exit" class="font-mono">#{{ row.exit }}</small>
              </td>
              <td>
                <div class="font-medium">{{ row.host || '—' }}</div>
                <small>{{ label(row.cdn) }} {{ row.edge }} · {{ bucket(row.size) }}</small>
                <small v-if="sort === 'last'">{{ time(row.last) }}</small>
              </td>
              <td :data-label="label('volume')">
                <span class="font-medium">{{ number(row.requests) }}</span>
                <small :class="{ failure: row.non_200 }">{{ label('non200') }} · {{ number(row.non_200) }}</small>
              </td>
              <td :data-label="label('read')">
                {{ metric(row,'read') }} <span class="text-gray-400">/</span> {{ metric(row,'read','p95') }}
                <small :class="{ slow: row.slow }">≥30s · {{ number(row.slow) }} / {{ number(row.metrics.read?.n ?? 0) }}</small>
              </td>
              <td :data-label="label('speed')">
                {{ metric(row,'kbps') }}
                <small>n = {{ number(row.metrics.kbps?.n ?? 0) }}</small>
              </td>
              <td :data-label="label('visible')">
                {{ metric(row,'visible') }}
                <small>n = {{ number(row.metrics.visible?.n ?? 0) }}</small>
              </td>
              <td>
                <button class="expand" :aria-label="label('details') + ' ' + row.host" :aria-expanded="expanded === row"
                  :aria-controls="'source-detail-' + index" @click="expanded = expanded === row ? undefined : row">
                  <Icon name="chevronDown" size="sm" :class="{ 'rotate-180': expanded === row }" />
                </button>
              </td>
            </tr>
            <tr v-if="expanded === row" :id="'source-detail-' + index" class="detail">
              <td colspan="7">
                <div class="flex flex-wrap gap-x-6 gap-y-2">
                  <span>{{ label(row.kind) }} {{ row.version ? '· IPv' + row.version : '' }}</span>
                  <span>{{ label('peer') }} · {{ row.peer_country || '—' }}</span>
                  <span>{{ label(row.automation ? 'automation' : 'business') }}</span>
                  <span>{{ label('first') }} · {{ time(row.first) }}</span>
                  <span>{{ label('last') }} · {{ time(row.last) }}</span>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
        <button v-if="limit < rows.length" class="action w-full border-t py-4" @click="limit += 50">{{ label('more') }}</button>
      </div>
    </template>
  </section>
</template>

<style scoped>
.sources { container-type: inline-size; }
.hint, small { @apply text-xs text-gray-500 dark:text-dark-400; }
small { @apply mt-1 block; }
small.failure { @apply text-rose-600 dark:text-rose-400; }
small.slow { @apply text-amber-700 dark:text-amber-400; }
.notice { @apply rounded-lg bg-amber-50 px-4 py-2 text-amber-800 dark:bg-amber-950/50 dark:text-amber-300; }
.action { @apply font-medium text-primary-700 hover:underline dark:text-primary-300; }
.query { width: min(100%, 35rem); }
.input { @apply h-9 rounded-lg px-3 py-1 text-sm; }
select.input { @apply w-auto cursor-pointer pr-2; }
.field-icon { @apply pointer-events-none absolute left-2.5 top-2.5 text-gray-400; }
.segment { @apply flex rounded-lg border bg-gray-100 p-0.5 dark:bg-dark-900; }
.segment button { @apply flex-1 rounded-md px-2.5 py-1 text-[13px] font-medium text-gray-600 hover:text-primary-700 dark:text-dark-300; }
.segment button[aria-pressed=true] { @apply bg-white text-primary-700 shadow-sm dark:bg-dark-700 dark:text-primary-300; }
.filter-chip { @apply h-9 rounded-lg border px-3 font-medium hover:border-primary-500; }
.filter-chip[aria-pressed=true] { @apply border-primary-300 bg-primary-50 text-primary-700 dark:border-primary-600 dark:bg-primary-900/40 dark:text-primary-300; }
.view-tab { @apply border-b-2 border-transparent py-2 font-medium text-gray-500 hover:text-primary-700 dark:text-dark-300; }
.view-tab[aria-pressed=true] { @apply border-primary-500 text-primary-700 dark:text-primary-300; }
.stats > div + div { @apply border-l; }
th, td { @apply border-t px-2 py-3 align-middle; overflow-wrap: anywhere; }
th { @apply font-medium; }
th:first-child, td:first-child { @apply pl-5; }
th:nth-child(n+3), td:nth-child(n+3) { @apply text-right; }
.source { @apply shrink-0 rounded bg-gray-100 px-1.5 py-0.5 text-[11px] text-gray-600 dark:bg-dark-700 dark:text-dark-300; }
.expand { @apply grid h-8 w-8 place-items-center rounded-lg text-gray-500 hover:bg-primary-50 hover:text-primary-700 dark:text-dark-300 dark:hover:bg-dark-700; }
.group-row:hover, .group-row.active, .detail { @apply bg-gray-50/80 dark:bg-dark-900/50; }
.detail td { @apply border-0 pb-4 pt-1 text-xs text-gray-600 dark:text-dark-300; }
@container (min-width: 45rem) {
  .stats { grid-template-columns: repeat(4, minmax(0, 1fr)); }
}
@container (max-width: 53rem) {
  .filters label:first-child { flex-basis: 100%; }
  .query { width: 100%; }
  table, tbody, .detail, .detail td { display: block; }
  thead { display: none; }
  .group-row { @apply relative grid grid-cols-4 gap-3 border-t p-4; }
  .group-row td { @apply border-none p-0 text-left; }
  .group-row td:nth-child(-n+2) { @apply col-span-2; }
  .group-row td:nth-child(2) { @apply pr-9; }
  .group-row td:last-child { @apply absolute right-3 top-3; }
  td[data-label]::before { content: attr(data-label); @apply mb-1 block text-xs text-gray-500 dark:text-dark-400; }
}
@container (max-width: 44.99rem) {
  .stats > div { @apply px-4 py-3; }
  .stats > div:nth-child(odd) { border-left: 0; }
  .stats > div:nth-child(n+3) { @apply border-t; }
}
@container (max-width: 34rem) {
  .segment { width: 100%; }
  .segment button { @apply px-1; }
  .filters { @apply grid grid-cols-[auto_1fr_auto] gap-2 p-3; }
  .filters label:first-child { grid-column: 1 / -1; }
  .selects { @apply col-span-full gap-2; }
  .filters select { @apply min-w-0 flex-1 px-1 text-[13px]; }
  .filters select:first-of-type { flex-grow: 1.35; }
  .filters .action { @apply justify-self-end text-xs; }
  .filters > select { @apply w-full; }
  .filters .filter-chip { @apply px-2 text-xs; }
  .stats > div { @apply p-3; }
  .stats dt { @apply gap-1 text-xs; }
  .group-row { @apply grid-cols-2; }
  .group-row td:first-child { @apply pr-8; }
  .group-row td:nth-child(2) { @apply flex flex-wrap items-baseline gap-x-2; }
}
@container (max-width: 20rem) {
  .filters .action { grid-column: 1 / -1; }
  .selects { flex-wrap: wrap; }
  .filters select { flex-basis: 100%; }
}
</style>
