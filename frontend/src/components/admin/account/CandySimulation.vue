<template>
  <BaseDialog :show="true" :title="label('title')" width="extra-wide" @close="emit('close')">
    <div class="space-y-4 text-sm text-gray-800 dark:text-gray-200">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <p>{{ label('intro') }}</p>
        <button class="btn btn-secondary" :disabled="busy" @click="refresh">{{ label('refresh') }}</button>
        <button v-if="data" class="btn btn-secondary text-red-600 dark:text-red-400"
          :disabled="busy || !data.policy.enabled" @click="stop">{{ label('stop') }}</button>
      </div>
      <p v-if="error" role="alert" class="text-red-600 dark:text-red-400">{{ error }}</p>
      <p v-if="notice" role="status" class="text-primary-600 dark:text-primary-400">{{ notice }}</p>
      <fieldset v-if="data && cfg && policy" :disabled="busy" class="min-w-0 space-y-4">
        <div class="flex flex-wrap gap-x-5 gap-y-2 rounded-lg bg-gray-50 p-3 dark:bg-dark-700">
          <strong>{{ label(data.policy.enabled ? 'running' : 'stopped') }} · {{ label('epoch') }} {{ data.policy.epoch }}</strong>
          <strong v-if="data.policy.frozen" class="text-red-500">{{ label('frozen') }} · {{ label(data.policy.frozen) }}</strong>
          <button v-if="data.policy.frozen" class="underline" @click="acknowledge">{{ label('acknowledge') }}</button>
          <span>{{ label('inflight') }} {{ data.ledger.inflight }}</span>
          <span>{{ label('held') }} {{ money(data.ledger.held) }}</span>
          <span>{{ label('cancelled') }} {{ data.ledger.cancelled }}</span>
        </div>
        <div class="flex flex-wrap gap-2">
          <button v-for="key in tabs" :key="key" class="btn" :class="tab === key ? 'btn-primary' : 'btn-secondary'"
            @click="tab = key">{{ label(key) }}</button>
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
          <div v-if="current" class="flex flex-wrap gap-x-4 gap-y-1">
            <strong>r{{ current.revision }} · {{ current.state.wrong === 3 ? label('flag') : label('streak') + ' ' + current.state.wrong + '/3' }}</strong>
            <span>{{ label('nextAt') }} {{ date(current.next_at) }}</span>
            <span>{{ label('passed') }} {{ date(current.state.passed) }}</span>
            <span v-if="current.state.deadline">{{ label('deadline') }} {{ date(current.state.deadline) }}</span>
            <span v-if="current.blocked" class="text-amber-600 dark:text-amber-400">{{ label(current.blocked) }}</span>
          </div>
          <form class="space-y-4" @submit.prevent="save">
            <fieldset :disabled="current?.archived" class="grid grid-cols-1 gap-3 sm:grid-cols-2 md:grid-cols-3">
              <label v-for="field in options" :key="field.key">{{ label(field.key) }}
                <select v-model="cfg[field.key]" class="input mt-1" :name="field.key">
                  <option v-for="val in field.values" :key="val" :value="val">{{ field.key === 'scenario' ? label(val) : val }}</option>
                </select>
              </label>
              <label v-for="field in numbers" :key="field.key">{{ label(field.key) }}
                <input v-model.number="cfg[field.key]" class="input mt-1" :name="field.key" type="number"
                  :min="field.min" :max="field.max" required />
              </label>
              <label>{{ label('estimate') }}<input v-model.number="estimate" class="input mt-1" type="number" min="0.000001" max="10" step="0.000001" required /></label>
              <label>{{ label('limit') }}<input v-model.number="limit" class="input mt-1" type="number" min="0.000001" max="10" step="0.000001" required /></label>
              <label v-if="current" class="flex items-center gap-2">
                <input v-model="cfg.enabled" type="checkbox" :disabled="!data.policy.auto" />{{ label('schedule') }}
              </label>
            </fieldset>
            <p v-if="cfg.first_seconds + cfg.second_seconds + 2 * cfg.timeout >= cfg.window_minutes * 60" class="text-amber-600">{{ label('shortWindow') }}</p>
            <p>{{ label('bounds') }} · {{ label('forecastSim') }} {{ money(Math.ceil(1440 / Math.max(1,cfg.interval_minutes)) * micros(estimate)) }}</p>
            <p v-if="preview" class="break-all rounded-lg bg-gray-50 p-3 dark:bg-dark-700">
              <strong>{{ preview.blocked ? label(preview.blocked) : label('ready') }}</strong>
              · {{ preview.binding }} → {{ preview.mapped }} · {{ preview.version }} · {{ preview.evidence.slice(0, 12) }}
              · {{ label('reserveSim') }} {{ money(preview.reserve) }}
            </p>
            <p v-if="current && !current.archived" class="text-xs">{{ label('reset') }} {{ label('manualHint') }}</p>
            <div class="flex flex-wrap gap-2">
              <button type="button" class="btn btn-secondary" @click="check">{{ label('preview') }}</button>
              <button v-if="!current?.archived" class="btn btn-primary" type="submit">{{ current ? label('save') : label('draft') }}</button>
              <button v-if="current && !current.archived" class="btn btn-secondary" type="button"
                :disabled="!data.policy.manual || dirty || !!current.state.deadline" @click="diagnose">{{ label('diagnostic') }}</button>
              <button v-if="current" class="btn btn-secondary" type="button" @click="showHistory">{{ label('records') }}</button>
              <button v-if="current && !current.archived" class="btn btn-secondary" type="button" @click="archive">{{ label('archive') }}</button>
            </div>
          </form>
        </template>
        <template v-else-if="tab === 'policy'">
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
              <label>{{ label('daily') }}<input v-model.number="daily" class="input mt-1" type="number" min="0" max="10" step="0.000001" required /></label>
              <label>{{ label('routineCap') }}<input v-model.number="routine" class="input mt-1" type="number" min="0" :max="daily" step="0.000001" required /></label>
            </div>
            <p>{{ label('reserve') }} {{ money(micros(daily) - micros(routine)) }}</p>
            <button class="btn btn-primary" type="submit">{{ label('save') }}</button>
          </form>
          <div class="flex flex-wrap gap-4">
            <strong>{{ data.ledger.today }} · UTC+8</strong>
            <span>{{ label('available') }} {{ money(remaining) }}</span>
            <span>{{ label('routineLeft') }} {{ money(routineLeft) }}</span>
          </div>
          <table class="w-full text-left text-xs">
            <thead><tr><th>{{ label('day') }}</th><th>{{ label('settled') }}</th><th>{{ label('held') }}</th><th>{{ label('routine') }}</th></tr></thead>
            <tbody><tr v-for="d in data.ledger.days" :key="d.day">
              <td class="py-2">{{ d.day }}</td><td>{{ money(d.settled) }}</td><td>{{ money(d.pending) }}</td><td>{{ money(d.routine_pending + d.routine_settled) }}</td>
            </tr></tbody>
          </table>
          <details v-if="data.ledger.pending.length">
            <summary>{{ label('pendingBills') }}</summary>
            <p v-for="a in data.ledger.pending" :key="a.id">
              #{{ a.id }} · {{ a.fixture }} · {{ date(a.intent_at) }} · {{ money(a.reserved) }}
              <button v-if="['timeout','dispatch_uncertain'].includes(a.transport_reason)" class="underline" @click="receipt(a.id)">
                {{ label('receipt') }}
              </button>
            </p>
          </details>
        </template>
        <CandySimHistory v-else :data="data" :filter="filter" @filter="filterHistory" @review="review" />
      </fieldset>
    </div>
  </BaseDialog>
  <TotpStepUpDialog :controller="stepUp" />
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { useStepUp, isStepUpCancelled, isStepUpBlocked } from '@/composables/useStepUp'
import { simulationAPI as api, type SimFilter, type SimPolicy, type SimSettings, type SimPlan, type SimEvent, type SimPreview, type Simulation } from '@/api/admin/candySimulation'
import CandySimHistory from './CandySimHistory.vue'
import { useSimLabels, target, money, date } from './candySimFormat'

const emit = defineEmits<{ close: [] }>()
const label = useSimLabels()
const { t } = useI18n()
const stepUp = useStepUp()
const tabs = ['plans', 'policy', 'records'] as const
const tab = ref<typeof tabs[number]>('plans')
const data = ref<Simulation>()
const policy = ref<SimPolicy>()
const cfg = ref<SimSettings>()
const preview = ref<SimPreview>()
const selected = ref(0)
const current = ref<SimPlan>()
const busy = ref(false)
const error = ref('')
const notice = ref('')
const daily = ref(10)
const routine = ref(7)
const limit = ref(0.05)
const estimate = ref(0.03)
const micros = (n: number) => Math.round(n * 1000000)
const today = computed(() => data.value?.ledger.days.find(day => day.day === data.value?.ledger.today))
const remaining = computed(() => Math.max(0, (data.value?.policy.daily_micros ?? 0) - (today.value?.settled ?? 0) - (today.value?.pending ?? 0)))
const routineLeft = computed(() => Math.min(remaining.value, Math.max(0, (data.value?.policy.routine_micros ?? 0) - (today.value?.routine_pending ?? 0) - (today.value?.routine_settled ?? 0))))
const filter = ref<SimFilter>({ plan: 0, revision: 0, event: 0, days: 1, page: 1, purpose: '' })
const options = computed(() => [
  { key: 'fixture', values: ['oauth', 'api-a', 'api-b'] },
  { key: 'group', values: ['main', 'backup'] },
  { key: 'model', values: ['astra', 'luna', 'terra'] },
  { key: 'protocol', values: ['responses', 'chat'] },
  { key: 'effort', values: ['low', 'medium', 'high', 'xhigh'] },
  { key: 'scenario', values: data.value?.scenarios ?? [] }
] as const)
const numbers = [
  { key: 'interval_minutes', min: 1, max: 1440 },
  { key: 'offset', min: 0, max: 1439 },
  { key: 'first_seconds', min: 1, max: 3600 },
  { key: 'second_seconds', min: 1, max: 3600 },
  { key: 'window_minutes', min: 1, max: 60 },
  { key: 'cooldown_minutes', min: 1, max: 1440 },
  { key: 'timeout', min: 1, max: 180 },
  { key: 'output', min: 128, max: 4096 }
] as const

const settings = computed(() => ({ ...cfg.value!, estimate_micros: micros(estimate.value), limit: micros(limit.value) }))
const dirty = computed(() => JSON.stringify(settings.value) !== JSON.stringify(current.value?.settings))
watch(settings, () => { preview.value = undefined }, { deep: true })

function select(id: number) {
  selected.value = id
  current.value = data.value?.plans.find(p => p.id === id)
  const s = current.value?.settings ?? data.value!.defaults
  cfg.value = { ...s }
  limit.value = s.limit / 1000000
  estimate.value = s.estimate_micros / 1000000
  preview.value = undefined
}

async function load(id = selected.value) {
  data.value = await api.view(filter.value)
  const p = data.value.policy
  policy.value = { revision: p.revision, daily_micros: p.daily_micros, routine_micros: p.routine_micros,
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
    if (isStepUpCancelled(err)) return
    const status = (err as { status?: number }).status
    error.value = isStepUpBlocked(err) ? t('stepUp.notEnabled') : label(status === 409 ? 'conflictSim' : status === 400 ? 'invalidSim' : 'error')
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
    await stepUp.run(() => api.policy(input))
    await load()
    notice.value = label('saved')
  })
}
function stop() {
  const revision = data.value!.policy.revision
  return run(async () => {
    await stepUp.run(() => api.stop(revision))
    await load()
    notice.value = label('stopped')
  })
}
function acknowledge() {
  const revision = data.value!.policy.revision
  return run(async () => {
    await stepUp.run(() => api.acknowledge(revision))
    await load()
  })
}
function receipt(id: number) {
  return run(async () => {
    await stepUp.run(() => api.receipt(id))
    await load()
  })
}
function check() {
  return run(async () => { preview.value = await api.preview(settings.value) })
}
function save() {
  return run(async () => {
    const input = settings.value
    preview.value = await api.preview(input)
    if (input.enabled && preview.value.blocked) return
    const saved = await stepUp.run(() => api.plan(input, current.value))
    await load(saved.id)
    notice.value = label('saved')
  })
}
function archive() {
  if (!current.value || !window.confirm(label('archiveConfirm'))) return
  return run(async () => {
    await stepUp.run(() => api.plan(current.value!.settings, current.value, true))
    await load(0)
  })
}
function diagnose() {
  const plan = current.value!
  const key = crypto.randomUUID()
  return run(async () => {
    const result = await stepUp.run(() => api.diagnose(plan, key))
    notice.value = label('queued') + ' #' + result.id
  })
}
function filterHistory(value: SimFilter) {
  return run(async () => {
    const updated = await api.view(value)
    data.value = updated
    filter.value = value
  })
}
function showHistory() {
  tab.value = 'records'
  return filterHistory({ ...filter.value, plan: selected.value, revision: current.value!.revision, event: 0, page: 1, purpose: '' })
}
function review(event: SimEvent, value: string) {
  return run(async () => {
    await stepUp.run(() => api.review(event, value))
    data.value = await api.view(filter.value)
  })
}
onMounted(refresh)
</script>
