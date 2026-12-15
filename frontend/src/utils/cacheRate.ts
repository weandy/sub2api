import type { CacheRateStats, UsageLog } from '@/types'

type CacheInput = Pick<UsageLog, 'input_tokens' | 'cache_read_tokens' | 'cache_creation_tokens' | 'image_count'>

const gray = 'text-gray-400 dark:text-gray-500'
const amber = 'text-amber-600 dark:text-amber-400'
const emerald = 'text-emerald-600 dark:text-emerald-400'
const red = 'text-red-600 dark:text-red-400'

export function getRequestCacheRate(row: CacheInput) {
  const input = row.input_tokens ?? 0
  const read = row.cache_read_tokens ?? 0
  const creation = row.cache_creation_tokens ?? 0
  const hasInvalidToken = !Number.isFinite(input) || !Number.isFinite(read) || !Number.isFinite(creation) || input < 0 || read < 0 || creation < 0
  const denominator = input + read + creation
  const reason = (row.image_count ?? 0) > 0 ? 'image'
    : hasInvalidToken || denominator <= 0 || !Number.isFinite(denominator) || !Number.isFinite(1000 * read) ? 'empty' : null
  return { input, read, creation, denominator, percent: reason ? null : 100 * read / denominator, reason }
}

export function formatRequestCacheRate(row: CacheInput): string {
  const { read, denominator, percent } = getRequestCacheRate(row)
  if (percent === null) return '-'
  if (read === 0) return '0%'
  const tenths = Math.round(1000 * read / denominator)
  if (read > 0 && tenths <= 0) return '<0.1%'
  return tenths >= 1000 ? '100%' : `${(tenths / 10).toFixed(1)}%`
}

export function requestCacheRateTone(row: CacheInput): string {
  const rate = formatRequestCacheRate(row)
  if (rate === '-') return gray
  return rate === '0%' || rate === '<0.1%' ? amber : emerald
}

export function formatAccountCacheRate(
  stats: CacheRateStats | null | undefined, metric: 'avg_pct' | 'weighted_pct'
): string | null {
  const percent = stats?.[metric]
  if (!stats || stats.n <= 0 || percent == null || !Number.isFinite(percent) || percent < 0) return null
  const tenths = Math.round(Math.min(percent, 100) * 10)
  return percent > 0 && tenths === 0 ? '<0.1%' : `${(tenths / 10).toFixed(1)}%`
}

export function accountCacheRateTone(
  stats?: CacheRateStats | null,
  metric: 'avg_pct' | 'weighted_pct' = 'avg_pct'
): string {
  const percent = stats?.[metric]
  if (!stats || stats.n <= 0 || percent == null || !Number.isFinite(percent) || percent < 0) return gray
  return percent < 50 ? red : percent < 75 ? amber : emerald
}
