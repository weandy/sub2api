import type { OpsErrorDetail, OpsUpstreamErrorEvent } from '@/api/admin/ops'

const GENERIC_UPSTREAM_MESSAGES = new Set([
  'upstream request failed',
  'upstream request failed after retries',
  'upstream gateway error',
  'upstream service temporarily unavailable'
])

type ParsedGatewayError = {
  type: string
  message: string
}

function parseGatewayErrorBody(raw: string): ParsedGatewayError | null {
  const text = String(raw || '').trim()
  if (!text) return null

  try {
    const parsed = JSON.parse(text) as Record<string, any>
    const err = parsed?.error as Record<string, any> | undefined
    if (!err || typeof err !== 'object') return null

    const type = typeof err.type === 'string' ? err.type.trim() : ''
    const message = typeof err.message === 'string' ? err.message.trim() : ''
    if (!type && !message) return null

    return { type, message }
  } catch {
    return null
  }
}

function isGenericGatewayUpstreamError(raw: string): boolean {
  const parsed = parseGatewayErrorBody(raw)
  if (!parsed) return false
  if (parsed.type !== 'upstream_error') return false
  return GENERIC_UPSTREAM_MESSAGES.has(parsed.message.toLowerCase())
}

export function resolveUpstreamPayload(
  detail: Pick<OpsErrorDetail, 'upstream_error_detail' | 'upstream_errors' | 'upstream_error_message'> | null | undefined
): string {
  if (!detail) return ''

  const candidates = [
    detail.upstream_error_detail,
    detail.upstream_errors,
    detail.upstream_error_message
  ]

  for (const candidate of candidates) {
    const payload = String(candidate || '').trim()
    if (!payload) continue

    // Normalize common "empty but present" JSON placeholders.
    if (payload === '[]' || payload === '{}' || payload.toLowerCase() === 'null') {
      continue
    }

    return payload
  }

  return ''
}

export function resolvePrimaryResponseBody(
  detail: OpsErrorDetail | null,
  errorType?: 'request' | 'upstream'
): string {
  if (!detail) return ''

  const upstreamPayload = resolveUpstreamPayload(detail)
  const errorBody = String(detail.error_body || '').trim()

  if (errorType === 'upstream') {
    return upstreamPayload || errorBody
  }

  if (!errorBody) {
    return upstreamPayload
  }

  // For request detail modal, keep client-visible body by default.
  // But if that body is a generic gateway wrapper, show upstream payload first.
  if (upstreamPayload && isGenericGatewayUpstreamError(errorBody)) {
    return upstreamPayload
  }

  return errorBody
}

type AttemptEvent = OpsUpstreamErrorEvent & { attempt: NonNullable<OpsUpstreamErrorEvent['attempt']> }

// An attempt can emit several Ops events. Retain the last snapshot of each
// send, preserving the original order and keeping WS turns independent.
export function extractAttempts(raw?: string | null): AttemptEvent[] {
  if (!raw) return []
  try {
    const events = JSON.parse(raw)
    if (!Array.isArray(events)) return []
    const attempts = new Map<string, AttemptEvent>()
    let dropped = 0
    for (const event of events) {
      dropped += Number(event?.dropped_earlier_attempts || 0) + Number(event?.dropped_turn_events || 0)
      const attempt = event?.attempt
      if (!Number.isSafeInteger(attempt?.number) || attempt.number <= 0 ||
          !Number.isSafeInteger(attempt.turn) || attempt.turn <= 0) continue
      attempts.set(`${attempt.turn}-${attempt.number}`, event)
    }
    const rows = Array.from(attempts.values())
    if (rows.length && dropped > 0) rows[0].dropped_earlier_attempts = dropped
    return rows
  } catch {
    return []
  }
}

// Upgrade errors occur before the first inference send, so they have no
// attempt number. Keep them separate even when the same account is retried.
export function extractErrorSnapshots(raw?: string | null) {
  const rows = new Map<string, OpsUpstreamErrorEvent & { error_snapshot: NonNullable<OpsUpstreamErrorEvent['error_snapshot']> }>()
  if (!raw) return []
  try {
    const events = JSON.parse(raw)
    if (!Array.isArray(events)) return []
    for (const [index, event] of events.entries()) {
      if (!event?.error_snapshot || typeof event.error_snapshot !== 'object') continue
      const key = event.attempt ? `${event.attempt.turn}-${event.attempt.number}` : `upgrade-${index}`
      rows.set(key, event)
    }
  } catch {
    return []
  }
  return Array.from(rows.values())
}

export interface ReportedHeaderGroup {
  /** 稳定 key：账号 + 请求头内容 */
  key: string
  accountId: number | null
  accountName: string
  headers: Array<{ name: string; value: string }>
}

/**
 * 从错误记录的上游事件里提取"身份上报请求头"（账号请求头覆写变量实际发出的值）。
 * 同一账号、内容相同的多次尝试合并为一组；没有上报时返回空数组。
 */
export function extractReportedHeaderGroups(
  upstreamErrors: string | null | undefined
): ReportedHeaderGroup[] {
  const text = String(upstreamErrors || '').trim()
  if (!text) return []
  let events: unknown
  try {
    events = JSON.parse(text)
  } catch {
    return []
  }
  if (!Array.isArray(events)) return []

  const groups: ReportedHeaderGroup[] = []
  const seen = new Set<string>()
  for (const raw of events as Array<OpsUpstreamErrorEvent | null>) {
    const reported = raw?.reported_headers
    if (!raw || !reported || typeof reported !== 'object' || Array.isArray(reported)) continue
    const headers = Object.entries(reported)
      .filter(([name, value]) => !!name && typeof value === 'string' && value !== '')
      .map(([name, value]) => ({ name, value }))
      .sort((a, b) => a.name.localeCompare(b.name))
    if (!headers.length) continue
    const accountId = typeof raw.account_id === 'number' && raw.account_id > 0 ? raw.account_id : null
    const key = JSON.stringify([accountId, headers])
    if (seen.has(key)) continue
    seen.add(key)
    groups.push({ key, accountId, accountName: String(raw.account_name || '').trim(), headers })
  }
  return groups
}
