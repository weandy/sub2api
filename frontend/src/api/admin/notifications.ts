import type { AxiosResponse } from 'axios'
import { apiClient } from '../client'

export const riskEvents = ['engine', 'keyword', 'hash', 'cyber_policy', 'image_safety', 'auto_ban'] as const
export type RiskEvent = typeof riskEvents[number]
export type NotificationChannelType = 'email' | 'telegram'

export interface AdminNotificationSubscription {
  enabled: boolean
  channel_ids: string[]
  events: RiskEvent[]
}

export interface NotificationChannelOption {
  id: string
  name: string
  type: NotificationChannelType
  available: boolean
  reason: string
}

export interface NotificationChannel extends NotificationChannelOption {
  enabled: boolean
  version: number
  source: 'ops' | 'direct'
  recipients: string[]
  language: 'zh' | 'en'
  chat_id: string
  token_configured: boolean
}

export interface NotificationResult {
  status: 'accepted' | 'partial' | 'failed' | 'unknown'
  accepted: number
  failed: number
  reason?: string
  at: string
}

export interface NotificationChannels {
  channels: NotificationChannel[]
  ops_available: boolean
  smtp_configured: boolean
  token_storage_available: boolean
  last_results: Record<string, NotificationResult>
}

export type NotificationChannelInput = Pick<NotificationChannel, 'name' | 'enabled'> & { id?: string } & (
  | { type: 'email'; language: 'zh' | 'en'; source: 'ops' | 'direct'; recipients?: string[] }
  | { type: 'telegram'; chat_id: string; bot_token?: string; clear_token?: boolean }
)

export interface Versioned<T> {
  data: T
  etag: string
}

const channelsPath = '/admin/settings/notification-channels'
const subscriptionPath = '/admin/risk-control/admin-notifications'

const strongOrWeakVersionTag = /^(?:W\/)?"(0|[1-9]\d*)"$/
const numericVersionHeader = /^(0|[1-9]\d*)$/

function versioned<T>({ headers, data }: AxiosResponse<T>): Versioned<T> {
  const rawEtag = headers.etag ?? headers.ETag
  if (rawEtag !== undefined && rawEtag !== null) {
    const match = typeof rawEtag === 'string' ? strongOrWeakVersionTag.exec(rawEtag.trim()) : null
    if (!match) throw new Error('Invalid notification ETag')
    return { data, etag: `"${match[1]}"` }
  }
  const rawVersion = headers['x-notification-version'] ?? headers['X-Notification-Version']
  if (typeof rawVersion === 'string' && numericVersionHeader.test(rawVersion.trim())) {
    return { data, etag: `"${rawVersion.trim()}"` }
  }
  throw new Error('Invalid notification ETag')
}

function channelPayload(channel: NotificationChannelInput): NotificationChannelInput {
  const base = { ...(channel.id && { id: channel.id }), name: channel.name.trim(), enabled: channel.enabled }
  if (channel.type === 'email') {
    return {
      ...base, type: channel.type, language: channel.language, source: channel.source,
      ...(channel.source === 'direct' && { recipients: channel.recipients ?? [] })
    }
  }
  return {
    ...base, type: channel.type, chat_id: channel.chat_id.trim(),
    ...(channel.clear_token ? { clear_token: true } : channel.bot_token && { bot_token: channel.bot_token })
  }
}

export const notificationsAPI = {
  async getChannels() {
    return versioned(await apiClient.get<NotificationChannels>(channelsPath))
  },
  async saveChannels(channels: NotificationChannelInput[], etag: string) {
    return versioned(await apiClient.put<NotificationChannels>(
      channelsPath, { channels: channels.map(channelPayload) }, { headers: { 'If-Match': etag } }
    ))
  },
  async testChannel(id: string, version: number) {
    const { data } = await apiClient.post<NotificationResult>(
      `${channelsPath}/${encodeURIComponent(id)}/test`, { version }
    )
    return data
  },
  async listOptions() {
    const { data } = await apiClient.get<NotificationChannelOption[]>(`${channelsPath}/options`)
    if (!Array.isArray(data)) throw new Error('Invalid notification options')
    return data
  },
  async getSubscription() {
    return versioned(await apiClient.get<AdminNotificationSubscription>(subscriptionPath))
  },
  async saveSubscription({ enabled, channel_ids, events }: AdminNotificationSubscription, etag: string) {
    return versioned(await apiClient.put<AdminNotificationSubscription>(
      subscriptionPath, { enabled, channel_ids, events }, { headers: { 'If-Match': etag } }
    ))
  }
}
