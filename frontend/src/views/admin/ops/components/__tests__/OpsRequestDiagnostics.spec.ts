import { enableAutoUnmount, flushPromises, mount, RouterLinkStub } from '@vue/test-utils'
import { reactive } from 'vue'
import { createI18n } from 'vue-i18n'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import admin from '@/i18n/locales/zh/admin/ops'
import opsDiagnostics from '@/i18n/locales/zh/opsDiagnostics'
import OpsDiagnosticsView from '../../OpsDiagnosticsView.vue'

const fetchView = vi.hoisted(() => vi.fn())
const settings = reactive({ loading: false, opsMonitoringEnabled: true, fetch: vi.fn() })
const replace = vi.fn()
const route = reactive({ query: {} as Record<string, string | string[]> })
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('@/stores', () => ({ useAdminSettingsStore: () => settings }))
vi.mock('vue-router', () => ({ useRoute: () => route, useRouter: () => ({ replace }) }))
vi.mock('@/api/admin/opsDiagnostics', () => ({ getDiagnostics: fetchView }))

enableAutoUnmount(afterEach)
afterEach(() => { vi.useRealTimers() })

function render() {
  return mount(OpsDiagnosticsView, {
    global: {
      stubs: { RouterLink: RouterLinkStub },
      plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { opsDiagnostics, admin } } })]
    }
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  route.query = {}
  settings.opsMonitoringEnabled = true
  settings.loading = false
  const large = { requests: 14, success: 12, matched: 12, timed: 12, ge_60s: 1, complete: 12 }
  fetchView.mockImplementation(async (view: string) => {
    const data = view === 'overview'
      ? { large, sizes: { '0-1MB': 86, '>20MB': 14 }, users: 3, slow_users: 1, user_matched: 12, unmatched_app: 2 }
      : view === 'users' ? { large, stages: {} } : view === 'upstreams' ? { requests: 6, stages: {} } : {}
    return { since: 1, start: 1, end: 200, until: 200, partial: true, data }
  })
})

it('shows measured zero, missing data and paired wait changes independently', async () => {
  const snapshot = { since: 1, start: 1, end: 200, until: 200 }
  const metric = { n: 1, p50: 0, p95: 0, max: 0 }
  const groups = {
    uncached: [{ from: 0, metrics: { wait_ms: metric, value: metric } }, { from: 1, metrics: {} }],
    repeat: [{ from: 9000, metrics: { wait_ms: metric, value: { ...metric, p50: 9750 }, change_ms: { ...metric, p50: -352 } } }]
  }
  const startup = { samples: 2, with_heartbeat: 1, long_gaps_after: { progress: 1 }, metrics: { progress: metric, max_gap_ms: { ...metric, max: 58164 } } }
  const size_pairs = { pairs: 1, small: 1, large: 2, users: 1, slower: 0, evicted: 0, metrics: { small_ms: metric, large_ms: metric, change_ms: { ...metric, p50: -451 } } }
  const data = { large: { requests: 3 }, sizes: {}, wait_factors: { large: { samples: 2, groups, startup, size_pairs }, all: { samples: 5, groups } } }
  const wrapper = render()
  await flushPromises()
  fetchView.mockResolvedValueOnce({ ...snapshot, data })
  const click = async (name: string) => {
    await wrapper.findAll('button').find(b => b.text() === name)!.trigger('click')
    await flushPromises()
  }
  await click(opsDiagnostics.firstByte)
  expect(wrapper.text()).toContain('可用 1 笔 / 有首字节计时 2 笔')
  expect(wrapper.text()).toContain('58164')
  expect(wrapper.text()).toContain('配成 1 对')
  expect(wrapper.text()).toContain('-451 / 0 ms')
  expect(wrapper.get('tbody tr').findAll('td')[4].text()).toBe('0')
  expect(wrapper.text()).toContain('—')
  await click(opsDiagnostics.factors.repeat)
  expect(wrapper.text()).toContain('97.5%')
  expect(wrapper.text()).toContain('-352 (1)')
  await click(opsDiagnostics.factors.all)
  expect(wrapper.text()).toContain('有首字节计时 5 笔')
})

it('shows probe counts, paired changes and missing pairs separately', async () => {
  const snapshot = { since: 1, start: 1, end: 200, until: 200 }
  const data = { large: { requests: 1 }, sizes: {}, excluded_probes: { all: 86, large: 85 } }
  fetchView.mockResolvedValueOnce({ ...snapshot, data }).mockResolvedValueOnce({ ...snapshot, data: {
    wait_byte: { n: 1, p50: 123, p95: 123, max: 123 }
  } })
  const wrapper = render()
  await flushPromises()
  expect(wrapper.text()).toContain('自动化请求 86 笔')
  expect(wrapper.text()).toContain('首个响应字节')
  fetchView.mockResolvedValueOnce({ ...snapshot, data }).mockResolvedValueOnce({ ...snapshot, data: {}, cdn_pairs: [
    { large: true, pairs: 0, users: 0, delta_pct: null },
    { large: false, pairs: 2, users: 1, delta_pct: -25 }
  ] })
  await wrapper.findAll('button').find(b => b.text() === '回源节点')!.trigger('click')
  await flushPromises()
  expect(wrapper.text()).toContain(opsDiagnostics.pairEmpty)
  expect(wrapper.text()).toContain('-25.0%')
  expect(wrapper.text()).toContain(opsDiagnostics.pairSmall)
})

it('shows coverage, fetches sensitive views on demand and clears a previous lookup', async () => {
  const wrapper = render()
  await flushPromises()
  expect(wrapper.text()).toContain('14.0%')
  expect(wrapper.text()).toContain('8.3%')
  expect(wrapper.text()).toContain('12 / 14')
  expect(wrapper.text()).toContain('仅部分覆盖')
  expect(fetchView.mock.calls.map(call => call[0])).toEqual(['overview', 'stages'])
  await wrapper.findAll('button').find(b => b.text() === '定向查询')!.trigger('click')
  await flushPromises()
  await wrapper.get('input').setValue('123')
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('users', { time_range: '24h', user_id: '123' }, expect.anything())
  expect(wrapper.text()).toContain('已匹配大请求 14 笔')
  await wrapper.get('form select').setValue('upstreams')
  expect(wrapper.text()).not.toContain('已匹配大请求')
})

it('hides the old totals while the next time range is pending', async () => {
  const wrapper = render()
  await flushPromises()
  expect(wrapper.text()).toContain('12 / 14')
  let finish!: () => void
  fetchView.mockReturnValueOnce(new Promise(resolve => {
    finish = () => resolve({ outside: true, until: 200 })
  }))
  await wrapper.get('select[aria-label="统计区间"]').setValue('5m')
  expect(fetchView).toHaveBeenLastCalledWith('overview', { time_range: '5m' }, expect.anything())
  expect(wrapper.text()).not.toContain('12 / 14')
  expect(wrapper.text()).toContain(opsDiagnostics.loading)
  finish()
  await flushPromises()
  expect(wrapper.text()).toContain(opsDiagnostics.emptyScope)
})

it('shows speed bands, concentration among identified requests and distinct users per edge', async () => {
  const upload = {
    samples: 10, bands: [3, 4, 1, 1, 1], speed_users: 5, matched_users: 6,
    below_1: { requests: 7, tagged: 6, users: 4, top1: 3, top3: 5 },
    below_0_5: { requests: 3, tagged: 3, users: 1, top1: 3, top3: 3 },
    ge_60s: { requests: 1, tagged: 0, users: 0, top1: 0, top3: 0 }
  }
  const large = { requests: 14, success: 12, matched: 12, timed: 12, ge_60s: 1, complete: 12, upload }
  const wrapper = render()
  await flushPromises()
  const snapshot = { since: 1, start: 1, end: 200, until: 200 }
  const http11_stalls = { requests: 5, both: 2, periodic: 0, repeated: 3, none: 0, missing: 0, truncated: 0, insufficient: 0, irregular: 0 }
  const overview = { ...snapshot, data: { large, users: 6, slow_users: 0, sizes: { '>20MB': 14 }, http11_stalls } }
  fetchView.mockResolvedValueOnce(overview)
  await wrapper.findAll('button').find(button => button.text() === '收包速度')!.trigger('click')
  await flushPromises()
  expect(wrapper.text()).toContain('可测速请求 10 / 入口成功大请求 12')
  expect(wrapper.text()).toContain('HTTP/1.1 回源 · 大请求停顿（5 笔）')
  expect(wrapper.text()).toContain('仅时长集中')
  expect(wrapper.text()).toContain('40.0%')
  const rows = wrapper.findAll('tbody tr')
  expect(rows[0].findAll('td').map(cell => cell.text())).toEqual(
    ['< 1 MB/s', '7 / 10 · 70.0%', '6 / 7', '4', '50.0%', '83.3%']
  )
  expect(rows[2].findAll('td').slice(-2).map(cell => cell.text())).toEqual(['—', '—'])
  fetchView.mockResolvedValueOnce(overview).mockResolvedValueOnce({ ...snapshot, data: { HKG: large } })
  await wrapper.findAll('button').find(button => button.text().includes('按回源节点查看'))!.trigger('click')
  await flushPromises()
  expect(wrapper.get('tbody tr').findAll('td').map(cell => cell.text())).toEqual(
    ['HKG', '6', '10 / 12', '7 · 70.0%', '4 / 5', '1 / 5', '0']
  )
})

it('shows all sizes even without large requests and clears peer data on a lookup change', async () => {
  route.query = { user_id: '123' }
  const profile = { size: '1-5MB', edge: 'HKG', success: 8, samples: 6, zero_ms: 1, p50_mbps: 0.412,
    p50_read_ms: 6400, compared_users: 3, user_median_mbps: 1.84, users_below_1: 1 }
  const snapshot = { since: 1, start: 1, end: 200, until: 200 }
  const large = { requests: 0, success: 0, timed: 0, ge_60s: 0, matched: 0, complete: 0 }
  const overview = { ...snapshot, data: { large, sizes: { '1-5MB': 8 }, users: 0, slow_users: 0,
    upload_coverage: { measured: 6, linked: 8, users: 4, measured_users: 4 } } }
  fetchView.mockResolvedValueOnce(overview).mockResolvedValueOnce({ ...snapshot, data: { large, stages: {}, profiles: [profile] } })
  const wrapper = render()
  await flushPromises()
  expect(wrapper.text()).toContain('4 位用户中 4 位有测速数据')
  expect(wrapper.get('tbody tr').findAll('td').map(cell => cell.text())).toEqual(
    ['1-5MB', 'HKG', '6 / 8', '1', '6.40 s', '0.412', '3', '1.840']
  )
  await wrapper.get('input').setValue('456')
  expect(wrapper.text()).not.toContain('1.840')
  fetchView.mockResolvedValueOnce(overview).mockResolvedValueOnce({ ...snapshot, data: { HKG: { ...large, profiles: [profile] } } })
  await wrapper.findAll('button').find(button => button.text() === '回源节点')!.trigger('click')
  await flushPromises()
  expect(wrapper.text()).toContain('1 / 3')
  expect(wrapper.text()).not.toContain(opsDiagnostics.empty)
})

it('handles snapshots without speed measurements', async () => {
  const wrapper = render()
  await flushPromises()
  await wrapper.findAll('button').find(button => button.text() === '收包速度')!.trigger('click')
  await flushPromises()
  expect(wrapper.text()).toContain(opsDiagnostics.noSpeed)
  expect(wrapper.text()).not.toContain('NaN')
})

it('only applies valid custom ranges, including exactly seven days', async () => {
  const wrapper = render()
  await flushPromises()
  await wrapper.get('select[aria-label="统计区间"]').setValue('custom')
  const [start, end] = wrapper.findAll('input[type="datetime-local"]')
  await start.setValue('2026-12-01T10:00')
  await end.setValue('2026-12-08T10:01')
  await wrapper.get('form').trigger('submit')
  expect(wrapper.get('[role="alert"]').text()).toContain('7 天')
  expect(fetchView).toHaveBeenCalledTimes(2)
  await end.setValue('2026-12-08T10:00')
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('stages', {
    start_time: new Date('2026-12-01T10:00').toISOString(),
    end_time: new Date('2026-12-08T10:00').toISOString()
  }, expect.anything())
})

it('retries when the snapshot rotates between the overview and metrics', async () => {
  fetchView.mockResolvedValueOnce({ until: 1 })
  render()
  await flushPromises()
  expect(fetchView.mock.calls.map(call => call[0])).toEqual(['overview', 'stages', 'overview', 'stages'])
})

it.each([
  ['account_id', 'upstreams', 6],
  ['user_id', 'users', 14]
] as const)('refreshes a %s deep link every five minutes until unmount', async (param, view, count) => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
  route.query = { [param]: '123' }
  const wrapper = render()
  await flushPromises()
  expect(wrapper.text()).toContain(`已匹配大请求 ${count} 笔`)
  await vi.advanceTimersByTimeAsync(300000)
  expect(fetchView.mock.calls.map(call => call[0])).toEqual(['overview', view, 'overview', view])
  expect(fetchView).toHaveBeenLastCalledWith(view, { time_range: '24h', [param]: '123' }, expect.anything())
  wrapper.unmount()
  await vi.advanceTimersByTimeAsync(300000)
  expect(fetchView).toHaveBeenCalledTimes(4)
})

it.each([{ user_id: '0' }, { user_id: '9223372036854775808' }, { user_id: '1', account_id: '2' }, { account_id: ['2', '3'] }])(
  'rejects invalid or ambiguous filters %o', async query => {
    route.query = query
    const wrapper = render()
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('有效')
    expect(fetchView).not.toHaveBeenCalled()
  }
)

it('waits for an in-flight settings request before redirecting when monitoring is disabled', async () => {
  settings.loading = true
  render()
  await flushPromises()
  expect(fetchView).not.toHaveBeenCalled()
  settings.opsMonitoringEnabled = false
  settings.loading = false
  await flushPromises()
  expect(replace).toHaveBeenCalledWith('/admin/settings')
  expect(fetchView).not.toHaveBeenCalled()
})
