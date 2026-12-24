import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import CandyPanel from '../CandyPanel.vue'

const api = vi.hoisted(() => ({
  overview: vi.fn(), history: vi.fn(), saveBudget: vi.fn(), saveRule: vi.fn(), record: vi.fn()
}))
vi.mock('@/api/admin/candy', () => ({ candyAPI: api }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn() }) }))
vi.mock('vue-i18n', async (original) => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key })
}))
enableAutoUnmount(afterEach)

const defaults = {
  enabled: false, effort: 'high', interval_minutes: 60, first_seconds: 30,
  second_seconds: 60, window_minutes: 10, cooldown_minutes: 15, estimate_micros: 30000
}
const rule = {
  id: 42, revision: 3, settings: { ...defaults, enabled: true },
  target: { account_id: 1, model: 'model-a', mapped: 'mapped', protocol: 'responses', version: 'candy-v1' },
  state: { wrong: 2 }
}
const data = {
  defaults, models: ['model-a'], rules: [rule], version: 'candy-v1', forecast_micros: 720000,
  budget: { revision: 4, daily_micros: 10000000, routine_micros: 7000000 }
}

async function openPanel() {
  const wrapper = mount(CandyPanel, {
    props: { accountId: 1, name: 'fixture' },
    global: { stubs: { BaseDialog: { template: '<div><slot /></div>' } } }
  })
  await flushPromises()
  return wrapper
}

describe('offline candy panel', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    api.overview.mockImplementation(async () => structuredClone(data))
    api.history.mockResolvedValue({ counts: {}, items: [], more: false })
  })

  it('saves an initially disabled model and converts yuan to micros', async () => {
    api.overview.mockResolvedValueOnce({ ...data, rules: [] })
    api.saveRule.mockResolvedValue(rule)
    const wrapper = await openPanel()
    await wrapper.get('[list="candy-models"]').setValue('model-a')
    await wrapper.get('input[step="0.000001"]').setValue('0.030001')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.saveRule).toHaveBeenCalledWith(1, 'model-a', { ...defaults, estimate_micros: 30001 }, undefined)
    expect(api.record).not.toHaveBeenCalled()
  })

  it('defaults to diagnostic and prevents duplicate clicks', async () => {
    const wrapper = await openPanel()
    await wrapper.findAll('button').find(b => b.text() === 'admin.candy.samples')!.trigger('click')
    await wrapper.get('[autocomplete="off"]').setValue('29')
    let resolve!: (results: unknown[]) => void
    api.record.mockReturnValue(new Promise(done => { resolve = done }))
    await wrapper.get('form').trigger('submit')
    await wrapper.get('form').trigger('submit')
    expect(api.record).toHaveBeenCalledTimes(1)
    expect(api.record).toHaveBeenCalledWith(rule, 'diagnostic', [expect.objectContaining({ text: '29', outcome: 'complete' })])
    resolve([{ verdict: 'wrong' }])
    await flushPromises()
    expect(api.history).toHaveBeenCalledWith(rule, 30, 1)
  })

  it('limits replay to three samples and clears stale answer on timeout', async () => {
    const wrapper = await openPanel()
    const button = (key: string) => wrapper.findAll('button').find(b => b.text().includes('admin.candy.' + key))
    await button('samples')!.trigger('click')
    await wrapper.get('[value="replay"]').setValue()
    await wrapper.get('[autocomplete="off"]').setValue('21')
    await wrapper.get('form select').setValue('timeout')
    await button('append')!.trigger('click')
    await button('append')!.trigger('click')
    expect(button('append')).toBeUndefined()
    api.record.mockRejectedValue({ status: 409, reason: 'CANDY_TIMING' })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.record.mock.calls[0][1]).toBe('replay')
    expect(api.record.mock.calls[0][2][0]).toMatchObject({ outcome: 'timeout', text: '' })
    expect(wrapper.get('[role="alert"]').text()).toBe('admin.candy.timing')
  })

  it('rejects an oversized routine allocation and saves the site revision', async () => {
    const wrapper = await openPanel()
    await wrapper.findAll('button').find(b => b.text() === 'admin.candy.budget')!.trigger('click')
    await wrapper.get('input').setValue('6')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.saveBudget).not.toHaveBeenCalled()
    await wrapper.get('input').setValue('9.5')
    api.saveBudget.mockResolvedValue({ ...data.budget, revision: 5 })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.saveBudget).toHaveBeenCalledWith({ revision: 4, routine_micros: 7000000, daily_micros: 9500000 })
    await wrapper.get('form').trigger('submit')
    expect(api.saveBudget).toHaveBeenLastCalledWith({ revision: 5, routine_micros: 7000000, daily_micros: 9500000 })
  })
})
