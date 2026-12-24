import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import type { Account } from '@/types'
import CandyProbe from '../CandyProbe.vue'

const api = vi.hoisted(() => ({
  view: vi.fn(), plan: vi.fn(), policy: vi.fn(), preview: vi.fn(), stop: vi.fn(),
  diagnose: vi.fn(), review: vi.fn(), unfreeze: vi.fn()
}))
vi.mock('@/api/admin/candyProbe', () => ({ probeAPI: () => api }))
vi.mock('vue-i18n', async original => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key, te: () => true })
}))
enableAutoUnmount(afterEach)

const defaults = {
  enabled: false, effort: 'high', interval_minutes: 60, first_seconds: 30,
  second_seconds: 60, window_minutes: 10, cooldown_minutes: 15, estimate_micros: 30000,
  group: 2, model: 'public', protocol: 'responses', binding: '',
  offset: 0, jitter_percent: 15, timeout: 90, output: 4096, limit: 50000
}
const plan = { id: 9, revision: 7, settings: { ...defaults, binding: 'primary' },
  calibrated: false, evidence: 'proof', state: { wrong: 0 } }
const view = {
  defaults, bindings: { primary: 'v1' }, plans: [plan],
  policy: { revision: 2, epoch: 1, enabled: true, auto: true, manual: true,
    concurrency: 1, pending_hours: 24, daily_micros: 10000000, routine_micros: 7000000 },
  history: { items: [], events: [], total: 0 },
  ledger: { today: '2026-12-24', days: [], inflight: 0, held: 50000, pending: [], cancelled: 0 }
}
async function open() {
  const wrapper = mount(CandyProbe, {
    props: { account: { id: 1, type: 'oauth', group_ids: [2, 3] } as Account },
    global: { stubs: { BaseDialog: { template: '<div><slot /></div>' }, TotpStepUpDialog: true } }
  })
  await flushPromises()
  const button = (name: string) => wrapper.findAll('button').find(b => b.text() === 'admin.candyProbe.' + name)!
  return { wrapper, button }
}

describe('controlled candy probes', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    api.view.mockImplementation(async () => structuredClone(view))
    api.preview.mockResolvedValue({ evidence: 'proof', reserve: 50000, blocked: '' })
    api.plan.mockResolvedValue(plan)
  })
  afterEach(() => vi.restoreAllMocks())

  it('requires settlement and explicit review before lifting a billing freeze', async () => {
    const frozen = { ...view, policy: { ...view.policy, enabled: false, auto: false, manual: false, frozen: 'overrun' },
      ledger: { ...view.ledger, incidents: [{ id: 31, disposition: 'overrun', micros: 55000, reserved: 50000 }] } }
    api.view.mockResolvedValueOnce({ ...frozen, can_unfreeze: false })
      .mockResolvedValueOnce({ ...frozen, can_unfreeze: true })
    const { wrapper, button } = await open()
    await button('policy').trigger('click')
    expect(wrapper.text()).toContain('0.055')
    expect(button('unfreeze').attributes('disabled')).toBeDefined()
    await button('refresh').trigger('click')
    await flushPromises()
    vi.spyOn(window, 'confirm').mockReturnValueOnce(false).mockReturnValueOnce(true)
    await button('unfreeze').trigger('click')
    expect(api.unfreeze).not.toHaveBeenCalled()
    await button('unfreeze').trigger('click')
    await flushPromises()
    expect(api.unfreeze).toHaveBeenCalledWith(2)
    expect(api.policy).not.toHaveBeenCalled()
  })

  it('previews the jitter range and persists the selected percentage', async () => {
    const { wrapper } = await open()
    const input = wrapper.get('[name="jitter_percent"]')
    expect(wrapper.text()).toContain('51–69')
    await input.setValue(20)
    expect(wrapper.text()).toContain('48–72')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.plan).toHaveBeenCalledWith({ ...defaults, jitter_percent: 20 }, 'proof', undefined)
    await wrapper.get('[name="jitter_percent"]').setValue(0)
    expect(wrapper.text()).not.toContain('jitterRange')
  })

  it('saves a disabled draft with the group and no paid consent', async () => {
    api.preview.mockResolvedValue({ evidence: '', blocked: 'grant_missing' })
    const { wrapper } = await open()
    await wrapper.get('[name="group"]').setValue('3')
    expect(wrapper.findAll('[name="protocol"] option')).toHaveLength(1)
    expect(wrapper.find('[name="scenario"]').exists()).toBe(false)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.plan).toHaveBeenCalledWith({ ...defaults, group: 3 }, '', undefined)
    expect(api.diagnose).not.toHaveBeenCalled()
  })

  it('requires preflight and explicit consent and gates scheduling on a settled diagnostic', async () => {
    const { wrapper, button } = await open()
    await wrapper.get('select').setValue('9')
    expect(wrapper.get('input[type="checkbox"]').attributes('disabled')).toBeDefined()
    expect(button('diagnostic').attributes('disabled')).toBeDefined()
    await button('preview').trigger('click')
    await flushPromises()
    const confirm = vi.spyOn(window, 'confirm').mockReturnValueOnce(false).mockReturnValue(true)
    await button('diagnostic').trigger('click')
    expect(api.diagnose).not.toHaveBeenCalled()
    api.diagnose.mockResolvedValue({ id: 4 })
    await button('diagnostic').trigger('click')
    await flushPromises()
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining('0.05'))
    expect(api.diagnose).toHaveBeenCalledWith(plan, expect.any(String))
    expect(button('diagnostic').attributes('disabled')).toBeDefined()
  })

  it('blocks changed evidence and retains stop and pause controls', async () => {
    const { wrapper, button } = await open()
    await wrapper.get('select').setValue('9')
    api.preview.mockResolvedValue({ evidence: 'changed', reserve: 50000 })
    await button('preview').trigger('click')
    await flushPromises()
    expect(button('diagnostic').attributes('disabled')).toBeDefined()
    await button('pause').trigger('click')
    await flushPromises()
    expect(api.plan).toHaveBeenCalledWith(plan.settings, '', plan, 'pause')
    await button('stop').trigger('click')
    await flushPromises()
    expect(api.stop).toHaveBeenCalledWith(2)
    expect(api.view).toHaveBeenCalledTimes(3)
  })
})
