import { describe, expect, it, vi } from 'vitest'
import { listErrorLogs } from '@/api/admin/ops'

const { get } = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@/api/client', () => ({ default: { get }, apiClient: { get } }))

describe('listErrorLogs', () => {
  it('传递图表参数和信号，其他调用默认不启用', async () => {
    const data = { items: [], total: 0, insights: { raw_total: 7 } }
    get.mockResolvedValue({ data })
    const signal = new AbortController().signal
    const params = { usage_insights: true, status_codes: '403', view: 'all' as const }
    await expect(listErrorLogs(params, signal)).resolves.toEqual(data)
    expect(get).toHaveBeenNthCalledWith(1, '/admin/ops/errors', { params, signal })
    await listErrorLogs({ page: 1 })
    expect(get.mock.calls[1][1].params).not.toHaveProperty('usage_insights')
  })
})
