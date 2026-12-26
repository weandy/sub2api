<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { getDiagnostics, type DiagnosticSnapshot, type SourceGroup, type SourceReport } from '@/api/admin/opsDiagnostics'
import {
  TRAFFIC_FILTER_OPTIONS,
  categoryBadgeClass,
  categoryLabelKey,
  formatBytes,
  formatSizeBucket,
  isValidPositiveInt64,
  matchesTrafficFilter,
  resolveTrafficCategory,
  type TrafficFilterValue
} from '../utils/accessLogFormatters'
import OpsAccessLog from './OpsAccessLog.vue'
import SourceDistribution from './SourceDistribution.vue'

const props = defineProps<{ initialUser?: string }>()
const { t, te, locale } = useI18n()
const label = (key: string) => t('opsDiagnostics.sources.' + key)
const safeLabel = (key: string | undefined, fallback = '—') => {
  if (!key) return fallback
  const fullKey = 'opsDiagnostics.sources.' + key
  return te(fullKey) ? t(fullKey) : key
}
const showMethodNote = ref(false)
const user = ref(props.initialUser ?? '')
const analysisRange = ref('24h')
const logRange = ref('24h')
const size = ref('')
const traffic = ref<TrafficFilterValue>('business')
const keyword = ref('')
const sort = ref('requests')
const source = ref('')
const host = ref('')
const hosts = ref<string[]>([])
const showLog = ref(false)
const range = computed(() => showLog.value ? logRange.value : analysisRange.value)
const ranges = computed(() => showLog.value ? ['1h', '6h', '24h', '7d', '30d'] : ['1h', '6h', '24h', '7d', '30d', '60d'])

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
  if (id && !isValidPositiveInt64(id)) {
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
  if (!log) reload()
  else {
    controller?.abort()
    busy.value = false
    error.value = ''
  }
}

function changeRange(value: string) {
  if (range.value === value) return
  if (showLog.value) logRange.value = value
  else {
    analysisRange.value = value
    reload()
  }
}

onMounted(() => {
  void load()
  timer = setInterval(() => {
    if (!document.hidden && !showLog.value && !busy.value && !changedUser.value) void load()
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
    matchesTrafficFilter(row, traffic.value) &&
    (!query || [
      row.host, row.cdn, row.edge, row.country, row.province, row.city, row.isp,
      row.exit, row.asn ? 'AS' + row.asn : ''
    ].join(' ').toLowerCase().includes(query))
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
    {
      icon: 'chart' as const,
      badge: 'bg-primary-50 text-primary-600 dark:bg-primary-900/30 dark:text-primary-400',
      title: t('opsDiagnostics.total'),
      count: n,
      detail: t('opsDiagnostics.sources.unknownCount', { n: number(n - verified) })
    },
    {
      icon: 'upload' as const,
      badge: 'bg-sky-50 text-sky-600 dark:bg-sky-900/30 dark:text-sky-400',
      title: label('large'),
      count: large,
      detail: t('opsDiagnostics.sources.share', { value: percent(large, n) })
    },
    {
      icon: 'clock' as const,
      badge: 'bg-amber-50 text-amber-600 dark:bg-amber-900/30 dark:text-amber-400',
      title: label('slowCount'),
      count: slow,
      detail: t('opsDiagnostics.sources.timed', { n: number(timed), value: percent(slow, timed) })
    },
    {
      icon: 'exclamationCircle' as const,
      badge: 'bg-rose-50 text-rose-600 dark:bg-rose-900/30 dark:text-rose-400',
      title: label('non200'),
      count: errors,
      detail: t('opsDiagnostics.sources.share', { value: percent(errors, n) })
    }
  ]
})

function metric(row: SourceGroup, name: string, stat: 'p50' | 'p95' = 'p50') {
  const value = row.metrics[name]?.[stat]
  return value === undefined ? '—' : (value / 1000).toFixed(2)
}

function bucket(value: string) {
  return formatSizeBucket(value, label('unknown'))
}

function rowCategory(row: SourceGroup) {
  return resolveTrafficCategory(row)
}

function formatGroupBytes(row: SourceGroup) {
  const rx = formatBytes(row.received)
  const tx = formatBytes(row.sent)
  if (!rx && !tx) return null
  return `${label('bytesIn')} ${rx ?? '—'} · ${label('bytesOut')} ${tx ?? '—'}`
}
</script>

<template>
  <section class="sources space-y-4 pb-6 text-sm tabular-nums">
    <!-- 顶部控制台：标题、共享 Host、时间窗与视图切换 -->
    <div class="card overflow-hidden">
      <header class="top-bar flex flex-wrap items-start justify-between gap-4 px-5 pb-4 pt-5">
        <div class="min-w-0">
          <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
            <h1 class="text-xl font-semibold tracking-tight text-gray-900 dark:text-white">{{ label('title') }}</h1>
            <span v-if="!showLog && snapshot" class="inline-flex items-center gap-1.5 rounded-full bg-gray-100 px-2.5 py-0.5 text-xs text-gray-600 dark:bg-dark-700/80 dark:text-dark-300">
              <span class="h-1.5 w-1.5 rounded-full bg-primary-500" aria-hidden="true"></span>
              {{ t('opsDiagnostics.updated', { time: time(snapshot.until) }) }}
            </span>
          </div>
          <p class="mt-1 text-xs text-gray-500 dark:text-dark-400">
            {{ label('subtitle') }}
            <template v-if="!showLog">
              <span aria-hidden="true"> · </span>{{ t('opsDiagnostics.autoRefresh') }}
            </template>
          </p>
        </div>

        <div class="controls flex flex-wrap items-center justify-end gap-2.5">
          <label class="host-picker relative flex min-w-0 items-center">
            <Icon name="globe" size="sm" class="field-icon" />
            <select
              v-model="host"
              class="input !pl-8 !pr-7"
              :aria-label="label('endpoint')"
              @change="!showLog && reload()"
            >
              <option value="">{{ label('allEndpoints') }}</option>
              <option v-for="name in hosts" :key="name" :value="name">{{ name }}</option>
            </select>
          </label>
          <div class="segment" role="group" :aria-label="t('opsDiagnostics.range')">
            <button
              v-for="r in ranges"
              :key="r"
              type="button"
              :aria-pressed="range === r"
              @click="changeRange(r)"
            >{{ r }}</button>
          </div>
        </div>
      </header>

      <div class="sub-nav flex flex-wrap items-center justify-between gap-3 border-t border-gray-100 bg-gray-50/70 px-5 dark:border-dark-700/60 dark:bg-dark-900/40">
        <div class="flex items-center gap-6" role="tablist" :aria-label="label('title')">
          <button
            type="button"
            class="view-tab"
            :aria-pressed="!showLog"
            @click="switchView(false)"
          >
            <Icon name="chart" size="sm" />
            <span>{{ label('analysis') }}</span>
          </button>
          <button
            type="button"
            class="view-tab"
            :aria-pressed="showLog"
            @click="switchView(true)"
          >
            <Icon name="terminal" size="sm" />
            <span>{{ label('logs') }}</span>
          </button>
        </div>

        <form v-if="!showLog" class="user-query flex items-center gap-2 py-2" @submit.prevent="load">
          <label class="relative min-w-0 flex-1">
            <Icon name="user" size="sm" class="field-icon" />
            <input
              v-model="user"
              class="input !h-8 !pl-8 !text-xs"
              inputmode="numeric"
              :aria-label="t('opsDiagnostics.users')"
              :placeholder="label('optional')"
            />
          </label>
          <button class="btn btn-primary !h-8 !gap-1.5 !rounded-lg !px-3 !text-xs" :disabled="busy">
            <Icon :name="busy || !changedUser ? 'refresh' : 'search'" size="xs" :class="{ 'animate-spin': busy }" />
            {{ label(changedUser ? 'query' : 'refresh') }}
          </button>
        </form>
      </div>
    </div>

    <!-- 逐请求日志视图 -->
    <OpsAccessLog v-if="showLog" :host="host" :range="range" @hosts="updateHosts" />

    <!-- 来源分析视图 -->
    <template v-else>
      <div v-if="error" class="notice notice-error flex items-center gap-2.5" role="alert">
        <Icon name="exclamationCircle" size="sm" class="shrink-0" />
        <span>{{ error }}</span>
      </div>

      <div v-if="busy && !snapshot" class="card space-y-4 p-6" role="status">
        <div class="flex items-center gap-2 text-xs text-gray-500 dark:text-dark-400">
          <span class="spinner !h-4 !w-4 text-primary-500" aria-hidden="true"></span>
          <span>{{ t('opsDiagnostics.loading') }}</span>
        </div>
        <div class="grid grid-cols-2 gap-4 sm:grid-cols-4">
          <div v-for="i in 4" :key="i" class="space-y-2">
            <div class="skeleton h-3.5 w-20"></div>
            <div class="skeleton h-7 w-28"></div>
            <div class="skeleton h-3 w-24"></div>
          </div>
        </div>
        <div class="space-y-2.5 pt-2">
          <div v-for="i in 4" :key="i" class="skeleton h-10 w-full"></div>
        </div>
      </div>

      <template v-if="snapshot">
        <div v-if="appliedUser" class="flex flex-wrap items-center gap-2 rounded-xl border border-primary-200/80 bg-primary-50/70 px-4 py-2.5 text-sm font-medium text-primary-800 dark:border-primary-800/60 dark:bg-primary-950/30 dark:text-primary-200">
          <Icon name="swap" size="sm" class="shrink-0 text-primary-600 dark:text-primary-400" />
          <span>{{ t('opsDiagnostics.sources.switches', { id: appliedUser, n: snapshot.data.switches }) }}</span>
        </div>

        <div v-if="(snapshot.partial && !snapshot.outside) || snapshot.data.truncated || snapshot.parse_errors" class="space-y-2">
          <p v-if="snapshot.partial && !snapshot.outside" class="notice flex items-center gap-2">
            <Icon name="infoCircle" size="sm" class="shrink-0" />
            <span>{{ t('opsDiagnostics.partial', { time: time(snapshot.start) + ' – ' + time(snapshot.end) }) }}</span>
          </p>
          <p v-if="snapshot.data.truncated" class="notice flex items-center gap-2">
            <Icon name="exclamationTriangle" size="sm" class="shrink-0" />
            <span>{{ label('truncated') }}</span>
          </p>
          <p v-if="snapshot.parse_errors" class="notice flex items-center gap-2">
            <Icon name="exclamationTriangle" size="sm" class="shrink-0" />
            <span>{{ t('opsDiagnostics.parse', { n: snapshot.parse_errors }) }}</span>
          </p>
        </div>

        <div class="card overflow-hidden">
          <!-- 分类快捷栏 + 细粒度筛选栏 -->
          <div class="border-b border-gray-100 bg-gray-50/60 px-4 py-3 dark:border-dark-700/60 dark:bg-dark-900/30">
            <div class="flex flex-wrap items-center gap-1.5" role="group" :aria-label="label('traffic')">
              <button
                v-for="option in TRAFFIC_FILTER_OPTIONS"
                :key="option.value"
                type="button"
                class="traffic-pill"
                :aria-pressed="traffic === option.value"
                @click="traffic = option.value"
              >
                {{ label(option.labelKey) }}
              </button>
            </div>
            <div class="filters mt-3 flex flex-wrap items-center gap-2.5">
              <label class="relative min-w-0 flex-1">
                <Icon name="search" size="sm" class="field-icon" />
                <input
                  v-model="keyword"
                  type="search"
                  class="input !pl-8"
                  :placeholder="label('search')"
                  :aria-label="label('search')"
                />
              </label>
              <div class="selects flex gap-2.5">
                <select v-model="size" class="input" :aria-label="t('opsDiagnostics.sizeBucket')">
                  <option value="">{{ label('sizes') }}</option>
                  <option v-for="key in ['>10MB', '5-10MB', '1-5MB', '0-1MB', '0', 'unknown']" :key="key" :value="key">
                    {{ bucket(key) }}
                  </option>
                </select>
                <select v-model="source" class="input" :aria-label="label('ipSource')">
                  <option value="">{{ label('allOrigins') }}</option>
                  <option value="verified">{{ label('confirmed') }}</option>
                  <option value="unknown">{{ label('unconfirmed') }}</option>
                </select>
              </div>
              <button
                type="button"
                class="filter-chip"
                :aria-pressed="size === '>10MB'"
                @click="size = size === '>10MB' ? '' : '>10MB'"
              >
                &gt; 10 MB
              </button>
              <button v-if="filtered" type="button" class="action" @click="resetFilters">{{ label('reset') }}</button>
            </div>
          </div>

          <!-- 4 列核心指标 -->
          <dl class="stats grid grid-cols-2">
            <div v-for="stat in stats" :key="stat.icon" class="px-5 py-4">
              <dt class="flex items-center gap-2 text-xs font-medium text-gray-600 dark:text-dark-300">
                <span class="grid h-6 w-6 shrink-0 place-items-center rounded-lg" :class="stat.badge">
                  <Icon :name="stat.icon" size="xs" :stroke-width="2" />
                </span>
                <span>{{ stat.title }}</span>
              </dt>
              <dd class="mt-2 text-[1.65rem] font-semibold leading-tight tracking-tight text-gray-900 dark:text-white">
                {{ number(stat.count) }}
              </dd>
              <dd class="hint mt-1">{{ stat.detail }}</dd>
            </div>
          </dl>
        </div>

        <SourceDistribution v-if="rows.length" :rows="rows" :total="totals.n" />

        <div class="card overflow-hidden">
          <div class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-100 px-5 py-3.5 dark:border-dark-700/60">
            <h2 class="flex items-center gap-2 text-sm font-semibold text-gray-900 dark:text-white">
              {{ label('groups') }}
              <span class="rounded-full bg-gray-100 px-2 py-0.5 text-xs font-medium text-gray-600 dark:bg-dark-700 dark:text-dark-300">
                {{ number(rows.length) }}
              </span>
            </h2>
            <div class="flex flex-wrap items-center gap-3">
              <button
                type="button"
                class="inline-flex items-center gap-1 text-xs font-medium text-gray-500 transition-colors hover:text-gray-800 dark:text-dark-400 dark:hover:text-gray-200"
                :aria-expanded="showMethodNote"
                @click="showMethodNote = !showMethodNote"
              >
                <Icon name="infoCircle" size="xs" />
                <span>{{ label('method') }}</span>
              </button>
              <select v-model="sort" class="input !h-8 !text-xs" :aria-label="label('order')">
                <option v-for="key in ['requests', 'slow', 'last']" :key="key" :value="key">{{ label(key) }}</option>
              </select>
            </div>
          </div>

          <div
            v-if="showMethodNote"
            class="border-b border-gray-100 bg-gray-50/80 px-5 py-3 text-xs leading-5 text-gray-600 dark:border-dark-700/60 dark:bg-dark-900/40 dark:text-dark-300"
          >
            <p>{{ label('note') }}</p>
            <p v-if="!snapshot.outside" class="mt-1 font-mono text-[11px] text-gray-500 dark:text-dark-400">
              {{ time(snapshot.start) }} – {{ time(snapshot.end) }}
            </p>
          </div>

          <div v-if="!rows.length" class="flex flex-col items-center gap-3 py-14 text-gray-500 dark:text-dark-400">
            <Icon name="inbox" size="xl" class="text-gray-300 dark:text-dark-600" />
            <p role="status">{{ t('opsDiagnostics.empty') }}</p>
            <button v-if="filtered" type="button" class="action" @click="resetFilters">{{ label('reset') }}</button>
          </div>

          <table v-else class="w-full table-fixed text-left">
            <thead class="bg-gray-50/80 text-xs text-gray-500 dark:bg-dark-900/60 dark:text-dark-300">
              <tr>
                <th class="w-[24%]">{{ label('origin') }}</th>
                <th class="w-[23%]">{{ label('route') }}</th>
                <th>{{ label('volume') }}</th>
                <th>{{ label('read') }}</th>
                <th>{{ label('speed') }}</th>
                <th>{{ label('visible') }}</th>
                <th class="w-11"><span class="sr-only">{{ label('details') }}</span></th>
              </tr>
            </thead>
            <tbody v-for="(row, index) in visibleRows" :key="index">
              <tr class="group-row" :class="{ active: expanded === row }">
                <td>
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span class="font-medium text-gray-900 dark:text-gray-100">
                      {{ [row.country, row.province, row.city].filter(Boolean).join(' · ') || '—' }}
                    </span>
                    <span v-if="row.source === 'unknown'" class="source">{{ label('unconfirmed') }}</span>
                  </div>
                  <small>{{ row.isp || '—' }} {{ row.asn ? '· AS' + row.asn : '' }}</small>
                  <small v-if="row.exit" class="font-mono">#{{ row.exit }}</small>
                </td>
                <td>
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span class="font-medium text-gray-900 dark:text-gray-100">{{ row.host || '—' }}</span>
                    <span
                      class="inline-flex items-center rounded-md px-1.5 py-0.5 text-[11px] font-medium ring-1 ring-inset"
                      :class="categoryBadgeClass(rowCategory(row))"
                    >
                      {{ label(categoryLabelKey(rowCategory(row))) }}
                    </span>
                  </div>
                  <small>{{ safeLabel(row.cdn) }} {{ row.edge }} · {{ bucket(row.size) }}</small>
                  <small v-if="sort === 'last'">{{ time(row.last) }}</small>
                </td>
                <td :data-label="label('volume')">
                  <span class="font-medium text-gray-900 dark:text-gray-100">{{ number(row.requests) }}</span>
                  <small :class="{ failure: row.non_200 }">{{ label('non200') }} · {{ number(row.non_200) }}</small>
                </td>
                <td :data-label="label('read')">
                  {{ metric(row, 'read') }} <span class="text-gray-400">/</span> {{ metric(row, 'read', 'p95') }}
                  <small :class="{ slow: row.slow }">≥30s · {{ number(row.slow) }} / {{ number(row.metrics.read?.n ?? 0) }}</small>
                </td>
                <td :data-label="label('speed')">
                  {{ metric(row, 'kbps') }}
                  <small>n = {{ number(row.metrics.kbps?.n ?? 0) }}</small>
                </td>
                <td :data-label="label('visible')">
                  {{ metric(row, 'visible') }}
                  <small>n = {{ number(row.metrics.visible?.n ?? 0) }}</small>
                </td>
                <td>
                  <button
                    type="button"
                    class="expand"
                    :aria-label="label('details') + ' ' + row.host"
                    :aria-expanded="expanded === row"
                    :aria-controls="'source-detail-' + index"
                    @click="expanded = expanded === row ? undefined : row"
                  >
                    <Icon name="chevronDown" size="sm" class="transition-transform duration-150" :class="{ 'rotate-180': expanded === row }" />
                  </button>
                </td>
              </tr>
              <tr v-if="expanded === row" :id="'source-detail-' + index" class="detail">
                <td colspan="7">
                  <div class="flex flex-wrap items-center gap-x-6 gap-y-2 py-1">
                    <span>{{ label('category') }} · {{ label(categoryLabelKey(rowCategory(row))) }}</span>
                    <span>{{ safeLabel(row.kind) }} {{ row.version ? '· IPv' + row.version : '' }}</span>
                    <span>{{ label('peer') }} · {{ row.peer_country || '—' }}</span>
                    <span v-if="formatGroupBytes(row)">{{ label('trafficBytes') }} · {{ formatGroupBytes(row) }}</span>
                    <span>{{ label('first') }} · {{ time(row.first) }}</span>
                    <span>{{ label('last') }} · {{ time(row.last) }}</span>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>

          <button
            v-if="limit < rows.length"
            type="button"
            class="action w-full border-t border-gray-100 py-3.5 text-center transition-colors hover:bg-gray-50 dark:border-dark-700/60 dark:hover:bg-dark-800/60"
            @click="limit += 50"
          >
            {{ label('more') }}
          </button>
        </div>
      </template>
    </template>
  </section>
</template>

<style scoped>
.sources { container-type: inline-size; }
.hint, small { @apply text-xs text-gray-500 dark:text-dark-400; }
small { @apply mt-1 block; }
small.failure { @apply text-rose-600 dark:text-rose-400; }
small.slow { @apply text-amber-700 dark:text-amber-400; }
.notice { @apply rounded-xl border border-amber-200/80 bg-amber-50/90 px-4 py-2.5 text-xs text-amber-900 dark:border-amber-800/50 dark:bg-amber-950/40 dark:text-amber-200; }
.notice-error { @apply border-rose-200/80 bg-rose-50/90 text-rose-800 dark:border-rose-800/50 dark:bg-rose-950/40 dark:text-rose-200; }
.action { @apply text-xs font-medium text-primary-700 transition-colors hover:text-primary-800 hover:underline dark:text-primary-300 dark:hover:text-primary-200; }
.input { @apply h-9 rounded-lg px-3 py-1 text-sm; }
select.input { @apply w-auto cursor-pointer pr-2; }
.field-icon { @apply pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-gray-400 dark:text-dark-400; }
.segment { @apply flex rounded-lg border border-gray-200 bg-gray-100/90 p-0.5 dark:border-dark-700 dark:bg-dark-900; }
.segment button { @apply flex-1 rounded-md px-2.5 py-1 text-xs font-medium text-gray-600 transition-all hover:text-gray-900 dark:text-dark-300 dark:hover:text-white; }
.segment button[aria-pressed=true] { @apply bg-white text-primary-700 shadow-sm dark:bg-dark-700 dark:text-primary-300; }
.traffic-pill { @apply rounded-lg border border-transparent px-2.5 py-1 text-xs font-medium text-gray-600 transition-colors hover:bg-white hover:text-gray-900 dark:text-dark-300 dark:hover:bg-dark-800 dark:hover:text-white; }
.traffic-pill[aria-pressed=true] { @apply border-primary-200 bg-white text-primary-700 shadow-sm dark:border-primary-700/60 dark:bg-dark-800 dark:text-primary-300; }
.filter-chip { @apply h-9 rounded-lg border border-gray-200 bg-white px-3 text-xs font-medium text-gray-700 transition-colors hover:border-primary-400 hover:text-primary-700 dark:border-dark-600 dark:bg-dark-800 dark:text-gray-200 dark:hover:border-primary-500; }
.filter-chip[aria-pressed=true] { @apply border-primary-300 bg-primary-50 text-primary-700 dark:border-primary-600 dark:bg-primary-900/40 dark:text-primary-300; }
.view-tab { @apply -mb-px inline-flex items-center gap-1.5 border-b-2 border-transparent py-3 text-sm font-medium text-gray-500 transition-colors hover:text-gray-900 dark:text-dark-300 dark:hover:text-white; }
.view-tab[aria-pressed=true] { @apply border-primary-500 text-primary-700 dark:text-primary-300; }
.user-query { width: min(100%, 17.5rem); }
.stats > div + div { @apply border-l border-gray-100 dark:border-dark-700/60; }
th, td { @apply border-t border-gray-100 px-2.5 py-3 align-middle dark:border-dark-700/60; overflow-wrap: anywhere; }
th { @apply border-t-0 font-medium; }
th:first-child, td:first-child { @apply pl-5; }
th:nth-child(n+3), td:nth-child(n+3) { @apply text-right; }
.source { @apply shrink-0 rounded-md bg-amber-50 px-1.5 py-0.5 text-[11px] font-medium text-amber-800 ring-1 ring-inset ring-amber-200/80 dark:bg-amber-900/30 dark:text-amber-300 dark:ring-amber-700/50; }
.expand { @apply grid h-8 w-8 place-items-center rounded-lg text-gray-400 transition-colors hover:bg-primary-50 hover:text-primary-700 dark:text-dark-400 dark:hover:bg-dark-700 dark:hover:text-primary-300; }
.group-row { @apply transition-colors duration-150; }
.group-row:hover, .group-row.active, .detail { @apply bg-gray-50/80 dark:bg-dark-900/45; }
.detail td { @apply border-0 pb-4 pt-1 text-xs text-gray-600 dark:text-dark-300; }

@container (min-width: 45rem) {
  .stats { grid-template-columns: repeat(4, minmax(0, 1fr)); }
}
@container (max-width: 53rem) {
  .controls { width: 100%; justify-content: flex-start; }
  .filters label:first-child { flex-basis: 100%; }
  table, tbody, .detail, .detail td { display: block; }
  thead { display: none; }
  .group-row { @apply relative grid grid-cols-4 gap-3 border-t border-gray-100 p-4 dark:border-dark-700/60; }
  .group-row td { @apply border-none p-0 text-left; }
  .group-row td:nth-child(-n+2) { @apply col-span-2; }
  .group-row td:nth-child(2) { @apply pr-9; }
  .group-row td:last-child { @apply absolute right-3 top-3; }
  td[data-label]::before { content: attr(data-label); @apply mb-1 block text-xs text-gray-500 dark:text-dark-400; }
}
@container (max-width: 44.99rem) {
  .stats > div { @apply px-4 py-3; }
  .stats > div:nth-child(odd) { border-left: 0; }
  .stats > div:nth-child(n+3) { @apply border-t border-gray-100 dark:border-dark-700/60; }
}
@container (max-width: 34rem) {
  .top-bar { @apply px-4 pb-3 pt-4; }
  .sub-nav { @apply px-4; }
  .host-picker { width: 100%; }
  .host-picker select { width: 100%; }
  .segment { width: 100%; }
  .segment button { @apply px-1; }
  .user-query { width: 100%; }
  .filters { @apply grid grid-cols-[auto_1fr_auto] gap-2; }
  .filters label:first-child { grid-column: 1 / -1; }
  .selects { @apply col-span-full gap-2; }
  .filters select { @apply min-w-0 flex-1 px-2 text-xs; }
  .filters .action { @apply justify-self-end text-xs; }
  .filters .filter-chip { @apply px-2.5 text-xs; }
  .stats > div { @apply p-3; }
  .stats dt { @apply gap-1.5 text-xs; }
  .group-row { @apply grid-cols-2; }
  .group-row td:first-child { @apply pr-8; }
}
@container (max-width: 22rem) {
  .filters .action { grid-column: 1 / -1; }
  .selects { flex-wrap: wrap; }
  .filters select { flex-basis: 100%; }
}
</style>
