import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import CandySimulation from '../CandySimulation.vue'

const api = vi.hoisted(() => ({
  view: vi.fn(), plan: vi.fn(), policy: vi.fn(), preview: vi.fn(), stop: vi.fn(),
  diagnose: vi.fn(), review: vi.fn()
}))
vi.mock('@/api/admin/candySimulation', () => ({ simulationAPI: api }))
vi.mock('vue-i18n', async original => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key, te: () => true })
}))
enableAutoUnmount(afterEach)

const defaults = {
  enabled: false, effort: 'high', interval_minutes: 60, first_seconds: 30,
  second_seconds: 60, window_minutes: 10, cooldown_minutes: 15, estimate_micros: 30000,
  fixture: 'api-a', group: 'main', model: 'astra', protocol: 'responses',
  scenario: 'pass', offset: 0, timeout: 90, output: 4096, limit: 50000
}
const plan = { id: 9, revision: 7, settings: defaults, evidence: 'local', state: { wrong: 0 } }
const view = {
  defaults, scenarios: ['pass','fail'], plans: [plan],
  policy: { revision: 2, epoch: 1, enabled: true, auto: false, manual: true,
    concurrency: 1, pending_hours: 24, daily_micros: 10000000, routine_micros: 7000000 },
  history: { items: [], events: [], total: 0 },
  ledger: { today: '2026-12-24', days: [], inflight: 0, held: 50000, pending: [], cancelled: 0 }
}
async function open() {
  const wrapper = mount(CandySimulation, {
    global: { stubs: { BaseDialog: { template: '<div><slot /></div>' }, TotpStepUpDialog: true } }
  })
  await flushPromises()
  const button = (name: string) => wrapper.findAll('button').find(b => b.text() === 'admin.candySim.' + name)!
  return { wrapper, button }
}

describe('candy local simulation', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    api.view.mockImplementation(async () => structuredClone(view))
    api.preview.mockResolvedValue({ evidence: 'local', reserve: 50000, blocked: '' })
    api.plan.mockResolvedValue(plan)
  })

  it('creates a disabled draft and sends only settings to preflight', async () => {
    const { wrapper } = await open()
    await wrapper.get('[name="scenario"]').setValue('fail')
    await wrapper.get('[name="offset"]').setValue('5')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    const expected = { ...defaults, scenario: 'fail', offset: 5 }
    expect(api.preview).toHaveBeenCalledWith(expected)
    expect(api.plan).toHaveBeenCalledWith(expected, undefined)
    expect(api.diagnose).not.toHaveBeenCalled()
  })

  it('rounds limits to micro-yuan and never writes server-owned fields', async () => {
    const { wrapper, button } = await open()
    await button('policy').trigger('click')
    await wrapper.get('input[step="0.000001"]').setValue('8.123456')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.policy).toHaveBeenCalledWith({ revision: 2, enabled: true, auto: false,
      manual: true, concurrency: 1, pending_hours: 24, daily_micros: 8123456, routine_micros: 7000000 })
    await button('stop').trigger('click')
    await flushPromises()
    expect(api.stop).toHaveBeenCalledWith(2)
    expect(api.view).toHaveBeenCalledTimes(3)
  })

  it('sends a diagnostic key and blocks dirty drafts', async () => {
    const { wrapper, button } = await open()
    await wrapper.get('select').setValue('9')
    api.diagnose.mockResolvedValue({ id: 6 })
    await button('diagnostic').trigger('click')
    await flushPromises()
    expect(api.diagnose).toHaveBeenCalledWith(plan, expect.any(String))
    await wrapper.get('[name="effort"]').setValue('low')
    expect(button('diagnostic').attributes('disabled')).toBeDefined()
  })

  it('surfaces version conflicts and filters by plan revision', async () => {
    const { wrapper } = await open()
    await wrapper.get('select').setValue('9')
    api.plan.mockRejectedValue({ status: 409 })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('conflictSim')
    await wrapper.findAll('button').filter(b => b.text().endsWith('.records')).at(-1)!.trigger('click')
    await flushPromises()
    expect(api.view).toHaveBeenLastCalledWith(expect.objectContaining({ plan: 9, revision: 7 }))
  })
})
