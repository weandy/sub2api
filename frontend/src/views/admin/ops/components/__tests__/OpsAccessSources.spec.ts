import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { expect, it, vi } from 'vitest'
import opsDiagnostics from '@/i18n/locales/zh/opsDiagnostics'
import OpsAccessSources from '../OpsAccessSources.vue'

const fetchView = vi.hoisted(() => vi.fn())
vi.mock('@/api/admin/opsDiagnostics', () => ({ getDiagnostics: fetchView }))

it('isolates targeted queries and filters network groups without exposing raw IPs', async () => {
  fetchView.mockClear()
  const group = {
    first: 10, last: 100, source: 'verified', country: 'CN', province: '浙江',
    host: 'ai.example', cdn: 'dooki', peer_country: 'JP', exit: 'abc123', kind: 'education',
    isp: 'CERNET', version: 4, automation: false, requests: 2, non_200: 0, slow: 1, metrics: {}, size: '>10MB'
  }
  fetchView.mockResolvedValue({ start: 10, end: 100, data: { switches: 0, groups: [
    group, { ...group, isp: 'ProbeNetwork', automation: true }
  ] } })
  const wrapper = mount(OpsAccessSources, {
    props: { initialUser: '28' },
    global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { opsDiagnostics } } })] }
  })
  await flushPromises()
  expect(fetchView).toHaveBeenCalledWith('user-sources', { user_id: '28', time_range: '24h' }, expect.anything())
  expect(wrapper.text()).toContain('CERNET')
  expect(wrapper.text()).not.toContain('ProbeNetwork')
  await wrapper.get('input[type=search]').setValue('London')
  expect(wrapper.text()).toContain(opsDiagnostics.empty)
  await wrapper.get('input[inputmode=numeric]').setValue('-1')
  await wrapper.get('form').trigger('submit')
  expect(fetchView).toHaveBeenCalledTimes(1)
  expect(wrapper.text()).toContain(opsDiagnostics.invalidLink)
  wrapper.unmount()
})

it('keeps totals, charts and details aligned with the large and verified filters', async () => {
  const group = {
    first: 10, last: 100, country: 'CN', province: '浙江', city: '杭州', isp: 'CERNET',
    host: 'ai.example', cdn: 'dooki', source: 'verified', peer_country: 'JP', kind: 'education',
    automation: false, requests: 9, non_200: 1, slow: 2, metrics: { read: { n: 8, p50: 2500, p95: 33000 } },
    size: '>10MB'
  }
  fetchView.mockResolvedValue({ start: 10, end: 100, until: 100, data: { groups: [
    group, { ...group, cdn: 'cloudflare', source: 'unknown', size: '1-5MB', requests: 12 }
  ] } })
  const wrapper = mount(OpsAccessSources, {
    global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { opsDiagnostics } } })] }
  })
  await flushPromises()
  expect(wrapper.get('dl').text()).toContain('21')
  await wrapper.get('button.filter-chip').trigger('click')
  expect(wrapper.get('dl').text()).toContain('25%')
  expect(wrapper.get('.distribution').text()).not.toContain('Cloudflare')
  expect(wrapper.findAll('tbody')).toHaveLength(1)
  await wrapper.get('button.expand').trigger('click')
  expect(wrapper.get('.detail').text()).toContain('JP')
  await wrapper.get('.filters .action').trigger('click')
  expect(wrapper.find('.detail').exists()).toBe(false)
  expect(wrapper.findAll('tbody')).toHaveLength(2)
  expect(wrapper.findAll('.source')).toHaveLength(1)
  expect(wrapper.get('.source').text()).toBe('无法确认')
  await wrapper.get('select[aria-label="IP 来源"]').setValue('verified')
  expect(wrapper.get('.distribution').text()).not.toContain('Cloudflare')
  expect(wrapper.findAll('tbody')).toHaveLength(1)
  wrapper.unmount()
})

it('keeps the selected endpoint when opening raw logs and resets pagination on filter change', async () => {
  fetchView.mockReset()
  const hosts = ['ai.example', 'api.example']
  const sample = { id: 2, at: 100, host: 'ai.example', cdn: 'dooki', client_ip: '192.0.2.2', status: 200 }
  fetchView.mockImplementation(async (view, params) => {
    if (view === 'sources') return { hosts, until: 120, data: { groups: [] } }
    const entries = params.host === 'ai.example'
      ? [params.before ? { ...sample, id: 1, client_ip: '192.0.2.1' } : sample]
      : []
    return { hosts, start: 20, end: 120, until: params.before ? 420 : 120, partial: true, data: { entries, next: params.before ? undefined : '0123456789abcdef0123456789abcdef.2' } }
  })
  const wrapper = mount(OpsAccessSources, {
    global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { opsDiagnostics } } })] }
  })
  await flushPromises()
  const host = wrapper.get('select[aria-label="API 端点"]')
  await host.setValue('ai.example')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('sources', { time_range: '24h', host: 'ai.example' }, expect.anything())
  await wrapper.findAll('button').find(b => b.text() === '60d')!.trigger('click')
  await flushPromises()
  await wrapper.findAll('.view-tab')[1].trigger('click')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('access-log', {
    host: 'ai.example', time_range: '24h', traffic: 'business'
  }, expect.anything())
  expect(wrapper.text()).toContain('192.0.2.2')
  await wrapper.findAll('button').find(b => b.text() === '加载更多')!.trigger('click')
  await flushPromises()
  expect(wrapper.text()).toContain('192.0.2.1')
  expect(wrapper.text()).toContain('仅部分覆盖')
  expect(fetchView).toHaveBeenLastCalledWith('access-log', {
    host: 'ai.example', traffic: 'business', before: '0123456789abcdef0123456789abcdef.2',
    start_time: '1970-01-01T00:00:20.000Z', end_time: '1970-01-01T00:02:00.000Z'
  }, expect.anything())
  await host.setValue('api.example')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('access-log', {
    host: 'api.example', time_range: '24h', traffic: 'business'
  }, expect.anything())
  expect(wrapper.text()).not.toContain('192.0.2.')
  fetchView.mockRejectedValueOnce({ status: 409 })
  await wrapper.findAll('button').find(b => b.text() === '加载更多')!.trigger('click')
  await flushPromises()
  expect(wrapper.text()).toContain(opsDiagnostics.sources.cursorExpired)
  expect(wrapper.text()).not.toContain('加载更多')
  await wrapper.findAll('.view-tab')[0].trigger('click')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('sources', { host: 'api.example', time_range: '60d' }, expect.anything())
  wrapper.unmount()
})
