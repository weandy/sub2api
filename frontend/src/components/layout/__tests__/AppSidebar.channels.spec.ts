import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount, RouterLinkStub } from '@vue/test-utils'
import { nextTick, reactive } from 'vue'
import AppSidebar from '../AppSidebar.vue'

const auth = reactive({ isAdmin: true, isSimpleMode: true })
const route = reactive({ path: '/admin/channels/monitor' })
const settings = reactive({ customMenuItems: [], opsMonitoringEnabled: true, fetch: vi.fn() })
const app = reactive({
  sidebarScrollTop: 0,
  publicSettingsLoaded: true,
  cachedPublicSettings: {
    available_channels_enabled: true,
    channel_monitor_enabled: true
  }
})

vi.mock('@/stores/app', () => ({ useAppStore: () => app }))
vi.mock('@/stores', () => ({
  useAppStore: () => app,
  useAuthStore: () => auth,
  useOnboardingStore: () => ({}),
  useAdminSettingsStore: () => settings
}))
vi.mock('vue-router', () => ({
  useRoute: () => route,
  useRouter: () => ({})
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/composables/useBatchImageAccess', () => ({
  useBatchImageAccess: () => ({ canUseBatchImage: { value: false }, refreshBatchImageAccess: vi.fn() })
}))
vi.mock('@/components/common/VersionBadge.vue', () => ({ default: { template: '<span />' } }))

enableAutoUnmount(afterEach)

function renderLinks() {
  const wrapper = mount(AppSidebar, { global: { stubs: { RouterLink: RouterLinkStub } } })
  return () => wrapper.findAllComponents(RouterLinkStub).map((link) => link.props('to'))
}

describe('sidebar navigation', () => {
  beforeEach(() => {
    auth.isAdmin = true
    auth.isSimpleMode = true
    route.path = '/admin/channels/monitor'
    settings.opsMonitoringEnabled = true
    app.cachedPublicSettings = { available_channels_enabled: true, channel_monitor_enabled: true }
    vi.stubGlobal('matchMedia', () => ({ matches: false }))
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it.each([true, false])('honors both public switches independently in simple mode (admin=%s)', async (isAdmin) => {
    auth.isAdmin = isAdmin
    const links = renderLinks()
    expect(links()).toContain('/available-channels')
    expect(links()).toContain('/monitor')
    expect(links().includes('/admin/channels/monitor')).toBe(isAdmin)
    expect(links()).not.toContain('/admin/channels/pricing')
    expect(links()).not.toContain('/subscriptions')

    app.cachedPublicSettings.channel_monitor_enabled = false
    await nextTick()
    expect(links()).toContain('/available-channels')
    expect(links()).not.toContain('/monitor')
    expect(links()).not.toContain('/admin/channels/monitor')

    app.cachedPublicSettings = { available_channels_enabled: false, channel_monitor_enabled: true }
    await nextTick()
    expect(links()).not.toContain('/available-channels')
    expect(links()).toContain('/monitor')
    expect(links().includes('/admin/channels/monitor')).toBe(isAdmin)
  })

  it('expands the ops parent without navigating and highlights only the selected page', async () => {
    const wrapper = mount(AppSidebar, { global: { stubs: { RouterLink: RouterLinkStub } } })
    const ops = wrapper.findAll('button').find(button => button.text() === 'nav.ops')!
    const links = () => wrapper.findAllComponents(RouterLinkStub).filter(link => String(link.props('to')).startsWith('/admin/ops'))
    expect(links()).toHaveLength(0)
    await ops.trigger('click')
    expect(links().map(link => link.props('to'))).toEqual(['/admin/ops', '/admin/ops/diagnostics', '/admin/ops/sources'])
    route.path = '/admin/ops/diagnostics'
    await nextTick()
    expect(links().map(link => link.classes().includes('sidebar-link-active'))).toEqual([false, true, false])
    await ops.trigger('click')
    expect(links()).toHaveLength(0)
  })

  it.each([true, false])('groups ops links behind the monitoring switch (simple=%s)', async (simple) => {
    auth.isSimpleMode = simple
    route.path = '/admin/ops/diagnostics'
    const links = renderLinks()
    expect(links()).toContain('/admin/ops')
    expect(links()).toContain('/admin/ops/diagnostics')
    settings.opsMonitoringEnabled = false
    await nextTick()
    expect(links()).not.toContain('/admin/ops')
    expect(links()).not.toContain('/admin/ops/diagnostics')
  })

  it('keeps one copy of each link in the full admin sidebar', () => {
    auth.isSimpleMode = false
    const links = renderLinks()
    for (const path of ['/available-channels', '/monitor', '/admin/channels/monitor', '/admin/channels/pricing']) {
      expect(links().filter((link) => link === path)).toHaveLength(1)
    }
  })
})
