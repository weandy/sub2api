import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ACCESS_FILTER_IP_HEADER, getDiagnostics } from '@/api/admin/opsDiagnostics'

const mockGet = vi.hoisted(() => vi.fn())

vi.mock('@/api/client', () => ({
  apiClient: {
    get: mockGet
  }
}))

describe('opsDiagnostics getDiagnostics', () => {
  beforeEach(() => {
    mockGet.mockReset()
    mockGet.mockResolvedValue({ data: { start: 1, end: 2, since: 1, until: 2, partial: false, outside: false, data: { entries: [] } } })
  })

  it('moves params.ip into X-Access-Filter-IP header only for access-log without mutating input', async () => {
    const controller = new AbortController()
    const input = { host: 'ai.example', traffic: 'business', ip: '203.0.113.42', status: '4xx' }

    await getDiagnostics('access-log', input, controller.signal)

    expect(mockGet).toHaveBeenCalledWith('/admin/ops/diagnostics/access-log', {
      params: { host: 'ai.example', traffic: 'business', status: '4xx' },
      headers: { [ACCESS_FILTER_IP_HEADER]: '203.0.113.42' },
      signal: controller.signal
    })
    expect(input.ip).toBe('203.0.113.42')
  })

  it('strips empty params.ip from access-log query without sending an empty header', async () => {
    const controller = new AbortController()

    await getDiagnostics('access-log', { host: 'ai.example', ip: '' }, controller.signal)

    expect(mockGet).toHaveBeenCalledWith('/admin/ops/diagnostics/access-log', {
      params: { host: 'ai.example' },
      signal: controller.signal
    })
  })

  it('keeps other diagnostic views untouched', async () => {
    const controller = new AbortController()
    const input = { time_range: '24h', host: 'ai.example', ip: '203.0.113.42' }

    await getDiagnostics('sources', input, controller.signal)

    expect(mockGet).toHaveBeenCalledWith('/admin/ops/diagnostics/sources', {
      params: input,
      signal: controller.signal
    })
  })
})
