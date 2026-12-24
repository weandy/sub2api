<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getDiagnostics, type DiagnosticSnapshot, type RequestTiming, type Stages, type UploadOverview, type UploadTotals, type Views } from '@/api/admin/opsDiagnostics'

const props = defineProps<{ refreshToken: number; timeRange: string; start: string | null; end: string | null }>()
const { t, locale } = useI18n()
const label = (key: string) => t('opsDiagnostics.' + key)
const tabs = ['stages', 'hoursTab', 'failures', 'edges', 'sizes', 'requests', 'lookup'] as const
const tab = ref<typeof tabs[number]>('stages')
const range = ref('follow')
const snapshot = ref<DiagnosticSnapshot<UploadOverview>>()
const overview = computed(() => snapshot.value?.data)
const totals = computed(() => overview.value?.large)
const loading = ref(false)
const error = ref('')
const stages = ref<Stages>({})
const edges = ref<Record<string, UploadTotals>>({})
const shapes = ref<Record<string, Record<string, number>>>({})
const failures = ref<Record<string, number>>({})
const requests = ref<RequestTiming[]>([])
const expanded = ref(-1)
const mode = ref<'users' | 'upstreams'>('users')
const target = ref('')
const lookupCount = ref<number>()
const lookupError = ref(false)
const stageNames = ['body_read', 'body_decode', 'body_parse', 'auth', 'security_audit', 'user_wait', 'account_wait', 'scheduler', 'write', 'wait_header', 'output', 'body_max_gap_ms', 'tail_wait_ms']
const stageRows = computed(() => stageNames.filter(name => stages.value[name]))
const maxStage = computed(() => Math.max(1, ...stageRows.value.map(name => stages.value[name].p95)))
const time = (v: number) => new Date(v * 1000).toLocaleString(locale.value, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
const ms = (v?: number) => v == null ? '—' : v >= 1000 ? (v / 1000).toFixed(2) + ' s' : v + ' ms'
const percent = (n: number, total: number) => total ? (100 * n / total).toFixed(1) + '%' : '—'
const timeParams = computed((): Record<string, string> => {
  if (range.value !== 'follow') return { time_range: range.value }
  if (props.timeRange !== 'custom') return { time_range: props.timeRange }
  return { start_time: props.start || '', end_time: props.end || '' }
})
const groups = computed(() => tab.value === 'edges'
  ? Object.entries(edges.value).map(([key, row]) => ({ key, name: key === 'unmarked' ? label('unmarked') : key, row }))
  : Object.entries(overview.value?.hours || {}).reverse().map(([key, row]) => ({ key, name: time(Number(key)), row })))
const phaseKeys = ['incomplete', 'disconnected_after_upload', 'after_upload', 'unknown']
const codes = computed(() => Object.keys(failures.value).filter(k => /^\d{3}$/.test(k)))
const sizes = ['0', '0-1MB', '1-5MB', '5-10MB', '10-20MB', '>20MB', 'unknown']
const cards = computed(() => {
  const data = overview.value
  if (!data) return []
  const s = data.large
  return [
    [label('large'), s.requests],
    [label('success'), s.success + ' / ' + s.requests],
    [label('matched'), percent(s.matched, s.requests)],
    [label('slow'), s.ge_60s + ' / ' + s.timed],
    [label('impact'), data.slow_users + ' / ' + data.users]
  ]
})
let controller: AbortController | undefined
let lastFetch = 0

function clearLookup() {
  lookupCount.value = undefined
  lookupError.value = false
  stages.value = {}
}

async function load(lookup = false, retry = true) {
  controller?.abort()
  controller = new AbortController()
  const { signal } = controller
  const params = timeParams.value
  error.value = ''
  expanded.value = -1
  clearLookup()
  if (params.time_range === '30d' || ('start_time' in params && (!params.start_time || !params.end_time || Date.parse(params.end_time) - Date.parse(params.start_time) > 604800000))) {
    error.value = label('unsupported')
    loading.value = false
    return
  }
  loading.value = true
  try {
    const current = await getDiagnostics('overview', params, signal)
    if (signal.aborted) return
    snapshot.value = current
    lastFetch = Date.now()
    if (current.outside) return
    const read = async <K extends keyof Views>(view: K, query = params) => {
      const result = await getDiagnostics(view, query, signal)
      if (signal.aborted || result.until !== current.until || result.start !== current.start || result.end !== current.end) {
        throw new Error('snapshot changed')
      }
      return result.data
    }
    switch (tab.value) {
      case 'stages':
        stages.value = await read('stages')
        break
      case 'requests':
        requests.value = await read('requests')
        break
      case 'edges':
        edges.value = await read('edges')
        break
      case 'failures':
        failures.value = await read('failures')
        break
      case 'sizes':
        shapes.value = await read('shapes')
        break
      case 'lookup':
        if (lookup) {
          const filter = mode.value === 'users' ? 'user_id' : 'account_id'
          const result = await read(mode.value, { ...params, [filter]: target.value })
          if (signal.aborted) return
          stages.value = result.stages
          lookupCount.value = 'large' in result ? result.large.requests : result.requests
        }
        break
    }
  } catch (reason) {
    if (signal.aborted) return
    if (retry && reason instanceof Error && reason.message === 'snapshot changed') {
      await load(lookup, false)
      return
    }
    if (lookup && snapshot.value) lookupError.value = true
    else error.value = label('failed')
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

watch([timeParams, tab], () => { void load() }, { immediate: true })
watch([mode, target], clearLookup)
watch(() => props.refreshToken, () => {
  if (!loading.value && Date.now() - lastFetch > 300000) void load(tab.value === 'lookup' && lookupCount.value !== undefined)
})
onBeforeUnmount(() => controller?.abort())
</script>

<template>
  <section class="diagnostics card p-4 sm:p-6">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h3 class="text-base font-semibold">{{ label('title') }}</h3>
        <p class="hint">{{ label('scope') }} · {{ snapshot ? t('opsDiagnostics.updated', { time: time(snapshot.until) }) : '—' }}</p>
      </div>
      <div class="flex gap-2">
        <select v-model="range" class="input w-auto text-sm" :aria-label="label('range')">
          <option value="follow">{{ label('follow') }}</option>
          <option v-for="n in [1, 6, 24]" :key="n" :value="n + 'h'">{{ t('opsDiagnostics.hours', { n }) }}</option>
          <option value="7d">{{ label('week') }}</option>
        </select>
        <button class="btn btn-secondary text-sm" :disabled="loading" @click="load()">{{ label('refresh') }}</button>
      </div>
    </div>
    <p v-if="error" role="alert" class="mt-4 text-sm text-amber-600">{{ error }}</p>
    <p v-else-if="snapshot?.outside" role="status" class="mt-4 text-sm text-amber-600">{{ label('emptyScope') }}</p>
    <template v-else-if="snapshot && totals && overview">
      <div class="mt-2 text-xs text-amber-600" role="status">
        <p v-if="Date.now() / 1000 - snapshot.until > 1200">{{ label('stale') }}</p>
        <p v-if="snapshot.partial">{{ t('opsDiagnostics.partial', { time: time(snapshot.start) + ' – ' + time(snapshot.end) }) }}</p>
        <p v-if="snapshot.parse_errors">{{ t('opsDiagnostics.parse', { n: snapshot.parse_errors }) }}</p>
      </div>
      <div class="my-4 grid grid-cols-2 gap-3 rounded-xl bg-gray-50 p-4 dark:bg-dark-800 sm:grid-cols-3 lg:grid-cols-5">
        <div v-for="[name, value] in cards" :key="name">
          <p class="hint">{{ name }}</p>
          <p class="mt-1 text-lg font-semibold tabular-nums">{{ value }}</p>
        </div>
      </div>
      <div class="flex flex-wrap gap-1 border-b border-gray-200 pb-2 dark:border-dark-700">
        <button v-for="item in tabs" :key="item" type="button" class="rounded-lg px-3 py-1.5 text-sm font-medium"
          :aria-pressed="tab === item" :class="tab === item ? 'bg-primary-100 text-primary-700 dark:bg-primary-900/40 dark:text-primary-300' : 'text-gray-500 hover:bg-gray-100 dark:hover:bg-dark-700'"
          @click="tab = item">{{ label(item) }}</button>
      </div>
      <p v-if="loading" class="hint mt-4" role="status">{{ label('loading') }}</p>
      <div v-else class="mt-3 overflow-x-auto text-sm">
        <form v-if="tab === 'lookup'" class="mb-4 flex flex-wrap gap-2" @submit.prevent="load(true)">
          <select v-model="mode" class="input w-auto" :aria-label="label('lookup')">
            <option value="users">{{ label('users') }}</option>
            <option value="upstreams">{{ label('upstreams') }}</option>
          </select>
          <input v-model.trim="target" required inputmode="numeric" pattern="[1-9][0-9]*" class="input max-w-40" :aria-label="label(mode)" :placeholder="label(mode)" />
          <button class="btn btn-primary">{{ label('search') }}</button>
          <p v-if="lookupError" class="w-full text-amber-600">{{ label('lookupError') }}</p>
          <p v-if="lookupCount !== undefined" class="hint w-full">{{ t('opsDiagnostics.count', { n: lookupCount }) }} · {{ label('limited') }}</p>
        </form>
        <template v-if="tab === 'stages' || (tab === 'lookup' && lookupCount !== undefined)">
          <table v-if="stageRows.length">
            <thead><tr><th>{{ label('stage') }}</th><th>{{ label('sample') }}</th><th>P50</th><th>P95</th><th>{{ label('maximum') }}</th></tr></thead>
            <tbody><tr v-for="name in stageRows" :key="name">
              <td>{{ label(name) }}<div class="mt-1 h-1.5 overflow-hidden rounded bg-gray-100 dark:bg-dark-700">
                <div class="h-full rounded bg-primary-500" :style="{ width: percent(stages[name].p95, maxStage) }"></div>
              </div></td><td>{{ stages[name].n }}</td><td>{{ ms(stages[name].p50) }}</td><td>{{ ms(stages[name].p95) }}</td><td>{{ ms(stages[name].max) }}</td>
            </tr></tbody>
          </table>
          <p v-else>{{ label('empty') }}</p>
          <p class="hint mt-2">{{ label('stageHint') }}</p>
        </template>
        <template v-else-if="tab === 'hoursTab' || tab === 'edges'">
          <table v-if="groups.length">
            <thead><tr><th>{{ label(tab === 'edges' ? 'node' : 'time') }}</th><th>{{ label('large') }}</th><th>{{ label('success') }}</th><th>{{ label('matched') }}</th>
              <th v-for="n in [30, 60, 120]" :key="n">{{ t('opsDiagnostics.limit', { n }) }}</th><th>{{ label('gap') }}</th></tr></thead>
            <tbody><tr v-for="{ key, name, row } in groups" :key="key">
              <td>{{ name }}</td><td>{{ row.requests }}</td><td>{{ row.success }}</td><td>{{ row.matched }}</td>
              <td>{{ row.ge_30s }}</td><td>{{ row.ge_60s }}</td><td>{{ row.ge_120s }}</td><td>{{ row.gap_ge_5s }}</td>
            </tr></tbody>
          </table>
          <p v-else>{{ label('empty') }}</p>
        </template>
        <div v-else-if="tab === 'failures'">
          <p class="mb-3 font-medium">{{ label('failureCount') }} · {{ totals.requests - totals.success }}</p>
          <div class="grid grid-cols-2 gap-3 lg:grid-cols-4">
            <div v-for="phase in phaseKeys" :key="phase">{{ label(phase === 'unknown' ? 'phaseUnknown' : phase) }} <b>{{ failures[phase] || 0 }}</b></div>
          </div>
          <div class="my-3 flex flex-wrap gap-4"><span v-for="code in codes" :key="code">HTTP {{ code }} · {{ failures[code] }}</span></div>
          <p class="hint">{{ label('unmatchedHint') }}</p>
        </div>
        <div v-else-if="tab === 'sizes'" class="grid gap-5 md:grid-cols-2">
          <div><p class="mb-2 font-medium">{{ label('sizeTitle') }}</p>
            <div v-for="size in sizes" :key="size" class="flex justify-between py-1"><span>{{ size === 'unknown' ? label('sizeUnknown') : size }}</span><b>{{ overview.sizes[size] || 0 }}</b></div>
          </div>
          <div><p class="mb-2 font-medium">{{ label('structure') }}</p>
            <p v-if="!Object.keys(shapes).length">{{ label('empty') }}</p>
            <div v-for="(buckets, name) in shapes" :key="name" class="flex flex-wrap justify-between gap-2 py-1">
              <span>{{ label(String(name)) }}</span><span v-for="(n, bucket) in buckets" :key="bucket">{{ bucket }} × {{ n }}</span>
            </div>
          </div>
        </div>
        <template v-else-if="tab === 'requests'">
          <p class="hint mb-2">{{ label('detailsHint') }}</p>
          <table v-if="requests.length">
            <thead><tr><th>{{ label('time') }}</th><th>{{ label('status') }}</th><th>{{ label('ratio') }}</th><th>{{ label('body_read') }}</th><th>{{ label('write') }}</th><th>{{ label('wait_header') }}</th><th>{{ label('output') }}</th></tr></thead>
            <tbody><template v-for="(row, i) in requests" :key="i">
              <tr class="cursor-pointer hover:bg-gray-50 dark:hover:bg-dark-800" @click="expanded = expanded === i ? -1 : i">
                <td><button :aria-expanded="expanded === i" :title="label('expand')" class="text-primary-600">{{ expanded === i ? '−' : '+' }} {{ time(row.at) }}</button></td>
                <td>{{ row.status }}</td><td>{{ row.ratio == null ? '—' : percent(row.ratio, 1) }}</td><td>{{ ms(row.metrics?.body_read) }}</td>
                <td>{{ ms(row.metrics?.write) }}</td><td>{{ ms(row.metrics?.wait_header) }}</td><td>{{ ms(row.metrics?.output) }}</td>
              </tr>
              <tr v-if="expanded === i"><td colspan="7">
                <div v-if="row.metrics" class="flex flex-wrap gap-4">
                  <span v-for="n in [1, 5, 10, 15, 20]" :key="n">{{ n }} MB · {{ ms(row.metrics['body_' + n + 'mb']) }}</span>
                  <span>{{ label('body_max_gap_ms') }} · {{ ms(row.metrics.body_max_gap_ms) }}</span>
                  <span>{{ label('tail_wait_ms') }} · {{ ms(row.metrics.tail_wait_ms) }}</span>
                </div>
                <span v-else>{{ label('noMatch') }}</span>
              </td></tr>
            </template></tbody>
          </table>
          <p v-else>{{ label('empty') }}</p>
        </template>
      </div>
      <p class="hint mt-4">{{ t('opsDiagnostics.coverage', { complete: totals.complete, timed: totals.timed, users: overview.user_matched }) }} · {{ t('opsDiagnostics.unknown', { n: overview.unmatched_app }) }}</p>
    </template>
    <p v-else class="hint mt-3">{{ label('loading') }}</p>
  </section>
</template>

<style scoped>
.hint { @apply text-xs leading-5 text-gray-500 dark:text-gray-400; }
table { @apply w-full whitespace-nowrap text-right tabular-nums; }
th, td { @apply border-b border-gray-100 px-3 py-2.5 dark:border-dark-700; }
th { @apply text-xs font-medium text-gray-500 dark:text-gray-400; }
th:first-child, td:first-child { @apply pl-0 text-left; }
</style>
