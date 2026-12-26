import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { expect, it, vi } from 'vitest'
import opsDiagnosticsEn from '@/i18n/locales/en/opsDiagnostics'
import opsDiagnostics from '@/i18n/locales/zh/opsDiagnostics'
import OpsAccessSources from '../OpsAccessSources.vue'

const fetchView = vi.hoisted(() => vi.fn())
vi.mock('@/api/admin/opsDiagnostics', () => ({ getDiagnostics: fetchView }))

function makeI18n(locale: 'zh' | 'en' = 'zh') {
  return createI18n({
    legacy: false,
    locale,
    messages: {
      zh: { opsDiagnostics },
      en: { opsDiagnostics: opsDiagnosticsEn }
    }
  })
}

it('isolates targeted queries and filters network groups without exposing raw IPs', async () => {
  fetchView.mockClear()
  const group = {
    first: 10, last: 100, source: 'verified', country: 'CN', province: '浙江',
    host: 'ai.example', cdn: 'dooki', peer_country: 'JP', exit: 'abc123', kind: 'education',
    isp: 'CERNET', version: 4, automation: false, requests: 2, non_200: 0, slow: 1, metrics: {}, size: '>10MB'
  }
  fetchView.mockResolvedValue({
    start: 10,
    end: 100,
    data: {
      switches: 0,
      groups: [group, { ...group, isp: 'ProbeNetwork', automation: true }]
    }
  })
  const wrapper = mount(OpsAccessSources, {
    props: { initialUser: '28' },
    global: { plugins: [makeI18n()] }
  })
  await flushPromises()
  expect(fetchView).toHaveBeenCalledWith('user-sources', { user_id: '28', time_range: '24h' }, expect.anything())
  expect(wrapper.text()).toContain('CERNET')
  expect(wrapper.text()).not.toContain('ProbeNetwork')
  await wrapper.get('input[type=search]').setValue('London')
  expect(wrapper.text()).toContain(opsDiagnostics.empty)
  await wrapper.get('input[inputmode=numeric]').setValue('-1')
  await wrapper.get('form').trigger('submit')
  expect(fetchView).toHaveBeenCalledTimes(1)
  expect(wrapper.text()).toContain(opsDiagnostics.invalidLink)
  wrapper.unmount()
})

it('keeps totals, charts and details aligned with the large and verified filters', async () => {
  fetchView.mockReset()
  const group = {
    first: 10, last: 100, country: 'CN', province: '浙江', city: '杭州', isp: 'CERNET',
    host: 'ai.example', cdn: 'dooki', source: 'verified', peer_country: 'JP', kind: 'education',
    automation: false, requests: 9, non_200: 1, slow: 2, metrics: { read: { n: 8, p50: 2500, p95: 33000 } },
    size: '>10MB'
  }
  fetchView.mockResolvedValue({
    start: 10,
    end: 100,
    until: 100,
    data: {
      groups: [
        group,
        { ...group, cdn: 'cloudflare', source: 'unknown', size: '1-5MB', requests: 12 }
      ]
    }
  })
  const wrapper = mount(OpsAccessSources, {
    global: { plugins: [makeI18n()] }
  })
  await flushPromises()
  expect(wrapper.get('dl').text()).toContain('21')
  await wrapper.get('button.filter-chip').trigger('click')
  expect(wrapper.get('dl').text()).toContain('25%')
  expect(wrapper.get('.distribution').text()).not.toContain('Cloudflare')
  expect(wrapper.findAll('tbody')).toHaveLength(1)
  await wrapper.get('button.expand').trigger('click')
  expect(wrapper.get('.detail').text()).toContain('JP')
  await wrapper.get('.filters .action').trigger('click')
  expect(wrapper.find('.detail').exists()).toBe(false)
  expect(wrapper.findAll('tbody')).toHaveLength(2)
  expect(wrapper.findAll('.source')).toHaveLength(1)
  expect(wrapper.get('.source').text()).toBe('无法确认')
  await wrapper.get('select[aria-label="IP 来源"]').setValue('verified')
  expect(wrapper.get('.distribution').text()).not.toContain('Cloudflare')
  expect(wrapper.findAll('tbody')).toHaveLength(1)
  wrapper.unmount()
})

it('filters site-wide source groups by category on the client without adding backend params', async () => {
  fetchView.mockReset()
  const base = {
    first: 10, last: 100, country: 'CN', province: '上海', city: '上海',
    host: 'site.example', cdn: 'cloudflare', source: 'verified', peer_country: 'SG',
    kind: 'carrier', version: 4, asn: 4134, automation: false, requests: 5, non_200: 0, slow: 0,
    received: 2048, sent: 4096, metrics: {}, size: '0-1MB'
  }
  fetchView.mockResolvedValue({
    start: 10,
    end: 100,
    until: 100,
    data: {
      groups: [
        { ...base, isp: 'AiISP', category: 'ai' },
        { ...base, isp: 'UserISP', category: 'user' },
        { ...base, isp: 'AdminISP', category: 'admin' },
        { ...base, isp: 'SystemISP', category: 'system', automation: true },
        { ...base, isp: 'LegacyResponsesISP', automation: false }
      ]
    }
  })
  const wrapper = mount(OpsAccessSources, {
    global: { plugins: [makeI18n()] }
  })
  await flushPromises()

  // 默认仅展示业务流量（AI + 用户 + 存量 Responses 非自动化），已知来源不打确认标签
  expect(fetchView).toHaveBeenCalledTimes(1)
  expect(fetchView).toHaveBeenCalledWith('sources', { time_range: '24h' }, expect.anything())
  expect(wrapper.text()).toContain('AiISP')
  expect(wrapper.text()).toContain('UserISP')
  expect(wrapper.text()).toContain('LegacyResponsesISP')
  expect(wrapper.text()).not.toContain('AdminISP')
  expect(wrapper.text()).not.toContain('SystemISP')
  expect(wrapper.findAll('.source')).toHaveLength(0)

  // 切换到“管理操作”
  await wrapper.findAll('.traffic-pill').find(b => b.text() === opsDiagnostics.sources.categoryAdmin)!.trigger('click')
  expect(wrapper.text()).toContain('AdminISP')
  expect(wrapper.text()).not.toContain('AiISP')
  expect(fetchView).toHaveBeenCalledTimes(1)

  // 切换到“系统与探测”
  await wrapper.findAll('.traffic-pill').find(b => b.text() === opsDiagnostics.sources.categorySystem)!.trigger('click')
  expect(wrapper.text()).toContain('SystemISP')
  expect(wrapper.text()).not.toContain('AdminISP')

  // 切换到“全部”
  await wrapper.findAll('.traffic-pill').find(b => b.text() === opsDiagnostics.sources.categoryAll)!.trigger('click')
  expect(wrapper.findAll('tbody')).toHaveLength(5)
  wrapper.unmount()
})

it('keeps the selected endpoint when opening raw logs and resets pagination on filter change', async () => {
  fetchView.mockReset()
  const hosts = ['ai.example', 'api.example']
  const sample = { id: 2, at: 100, host: 'ai.example', cdn: 'dooki', client_ip: '192.0.2.2', status: 200 }
  fetchView.mockImplementation(async (view, params) => {
    if (view === 'sources') return { hosts, until: 120, data: { groups: [] } }
    const entries = params.host === 'ai.example'
      ? [params.before ? { ...sample, id: 1, client_ip: '192.0.2.1' } : sample]
      : []
    return {
      hosts,
      start: 20,
      end: 120,
      until: params.before ? 420 : 120,
      partial: true,
      data: {
        entries,
        next: params.before ? undefined : '0123456789abcdef0123456789abcdef.2'
      }
    }
  })
  const wrapper = mount(OpsAccessSources, {
    global: { plugins: [makeI18n()] }
  })
  await flushPromises()
  const host = wrapper.get('select[aria-label="API 端点"]')
  await host.setValue('ai.example')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('sources', { time_range: '24h', host: 'ai.example' }, expect.anything())
  await wrapper.findAll('button').find(b => b.text() === '60d')!.trigger('click')
  await flushPromises()
  await wrapper.findAll('.view-tab')[1].trigger('click')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('access-log', {
    host: 'ai.example', time_range: '24h', traffic: 'business'
  }, expect.anything())
  expect(wrapper.text()).toContain('192.0.2.2')
  await wrapper.findAll('button').find(b => b.text() === '加载更多')!.trigger('click')
  await flushPromises()
  expect(wrapper.text()).toContain('192.0.2.1')
  expect(wrapper.text()).toContain('仅部分覆盖')
  expect(fetchView).toHaveBeenLastCalledWith('access-log', {
    host: 'ai.example',
    traffic: 'business',
    before: '0123456789abcdef0123456789abcdef.2',
    start_time: '1970-01-01T00:00:20.000Z',
    end_time: '1970-01-01T00:02:00.000Z'
  }, expect.anything())
  await host.setValue('api.example')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('access-log', {
    host: 'api.example', time_range: '24h', traffic: 'business'
  }, expect.anything())
  expect(wrapper.text()).not.toContain('192.0.2.')
  fetchView.mockRejectedValueOnce({ status: 409 })
  await wrapper.findAll('button').find(b => b.text() === '加载更多')!.trigger('click')
  await flushPromises()
  expect(wrapper.text()).toContain(opsDiagnostics.sources.cursorExpired)
  expect(wrapper.text()).not.toContain('加载更多')
  await wrapper.findAll('.view-tab')[0].trigger('click')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('sources', { host: 'api.example', time_range: '60d' }, expect.anything())
  wrapper.unmount()
})

it('supports full-site access-log filtering, validation, summary stats and IP/user drill-down', async () => {
  fetchView.mockReset()
  const nowSec = Math.floor(Date.now() / 1000)
  fetchView.mockImplementation(async (view, params) => {
    if (view === 'sources') return { hosts: ['api.example'], until: nowSec, data: { groups: [] } }
    if (params.ip === '198.51.100.9') {
      return {
        hosts: ['api.example'],
        start: nowSec - 3600,
        end: nowSec,
        until: nowSec,
        partial: false,
        outside: false,
        data: {
          total: 12,
          unique_ips: 1,
          unique_users: 2,
          can_view_users: true,
          entries: [
            {
              id: 21,
              at: nowSec - 10,
              host: 'api.example',
              cdn: 'cloudflare',
              client_ip: '198.51.100.9',
              country: 'CN',
              province: '浙江',
              city: '杭州',
              isp: 'CERNET',
              asn: 4538,
              category: 'ai',
              automation: false,
              method: 'POST',
              path: '/v1/responses',
              user_id: '28',
              size: '1-5MB',
              status: 200,
              duration_ms: 1450,
              received: 1572864,
              sent: 8192,
              read_ms: 320,
              visible_ms: 1100
            }
          ]
        }
      }
    }
    if (params.user_id === '28') {
      return {
        hosts: ['api.example'],
        start: nowSec - 3600,
        end: nowSec,
        until: nowSec,
        partial: false,
        outside: false,
        data: {
          total: 35,
          unique_ips: 3,
          unique_users: 1,
          can_view_users: true,
          entries: [
            {
              id: 31,
              at: nowSec - 5,
              host: 'api.example',
              cdn: 'dooki',
              client_ip: '203.0.113.7',
              country: 'US',
              province: 'CA',
              city: 'San Jose',
              isp: 'ExampleNet',
              asn: 64512,
              category: 'user',
              automation: false,
              method: 'GET',
              path: '/api/v1/users/:id/profile',
              user_id: '28',
              size: '0',
              status: 200,
              duration_ms: 42,
              received: 0,
              sent: 2048,
              read_ms: null,
              visible_ms: null
            }
          ]
        }
      }
    }
    return {
      hosts: ['api.example'],
      start: nowSec - 3600,
      end: nowSec,
      until: nowSec,
      partial: false,
      outside: false,
      data: {
        total: 1280,
        unique_ips: 48,
        unique_users: 19,
        can_view_users: true,
        entries: [
          {
            id: 11,
            at: nowSec - 20,
            host: 'api.example',
            cdn: 'cloudflare',
            client_ip: '198.51.100.9',
            country: 'CN',
            province: '浙江',
            city: '杭州',
            isp: 'CERNET',
            asn: 4538,
            category: 'ai',
            automation: false,
            method: 'POST',
            path: '/v1/responses',
            user_id: '28',
            size: '1-5MB',
            status: 200,
            duration_ms: 1450,
            received: 1572864,
            sent: 8192,
            read_ms: 320,
            visible_ms: 1100
          },
          {
            id: 12,
            at: nowSec - 30,
            host: 'api.example',
            cdn: 'direct',
            client_ip: '198.51.100.10',
            country: 'JP',
            province: 'Tokyo',
            city: '',
            isp: 'NTT',
            asn: 2914,
            category: 'user',
            automation: false,
            method: 'GET',
            path: '/api/v1/usage/:id',
            user_id: null,
            size: '0',
            status: 429,
            duration_ms: 18,
            received: 128,
            sent: 512,
            read_ms: null,
            visible_ms: null
          }
        ]
      }
    }
  })

  const wrapper = mount(OpsAccessSources, {
    global: { plugins: [makeI18n()] }
  })
  await flushPromises()
  await wrapper.findAll('.view-tab')[1].trigger('click')
  await flushPromises()

  // 全量汇总与行字段展示（包含方法、路径、耗时、流量、Responses 专项计时）
  expect(wrapper.text()).toContain('1,280')
  expect(wrapper.text()).toContain('48')
  expect(wrapper.text()).toContain('19')
  expect(wrapper.text()).toContain('POST')
  expect(wrapper.text()).toContain('/v1/responses')
  expect(wrapper.text()).toContain('#28')
  expect(wrapper.text()).toContain('1.45 s')
  expect(wrapper.text()).toContain('收包 0.32s · 首输出 1.10s')

  // 点击 IP 切换查看关联账号与请求
  const ipBtn = wrapper.findAll('button.drill-link').find(b => b.text() === '198.51.100.9')!
  await ipBtn.trigger('click')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('access-log', {
    time_range: '24h',
    traffic: 'business',
    ip: '198.51.100.9'
  }, expect.anything())
  expect(wrapper.text()).toContain('正在查看 IP 198.51.100.9 的全站访问')
  expect(wrapper.text()).toContain('关联 2 位已认证用户')

  // 点击该 IP 结果中的关联用户 ID 切换查看该用户全部出口
  const userBtn = wrapper.findAll('button.drill-link').find(b => b.text() === '#28')!
  await userBtn.trigger('click')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('access-log', {
    time_range: '24h',
    traffic: 'business',
    user_id: '28'
  }, expect.anything())
  expect(wrapper.text()).toContain('正在查看用户 #28 的全站访问与出口')
  expect(wrapper.text()).toContain('经过 3 个独立出口 IP')

  // 退出聚焦
  await wrapper.findAll('button').find(b => b.text() === opsDiagnostics.sources.exitFocus)!.trigger('click')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('access-log', {
    time_range: '24h',
    traffic: 'business'
  }, expect.anything())

  // 表单前端格式校验：非法路径、状态码、用户 ID 与 ASN 不触发请求
  const callsBeforeInvalid = fetchView.mock.calls.length
  await wrapper.findAll('button').find(b => b.text() === opsDiagnostics.sources.moreFilters)!.trigger('click')
  await wrapper.get('#access-log-path').setValue('v1/responses')
  await wrapper.get('#access-log-status').setValue('999')
  await wrapper.get('#access-log-user').setValue('0')
  await wrapper.get('#access-log-asn').setValue('AS-invalid')
  await wrapper.get('form').trigger('submit')
  expect(fetchView).toHaveBeenCalledTimes(callsBeforeInvalid)
  expect(wrapper.text()).toContain(opsDiagnostics.sources.invalidPath)
  expect(wrapper.text()).toContain(opsDiagnostics.sources.invalidStatus)
  expect(wrapper.text()).toContain(opsDiagnostics.sources.invalidUserId)
  expect(wrapper.text()).toContain(opsDiagnostics.sources.invalidAsn)

  // 提交合法组合筛选（含 AS 前缀规范化与状态码小写化）
  await wrapper.get('#access-log-path').setValue('/api/v1/users/:id')
  await wrapper.get('#access-log-status').setValue('4XX')
  await wrapper.get('#access-log-ip').setValue('198.51.100.9')
  await wrapper.get('#access-log-user').setValue('28')
  await wrapper.get('#access-log-region').setValue('浙江')
  await wrapper.get('#access-log-isp').setValue('CERNET')
  await wrapper.get('#access-log-asn').setValue('AS4538')
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('access-log', {
    time_range: '24h',
    traffic: 'business',
    path: '/api/v1/users/:id',
    status: '4xx',
    ip: '198.51.100.9',
    user_id: '28',
    region: '浙江',
    isp: 'CERNET',
    asn: '4538'
  }, expect.anything())

  // 切换流量分类至 admin
  await wrapper.findAll('.traffic-pill').find(b => b.text() === opsDiagnostics.sources.categoryAdmin)!.trigger('click')
  await flushPromises()
  expect(fetchView).toHaveBeenLastCalledWith('access-log', expect.objectContaining({
    traffic: 'admin'
  }), expect.anything())

  wrapper.unmount()
})

it('hides user filter and user column when can_view_users is false and renders English locale cleanly', async () => {
  fetchView.mockReset()
  fetchView.mockImplementation(async view => {
    if (view === 'sources') return { hosts: ['site.example'], until: 100, data: { groups: [] } }
    return {
      hosts: ['site.example'],
      start: 10,
      end: 100,
      until: 100,
      partial: false,
      outside: true,
      parse_errors: 2,
      data: {
        total: 10,
        unique_ips: 4,
        unique_users: 0,
        can_view_users: false,
        entries: [
          {
            id: 50,
            at: 90,
            host: 'site.example',
            cdn: 'cloudflare',
            client_ip: '203.0.113.50',
            country: 'US',
            province: '',
            city: '',
            isp: 'Cloudflare',
            asn: 13335,
            category: 'system',
            automation: true,
            method: 'GET',
            path: '/health',
            user_id: '99',
            size: '0',
            status: 200,
            duration_ms: 5,
            received: 0,
            sent: 16,
            read_ms: null,
            visible_ms: null
          }
        ]
      }
    }
  })

  const wrapper = mount(OpsAccessSources, {
    global: { plugins: [makeI18n('en')] }
  })
  await flushPromises()
  await wrapper.findAll('.view-tab')[1].trigger('click')
  await flushPromises()

  expect(wrapper.find('#access-log-user').exists()).toBe(false)
  expect(wrapper.text()).not.toContain('#99')
  expect(wrapper.text()).not.toContain(opsDiagnosticsEn.sources.summaryUniqueUsers)
  expect(wrapper.text()).toContain(opsDiagnosticsEn.sources.userAccessRestricted)
  expect(wrapper.text()).toContain(opsDiagnosticsEn.sources.outside)
  expect(wrapper.text()).toContain(opsDiagnosticsEn.stale)
  expect(wrapper.text()).toContain('2 records could not be parsed')
  wrapper.unmount()
})
