<script setup lang="ts">
import { onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { getDiagnostics, type AccessEntry } from '@/api/admin/opsDiagnostics'

const props = defineProps<{ host: string; range: string }>()
const emit = defineEmits<{ hosts: [hosts: string[]] }>()
const { t, locale } = useI18n()
const label = (key: string) => t('opsDiagnostics.sources.' + key)
const origin = ref('')
const traffic = ref('business')
const size = ref('')
const entries = ref<AccessEntry[]>([])
const next = ref<number>()
const windowInfo = ref<{ start: number; end: number; until: number; partial: boolean; outside: boolean }>()
const iso = (seconds: number) => new Date(seconds * 1000).toISOString()
const busy = ref(false)
const error = ref('')
let controller: AbortController | undefined
const timestamp = (seconds: number) => new Date(seconds * 1000).toLocaleString(locale.value, {
  month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false
})
const seconds = (ms: number | null) => ms == null ? '—' : (ms / 1000).toFixed(2) + 's'

async function load(before?: number) {
  controller?.abort()
  const current = new AbortController()
  controller = current
  busy.value = true
  error.value = ''
  if (!before) {
    entries.value = []
    next.value = undefined
    windowInfo.value = undefined
  }
  try {
    const params: Record<string, string> = { traffic: traffic.value }
    if (before && windowInfo.value) {
      params.start_time = iso(windowInfo.value.start)
      params.end_time = iso(windowInfo.value.end)
      params.before = String(before)
    } else {
      params.time_range = props.range
    }
    if (props.host) params.host = props.host
    if (origin.value) params.origin = origin.value
    if (size.value) params.size = size.value
    const result = await getDiagnostics('access-log', params, current.signal)
    if (current.signal.aborted) return
    if (!before) {
      const { start, end, until, partial, outside } = result
      windowInfo.value = { start, end, until, partial, outside }
      emit('hosts', result.hosts ?? [])
    }
    entries.value.push(...result.data.entries)
    next.value = result.data.next
  } catch (err) {
    if (current.signal.aborted) return
    const status = (err as { status?: number; response?: { status?: number } })?.response?.status
      ?? (err as { status?: number })?.status
    if (status === 409) {
      next.value = undefined
      error.value = label('cursorExpired')
    } else {
      error.value = status === 403 ? label('logAccess') : t('opsDiagnostics.failed')
    }
  } finally {
    if (!current.signal.aborted) busy.value = false
  }
}
watch([() => props.host, () => props.range, origin, traffic, size], () => load(), { immediate: true })
onUnmounted(() => controller?.abort())
</script>

<template>
  <section class="card overflow-hidden">
    <div class="flex flex-wrap items-center gap-2 p-4">
      <select v-model="origin" class="input" :aria-label="label('ipSource')">
        <option value="">{{ label('allOrigins') }}</option>
        <option v-for="key in ['cloudflare','dooki','direct','unknown']" :key="key" :value="key">
          {{ label(key === 'unknown' ? 'unconfirmed' : key) }}
        </option>
      </select>
      <select v-model="traffic" class="input" :aria-label="label('traffic')">
        <option v-for="key in ['business','automation','all']" :key="key" :value="key">{{ label(key) }}</option>
      </select>
      <select v-model="size" class="input" :aria-label="t('opsDiagnostics.sizeBucket')">
        <option value="">{{ label('sizes') }}</option>
        <option v-for="key in ['>10MB','5-10MB','1-5MB','0-1MB','0','unknown']" :key="key" :value="key">
          {{ key === 'unknown' ? label(key) : key }}
        </option>
      </select>
      <button class="btn btn-secondary ml-auto !h-9 !px-3" :disabled="busy" @click="load()">
        <Icon name="refresh" size="sm" :class="{ 'animate-spin': busy }" />{{ label('refresh') }}
      </button>
    </div>
    <div class="flex flex-wrap justify-between gap-2 px-4 pb-3 text-xs text-gray-500 dark:text-dark-300">
      <span>{{ label('logScope') }}</span>
      <span v-if="windowInfo">{{ t('opsDiagnostics.updated', { time: timestamp(windowInfo.until) }) }}</span>
    </div>
    <div v-if="windowInfo" class="flex flex-wrap gap-x-4 px-4 pb-3 text-xs text-gray-500 dark:text-dark-300">
      <span v-if="windowInfo.outside">{{ label('outside') }}</span>
      <span v-else-if="windowInfo.partial">{{ t('opsDiagnostics.partial', {
        time: timestamp(windowInfo.start) + ' – ' + timestamp(windowInfo.end)
      }) }}</span>
      <span v-else>{{ timestamp(windowInfo.start) }} – {{ timestamp(windowInfo.end) }}</span>
      <span v-if="Date.now() / 1000 - windowInfo.until > 1200" class="text-amber-700 dark:text-amber-300">
        {{ t('opsDiagnostics.stale') }}
      </span>
    </div>
    <p v-if="error" role="alert" class="border-t p-4 text-amber-700 dark:text-amber-300">{{ error }}</p>
    <p v-else-if="!entries.length" role="status" class="border-t py-12 text-center text-gray-500">
      {{ t(busy ? 'opsDiagnostics.loading' : 'opsDiagnostics.empty') }}
    </p>
    <table v-if="entries.length" class="w-full table-fixed text-left">
      <thead class="bg-gray-50 text-xs text-gray-500 dark:bg-dark-900 dark:text-dark-300">
        <tr>
          <th class="w-[19%]">{{ label('logTime') }}</th>
          <th class="w-[21%]">{{ label('visitorIP') }}</th>
          <th>{{ label('location') }} / {{ label('isp') }}</th>
          <th class="w-[14%]">{{ label('ipSource') }}</th>
          <th class="w-[13%]">{{ t('opsDiagnostics.status') }}</th>
          <th class="w-[17%]">{{ label('logUpload') }}</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="row in entries" :key="row.id" class="hover:bg-gray-50 dark:hover:bg-dark-900/50">
          <td>{{ timestamp(row.at) }}<small>{{ row.host }}</small></td>
          <td class="select-all font-mono">{{ row.client_ip || '—' }}</td>
          <td>{{ [row.country, row.province, row.city].filter(Boolean).join(' · ') || '—' }}
            <small>{{ row.isp || '—' }} {{ row.asn ? '· AS' + row.asn : '' }}</small>
          </td>
          <td :data-label="label('ipSource')">{{ label(row.client_ip ? row.cdn : 'unconfirmed') }}
            <small>{{ label(row.automation ? 'automation' : 'business') }}</small>
          </td>
          <td><span class="font-semibold" :class="row.status === 200 ? 'text-primary-700 dark:text-primary-400' : 'text-rose-600 dark:text-rose-400'">
            {{ row.status }}</span>
            <small>{{ row.size === 'unknown' ? label('unknown') : row.size }}</small>
          </td>
          <td :data-label="label('logUpload')">{{ seconds(row.read_ms) }} / {{ seconds(row.visible_ms) }}</td>
        </tr>
      </tbody>
    </table>
    <button v-if="next" class="w-full border-t py-4 font-medium text-primary-700 dark:text-primary-300"
      :disabled="busy" @click="load(next)">{{ label('more') }}</button>
  </section>
</template>

<style scoped>
.input { @apply h-9 w-auto max-w-full cursor-pointer rounded-lg px-2 py-1; }
th, td { @apply border-t px-3 py-3; overflow-wrap: anywhere; }
th { @apply font-medium; }
small { @apply mt-1 block text-xs text-gray-500 dark:text-dark-400; }
@container (max-width: 53rem) {
  table, tbody { display: block; }
  thead { display: none; }
  tbody tr { @apply grid grid-cols-2 gap-3 border-t p-4; }
  td { @apply border-none p-0; }
  td[data-label]::before { content: attr(data-label); @apply mb-1 block text-xs text-gray-500 dark:text-dark-400; }
}
</style>
