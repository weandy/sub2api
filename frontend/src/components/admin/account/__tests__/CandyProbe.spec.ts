import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import type { Account } from '@/types'
import CandyProbe from '../CandyProbe.vue'

const api = vi.hoisted(() => ({
  view: vi.fn(), plan: vi.fn(), policy: vi.fn(), preview: vi.fn(), stop: vi.fn(),
  diagnose: vi.fn(), review: vi.fn(), unfreeze: vi.fn(), shadow: vi.fn(), saveShadow: vi.fn()
}))
vi.mock('@/api/admin/candyProbe', () => ({ probeAPI: () => api }))
vi.mock('vue-i18n', async original => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key, te: () => true })
}))
enableAutoUnmount(afterEach)

const defaults = {
  question_version: 'candy-v2', missing_limit: 3,
  enabled: false, effort: 'high', interval_minutes: 60, first_seconds: 30,
  second_seconds: 60, window_minutes: 10, cooldown_minutes: 15, estimate_micros: 30000,
  group: 2, model: 'public', protocol: 'responses', identity: 'account', binding: '',
  offset: 0, jitter_percent: 15, timeout: 90, output: 4096, limit: 500000
}
const plan = { id: 9, revision: 7, settings: { ...defaults },
  calibrated: false, evidence: 'proof', state: { wrong: 0 } }
const view = {
  defaults, bindings: { primary: 'v1' }, plans: [plan],
  policy: { currency: 'USD', revision: 2, epoch: 1, enabled: true, auto: true, manual: true,
    concurrency: 1, pending_hours: 24, daily_micros: 10000000, routine_micros: 7000000 },
  history: { items: [], events: [], costs: [], total: 0 },
  ledger: { today: '2026-12-24', days: [], inflight: 0, held: 50000, pending: [], cancelled: 0,
    summary: { count: 0, charged: 0, estimated: 0, estimated_count: 0, missing: 0 } }
}
async function open(type: 'oauth' | 'apikey' = 'oauth') {
  const wrapper = mount(CandyProbe, {
    props: { account: { id: 1, type, group_ids: [2, 3] } as Account },
    global: { stubs: { BaseDialog: { template: '<div><slot /></div>' } } }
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

  it('uses account credentials by default and clears a dedicated binding when switching back', async () => {
    const { wrapper, button } = await open('apikey')
    expect(wrapper.get<HTMLSelectElement>('[name="identity"]').element.value).toBe('account')
    expect(wrapper.find('[name="binding"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('admin.candyProbe.grant_missing')
    await wrapper.get('[name="identity"]').setValue('dedicated')
    await button('preview').trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledWith({ ...defaults, identity: 'dedicated', binding: '' })
    await wrapper.get('[name="binding"]').setValue('primary')
    await button('preview').trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledWith({ ...defaults, identity: 'dedicated', binding: 'primary' })
    await wrapper.get('[name="identity"]').setValue('account')
    await button('preview').trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenLastCalledWith(defaults)
    expect(wrapper.text()).toContain('$0.05')
    expect(wrapper.text()).not.toContain('admin.candyProbe.until')
  })

  it('separates answer quality from conservative metering and filters question history', async () => {
    const last = { answer: '21', verdict: 'correct', reason: 'integer', cost_status: 'conservative' }
    api.view.mockResolvedValueOnce({ ...view, plans: [{ ...plan, calibrated: true, missing_streak: 1, last }] })
    const { wrapper, button } = await open()
    await wrapper.get('select').setValue('9')
    expect(wrapper.text()).toContain('admin.candyProbe.requestComplete')
    expect(wrapper.text()).toContain('admin.candyProbe.correct')
    expect(wrapper.text()).toContain('admin.candyProbe.conservative')
    expect(wrapper.get('input[type="checkbox"]').attributes('disabled')).toBeUndefined()
    expect(wrapper.get<HTMLInputElement>('[name="missing_limit"]').element.value).toBe('3')
    await button('records').trigger('click')
    await wrapper.get('[name="question_version"]').setValue('candy-v1')
    await flushPromises()
    expect(api.view).toHaveBeenLastCalledWith(expect.objectContaining({ question_version: 'candy-v1', page: 1 }))
  })

  it('lets an operator disarm a running plan after lowering the missing usage limit', async () => {
    const active = { ...plan, settings: { ...defaults, enabled: true }, calibrated: true, missing_streak: 2 }
    api.view.mockResolvedValueOnce({ ...view, plans: [active] })
    const { wrapper } = await open()
    await wrapper.get('select').setValue('9')
    await wrapper.get('[name="missing_limit"]').setValue('2')
    const toggle = wrapper.get('input[type="checkbox"]')
    expect(toggle.attributes('disabled')).toBeUndefined()
    await toggle.setValue(false)
    expect(toggle.attributes('disabled')).toBeDefined()
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.plan).toHaveBeenCalledWith({ ...defaults, missing_limit: 2 }, 'proof', active)
  })

  it('requires a fresh USD save and calibration before running a legacy CNY plan', async () => {
    const settings = { ...defaults, identity: '', binding: 'primary', limit: 50000, estimate_micros: 5000, enabled: true }
    const legacy = { ...plan, calibrated: true, settings }
    api.view.mockResolvedValueOnce({ ...view, plans: [legacy] })
    const { wrapper, button } = await open()
    await wrapper.get('select').setValue('9')
    expect(wrapper.findAll('[name="identity"] option')).toHaveLength(1)
    expect(wrapper.get<HTMLInputElement>('[name="limit"]').element.value).toBe('0.5')
    expect(wrapper.text()).toContain('admin.candyProbe.legacyPlan')
    await button('preview').trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledWith(defaults)
    expect(button('diagnostic').attributes('disabled')).toBeDefined()
    expect(wrapper.get('input[type="checkbox"]').attributes('disabled')).toBeDefined()
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.plan).toHaveBeenCalledWith(defaults, 'proof', legacy)
  })

  it('refuses a dashboard without USD units and never submits a converted policy', async () => {
    api.view.mockResolvedValueOnce({ ...view, policy: { ...view.policy, currency: undefined } })
    const { wrapper } = await open()
    expect(wrapper.get('[role="alert"]').text()).toContain('currencyMismatch')
    expect(wrapper.find('form').exists()).toBe(false)
    expect(api.policy).not.toHaveBeenCalled()
  })

  it('deducts in-flight charges and saves the explicit USD policy in micros', async () => {
    const day = { day: view.ledger.today, pending: 60000, settled: 1000000, routine_pending: 60000, routine_settled: 970000 }
    const summary = { count: 3, charged: 1000000, estimated: 717100, estimated_count: 2, missing: 1 }
    api.view.mockResolvedValueOnce({ ...view, ledger: { ...view.ledger, days: [day], held: 60000, summary } })
    const { wrapper, button } = await open()
    expect(wrapper.text()).toContain('$8.94')
    expect(wrapper.text()).toContain('$5.97')
    expect(wrapper.text()).toContain('$0.7171')
    expect(wrapper.text()).toContain('2/3')
    await button('policy').trigger('click')
    expect(wrapper.get('[name="daily"]').attributes('max')).toBe('10')
    await wrapper.get('[name="daily"]').setValue('8.123456')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.policy).toHaveBeenCalledWith({ currency: 'USD', revision: 2, enabled: true, auto: true, manual: true,
      concurrency: 1, pending_hours: 24, daily_micros: 8123456, routine_micros: 7000000 })
  })

  it('keeps CNY history distinct from USD and groups the filtered charges with complete usage details', async () => {
    const sample = { settings: defaults, evidence: 'proof', reserved: 50000, actual: 26500, purpose: 'routine',
      revision: 1, plan_id: 9, verdict: 'correct', answer: '21' }
    const usage = { model: 'upstream', tier: 'standard', input: 43, output: 123, reasoning: 100, cache_read: 15, cache_write: 3 }
    const items = [
      { ...sample, id: 1, currency: 'CNY' },
      { ...sample, id: 2, currency: 'USD', usage, price_version: 'pricing-v1', cost_status: 'usage', account_micros: 4000 }
    ]
    const row = { day: '2026-12-24', model: 'public', purpose: 'routine',
      count: 1, charged: 26500, estimated: 4000, estimated_count: 1, missing: 0 }
    const costs = [row, { ...row, purpose: 'confirmation' }]
    api.view.mockResolvedValue({ ...view, history: { ...view.history, total: 2, items, costs } })
    const { wrapper, button } = await open()
    await button('records').trigger('click')
    expect(wrapper.text()).toContain('¥0.05 / ¥0.0265')
    expect(wrapper.text()).toContain('$0.05 / $0.0265')
    expect(wrapper.text()).toContain('43 / 123')
    expect(wrapper.text()).toContain('15 / 3')
    expect(wrapper.text()).toContain('pricing-v1')
    expect(wrapper.text()).toContain('$0.053')
    await button('by_model').trigger('click')
    expect(wrapper.get('section tbody').text()).toContain('$0.008')
    await button('by_purpose').trigger('click')
    expect(wrapper.get('section tbody').text()).toContain('purpose_confirmation')
    for (const days of [7, 30, 1]) {
      await wrapper.findAll('button').find(b => b.text() === (days === 1 ? '24h' : days + 'd'))!.trigger('click')
      await flushPromises()
      expect(api.view).toHaveBeenLastCalledWith(expect.objectContaining({ days }))
    }
  })

  it('keeps sampling separate from paid probes and persists the full account policy', async () => {
    const settings = { enabled: false, revision: 0, sample_percent: 10, fresh_minutes: 30, backup_fresh_minutes: 90, drill: false, min_spare: 1, min_samples: 30 }
    const initial = { items: [], settings, active_revision: 0, total: 0, keep: 0, switch: 0, unknown: 0, dropped: 0 }
    api.shadow.mockResolvedValue(initial)
    const { wrapper, button } = await open()
    await button('shadow').trigger('click')
    await flushPromises()
    const action = (key: string) => wrapper.findAll('button').find(b => b.text() === 'admin.candyShadow.' + key)!
    expect(api.shadow).toHaveBeenCalledWith(1, 0)
    expect(wrapper.text()).toContain('admin.candyShadow.start')
    await action('settings').trigger('click')
    await wrapper.get('[role="switch"]').trigger('click')
    await wrapper.get('[name="min_spare"]').setValue('3')
    await action('days7').trigger('click')
    await flushPromises()
    expect(api.shadow).toHaveBeenLastCalledWith(7, 0)
    const expected = { ...settings, enabled: true, min_spare: 3 }
    api.shadow.mockResolvedValue({ ...initial, settings: { ...expected, revision: 1 } })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.saveShadow).toHaveBeenCalledWith(expected)
    expect(wrapper.text()).toContain('admin.candyShadow.pending')
    expect(api.policy).not.toHaveBeenCalled()
    expect(api.diagnose).not.toHaveBeenCalled()
  })

  it('filters shadow history by plan and expands the ordered evidence', async () => {
    const settings = { enabled: true, revision: 4, sample_percent: 10, fresh_minutes: 30, backup_fresh_minutes: 90, drill: false, min_spare: 1, min_samples: 30 }
    const row = {
      at: '2026-12-24T02:34:56Z', snapshot: '2026-12-24T02:34:55Z',
      actual: 1, proposed: 42, entry: 'responses', model: 'public', group: 2, effort: 'high', settings,
      outcome: 'switch', reason: 'eligible', source: {
        plan: 9, revision: 7, event: 27, confirmed: '2026-12-24T02:32:00Z', deadline: '2026-12-24T03:02:00Z'
      },
      order: { path: 'legacy', remaining: 2, candidates: [{ account: 3 }, { account: 42 }] },
      checks: [{ proof: { plan: 10, revision: 1 }, reason: 'same_domain' }, { proof: { plan: 11, revision: 2 }, reason: 'eligible' }]
    }
    api.shadow.mockResolvedValue({ items: [row], settings, drill_assessed: 2, drill_total: 4, drill_spare: 2, drill_unknown: 1, drill_switch: 1, active_revision: 4, total: 1, keep: 0, switch: 1, unknown: 0, dropped: 0 })
    const { wrapper, button } = await open()
    await button('shadow').trigger('click')
    await flushPromises()
    await wrapper.get('select').setValue('9')
    await flushPromises()
    expect(api.shadow).toHaveBeenLastCalledWith(1, 9)
    expect(wrapper.text()).toContain('25.0%')
    expect(wrapper.text()).toContain('#42')
    await wrapper.get('tbody button').trigger('click')
    expect(wrapper.text()).toContain('admin.candyShadow.same_domain')
    expect(wrapper.text()).toContain('#27')
    expect(wrapper.text()).not.toContain('undefined')
    await button('records').trigger('click')
    expect(wrapper.text()).not.toContain('admin.candyShadow.same_domain')
  })

  it('requires settlement and explicit review before lifting a billing freeze', async () => {
    const frozen = { ...view, policy: { ...view.policy, enabled: false, auto: false, manual: false, frozen: 'overrun' },
      ledger: { ...view.ledger, incidents: [{ id: 31, disposition: 'overrun', micros: 55000, reserved: 50000 }] } }
    api.view.mockResolvedValueOnce({ ...frozen, can_unfreeze: false })
      .mockResolvedValueOnce({ ...frozen, can_unfreeze: true })
    const { wrapper, button } = await open()
    await button('policy').trigger('click')
    expect(wrapper.text()).toContain('¥0.055')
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
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining('$0.05'))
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
