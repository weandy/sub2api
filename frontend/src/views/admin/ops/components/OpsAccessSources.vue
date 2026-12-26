<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getDiagnostics, type DiagnosticSnapshot, type SourceGroup, type SourceReport } from '@/api/admin/opsDiagnostics'

const props = defineProps<{ initialUser?: string }>()
const { t } = useI18n()
const label = (key: string) => t('opsDiagnostics.sources.' + key)
const user = ref(props.initialUser ?? '')
const range = ref('24h')
const size = ref('')
const traffic = ref('business')
const keyword = ref('')
const sort = ref('requests')
const verified = ref(false)
const snapshot = ref<DiagnosticSnapshot<SourceReport>>()
const appliedUser = ref('')
const busy = ref(false)
const error = ref('')
const limit = ref(50)
let controller: AbortController | undefined
let timer: ReturnType<typeof setInterval>

async function load() {
  controller?.abort()
  const id = user.value.trim()
  const current = new AbortController()
  controller = current
  error.value = ''
  busy.value = false
  snapshot.value = undefined
  if (id && (!/^[1-9]\d{0,18}$/.test(id) || (id.length === 19 && id > '9223372036854775807'))) {
    error.value = t('opsDiagnostics.invalidLink')
    return
  }
  busy.value = true
  try {
    const params: Record<string, string> = { time_range: range.value }
    if (id) params.user_id = id
    const result = await getDiagnostics(id ? 'user-sources' : 'sources', params, current.signal)
    if (current.signal.aborted) return
    appliedUser.value = id
    snapshot.value = result
  } catch {
    if (!current.signal.aborted) error.value = t('opsDiagnostics.failed')
  } finally {
    if (!current.signal.aborted) busy.value = false
  }
}

onMounted(() => {
  void load()
  timer = setInterval(() => {
    if (!document.hidden && !busy.value && appliedUser.value === user.value.trim()) void load()
  }, 300000)
})
onUnmounted(() => {
  controller?.abort()
  clearInterval(timer)
})
const rows = computed(() => {
  const query = keyword.value.toLowerCase().trim()
  const groups = snapshot.value?.data.groups.filter(row =>
    (!size.value || row.size === size.value) &&
    (!verified.value || row.source === 'verified') &&
    (traffic.value === 'all' || row.automation === (traffic.value === 'automation')) &&
    [row.host, row.cdn, row.edge, row.country, row.province, row.city, row.isp,
      row.exit, 'AS' + row.asn].join(' ').toLowerCase().includes(query)
  ) ?? []
  if (sort.value === 'last') groups.sort((a, b) => b.last - a.last)
  if (sort.value === 'slow') groups.sort((a, b) => b.slow - a.slow)
  return groups
})
watch(rows, () => { limit.value = 50 })
const totals = computed(() => rows.value.reduce((sum, row) => ({
  n: sum.n + row.requests,
  verified: sum.verified + (row.source === 'verified' ? row.requests : 0),
  timed: sum.timed + (row.metrics.read?.n ?? 0),
  slow: sum.slow + row.slow,
  errors: sum.errors + row.non_200
}), { n: 0, verified: 0, timed: 0, slow: 0, errors: 0 }))
function distribution(field: 'province' | 'isp' | 'cdn') {
  const counts = new Map<string, number>()
  for (const row of rows.value) {
    const key = row[field] || (field === 'province' && row.country) || 'unknown'
    counts.set(key, (counts.get(key) ?? 0) + row.requests)
  }
  return [...counts].sort((a, b) => b[1] - a[1]).slice(0, 5)
}
const time = (seconds: number) => new Date(seconds * 1000).toLocaleString()
function metric(row: SourceGroup, name: string, stat: 'p50' | 'p95' = 'p50') {
  const value = row.metrics[name]?.[stat]
  return value === undefined ? '—' : (value / 1000).toFixed(2)
}
</script>

<template>
  <section class="space-y-4">
    <div class="card space-y-3 p-5">
      <h1 class="text-xl font-semibold">{{ label('title') }}</h1>
      <form class="flex flex-wrap items-end gap-3" @submit.prevent="load">
        <label>{{ t('opsDiagnostics.range') }}
          <select v-model="range" class="input mt-1" @change="load">
            <option v-for="r in ['1h','6h','24h','7d','30d','60d']" :key="r">{{ r }}</option>
          </select>
        </label>
        <label>{{ t('opsDiagnostics.users') }}
          <input v-model="user" class="input mt-1" inputmode="numeric" :placeholder="label('optional')" />
        </label>
        <button class="btn btn-primary" :disabled="busy">{{ t('opsDiagnostics.refresh') }}</button>
      </form>
      <p v-if="error" role="alert">{{ error }}</p>
      <p v-if="busy" role="status">{{ t('opsDiagnostics.loading') }}</p>
      <template v-if="snapshot">
        <p class="text-sm text-gray-500">
          <span v-if="snapshot.outside">{{ t('opsDiagnostics.empty') }}</span>
          <span v-else-if="snapshot.partial">{{ t('opsDiagnostics.partial', { time: time(snapshot.start) + ' – ' + time(snapshot.end) }) }}</span>
          <span v-else>{{ time(snapshot.start) }} – {{ time(snapshot.end) }}</span>
          · {{ t('opsDiagnostics.updated', { time: time(snapshot.until) }) }} · {{ t('opsDiagnostics.autoRefresh') }}
          <span v-if="appliedUser"> · {{ t('opsDiagnostics.sources.switches', { id: appliedUser, n: snapshot.data.switches }) }}</span>
        </p>
        <p v-if="snapshot.data.truncated" class="text-amber-600">{{ label('truncated') }}</p>
        <p v-if="snapshot.parse_errors">{{ t('opsDiagnostics.parse', { n: snapshot.parse_errors }) }}</p>
        <div class="flex flex-wrap items-center gap-3">
          <input v-model="keyword" type="search" class="input flex-1" :placeholder="label('search')" :aria-label="label('search')" />
          <select v-model="traffic" class="input !w-auto" :aria-label="label('traffic')">
            <option v-for="key in ['business','automation','all']" :key="key" :value="key">{{ label(key) }}</option>
          </select>
          <select v-model="size" class="input !w-auto" :aria-label="t('opsDiagnostics.sizeBucket')">
            <option value="">{{ label('sizes') }}</option>
            <option v-for="key in ['>10MB','5-10MB','1-5MB','0-1MB','0','unknown']" :key="key">{{ key }}</option>
          </select>
          <select v-model="sort" class="input !w-auto" :aria-label="label('order')">
            <option v-for="key in ['requests','slow','last']" :key="key" :value="key">{{ label(key) }}</option>
          </select>
          <label><input v-model="verified" type="checkbox" /> {{ label('onlyVerified') }}</label>
        </div>
        <p class="text-sm tabular-nums">{{ t('opsDiagnostics.sources.summary', totals) }}</p>
      </template>
    </div>
    <template v-if="snapshot">
      <div v-if="rows.length" class="grid gap-4 md:grid-cols-3">
        <div v-for="field in (['province','isp','cdn'] as const)" :key="field" class="card space-y-2 p-4">
          <h2 class="font-semibold">{{ label(field) }}</h2>
          <div v-for="[key, count] in distribution(field)" :key="key" class="text-sm">
            <div class="flex justify-between gap-2"><span class="truncate" :title="key">{{ key }}</span><span>{{ count.toLocaleString() }}</span></div>
            <div class="mt-1 h-1 rounded bg-gray-100 dark:bg-gray-700"><div class="h-1 rounded bg-primary-500" :style="{ width: count / totals.n * 100 + '%' }" /></div>
          </div>
        </div>
      </div>
      <div class="card p-4">
        <p class="mb-4 text-sm text-gray-500">{{ label('note') }}</p>
        <p v-if="!rows.length">{{ t('opsDiagnostics.empty') }}</p>
        <div v-else class="overflow-x-auto">
          <table class="w-full whitespace-nowrap text-left text-sm tabular-nums">
            <thead><tr><th v-for="key in ['origin','network','route','volume','read','speed','visible','last']" :key="key">{{ label(key) }}</th></tr></thead>
            <tbody>
              <tr v-for="(row, index) in rows.slice(0,limit)" :key="index" class="border-t border-gray-200 dark:border-gray-700">
                <td>{{ [row.country,row.province,row.city].filter(Boolean).join(' · ') || '—' }}<small>{{ label(row.source) }} {{ row.exit ? '#' + row.exit : '' }}</small></td>
                <td>{{ row.isp || '—' }}<small>{{ row.asn ? 'AS' + row.asn : '—' }} · {{ label(row.kind) }} {{ row.version ? 'IPv' + row.version : '' }}</small></td>
                <td>{{ row.host }}<small>{{ row.cdn }} {{ row.edge }} · {{ label('peer') }} {{ row.peer_country || '—' }}</small></td>
                <td>{{ row.requests }} / {{ row.non_200 }}<small>{{ row.size }} · {{ label(row.automation ? 'automation' : 'business') }}</small></td>
                <td>{{ metric(row,'read') }} / {{ metric(row,'read','p95') }}<small>≥30s {{ row.slow }} / {{ row.metrics.read?.n ?? 0 }}</small></td>
                <td>{{ metric(row,'kbps') }}<small>n={{ row.metrics.kbps?.n ?? 0 }}</small></td>
                <td>{{ metric(row,'visible') }}<small>n={{ row.metrics.visible?.n ?? 0 }}</small></td>
                <td>{{ time(row.last) }}<small>{{ time(row.first) }}</small></td>
              </tr>
            </tbody>
          </table>
          <button v-if="limit < rows.length" class="btn btn-secondary mt-3" @click="limit += 50">{{ label('more') }}</button>
        </div>
      </div>
    </template>
  </section>
</template>

<style scoped>
th, td { padding: 0.75rem 1rem 0.75rem 0; }
small { display: block; margin-top: 0.25rem; opacity: 0.72; }
</style>
