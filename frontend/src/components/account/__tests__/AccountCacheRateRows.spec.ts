import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import { afterEach, expect, it, vi } from 'vitest'
import en from '@/i18n/locales/en/admin/accounts'
import zh from '@/i18n/locales/zh/admin/accounts'
import AccountCacheRateRows from '../AccountCacheRateRows.vue'

const sample = { n: 2000, avg_pct: 50, weighted_pct: 1, cache_read_tokens: 1, cache_creation_tokens: 0, input_tokens: 99 }
const empty = { n: 0, avg_pct: null, weighted_pct: null, cache_read_tokens: 0, cache_creation_tokens: 0, input_tokens: 0 }
const cacheRate = { last_60m: sample, today: empty, period: { ...sample, avg_pct: 82.4, weighted_pct: 91.1 } }
const tooltip = () => document.body.querySelector<HTMLElement>('[role="tooltip"]')

function mountRows(variant: 'list' | 'overview' | 'period', locale = 'zh') {
  const i18n = createI18n({ legacy: false, locale, messages: { zh: { admin: zh }, en: { admin: en } } })
  return mount(AccountCacheRateRows, {
    props: { cacheRate, variant, stale: variant === 'list' },
    global: { plugins: [i18n] },
    attachTo: document.body
  })
}

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  expect(tooltip()).toBeNull()
})

it('CacheRate list stacks eight grid cells with weighted rates and describes both windows in one tooltip', async () => {
  vi.stubGlobal('innerWidth', 320)
  const wrapper = mountRows('list')
  try {
    const trigger = wrapper.get('[tabindex="0"]')
    expect(trigger.classes()).toContain('grid-cols-[max-content_max-content_max-content_minmax(max-content,1fr)]')
    expect(Array.from(trigger.element.children, cell => cell.textContent)).toEqual([
      '近60m', '50.0%', '加权 1.0%', 'n=2,000',
      '今日', '未采集', '', ''
    ])
    expect(trigger.element.children[1].className).toContain('amber')
    expect(trigger.element.children[2].lastElementChild?.className).toContain('red')
    expect(trigger.element.children[3].classList.contains('justify-self-end')).toBe(true)
    expect(tooltip()).toBeNull()
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      return this.role === 'tooltip' ? new DOMRect(0, 0, 300, 180) : new DOMRect(290, 20, 20, 30)
    })
    await trigger.trigger('mouseenter')
    await nextTick()
    const tip = tooltip()!
    expect(tip.id).toBe(trigger.attributes('aria-describedby'))
    expect(parseFloat(tip.style.left)).toBeLessThanOrEqual(12)
    expect(tip.textContent).toContain('近 60 分钟窗口')
    expect(tip.textContent).toContain('单请求平均（主）')
    expect(tip.textContent).toContain('50.0%')
    expect(tip.textContent).toContain('Token 加权总缓存率')
    expect(tip.textContent).toContain('1.0%')
    expect(tip.textContent).toContain('有效样本 n=2,000')
    expect(tip.textContent).toContain('1 / 0 / 99')
    expect(tip.textContent).toContain('今日累计窗口')
    expect(tip.textContent).toContain('此窗口暂无有效文本请求')
    expect(tip.textContent).toContain('刷新失败，显示上次结果')
    expect(tip.textContent).not.toContain('n=0')
    await trigger.trigger('focus')
    await trigger.trigger('mouseleave')
    expect(tooltip()).not.toBeNull()
    await trigger.trigger('blur')
    expect(tooltip()).toBeNull()
    await trigger.trigger('focus')
    await trigger.trigger('keydown', { key: 'Escape' })
    expect(tooltip()).toBeNull()
    for (const event of ['scroll', 'resize']) {
      await trigger.trigger('mouseenter')
      expect(tooltip()).not.toBeNull()
      window.dispatchEvent(new Event(event))
      await nextTick()
      expect(tooltip()).toBeNull()
    }
    await trigger.trigger('mouseenter')
  } finally {
    wrapper.unmount()
  }
})

it.each(['list', 'overview', 'period'] as const)('CacheRate %s uses the correct English windows', async variant => {
  const wrapper = mountRows(variant, 'en')
  try {
    const trigger = wrapper.get('[tabindex="0"]')
    await trigger.trigger('mouseenter')
    if (variant === 'list') {
      expect(Array.from(trigger.element.children, cell => cell.textContent)).toEqual([
        'Last 60m', '50.0%', 'Weighted 1.0%', 'n=2,000',
        'Today', 'Not collected', '', ''
      ])
    } else if (variant === 'overview') {
      expect(trigger.text()).toContain('Avg. Cache Rate (60m)')
      expect(trigger.text()).toContain('Avg. Cache Rate Today')
      expect(tooltip()?.textContent).toContain('Today So Far')
      expect(tooltip()?.textContent).not.toContain('Last 30 Days')
    } else {
      expect(trigger.classes()).toContain('grid-cols-[minmax(0,1fr)_max-content_auto]')
      expect(trigger.text()).toContain('82.4%')
      expect(trigger.text()).toContain('(weighted 91.1%)')
      expect(tooltip()?.textContent).toContain('Last 30 Days')
      expect(tooltip()?.textContent).not.toContain('Last 60 Minutes')
      await wrapper.setProps({ cacheRate: { ...cacheRate, period: empty } })
      expect(trigger.classes()).toContain('grid-cols-[minmax(0,1fr)_max-content]')
      expect(trigger.element.children.length).toBe(2)
      expect(trigger.text()).toContain('Not collected')
      expect(trigger.text()).not.toContain('weighted')
    }
    await trigger.trigger('mouseleave')
    expect(tooltip()).toBeNull()
  } finally {
    wrapper.unmount()
  }
})

it('CacheRate only stops Escape while tooltip is open and cleans up when rows empty', async () => {
  const removeListenerSpy = vi.spyOn(window, 'removeEventListener')
  const docEscapes: KeyboardEvent[] = []
  const onDocKeydown = (e: KeyboardEvent) => {
    if (e.key === 'Escape') docEscapes.push(e)
  }
  document.addEventListener('keydown', onDocKeydown)
  const wrapper = mountRows('period', 'en')
  try {
    const trigger = wrapper.get('[tabindex="0"]')
    await trigger.trigger('focus')
    expect(tooltip()).not.toBeNull()

    await trigger.trigger('keydown', { key: 'Escape' })
    expect(tooltip()).toBeNull()
    expect(docEscapes).toHaveLength(0)

    await trigger.trigger('keydown', { key: 'Escape' })
    expect(docEscapes).toHaveLength(1)

    await trigger.trigger('mouseenter')
    expect(tooltip()).not.toBeNull()
    removeListenerSpy.mockClear()
    await wrapper.setProps({ cacheRate: { last_60m: sample, today: empty } })
    await nextTick()
    expect(tooltip()).toBeNull()
    expect(removeListenerSpy).toHaveBeenCalledWith('scroll', expect.any(Function), true)
    expect(removeListenerSpy).toHaveBeenCalledWith('resize', expect.any(Function))
  } finally {
    document.removeEventListener('keydown', onDocKeydown)
    wrapper.unmount()
  }
})
