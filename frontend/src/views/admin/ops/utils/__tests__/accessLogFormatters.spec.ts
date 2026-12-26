import { describe, expect, it } from 'vitest'
import {
  formatBytes,
  formatDurationMs,
  isValidAsnFilter,
  isValidPathPrefix,
  isValidPositiveInt64,
  isValidStatusFilter,
  matchesTrafficFilter,
  normalizeAsnFilter,
  normalizeStatusFilter,
  resolveTrafficCategory,
  splitPathSegments
} from '../accessLogFormatters'

describe('accessLogFormatters', () => {
  it('resolves category with legacy Responses automation fallback', () => {
    expect(resolveTrafficCategory({ category: 'ai', automation: false })).toBe('ai')
    expect(resolveTrafficCategory({ category: 'user', automation: false })).toBe('user')
    expect(resolveTrafficCategory({ category: 'admin', automation: false })).toBe('admin')
    expect(resolveTrafficCategory({ category: 'system', automation: false })).toBe('system')
    expect(resolveTrafficCategory({ automation: false })).toBe('ai')
    expect(resolveTrafficCategory({ automation: true })).toBe('system')
  })

  it('matches traffic filters accurately including business and legacy automation', () => {
    expect(matchesTrafficFilter({ category: 'ai' }, 'business')).toBe(true)
    expect(matchesTrafficFilter({ category: 'user' }, 'business')).toBe(true)
    expect(matchesTrafficFilter({ category: 'admin' }, 'business')).toBe(false)
    expect(matchesTrafficFilter({ category: 'system' }, 'business')).toBe(false)
    expect(matchesTrafficFilter({ category: 'system' }, 'automation')).toBe(true)
    expect(matchesTrafficFilter({ category: 'admin' }, 'all')).toBe(true)
  })

  it('validates path prefix, status filter, user_id and asn', () => {
    expect(isValidPathPrefix('')).toBe(true)
    expect(isValidPathPrefix('/v1/responses')).toBe(true)
    expect(isValidPathPrefix('/api/v1/users/:id')).toBe(true)
    expect(isValidPathPrefix('v1/responses')).toBe(false)

    expect(isValidStatusFilter('')).toBe(true)
    expect(isValidStatusFilter('200')).toBe(true)
    expect(isValidStatusFilter('4XX')).toBe(true)
    expect(normalizeStatusFilter(' 5XX ')).toBe('5xx')
    expect(isValidStatusFilter('600')).toBe(false)
    expect(isValidStatusFilter('20')).toBe(false)

    expect(isValidPositiveInt64('1')).toBe(true)
    expect(isValidPositiveInt64('9223372036854775807')).toBe(true)
    expect(isValidPositiveInt64('9223372036854775808')).toBe(false)
    expect(isValidPositiveInt64('0')).toBe(false)
    expect(isValidPositiveInt64('-5')).toBe(false)

    expect(normalizeAsnFilter(' AS4134 ')).toBe('4134')
    expect(isValidAsnFilter('AS4134')).toBe(true)
    expect(isValidAsnFilter('4134')).toBe(true)
    expect(isValidAsnFilter('ASabc')).toBe(false)
    expect(isValidAsnFilter('0')).toBe(false)
    expect(isValidAsnFilter('AS4294967296')).toBe(false)
    expect(isValidPathPrefix('/api?secret')).toBe(false)
    expect(isValidPathPrefix('/' + 'a'.repeat(160))).toBe(false)
  })

  it('formats bytes, durations and splits :id path segments safely', () => {
    expect(formatBytes(null)).toBeNull()
    expect(formatBytes(undefined)).toBeNull()
    expect(formatBytes(0)).toBe('0 B')
    expect(formatBytes(1536)).toBe('1.5 KB')
    expect(formatBytes(2 * 1024 * 1024)).toBe('2.00 MB')

    expect(formatDurationMs(null)).toBe('—')
    expect(formatDurationMs(42)).toBe('42 ms')
    expect(formatDurationMs(1450)).toBe('1.45 s')
    expect(formatDurationMs(65000)).toBe('1m 5s')

    expect(splitPathSegments('/api/v1/users/:id/keys/:key_id')).toEqual([
      { text: '/api/v1/users/', isParam: false },
      { text: ':id', isParam: true },
      { text: '/keys/', isParam: false },
      { text: ':key_id', isParam: true }
    ])
  })
})
