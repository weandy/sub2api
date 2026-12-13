import { isStepUpBlocked, isStepUpCancelled, stepUpBlockReason } from '@/composables/useStepUp'

const reasons = new Set([
  'disabled', 'not_configured', 'smtp_not_configured', 'ops_unavailable', 'ops_empty',
  'credential_unavailable', 'timeout', 'rate_limited', 'target_rejected', 'unavailable', 'queue_full', 'unknown'
])

export function notificationReason(reason?: string) {
  return `admin.settings.notifications.reasons.${reason && reasons.has(reason) ? reason : 'unavailable'}`
}

export function notificationError(error: unknown, fallback: string) {
  if (isStepUpCancelled(error)) return ''
  if (isStepUpBlocked(error)) {
    return stepUpBlockReason(error) === 'STEP_UP_ADMIN_API_KEY_FORBIDDEN'
      ? 'stepUp.adminApiKeyForbidden' : 'stepUp.notEnabled'
  }
  const failure = error as { status?: number; reason?: string; code?: string } | null
  if (failure?.status === 409) return 'admin.settings.notifications.conflict'
  if (failure?.status === 429) return notificationReason('rate_limited')
  const reason = failure?.reason ?? failure?.code
  return reason && reasons.has(reason) ? notificationReason(reason) : fallback
}
