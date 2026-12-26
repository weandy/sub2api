import type { TrafficCategory } from '@/api/admin/opsDiagnostics'

export type TrafficFilterValue = 'business' | 'all' | 'ai' | 'user' | 'admin' | 'system'

export const TRAFFIC_FILTER_OPTIONS: ReadonlyArray<{
  value: TrafficFilterValue
  labelKey: string
}> = [
  { value: 'business', labelKey: 'categoryBusiness' },
  { value: 'all', labelKey: 'categoryAll' },
  { value: 'ai', labelKey: 'categoryAi' },
  { value: 'user', labelKey: 'categoryUser' },
  { value: 'admin', labelKey: 'categoryAdmin' },
  { value: 'system', labelKey: 'categorySystem' }
]

const VALID_CATEGORIES = new Set<TrafficCategory>(['ai', 'user', 'admin', 'system'])

export function resolveTrafficCategory(row: {
  category?: TrafficCategory
  automation?: boolean
}): TrafficCategory {
  if (row.category && VALID_CATEGORIES.has(row.category)) {
    return row.category
  }
  return row.automation ? 'system' : 'ai'
}

export function matchesTrafficFilter(
  row: { category?: TrafficCategory; automation?: boolean },
  filter: string
): boolean {
  if (!filter || filter === 'all') return true
  const category = resolveTrafficCategory(row)
  if (filter === 'business') return category === 'ai' || category === 'user'
  if (filter === 'automation') return category === 'system'
  return category === filter
}

export function categoryLabelKey(category: TrafficCategory): string {
  switch (category) {
    case 'ai':
      return 'categoryAi'
    case 'user':
      return 'categoryUser'
    case 'admin':
      return 'categoryAdmin'
    case 'system':
      return 'categorySystem'
  }
}

export function categoryBadgeClass(category: TrafficCategory): string {
  switch (category) {
    case 'ai':
      return 'bg-primary-50 text-primary-700 ring-primary-200/80 dark:bg-primary-900/30 dark:text-primary-300 dark:ring-primary-700/50'
    case 'user':
      return 'bg-sky-50 text-sky-700 ring-sky-200/80 dark:bg-sky-900/30 dark:text-sky-300 dark:ring-sky-700/50'
    case 'admin':
      return 'bg-violet-50 text-violet-700 ring-violet-200/80 dark:bg-violet-900/30 dark:text-violet-300 dark:ring-violet-700/50'
    case 'system':
      return 'bg-slate-100 text-slate-600 ring-slate-200/80 dark:bg-dark-700 dark:text-dark-300 dark:ring-dark-600'
  }
}

export function methodBadgeClass(method: string | undefined): string {
  switch ((method ?? '').toUpperCase()) {
    case 'GET':
    case 'HEAD':
      return 'bg-sky-50 text-sky-700 ring-sky-200/80 dark:bg-sky-900/30 dark:text-sky-300 dark:ring-sky-800/60'
    case 'POST':
      return 'bg-primary-50 text-primary-700 ring-primary-200/80 dark:bg-primary-900/30 dark:text-primary-300 dark:ring-primary-800/60'
    case 'PUT':
    case 'PATCH':
      return 'bg-amber-50 text-amber-700 ring-amber-200/80 dark:bg-amber-900/30 dark:text-amber-300 dark:ring-amber-800/60'
    case 'DELETE':
      return 'bg-rose-50 text-rose-700 ring-rose-200/80 dark:bg-rose-900/30 dark:text-rose-300 dark:ring-rose-800/60'
    default:
      return 'bg-gray-100 text-gray-700 ring-gray-200 dark:bg-dark-700 dark:text-dark-300 dark:ring-dark-600'
  }
}

export function statusBadgeClass(status: number): string {
  if (status >= 200 && status < 300) {
    return 'bg-emerald-50 text-emerald-700 ring-emerald-200/80 dark:bg-emerald-900/30 dark:text-emerald-300 dark:ring-emerald-800/60'
  }
  if (status >= 300 && status < 400) {
    return 'bg-sky-50 text-sky-700 ring-sky-200/80 dark:bg-sky-900/30 dark:text-sky-300 dark:ring-sky-800/60'
  }
  if (status >= 400 && status < 500) {
    return 'bg-amber-50 text-amber-800 ring-amber-200/80 dark:bg-amber-900/30 dark:text-amber-300 dark:ring-amber-800/60'
  }
  if (status >= 500) {
    return 'bg-rose-50 text-rose-700 ring-rose-200/80 dark:bg-rose-900/30 dark:text-rose-300 dark:ring-rose-800/60'
  }
  return 'bg-gray-100 text-gray-700 ring-gray-200 dark:bg-dark-700 dark:text-dark-300 dark:ring-dark-600'
}

export function formatBytes(bytes: number | null | undefined): string | null {
  if (bytes == null || !Number.isFinite(bytes) || bytes < 0) return null
  if (bytes < 1024) return `${Math.round(bytes)} B`
  if (bytes < 1024 * 1024) {
    const kb = bytes / 1024
    return `${kb >= 100 ? kb.toFixed(0) : kb.toFixed(1)} KB`
  }
  if (bytes < 1024 * 1024 * 1024) {
    const mb = bytes / (1024 * 1024)
    return `${mb >= 100 ? mb.toFixed(1) : mb.toFixed(2)} MB`
  }
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`
}

export function formatDurationMs(ms: number | null | undefined): string {
  if (ms == null || !Number.isFinite(ms) || ms < 0) return '—'
  if (ms < 1000) return `${Math.round(ms)} ms`
  if (ms < 60000) {
    const sec = ms / 1000
    return `${sec >= 10 ? sec.toFixed(1) : sec.toFixed(2)} s`
  }
  const minutes = Math.floor(ms / 60000)
  const remSec = Math.round((ms % 60000) / 1000)
  return `${minutes}m ${remSec}s`
}

export function formatSizeBucket(value: string | undefined, unknownLabel: string): string {
  if (!value) return '—'
  if (value === 'unknown') return unknownLabel
  if (value === '0') return '0 B'
  return value.replace('>', '> ').replace('-', '–').replace('MB', ' MB')
}

export function isValidPositiveInt64(value: string): boolean {
  const trimmed = value.trim()
  if (!/^[1-9]\d{0,18}$/.test(trimmed)) return false
  if (trimmed.length === 19 && trimmed > '9223372036854775807') return false
  return true
}

export function isValidPathPrefix(value: string): boolean {
  const trimmed = value.trim()
  return trimmed === '' || /^\/[a-zA-Z0-9_./:*-]{0,159}$/.test(trimmed)
}

export function normalizeStatusFilter(value: string): string {
  return value.trim().toLowerCase()
}

export function isValidStatusFilter(value: string): boolean {
  const normalized = normalizeStatusFilter(value)
  return normalized === '' || /^([1-5]\d{2}|[1-5]xx)$/.test(normalized)
}

export function normalizeAsnFilter(value: string): string {
  return value.trim().replace(/^as/i, '').trim()
}

export function isValidAsnFilter(value: string): boolean {
  const normalized = normalizeAsnFilter(value)
  return normalized === '' || (/^\d+$/.test(normalized) && Number(normalized) > 0 && Number(normalized) <= 4294967295)
}

export function splitPathSegments(path: string): Array<{ text: string; isParam: boolean }> {
  if (!path) return []
  const parts = path.split(/(:[A-Za-z0-9_]+)/g).filter(Boolean)
  return parts.map(part => ({
    text: part,
    isParam: /^:[A-Za-z0-9_]+$/.test(part)
  }))
}
