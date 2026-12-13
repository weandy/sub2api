// Run with node --test after installing the existing frontend dependencies.
const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { createRequire } = require('node:module')
const { resolve } = require('node:path')
const test = require('node:test')
const frontend = createRequire(resolve(__dirname, '../../../frontend/package.json'))
const { JSDOM, VirtualConsole } = frontend('jsdom')
const postcss = frontend('postcss')
const html = readFileSync(resolve(__dirname, 'preview.html'), 'utf8')

function preview(t) {
  const errors = []
  const console = new VirtualConsole()
  console.on('jsdomError', error => errors.push(error.message))
  const { window } = new JSDOM(html, {
    runScripts: 'dangerously',
    virtualConsole: console,
    beforeParse(win) {
      for (const api of ['fetch', 'XMLHttpRequest', 'WebSocket', 'EventSource']) {
        win[api] = function () { errors.push(api) }
      }
      win.navigator.sendBeacon = () => errors.push('sendBeacon')
      for (const dialog of ['confirm', 'alert', 'prompt']) {
        win[dialog] = () => { errors.push(dialog); return false }
      }
    }
  })
  t.after(() => {
    window.close()
    assert.deepEqual(errors, [])
  })
  const get = id => window.document.getElementById(id)
  const change = id => get(id).dispatchEvent(new window.Event('change', { bubbles: true }))
  const press = (key, target = window.document) => target.dispatchEvent(new window.KeyboardEvent('keydown', { key, bubbles: true }))
  return {
    window,
    get,
    change,
    press,
    channel: id => get('channels').querySelector(`input[value="${id}"]`),
    channelCard: id => get('channels').querySelector(`.channel[data-id="${id}"]`),
    eventInput: value => get('events').querySelector(`input[value="${value}"]`),
    selectedEvents: () => [...get('events').querySelectorAll('input:checked')].map(el => el.value)
  }
}

test('risk subscriptions select channel IDs and never edit or copy system destinations', t => {
  const { get, channel, change } = preview(t)
  assert.doesNotMatch(get('rules').textContent, /@|SMTP|收件人|Chat ID|Bot Token|模拟测试/)
  assert.equal(get('channels').querySelectorAll('input:not([type=checkbox])').length, 0)
  channel('ch_2').click()
  get('manage').click()
  assert.ok(get('footer').hidden)
  assert.ok(get('saveSystem').disabled)
  get('mailSource').value = 'direct'
  change('mailSource')
  assert.ok(get('test').disabled)
  get('saveSystem').click()
  assert.match(get('testTarget').textContent, /admin@example.invalid/)
  get('return').click()
  assert.ok(!channel('ch_2').checked)
  get('cancel').click()
  assert.ok(channel('ch_2').checked)
  get('manage').click()
  assert.equal(get('mailSource').value, 'direct')
  assert.ok(get('botOn').checked)
  get('return').click()
  channel('ch_1').click()
  get('save').click()
  get('manage').click()
  assert.ok(get('mailOn').checked)
  assert.equal(get('mailSource').value, 'direct')
})

test('pausing a system channel skips it immediately and keeps the saved subscription intact', t => {
  const { get, channel } = preview(t)
  get('manage').click()
  get('botOn').click()
  get('saveSystem').click()
  get('return').click()
  assert.ok(channel('ch_2').checked)
  assert.ok(get('save').disabled)
  assert.match(get('count').textContent, /值班邮箱/)
  assert.doesNotMatch(get('count').textContent, /值班群/)
  get('manage').click()
  get('mailOn').click()
  get('saveSystem').click()
  get('return').click()
  assert.ok(get('message').hidden)
  assert.match(get('suppressed').textContent, /可用渠道/)
  assert.doesNotMatch(get('rules').textContent, /请至少选择一个可用渠道/)
  get('manage').click()
  get('botOn').click()
  get('saveSystem').click()
  get('return').click()
  assert.match(get('count').textContent, /值班群/)
  assert.doesNotMatch(get('count').textContent, /值班邮箱/)
})

test('channel tests and mail templates are available only under system settings', t => {
  const { get } = preview(t)
  get('manage').click()
  assert.match(get('target').textContent, /站点 SMTP/)
  get('templates').click()
  assert.ok(!get('template').hidden)
  get('returnToEmail').click()
  get('failure').click()
  get('test').click()
  assert.match(get('testStatus').textContent, /部分成功/)
})

test('a new draft selection cannot subscribe to a channel disabled before save', t => {
  const { get, channel } = preview(t)
  channel('ch_2').click()
  get('save').click()
  channel('ch_2').click()
  get('manage').click()
  get('botOn').click()
  get('saveSystem').click()
  get('return').click()
  assert.ok(channel('ch_2').disabled)
  assert.ok(!channel('ch_2').checked)
  assert.ok(get('save').disabled)
})

test('preview keeps matched text in the detail view and separates user mail and admin alerts', t => {
  const { get, change, eventInput } = preview(t)
  // Default events do not include keyword; switching manually to keyword suppresses without leaking.
  get('scenario').value = 'keyword'
  change('scenario')
  assert.ok(get('message').hidden)
  assert.doesNotMatch(get('message').textContent, /示例词|@|98\.56%/)

  // Subscribing to keyword renders safe preview without matched word, email or engine score.
  eventInput('keyword').click()
  assert.ok(!get('message').hidden)
  assert.doesNotMatch(get('message').textContent, /示例词|@|98\.56%/)
  get('inspect').click()
  assert.match(get('text').textContent, /示例词/)
  get('back').click()
  assert.equal(get('text').textContent, '')

  get('preset').click()
  assert.match(get('subject').textContent, /自动封禁/)
  get('scenario').value = 'engine'
  change('scenario')
  assert.ok(get('message').hidden)

  get('enabled').click()
  get('userTab').click()
  assert.ok(get('user').querySelector('[role="switch"], .switch').checked)
  get('adminTab').click()
  assert.ok(!get('enabled').checked)

  // Exhaustive leak guard across all 8 scenarios when all events are subscribed.
  get('enabled').click()
  for (const val of ['engine', 'keyword', 'hash', 'cyber_policy', 'image_safety', 'auto_ban']) {
    if (!eventInput(val).checked) eventInput(val).click()
  }
  const forbiddenRaw = /示例词|电影中这段冲突|概括小说|电影对白|之前提交过|复古海报|上游返回网络安全|@/
  for (const key of ['engine', 'ban', 'observe', 'keyword', 'hash', 'cyber_policy', 'image_safety', 'trusted']) {
    get('scenario').value = key
    change('scenario')
    assert.doesNotMatch(get('message').textContent, forbiddenRaw)
    if (!['engine', 'ban', 'observe'].includes(key)) {
      assert.doesNotMatch(get('message').textContent, /98\.56%/)
    }
  }
})

test('default state, tab copy, dirty indicator dot, unconfigured backup channel and counts', t => {
  const { get, channel, channelCard, selectedEvents } = preview(t)
  assert.equal(get('userTab').textContent.trim(), '拦截与用户通知')
  assert.match(get('adminTab').textContent, /管理员通知/)
  assert.ok(get('enabled').checked)
  assert.deepEqual(selectedEvents(), ['engine', 'auto_ban'])

  // Includes an unconfigured backup channel disabled for new subscriptions.
  assert.ok(channel('ch_3'))
  assert.ok(channel('ch_3').disabled)
  assert.ok(!channel('ch_3').checked)
  assert.equal(channelCard('ch_3').dataset.state, 'ch-unavailable')
  assert.match(channelCard('ch_3').textContent, /未配置/)
  assert.equal(get('channelStats').textContent, '已选 2 个 · 生效 2 个')

  // Dirty indicator dot tracks unsaved draft across tab switches.
  assert.ok(get('adminDirtyDot').hidden)
  assert.ok(get('cancel').disabled)
  channel('ch_2').click()
  assert.equal(get('channelStats').textContent, '已选 1 个 · 保存后生效 1 个')
  assert.ok(!get('adminDirtyDot').hidden)
  assert.ok(!get('cancel').disabled)
  get('userTab').click()
  assert.ok(!get('adminDirtyDot').hidden)
  get('adminTab').click()
  assert.ok(!channel('ch_2').checked)
  get('cancel').click()
  assert.ok(get('adminDirtyDot').hidden)
  assert.ok(channel('ch_2').checked)
})

test('inline unsaved confirmation guards close, Escape and system return without window.confirm', t => {
  const { get, channel, press } = preview(t)

  // Closing with no draft goes directly to home.
  get('close').click()
  assert.ok(!get('home').hidden)
  get('open').click()
  assert.ok(!get('rules').hidden)

  // Dirty risk draft prompts inline confirm on close button and Escape.
  channel('ch_2').click()
  get('closeInline').click()
  assert.ok(get('home').hidden)
  assert.ok(!get('rulesConfirm').hidden)
  get('rulesConfirmKeep').click()
  assert.ok(get('rulesConfirm').hidden)
  assert.ok(!channel('ch_2').checked)

  // First Escape opens confirm, second Escape dismisses confirm and keeps draft.
  press('Escape')
  assert.ok(!get('rulesConfirm').hidden)
  press('Escape')
  assert.ok(get('rulesConfirm').hidden)
  assert.ok(!channel('ch_2').checked)

  // Dirty system draft prompts inline confirm on return & Escape, preserving risk draft on discard.
  get('manage').click()
  get('botOn').click()
  get('return').click()
  assert.ok(!get('target').hidden)
  assert.ok(!get('systemConfirm').hidden)
  get('systemConfirmKeep').click()
  assert.ok(get('systemConfirm').hidden)
  assert.ok(!get('botOn').checked)

  press('Escape')
  assert.ok(!get('systemConfirm').hidden)
  get('systemConfirmDiscard').click()
  assert.ok(!get('rules').hidden)
  assert.ok(get('systemConfirm').hidden)
  assert.ok(!channel('ch_2').checked)
  assert.ok(!get('adminDirtyDot').hidden)

  // Dirty risk draft prompts inline confirm even when closing from the user tab.
  get('userTab').click()
  get('close').click()
  assert.ok(get('home').hidden)
  assert.ok(!get('rulesConfirm').hidden)
  get('rulesConfirmKeep').click()
  assert.ok(get('rulesConfirm').hidden)
  assert.ok(!get('user').hidden)
  get('adminTab').click()

  // Discarding from rules close confirm resets draft and closes to home.
  get('close').click()
  assert.ok(!get('rulesConfirm').hidden)
  get('rulesConfirmDiscard').click()
  assert.ok(!get('home').hidden)
  get('open').click()
  assert.ok(channel('ch_2').checked)
  assert.ok(get('adminDirtyDot').hidden)
})

test('disabled saved channel stays re-checkable before save, locks after save, and guides when zero available', t => {
  const { get, channel, channelCard } = preview(t)
  get('manage').click()
  get('botOn').click()
  get('saveSystem').click()
  get('return').click()

  // Distinct states: ch_1 active, ch_2 paused-kept (amber + reason), ch_3 unavailable.
  assert.equal(channelCard('ch_1').dataset.state, 'ch-active')
  assert.equal(channelCard('ch_2').dataset.state, 'ch-paused-kept')
  assert.match(channelCard('ch_2').textContent, /保留订阅/)
  assert.match(channelCard('ch_2').textContent, /系统已停用/)
  assert.equal(channelCard('ch_3').dataset.state, 'ch-unavailable')
  assert.equal(get('channelStats').textContent, '已选 2 个 · 生效 1 个')

  // Accidental uncheck of a saved disabled channel can be re-checked before saving.
  channel('ch_2').click()
  assert.ok(!channel('ch_2').checked)
  assert.ok(!channel('ch_2').disabled)
  assert.equal(channelCard('ch_2').dataset.state, 'ch-paused-removed')
  assert.match(channelCard('ch_2').textContent, /保存前可重新选回/)

  // Manual refresh keeps current draft intact.
  get('refreshChannels').click()
  assert.ok(!get('refreshStatus').hidden)
  assert.ok(!channel('ch_2').checked)
  assert.ok(!channel('ch_2').disabled)

  // Re-check before saving restores paused-kept state cleanly.
  channel('ch_2').click()
  assert.ok(channel('ch_2').checked)
  assert.equal(channelCard('ch_2').dataset.state, 'ch-paused-kept')
  assert.ok(get('save').disabled)

  // Once saved without ch_2, re-subscribing to disabled ch_2 is forbidden.
  channel('ch_2').click()
  get('save').click()
  assert.ok(channel('ch_2').disabled)
  assert.ok(!channel('ch_2').checked)
  assert.equal(channelCard('ch_2').dataset.state, 'ch-unavailable')

  // Disabling all channels guides recovery or turning off, never asking to check non-existent channels.
  get('manage').click()
  get('mailOn').click()
  get('saveSystem').click()
  get('return').click()
  assert.ok(!get('availability').hidden)
  assert.ok(!get('noChannelActions').hidden)
  assert.ok(get('channelError').hidden)
  assert.match(get('availabilityText').textContent, /无可用渠道/)
  assert.doesNotMatch(get('rules').textContent, /请至少选择一个可用渠道/)
  assert.doesNotMatch(get('saved').textContent, /请至少选择一个可用渠道/)

  // Quick action turns off notifications and allows saving disabled state.
  get('turnOffNotifications').click()
  assert.ok(!get('enabled').checked)
  assert.ok(!get('save').disabled)
  get('save').click()
  assert.match(get('saved').textContent, /风控订阅已保存/)
})

test('system page tests each channel inline, separates delivery from test, and blocks only dirty channels', t => {
  const { get, change } = preview(t)
  get('manage').click()

  // Delivery status is shown separately from simulated test results.
  assert.match(get('mailDelivery').textContent, /渠道已接受/)
  assert.match(get('botDelivery').textContent, /渠道已接受/)
  assert.ok(get('testStatus').hidden)
  assert.ok(get('testStatusBot').hidden)
  assert.ok(get('backupOn').disabled)
  assert.ok(get('testBackup').disabled)

  // Editing only mail channel blocks mail test but allows Telegram test independently.
  get('mailSource').value = 'direct'
  change('mailSource')
  assert.ok(get('test').disabled)
  assert.ok(!get('mailDirtyBadge').hidden)
  assert.ok(!get('testBot').disabled)
  assert.ok(get('botDirtyBadge').hidden)

  get('testBot').click()
  assert.ok(!get('testStatusBot').hidden)
  assert.match(get('testStatusBot').textContent, /模拟测试/)
  assert.match(get('testStatusBot').textContent, /渠道已接受/)

  // Failure simulation affects only simulated tests, not recorded delivery text.
  get('failure').click()
  get('testBot').click()
  assert.match(get('testStatusBot').textContent, /超时/)
  assert.match(get('botDelivery').textContent, /渠道已接受/)

  // Saving updated mail source invalidates old mail delivery version and unblocks mail test.
  get('saveSystem').click()
  assert.match(get('mailDelivery').textContent, /当前配置尚无投递记录/)
  assert.match(get('botDelivery').textContent, /渠道已接受/)
  assert.ok(!get('test').disabled)
  get('test').click()
  assert.match(get('testStatus').textContent, /收件人被拒绝/)

  // Editing only Telegram channel blocks Telegram test while leaving mail test enabled.
  get('botOn').click()
  assert.ok(get('testBot').disabled)
  assert.ok(!get('test').disabled)
  assert.equal(get('botStatePill').textContent, '将停用')
  get('saveSystem').click()
  assert.equal(get('botStatePill').textContent, '已停用')
  assert.match(get('botDelivery').textContent, /尚无投递记录/)
  assert.ok(get('testStatusBot').hidden)
  assert.match(get('testStatus').textContent, /收件人被拒绝/)
})

test('disabled toggle collapses while preserving selections, preset restores custom events, preview auto-matches and layout fits constraints', t => {
  const { get, eventInput, selectedEvents, press, channel } = preview(t)

  // Demo controls are collapsed by default in both views.
  assert.equal(get('demoPanel').open, false)
  assert.equal(get('systemDemoPanel').open, false)

  // Custom event selection auto-matches a safe preview sample without raw text/matched words/scores.
  eventInput('engine').click()
  eventInput('auto_ban').click()
  assert.ok(!get('eventError').hidden)
  assert.match(get('eventErrorText').textContent, /至少选择一个通知事件/)
  assert.ok(get('save').disabled)

  eventInput('keyword').click()
  eventInput('image_safety').click()
  assert.ok(get('eventError').hidden)
  assert.ok(!get('message').hidden)
  assert.match(get('subject').textContent, /关键词拦截/)
  assert.doesNotMatch(get('message').textContent, /示例词|@|98\.56%/)

  eventInput('keyword').click()
  assert.deepEqual(selectedEvents(), ['image_safety'])
  assert.match(get('subject').textContent, /图片安全拒绝/)
  assert.doesNotMatch(get('message').textContent, /复古海报|98\.56%|@/)

  // "仅自动封禁" switches to auto_ban and restores the previous custom selection ['image_safety'].
  get('preset').click()
  assert.deepEqual(selectedEvents(), ['auto_ban'])
  assert.match(get('subject').textContent, /用户已自动封禁/)
  assert.equal(get('preset').textContent, '恢复上次勾选')

  get('preset').click()
  assert.deepEqual(selectedEvents(), ['image_safety'])
  assert.match(get('subject').textContent, /图片安全拒绝/)

  // Turning off master switch collapses body with retained summary, expandable, and restores selections when re-enabled.
  get('enabled').click()
  assert.ok(get('rulesBody').hidden)
  assert.ok(!get('disabledBanner').hidden)
  assert.match(get('disabledSummary').textContent, /已保留 2 个渠道与 1 项事件/)
  get('toggleRetained').click()
  assert.ok(!get('rulesBody').hidden)
  assert.ok(get('rulesBody').classList.contains('muted'))
  assert.match(get('disabledTitle').textContent, /保存后/)
  assert.match(get('channelStats').textContent, /生效 0 个/)
  assert.ok(get('preset').disabled)
  assert.ok(channel('ch_1').disabled)
  assert.ok(eventInput('image_safety').disabled)
  eventInput('image_safety').click()
  channel('ch_1').click()
  assert.ok(channel('ch_1').checked)
  get('enabled').click()
  assert.ok(!get('rulesBody').hidden)
  assert.ok(get('disabledBanner').hidden)
  assert.deepEqual(selectedEvents(), ['image_safety'])

  // Keyboard arrow navigation between enabled tabs works.
  get('adminTab').focus()
  press('ArrowLeft', get('tabs'))
  assert.ok(!get('user').hidden)
  assert.equal(get('userTab').getAttribute('aria-selected'), 'true')
  press('ArrowRight', get('tabs'))
  assert.ok(!get('rules').hidden)
  assert.equal(get('adminTab').getAttribute('aria-selected'), 'true')

  // Single <style>, single <script>, <main> shell compatibility, no vh units, responsive rules and valid PostCSS.
  assert.equal(html.match(/<style>/g)?.length, 1)
  assert.equal(html.match(/<script>/g)?.length, 1)
  assert.equal(html.match(/<main>/g)?.length, 1)
  const styleText = html.split('<style>')[1].split('</style>')[0]
  assert.doesNotMatch(styleText, /\d+(?:d|s|l)?vh\b/i)
  assert.match(styleText, /@media\s*\(max-width:\s*840px\)[\s\S]*#events\s*\{[^}]*repeat\(2/)
  assert.match(styleText, /@media\s*\(max-width:\s*620px\)[\s\S]*#events\s*\{[^}]*minmax\(0,\s*1fr\)/)
  assert.match(styleText, /@media\s*\(max-width:\s*620px\)[\s\S]*#events label\s*\{[^}]*min-height:\s*44px/)
  assert.doesNotThrow(() => postcss.parse(styleText))
})
