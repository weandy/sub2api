import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, reactive } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useRiskReview } from '@/composables/useRiskReview'

const route = reactive({ query: { log_id: '7' as string | string[] | undefined, keep: 'one' }, hash: '#logs' })
const compliance = reactive({ shouldShow: false })
const { listLogs, getLogInput, showError, replace } = vi.hoisted(() => ({
  listLogs: vi.fn(), getLogInput: vi.fn(), showError: vi.fn(), replace: vi.fn()
}))
vi.mock('vue-router', () => ({ useRoute: () => route, useRouter: () => ({ replace }) }))
vi.mock('@/stores/adminCompliance', () => ({ useAdminComplianceStore: () => compliance }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError }) }))
vi.mock('@/api/admin', () => ({ adminAPI: { riskControl: { listLogs, getLogInput } } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const mountReview = () => mount(defineComponent({ setup: useRiskReview, render: () => null }))
const row = (id: number) => ({ id, flagged: true, has_full_text: true, input_excerpt: 'old summary' })

describe('moderation record review', () => {
  beforeEach(() => {
    route.query.log_id = '7'
    compliance.shouldShow = false
    listLogs.mockImplementation(({ log_id }) => Promise.resolve({ items: [row(log_id)] }))
    getLogInput.mockResolvedValue({ source: 'moderation', text: 'synthetic text' })
  })

  afterEach(() => { vi.resetAllMocks() })

  it('waits for compliance acknowledgement and reads exactly one record without list filters', async () => {
    compliance.shouldShow = true
    const wrapper = mountReview()
    expect(listLogs).not.toHaveBeenCalled()
    compliance.shouldShow = false
    await flushPromises()
    expect(listLogs).toHaveBeenCalledWith({ log_id: 7, page: 1, page_size: 1 }, expect.any(AbortSignal))
    expect(wrapper.vm.fullInput?.text).toBe('synthetic text')
    wrapper.vm.closeInputDetail()
    expect(wrapper.vm.fullInput).toBeNull()
    expect(replace).toHaveBeenCalledWith({ query: { keep: 'one', log_id: undefined }, hash: '#logs' })
    wrapper.unmount()
  })

  it('drops stale summaries and full text when switching records, closing or leaving', async () => {
    let lateSummary!: (value: unknown) => void
    let lateInput!: (value: unknown) => void
    listLogs.mockReturnValueOnce(new Promise(resolve => { lateSummary = resolve }))
    getLogInput.mockReturnValueOnce(new Promise(resolve => { lateInput = resolve }))
    const wrapper = mountReview()
    route.query.log_id = '8'
    await flushPromises()
    expect(listLogs.mock.calls[0][1].aborted).toBe(true)
    lateSummary({ items: [row(7)] })
    await flushPromises()
    expect(getLogInput).toHaveBeenCalledTimes(1)
    expect(wrapper.vm.inputDetailRow?.id).toBe(8)
    route.query.log_id = '9'
    await flushPromises()
    expect(getLogInput.mock.calls[0][1].aborted).toBe(true)
    lateInput({ text: 'stale text' })
    await flushPromises()
    expect(wrapper.vm.fullInput?.text).toBe('synthetic text')
    wrapper.vm.closeInputDetail()
    expect(getLogInput.mock.calls[1][1].aborted).toBe(true)
    route.query.log_id = '10'
    await flushPromises()
    wrapper.unmount()
    expect(getLogInput.mock.calls[2][1].aborted).toBe(true)
  })

  it('rejects repeated, missing and mismatched records and keeps historical summaries', async () => {
    route.query.log_id = ['7', '8']
    const wrapper = mountReview()
    expect(listLogs).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith('admin.riskControl.invalidRecordID')
    listLogs.mockResolvedValueOnce({ items: [] }).mockResolvedValueOnce({ items: [row(1)] })
      .mockResolvedValueOnce({ items: [{ ...row(9), has_full_text: false }] })
    for (const id of ['7', '8', '9']) {
      route.query.log_id = id
      await flushPromises()
    }
    expect(showError).toHaveBeenCalledWith('admin.riskControl.recordUnavailable')
    expect(getLogInput).not.toHaveBeenCalled()
    expect(wrapper.vm.inputDetailRow?.input_excerpt).toBe('old summary')
    wrapper.unmount()
  })

  it('allows lookup by number even without a message link', () => {
    route.query.log_id = undefined
    const wrapper = mountReview()
    wrapper.vm.reviewNumber = '20731'
    wrapper.vm.locateByNumber()
    expect(replace).toHaveBeenCalledWith({ query: { keep: 'one', log_id: '20731' }, hash: '#logs' })
    wrapper.unmount()
  })
})
