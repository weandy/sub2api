import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { expect, it, vi } from 'vitest'
import opsDiagnostics from '@/i18n/locales/zh/opsDiagnostics'
import OpsRequestDiagnostics from '../OpsRequestDiagnostics.vue'

const fetchView = vi.hoisted(() => vi.fn())
vi.mock('@/api/admin/opsDiagnostics', () => ({ getDiagnostics: fetchView }))

it('shows coverage, fetches sensitive views on demand and clears a previous lookup', async () => {
  const large = { requests: 14, success: 12, matched: 12, timed: 12, ge_60s: 1, complete: 12 }
  fetchView.mockImplementation(async (view: string) => {
    const data = view === 'overview'
      ? { large, users: 3, slow_users: 1, user_matched: 12, unmatched_app: 2 }
      : view === 'users' ? { large, stages: {} } : {}
    return { since: 1, start: 1, end: 200, until: 200, partial: true, data }
  })
  const wrapper = mount(OpsRequestDiagnostics, {
    props: { refreshToken: 0, timeRange: '1h', start: null, end: null },
    global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { opsDiagnostics } } })] }
  })
  await flushPromises()
  expect(wrapper.text()).toContain('12 / 14')
  expect(wrapper.text()).toContain('仅部分覆盖')
  expect(fetchView.mock.calls.map(call => call[0])).toEqual(['overview', 'stages'])
  await wrapper.findAll('button').find(b => b.text() === '定向查询')!.trigger('click')
  await flushPromises()
  await wrapper.get('input').setValue('123')
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('users', { time_range: '1h', user_id: '123' }, expect.anything())
  expect(wrapper.text()).toContain('已匹配大请求 14 笔')
  await wrapper.get('form select').setValue('upstreams')
  expect(wrapper.text()).not.toContain('已匹配大请求')
  await wrapper.setProps({ timeRange: '30d' })
  expect(wrapper.get('[role="alert"]').text()).toContain('7 天')
  wrapper.unmount()
})

it('retries when the snapshot rotates between the overview and metrics', async () => {
  fetchView.mockReset()
  fetchView.mockResolvedValueOnce({ until: 1 }).mockResolvedValue({ until: 2 })
  const wrapper = mount(OpsRequestDiagnostics, {
    props: { refreshToken: 0, timeRange: '5m', start: null, end: null },
    global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { opsDiagnostics } } })] }
  })
  await flushPromises()
  expect(fetchView.mock.calls.map(call => call[0])).toEqual(['overview', 'stages', 'overview', 'stages'])
  wrapper.unmount()
})
