<script setup lang="ts">
import { computed, onUnmounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { getDiagnostics, type AccessEntry } from '@/api/admin/opsDiagnostics'
import {
  TRAFFIC_FILTER_OPTIONS,
  categoryBadgeClass,
  categoryLabelKey,
  formatBytes,
  formatDurationMs,
  formatSizeBucket,
  isValidAsnFilter,
  isValidPathPrefix,
  isValidPositiveInt64,
  isValidStatusFilter,
  methodBadgeClass,
  normalizeAsnFilter,
  normalizeStatusFilter,
  resolveTrafficCategory,
  splitPathSegments,
  statusBadgeClass,
  type TrafficFilterValue
} from '../utils/accessLogFormatters'

const props = defineProps<{ host: string; range: string }>()
const emit = defineEmits<{ hosts: [hosts: string[]] }>()
const { t, te, locale } = useI18n()
const label = (key: string) => t('opsDiagnostics.sources.' + key)
const safeLabel = (key: string | undefined, fallback = '—') => {
  if (!key) return fallback
  const fullKey = 'opsDiagnostics.sources.' + key
  return te(fullKey) ? t(fullKey) : key
}
const showMethodNote = ref(false)

interface TextFilters {
  path: string
  status: string
  ip: string
  user_id: string
  region: string
  isp: string
  asn: string
}

const emptyTextFilters = (): TextFilters => ({
  path: '',
  status: '',
  ip: '',
  user_id: '',
  region: '',
  isp: '',
  asn: ''
})

const traffic = ref<TrafficFilterValue>('business')
const origin = ref('')
const size = ref('')
const draft = reactive<TextFilters>(emptyTextFilters())
const applied = reactive<TextFilters>(emptyTextFilters())
const fieldErrors = reactive<Partial<Record<'path' | 'status' | 'user_id' | 'asn', string>>>({})
const showMoreFilters = ref(false)

const entries = ref<AccessEntry[]>([])
const next = ref<string>()
const expandedId = ref<number>()
const copiedRowId = ref<number>()
let copyTimer: ReturnType<typeof setTimeout> | undefined

const windowInfo = ref<{
  start: number
  end: number
  until: number
  partial: boolean
  outside: boolean
  parse_errors?: number
}>()

const summary = ref<{
  total?: number
  unique_ips?: number
  unique_users?: number
}>({})

const canViewUsers = ref(false)
const hasLoadedOnce = ref(false)
const busy = ref(false)
const loadingMore = ref(false)
const error = ref('')
let controller: AbortController | undefined

const iso = (seconds: number) => new Date(seconds * 1000).toISOString()
const formatNumber = (n: number | undefined) => n == null ? '—' : n.toLocaleString(locale.value)
const timestamp = (seconds: number) => new Date(seconds * 1000).toLocaleString(locale.value, {
  month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false
})
const fullTimestamp = (seconds: number) => new Date(seconds * 1000).toLocaleString(locale.value, {
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false
})
const formatSec = (ms: number | null | undefined) => ms == null ? '—' : (ms / 1000).toFixed(2) + 's'

function clearFieldErrors() {
  fieldErrors.path = undefined
  fieldErrors.status = undefined
  fieldErrors.user_id = undefined
  fieldErrors.asn = undefined
}

function parseDraftValues(): { values: TextFilters; errors: Partial<Record<'path' | 'status' | 'user_id' | 'asn', string>> } {
  const path = draft.path.trim()
  const status = normalizeStatusFilter(draft.status)
  const ip = draft.ip.trim()
  const userId = canViewUsers.value ? draft.user_id.trim() : ''
  const region = draft.region.trim()
  const isp = draft.isp.trim()
  const asn = normalizeAsnFilter(draft.asn)

  const errors: Partial<Record<'path' | 'status' | 'user_id' | 'asn', string>> = {}
  if (path && !isValidPathPrefix(path)) {
    errors.path = label('invalidPath')
  }
  if (status && !isValidStatusFilter(status)) {
    errors.status = label('invalidStatus')
  }
  if (userId && !isValidPositiveInt64(userId)) {
    errors.user_id = label('invalidUserId')
  }
  if (asn && !isValidAsnFilter(asn)) {
    errors.asn = label('invalidAsn')
  }
  return { values: { path, status, ip, user_id: userId, region, isp, asn }, errors }
}

function validateAndNormalizeDraft(): TextFilters | null {
  clearFieldErrors()
  const { values, errors } = parseDraftValues()
  if (errors.path) fieldErrors.path = errors.path
  if (errors.status) fieldErrors.status = errors.status
  if (errors.user_id) fieldErrors.user_id = errors.user_id
  if (errors.asn) {
    fieldErrors.asn = errors.asn
    showMoreFilters.value = true
  }
  if (Object.keys(errors).length > 0) return null
  return values
}

function syncAppliedFrom(values: TextFilters) {
  applied.path = values.path
  applied.status = values.status
  applied.ip = values.ip
  applied.user_id = values.user_id
  applied.region = values.region
  applied.isp = values.isp
  applied.asn = values.asn
  draft.path = values.path
  draft.status = values.status
  draft.ip = values.ip
  draft.user_id = values.user_id
  draft.region = values.region
  draft.isp = values.isp
  draft.asn = values.asn
}

const hasPendingDraftChanges = computed(() => {
  const userDraft = canViewUsers.value ? draft.user_id.trim() : ''
  return (
    draft.path.trim() !== applied.path ||
    normalizeStatusFilter(draft.status) !== applied.status ||
    draft.ip.trim() !== applied.ip ||
    userDraft !== applied.user_id ||
    draft.region.trim() !== applied.region ||
    draft.isp.trim() !== applied.isp ||
    normalizeAsnFilter(draft.asn) !== applied.asn
  )
})

const advancedFilterCount = computed(() => {
  let count = 0
  if (applied.region) count++
  if (applied.isp) count++
  if (applied.asn) count++
  if (origin.value) count++
  if (size.value) count++
  return count
})

const activeFilterChips = computed(() => {
  const chips: Array<{ key: string; text: string; clear: () => void }> = []
  if (traffic.value !== 'business') {
    const opt = TRAFFIC_FILTER_OPTIONS.find(item => item.value === traffic.value)
    chips.push({
      key: 'traffic',
      text: `${label('category')}: ${opt ? label(opt.labelKey) : traffic.value}`,
      clear: () => {
        traffic.value = 'business'
        void load()
      }
    })
  }
  if (applied.path) {
    chips.push({
      key: 'path',
      text: `${label('path')}: ${applied.path}`,
      clear: () => clearSingleTextFilter('path')
    })
  }
  if (applied.status) {
    chips.push({
      key: 'status',
      text: `${label('status')}: ${applied.status}`,
      clear: () => clearSingleTextFilter('status')
    })
  }
  if (applied.ip) {
    chips.push({
      key: 'ip',
      text: `${label('visitorIP')}: ${applied.ip}`,
      clear: () => clearSingleTextFilter('ip')
    })
  }
  if (canViewUsers.value && applied.user_id) {
    chips.push({
      key: 'user_id',
      text: `${label('userId')}: #${applied.user_id}`,
      clear: () => clearSingleTextFilter('user_id')
    })
  }
  if (applied.region) {
    chips.push({
      key: 'region',
      text: `${label('region')}: ${applied.region}`,
      clear: () => clearSingleTextFilter('region')
    })
  }
  if (applied.isp) {
    chips.push({
      key: 'isp',
      text: `${label('isp')}: ${applied.isp}`,
      clear: () => clearSingleTextFilter('isp')
    })
  }
  if (applied.asn) {
    chips.push({
      key: 'asn',
      text: `${label('asn')}: AS${applied.asn}`,
      clear: () => clearSingleTextFilter('asn')
    })
  }
  if (origin.value) {
    chips.push({
      key: 'origin',
      text: `${label('ipSource')}: ${label(origin.value === 'unknown' ? 'unconfirmed' : origin.value)}`,
      clear: () => {
        origin.value = ''
        void load()
      }
    })
  }
  if (size.value) {
    chips.push({
      key: 'size',
      text: `${t('opsDiagnostics.sizeBucket')}: ${formatSizeBucket(size.value, label('unknown'))}`,
      clear: () => {
        size.value = ''
        void load()
      }
    })
  }
  return chips
})

const hasAnyFilter = computed(() => activeFilterChips.value.length > 0)

const focusState = computed(() => {
  const hasIp = Boolean(applied.ip)
  const hasUser = Boolean(canViewUsers.value && applied.user_id)
  if (hasIp && hasUser) return 'both' as const
  if (hasIp) return 'ip' as const
  if (hasUser) return 'user' as const
  return null
})

const isStale = computed(() => Boolean(windowInfo.value && Date.now() / 1000 - windowInfo.value.until > 1200))

async function load(before?: string) {
  controller?.abort()
  const current = new AbortController()
  controller = current
  busy.value = true
  loadingMore.value = Boolean(before)
  error.value = ''

  if (!before) {
    entries.value = []
    next.value = undefined
    windowInfo.value = undefined
    summary.value = {}
    expandedId.value = undefined
  }

  try {
    const params: Record<string, string> = { traffic: traffic.value }
    if (before && windowInfo.value) {
      params.start_time = iso(windowInfo.value.start)
      params.end_time = iso(windowInfo.value.end)
      params.before = before
    } else {
      params.time_range = props.range
    }
    if (props.host) params.host = props.host
    if (origin.value) params.origin = origin.value
    if (size.value) params.size = size.value
    if (applied.path) params.path = applied.path
    if (applied.status) params.status = applied.status
    if (applied.ip) params.ip = applied.ip
    if (canViewUsers.value && applied.user_id) params.user_id = applied.user_id
    if (applied.region) params.region = applied.region
    if (applied.isp) params.isp = applied.isp
    if (applied.asn) params.asn = applied.asn

    const result = await getDiagnostics('access-log', params, current.signal)
    if (current.signal.aborted) return

    const page = result.data
    if (typeof page.can_view_users === 'boolean') {
      canViewUsers.value = page.can_view_users
      if (!page.can_view_users) {
        draft.user_id = ''
        applied.user_id = ''
        fieldErrors.user_id = undefined
      }
    }

    if (!before) {
      const { start, end, until, partial, outside, parse_errors } = result
      windowInfo.value = { start, end, until, partial, outside, parse_errors }
      summary.value = {
        total: typeof page.total === 'number' ? page.total : undefined,
        unique_ips: typeof page.unique_ips === 'number' ? page.unique_ips : undefined,
        unique_users: typeof page.unique_users === 'number' ? page.unique_users : undefined
      }
      emit('hosts', result.hosts ?? [])
      hasLoadedOnce.value = true
    } else {
      if (typeof page.total === 'number') summary.value.total = page.total
      if (typeof page.unique_ips === 'number') summary.value.unique_ips = page.unique_ips
      if (typeof page.unique_users === 'number') summary.value.unique_users = page.unique_users
    }

    entries.value.push(...page.entries)
    next.value = page.next
  } catch (err) {
    if (current.signal.aborted) return
    const status = (err as { status?: number; response?: { status?: number } })?.response?.status
      ?? (err as { status?: number })?.status
    if (status === 409) {
      next.value = undefined
      error.value = label('cursorExpired')
    } else if (status === 403) {
      error.value = label('logAccess')
    } else if (status === 400) {
      error.value = label('invalidFilterRequest')
    } else {
      error.value = t('opsDiagnostics.failed')
    }
  } finally {
    if (!current.signal.aborted) {
      busy.value = false
      loadingMore.value = false
    }
  }
}

function submitFilters() {
  const normalized = validateAndNormalizeDraft()
  if (!normalized) return
  syncAppliedFrom(normalized)
  void load()
}

function applyDraftIfValidThenLoad() {
  if (hasPendingDraftChanges.value) {
    const { values, errors } = parseDraftValues()
    if (Object.keys(errors).length === 0) {
      clearFieldErrors()
      syncAppliedFrom(values)
    }
  }
  void load()
}

function selectTraffic(value: TrafficFilterValue) {
  if (traffic.value === value) return
  traffic.value = value
  applyDraftIfValidThenLoad()
}

function clearSingleTextFilter(key: keyof TextFilters) {
  draft[key] = ''
  applied[key] = ''
  if (key === 'path' || key === 'status' || key === 'user_id' || key === 'asn') {
    fieldErrors[key] = undefined
  }
  void load()
}

function resetAllFilters() {
  traffic.value = 'business'
  origin.value = ''
  size.value = ''
  clearFieldErrors()
  syncAppliedFrom(emptyTextFilters())
  void load()
}

function exitFocus() {
  draft.ip = ''
  applied.ip = ''
  draft.user_id = ''
  applied.user_id = ''
  fieldErrors.user_id = undefined
  void load()
}

function inspectIp(ip: string) {
  if (!ip) return
  if (applied.ip === ip && !applied.user_id) {
    draft.ip = ''
    applied.ip = ''
  } else {
    draft.ip = ip
    applied.ip = ip
    draft.user_id = ''
    applied.user_id = ''
    fieldErrors.user_id = undefined
  }
  void load()
}

function inspectUser(userId: string) {
  if (!canViewUsers.value) return
  const id = String(userId)
  if (applied.user_id === id && !applied.ip) {
    draft.user_id = ''
    applied.user_id = ''
  } else {
    draft.user_id = id
    applied.user_id = id
    draft.ip = ''
    applied.ip = ''
    fieldErrors.user_id = undefined
  }
  void load()
}

async function copyIp(row: AccessEntry) {
  if (!row.client_ip) return
  try {
    await navigator.clipboard?.writeText(row.client_ip)
    copiedRowId.value = row.id
    if (copyTimer) clearTimeout(copyTimer)
    copyTimer = setTimeout(() => {
      copiedRowId.value = undefined
    }, 1500)
  } catch {
    // 忽略无剪贴板权限时的异常
  }
}

function entryCategory(row: AccessEntry) {
  return resolveTrafficCategory(row)
}

function formatLocation(row: AccessEntry) {
  return [row.country, row.province, row.city].filter(Boolean).join(' · ') || '—'
}

function formatEntryBytes(row: AccessEntry) {
  const rx = formatBytes(row.received)
  const tx = formatBytes(row.sent)
  if (rx || tx) {
    return `${label('bytesIn')} ${rx ?? '—'} · ${label('bytesOut')} ${tx ?? '—'}`
  }
  if (row.size) {
    return formatSizeBucket(row.size, label('unknown'))
  }
  return '—'
}

function hasResponsesTiming(row: AccessEntry) {
  return row.read_ms != null || row.visible_ms != null
}

function originText(row: AccessEntry) {
  if (!row.client_ip) return label('unconfirmed')
  if (!row.cdn) return label('unknown')
  return safeLabel(row.cdn, label('unknown'))
}

watch([() => props.host, () => props.range], () => {
  applyDraftIfValidThenLoad()
}, { immediate: true })

onUnmounted(() => {
  controller?.abort()
  if (copyTimer) clearTimeout(copyTimer)
})
</script>

<template>
  <div class="access-log space-y-4">
    <!-- 筛选控制台与全量统计汇总 -->
    <section class="card overflow-hidden">
      <!-- 流量分类分段栏 + 操作按钮 -->
      <div class="flex flex-wrap items-center justify-between gap-2.5 border-b border-gray-100 bg-gray-50/70 px-4 py-3 dark:border-dark-700/60 dark:bg-dark-900/40">
        <div class="flex flex-wrap items-center gap-1.5" role="group" :aria-label="label('traffic')">
          <button
            v-for="option in TRAFFIC_FILTER_OPTIONS"
            :key="option.value"
            type="button"
            class="traffic-pill"
            :aria-pressed="traffic === option.value"
            @click="selectTraffic(option.value)"
          >
            {{ label(option.labelKey) }}
          </button>
        </div>

        <div class="flex items-center gap-2">
          <button
            type="button"
            class="btn btn-secondary !h-8 !gap-1.5 !rounded-lg !px-2.5 !text-xs"
            :aria-expanded="showMoreFilters"
            @click="showMoreFilters = !showMoreFilters"
          >
            <Icon name="filter" size="xs" />
            <span>{{ label(showMoreFilters ? 'hideFilters' : 'moreFilters') }}</span>
            <span
              v-if="advancedFilterCount > 0"
              class="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-primary-500 px-1 text-[10px] font-semibold text-white"
            >
              {{ advancedFilterCount }}
            </span>
          </button>
          <button
            type="button"
            class="btn btn-secondary !h-8 !gap-1.5 !rounded-lg !px-2.5 !text-xs"
            :disabled="busy"
            @click="applyDraftIfValidThenLoad()"
          >
            <Icon name="refresh" size="xs" :class="{ 'animate-spin': busy && !loadingMore }" />
            <span>{{ label('refresh') }}</span>
          </button>
        </div>
      </div>

      <!-- 主筛选表单 -->
      <form class="space-y-3 px-4 py-3.5" @submit.prevent="submitFilters">
        <div class="primary-filters grid gap-2.5" :class="{ 'has-user-filter': canViewUsers }">
          <!-- 规范化路径 -->
          <div class="min-w-0">
            <label class="field-label" for="access-log-path">{{ label('path') }}</label>
            <div class="relative">
              <Icon name="terminal" size="xs" class="field-icon" />
              <input
                id="access-log-path"
                v-model="draft.path"
                type="text"
                class="input !h-9 !pl-8 font-mono !text-xs"
                :class="{ 'input-error': fieldErrors.path }"
                :aria-label="label('path')"
                :placeholder="label('pathPlaceholder')"
                @input="fieldErrors.path = undefined"
              />
            </div>
            <p v-if="fieldErrors.path" class="mt-1 text-[11px] text-rose-600 dark:text-rose-400" role="alert">
              {{ fieldErrors.path }}
            </p>
          </div>

          <!-- 状态码 -->
          <div class="min-w-0">
            <label class="field-label" for="access-log-status">{{ label('status') }}</label>
            <input
              id="access-log-status"
              v-model="draft.status"
              type="text"
              list="access-log-status-presets"
              class="input !h-9 font-mono !text-xs"
              :class="{ 'input-error': fieldErrors.status }"
              :aria-label="label('status')"
              :placeholder="label('statusPlaceholder')"
              @input="fieldErrors.status = undefined"
            />
            <datalist id="access-log-status-presets">
              <option value="200" />
              <option value="2xx" />
              <option value="3xx" />
              <option value="4xx" />
              <option value="401" />
              <option value="403" />
              <option value="429" />
              <option value="5xx" />
              <option value="502" />
            </datalist>
            <p v-if="fieldErrors.status" class="mt-1 text-[11px] text-rose-600 dark:text-rose-400" role="alert">
              {{ fieldErrors.status }}
            </p>
          </div>

          <!-- 访客 IP（经请求头发送） -->
          <div class="min-w-0">
            <label class="field-label flex items-center justify-between gap-1" for="access-log-ip">
              <span>{{ label('visitorIP') }}</span>
              <span class="inline-flex items-center gap-0.5 text-[10px] font-normal text-gray-400 dark:text-dark-400" :title="label('ipHeaderHint')">
                <Icon name="shield" size="xs" class="text-primary-500/80" />
              </span>
            </label>
            <div class="relative">
              <Icon name="globe" size="xs" class="field-icon" />
              <input
                id="access-log-ip"
                v-model="draft.ip"
                type="text"
                class="input !h-9 !pl-8 font-mono !text-xs"
                :aria-label="label('visitorIP')"
                :placeholder="label('ipPlaceholder')"
              />
            </div>
          </div>

          <!-- 用户 ID（仅当具备权限时展示） -->
          <div v-if="canViewUsers" class="min-w-0">
            <label class="field-label" for="access-log-user">{{ label('userId') }}</label>
            <div class="relative">
              <Icon name="user" size="xs" class="field-icon" />
              <input
                id="access-log-user"
                v-model="draft.user_id"
                type="text"
                inputmode="numeric"
                class="input !h-9 !pl-8 font-mono !text-xs"
                :class="{ 'input-error': fieldErrors.user_id }"
                :aria-label="label('userId')"
                :placeholder="label('userIdPlaceholder')"
                @input="fieldErrors.user_id = undefined"
              />
            </div>
            <p v-if="fieldErrors.user_id" class="mt-1 text-[11px] text-rose-600 dark:text-rose-400" role="alert">
              {{ fieldErrors.user_id }}
            </p>
          </div>

          <!-- 查询提交 -->
          <div class="submit-cell">
            <span class="submit-spacer field-label invisible" aria-hidden="true">{{ label('query') }}</span>
            <button
              type="submit"
              class="btn !h-9 w-full !gap-1.5 !rounded-lg !px-3.5 !text-xs"
              :class="hasPendingDraftChanges ? 'btn-primary' : 'btn-secondary'"
              :disabled="busy"
            >
              <Icon name="search" size="xs" />
              <span>{{ label('query') }}</span>
            </button>
          </div>
        </div>

        <!-- 折叠高级筛选面板 -->
        <div v-if="showMoreFilters" class="advanced-filters grid gap-2.5 border-t border-gray-100 pt-3 dark:border-dark-700/60">
          <div class="min-w-0">
            <label class="field-label" for="access-log-region">{{ label('region') }}</label>
            <input
              id="access-log-region"
              v-model="draft.region"
              type="text"
              class="input !h-9 !text-xs"
              :aria-label="label('region')"
              :placeholder="label('regionPlaceholder')"
            />
          </div>

          <div class="min-w-0">
            <label class="field-label" for="access-log-isp">{{ label('isp') }}</label>
            <input
              id="access-log-isp"
              v-model="draft.isp"
              type="text"
              class="input !h-9 !text-xs"
              :aria-label="label('isp')"
              :placeholder="label('ispPlaceholder')"
            />
          </div>

          <div class="min-w-0">
            <label class="field-label" for="access-log-asn">{{ label('asn') }}</label>
            <input
              id="access-log-asn"
              v-model="draft.asn"
              type="text"
              inputmode="numeric"
              class="input !h-9 font-mono !text-xs"
              :class="{ 'input-error': fieldErrors.asn }"
              :aria-label="label('asn')"
              :placeholder="label('asnPlaceholder')"
              @input="fieldErrors.asn = undefined"
            />
            <p v-if="fieldErrors.asn" class="mt-1 text-[11px] text-rose-600 dark:text-rose-400" role="alert">
              {{ fieldErrors.asn }}
            </p>
          </div>

          <div class="min-w-0">
            <label class="field-label" for="access-log-origin">{{ label('ipSource') }}</label>
            <select
              id="access-log-origin"
              v-model="origin"
              class="input !h-9 !text-xs"
              :aria-label="label('ipSource')"
              @change="applyDraftIfValidThenLoad()"
            >
              <option value="">{{ label('allOrigins') }}</option>
              <option v-for="key in ['cloudflare', 'dooki', 'direct', 'unknown']" :key="key" :value="key">
                {{ label(key === 'unknown' ? 'unconfirmed' : key) }}
              </option>
            </select>
          </div>

          <div class="min-w-0">
            <label class="field-label" for="access-log-size">{{ t('opsDiagnostics.sizeBucket') }}</label>
            <select
              id="access-log-size"
              v-model="size"
              class="input !h-9 !text-xs"
              :aria-label="t('opsDiagnostics.sizeBucket')"
              @change="applyDraftIfValidThenLoad()"
            >
              <option value="">{{ label('sizes') }}</option>
              <option v-for="key in ['>10MB', '5-10MB', '1-5MB', '0-1MB', '0', 'unknown']" :key="key" :value="key">
                {{ formatSizeBucket(key, label('unknown')) }}
              </option>
            </select>
          </div>
        </div>

        <!-- 已生效筛选条件标签条 -->
        <div v-if="hasAnyFilter" class="flex flex-wrap items-center gap-1.5 pt-0.5">
          <span class="text-[11px] font-medium text-gray-500 dark:text-dark-400">{{ label('activeFilters') }}:</span>
          <span
            v-for="chip in activeFilterChips"
            :key="chip.key"
            class="inline-flex items-center gap-1 rounded-md bg-primary-50/90 px-2 py-0.5 text-xs font-medium text-primary-800 ring-1 ring-inset ring-primary-200/80 dark:bg-primary-900/30 dark:text-primary-200 dark:ring-primary-700/50"
          >
            <span class="max-w-[16rem] truncate font-mono text-[11px]">{{ chip.text }}</span>
            <button
              type="button"
              class="rounded p-0.5 text-primary-600 transition-colors hover:bg-primary-100 hover:text-primary-900 dark:text-primary-300 dark:hover:bg-primary-800/60"
              :aria-label="`${label('clearFilter')} ${chip.text}`"
              @click="chip.clear()"
            >
              <Icon name="x" size="xs" />
            </button>
          </span>
          <button
            type="button"
            class="ml-auto text-xs font-medium text-primary-700 transition-colors hover:underline dark:text-primary-300"
            @click="resetAllFilters"
          >
            {{ label('reset') }}
          </button>
        </div>
      </form>

      <!-- 全量汇总指标栏（来自后端筛选后全量统计） -->
      <dl
        v-if="hasLoadedOnce || summary.total != null || summary.unique_ips != null"
        class="summary-grid grid border-t border-gray-100 bg-gray-50/40 dark:border-dark-700/60 dark:bg-dark-900/20"
        :class="canViewUsers ? 'cols-3' : 'cols-2'"
      >
        <div class="px-5 py-3.5">
          <dt class="flex items-center gap-2 text-xs font-medium text-gray-600 dark:text-dark-300">
            <span class="grid h-6 w-6 shrink-0 place-items-center rounded-lg bg-primary-50 text-primary-600 dark:bg-primary-900/30 dark:text-primary-400">
              <Icon name="chart" size="xs" :stroke-width="2" />
            </span>
            <span>{{ label('summaryTotal') }}</span>
          </dt>
          <dd class="mt-1.5 text-2xl font-semibold tracking-tight text-gray-900 dark:text-white">
            {{ formatNumber(summary.total) }}
          </dd>
          <dd class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
            {{ t('opsDiagnostics.sources.summaryLoaded', { n: entries.length.toLocaleString(locale) }) }}
          </dd>
        </div>

        <div class="px-5 py-3.5">
          <dt class="flex items-center gap-2 text-xs font-medium text-gray-600 dark:text-dark-300">
            <span class="grid h-6 w-6 shrink-0 place-items-center rounded-lg bg-sky-50 text-sky-600 dark:bg-sky-900/30 dark:text-sky-400">
              <Icon name="globe" size="xs" :stroke-width="2" />
            </span>
            <span>{{ label('summaryUniqueIps') }}</span>
          </dt>
          <dd class="mt-1.5 text-2xl font-semibold tracking-tight text-gray-900 dark:text-white">
            {{ formatNumber(summary.unique_ips) }}
          </dd>
          <dd class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
            {{ applied.ip ? label('summaryLockedIpHint') : label('summaryUniqueIpsHint') }}
          </dd>
        </div>

        <div v-if="canViewUsers" class="px-5 py-3.5">
          <dt class="flex items-center gap-2 text-xs font-medium text-gray-600 dark:text-dark-300">
            <span class="grid h-6 w-6 shrink-0 place-items-center rounded-lg bg-violet-50 text-violet-600 dark:bg-violet-900/30 dark:text-violet-400">
              <Icon name="users" size="xs" :stroke-width="2" />
            </span>
            <span>{{ label('summaryUniqueUsers') }}</span>
          </dt>
          <dd class="mt-1.5 text-2xl font-semibold tracking-tight text-gray-900 dark:text-white">
            {{ formatNumber(summary.unique_users) }}
          </dd>
          <dd class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
            {{ applied.user_id ? label('summaryLockedUserHint') : label('summaryAuthOnly') }}
          </dd>
        </div>
      </dl>
    </section>

    <!-- IP / 用户 联动聚焦横幅 -->
    <div
      v-if="focusState"
      class="focus-banner flex flex-wrap items-center justify-between gap-3 rounded-xl border border-primary-200 bg-primary-50/80 px-4 py-3 text-sm dark:border-primary-800/60 dark:bg-primary-950/35"
    >
      <div class="flex min-w-0 items-start gap-2.5">
        <span class="mt-0.5 grid h-7 w-7 shrink-0 place-items-center rounded-lg bg-primary-100 text-primary-700 dark:bg-primary-900/60 dark:text-primary-300">
          <Icon :name="focusState === 'user' ? 'user' : 'globe'" size="sm" />
        </span>
        <div class="min-w-0">
          <p class="font-medium text-primary-950 dark:text-primary-100">
            <template v-if="focusState === 'ip'">
              {{ t('opsDiagnostics.sources.focusIpTitle', { ip: applied.ip }) }}
            </template>
            <template v-else-if="focusState === 'user'">
              {{ t('opsDiagnostics.sources.focusUserTitle', { id: applied.user_id }) }}
            </template>
            <template v-else>
              {{ t('opsDiagnostics.sources.focusBothTitle', { ip: applied.ip, id: applied.user_id }) }}
            </template>
          </p>
          <p class="mt-0.5 text-xs text-primary-800/80 dark:text-primary-200/80">
            <template v-if="focusState === 'ip'">
              {{ canViewUsers
                ? t('opsDiagnostics.sources.focusIpWithUsers', {
                  users: formatNumber(summary.unique_users),
                  total: formatNumber(summary.total)
                })
                : t('opsDiagnostics.sources.focusIpNoUsers', { total: formatNumber(summary.total) })
              }}
            </template>
            <template v-else-if="focusState === 'user'">
              {{ t('opsDiagnostics.sources.focusUserSummary', {
                ips: formatNumber(summary.unique_ips),
                total: formatNumber(summary.total)
              }) }}
            </template>
            <template v-else>
              {{ t('opsDiagnostics.sources.focusIpNoUsers', { total: formatNumber(summary.total) }) }}
            </template>
          </p>
        </div>
      </div>
      <button
        type="button"
        class="btn btn-secondary !h-8 !rounded-lg !px-3 !text-xs"
        @click="exitFocus"
      >
        {{ label('exitFocus') }}
      </button>
    </div>

    <!-- 主日志表格卡片 -->
    <section class="card overflow-hidden">
      <!-- 数据覆盖与口径状态栏 -->
      <div class="flex flex-wrap items-center justify-between gap-2.5 border-b border-gray-100 bg-gray-50/50 px-4 py-2.5 text-xs text-gray-500 dark:border-dark-700/60 dark:bg-dark-900/30 dark:text-dark-300">
        <div class="flex flex-wrap items-center gap-2">
          <template v-if="windowInfo">
            <span v-if="windowInfo.outside" class="status-pill status-pill-warn">
              <Icon name="exclamationTriangle" size="xs" />
              {{ label('outside') }}
            </span>
            <span v-else-if="windowInfo.partial" class="status-pill status-pill-warn">
              <Icon name="infoCircle" size="xs" />
              {{ t('opsDiagnostics.partial', { time: timestamp(windowInfo.start) + ' – ' + timestamp(windowInfo.end) }) }}
            </span>
            <span v-else class="inline-flex items-center gap-1.5 font-mono text-[11px] text-gray-600 dark:text-dark-300">
              <Icon name="clock" size="xs" class="text-gray-400 dark:text-dark-400" />
              {{ timestamp(windowInfo.start) }} – {{ timestamp(windowInfo.end) }}
            </span>
            <span v-if="isStale" class="status-pill status-pill-warn">
              {{ t('opsDiagnostics.stale') }}
            </span>
            <span v-if="windowInfo.parse_errors" class="status-pill status-pill-warn">
              {{ t('opsDiagnostics.parse', { n: windowInfo.parse_errors }) }}
            </span>
          </template>
          <span v-else>{{ label('logScope') }}</span>
        </div>

        <div class="flex flex-wrap items-center gap-3">
          <span v-if="hasLoadedOnce && !canViewUsers" class="inline-flex items-center gap-1 text-gray-500 dark:text-dark-400">
            <Icon name="lock" size="xs" />
            <span>{{ label('userAccessRestricted') }}</span>
          </span>
          <span v-if="windowInfo" class="text-gray-500 dark:text-dark-400">
            {{ t('opsDiagnostics.updated', { time: timestamp(windowInfo.until) }) }}
          </span>
          <button
            type="button"
            class="inline-flex items-center gap-1 font-medium text-gray-600 transition-colors hover:text-gray-900 dark:text-dark-300 dark:hover:text-white"
            :aria-expanded="showMethodNote"
            @click="showMethodNote = !showMethodNote"
          >
            <Icon name="infoCircle" size="xs" />
            <span>{{ label('method') }}</span>
          </button>
        </div>
      </div>

      <div
        v-if="showMethodNote"
        class="border-b border-gray-100 bg-gray-50/80 px-4 py-2.5 text-xs leading-5 text-gray-600 dark:border-dark-700/60 dark:bg-dark-900/40 dark:text-dark-300"
      >
        {{ label('logMethodNote') }}
      </div>

      <!-- 错误提示 -->
      <div
        v-if="error"
        role="alert"
        class="flex flex-wrap items-center justify-between gap-3 border-b border-amber-200/80 bg-amber-50/80 px-4 py-3 text-xs text-amber-900 dark:border-amber-800/50 dark:bg-amber-950/40 dark:text-amber-200"
      >
        <div class="flex items-center gap-2">
          <Icon name="exclamationCircle" size="sm" class="shrink-0" />
          <span>{{ error }}</span>
        </div>
        <button
          type="button"
          class="font-medium text-amber-900 underline underline-offset-2 hover:text-amber-700 dark:text-amber-200 dark:hover:text-white"
          :disabled="busy"
          @click="load()"
        >
          {{ label('retry') }}
        </button>
      </div>

      <!-- 首次加载骨架屏 -->
      <div v-if="busy && !entries.length && !error" role="status" class="space-y-3 p-5">
        <div class="flex items-center gap-2 text-xs text-gray-500 dark:text-dark-400">
          <span class="spinner !h-4 !w-4 text-primary-500" aria-hidden="true"></span>
          <span>{{ t('opsDiagnostics.loading') }}</span>
        </div>
        <div v-for="i in 6" :key="i" class="grid grid-cols-12 gap-3 py-1">
          <div class="skeleton col-span-2 h-8"></div>
          <div class="skeleton col-span-4 h-8"></div>
          <div class="skeleton col-span-1 h-8"></div>
          <div class="skeleton col-span-2 h-8"></div>
          <div class="skeleton col-span-2 h-8"></div>
          <div class="skeleton col-span-1 h-8"></div>
        </div>
      </div>

      <!-- 空状态 -->
      <div
        v-else-if="!entries.length && !error"
        role="status"
        class="flex flex-col items-center justify-center gap-2.5 px-4 py-14 text-center text-gray-500 dark:text-dark-400"
      >
        <Icon name="inbox" size="xl" class="text-gray-300 dark:text-dark-600" />
        <p class="text-sm font-medium text-gray-700 dark:text-gray-200">
          {{ hasAnyFilter ? label('noMatchesFiltered') : t('opsDiagnostics.empty') }}
        </p>
        <p class="max-w-md text-xs text-gray-500 dark:text-dark-400">
          {{ label('logScope') }}
        </p>
        <button
          v-if="hasAnyFilter"
          type="button"
          class="btn btn-secondary mt-1 !h-8 !rounded-lg !px-3 !text-xs"
          @click="resetAllFilters"
        >
          {{ label('reset') }}
        </button>
      </div>

      <!-- 逐请求日志表格 -->
      <table v-if="entries.length" class="log-table w-full table-fixed text-left" :class="{ 'opacity-60 transition-opacity': busy && !loadingMore }">
        <thead class="bg-gray-50/80 text-xs text-gray-500 dark:bg-dark-900/60 dark:text-dark-300">
          <tr>
            <th :class="canViewUsers ? 'w-[13.5%]' : 'w-[14.5%]'">{{ label('logTime') }}</th>
            <th :class="canViewUsers ? 'w-[24.5%]' : 'w-[27.5%]'">{{ label('logRequest') }}</th>
            <th class="w-[7%]">{{ label('logStatus') }}</th>
            <th :class="canViewUsers ? 'w-[16%]' : 'w-[17.5%]'">{{ label('visitorIP') }}</th>
            <th v-if="canViewUsers" class="w-[8%]">{{ label('logUser') }}</th>
            <th :class="canViewUsers ? 'w-[14.5%]' : 'w-[16.5%]'">{{ label('location') }} / {{ label('isp') }}</th>
            <th :class="canViewUsers ? 'w-[12%]' : 'w-[13%]'" class="text-right">{{ label('logLatencyTraffic') }}</th>
            <th class="w-9"><span class="sr-only">{{ label('logDetails') }}</span></th>
          </tr>
        </thead>
        <tbody v-for="row in entries" :key="row.id">
          <tr class="log-row" :class="{ active: expandedId === row.id }">
            <!-- 时间 & Host -->
            <td class="cell-time">
              <div class="whitespace-nowrap font-mono text-xs font-medium text-gray-800 dark:text-gray-100" :title="fullTimestamp(row.at)">
                {{ timestamp(row.at) }}
              </div>
              <small class="truncate" :title="row.host">{{ row.host || '—' }}</small>
            </td>

            <!-- 方法 / 规范化路径 / 分类 / Responses 专项耗时 -->
            <td class="cell-request">
              <div class="flex min-w-0 items-center gap-1.5">
                <span
                  v-if="row.method"
                  class="shrink-0 rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase leading-none ring-1 ring-inset"
                  :class="methodBadgeClass(row.method)"
                >
                  {{ row.method }}
                </span>
                <span
                  v-if="row.path"
                  class="min-w-0 truncate font-mono text-xs text-gray-900 dark:text-gray-100"
                  :title="row.path"
                >
                  <span
                    v-for="(seg, idx) in splitPathSegments(row.path)"
                    :key="idx"
                    :class="seg.isParam ? 'text-primary-600 dark:text-primary-400' : ''"
                  >{{ seg.text }}</span>
                </span>
                <span v-else class="font-mono text-xs text-gray-400 dark:text-dark-400">—</span>
              </div>
              <div class="mt-1 flex flex-wrap items-center gap-1.5">
                <span
                  class="inline-flex items-center rounded px-1.5 py-0.5 text-[10px] font-medium leading-none ring-1 ring-inset"
                  :class="categoryBadgeClass(entryCategory(row))"
                >
                  {{ label(categoryLabelKey(entryCategory(row))) }}
                </span>
                <span
                  v-if="hasResponsesTiming(row)"
                  class="inline-flex items-center gap-1 rounded bg-gray-100 px-1.5 py-0.5 font-mono text-[10px] leading-none text-gray-600 dark:bg-dark-700/80 dark:text-dark-300"
                  :title="label('logUpload')"
                >
                  {{ label('readShort') }} {{ formatSec(row.read_ms) }} · {{ label('visibleShort') }} {{ formatSec(row.visible_ms) }}
                </span>
              </div>
            </td>

            <!-- 状态码 -->
            <td class="cell-status" :data-label="label('logStatus')">
              <span
                class="inline-flex items-center rounded-md px-2 py-0.5 font-mono text-xs font-semibold ring-1 ring-inset"
                :class="statusBadgeClass(row.status)"
              >
                {{ row.status }}
              </span>
            </td>

            <!-- 访客 IP & 来源 -->
            <td class="cell-ip" :data-label="label('visitorIP')">
              <div v-if="row.client_ip" class="flex min-w-0 items-center gap-1">
                <button
                  type="button"
                  class="drill-link min-w-0 truncate font-mono text-xs"
                  :class="{ locked: applied.ip === row.client_ip }"
                  :title="label('clickIpHint')"
                  @click="inspectIp(row.client_ip)"
                >
                  {{ row.client_ip }}
                </button>
                <button
                  type="button"
                  class="copy-btn shrink-0"
                  :aria-label="`${label('copyIp')} ${row.client_ip}`"
                  :title="copiedRowId === row.id ? label('copied') : label('copyIp')"
                  @click="copyIp(row)"
                >
                  <Icon :name="copiedRowId === row.id ? 'check' : 'copy'" size="xs" :class="copiedRowId === row.id ? 'text-emerald-600 dark:text-emerald-400' : ''" />
                </button>
              </div>
              <span v-else class="font-mono text-xs text-gray-400 dark:text-dark-400">—</span>
              <small>
                <span v-if="!row.client_ip" class="unconfirmed-tag">{{ label('unconfirmed') }}</span>
                <span v-else>{{ originText(row) }}</span>
              </small>
            </td>

            <!-- 用户 ID（仅当具备权限时展示） -->
            <td v-if="canViewUsers" class="cell-user" :data-label="label('logUser')">
              <button
                v-if="row.user_id != null"
                type="button"
                class="drill-link font-mono text-xs"
                :class="{ locked: applied.user_id === String(row.user_id) }"
                :title="t('opsDiagnostics.sources.clickUserHint', { id: row.user_id })"
                @click="inspectUser(row.user_id)"
              >
                #{{ row.user_id }}
              </button>
              <span v-else class="text-xs text-gray-400 dark:text-dark-500" :title="label('unauthenticated')">—</span>
            </td>

            <!-- 地区 / 运营商 / ASN -->
            <td class="cell-geo" :data-label="label('location')">
              <div class="truncate text-xs font-medium text-gray-800 dark:text-gray-100" :title="formatLocation(row)">
                {{ formatLocation(row) }}
              </div>
              <small class="truncate" :title="`${row.isp || '—'}${row.asn ? ' · AS' + row.asn : ''}`">
                {{ row.isp || '—' }} {{ row.asn ? '· AS' + row.asn : '' }}
              </small>
            </td>

            <!-- 耗时与收发流量 -->
            <td class="cell-metrics text-right" :data-label="label('logLatencyTraffic')">
              <div class="font-mono text-xs font-medium text-gray-900 dark:text-gray-100">
                {{ formatDurationMs(row.duration_ms) }}
              </div>
              <small class="font-mono">{{ formatEntryBytes(row) }}</small>
            </td>

            <!-- 展开详情 -->
            <td class="cell-expand">
              <button
                type="button"
                class="expand-btn"
                :aria-label="label('logDetails')"
                :aria-expanded="expandedId === row.id"
                :aria-controls="'access-log-detail-' + row.id"
                @click="expandedId = expandedId === row.id ? undefined : row.id"
              >
                <Icon name="chevronDown" size="xs" class="transition-transform duration-150" :class="{ 'rotate-180': expandedId === row.id }" />
              </button>
            </td>
          </tr>

          <!-- 展开详情行 -->
          <tr v-if="expandedId === row.id" :id="'access-log-detail-' + row.id" class="log-detail">
            <td :colspan="canViewUsers ? 8 : 7">
              <div class="space-y-3 py-1">
                <div class="grid gap-x-6 gap-y-2.5 sm:grid-cols-2 lg:grid-cols-4">
                  <div>
                    <div class="detail-label">{{ label('logTime') }}</div>
                    <div class="detail-value font-mono">{{ fullTimestamp(row.at) }}</div>
                  </div>
                  <div>
                    <div class="detail-label">{{ label('endpoint') }}</div>
                    <div class="detail-value font-mono">{{ row.host || '—' }}</div>
                  </div>
                  <div class="sm:col-span-2">
                    <div class="detail-label">{{ label('path') }}</div>
                    <div class="detail-value break-all font-mono">
                      {{ row.method ? `${row.method} ` : '' }}{{ row.path || '—' }}
                    </div>
                  </div>
                  <div>
                    <div class="detail-label">{{ label('duration') }}</div>
                    <div class="detail-value font-mono">{{ formatDurationMs(row.duration_ms) }}</div>
                  </div>
                  <div>
                    <div class="detail-label">{{ label('trafficBytes') }}</div>
                    <div class="detail-value font-mono">{{ formatEntryBytes(row) }}</div>
                  </div>
                  <div>
                    <div class="detail-label">{{ t('opsDiagnostics.sizeBucket') }}</div>
                    <div class="detail-value">{{ formatSizeBucket(row.size, label('unknown')) }}</div>
                  </div>
                  <div>
                    <div class="detail-label">{{ label('responsesTiming') }}</div>
                    <div v-if="hasResponsesTiming(row)" class="detail-value font-mono">
                      {{ label('readShort') }} {{ formatSec(row.read_ms) }} · {{ label('visibleShort') }} {{ formatSec(row.visible_ms) }}
                    </div>
                    <div v-else class="detail-value text-gray-400 dark:text-dark-400">{{ label('responsesTimingNA') }}</div>
                  </div>
                </div>

                <!-- 快捷关联钻取动作 -->
                <div v-if="row.client_ip || (canViewUsers && row.user_id != null)" class="flex flex-wrap items-center gap-2 border-t border-gray-200/70 pt-2.5 dark:border-dark-700/70">
                  <button
                    v-if="row.client_ip"
                    type="button"
                    class="btn btn-secondary !h-7 !gap-1.5 !rounded-lg !px-2.5 !text-xs"
                    @click="inspectIp(row.client_ip)"
                  >
                    <Icon name="globe" size="xs" />
                    <span>{{ label('filterByIp') }}</span>
                  </button>
                  <button
                    v-if="canViewUsers && row.user_id != null"
                    type="button"
                    class="btn btn-secondary !h-7 !gap-1.5 !rounded-lg !px-2.5 !text-xs"
                    @click="inspectUser(row.user_id)"
                  >
                    <Icon name="user" size="xs" />
                    <span>{{ label('filterByUser') }}</span>
                  </button>
                </div>
              </div>
            </td>
          </tr>
        </tbody>
      </table>

      <!-- 固定时间窗游标翻页 -->
      <button
        v-if="next"
        type="button"
        class="flex w-full items-center justify-center gap-2 border-t border-gray-100 py-3.5 text-xs font-medium text-primary-700 transition-colors hover:bg-gray-50 disabled:opacity-50 dark:border-dark-700/60 dark:text-primary-300 dark:hover:bg-dark-800/60"
        :disabled="busy"
        @click="load(next)"
      >
        <span v-if="loadingMore" class="spinner !h-3.5 !w-3.5" aria-hidden="true"></span>
        <span>{{ label('more') }}</span>
      </button>
    </section>
  </div>
</template>

<style scoped>
.traffic-pill { @apply rounded-lg border border-transparent px-2.5 py-1 text-xs font-medium text-gray-600 transition-colors hover:bg-white hover:text-gray-900 dark:text-dark-300 dark:hover:bg-dark-800 dark:hover:text-white; }
.traffic-pill[aria-pressed=true] { @apply border-primary-200 bg-white text-primary-700 shadow-sm dark:border-primary-700/60 dark:bg-dark-800 dark:text-primary-300; }
.field-label { @apply mb-1 block text-[11px] font-medium text-gray-600 dark:text-dark-300; }
.field-icon { @apply pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-gray-400 dark:text-dark-400; }
.input { @apply w-full rounded-lg px-2.5 py-1 text-sm; }
select.input { @apply cursor-pointer pr-2; }
.primary-filters { grid-template-columns: minmax(14rem, 2.2fr) minmax(8rem, 0.9fr) minmax(10rem, 1.3fr) auto; }
.primary-filters.has-user-filter { grid-template-columns: minmax(13rem, 2fr) minmax(7.5rem, 0.85fr) minmax(9.5rem, 1.2fr) minmax(7.5rem, 0.9fr) auto; }
.advanced-filters { grid-template-columns: repeat(5, minmax(0, 1fr)); }
.summary-grid.cols-3 { grid-template-columns: repeat(3, minmax(0, 1fr)); }
.summary-grid.cols-2 { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.summary-grid > div + div { @apply border-l border-gray-100 dark:border-dark-700/60; }
.status-pill { @apply inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[11px] font-medium; }
.status-pill-warn { @apply bg-amber-50 text-amber-800 ring-1 ring-inset ring-amber-200/80 dark:bg-amber-900/30 dark:text-amber-200 dark:ring-amber-700/50; }
.log-table th, .log-table td { @apply border-t border-gray-100 px-3 py-2.5 align-middle dark:border-dark-700/60; overflow-wrap: anywhere; }
.log-table th { @apply border-t-0 py-2.5 font-medium; }
.log-table th:first-child, .log-table td:first-child { @apply pl-4; }
.log-table small { @apply mt-1 block text-[11px] text-gray-500 dark:text-dark-400; }
.log-row { @apply transition-colors duration-150; }
.log-row:hover, .log-row.active, .log-detail { @apply bg-gray-50/80 dark:bg-dark-900/45; }
.log-detail td { @apply border-0 pb-4 pt-1 text-xs; }
.detail-label { @apply text-[11px] text-gray-500 dark:text-dark-400; }
.detail-value { @apply mt-0.5 text-xs text-gray-800 dark:text-gray-100; }
.drill-link { @apply inline-flex items-center rounded px-1 py-0.5 font-medium text-primary-700 underline decoration-primary-300/80 decoration-dashed underline-offset-2 transition-colors hover:bg-primary-50 hover:text-primary-800 dark:text-primary-300 dark:decoration-primary-700 dark:hover:bg-primary-900/40 dark:hover:text-primary-200; }
.drill-link.locked { @apply bg-primary-100/90 text-primary-900 no-underline ring-1 ring-inset ring-primary-300 dark:bg-primary-900/50 dark:text-primary-100 dark:ring-primary-700; }
.copy-btn { @apply grid h-6 w-6 place-items-center rounded text-gray-400 opacity-60 transition-all hover:bg-gray-100 hover:text-gray-700 hover:opacity-100 dark:text-dark-400 dark:hover:bg-dark-700 dark:hover:text-gray-200; }
.log-row:hover .copy-btn, .copy-btn:focus-visible { @apply opacity-100; }
.unconfirmed-tag { @apply inline-flex rounded bg-amber-50 px-1.5 py-0.5 text-[10px] font-medium text-amber-800 ring-1 ring-inset ring-amber-200/80 dark:bg-amber-900/30 dark:text-amber-300 dark:ring-amber-700/50; }
.expand-btn { @apply grid h-7 w-7 place-items-center rounded-lg text-gray-400 transition-colors hover:bg-primary-50 hover:text-primary-700 dark:text-dark-400 dark:hover:bg-dark-700 dark:hover:text-primary-300; }

@container (max-width: 60rem) {
  .primary-filters,
  .primary-filters.has-user-filter { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .primary-filters .submit-cell { grid-column: 1 / -1; }
  .primary-filters .submit-spacer { display: none; }
  .advanced-filters { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}

@container (max-width: 56rem) {
  .log-table, .log-table tbody, .log-detail, .log-detail td { display: block; }
  .log-table thead { display: none; }
  .log-row { @apply relative grid grid-cols-2 gap-3 border-t border-gray-100 p-4 dark:border-dark-700/60; }
  .log-row td { @apply border-none p-0 text-left; }
  .log-row .cell-time { @apply col-span-2 pr-9; }
  .log-row .cell-request { @apply col-span-2; }
  .log-row .cell-metrics { @apply text-left; }
  .log-row .cell-expand { @apply absolute right-3 top-3; }
  .log-row td[data-label]::before { content: attr(data-label); @apply mb-1 block text-[11px] font-medium text-gray-500 dark:text-dark-400; }
  .copy-btn { @apply opacity-100; }
}

@container (max-width: 34rem) {
  .primary-filters,
  .primary-filters.has-user-filter,
  .advanced-filters { grid-template-columns: minmax(0, 1fr); }
  .summary-grid.cols-3,
  .summary-grid.cols-2 { grid-template-columns: minmax(0, 1fr); }
  .summary-grid > div + div { @apply border-l-0 border-t border-gray-100 dark:border-dark-700/60; }
  .summary-grid > div { @apply px-4 py-3; }
}
</style>
