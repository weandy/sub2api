import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import ErrorRequestInsights from '../ErrorRequestInsights.vue'
import type { OpsUsageInsights } from '@/api/admin/ops'

vi.mock('vue-chartjs', () => ({
  Doughnut: { props: ['data'], template: '<div class="chart-stub">{{ data.datasets[0].data.join(",") }}</div>' },
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, values?: Record<string, string>) =>
      values ? `${key} ${Object.values(values).join(' ')}` : key,
  }),
}))

const insights: OpsUsageInsights = {
  raw_total: 5,
  by_error_type: [{ kind: 'value', key: 'api_error', label: 'api_error', count: 5 }],
  by_account: [
    { kind: 'value', key: '1', label: 'Same', count: 2 },
    { kind: 'value', key: '2', label: 'Same', count: 2 },
    { kind: 'unassigned', key: '', label: '', count: 1 },
  ],
  by_group: [{ kind: 'unassigned', key: '', label: '', count: 5 }],
  by_model: [
    { kind: 'value', key: 'other', label: 'other', count: 3 },
    { kind: 'unknown', key: '', label: '', count: 1 },
    { kind: 'other', key: '', label: '', count: 1 },
  ],
}

function mountInsights(visibleTotal = 0) {
  return mount(ErrorRequestInsights, {
    props: { insights, loading: false, failed: false, visibleTotal },
    global: {
      stubs: {
        LoadingSpinner: { template: '<div class="spinner-stub" />' },
      },
    },
  })
}

describe('ErrorRequestInsights', () => {
  it('全隐藏时仍按左圆右表画四个维度并使用原始条数计算占比', () => {
    const wrapper = mountInsights(0)
    expect(wrapper.findAll('.chart-stub').map(chart => chart.text())).toEqual(['5', '2,2,1', '5', '3,1,1'])
    expect(wrapper.findAll('table')).toHaveLength(4)
    expect(wrapper.text()).toContain('scopeHint')
    expect(wrapper.text()).toContain('Same #1')
    expect(wrapper.text()).toContain('Same #2')
    expect(wrapper.text()).toContain('countShare 2 40.0')
    expect(wrapper.text()).toContain('errorInsights.other')
    wrapper.unmount()
  })

  it('无隐藏降噪时不显示 scopeHint 提示', () => {
    const wrapper = mountInsights(5)
    expect(wrapper.text()).toContain('rawTotal 5')
    expect(wrapper.text()).not.toContain('scopeHint')
    wrapper.unmount()
  })

  it('按加载、失败和空集顺序展示状态，失败可重试', async () => {
    const wrapper = mountInsights(0)
    await wrapper.setProps({ loading: true, failed: true })
    expect(wrapper.text()).toContain('errorInsights.loading')
    expect(wrapper.findAll('.spinner-stub')).toHaveLength(4)
    await wrapper.setProps({ loading: false })
    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('retry')).toEqual([[]])
    await wrapper.setProps({ failed: false, insights: { ...insights, raw_total: 0 } })
    expect(wrapper.text()).toContain('errorInsights.empty')
    expect(wrapper.find('.chart-stub').exists()).toBe(false)
    wrapper.unmount()
  })
})
