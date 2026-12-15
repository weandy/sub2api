import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import PersistentProbePanel from '../PersistentProbePanel.vue'

const { probe } = vi.hoisted(() => ({ probe: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { persistentProbe: probe } } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const mountPanel = (models: Array<{ id: string; display_name: string }> = []) => mount(PersistentProbePanel, {
  props: { accountId: 42, models: models as never, loadingModels: false },
  global: { stubs: { Select: true } },
})

describe('PersistentProbePanel', () => {
  beforeEach(() => probe.mockReset())

  it.each([
    ['accepted', 'completed', 200],
    ['rejected', 'disabled_unsupported', 422],
    ['inconclusive', 'token_missing', 0],
  ])('展示 %s 并阻止重复提交', async (verdict, reason, http_status) => {
    const data = { model: 'Resolved/Text', verdict, reason, http_status }
    let resolve!: (value: typeof data) => void
    probe.mockReturnValueOnce(new Promise<typeof data>(done => { resolve = done }))
    const wrapper = mountPanel()
    await wrapper.get('[data-testid="persistent-probe-manual-input"]').setValue(' Custom/Text ')
    await wrapper.get('[data-testid="persistent-probe-run"]').trigger('click')
    await wrapper.get('[data-testid="persistent-probe-run"]').trigger('click')
    expect(probe).toHaveBeenCalledTimes(1)
    expect(probe).toHaveBeenCalledWith(42, 'Custom/Text', expect.any(AbortSignal))
    resolve(data)
    await flushPromises()
    expect(wrapper.text()).toContain('Resolved/Text')
    expect(wrapper.text()).toContain(`verdict.${verdict}`)
    expect(wrapper.text()).toContain(http_status ? String(http_status) : 'noResponse')
    wrapper.unmount()
  })

  it('支持在目录模式与手动模式间分段切换', async () => {
    const wrapper = mountPanel([{ id: 'gpt-6.2-sol', display_name: 'GPT-6.2-Sol' }])
    expect(wrapper.find('[data-testid="persistent-probe-manual-input"]').exists()).toBe(false)
    await wrapper.get('[data-testid="persistent-probe-source-manual"]').trigger('click')
    expect(wrapper.find('[data-testid="persistent-probe-manual-input"]').exists()).toBe(true)
    await wrapper.get('[data-testid="persistent-probe-source-catalog"]').trigger('click')
    expect(wrapper.find('[data-testid="persistent-probe-manual-input"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('切号取消在途探针，保留手动输入并拦住旧响应', async () => {
    let reject!: (error: unknown) => void
    probe.mockReturnValueOnce(new Promise((_resolve, fail) => { reject = fail }))
    const wrapper = mountPanel()
    await wrapper.get('[data-testid="persistent-probe-manual-input"]').setValue('Team/Text')
    await wrapper.get('[data-testid="persistent-probe-run"]').trigger('click')
    const signal = probe.mock.calls[0][2] as AbortSignal
    await wrapper.setProps({ accountId: 43, models: [{ id: 'other', display_name: 'Other' }] as never })
    expect(signal.aborted).toBe(true)
    reject({ reason: 'PERSISTENT_PROBE_BUSY' })
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('[data-testid="persistent-probe-manual-input"]').element.value).toBe('Team/Text')
    expect(wrapper.text()).not.toContain('persistentProbe.busy')
    probe.mockRejectedValueOnce({ reason: 'PERSISTENT_PROBE_BUSY' })
    await wrapper.get('[data-testid="persistent-probe-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('persistentProbe.busy')
    wrapper.unmount()
  })
})
