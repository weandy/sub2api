import { describe, expect, it, vi } from 'vitest'
import { accountsAPI } from '@/api/admin/accounts'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('@/api/client', () => ({ default: { post }, apiClient: { post } }))

describe('persistentProbe', () => {
  it('发送一次精确负载，并传递取消信号与专用超时', async () => {
    const data = { model: 'gpt-5.6-sol', verdict: 'accepted', reason: 'completed', http_status: 200 }
    post.mockResolvedValue({ data })
    const signal = new AbortController().signal
    await expect(accountsAPI.persistentProbe(42, ' Team/Text ', signal)).resolves.toEqual(data)
    expect(post).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenCalledWith('/admin/accounts/42/persistent-probe', { model_id: 'Team/Text' }, { signal, timeout: 50_000 })
  })
})
