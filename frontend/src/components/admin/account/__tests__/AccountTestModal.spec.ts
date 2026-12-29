import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AccountTestModal from '../AccountTestModal.vue'

const { getAvailableModels, copyToClipboard } = vi.hoisted(() => ({
  getAvailableModels: vi.fn(),
  copyToClipboard: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      getAvailableModels
    }
  }
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const messages: Record<string, string> = {
    'admin.accounts.imagePromptDefault': 'Generate a cute orange cat astronaut sticker on a clean pastel background.'
  }
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string | number>) => {
        if (key === 'admin.accounts.imageReceived' && params?.count) {
          return `received-${params.count}`
        }
        if (key === 'admin.accounts.imagePreviewAlt' && params?.index) {
          return `test-image-${params.index}`
        }
        return messages[key] || key
      }
    })
  }
})

function createStreamResponse(lines: string[]) {
  const encoder = new TextEncoder()
  const chunks = lines.map((line) => encoder.encode(line))
  let index = 0

  return {
    ok: true,
    body: {
      getReader: () => ({
        read: vi.fn().mockImplementation(async () => {
          if (index < chunks.length) {
            return { done: false, value: chunks[index++] }
          }
          return { done: true, value: undefined }
        })
      })
    }
  } as Response
}

function mountModal(account: Record<string, unknown> = {
  id: 42,
  name: 'Gemini Image Test',
  platform: 'gemini',
  type: 'apikey',
  status: 'active'
}) {
  return mount(AccountTestModal, {
    props: {
      show: false,
      account
    } as any,
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Select: { template: '<div class="select-stub"></div>' },
        TextArea: {
          props: ['modelValue'],
          emits: ['update:modelValue'],
          template: '<textarea class="textarea-stub" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />'
        },
        Icon: true
      }
    }
  })
}

describe('AccountTestModal', () => {
  beforeEach(() => {
    getAvailableModels.mockResolvedValue([
      { id: 'gemini-2.0-flash', display_name: 'Gemini 2.0 Flash' },
      { id: 'gemini-2.5-flash-image', display_name: 'Gemini 2.5 Flash Image' },
      { id: 'gemini-3.1-flash-image', display_name: 'Gemini 3.1 Flash Image' }
    ])
    copyToClipboard.mockReset()
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: vi.fn((key: string) => (key === 'auth_token' ? 'test-token' : null)),
        setItem: vi.fn(),
        removeItem: vi.fn(),
        clear: vi.fn()
      },
      configurable: true
    })
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gemini-2.5-flash-image"}\n',
        'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('gemini 图片模型测试会携带提示词并渲染图片预览', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()

    const promptInput = wrapper.find('textarea.textarea-stub')
    expect(promptInput.exists()).toBe(true)
    await promptInput.setValue('draw a tiny orange cat astronaut')

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.startTest'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'gemini-3.1-flash-image',
      prompt: 'draw a tiny orange cat astronaut'
    })

    const preview = wrapper.find('img[alt="test-image-1"]')
    expect(preview.exists()).toBe(true)
    expect(preview.attributes('src')).toBe('data:image/png;base64,QUJD')
  })

  it('grok 账号测试默认选择 Grok 模型', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'grok-4.3', display_name: 'Grok 4.3' },
      { id: 'grok-build-0.1', display_name: 'Grok Build 0.1' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"grok-4.3"}\n',
        'data: {"type":"content","text":"ok"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 13,
      name: 'Grok Account',
      platform: 'grok',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.startTest'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'grok-4.3',
      prompt: '',
      mode: 'text'
    })
  })

  it('只有符合条件的 OpenAI OAuth 账号可以切到探针面板', async () => {
    const account = { id: 42, name: 'OAuth', platform: 'openai', type: 'oauth', status: 'active' }
    const wrapper = mountModal(account)
    await wrapper.setProps({ show: true })
    await flushPromises()
    const state = wrapper.vm as unknown as { testMode: string; openAITestModeOptions: { value: string }[] }
    const modes = () => state.openAITestModeOptions.map(option => option.value)
    expect(modes()).toContain('persistent')
    state.testMode = 'persistent'
    await flushPromises()
    expect(wrapper.text()).toContain('persistentProbe.run')
    expect(wrapper.text()).not.toContain('admin.accounts.startTest')
    expect(global.fetch).not.toHaveBeenCalled()
    for (const changes of [
      { parent_account_id: 3 },
      { extra: { synthetic_ui_test: true } },
      { credentials: { auth_mode: 'personalAccessToken' } },
      { credentials: { openai_auth_mode: 'agent_identity' } },
    ]) {
      await wrapper.setProps({ account: { ...account, ...changes } } as never)
      expect(modes()).not.toContain('persistent')
      expect(state.testMode).toBe('default')
    }
    wrapper.unmount()
  })

  it('OpenAI Compact 探测会携带 compact 测试模式', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-5.4', display_name: 'GPT-5.4' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 42,
      name: 'OpenAI OAuth',
      platform: 'openai',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'compact'
    await (wrapper.vm as any).startTest()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toMatchObject({
      model_id: 'gpt-5.4',
      prompt: '',
      mode: 'compact'
    })
  })

  it('文本账号默认展示自定义输入框，并支持糖果测试预设与自动判题', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-6.3-astra', display_name: 'GPT-6.3 Astra' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gpt-6.3-astra"}\n',
        'data: {"type":"content","text":"21"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 33,
      name: 'OpenAI Relay',
      platform: 'openai',
      type: 'apikey',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    expect(wrapper.find('textarea.textarea-stub').exists()).toBe(true)

    const candyBtn = wrapper.find('[data-test-preset="candy"]')
    expect(candyBtn.exists()).toBe(true)
    await candyBtn.trigger('click')
    await flushPromises()

    const startButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('admin.accounts.startTest'))
    expect(startButton).toBeTruthy()
    await startButton!.trigger('click')
    await flushPromises()
    await flushPromises()

    const [, request] = (global.fetch as any).mock.calls[0]
    const payload = JSON.parse(request.body)
    expect(payload.model_id).toBe('gpt-6.3-astra')
    expect(payload.prompt).toContain('苹果味')
    expect(payload.prompt).toContain('请只输出最终整数答案。')

    const gradeBanner = wrapper.find('[data-testid="candy-grade-result"]')
    expect(gradeBanner.exists()).toBe(true)
    expect(gradeBanner.text()).toContain('admin.accounts.candyResultPassed')
  })

  it('鹈鹕测试预设会将返回的 HTML 渲染在安全沙箱 iframe 中', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'claude-sonnet-4-6', display_name: 'Claude Sonnet 4.6' }
    ])
    const htmlReply = '```html\n<!DOCTYPE html><html><head></head><body><svg><circle cx="10" cy="10" r="5"/></svg></body></html>\n```'
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"claude-sonnet-4-6"}\n',
        `data: ${JSON.stringify({ type: 'content', text: htmlReply })}\n`,
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 18,
      name: 'Claude Account',
      platform: 'anthropic',
      type: 'apikey',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    const pelicanBtn = wrapper.find('[data-test-preset="pelican"]')
    expect(pelicanBtn.exists()).toBe(true)
    await pelicanBtn.trigger('click')
    await flushPromises()

    const startButton = wrapper
      .findAll('button')
      .find((button) => button.text().includes('admin.accounts.startTest'))
    await startButton!.trigger('click')
    await flushPromises()
    await flushPromises()

    const [, request] = (global.fetch as any).mock.calls[0]
    const payload = JSON.parse(request.body)
    expect(payload.prompt).toContain('鹈鹕骑自行车')

    const iframe = wrapper.find('[data-testid="pelican-sandbox-iframe"]')
    expect(iframe.exists()).toBe(true)
    expect(iframe.attributes('sandbox')).toBe('allow-scripts')
    expect(iframe.attributes('referrerpolicy')).toBe('no-referrer')
    expect(iframe.attributes('srcdoc')).toContain('Content-Security-Policy')
    expect(iframe.attributes('srcdoc')).toContain('<svg><circle cx="10" cy="10" r="5"/></svg>')
  })

  it('上游模型列表为空时展示提示，并支持手动输入 OpenAI 图片模型直接测试', async () => {
    getAvailableModels.mockResolvedValue([])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gpt-image-2.6-sunburst"}\n',
        'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mount(AccountTestModal, {
      props: {
        show: false,
        account: {
          id: 99,
          name: 'OpenAI APIKey Passthrough',
          platform: 'openai',
          type: 'apikey',
          status: 'active'
        }
      } as any,
      global: {
        stubs: {
          BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
          TextArea: {
            props: ['modelValue'],
            emits: ['update:modelValue'],
            template: '<textarea class="textarea-stub" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />'
          },
          Icon: true
        }
      }
    })

    await wrapper.setProps({ show: true })
    await flushPromises()

    expect(wrapper.text()).toContain('admin.accounts.emptyTestModelsHint')

    const startButton = wrapper.findAll('button').find((btn) => btn.text().includes('admin.accounts.startTest'))!
    expect(startButton.attributes('disabled')).toBeDefined()

    // 打开模型下拉框并手动输入图片模型 ID
    const triggers = wrapper.findAll('button.select-trigger')
    expect(triggers.length).toBeGreaterThan(0)
    await triggers[0].trigger('click')
    await flushPromises()

    const searchInput = document.body.querySelector<HTMLInputElement>('.select-search-input')
    expect(searchInput).not.toBeNull()
    searchInput!.value = 'gpt-image-2.6-sunburst'
    searchInput!.dispatchEvent(new Event('input'))
    await flushPromises()

    const creatableOption = document.body.querySelector<HTMLElement>('.select-option')
    expect(creatableOption).not.toBeNull()
    creatableOption!.click()
    await flushPromises()

    // 选中 gpt-image-* 后出现生图提示词输入框并解锁开始测试按钮
    const promptInput = wrapper.find('textarea.textarea-stub')
    expect(promptInput.exists()).toBe(true)
    await promptInput.setValue('draw a sunburst poster')
    expect(startButton.attributes('disabled')).toBeUndefined()

    await startButton.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'gpt-image-2.6-sunburst',
      prompt: 'draw a sunburst poster',
      mode: 'default'
    })

    wrapper.unmount()
    document.body.innerHTML = ''
  })
})
