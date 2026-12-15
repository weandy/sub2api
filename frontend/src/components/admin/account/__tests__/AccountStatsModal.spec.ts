import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AccountStatsModal from '../AccountStatsModal.vue'
import type { Account, AccountUsageStatsResponse } from '@/types'

const { getStats } = vi.hoisted(() => ({
  getStats: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      getStats
    }
  }
}))

vi.mock('vue-chartjs', () => ({
  Line: {
    props: ['data', 'options'],
    template: '<div class="chart-data">{{ JSON.stringify(data) }}</div>'
  }
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, args?: Record<string, string>) => args?.rate ?? args?.count ?? key
    })
  }
})

function makeStats(withUpstreamErrors: boolean): AccountUsageStatsResponse {
  const errors = (value: number) => (withUpstreamErrors ? { upstream_errors: value } : {})
  const sample = { n: 28, avg_pct: 41.5, weighted_pct: 1, cache_read_tokens: 1, cache_creation_tokens: 0, input_tokens: 99 }
  return {
    history: [
      { date: '2026-11-10', label: '11/10', requests: 5, tokens: 100, cost: 1, actual_cost: 1, user_cost: 1, ...errors(0) },
      { date: '2026-11-11', label: '11/11', requests: 0, tokens: 0, cost: 0, actual_cost: 0, user_cost: 0, ...errors(4) },
      { date: '2026-11-12', label: '11/12', requests: 3, tokens: 50, cost: 1, actual_cost: 1, user_cost: 1, ...errors(2) }
    ],
    summary: {
      cache_rate: {
        last_60m: sample,
        today: { ...sample, n: 0, avg_pct: null, weighted_pct: null },
        period: { ...sample, avg_pct: 82.4, weighted_pct: 91.1, cache_read_tokens: 1500 }
      },
      days: 30,
      actual_days_used: 2,
      total_cost: 2,
      total_user_cost: 2,
      total_standard_cost: 2,
      total_requests: 8,
      total_tokens: 150,
      avg_daily_cost: 1,
      avg_daily_user_cost: 1,
      avg_daily_requests: 4,
      avg_daily_tokens: 75,
      avg_duration_ms: 100,
      ...(withUpstreamErrors ? { total_upstream_errors: 6, today_upstream_errors: 2 } : {}),
      today: { date: '2026-11-12', cost: 1, user_cost: 1, requests: 3, tokens: 50 },
      highest_cost_day: null,
      highest_request_day: null
    },
    models: [],
    endpoints: [],
    upstream_endpoints: []
  } as AccountUsageStatsResponse
}

const mountModal = async () => {
  const wrapper = mount(AccountStatsModal, {
    props: { show: false, account: { id: 1, name: 'acc', status: 'active' } as Account },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        ModelDistributionChart: true,
        EndpointDistributionChart: true,
        LoadingSpinner: true,
        Icon: true
      }
    }
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

describe('AccountStatsModal upstream errors', () => {
  beforeEach(() => {
    getStats.mockReset()
  })

  it.each([true, false])('CacheRate augments three cards independently of upstream errors: %s', async enabled => {
    const stats = makeStats(enabled)
    stats.summary.today = null
    getStats.mockResolvedValue(stats)
    const wrapper = await mountModal()
    try {
      expect(getStats).toHaveBeenCalledTimes(1)
      expect(getStats).toHaveBeenCalledWith(1, 30)
      for (const title of ['totalCost', 'totalRequests', 'avgDailyCost', 'avgDailyRequests', 'todayOverview',
        'highestCostDay', 'highestRequestDay', 'accumulatedTokens', 'performance', 'recentActivity',
        'last60mAvgCache', 'todayAvgCache', 'periodCacheRead', 'periodAvgCache']) {
        expect(wrapper.text()).toContain(`admin.accounts.stats.${title}`)
      }
      const overview = wrapper.get('[data-testid="account-cache-rate-overview"]')
      expect(overview.text()).toContain('41.5%')
      expect(overview.text()).toContain('n=28')
      expect(overview.text()).not.toContain('n=0')
      expect(overview.text()).toContain('admin.accounts.cacheRate.notCollected')
      expect(wrapper.text()).toContain('1.50K')
      const period = wrapper.get('[data-testid="account-cache-rate-period"]')
      expect(period.text()).toContain('82.4%')
      expect(period.text()).toContain('91.1%')
      await period.trigger('focus')
      const tip = document.body.querySelector('[role="tooltip"]')!
      expect(tip.textContent).toContain('28')
      expect(tip.textContent).toContain('1,500 / 0 / 99')
    } finally {
      wrapper.unmount()
    }
  })

  it('CacheRate ignores a late account response, handles zero and legacy reports, and invalidates on close', async () => {
    let resolveOld!: (data: AccountUsageStatsResponse) => void
    const pending = () => new Promise<AccountUsageStatsResponse>(resolve => { resolveOld = resolve })
    const current = makeStats(false)
    Object.assign(current.summary.cache_rate!.period!, { avg_pct: 0, weighted_pct: 0, cache_read_tokens: 0 })
    const legacy = makeStats(false)
    delete legacy.summary.cache_rate
    getStats.mockReturnValueOnce(pending()).mockResolvedValueOnce(current).mockResolvedValueOnce(legacy)
    const wrapper = await mountModal()
    await wrapper.setProps({ account: { id: 2 } as Account })
    await flushPromises()
    resolveOld(makeStats(true))
    await flushPromises()
    expect(wrapper.get('[data-testid="account-cache-rate-period"]').text()).toContain('0.0%')
    expect(wrapper.get('[data-testid="period-cache-read"]').text()).toContain('0')
    expect(wrapper.text()).not.toContain('82.4%')
    await wrapper.setProps({ account: { id: 3 } as Account })
    await flushPromises()
    expect(wrapper.text()).not.toContain('periodCacheRead')
    expect(wrapper.text()).not.toContain('last60mAvgCache')
    getStats.mockReturnValueOnce(pending())
    await wrapper.setProps({ account: { id: 4 } as Account })
    await wrapper.setProps({ show: false })
    resolveOld(makeStats(true))
    await flushPromises()
    expect(wrapper.text()).not.toContain('82.4%')
    expect(getStats).toHaveBeenCalledTimes(4)
    wrapper.unmount()
  })

  it('adds an upstream error trend line and summary rows when reported', async () => {
    getStats.mockResolvedValue(makeStats(true))
    const wrapper = await mountModal()

    const chartData = JSON.parse(wrapper.get('.chart-data').text()) as {
      datasets: Array<{ label: string; data: number[]; yAxisID: string }>
    }
    const errorDataset = chartData.datasets.find((d) => d.label === 'admin.accounts.stats.upstreamErrors')
    expect(errorDataset).toBeDefined()
    expect(errorDataset!.data).toEqual([0, 4, 2])
    expect(errorDataset!.yAxisID).toBe('y1')

    expect(wrapper.get('[data-testid="today-upstream-errors"]').text()).toContain('2')
    expect(wrapper.get('[data-testid="total-upstream-errors"]').text()).toContain('6')
  })

  it('hides upstream errors when the backend omits them', async () => {
    getStats.mockResolvedValue(makeStats(false))
    const wrapper = await mountModal()

    const chartData = JSON.parse(wrapper.get('.chart-data').text()) as {
      datasets: Array<{ label: string }>
    }
    expect(chartData.datasets.map((d) => d.label)).not.toContain('admin.accounts.stats.upstreamErrors')
    expect(wrapper.find('[data-testid="today-upstream-errors"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="total-upstream-errors"]').exists()).toBe(false)
  })
})
