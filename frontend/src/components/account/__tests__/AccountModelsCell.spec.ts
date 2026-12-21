import { describe, it, expect, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import AccountModelsCell from '../AccountModelsCell.vue'
import { classifyModelTone, compareModelsByStrength } from '../accountModelDisplay'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) => {
      if (key === 'admin.accounts.modelsCell.allModels') return 'All models'
      if (key === 'admin.accounts.modelsCell.totalModels') return `${params?.count} models`
      if (key === 'admin.accounts.modelsCell.cacheScopeAll') return 'all'
      if (key === 'admin.accounts.modelsCell.cacheBadge') {
        return `Cache ${params?.multiplier}x · ${params?.scope}`
      }
      if (key === 'admin.accounts.modelsCell.cacheBadgeTooltipAll') {
        return `Cache read ${params?.multiplier}x (all models)`
      }
      if (key === 'admin.accounts.modelsCell.cacheBadgeTooltipModels') {
        return `Cache read ${params?.multiplier}x (${params?.models})`
      }
      return key
    }
  })
}))

describe('accountModelDisplay helpers', () => {
  it('orders models from strongest/newest to older generations and places image models cleanly after text', () => {
    const models = [
      'gpt-5.6-sol',
      'gpt-6-sol',
      'gpt-6.1-sol',
      'gpt-image-2',
      'gpt-6.2-sol',
      'gpt-6-astra',
      'gpt-6.2-astra',
      'gpt-6.3-astra',
      'gpt-image-2.6-sunburst',
      'gpt-image-2.6-flare',
      'gpt-6-luna',
      'gpt-6.1-terra'
    ]
    const sorted = [...models].sort(compareModelsByStrength)
    expect(sorted).toEqual([
      'gpt-6.3-astra',
      'gpt-6.2-astra',
      'gpt-6.2-sol',
      'gpt-6.1-sol',
      'gpt-6.1-terra',
      'gpt-6-astra',
      'gpt-6-sol',
      'gpt-6-luna',
      'gpt-5.6-sol',
      'gpt-image-2.6-sunburst',
      'gpt-image-2.6-flare',
      'gpt-image-2'
    ])
  })

  it('assigns distinct series tones for flagship, mainstream, light, image, and legacy models', () => {
    expect(classifyModelTone('gpt-6.3-astra')).toBe('flagship')
    expect(classifyModelTone('claude-opus-4-6')).toBe('flagship')
    expect(classifyModelTone('gpt-6.2-sol')).toBe('mainstream')
    expect(classifyModelTone('claude-sonnet-5-5')).toBe('mainstream')
    expect(classifyModelTone('gpt-6-luna')).toBe('light')
    expect(classifyModelTone('gpt-6.1-terra')).toBe('light')
    expect(classifyModelTone('deepseek-v4.1-flash-1214')).toBe('light')
    expect(classifyModelTone('gpt-image-2')).toBe('image')
    expect(classifyModelTone('gpt-image-2.6-sunburst')).toBe('image')
    expect(classifyModelTone('gpt-image-2.5-flare')).toBe('image')
    expect(classifyModelTone('gpt-5.6-sol')).toBe('legacy')
    expect(classifyModelTone('gpt-5.6-luna')).toBe('legacy')
  })
})

describe('AccountModelsCell', () => {
  it('renders all-models badge inside tray when model_mapping is empty', () => {
    const wrapper = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: {},
          extra: {}
        }
      }
    })
    expect(wrapper.find('[data-testid="account-models-tray"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="account-models-all"]').text()).toBe('All models')
    expect(wrapper.find('[data-testid="account-models-more"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="account-models-cache-badge"]').exists()).toBe(false)
  })

  it('displays up to 9 models directly (3x3 budget) in descending strength order with series tones', () => {
    const wrapper = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: {
            model_mapping: {
              'gpt-5.6-sol': 'gpt-5.6-sol',
              'gpt-6-sol': 'gpt-6-sol',
              'gpt-6.1-sol': 'gpt-6.1-sol',
              'gpt-6-astra': 'gpt-6-astra',
              'gpt-6.2-sol': 'gpt-6.2-sol',
              'gpt-6.2-astra': 'gpt-6.2-astra',
              'gpt-image-2.6-sunburst': 'gpt-image-2.6-sunburst'
            }
          },
          extra: {}
        }
      }
    })
    const badges = wrapper.findAll('[data-model-tone]')
    expect(badges.map((b) => b.text())).toEqual([
      'gpt-6.2-astra',
      'gpt-6.2-sol',
      'gpt-6.1-sol',
      'gpt-6-astra',
      'gpt-6-sol',
      'gpt-5.6-sol',
      'gpt-image-2.6-sunburst'
    ])
    expect(badges.map((b) => b.attributes('data-model-tone'))).toEqual([
      'flagship',
      'mainstream',
      'mainstream',
      'flagship',
      'mainstream',
      'legacy',
      'image'
    ])
    expect(wrapper.find('[data-testid="account-models-more"]').exists()).toBe(false)
  })

  it('caps at 8 visible + +N overflow button when more than 9 models are configured and opens full popover', async () => {
    const mapping: Record<string, string> = {}
    const names = [
      'gpt-6.3-astra',
      'gpt-6.2-astra',
      'gpt-6.2-sol',
      'gpt-6.1-sol',
      'gpt-6.1-terra',
      'gpt-6-astra',
      'gpt-6-sol',
      'gpt-6-luna',
      'gpt-5.6-sol',
      'gpt-image-2.6-sunburst',
      'gpt-image-2'
    ]
    for (const n of names) mapping[n] = n

    const wrapper = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: { model_mapping: mapping },
          extra: {}
        }
      },
      global: {
        stubs: {
          Teleport: true
        }
      }
    })

    const trayBadges = wrapper.findAll('[data-testid="account-models-tray"] [data-model-tone]')
    expect(trayBadges).toHaveLength(8)
    const moreBtn = wrapper.get('[data-testid="account-models-more"]')
    expect(moreBtn.text()).toBe('+3')
    expect(moreBtn.attributes('title')).toContain('gpt-image-2.6-sunburst')

    await moreBtn.trigger('click')
    const popover = wrapper.get('[data-testid="account-models-popover"]')
    expect(popover.text()).toContain('11 models')
    expect(popover.text()).toContain('gpt-image-2')
  })

  it('shows arrow label and dashed border when a model is remapped', () => {
    const wrapper = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: {
            model_mapping: { 'my-alias': 'gpt-6.3-astra' }
          },
          extra: {}
        }
      }
    })
    const badge = wrapper.get('[data-model-tone="flagship"]')
    expect(badge.text()).toContain('my-alias -> gpt-6.3-astra')
    expect(badge.classes()).toContain('border-dashed')
  })

  it('falls back to extra.allowed_models when credentials.model_mapping is absent', () => {
    const wrapper = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: {},
          extra: {
            allowed_models: ['gpt-5.6-luna', 'gpt-6-luna', 'gpt-6.1-terra']
          }
        }
      }
    })
    const badges = wrapper.findAll('[data-model-tone]')
    expect(badges.map((b) => b.text())).toEqual(['gpt-6.1-terra', 'gpt-6-luna', 'gpt-5.6-luna'])
  })

  it('renders cache read billing multiplier badge inline inside tray', () => {
    const scoped = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: { model_mapping: { 'gpt-6-luna': 'gpt-6-luna' } },
          extra: {
            cache_read_billing_multiplier: 2,
            cache_read_billing_models: ['gpt-6*']
          }
        }
      }
    })
    const scopedBadge = scoped.get('[data-testid="account-models-tray"] [data-testid="account-models-cache-badge"]')
    expect(scopedBadge.text()).toBe('Cache 2x · gpt-6*')
    expect(scopedBadge.attributes('title')).toBe('Cache read 2x (gpt-6*)')

    const defaultOne = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: {},
          extra: {
            cache_read_billing_multiplier: 1
          }
        }
      }
    })
    expect(defaultOne.find('[data-testid="account-models-cache-badge"]').exists()).toBe(false)
  })
})
