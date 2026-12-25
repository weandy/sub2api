<template>
  <BaseDialog :show="true" :title="label('title') + ' · ' + account.name + ' #' + account.id" width="extra-wide" @close="emit('close')">
    <div class="space-y-4 text-sm text-gray-800 dark:text-gray-200">
      <div v-if="tab !== 'shadow'" class="flex flex-wrap items-center justify-between gap-2">
        <p>{{ label('intro') }}</p>
        <button class="btn btn-secondary" :disabled="busy" @click="refresh">{{ label('refresh') }}</button>
        <button v-if="data" class="btn btn-secondary text-red-600 dark:text-red-400"
          :disabled="busy || !data.policy.enabled" @click="stop">{{ label('stop') }}</button>
      </div>
      <p v-if="error" role="alert" class="text-red-600 dark:text-red-400">{{ error }}</p>
      <p v-if="notice" role="status" class="text-primary-600 dark:text-primary-400">{{ notice }}</p>
      <fieldset v-if="data && cfg && policy" :disabled="busy" class="min-w-0 space-y-4">
        <div v-if="tab !== 'shadow'" class="flex flex-wrap items-center gap-x-5 gap-y-2 text-xs text-gray-600 dark:text-dark-300">
          <strong>{{ label(data.policy.enabled ? 'running' : 'stopped') }} · {{ label('epoch') }} {{ data.policy.epoch }}</strong>
          <strong v-if="data.policy.frozen" class="text-red-500">{{ label('frozen') }} · {{ label(data.policy.frozen) }}</strong>
          <span>{{ label('inflight') }} {{ data.ledger.inflight }}</span>
          <span>{{ label('held') }} {{ usd(data.ledger.held) }}</span>
          <span>{{ label('cancelled') }} {{ data.ledger.cancelled }}</span>
        </div>
        <section v-if="tab === 'plans' || tab === 'policy'" class="card space-y-3 p-4">
          <h4 class="font-medium">{{ label('todayBudget') }} · {{ data.ledger.today }} UTC+8</h4>
          <dl class="grid grid-cols-2 gap-3 sm:grid-cols-4">
            <div v-for="metric in budgetMetrics" :key="metric.key">
              <dt class="text-xs text-gray-500 dark:text-dark-300">{{ label(metric.key) }}</dt>
              <dd class="mt-1 text-lg font-semibold tabular-nums" :class="metric.color">{{ metric.value }}</dd>
            </div>
          </dl>
          <div class="flex h-2 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-600" aria-hidden="true">
            <div class="bg-primary-500" :style="{ width: budgetShare(today?.settled) }" />
            <div class="bg-amber-500" :style="{ width: budgetShare(today?.pending) }" />
          </div>
          <div class="flex flex-wrap gap-x-4 gap-y-1 text-xs text-gray-600 dark:text-dark-300">
            <span>{{ label('routineLeft') }} {{ usd(routineLeft) }}</span>
            <span>{{ label('measured') }} {{ usd(data.ledger.summary.measured_micros ?? 0) }}</span>
            <span v-if="data.ledger.summary.missing" class="text-amber-600 dark:text-amber-400">
              {{ label('capUsage') }} {{ usd(data.ledger.summary.conservative_micros ?? 0) }}
            </span>
            <span>{{ label('count') }} {{ data.ledger.summary.count }}</span>
            <span>{{ label('average') }} {{ data.ledger.summary.count ? usd(data.ledger.summary.charged / data.ledger.summary.count) : '—' }}</span>
            <span>{{ label('estimateCoverage') }} {{ data.ledger.summary.estimated_count }}/{{ data.ledger.summary.count }}</span>
            <span :class="{ 'text-amber-600 dark:text-amber-400': data.ledger.summary.missing }">{{ label('missing') }} {{ data.ledger.summary.missing }}</span>
          </div>
        </section>
        <div class="tabs grid grid-cols-2 md:grid-cols-4">
          <button v-for="key in tabs" :key="key" class="tab px-2" :class="{ 'tab-active': tab === key }"
            :aria-pressed="tab === key" @click="tab = key; error = notice = ''">{{ label(key) }}</button>
        </div>
        <template v-if="tab === 'plans'">
          <div class="flex gap-2">
            <select v-model="selected" class="input min-w-0 flex-1" :aria-label="label('plans')" @change="select(selected)">
              <option :value="0">{{ label('draft') }}</option>
              <option v-for="p in data.plans" :key="p.id" :value="p.id">
                #{{ p.id }} · {{ target(p.settings) }} · {{ label(p.archived ? 'archived' : p.settings.enabled ? 'running' : 'paused') }}
              </option>
            </select>
            <button class="btn btn-secondary" @click="select(0)">+ {{ label('draft') }}</button>
          </div>
          <section v-if="current?.last" class="card space-y-3 p-4">
            <div class="flex flex-wrap items-center justify-between gap-2 text-xs text-gray-500 dark:text-dark-300">
              <span>{{ label('lastProbe') }} · {{ current.settings.question_version || 'candy-v1' }}</span>
              <time :datetime="current.last.completed_at">{{ date(current.last.completed_at) }}</time>
            </div>
            <dl class="grid gap-3 sm:grid-cols-3">
              <div>
                <dt class="text-xs text-gray-500 dark:text-dark-300">{{ label('requestStatus') }}</dt>
                <dd class="mt-1 font-medium">{{ label(requestStatus) }}</dd>
              </div>
              <div>
                <dt class="text-xs text-gray-500 dark:text-dark-300">{{ label('answerStatus') }}</dt>
                <dd class="mt-1 font-medium" :class="verdictColor">
                  {{ label(current.last.verdict === 'availability' ? 'unknown' : current.last.verdict) }}
                  <span v-if="current.last.answer" class="ml-1 tabular-nums">{{ current.last.answer }}</span>
                </dd>
              </div>
              <div>
                <dt class="text-xs text-gray-500 dark:text-dark-300">{{ label('meterStatus') }}</dt>
                <dd class="mt-1 font-medium" :class="{ 'text-amber-600 dark:text-amber-400': current.missing_streak }">
                  {{ current.last.cost_status ? label(current.last.cost_status) : '—' }}
                  <span v-if="current.missing_streak">{{ current.missing_streak }}/{{ current.settings.missing_limit }}</span>
                </dd>
              </div>
            </dl>
          </section>
          <div v-if="current" class="flex flex-wrap gap-x-4 gap-y-1">
            <strong v-if="isLegacy">{{ label('resaveQuestion') }}</strong>
            <strong v-else-if="current.metering_paused" class="text-amber-600 dark:text-amber-400">{{ label('metering_pause') }}</strong>
            <strong v-else>{{ label(current.settings.identity && current.calibrated ? 'calibrated' : 'needsCalibration') }}</strong>
            <strong>r{{ current.revision }} · {{ current.state.wrong === 3 ? label('flag') : label('streak') + ' ' + current.state.wrong + '/3' }}</strong>
            <span>{{ label('nextAt') }} {{ date(current.next_at) }}</span>
            <span>{{ label('passed') }} {{ date(current.state.passed) }}</span>
            <span v-if="current.state.deadline">{{ label('deadline') }} {{ date(current.state.deadline) }}</span>
            <span v-if="current.blocked && current.blocked !== 'metering_pause'" class="text-amber-600 dark:text-amber-400">{{ label(current.blocked) }}</span>
          </div>
          <form class="space-y-4" @submit.prevent="save">
            <fieldset :disabled="current?.archived" class="grid grid-cols-1 gap-3 sm:grid-cols-2 md:grid-cols-3">
              <label>{{ label('group') }}
                <select v-model="cfg.group" class="input mt-1" name="group" required>
                  <option :value="0" disabled>{{ label('selectGroup') }}</option>
                  <option v-for="id in groups" :key="id" :value="id">#{{ id }} {{ groupName(id) }}</option>
                </select>
              </label>
              <label>{{ label('model') }}
                <input v-model.trim="cfg.model" class="input mt-1" name="model" required maxlength="128" />
              </label>
              <label>{{ label('identity') }}
                <select v-model="cfg.identity" class="input mt-1" name="identity" @change="cfg.binding = ''; cfg.enabled = false">
                  <option value="account">{{ label('followAccount') }}</option>
                  <option v-if="account.type === 'apikey'" value="dedicated">{{ label('dedicated') }}</option>
                </select>
              </label>
              <label v-if="cfg.identity === 'dedicated'">{{ label('binding') }}
                <select v-model="cfg.binding" class="input mt-1" name="binding" required>
                  <option value="">{{ label('noGrant') }}</option>
                  <option v-for="(price, binding) in data.bindings" :key="binding" :value="binding">{{ binding }} · {{ price }}</option>
                </select>
              </label>
              <label v-for="field in options" :key="field.key">{{ label(field.key) }}
                <select v-model="cfg[field.key]" class="input mt-1" :name="field.key">
                  <option v-for="val in field.values" :key="val" :value="val">{{ val }}</option>
                </select>
              </label>
              <label v-for="field in numbers" :key="field.key">{{ label(field.key) }}
                <input v-model.number="cfg[field.key]" class="input mt-1" :name="field.key" type="number"
                  :min="field.min" :max="field.max" required />
              </label>
              <label>{{ label('estimate') }}<input v-model.number="estimate" class="input mt-1" type="number" min="0.000001" max="10" step="0.000001" required /></label>
              <label>{{ label('limit') }}<input v-model.number="limit" name="limit" class="input mt-1" type="number" min="0.000001" max="10" step="0.000001" required /></label>
              <label v-if="current" class="flex items-center gap-2">
                <input v-model="cfg.enabled" type="checkbox" :disabled="!cfg.enabled && scheduleBlocked" />{{ label('schedule') }}
              </label>
            </fieldset>
            <p class="input-hint">{{ label('meterHint') }}</p>
            <p v-if="cfg.jitter_percent > 0" class="text-xs">
              {{ label('jitterRange') }} {{ range.min }}–{{ range.max }} {{ label('jitterHint') }}
            </p>
            <p v-if="cfg.first_seconds + cfg.second_seconds + 2 * cfg.timeout >= cfg.window_minutes * 60" class="text-amber-600">{{ label('shortWindow') }}</p>
            <p>{{ data.defaults.question_version }} · {{ label('bounds') }} · {{ label('forecastSim') }} {{ usd(Math.ceil(1440 / Math.max(1,cfg.interval_minutes)) * micros(estimate)) }}</p>
            <p v-if="preview" class="break-all rounded-lg bg-gray-50 p-3 dark:bg-dark-700">
              <strong>{{ preview.blocked ? label(preview.blocked) : label('ready') }}</strong>
              · {{ preview.mapped || '—' }} · {{ label('route') }} {{ preview.route || '—' }}
              <span v-if="preview.request_id_header" class="block">{{ label('requestHeader') }} {{ preview.request_id_header }}</span>
              <span v-if="preview.verified_account_at" class="block">{{ label('snapshotAt') }} {{ preview.verified_account_at }}</span>
              <span v-if="preview.reserve && (!preview.blocked || preview.blocked === 'limit_exceeded')" class="block">
                {{ label('reserveSim') }} {{ usd(preview.reserve) }} · {{ label('priceVersion') }} {{ preview.version }}
              </span>
              <span v-if="cfg.identity === 'dedicated' && preview.issuer" class="block">
                {{ preview.issuer }} · {{ preview.binding }} · {{ label('until') }} {{ date(preview.until) }}
              </span>
              <span v-if="preview.manual_blocked" class="block text-amber-700 dark:text-amber-300">{{ label(preview.manual_blocked) }}</span>
              <span v-if="preview.evidence" class="block">{{ label('evidence') }} {{ preview.evidence.slice(0, 12) }}</span>
            </p>
            <p v-if="cfg.identity === 'dedicated' && !cfg.binding" class="text-amber-700 dark:text-amber-300">{{ label('grant_missing') }}</p>
            <p v-if="current && !current.settings.identity && !current.archived" class="text-amber-700 dark:text-amber-300">{{ label('legacyPlan') }}</p>
            <p v-if="current && !current.archived" class="text-xs">{{ label('reset') }} {{ label('manualHint') }}</p>
            <div class="flex flex-wrap gap-2">
              <button type="button" class="btn btn-secondary" @click="check">{{ label('preview') }}</button>
              <button v-if="!current?.archived" class="btn btn-primary" type="submit">{{ current ? label('save') : label('draft') }}</button>
              <button v-if="current && !current.archived" class="btn btn-secondary" type="button"
                :disabled="!canDiagnose" @click="diagnose">{{ label('diagnostic') }}</button>
              <button v-if="current && !current.archived && current.evidence" class="btn btn-secondary" type="button" @click="disable('pause')">{{ label('pause') }}</button>
              <button v-if="current" class="btn btn-secondary" type="button" @click="showHistory">{{ label('records') }}</button>
              <button v-if="current && !current.archived" class="btn btn-secondary" type="button" @click="disable('archive')">{{ label('archive') }}</button>
            </div>
          </form>
        </template>
        <template v-else-if="tab === 'policy'">
          <section v-if="data.policy.frozen || data.ledger.incidents?.length" class="space-y-2 rounded-lg border border-amber-500/50 p-3">
            <strong>{{ label('incidents') }}</strong>
            <div v-for="issue in data.ledger.incidents" :key="issue.id" class="break-words border-t border-gray-200 pt-2 dark:border-dark-600">
              <p>#{{ issue.id }} · {{ label(issue.disposition) }} · {{ date(issue.received_at) }}
                <span v-if="issue.resolved_by"> · {{ label('reconciledBy') }} #{{ issue.resolved_by }}</span>
              </p>
              <p v-if="issue.attempt_id">
                {{ label('accountID') }} #{{ issue.account_id }} · {{ issue.binding }} · {{ label(issue.revoked ? 'retired' : 'retireNeeded') }}
                · {{ label('attemptId') }} #{{ issue.attempt_id }} · {{ issue.day }}
              </p>
              <p>{{ label('receiptAmount') }} {{ money(issue.micros) }}
                · {{ label('reserveSim') }} {{ issue.reserved == null ? '—' : money(issue.reserved) }}
                · {{ label('settled') }} {{ issue.actual == null ? '—' : money(issue.actual) }}
              </p>
            </div>
            <template v-if="data.policy.frozen">
              <p>{{ label('unfreezeHint') }}</p>
              <button class="btn btn-secondary" :disabled="!data.can_unfreeze" @click="unfreeze">{{ label('unfreeze') }}</button>
            </template>
          </section>
          <form class="space-y-4" @submit.prevent="savePolicy">
            <p>{{ label('scope') }}</p>
            <div class="flex flex-wrap gap-5">
              <label><input v-model="policy.enabled" type="checkbox" :disabled="!!data.policy.frozen" @change="clearFlags" /> {{ label('enabledSim') }}</label>
              <label><input v-model="policy.auto" type="checkbox" :disabled="!policy.enabled" /> {{ label('auto') }}</label>
              <label><input v-model="policy.manual" type="checkbox" :disabled="!policy.enabled" /> {{ label('manual') }}</label>
            </div>
            <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label>{{ label('concurrency') }}<input v-model.number="policy.concurrency" class="input mt-1" type="number" min="1" max="3" required /></label>
              <label>{{ label('pendingHours') }}<input v-model.number="policy.pending_hours" class="input mt-1" type="number" min="1" max="168" required /></label>
              <label>{{ label('daily') }}<input v-model.number="daily" name="daily" class="input mt-1" type="number" min="0" max="10" step="0.000001" required /></label>
              <label>{{ label('routineCap') }}<input v-model.number="routine" name="routine" class="input mt-1" type="number" min="0" :max="daily" step="0.000001" required /></label>
            </div>
            <p>{{ label('reserve') }} {{ usd(micros(daily) - micros(routine)) }}</p>
            <button class="btn btn-primary" type="submit">{{ label('save') }}</button>
          </form>
          <table v-if="data.ledger.days.length" class="w-full text-left text-xs">
            <thead><tr><th>{{ label('day') }}</th><th>{{ label('settled') }}</th><th>{{ label('held') }}</th><th>{{ label('routine') }}</th></tr></thead>
            <tbody><tr v-for="d in data.ledger.days" :key="d.day">
              <td class="py-2">{{ d.day }}</td><td>{{ usd(d.settled) }}</td><td>{{ usd(d.pending) }}</td><td>{{ usd(d.routine_pending + d.routine_settled) }}</td>
            </tr></tbody>
          </table>
          <details v-if="data.ledger.pending.length">
            <summary>{{ label('pendingBills') }}</summary>
            <p v-for="a in data.ledger.pending" :key="a.id">
              #{{ a.id }} · {{ label('accountID') }} {{ a.account_id }} · {{ date(a.intent_at) }} · {{ usd(a.reserved) }}
            </p>
          </details>
        </template>
        <CandyShadow v-else-if="tab === 'shadow'" :account="account.id" :plans="data.plans" :selected="selected" />
        <CandySimHistory v-else :data="data" :filter="filter" @filter="filterHistory" @review="review" />
      </fieldset>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import type { Account } from '@/types'
import type { SimFilter, SimEvent } from '@/api/admin/candySimulation'
import { probeAPI, type ProbeSettings, type ProbePolicy, type ProbePlan, type Preflight, type ProbeView } from '@/api/admin/candyProbe'
import CandySimHistory from './CandySimHistory.vue'
import CandyShadow from './CandyShadow.vue'
import { useSimLabels, target, money, usd, date } from './candySimFormat'

const emit = defineEmits<{ close: [] }>()
const props = defineProps<{ account: Account }>()
const api = probeAPI(props.account.id)
const groups = computed(() => props.account.group_ids ?? props.account.groups?.map(g => g.id) ?? [])
const groupName = (id: number) => props.account.groups?.find(g => g.id === id)?.name
const label = useSimLabels(true)
const tabs = ['plans', 'policy', 'records', 'shadow'] as const
const tab = ref<typeof tabs[number]>('plans')
const data = ref<ProbeView>()
const policy = ref<ProbePolicy>()
const cfg = ref<ProbeSettings>()
const preview = ref<Preflight>()
const selected = ref(0)
const current = ref<ProbePlan>()
const busy = ref(false)
const error = ref('')
const notice = ref('')
const daily = ref(10)
const routine = ref(7)
const limit = ref(0.5)
const estimate = ref(0.03)
const micros = (n: number) => Math.round(n * 1000000)
const today = computed(() => data.value?.ledger.days.find(day => day.day === data.value?.ledger.today))
const remaining = computed(() => Math.max(0, (data.value?.policy.daily_micros ?? 0) - (today.value?.settled ?? 0) - (today.value?.pending ?? 0)))
const routineLeft = computed(() => Math.min(remaining.value, Math.max(0, (data.value?.policy.routine_micros ?? 0) - (today.value?.routine_pending ?? 0) - (today.value?.routine_settled ?? 0))))
const budgetMetrics = computed(() => {
  const summary = data.value?.ledger.summary
  return [
    { key: 'cap', value: usd(data.value?.policy.daily_micros ?? 0) },
    { key: 'settled', value: usd(today.value?.settled ?? 0), color: 'text-primary-600 dark:text-primary-400' },
    { key: 'available', value: usd(remaining.value), color: remaining.value ? 'text-emerald-600 dark:text-emerald-400' : 'text-amber-600 dark:text-amber-400' },
    { key: 'accountEstimate', value: summary?.estimated_count ? usd(summary.estimated) : '—' }
  ]
})
function budgetShare(amount = 0) {
  const cap = data.value?.policy.daily_micros
  return cap ? Math.min(100, amount / cap * 100) + '%' : '0%'
}
const isLegacy = computed(() => !!current.value && current.value.settings.question_version !== data.value?.defaults.question_version)
const scheduleBlocked = computed(() => !data.value?.policy.auto || !current.value?.settings.identity ||
  !current.value.calibrated || current.value.metering_paused || isLegacy.value ||
  current.value.missing_streak >= (cfg.value?.missing_limit ?? 0))
const requestStatus = computed(() => {
  const last = current.value?.last
  if (!last) return 'unknown'
  if (['correct', 'wrong'].includes(last.verdict) || last.reason === 'ambiguous') return 'requestComplete'
  return last.reason || 'unknown'
})
const verdictColor = computed(() => {
  if (current.value?.last?.verdict === 'correct') return 'text-emerald-600 dark:text-emerald-400'
  if (current.value?.last?.verdict === 'wrong') return 'text-amber-600 dark:text-amber-400'
  return ''
})
const filter = ref<SimFilter>({ question_version: 'candy-v2', plan: 0, revision: 0, event: 0, days: 1, page: 1, purpose: '' })
const options = computed(() => [
  { key: 'protocol', values: props.account.type === 'oauth' ? ['responses'] : ['responses', 'chat'] },
  { key: 'effort', values: ['low', 'medium', 'high', 'xhigh'] }
] as const)
const numbers = [
  { key: 'interval_minutes', min: 1, max: 1440 },
  { key: 'jitter_percent', min: 0, max: 30 },
  { key: 'offset', min: 0, max: 1439 },
  { key: 'first_seconds', min: 1, max: 3600 },
  { key: 'second_seconds', min: 1, max: 3600 },
  { key: 'window_minutes', min: 1, max: 60 },
  { key: 'cooldown_minutes', min: 1, max: 1440 },
  { key: 'missing_limit', min: 2, max: 10 },
  { key: 'timeout', min: 1, max: 180 },
  { key: 'output', min: 128, max: 4096 }
] as const

const settings = computed(() => ({ ...cfg.value!, estimate_micros: micros(estimate.value), limit: micros(limit.value) }))
const range = computed(() => {
  const { interval_minutes: minutes, jitter_percent: percent } = settings.value
  const width = minutes * percent / 100
  return { min: +Math.max(1, minutes - width).toFixed(2), max: +(minutes + width).toFixed(2) }
})
const dirty = computed(() => JSON.stringify(settings.value) !== JSON.stringify(current.value?.settings))
const canDiagnose = computed(() => !!current.value?.evidence && !!current.value.settings.identity && data.value?.policy.manual &&
  !dirty.value && !current.value.state.deadline && !preview.value?.blocked && !preview.value?.manual_blocked && preview.value?.evidence === current.value.evidence)
watch(settings, () => { preview.value = undefined }, { deep: true })

function select(id: number) {
  selected.value = id
  current.value = data.value?.plans.find(p => p.id === id)
  const defaults = data.value!.defaults
  const s = current.value?.settings ?? defaults
  const identity = s.identity || 'account'
  cfg.value = { ...s, question_version: defaults.question_version, missing_limit: s.missing_limit ?? defaults.missing_limit,
    group: s.group || groups.value[0] || 0, identity,
    binding: identity === 'account' ? '' : s.binding, enabled: !!s.identity && !isLegacy.value && s.enabled }
  // Legacy plans use CNY. Start their USD draft from today's defaults.
  const costs = s.identity ? s : defaults
  limit.value = costs.limit / 1000000
  estimate.value = costs.estimate_micros / 1000000
  preview.value = undefined
}

async function readView(params: SimFilter) {
  const result = await api.view(params)
  if (result.policy.currency !== 'USD') {
    data.value = undefined
    throw new Error('currencyMismatch')
  }
  return result
}

async function load(id = selected.value) {
  data.value = await readView(filter.value)
  const p = data.value.policy
  policy.value = { currency: p.currency, revision: p.revision, daily_micros: p.daily_micros, routine_micros: p.routine_micros,
    enabled: p.enabled, manual: p.manual, auto: p.auto, concurrency: p.concurrency, pending_hours: p.pending_hours }
  daily.value = p.daily_micros / 1000000
  routine.value = p.routine_micros / 1000000
  select(id)
}

async function run(action: () => Promise<void>) {
  if (busy.value) return
  busy.value = true
  error.value = notice.value = ''
  try {
    await action()
  } catch (err) {
    if (err instanceof Error && err.message === 'currencyMismatch') {
      error.value = label('currencyMismatch')
      return
    }
    const status = (err as { status?: number }).status
    error.value = label(status === 409 ? 'conflictSim' : status === 400 ? 'invalidSim' : 'error')
  } finally {
    busy.value = false
  }
}

function refresh() { return run(() => load()) }
function clearFlags() {
  if (policy.value && !policy.value.enabled) policy.value.auto = policy.value.manual = false
}
function savePolicy() {
  const input = { ...policy.value!, daily_micros: micros(daily.value), routine_micros: micros(routine.value) }
  return run(async () => {
    await api.policy(input)
    await load()
    notice.value = label('saved')
  })
}
function stop() {
  const revision = data.value!.policy.revision
  return run(async () => {
    await api.stop(revision)
    await load()
    notice.value = label('stopped')
  })
}
function unfreeze() {
  if (!data.value?.can_unfreeze || !window.confirm(label('confirmUnfreeze'))) return
  const revision = data.value.policy.revision
  return run(async () => {
    await api.unfreeze(revision)
    await load()
    notice.value = label('unfrozen')
  })
}
function check() {
  return run(async () => { preview.value = await api.preview(settings.value) })
}
function save() {
  return run(async () => {
    const input = settings.value
    preview.value = await api.preview(input)
    const pre = preview.value
    if (input.enabled && current.value && (current.value.metering_paused || current.value.missing_streak >= input.missing_limit)) {
      error.value = label('metering_pause')
      return
    }
    if (input.enabled && (pre.blocked || !current.value?.calibrated || current.value.evidence !== pre.evidence)) {
      error.value = label('needsCalibration')
      return
    }
    if (input.enabled && !window.confirm(label('confirmSchedule') + ' ' + usd(pre.reserve))) return
    const saved = await api.plan(input, pre.evidence, current.value)
    await load(saved.id)
    notice.value = label('saved')
  })
}
function disable(action: 'archive' | 'pause') {
  if (!current.value || (action === 'archive' && !window.confirm(label('archiveConfirm')))) return
  return run(async () => {
    await api.plan(current.value!.settings, '', current.value, action)
    await load(action === 'archive' ? 0 : selected.value)
  })
}
function diagnose() {
  if (!canDiagnose.value || !window.confirm(label('confirmPaid') + ' ' + usd(preview.value!.reserve))) return
  const plan = current.value!
  const key = crypto.randomUUID()
  return run(async () => {
    const result = await api.diagnose(plan, key)
    await load()
    notice.value = label('queued') + ' #' + result.id
  })
}
function filterHistory(value: SimFilter) {
  return run(async () => {
    const updated = await readView(value)
    data.value = updated
    filter.value = value
  })
}
function showHistory() {
  tab.value = 'records'
  return filterHistory({ ...filter.value, question_version: current.value!.settings.question_version || 'candy-v1', plan: selected.value, revision: current.value!.revision, event: 0, page: 1, purpose: '' })
}
function review(event: SimEvent, value: string) {
  return run(async () => {
    await api.review(event, value)
    data.value = await readView(filter.value)
  })
}
onMounted(refresh)
</script>
