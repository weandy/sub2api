import { expect, it } from 'vitest'
import { accountCacheRateTone, formatAccountCacheRate, formatRequestCacheRate, getRequestCacheRate, requestCacheRateTone } from '@/utils/cacheRate'

it.each([
  [1280, 98400, 2100, 0, '96.7%'], [4200, 0, 18500, 0, '0%'], [0, 0, 8, 0, '0%'],
  [120000, 42, 0, 0, '<0.1%'], [2000, 1, 0, 0, '<0.1%'], [1999, 1, 0, 0, '0.1%'],
  [1, 1, 0, 0, '50.0%'], [0, 5, 0, 0, '100%'], [0, 0, 0, 0, '-'], [-2, 1, 0, 0, '-'],
  [100, -10, 0, 0, '-'], [-1, 100, 0, 0, '-'],
  [1, 99, 0, 1, '-'], [Infinity, 1, 0, 0, '-'], [1, NaN, 0, 0, '-']
] as const)('CacheRate request %s/%s/%s image=%s', (input_tokens, cache_read_tokens, cache_creation_tokens, image_count, expected) => {
  const row = { input_tokens, cache_read_tokens, cache_creation_tokens, image_count, image_input_tokens: 10000, output_tokens: 20000, cache_creation_1h_tokens: 400, cache_creation_5m_tokens: 300 }
  expect(formatRequestCacheRate(row)).toBe(expected)
  expect(requestCacheRateTone(row)).toContain(expected === '-' ? 'gray' : ['0%', '<0.1%'].includes(expected) ? 'amber' : 'emerald')
  expect(getRequestCacheRate(row).reason).toBe(image_count ? 'image' : expected === '-' ? 'empty' : null)
})

it('CacheRate treats missing or null image counts as text', () => {
  const row = { input_tokens: 1, cache_read_tokens: 1, cache_creation_tokens: 0 }
  for (const image_count of [null, undefined]) {
    expect(getRequestCacheRate({ ...row, image_count } as unknown as Parameters<typeof getRequestCacheRate>[0])).toEqual({
      input: 1, read: 1, creation: 0, denominator: 2, percent: 50, reason: null
    })
  }
})

it.each([
  [0, 90, null, 'gray'], [1, null, null, 'gray'], [1, NaN, null, 'gray'], [1, -5, null, 'gray'], [1, 0, '0.0%', 'red'],
  [1, 0.01, '<0.1%', 'red'], [1, 49.99, '50.0%', 'red'], [1, 50, '50.0%', 'amber'],
  [1, 74.99, '75.0%', 'amber'], [1, 75, '75.0%', 'emerald'], [1, 100, '100.0%', 'emerald']
] as const)('CacheRate samples %s average %s', (n, avg_pct, expected, tone) => {
  const stats = { n, avg_pct, weighted_pct: 1, cache_read_tokens: 1, cache_creation_tokens: 0, input_tokens: 99 }
  expect(formatAccountCacheRate(stats, 'avg_pct')).toBe(expected)
  expect(formatAccountCacheRate(stats, 'weighted_pct')).toBe(n ? '1.0%' : null)
  expect(accountCacheRateTone(stats)).toContain(tone)
  expect(accountCacheRateTone(stats, 'weighted_pct')).toContain(n ? 'red' : 'gray')
})

it('CacheRate tones weighted_pct independently from avg_pct', () => {
  const base = { n: 10, avg_pct: 85, cache_read_tokens: 1, cache_creation_tokens: 0, input_tokens: 99 }
  expect(accountCacheRateTone({ ...base, weighted_pct: 30 }, 'weighted_pct')).toContain('red')
  expect(accountCacheRateTone({ ...base, weighted_pct: 60 }, 'weighted_pct')).toContain('amber')
  expect(accountCacheRateTone({ ...base, weighted_pct: 92 }, 'weighted_pct')).toContain('emerald')
  expect(accountCacheRateTone({ ...base, weighted_pct: null }, 'weighted_pct')).toContain('gray')
})
