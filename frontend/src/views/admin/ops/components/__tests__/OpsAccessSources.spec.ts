import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { expect, it, vi } from 'vitest'
import opsDiagnostics from '@/i18n/locales/zh/opsDiagnostics'
import OpsAccessSources from '../OpsAccessSources.vue'

const fetchView = vi.hoisted(() => vi.fn())
vi.mock('@/api/admin/opsDiagnostics', () => ({ getDiagnostics: fetchView }))

it('isolates targeted queries and filters network groups without exposing raw IPs', async () => {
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
