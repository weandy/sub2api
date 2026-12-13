export const riskReviewPath = '/admin/risk-control'

export function riskReviewID(raw: unknown): number | null {
  if (typeof raw !== 'string' || !/^[1-9]\d{0,15}$/.test(raw)) return null
  const id = Number(raw)
  return Number.isSafeInteger(id) ? id : null
}

// Rebuild a local route from a single validated ID. Never forward arbitrary
// query fields, fragments or a URL supplied by the notification recipient.
export function riskReviewRedirect(raw: unknown): string {
  const id = riskReviewID(raw)
  return id === null ? riskReviewPath : `${riskReviewPath}?log_id=${id}`
}

export function expiredSessionLogin(location: Pick<Location, 'pathname' | 'search'>): string {
  const base = import.meta.env.BASE_URL.replace(/\/$/, '')
  if (location.pathname !== `${base}${riskReviewPath}`) return '/login'
  const ids = new URLSearchParams(location.search).getAll('log_id')
  if (ids.length !== 1 || riskReviewID(ids[0]) === null) return '/login'
  return `${base}/login?redirect=${encodeURIComponent(riskReviewRedirect(ids[0]))}`
}
