<template>
  <BaseDialog :show="true" :title="title + ' · ' + name + ' #' + accountId" width="extra-wide" @close="emit('close')">
    <div class="space-y-4 text-sm text-gray-800 dark:text-gray-200">
      <div class="flex items-center justify-between gap-3">
        <p class="text-gray-500 dark:text-gray-400">{{ label('intro') }}</p>
        <button class="btn btn-secondary shrink-0" :disabled="busy" @click="refresh">{{ label('refresh') }}</button>
      </div>
      <p v-if="error" role="alert" class="text-red-600 dark:text-red-400">{{ error }}</p>
      <p v-if="busy && !overview">{{ label('loading') }}</p>
      <fieldset v-if="overview && settings" :disabled="busy" class="min-w-0 space-y-4">
        <div class="flex flex-wrap gap-2 border-b border-gray-200 pb-3 dark:border-dark-600">
          <button v-for="key in tabs" :key="key" class="btn" :class="tab === key ? 'btn-primary' : 'btn-secondary'"
            :disabled="!current && (key === 'samples' || key === 'history')" @click="switchTab(key)">
            {{ label(key) }}
          </button>
        </div>
        <template v-if="tab !== 'budget'">
          <div v-if="overview.rules.length" class="flex flex-wrap gap-2">
            <select v-model="selected" class="input min-w-0 flex-1" :aria-label="label('model')" @change="selectRule(selected)">
              <option :value="0">{{ label('add') }}</option>
              <option v-for="rule in overview.rules" :key="rule.id" :value="rule.id">
                {{ rule.target.model }} · {{ rule.settings.effort }} · {{ rule.state.wrong }}/3
              </option>
            </select>
            <button class="btn btn-secondary" @click="selectRule(0)">+ {{ label('add') }}</button>
          </div>
          <div v-if="current" class="space-y-1 rounded-xl bg-gray-50 p-3 dark:bg-dark-700">
            <div class="flex flex-wrap justify-between gap-2">
              <strong class="break-all">{{ current.target.model }} → {{ current.target.mapped }}</strong>
              <span>{{ current.target.auth }} · {{ current.target.protocol }} · {{ current.settings.effort }} · {{ current.target.version }} / r{{ current.revision }}</span>
            </div>
            <p :class="{ 'font-semibold text-amber-600 dark:text-amber-400': current.state.wrong > 0 }">
              {{ current.state.wrong === 3 ? label('flag') : label('streak') + ' ' + current.state.wrong + '/3' }}
            </p>
            <div class="flex flex-wrap gap-x-4 text-xs">
              <template v-for="field in stateFields" :key="field">
                <span v-if="current.state[field]">{{ label(field) }} {{ formatDateTime(current.state[field]!) }}</span>
              </template>
            </div>
          </div>
          <details>
            <summary class="cursor-pointer text-primary-600 dark:text-primary-400">{{ label('prompt') }} · {{ overview.version }}</summary>
            <pre class="mt-2 whitespace-pre-wrap text-xs">{{ overview.prompt }}</pre>
          </details>
        </template>

        <form v-if="tab === 'rules'" class="space-y-4" @submit.prevent="saveRule">
          <label class="flex items-center gap-2">
            <input v-model="settings.enabled" type="checkbox" />{{ label('enabled') }}
          </label>
          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label v-if="!current">{{ label('model') }}
              <input v-model.trim="model" list="candy-models" class="input mt-1" required maxlength="128" />
              <datalist id="candy-models"><option v-for="id in overview.models" :key="id" :value="id" /></datalist>
            </label>
            <label>{{ label('effort') }}
              <select v-model="settings.effort" class="input mt-1">
                <option v-for="effort in ['low', 'medium', 'high', 'xhigh']" :key="effort">{{ effort }}</option>
              </select>
            </label>
            <label v-for="field in numericFields" :key="field.key">
              {{ label(field.key) }}
              <input v-model.number="settings[field.key]" class="input mt-1" type="number" min="1" :max="field.max" required />
            </label>
            <label>{{ label('estimate') }}
              <input v-model.number="estimate" class="input mt-1" type="number" min="0.000001" step="0.000001" max="10" required />
            </label>
          </div>
          <p v-if="current" class="text-xs text-gray-500 dark:text-gray-400">{{ label('reset') }}</p>
          <button type="submit" class="btn btn-primary">{{ label('save') }}</button>
        </form>

        <form v-else-if="tab === 'samples' && current" class="space-y-4" @submit.prevent="record">
          <div class="flex flex-wrap gap-4">
            <label><input v-model="mode" type="radio" value="diagnostic" @change="samples = samples.slice(0, 1)" /> {{ label('diagnostic') }}</label>
            <label><input v-model="mode" type="radio" value="replay" :disabled="!current.settings.enabled" /> {{ label('replayMode') }}</label>
          </div>
          <p class="text-xs">{{ label('hint') }} {{ mode === 'diagnostic' ? label('manualHint') : '' }}</p>
          <div v-for="(sample, index) in samples" :key="index" class="grid grid-cols-1 gap-3 rounded-xl border border-gray-200 p-3 dark:border-dark-600 sm:grid-cols-2">
            <label>{{ label('key') }}<input v-model.trim="sample.key" class="input mt-1" required maxlength="128" /></label>
            <label>{{ label('at') }}<input v-model="sample.at" class="input mt-1" type="datetime-local" step="1" required /></label>
            <label>{{ label('outcome') }}
              <select v-model="sample.outcome" class="input mt-1" @change="sample.text = ''">
                <option v-for="key in outcomes" :key="key" :value="key">{{ label(key) }}</option>
              </select>
            </label>
            <label v-if="sample.outcome === 'complete'">{{ label('answer') }}
              <input v-model="sample.text" class="input mt-1" maxlength="512" autocomplete="off" required />
            </label>
            <button v-if="index" type="button" class="justify-self-start text-red-500" @click="samples.splice(index, 1)">{{ label('remove') }}</button>
          </div>
          <div class="flex gap-3">
            <button v-if="mode === 'replay' && samples.length < 3" type="button" class="btn btn-secondary" @click="samples.push(newSample())">+ {{ label('append') }}</button>
            <button class="btn btn-primary" type="submit">{{ label('record') }}</button>
          </div>
        </form>

        <template v-else-if="tab === 'history'">
          <div class="flex gap-2">
            <button v-for="n in [1, 7, 30]" :key="n" class="btn" :class="days === n ? 'btn-primary' : 'btn-secondary'"
              @click="days = n; loadHistory(1)">{{ n === 1 ? '24h' : n + 'd' }}</button>
          </div>
          <p v-if="loadingHistory">{{ label('loading') }}</p>
          <template v-else-if="history">
            <p class="text-xs">{{ label('counts') }}</p>
            <dl class="flex flex-wrap gap-4">
              <div v-for="(value, key) in history.counts" :key="key">
                <dt class="text-xs">{{ label(key) }}</dt><dd class="text-lg font-semibold tabular-nums">{{ value }}</dd>
              </div>
            </dl>
            <p v-if="!history.items.length">{{ label('emptyHistory') }}</p>
            <div v-else class="overflow-x-auto">
              <table class="w-full text-left text-xs">
                <thead><tr><th>{{ label('at') }}</th><th>{{ label('detail') }}</th><th>{{ label('answer') }}</th><th>{{ label('target') }}</th></tr></thead>
                <tbody>
                  <tr v-for="item in history.items" :key="item.id" class="border-t border-gray-200 dark:border-dark-600">
                    <td class="py-3">{{ formatDateTime(item.at) }}<br />#{{ item.id }}</td>
                    <td>{{ label(item.purpose) }} · {{ label(item.verdict) }} {{ item.step ? item.step + '/3' : '' }}
                      <br />{{ label(item.reason) }}
                      <strong v-if="item.confirmed" class="block text-amber-600">{{ label('flag') }}</strong>
                      <span v-if="item.event_start" class="block">↳ {{ formatDateTime(item.event_start) }}</span>
                    </td>
                    <td>{{ item.answer || '—' }}</td>
                    <td class="break-all">{{ item.target.mapped }} · {{ item.target.protocol }} · {{ item.effort }}<br />{{ item.target.version }} / r{{ item.revision }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div v-if="page > 1 || history.more" class="flex items-center gap-3">
              <button :disabled="page === 1" class="btn btn-secondary" @click="loadHistory(page - 1)">{{ label('previous') }}</button>
              {{ page }}
              <button :disabled="!history.more" class="btn btn-secondary" @click="loadHistory(page + 1)">{{ label('more') }}</button>
            </div>
          </template>
        </template>

        <form v-else-if="tab === 'budget'" class="space-y-4" @submit.prevent="saveBudget">
          <p>{{ label('budgetHint') }}</p>
          <div class="grid gap-3 sm:grid-cols-2">
            <label>{{ label('daily') }}<input v-model.number="daily" type="number" min="0" max="10" step="0.000001" required class="input mt-1" /></label>
            <label>{{ label('routineCap') }}<input v-model.number="routine" type="number" min="0" max="10" step="0.000001" required class="input mt-1" /></label>
          </div>
          <p>{{ label('reserve') }} {{ money(micros(daily) - micros(routine)) }}</p>
          <p>{{ label('forecast') }} {{ money(overview.forecast_micros) }}</p>
          <p v-if="overview.forecast_micros > micros(routine)" class="text-amber-600 dark:text-amber-400">{{ label('over') }}</p>
          <button class="btn btn-primary" type="submit">{{ label('save') }}</button>
        </form>
      </fieldset>
    </div>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { candyAPI, type CandySettings, type Overview, type History, type Sample } from '@/api/admin/candy'

import { useAppStore } from '@/stores/app'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{ accountId: number; name: string }>()
const emit = defineEmits<{ (e: 'close'): void }>()
const { t } = useI18n()
const label = (key: string) => t('admin.candy.' + key)
const title = computed(() => label('title'))
const store = useAppStore()
const tabs = ['rules', 'samples', 'history', 'budget'] as const
type Tab = typeof tabs[number]
const stateFields = ['last', 'passed', 'next', 'deadline'] as const
const outcomes = ['complete', 'timeout', 'rate_limit', 'auth', 'http_error', 'empty', 'interrupted',
  'protocol_error', 'refusal', 'truncated', 'mismatch', 'replay', 'retried', 'unverified']
const numericFields = [
  { key: 'interval_minutes', max: 1440 },
  { key: 'first_seconds', max: 3600 },
  { key: 'second_seconds', max: 3600 },
  { key: 'window_minutes', max: 60 },
  { key: 'cooldown_minutes', max: 1440 }
] as const

const tab = ref<Tab>('rules')
const busy = ref(false)
const error = ref('')
const overview = ref<Overview>()
const selected = ref(0)
const current = computed(() => overview.value?.rules.find(rule => rule.id === selected.value))

const model = ref('')
const settings = ref<CandySettings>()
const estimate = ref(0)
const routine = ref(0)
const daily = ref(0)
const micros = (yuan: number) => Math.round(yuan * 1_000_000)
const money = (amount: number) => '¥' + (amount / 1_000_000).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 6 })
const mode = ref<'diagnostic' | 'replay'>('diagnostic')
const samples = ref<Sample[]>([])
const history = ref<History>()
const days = ref(1)
const page = ref(1)
const loadingHistory = ref(false)
let historyRequest = 0

function newSample(): Sample {
  const now = new Date()
  const at = new Date(now.getTime() - now.getTimezoneOffset() * 60000).toISOString().slice(0, 19)
  return { key: Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-'), at, outcome: 'complete', text: '' }
}

function switchTab(next: Tab) {
  error.value = ''
  tab.value = next
  if (next === 'history') void loadHistory(1)
}

function selectRule(id: number) {
  if (!overview.value) return
  historyRequest++
  selected.value = id
  model.value = current.value?.target.model ?? ''
  settings.value = { ...(current.value?.settings ?? overview.value.defaults) }
  estimate.value = settings.value.estimate_micros / 1_000_000
  samples.value = [newSample()]
  mode.value = 'diagnostic'
  switchTab(current.value ? tab.value : 'rules')
}

async function loadHistory(next: number) {
  if (!current.value) return
  const request = ++historyRequest
  history.value = undefined
  loadingHistory.value = true
  error.value = ''
  try {
    const data = await candyAPI.history(current.value, days.value, next)
    if (request !== historyRequest) return
    history.value = data
    page.value = next
  } catch {
    if (request === historyRequest) error.value = label('error')
  } finally {
    if (request === historyRequest) loadingHistory.value = false
  }
}

async function reload(id: number) {
  const data = await candyAPI.overview(props.accountId)
  overview.value = data
  daily.value = data.budget.daily_micros / 1_000_000
  routine.value = data.budget.routine_micros / 1_000_000
  selectRule(id || data.rules[0]?.id || 0)
}

async function run(action: () => Promise<void>) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    await action()
  } catch (e) {
    const err = e as { status?: number; reason?: string }
    if (err.status === 409) {
      if (err.reason === 'CANDY_DUPLICATE') error.value = label('duplicate')
      else if (err.reason === 'CANDY_TIMING') error.value = label('timing')
      else error.value = label('conflict')
    } else error.value = label('error')
  } finally {
    busy.value = false
  }
}

function refresh() {
  return run(() => reload(selected.value))
}

function saveRule() {
  void run(async () => {
    const draft = settings.value
    if (!draft) return
    if (draft.first_seconds + draft.second_seconds >= draft.window_minutes * 60) {
      error.value = label('invalid')
      return
    }
    const saved = await candyAPI.saveRule(props.accountId, model.value, { ...draft, estimate_micros: micros(estimate.value) }, current.value)
    store.showSuccess(label('saved'))
    await reload(saved.id)
  })
}

function saveBudget() {
  void run(async () => {
    if (!overview.value) return
    if (routine.value > daily.value) {
      error.value = label('budgetInvalid')
      return
    }
    overview.value.budget = await candyAPI.saveBudget({
      revision: overview.value.budget.revision, daily_micros: micros(daily.value), routine_micros: micros(routine.value)
    })
    store.showSuccess(label('saved'))
  })
}

function record() {
  void run(async () => {
    const rule = current.value
    if (!rule) return
    const input = samples.value.map(sample => ({ ...sample, at: new Date(sample.at).toISOString() }))
    const results = await candyAPI.record(rule, mode.value, input)
    store.showSuccess(results.map(item => label(item.verdict)).join(' → '))
    samples.value = [newSample()]
    days.value = 30
    tab.value = 'history'
    await reload(rule.id)
  })
}

onMounted(refresh)
</script>
