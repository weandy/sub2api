import { afterEach, describe, expect, it, vi } from 'vitest'
import { expiredSessionLogin, riskReviewID, riskReviewPath } from '@/utils/riskReview'

const auth = vi.hoisted(() => ({ checkAuth: vi.fn(), isAuthenticated: false, isAdmin: false, isSimpleMode: false }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ siteName: 'Sub2API', publicSettingsLoaded: true, cachedPublicSettings: { risk_control_enabled: true } }) }))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ customMenuItems: [] }) }))
vi.mock('@/stores/adminCompliance', () => ({ useAdminComplianceStore: () => ({ initialized: true }) }))
vi.mock('@/composables/useNavigationLoading', () => ({
  useNavigationLoadingState: () => ({ startNavigation: vi.fn(), endNavigation: vi.fn() })
}))
vi.mock('@/composables/useRoutePrefetch', () => ({ useRoutePrefetch: () => ({ triggerPrefetch: vi.fn() }) }))
vi.mock('@/views/auth/LoginView.vue', () => ({ default: { template: '<div>Login</div>' } }))
vi.mock('@/views/user/DashboardView.vue', () => ({ default: { template: '<div>Dashboard</div>' } }))
vi.mock('@/views/admin/RiskControlView.vue', () => ({ default: { template: '<div>Risk</div>' } }))
vi.mock('@/router/title', () => ({ resolveRouteDocumentTitle: () => 'Review' }))

afterEach(() => {
  auth.isAuthenticated = auth.isAdmin = false
  vi.restoreAllMocks()
})

describe('risk review links', () => {
  it('preserves only the record ID across login and still applies the administrator guard', async () => {
    vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
    const { default: router } = await import('@/router')
    const path = `${riskReviewPath}?log_id=20731`
    await router.push(`${path}&redirect=https://example.invalid#private`)
    expect(router.currentRoute.value.path).toBe('/login')
    expect(router.currentRoute.value.query.redirect).toBe(path)
    auth.isAuthenticated = true
    await router.push(path)
    expect(router.currentRoute.value.path).toBe('/dashboard')
    auth.isAdmin = true
    await router.push(path)
    expect(router.currentRoute.value.fullPath).toBe(path)
  })

  it('keeps a valid review destination when a session expires', () => {
    expect(expiredSessionLogin({ pathname: riskReviewPath, search: '?log_id=7&extra=x' }))
      .toBe('/login?redirect=%2Fadmin%2Frisk-control%3Flog_id%3D7')
    expect(expiredSessionLogin({ pathname: '/other', search: '?log_id=7' })).toBe('/login')
    expect(expiredSessionLogin({ pathname: riskReviewPath, search: '?log_id=7&log_id=8' })).toBe('/login')
    expect(riskReviewID('9007199254740991')).toBe(Number.MAX_SAFE_INTEGER)
  })

  it.each(['', '0', '-1', '01', '1.2', '1e3', ' 7', '9007199254740992', '//example.invalid'])('rejects invalid ID %s', raw => {
    expect(riskReviewID(raw)).toBeNull()
    expect(expiredSessionLogin({ pathname: riskReviewPath, search: `?log_id=${encodeURIComponent(raw)}` })).toBe('/login')
  })
})
