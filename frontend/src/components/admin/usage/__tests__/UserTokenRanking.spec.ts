import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { nextTick } from 'vue'

import UserTokenRanking from '../UserTokenRanking.vue'

const getUserBreakdown = vi.fn()

vi.mock('@/api/admin/dashboard', () => ({
  getUserBreakdown: (...args: unknown[]) => getUserBreakdown(...args),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${JSON.stringify(params)}` : key,
    }),
  }
})

const item = (
  id: number,
  tokens: number,
  cache_rate?: {
    n: number
    avg_pct: number | null
    weighted_pct: number | null
    cache_read_tokens: number
    cache_creation_tokens: number
    input_tokens: number
  } | null
) => ({
  user_id: id,
  email: `u${id}@test.com`,
  requests: 10,
  input_tokens: tokens,
  output_tokens: 0,
  cache_tokens: 0,
  total_tokens: tokens,
  actual_cost: 0.5,
  ...(cache_rate !== undefined ? { cache_rate } : {}),
})

const tooltip = () => document.body.querySelector<HTMLElement>('[role="tooltip"]')

const mountRanking = (props: Record<string, unknown> = {}) =>
  mount(UserTokenRanking, {
    props: {
      startDate: '2026-07-01',
      endDate: '2026-07-08',
      filters: {},
      ...props,
    },
    global: { stubs: { Select: true, LoadingSpinner: true } },
    attachTo: document.body,
  })

describe('UserTokenRanking', () => {
  beforeEach(() => {
    getUserBreakdown.mockReset()
    getUserBreakdown.mockResolvedValue({
      users: [
        item(1, 100, {
          n: 12,
          avg_pct: 42.5,
          weighted_pct: 84.6,
          cache_read_tokens: 8460,
          cache_creation_tokens: 540,
          input_tokens: 1000,
        }),
        item(2, 50, {
          n: 0,
          avg_pct: null,
          weighted_pct: null,
          cache_read_tokens: 0,
          cache_creation_tokens: 0,
          input_tokens: 0,
        }),
        item(3, 20),
      ],
    })
  })

  afterEach(() => {
    vi.restoreAllMocks()
    expect(tooltip()).toBeNull()
  })

  it('loads on mount with shared filters and emits select-user with id + email on row click', async () => {
    const wrapper = mountRanking({ filters: { group_id: 3 }, model: 'claude-fable-5' })
    try {
      await flushPromises()

      expect(getUserBreakdown).toHaveBeenCalledWith(expect.objectContaining({
        group_id: 3,
        model: 'claude-fable-5',
        start_date: '2026-07-01',
        end_date: '2026-07-08',
        sort_by: 'total_tokens',
        sort_order: 'desc',
        limit: 50,
      }))

      const rows = wrapper.findAll('tbody tr')
      expect(rows).toHaveLength(3)

      await rows[0].trigger('click')
      expect(wrapper.emitted('select-user')![0]).toEqual([1, 'u1@test.com'])
    } finally {
      wrapper.unmount()
    }
  })

  it('reloads when shared filters change', async () => {
    const wrapper = mountRanking()
    try {
      await flushPromises()
      expect(getUserBreakdown).toHaveBeenCalledTimes(1)

      await wrapper.setProps({ filters: { user_id: 9 } })
      await flushPromises()

      expect(getUserBreakdown).toHaveBeenCalledTimes(2)
      expect(getUserBreakdown).toHaveBeenLastCalledWith(expect.objectContaining({ user_id: 9 }))
    } finally {
      wrapper.unmount()
    }
  })

  it('renders average and weighted cache rate columns with independent tones and fallbacks', async () => {
    const wrapper = mountRanking()
    try {
      await flushPromises()

      const avgCells = wrapper.findAll('[data-testid="ranking-cache-rate-avg"]')
      const weightedCells = wrapper.findAll('[data-testid="ranking-cache-rate-weighted"]')
      expect(avgCells).toHaveLength(3)
      expect(weightedCells).toHaveLength(3)

      expect(avgCells[0].text()).toBe('42.5%')
      expect(avgCells[0].classes().join(' ')).toContain('red')
      expect(weightedCells[0].text()).toBe('84.6%')
      expect(weightedCells[0].classes().join(' ')).toContain('emerald')

      expect(avgCells[1].text()).toBe('admin.accounts.cacheRate.notCollected')
      expect(avgCells[1].classes().join(' ')).toContain('gray')
      expect(weightedCells[1].text()).toBe('admin.accounts.cacheRate.notCollected')

      expect(avgCells[2].text()).toBe('-')
      expect(weightedCells[2].text()).toBe('-')
    } finally {
      wrapper.unmount()
    }
  })

  it('supports bidirectional sorting across all columns including both cache rate columns', async () => {
    const wrapper = mountRanking()
    try {
      await flushPromises()

      const totalTokensHeader = wrapper.get('th[data-sort-key="total_tokens"]')
      expect(totalTokensHeader.attributes('aria-sort')).toBe('descending')
      expect(totalTokensHeader.text()).toContain('↓')

      await totalTokensHeader.trigger('click')
      await flushPromises()
      expect(getUserBreakdown).toHaveBeenLastCalledWith(expect.objectContaining({
        sort_by: 'total_tokens',
        sort_order: 'asc',
      }))
      expect(totalTokensHeader.attributes('aria-sort')).toBe('ascending')
      expect(totalTokensHeader.text()).toContain('↑')

      const avgHeader = wrapper.get('th[data-sort-key="cache_rate_avg"]')
      await avgHeader.trigger('click')
      await flushPromises()
      expect(getUserBreakdown).toHaveBeenLastCalledWith(expect.objectContaining({
        sort_by: 'cache_rate_avg',
        sort_order: 'desc',
      }))

      await avgHeader.trigger('click')
      await flushPromises()
      expect(getUserBreakdown).toHaveBeenLastCalledWith(expect.objectContaining({
        sort_by: 'cache_rate_avg',
        sort_order: 'asc',
      }))

      const weightedHeader = wrapper.get('th[data-sort-key="cache_rate_weighted"]')
      await weightedHeader.trigger('click')
      await flushPromises()
      expect(getUserBreakdown).toHaveBeenLastCalledWith(expect.objectContaining({
        sort_by: 'cache_rate_weighted',
        sort_order: 'desc',
      }))
    } finally {
      wrapper.unmount()
    }
  })

  it('shows dual-metric cache rate tooltip on hover/focus and cleans up listeners on Escape and unmount', async () => {
    const removeSpy = vi.spyOn(window, 'removeEventListener')
    const wrapper = mountRanking()
    try {
      await flushPromises()

      const trigger = wrapper.findAll('[data-testid="ranking-cache-rate-avg"]')[0]
      await trigger.trigger('mouseenter')
      await nextTick()

      const tip = tooltip()
      expect(tip).not.toBeNull()
      expect(tip!.textContent).toContain('42.5%')
      expect(tip!.textContent).toContain('84.6%')
      expect(tip!.textContent).toContain('12')
      expect(tip!.textContent).toContain('8,460 / 540 / 1,000')

      await trigger.trigger('keydown', { key: 'Escape' })
      expect(tooltip()).toBeNull()
      expect(removeSpy).toHaveBeenCalledWith('scroll', expect.any(Function), true)
      expect(removeSpy).toHaveBeenCalledWith('resize', expect.any(Function))

      const emptyTrigger = wrapper.findAll('[data-testid="ranking-cache-rate-avg"]')[1]
      await emptyTrigger.trigger('focus')
      await nextTick()
      expect(tooltip()?.textContent).toContain('admin.accounts.cacheRate.noSamples')

      await emptyTrigger.trigger('blur')
      expect(tooltip()).toBeNull()
    } finally {
      wrapper.unmount()
    }
  })
})
