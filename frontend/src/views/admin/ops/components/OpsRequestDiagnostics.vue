<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatDateTimeLocalInput, parseDateTimeLocalInput } from '@/utils/format'
import { getDiagnostics, type DiagnosticSnapshot, type RequestTiming, type Stages, type UploadOverview, type UploadProfile, type UploadTotals, type Views } from '@/api/admin/opsDiagnostics'

import OpsWaitFactors from './OpsWaitFactors.vue'

type LookupMode = 'users' | 'upstreams'
const props = defineProps<{ initialLookup?: { mode: LookupMode; id: string } }>()
const { t, locale } = useI18n()
const label = (key: string) => t('opsDiagnostics.' + key)
const tabs = ['stages', 'firstByte', 'speed', 'hoursTab', 'failures', 'edges', 'sizes', 'requests', 'lookup'] as const
const tab = ref<typeof tabs[number]>(props.initialLookup ? 'lookup' : 'stages')
const range = ref('24h')
const draftStart = ref('')
const draftEnd = ref('')
const invalidRange = ref(false)
const timeParams = ref<Record<string, string>>({ time_range: '24h' })
const snapshot = ref<DiagnosticSnapshot<UploadOverview>>()
const edgeSnapshot = ref<DiagnosticSnapshot<Views['edges']>>()
const overview = computed(() => snapshot.value?.data)
const totals = computed(() => overview.value?.large)
const upload = computed(() => totals.value?.upload)
function deltaMB(value: number | null) {
  return value == null ? '—' : (value > 0 ? '+' : '') + (value / 1e6).toFixed(2)
}
const stallGroups = ['both', 'repeated', 'periodic', 'irregular', 'insufficient', 'none', 'truncated', 'missing'] as const
const speedBands = ['< 0.5', '0.5 – < 1', '1 – < 2', '2 – < 5', '≥ 5']
const cohorts = computed(() => {
  const data = upload.value
  if (!data) return []
  return [
    { name: '< 1 MB/s', stats: data.below_1, samples: data.samples },
    { name: '< 0.5 MB/s', stats: data.below_0_5, samples: data.samples },
    { name: label('slow'), stats: data.ge_60s, samples: totals.value?.timed ?? 0 }
  ]
})
const loading = ref(false)
const error = ref('')
const stages = ref<Stages>({})
const edges = ref<Record<string, UploadTotals>>({})
const shapes = ref<Record<string, Record<string, number>>>({})
const failures = ref<Record<string, number>>({})
const requests = ref<RequestTiming[]>([])
const expanded = ref(-1)
const mode = ref<LookupMode>(props.initialLookup?.mode ?? 'users')
const target = ref(props.initialLookup?.id ?? '')
const submitted = ref(!!props.initialLookup)
const lookupCount = ref<number>()
const accountFactors = ref<UploadOverview['wait_factors']>()
const userProfiles = ref<UploadProfile[]>([])
const lookupError = ref(false)
const stageNames = ['body_read', 'body_decode', 'body_parse', 'auth', 'security_audit', 'user_wait', 'account_wait', 'scheduler', 'connect', 'write', 'wait_header', 'wait_byte', 'header_read', 'header_to_frame', 'frame_to_visible', 'output', 'body_max_gap_ms', 'tail_wait_ms']
const stageRows = computed(() => stageNames.filter(name => stages.value[name]))
const maxStage = computed(() => Math.max(1, ...stageRows.value.map(name => stages.value[name].p95)))
const time = (v: number) => new Date(v * 1000).toLocaleString(locale.value, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
const ms = (v?: number | null) => v == null ? '—' : v >= 1000 ? (v / 1000).toFixed(2) + ' s' : v + ' ms'
const percent = (n: number, total: number) => total ? (100 * n / total).toFixed(1) + '%' : '—'
const totalRequests = computed(() => Object.values(overview.value?.sizes ?? {}).reduce((sum, n) => sum + n, 0))
const groups = computed(() => tab.value === 'edges'
  ? Object.entries(edges.value).filter(([, row]) => row.requests > 0).map(([key, row]) => ({ key, name: key === 'unmarked' ? label('unmarked') : key, row }))
  : Object.entries(overview.value?.hours || {}).reverse().map(([key, row]) => ({ key, name: time(Number(key)), row })))
const phaseKeys = ['incomplete', 'disconnected_after_upload', 'after_upload', 'unknown']
const codes = computed(() => Object.keys(failures.value).filter(k => /^\d{3}$/.test(k)))
const sizes = ['0', '0-1MB', '1-5MB', '5-10MB', '10-20MB', '>20MB', 'unknown']
const profiles = computed(() => {
  const rows = tab.value === 'lookup' ? [...userProfiles.value] : Object.values(edges.value).flatMap(row => row.profiles ?? [])
  return rows.sort((a, b) => sizes.indexOf(a.size) - sizes.indexOf(b.size) || a.edge.localeCompare(b.edge))
})
const speed = (v?: number) => v == null ? '—' : v < 0.001 ? '< 0.001' : v.toFixed(3)
const cards = computed(() => {
  const data = overview.value
  if (!data) return []
  const s = data.large
  return [
    { name: label('total'), value: totalRequests.value, detail: 'Responses' },
    { name: label('large'), value: s.requests, detail: percent(s.requests, totalRequests.value) },
    { name: label('success'), value: percent(s.success, s.requests), detail: s.success + ' / ' + s.requests },
    { name: label('slow'), value: percent(s.ge_60s, s.timed), detail: s.ge_60s + ' / ' + s.timed },
    { name: label('impact'), value: data.slow_users + ' / ' + data.users, detail: percent(data.slow_users, data.users) }
  ]
})
let controller: AbortController | undefined
let timer: number
const refreshInterval = 5 * 60 * 1000

function changeRange() {
  invalidRange.value = false
  if (range.value === 'custom') {
    const now = Date.now() / 1000
    draftStart.value = formatDateTimeLocalInput(snapshot.value?.start || now - 86400)
    draftEnd.value = formatDateTimeLocalInput(snapshot.value?.end || now)
    return
  }
  timeParams.value = { time_range: range.value }
}

function applyCustomRange() {
  const start = parseDateTimeLocalInput(draftStart.value)
  const end = parseDateTimeLocalInput(draftEnd.value)
  if (start == null || end == null || end <= start || end - start > 7 * 86400) {
    invalidRange.value = true
    return
  }
  invalidRange.value = false
  timeParams.value = {
    start_time: new Date(start * 1000).toISOString(),
    end_time: new Date(end * 1000).toISOString()
  }
}

function clearLookup() {
  lookupCount.value = undefined
  accountFactors.value = undefined
  userProfiles.value = []
  lookupError.value = false
  stages.value = {}
}

function submitLookup() {
  submitted.value = true
  void load()
}

async function load(retry = true) {
  controller?.abort()
  controller = new AbortController()
  const { signal } = controller
  const params = timeParams.value
  error.value = ''
  expanded.value = -1
  clearLookup()
  edgeSnapshot.value = undefined
  let queryingTarget = false
  loading.value = true
  try {
    const current = await getDiagnostics('overview', params, signal)
    if (signal.aborted) return
    snapshot.value = current
    if (current.outside) return
    const read = async <K extends keyof Views>(view: K, query = params) => {
      const result = await getDiagnostics(view, query, signal)
      if (signal.aborted || result.until !== current.until || result.start !== current.start || result.end !== current.end) {
        throw new Error('snapshot changed')
      }
      if (view === 'edges') edgeSnapshot.value = result as DiagnosticSnapshot<Views['edges']>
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
        if (submitted.value) {
          queryingTarget = true
          const filter = mode.value === 'users' ? 'user_id' : 'account_id'
          const result = await read(mode.value, { ...params, [filter]: target.value })
          if (signal.aborted) return
          stages.value = result.stages
          if ('large' in result) userProfiles.value = result.profiles ?? []
          else accountFactors.value = result.wait_factors
          lookupCount.value = 'large' in result ? result.large.requests : result.requests
        }
        break
    }
  } catch (reason) {
    if (signal.aborted) return
    if (retry && reason instanceof Error && reason.message === 'snapshot changed') {
      await load(false)
      return
    }
    if (queryingTarget) lookupError.value = true
    else error.value = label('failed')
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

watch([timeParams, tab], ([params], [previous]) => {
  if (params !== previous) snapshot.value = undefined
  void load()
}, { immediate: true })
watch([mode, target], () => {
  submitted.value = false
  clearLookup()
})
onMounted(() => {
  timer = window.setInterval(() => {
    if (!loading.value) void load()
  }, refreshInterval)
})
onBeforeUnmount(() => {
  window.clearInterval(timer)
  controller?.abort()
})
</script>

<template>
  <section class="diagnostics space-y-4 pb-6">
    <div class="card flex flex-wrap items-center justify-between gap-3 p-4 sm:px-6">
      <div>
        <h1 class="text-lg font-semibold">{{ label('scope') }}</h1>
        <p class="hint">
          {{ label('autoRefresh') }}
          <span v-if="snapshot"> · {{ t('opsDiagnostics.updated', { time: time(snapshot.until) }) }}</span>
        </p>
      </div>
      <div class="flex flex-wrap gap-2">
        <select v-model="range" class="input w-auto text-sm" :aria-label="label('range')" @change="changeRange">
          <option v-for="preset in ['5m', '30m', '1h', '6h', '24h', '7d', 'custom']" :key="preset" :value="preset">
            {{ t('admin.ops.timeRange.' + preset) }}
          </option>
        </select>
        <button class="btn btn-secondary text-sm" :disabled="loading" @click="load()">{{ label('refresh') }}</button>
      </div>
      <form v-if="range === 'custom'" class="flex w-full flex-wrap items-end gap-3" @submit.prevent="applyCustomRange">
        <label class="text-sm">{{ t('admin.ops.customTimeRange.startTime') }}
          <input v-model="draftStart" type="datetime-local" class="input mt-1 block" required />
        </label>
        <label class="text-sm">{{ t('admin.ops.customTimeRange.endTime') }}
          <input v-model="draftEnd" type="datetime-local" class="input mt-1 block" required />
        </label>
        <button class="btn btn-primary">{{ label('apply') }}</button>
        <p v-if="invalidRange" role="alert" class="text-sm text-amber-600">{{ label('unsupported') }}</p>
      </form>
      <p v-if="range === 'custom' && snapshot && !snapshot.outside" class="hint w-full">
        {{ label('applied') }} · {{ time(snapshot.start) }} – {{ time(snapshot.end) }}
      </p>
    </div>
    <p v-if="error" role="alert" class="mt-4 text-sm text-amber-600">{{ error }}</p>
    <p v-else-if="snapshot?.outside" role="status" class="mt-4 text-sm text-amber-600">{{ label('emptyScope') }}</p>
    <template v-else-if="snapshot && totals && overview">
      <div v-if="snapshot.partial || snapshot.parse_errors || Date.now() / 1000 - snapshot.until > 1200" class="text-xs text-amber-600" role="status">
        <p v-if="Date.now() / 1000 - snapshot.until > 1200">{{ label('stale') }}</p>
        <p v-if="snapshot.partial">{{ t('opsDiagnostics.partial', { time: time(snapshot.start) + ' – ' + time(snapshot.end) }) }}</p>
        <p v-if="snapshot.parse_errors">{{ t('opsDiagnostics.parse', { n: snapshot.parse_errors }) }}</p>
      </div>
      <div class="grid grid-cols-2 gap-3 sm:grid-cols-3 xl:grid-cols-5">
        <div v-for="card in cards" :key="card.name" class="card p-4 tabular-nums">
          <p class="hint">{{ card.name }}</p>
          <p class="my-1 text-2xl font-semibold">{{ card.value }}</p>
          <p class="hint">{{ card.detail }}</p>
        </div>
      </div>
      <div class="card min-w-0 p-4 sm:p-6">
        <p v-if="overview.excluded_probes" class="hint mb-2">
          {{ t('opsDiagnostics.probeNote', { ...overview.excluded_probes }) }}
        </p>
        <p v-if="overview.upload_coverage" class="hint mb-3">
          {{ t('opsDiagnostics.allCoverage', { ...overview.upload_coverage }) }}
          <span v-if="overview.upload_coverage.since"> · {{ t('opsDiagnostics.profileSince', { time: time(overview.upload_coverage.since) }) }}</span>
          <span v-if="overview.upload_coverage.compact_since && snapshot.start < overview.upload_coverage.compact_since">
            · {{ t('opsDiagnostics.compactSince', { time: time(overview.upload_coverage.compact_since) }) }}
          </span>
        </p>
        <div class="flex flex-wrap gap-1 border-b border-gray-200 pb-2 dark:border-dark-700">
          <button v-for="item in tabs" :key="item" type="button" class="rounded-lg px-3 py-1.5 text-sm font-medium"
            :aria-pressed="tab === item" :class="tab === item ? 'bg-primary-100 text-primary-700 dark:bg-primary-900/40 dark:text-primary-300' : 'text-gray-500 hover:bg-gray-100 dark:hover:bg-dark-700'"
            @click="tab = item">{{ label(item) }}</button>
        </div>
        <div class="mt-3 overflow-x-auto text-sm">
          <form v-if="tab === 'lookup'" class="mb-4 flex flex-wrap gap-2" @submit.prevent="submitLookup">
            <select v-model="mode" class="input w-auto" :aria-label="label('lookup')" :disabled="loading">
              <option value="users">{{ label('users') }}</option>
              <option value="upstreams">{{ label('upstreams') }}</option>
            </select>
            <input v-model.trim="target" required :disabled="loading" inputmode="numeric" pattern="[1-9][0-9]*" class="input max-w-40" :aria-label="label(mode)" :placeholder="label(mode)" />
            <button class="btn btn-primary" :disabled="loading">{{ label('search') }}</button>
            <p v-if="lookupError" class="w-full text-amber-600">{{ label('lookupError') }}</p>
            <p v-if="lookupCount !== undefined" class="hint w-full">{{ t('opsDiagnostics.count', { n: lookupCount }) }} · {{ label('limited') }}</p>
          </form>
          <OpsWaitFactors v-if="!loading && tab === 'lookup' && accountFactors" :data="accountFactors" class="mb-6" />
          <section v-if="!loading && tab === 'edges' && edgeSnapshot?.cdn_pairs?.length" class="mb-6">
            <h3 class="font-semibold">{{ label('pairTitle') }}</h3>
            <p class="hint mt-1">{{ label('pairRule') }}</p>
            <div class="mt-3 grid gap-3 xl:grid-cols-2">
              <article v-for="row in edgeSnapshot.cdn_pairs" :key="String(row.large)"
                class="rounded-xl border border-gray-200 p-4 tabular-nums dark:border-dark-700">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <strong>{{ row.large ? '> 10 MB' : '≤ 10 MB' }}</strong>
                  <span class="hint">{{ t('opsDiagnostics.pairCounts', { ...row }) }}</span>
                </div>
                <div class="mt-3 grid grid-cols-3 items-center gap-2 text-right">
                  <span></span>
                  <span>Cloudflare · {{ row.cloudflare }}</span><span>Dooki · {{ row.dooki }}</span>
                  <span class="hint text-left">{{ label('pairRead') }}</span>
                  <strong>{{ ms(row.cloudflare_ms) }}</strong><strong>{{ ms(row.dooki_ms) }}</strong>
                  <span class="hint text-left">{{ label('pairVisible') }} ({{ row.visible_pairs }})</span>
                  <span>{{ ms(row.cloudflare_visible) }}</span><span>{{ ms(row.dooki_visible) }}</span>
                </div>
                <p class="mt-3 border-t border-gray-100 pt-2 dark:border-dark-700">
                  <span v-if="row.delta_pct == null" class="hint">{{ label('pairEmpty') }}</span>
                  <template v-else>
                    {{ label('pairChange') }} <b>{{ row.delta_pct > 0 ? '+' : '' }}{{ row.delta_pct.toFixed(1) }}%</b>
                    <span v-if="row.users < 3 || row.pairs < 10" class="ml-2 text-xs text-amber-600 dark:text-amber-400">{{ label('pairSmall') }}</span>
                  </template>
                </p>
              </article>
            </div>
            <p class="hint mt-2">{{ label('pairNote') }}</p>
          </section>
          <template v-if="!loading && tab === 'edges' && edgeSnapshot?.observations?.length">
            <h3 class="mb-2 font-semibold">{{ label('visitorTitle') }}</h3>
            <p v-if="edgeSnapshot.observations_since" class="hint mb-2">{{ t('opsDiagnostics.visitorCoverage', { since: time(edgeSnapshot.observations_since), n: edgeSnapshot.observations.reduce((n, row) => n + row.requests, 0) }) }}</p>
            <table>
              <thead><tr>
                <th>{{ label('visitorNode') }}</th><th>{{ label('visitorProtocol') }}</th>
                <th>{{ label('originProtocol') }}</th><th>{{ label('requestsCount') }}</th>
                <th>{{ label('sessionCoverage') }}</th><th>{{ label('uploadMean') }}</th>
                <th>{{ label('growth') }}</th><th>{{ label('repeatInput') }}</th>
                <th>{{ label('cacheDrop') }}</th><th>{{ label('changeFactors') }}</th>
              </tr></thead>
              <tbody><tr v-for="(row, i) in edgeSnapshot.observations" :key="i">
                <td>{{ row.cdn }} {{ row.node }} · {{ row.large ? '>10 MB' : label('otherSizes') }}</td>
                <td>{{ row.http }} · {{ row.tls }}</td><td>{{ row.origin }}</td>
                <td>{{ row.requests }} / {{ row.non_200 }}</td><td>{{ row.users }} / {{ row.sessions }}</td>
                <td>{{ row.mean_ms == null ? '—' : ms(Math.round(row.mean_ms)) }} · {{ row.slow }}/{{ row.timed }}</td>
                <td>{{ deltaMB(row.delta) }} ({{ row.paired }}) / {{ deltaMB(row.tool_delta) }} ({{ row.shape_pairs }})</td>
                <td>{{ row.repeated_pct == null ? '—' : row.repeated_pct.toFixed(1) + '%' }}</td>
                <td>{{ row.drops }} / {{ row.cache_pairs }}</td>
                <td>{{ row.account_changes }} · {{ row.model_changes }} · {{ row.response_changes }}/{{ row.known_responses }} · {{ row.route_changes }} · {{ row.tool_changes }}/{{ row.known_tools }}</td>
              </tr></tbody>
            </table>
            <p class="hint mt-2">{{ label('visitorNote') }}</p>
            <p class="hint mb-5">{{ label('comparisonNote') }}</p>
          </template>
          <template v-if="!loading && (tab === 'edges' || tab === 'lookup') && profiles.length">
            <h3 class="mb-2 font-semibold">{{ label(tab === 'lookup' ? 'userSizes' : 'edgeSizes') }}</h3>
            <table>
              <thead><tr>
                <th>{{ label('sizeBucket') }}</th><th>{{ label('node') }}</th>
                <th>{{ label('profileCoverage') }}</th><th>{{ label('zeroMs') }}</th>
                <th>{{ label('medianRead') }}</th><th>{{ label('medianSpeed') }}</th>
                <th>{{ label(tab === 'lookup' ? 'peerUsers' : 'measuredUsers') }}</th>
                <th>{{ label(tab === 'lookup' ? 'peerMedian' : 'nodeMedian') }}</th>
                <th v-if="tab === 'edges'">{{ label('slowMedians') }}</th>
              </tr></thead>
              <tbody><tr v-for="row in profiles" :key="row.edge + row.size">
                <td>{{ row.size === 'unknown' ? label('sizeUnknown') : row.size }}</td>
                <td>{{ row.edge === 'unmarked' ? label('unmarked') : row.edge }}</td>
                <td>{{ row.samples }} / {{ row.success }}</td><td>{{ row.zero_ms }}</td>
                <td>{{ ms(row.p50_read_ms) }}</td><td>{{ speed(row.p50_mbps) }}</td>
                <td>{{ row.compared_users }}</td>
                <td>
                  {{ speed(row.user_median_mbps) }}
                  <span v-if="row.user_median_mbps != null && row.compared_users < 3" class="text-xs text-amber-600 dark:text-amber-400">
                    · {{ label('fewUsers') }}
                  </span>
                </td>
                <td v-if="tab === 'edges'">{{ row.user_median_mbps == null ? '—' : row.users_below_1 + ' / ' + row.compared_users }}</td>
              </tr></tbody>
            </table>
            <p class="hint mt-2">{{ label('profileHint') }}</p>
            <p class="hint mb-5">{{ label(tab === 'lookup' ? 'peerHint' : 'nodeHint') }}</p>
            <h3 v-if="tab === 'lookup' && stageRows.length" class="mb-2 font-semibold">{{ label('largeStages') }}</h3>
          </template>
          <p v-if="loading" class="hint mt-4" role="status">{{ label('loading') }}</p>
          <OpsWaitFactors v-else-if="tab === 'firstByte'" :data="overview.wait_factors" />
          <template v-else-if="tab === 'stages' || (tab === 'lookup' && lookupCount !== undefined)">
            <table v-if="stageRows.length">
              <thead><tr>
                <th>{{ label('stage') }}</th>
                <th>{{ label('sample') }}</th>
                <th><span class="mr-1 inline-block h-2 w-2 rounded bg-primary-600 dark:bg-primary-400"></span>P50</th>
                <th><span class="mr-1 inline-block h-2 w-2 rounded bg-primary-200 dark:bg-primary-800"></span>P95</th>
                <th>{{ label('maximum') }}</th>
              </tr></thead>
              <tbody><tr v-for="name in stageRows" :key="name">
                <td class="w-2/5 min-w-48">
                  <span v-if="name === 'wait_byte' || name === 'header_read'" class="pl-3 text-gray-400" aria-hidden="true">↳ </span>
                  {{ label(name) }}
                  <div class="mt-1.5 h-2 overflow-hidden rounded bg-gray-100 dark:bg-dark-700" aria-hidden="true">
                    <div class="h-full rounded bg-primary-200 dark:bg-primary-800" :style="{ width: percent(stages[name].p95, maxStage) }">
                      <div v-if="stages[name].p95 > 0" class="h-full rounded bg-primary-600 dark:bg-primary-400" :style="{ width: percent(stages[name].p50, stages[name].p95) }"></div>
                    </div>
                  </div>
                </td>
                <td>{{ stages[name].n }}</td>
                <td>{{ ms(stages[name].p50) }}</td>
                <td>{{ ms(stages[name].p95) }}</td>
                <td>{{ ms(stages[name].max) }}</td>
              </tr></tbody>
            </table>
            <p v-else-if="tab === 'stages' || !profiles.length">{{ label('empty') }}</p>
            <p v-if="stageRows.length" class="hint mt-2">{{ label('stageHint') }}</p>
          </template>
          <template v-else-if="tab === 'speed'">
            <template v-if="upload">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <h3 class="font-semibold">{{ label('speedDistribution') }}</h3>
                <button class="text-primary-600 dark:text-primary-400" @click="tab = 'edges'">{{ label('compareEdges') }} →</button>
              </div>
              <p class="hint mt-1">{{ t('opsDiagnostics.speedCoverage', { n: upload.samples, total: totals.success, users: upload.speed_users }) }}</p>
              <div v-if="upload.samples" class="mt-4 space-y-3 tabular-nums">
                <div v-for="(count, i) in upload.bands" :key="speedBands[i]" class="flex items-center gap-2">
                  <span class="w-20 shrink-0">{{ speedBands[i] }}</span>
                  <div class="h-2 flex-1 overflow-hidden rounded bg-gray-100 dark:bg-dark-700">
                    <div class="h-full rounded" :class="i < 2 ? 'bg-amber-500' : 'bg-primary-500'"
                      :style="{ width: percent(count, upload.samples) }"></div>
                  </div>
                  <span class="min-w-12 text-right">{{ count }}</span>
                  <span class="w-16 text-right">{{ percent(count, upload.samples) }}</span>
                </div>
              </div>
              <p v-else class="mt-3">{{ label('noSpeed') }}</p>
              <h3 class="mb-2 mt-6 font-semibold">{{ label('concentration') }}</h3>
              <div class="overflow-x-auto">
                <table>
                  <thead><tr>
                    <th>{{ label('criterion') }}</th><th>{{ label('requestShare') }}</th>
                    <th>{{ label('tagged') }}</th><th>{{ label('affected') }}</th>
                    <th>{{ label('topOne') }}</th><th>{{ label('topThree') }}</th>
                  </tr></thead>
                  <tbody><tr v-for="{ name, stats, samples } in cohorts" :key="name">
                    <td>{{ name }}</td>
                    <td>{{ stats.requests }} / {{ samples }} · {{ percent(stats.requests, samples) }}</td>
                    <td>{{ stats.tagged }} / {{ stats.requests }}</td><td>{{ stats.users }}</td>
                    <td>{{ stats.top1 == null ? '—' : percent(stats.top1, stats.tagged) }}</td>
                    <td>{{ stats.top3 == null ? '—' : percent(stats.top3, stats.tagged) }}</td>
                  </tr></tbody>
                </table>
              </div>
              <p class="hint mt-3">{{ label('concentrationHint') }}</p>
              <p class="hint">{{ label('speedHint') }}</p>
            </template>
            <p v-else>{{ label('noSpeed') }}</p>
            <section v-if="overview.http11_stalls" class="mt-6">
              <h3 class="font-semibold">{{ t('opsDiagnostics.stalls.title', { count: overview.http11_stalls.requests }) }}</h3>
              <dl class="my-3 grid grid-cols-2 gap-3 text-xs sm:grid-cols-4">
                <div v-for="key in stallGroups" :key="key" class="rounded-lg bg-gray-50 p-3 dark:bg-dark-800">
                  <dt class="hint">{{ label('stalls.' + key) }}</dt>
                  <dd class="mt-1 text-lg font-semibold tabular-nums">{{ overview.http11_stalls[key] }}</dd>
                </div>
              </dl>
              <p class="hint">{{ label('stalls.rule') }}</p>
              <p class="hint">{{ label('stalls.scope') }}</p>
            </section>
          </template>
          <template v-else-if="tab === 'hoursTab' || tab === 'edges'">
            <template v-if="tab === 'edges' && groups.length">
              <h3 class="mb-2 font-semibold">{{ label('edgeCoverage') }}</h3>
              <div class="overflow-x-auto">
                <table>
                  <thead><tr>
                    <th>{{ label('node') }}</th><th>{{ label('uniqueUsers') }}</th>
                    <th>{{ label('measured') }}</th><th>{{ label('lowRequests') }}</th>
                    <th>{{ label('lowUsers') }}</th><th>{{ label('veryLowUsers') }}</th>
                    <th>{{ label('longUsers') }}</th>
                  </tr></thead>
                  <tbody><tr v-for="{ key, name, row } in groups" :key="key">
                    <td>{{ name }}</td>
                    <template v-if="row.upload">
                      <td>{{ row.upload.matched_users }}</td>
                      <td>{{ row.upload.samples }} / {{ row.success }}</td>
                      <td>{{ row.upload.below_1.requests }} · {{ percent(row.upload.below_1.requests, row.upload.samples) }}</td>
                      <td>{{ row.upload.below_1.users }} / {{ row.upload.speed_users }}</td>
                      <td>{{ row.upload.below_0_5.users }} / {{ row.upload.speed_users }}</td>
                      <td>{{ row.upload.ge_60s.users }}</td>
                    </template>
                    <td v-else colspan="6">—</td>
                  </tr></tbody>
                </table>
              </div>
              <p class="hint mt-2">{{ label('edgeHint') }}</p>
              <h3 class="mb-2 mt-6 font-semibold">{{ label('edgeTimings') }}</h3>
            </template>
            <table v-if="groups.length">
              <thead><tr><th>{{ label(tab === 'edges' ? 'node' : 'time') }}</th><th>{{ label('large') }}</th><th>{{ label('success') }}</th><th>{{ label('matched') }}</th>
                <th v-for="n in [30, 60, 120]" :key="n">{{ t('opsDiagnostics.limit', { n }) }}</th><th>{{ label('gap') }}</th></tr></thead>
              <tbody><tr v-for="{ key, name, row } in groups" :key="key">
                <td>{{ name }}</td><td>{{ row.requests }}</td><td>{{ row.success }}</td><td>{{ row.matched }}</td>
                <td>{{ row.ge_30s }}</td><td>{{ row.ge_60s }}</td><td>{{ row.ge_120s }}</td><td>{{ row.gap_ge_5s }}</td>
              </tr></tbody>
            </table>
            <p v-else-if="tab === 'hoursTab' || !profiles.length">{{ label('empty') }}</p>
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
        <p class="hint mt-4">
          {{ label('matched') }} {{ percent(totals.matched, totals.requests) }} ·
          {{ t('opsDiagnostics.coverage', { complete: totals.complete, timed: totals.timed, users: overview.user_matched }) }} ·
          {{ t('opsDiagnostics.unknown', { n: overview.unmatched_app }) }}
        </p>
      </div>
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
