import { beforeEach, describe, expect, it, vi } from 'vitest'
import { notificationsAPI } from '@/api/admin/notifications'

const client = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn(), post: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: client }))

const channels = '/admin/settings/notification-channels'
const subscription = '/admin/risk-control/admin-notifications'

describe('admin notification wire contract', () => {
  beforeEach(() => vi.resetAllMocks())

  it('round-trips quoted ETags, including zero, independently of channel test versions', async () => {
    client.get.mockResolvedValueOnce({ headers: { etag: '"0"' }, data: { channels: [] } })
    client.put.mockResolvedValueOnce({ headers: { etag: '"42"' }, data: { channels: [] } })
    const initial = await notificationsAPI.getChannels()
    const updated = await notificationsAPI.saveChannels([], initial.etag)
    expect(client.get).toHaveBeenCalledWith(channels)
    expect(client.put).toHaveBeenCalledWith(channels, { channels: [] }, { headers: { 'If-Match': '"0"' } })
    expect(updated.etag).toBe('"42"')
    client.post.mockResolvedValueOnce({ data: { status: 'accepted' } })
    expect(await notificationsAPI.testChannel('test/id', 7)).toEqual({ status: 'accepted' })
    expect(client.post).toHaveBeenCalledWith(`${channels}/test%2Fid/test`, { version: 7 })
  })

  it('serializes only write fields, separates email sources, and omits unchanged credentials', async () => {
    const original = { id: 'ops', name: 'Ops', enabled: true, type: 'email', language: 'zh', source: 'ops',
      recipients: ['private@example.invalid'], version: 3, token_configured: true, available: true } as const
    const bot = { id: 'bot', name: 'Chat', enabled: false, type: 'telegram', chat_id: '-123', bot_token: '', version: 4 } as const
    client.put.mockResolvedValue({ headers: { etag: '"2"' }, data: {} })
    await notificationsAPI.saveChannels([
      { ...original, recipients: [...original.recipients] },
      { type: 'email', name: 'Direct', source: 'direct', enabled: false, language: 'en', recipients: ['admin@example.invalid'] },
      bot, { ...bot, id: 'clear', clear_token: true }
    ], '"1"')
    expect(client.put.mock.calls[0][1]).toStrictEqual({ channels: [
      { id: 'ops', name: 'Ops', enabled: true, type: 'email', language: 'zh', source: 'ops' },
      { name: 'Direct', type: 'email', enabled: false, language: 'en', source: 'direct', recipients: ['admin@example.invalid'] },
      { id: 'bot', name: 'Chat', enabled: false, type: 'telegram', chat_id: '-123' },
      { id: 'clear', name: 'Chat', enabled: false, type: 'telegram', chat_id: '-123', clear_token: true }
    ] })
  })

  it('never serializes destinations or response metadata to risk control', async () => {
    const current = { enabled: true, channel_ids: ['ch_1'], events: ['engine'] }
    client.get.mockResolvedValueOnce({ data: [] })
      .mockResolvedValueOnce({ headers: { etag: '"9007199254740993"' }, data: { ...current, recipients: [] } })
    client.put.mockResolvedValueOnce({ headers: { etag: '"9007199254740994"' }, data: current })
    expect(await notificationsAPI.listOptions()).toEqual([])
    expect(client.get).toHaveBeenCalledWith(`${channels}/options`)
    const initial = await notificationsAPI.getSubscription()
    expect(client.get).toHaveBeenCalledWith(subscription)
    const updated = await notificationsAPI.saveSubscription(initial.data, initial.etag)
    expect(client.put).toHaveBeenCalledWith(subscription, current, { headers: { 'If-Match': '"9007199254740993"' } })
    expect(updated.etag).toBe('"9007199254740994"')
  })

  it('normalizes proxy-weakened ETags back to strong If-Match headers', async () => {
    client.get.mockResolvedValueOnce({ headers: { etag: 'W/"0"' }, data: { enabled: false, channel_ids: [], events: [] } })
    client.put.mockResolvedValueOnce({ headers: { etag: 'W/"1"' }, data: { enabled: true, channel_ids: ['ch_1'], events: ['engine'] } })
    const initial = await notificationsAPI.getSubscription()
    expect(initial.etag).toBe('"0"')
    const updated = await notificationsAPI.saveSubscription(
      { enabled: true, channel_ids: ['ch_1'], events: ['engine'] }, initial.etag
    )
    expect(client.put).toHaveBeenCalledWith(
      subscription, { enabled: true, channel_ids: ['ch_1'], events: ['engine'] }, { headers: { 'If-Match': '"0"' } }
    )
    expect(updated.etag).toBe('"1"')
  })

  it('falls back to X-Notification-Version when a proxy strips ETag', async () => {
    client.get
      .mockResolvedValueOnce({ headers: { 'x-notification-version': '0' }, data: { enabled: false, channel_ids: [], events: [] } })
      .mockResolvedValueOnce({ headers: { 'X-Notification-Version': '12' }, data: { channels: [] } })
    const sub = await notificationsAPI.getSubscription()
    const ch = await notificationsAPI.getChannels()
    expect(sub.etag).toBe('"0"')
    expect(ch.etag).toBe('"12"')
  })

  it.each([undefined, '0', '"-1"', '""', '"01"', 'W/"-1"', 'W/"01"'])('rejects a missing or malformed ETag %s', async etag => {
    client.get.mockResolvedValue({ headers: { etag }, data: {} })
    await expect(notificationsAPI.getSubscription()).rejects.toThrow()
    await expect(notificationsAPI.getChannels()).rejects.toThrow()
  })

  it.each(['', '-1', '01', 'abc'])('rejects a malformed X-Notification-Version %s when ETag is stripped', async version => {
    client.get.mockResolvedValue({ headers: { 'x-notification-version': version }, data: {} })
    await expect(notificationsAPI.getSubscription()).rejects.toThrow()
    await expect(notificationsAPI.getChannels()).rejects.toThrow()
  })
})
