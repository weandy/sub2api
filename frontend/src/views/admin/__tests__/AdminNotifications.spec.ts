import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'
import { useStepUp } from '@/composables/useStepUp'
import RiskAdminNotifications from '../RiskAdminNotifications.vue'
import NotificationChannelsEditor from '../settings/NotificationChannelsEditor.vue'
import EmailTemplateEditor from '../settings/EmailTemplateEditor.vue'

const { api, settings, showError } = vi.hoisted(() => ({
  api: {
    getChannels: vi.fn(), saveChannels: vi.fn(), testChannel: vi.fn(),
    listOptions: vi.fn(), getSubscription: vi.fn(), saveSubscription: vi.fn(),
  },
  settings: {
    getEmailTemplates: vi.fn(), getEmailTemplate: vi.fn(), previewEmailTemplate: vi.fn(),
    updateEmailTemplate: vi.fn(), restoreOfficialEmailTemplate: vi.fn(),
  },
  showError: vi.fn(),
}))
vi.mock('@/api', () => ({ adminAPI: { notifications: api, settings } }))
vi.mock('@/api/admin', () => ({ adminAPI: { notifications: api } }))
vi.mock('@/stores', () => ({ useAppStore: () => ({ showError, showSuccess: vi.fn() }) }))

const mail = { id: 'ch_1', name: 'Inbox', type: 'email', enabled: true, available: true, reason: '',
  version: 7, source: 'direct', recipients: ['admin@example.invalid'], language: 'zh' }
const chat = { id: 'ch_2', name: 'Team', type: 'telegram', enabled: false, available: false, reason: 'disabled',
  version: 9, token_configured: true, chat_id: '-10002' }
const accepted = { status: 'accepted', accepted: 1, failed: 0, at: '2026-12-13T00:16:00Z' }
const channels = { channels: [mail, chat], ops_available: true, smtp_configured: true,
  token_storage_available: true, last_results: { ch_2: accepted } }
const subscription = { enabled: true, channel_ids: ['ch_1', 'ch_2'], events: ['engine', 'auto_ban'] }
const options = channels.channels.map(({ id, name, type, available, reason }) => ({ id, name, type, available, reason }))
const plugins = (locale = 'zh') => [createI18n({ legacy: false, locale, messages: { zh, en } })]

beforeEach(() => {
  vi.resetAllMocks()
  api.getChannels.mockResolvedValue({ data: channels, etag: '"11"' })
  api.getSubscription.mockResolvedValue({ data: subscription, etag: '"0"' })
  api.saveSubscription.mockImplementation(async data => ({ data, etag: '"1"' }))
  api.listOptions.mockResolvedValue(options)
})

async function openRisk() {
  const stepUp = useStepUp()
  const wrapper = mount(RiskAdminNotifications, { props: { stepUp }, global: { plugins: plugins() } })
  await flushPromises()
  const check = (value: string) => wrapper.get<HTMLInputElement>(`input[value="${value}"]`)
  const preview = () => wrapper.get('[data-test="safe-preview"]').text()
  return { wrapper, check, preview, stepUp }
}

describe('risk subscriptions', () => {
  it('keeps paused IDs reselectable until removal is saved and sends only the three subscription fields', async () => {
    const { wrapper, check, stepUp } = await openRisk()
    expect(api.getChannels).not.toHaveBeenCalled()
    expect(wrapper.text()).not.toMatch(/SMTP|Chat ID|Bot Token|@/)
    expect(wrapper.get('a').attributes('href')).toBe('/admin/settings?tab=email#notification-channels')
    expect(wrapper.get('a').attributes('target')).toBe('_blank')
    expect(wrapper.get('[data-test="channel-count"]').text()).toBe('已选 2 个 · 生效 1 个')
    expect(wrapper.get('[data-state="paused-kept"]').text()).toContain('保留订阅')
    await check('ch_2').setValue(false)
    expect(wrapper.get('[data-state="paused-removed"]').text()).toContain('保存前可重新选回')
    await check('ch_2').setValue(true)
    expect(wrapper.vm.dirty).toBe(false)
    await check('ch_2').setValue(false)
    api.saveSubscription.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' })
    const pending = wrapper.vm.save()
    await flushPromises()
    expect(stepUp.visible.value).toBe(true)
    stepUp.onVerified()
    await pending
    expect(api.saveSubscription).toHaveBeenLastCalledWith({ ...subscription, channel_ids: ['ch_1'] }, '"0"')
    expect(check('ch_2').element.disabled).toBe(true)
    expect(wrapper.vm.dirty).toBe(false)
    wrapper.unmount()
  })

  it('preserves custom event selections, switches to a safe matching sample, and retains a read-only draft when off', async () => {
    const { wrapper, check, preview } = await openRisk()
    await check('engine').setValue(false)
    await check('auto_ban').setValue(false)
    expect(wrapper.vm.canSave).toBe(false)
    expect(wrapper.text()).toContain('至少选择一个通知事件')
    await check('keyword').setValue(true)
    await check('image_safety').setValue(true)
    expect(preview()).toContain('关键词拦截')
    expect(preview()).not.toMatch(/@|98\.56%|示例词/)
    await check('keyword').setValue(false)
    expect(preview()).toContain('图片安全拒绝')
    expect(preview()).not.toMatch(/窗口|98\.56%/)
    await wrapper.get('[data-test="event-preset"]').trigger('click')
    expect(preview()).toContain('用户已自动封禁')
    await wrapper.get('[data-test="event-preset"]').trigger('click')
    expect(check('image_safety').element.checked).toBe(true)
    expect(check('auto_ban').element.checked).toBe(false)
    await wrapper.get('[role="switch"]').trigger('click')
    expect(wrapper.get('#retained-notifications').isVisible()).toBe(false)
    await wrapper.get('button[aria-controls="retained-notifications"]').trigger('click')
    expect(check('ch_1').element.disabled).toBe(true)
    expect(check('image_safety').element.disabled).toBe(true)
    expect(wrapper.text()).toContain('已保留 2 个渠道与 1 项事件')
    await wrapper.vm.save()
    expect(api.saveSubscription).toHaveBeenCalledWith({ ...subscription, enabled: false, events: ['image_safety'] }, '"0"')
    wrapper.unmount()
  })

  it('preserves edits across focus and retry, drops newly unavailable choices, and allows turning off', async () => {
    api.listOptions.mockResolvedValueOnce([...options, { ...options[0], id: 'ch_3' }])
    const { wrapper, check } = await openRisk()
    await check('keyword').setValue(true)
    await check('ch_3').setValue(true)
    api.listOptions.mockRejectedValueOnce(new Error('unsafe detail'))
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
    expect(wrapper.vm.canSave).toBe(false)
    expect(wrapper.text()).not.toContain('unsafe detail')
    await wrapper.vm.save()
    expect(api.saveSubscription).not.toHaveBeenCalled()
    api.listOptions.mockResolvedValueOnce([...options, { ...options[1], id: 'ch_3' }].map(item => ({ ...item, available: false })))
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(check('ch_3').element.checked).toBe(false)
    expect(check('ch_3').element.disabled).toBe(true)
    expect(check('ch_2').element.checked).toBe(true)
    expect(check('keyword').element.checked).toBe(true)
    expect(wrapper.text()).toContain('当前无可用渠道')
    expect(wrapper.text()).not.toContain('请至少选择一个可用渠道')
    await wrapper.get('[role="switch"]').trigger('click')
    expect(wrapper.vm.canSave).toBe(true)
    wrapper.unmount()
  })

  it('does not overwrite an unread subscription or silently retry a version conflict', async () => {
    api.getSubscription.mockRejectedValueOnce({ message: 'unsafe detail' })
    const { wrapper, check } = await openRisk()
    expect(wrapper.vm.canSave).toBe(false)
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    await check('hash').setValue(true)
    api.saveSubscription.mockRejectedValueOnce({ status: 409, message: 'unsafe detail' })
    await wrapper.vm.save()
    expect(wrapper.text()).not.toContain('unsafe detail')
    expect(wrapper.text()).toContain('配置已在其他地方更新')
    expect(check('hash').element.checked).toBe(true)
    expect(wrapper.vm.canSave).toBe(false)
    wrapper.vm.discard()
    await flushPromises()
    expect(check('hash').element.checked).toBe(false)
    wrapper.unmount()
  })
})

describe('system channels', () => {
  async function openEditor() {
    const stepUp = useStepUp()
    const wrapper = mount(NotificationChannelsEditor, {
      props: { stepUp, smtpDirty: true }, global: { plugins: plugins(), stubs: { Select: true } }
    })
    await flushPromises()
    return { wrapper, stepUp }
  }

  it('tests a saved paused channel independently of a dirty email and keeps delivery separate from test status', async () => {
    const { wrapper, stepUp } = await openEditor()
    expect(wrapper.text()).toContain('SMTP 尚有修改未保存')
    expect(wrapper.text()).toContain('群成员都能看到用户 ID')
    const tests = wrapper.findAll<HTMLButtonElement>('[data-test="test-channel"]')
    await wrapper.get('#channel-name-0').setValue('Edited')
    expect(tests[0].element.disabled).toBe(true)
    expect(tests[1].element.disabled).toBe(false)
    api.testChannel.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' }).mockResolvedValueOnce({
      ...accepted, status: 'partial', failed: 1, reason: 'target_rejected'
    })
    await tests[1].trigger('click')
    await flushPromises()
    expect(stepUp.visible.value).toBe(true)
    stepUp.onVerified()
    await flushPromises()
    expect(api.testChannel).toHaveBeenLastCalledWith('ch_2', 9)
    expect(wrapper.get('[data-test="test-result"]').text()).toContain('部分成功')
    expect(wrapper.findAll('[data-test="recent-delivery"]')[1].text()).toContain('渠道已接受')
    api.testChannel.mockRejectedValueOnce({ status: 429, message: 'unsafe detail' })
    await tests[1].trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('请求频繁')
    expect(wrapper.text()).not.toContain('unsafe detail')
    wrapper.unmount()
  })

  it('clears write-only credentials after a failed save and disables the channel when explicitly clearing', async () => {
    const { wrapper } = await openEditor()
    const token = wrapper.get<HTMLInputElement>('#channel-token-1')
    expect(token.element.type).toBe('password')
    expect(token.element.value).toBe('')
    await token.setValue('synthetic-input')
    api.saveChannels.mockRejectedValueOnce({ message: 'synthetic-input' })
    await wrapper.get('[data-test="save-channels"]').trigger('click')
    await flushPromises()
    expect(token.element.value).toBe('')
    expect(wrapper.text()).not.toContain('synthetic-input')
    const bot = wrapper.get('[data-test="channel-ch_2"]')
    await bot.get('[role="switch"]').trigger('click')
    await bot.get('input[type="checkbox"]').setValue(true)
    expect(token.element.disabled).toBe(true)
    expect(bot.get('[role="switch"]').attributes('aria-checked')).toBe('false')
    api.saveChannels.mockResolvedValueOnce({ data: channels, etag: '"12"' })
    await wrapper.get('[data-test="save-channels"]').trigger('click')
    await flushPromises()
    expect(api.saveChannels.mock.lastCall?.[0][1]).toMatchObject({ clear_token: true, enabled: false })
    wrapper.unmount()
  })

  it('keeps email editable without token storage, validates recipients, and restores removed channels', async () => {
    api.getChannels.mockResolvedValueOnce({ data: { ...channels, token_storage_available: false }, etag: '"11"' })
    const { wrapper } = await openEditor()
    expect(wrapper.get<HTMLInputElement>('#channel-token-1').element.disabled).toBe(true)
    await wrapper.get('[data-test="remove-channel"]').trigger('click')
    expect(wrapper.text()).toContain('将移除 1 个渠道')
    await wrapper.get('[data-test="discard-channels"]').trigger('click')
    await wrapper.get('[data-test="add-email"]').trigger('click')
    await wrapper.get('#channel-name-2').setValue('Other')
    await wrapper.get('#channel-recipients-2').setValue('bad\naddress')
    expect(wrapper.get<HTMLButtonElement>('[data-test="save-channels"]').element.disabled).toBe(true)
    await wrapper.get('#channel-recipients-2').setValue('test@example.invalid, test@example.invalid')
    api.saveChannels.mockRejectedValueOnce({ status: 409 })
    await wrapper.get('[data-test="save-channels"]').trigger('click')
    await flushPromises()
    expect(api.saveChannels.mock.calls[0][0][2]).toMatchObject({ language: 'zh', recipients: ['test@example.invalid'] })
    expect(wrapper.text()).toContain('配置已在其他地方更新')
    expect(wrapper.vm.dirty).toBe(true)
    wrapper.unmount()
  })

  it('offers one-click site SMTP email channel setup when empty and appends deduplicated quick emails', async () => {
    api.getChannels.mockResolvedValueOnce({
      data: { channels: [], ops_available: false, smtp_configured: true, token_storage_available: true, last_results: {} },
      etag: '"0"',
    })
    const stepUp = useStepUp()
    const wrapper = mount(NotificationChannelsEditor, {
      props: {
        stepUp,
        smtpDirty: false,
        adminEmail: 'owner@shengqian.de',
        smtpFromEmail: 'noreply@shengqian.de',
      },
      global: { plugins: plugins(), stubs: { Select: true } },
    })
    await flushPromises()
    expect(wrapper.find('[data-test="smtp-quick-setup"]').exists()).toBe(true)
    await wrapper.get('[data-test="quick-add-smtp-email"]').trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('#channel-name-0').element.value).toBe('站点邮件')
    expect(wrapper.get<HTMLInputElement>('#channel-recipients-0').element.value).toBe('owner@shengqian.de')
    expect(wrapper.get('[data-test^="channel-new-"] [role="switch"]').attributes('aria-checked')).toBe('true')
    expect(wrapper.find('[data-test="fill-admin-email"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="fill-smtp-email"]').exists()).toBe(true)
    await wrapper.get('[data-test="fill-smtp-email"]').trigger('click')
    expect(wrapper.get<HTMLInputElement>('#channel-recipients-0').element.value).toBe('owner@shengqian.de, noreply@shengqian.de')
    expect(wrapper.find('[data-test="fill-smtp-email"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('does not prefill placeholder admin emails and hides quick SMTP setup when SMTP is unconfigured', async () => {
    api.getChannels.mockResolvedValueOnce({
      data: { channels: [], ops_available: false, smtp_configured: false, token_storage_available: true, last_results: {} },
      etag: '"0"',
    })
    const stepUp = useStepUp()
    const wrapper = mount(NotificationChannelsEditor, {
      props: { stepUp, smtpDirty: false, adminEmail: 'admin@example.com', smtpFromEmail: 'admin@example.com' },
      global: { plugins: plugins(), stubs: { Select: true } },
    })
    await flushPromises()
    expect(wrapper.find('[data-test="smtp-quick-setup"]').exists()).toBe(false)
    await wrapper.get('[data-test="add-email"]').trigger('click')
    expect(wrapper.get<HTMLInputElement>('#channel-recipients-0').element.value).toBe('')
    expect(wrapper.find('[data-test="fill-admin-email"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="fill-smtp-email"]').exists()).toBe(false)
    wrapper.unmount()
  })
})

describe('admin alert template', () => {
  it('uses server placeholders, separate labels, preview, and step-up for save and restore', async () => {
    const event = 'content_moderation.admin_alert'
    const template = { event, locale: 'en', html: '<p>Sample</p>', subject: 'Alert', placeholders: ['record_id'] }
    settings.getEmailTemplates.mockResolvedValue({ events: [event, 'content_moderation.violation_notice'], locales: ['en'] })
    settings.getEmailTemplate.mockResolvedValue(template)
    settings.previewEmailTemplate.mockResolvedValue(template)
    settings.updateEmailTemplate.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' }).mockResolvedValueOnce(template)
    settings.restoreOfficialEmailTemplate.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' }).mockResolvedValueOnce(template)
    const stepUp = useStepUp()
    const wrapper = mount(EmailTemplateEditor, { props: { stepUp }, global: { plugins: plugins('en') } })
    await flushPromises()
    expect(wrapper.text()).toContain('Admin Risk Alert')
    expect(wrapper.text()).toContain('User Risk Warning')
    expect(wrapper.text()).toContain('{{record_id}}')
    expect(wrapper.text()).not.toContain('{{recipient_email}}')
    expect(settings.previewEmailTemplate).toHaveBeenCalledWith(expect.objectContaining({ event, locale: 'en' }))
    const buttons = wrapper.findAll('button')
    await buttons[2].trigger('click')
    await flushPromises()
    expect(stepUp.visible.value).toBe(true)
    stepUp.onVerified()
    await flushPromises()
    expect(settings.updateEmailTemplate).toHaveBeenCalledTimes(2)
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    await buttons[1].trigger('click')
    await flushPromises()
    confirm.mockRestore()
    expect(stepUp.visible.value).toBe(true)
    stepUp.onVerified()
    await flushPromises()
    expect(settings.restoreOfficialEmailTemplate).toHaveBeenLastCalledWith(event, 'en')
    expect(settings.restoreOfficialEmailTemplate).toHaveBeenCalledTimes(2)
    expect(showError).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
