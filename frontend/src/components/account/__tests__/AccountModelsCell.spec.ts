import { describe, it, expect, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import AccountModelsCell from '../AccountModelsCell.vue'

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

describe('AccountModelsCell', () => {
  it('renders all-models badge when model_mapping is empty', () => {
    const wrapper = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: {},
          extra: {}
        }
      }
    })
    expect(wrapper.get('[data-testid="account-models-all"]').text()).toBe('All models')
    expect(wrapper.find('[data-testid="account-models-more"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="account-models-cache-badge"]').exists()).toBe(false)
  })

  it('renders single model without +N overflow button', () => {
    const wrapper = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: {
            model_mapping: { 'gpt-6.3-astra': 'gpt-6.3-astra' }
          },
          extra: {}
        }
      }
    })
    expect(wrapper.text()).toContain('gpt-6.3-astra')
    expect(wrapper.find('[data-testid="account-models-all"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="account-models-more"]').exists()).toBe(false)
  })

  it('truncates multiple models with +N button and opens full popover on click', async () => {
    const wrapper = mount(AccountModelsCell, {
      props: {
        maxDisplay: 2,
        account: {
          credentials: {
            model_mapping: {
              'gpt-6.2-sol': 'gpt-6.2-sol',
              'gpt-6.2-astra': 'gpt-6.2-astra',
              'gpt-6.1-sol': 'gpt-6.1-sol',
              'gpt-6-astra': 'gpt-6-astra'
            }
          },
          extra: {}
        }
      },
      global: {
        stubs: {
          Teleport: true
        }
      }
    })

    const moreBtn = wrapper.get('[data-testid="account-models-more"]')
    expect(moreBtn.text()).toBe('+2')
    expect(moreBtn.attributes('title')).toContain('gpt-6.2-sol')
    expect(moreBtn.attributes('title')).toContain('gpt-6-astra')

    await moreBtn.trigger('click')
    const popover = wrapper.get('[data-testid="account-models-popover"]')
    expect(popover.text()).toContain('4 models')
    expect(popover.text()).toContain('gpt-6.2-sol')
    expect(popover.text()).toContain('gpt-6.2-astra')
    expect(popover.text()).toContain('gpt-6.1-sol')
    expect(popover.text()).toContain('gpt-6-astra')
  })

  it('shows arrow label when a model is remapped to another upstream model', () => {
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
    expect(wrapper.text()).toContain('my-alias -> gpt-6.3-astra')
  })

  it('falls back to extra.allowed_models when credentials.model_mapping is absent', () => {
    const wrapper = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: {},
          extra: {
            allowed_models: ['gpt-6-luna', 'gpt-5.6-luna']
          }
        }
      }
    })
    expect(wrapper.text()).toContain('gpt-5.6-luna')
    expect(wrapper.text()).toContain('gpt-6-luna')
  })

  it('renders cache read billing multiplier badge with scoped models or all', () => {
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
    const scopedBadge = scoped.get('[data-testid="account-models-cache-badge"]')
    expect(scopedBadge.text()).toBe('Cache 2x · gpt-6*')
    expect(scopedBadge.attributes('title')).toBe('Cache read 2x (gpt-6*)')

    const globalAll = mount(AccountModelsCell, {
      props: {
        account: {
          credentials: {},
          extra: {
            cache_read_billing_multiplier: 1.5
          }
        }
      }
    })
    expect(globalAll.get('[data-testid="account-models-cache-badge"]').text()).toBe('Cache 1.5x · all')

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
