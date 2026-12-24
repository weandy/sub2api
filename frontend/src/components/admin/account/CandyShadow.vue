<template>
  <section class="min-w-0 space-y-4" :aria-busy="busy">
    <div class="flex flex-wrap items-center gap-3">
      <div class="w-full min-w-0 sm:flex-1">
        <div class="flex flex-wrap items-center gap-2">
          <h3 class="font-semibold">{{ l('title') }}</h3>
          <span v-if="view" class="badge" :class="badge[status]">{{ l(status) }}</span>
        </div>
        <p class="input-hint">{{ l('intro') }}</p>
      </div>
      <button class="btn btn-secondary flex-1 sm:flex-none" :disabled="busy" @click="refresh()">
        <Icon name="refresh" size="sm" :class="{ 'animate-spin': busy }" />{{ l('refresh') }}
      </button>
      <button v-if="view" class="btn btn-secondary flex-1 sm:flex-none" :aria-expanded="editing" :disabled="busy" @click="edit">
        <Icon name="cog" size="sm" />{{ l('settings') }}
      </button>
    </div>
    <p v-if="error" role="alert" class="text-red-600 dark:text-red-400">{{ error }}</p>
    <p v-if="saved" role="status" class="text-primary-600 dark:text-primary-400">{{ l('saved') }}</p>
    <div v-if="!view && busy" class="flex justify-center py-12"><LoadingSpinner /></div>
    <fieldset v-if="view && draft" :disabled="busy" class="min-w-0 space-y-4">
      <form v-if="editing" class="card space-y-4 p-4" @submit.prevent="save">
        <div class="flex items-center justify-between gap-3">
          <div>
            <h4 class="font-medium">{{ l('enable') }}</h4>
            <p class="input-hint">{{ l('scope') }}</p>
          </div>
          <Toggle v-model="draft.enabled" :aria-label="l('enable')" :disabled="!hasPlan && !draft.enabled" />
        </div>
        <div class="flex items-center justify-between gap-3">
          <div>
            <h4 class="font-medium">{{ l('drill') }}</h4>
            <p class="input-hint">{{ l('drillHelp') }}</p>
          </div>
          <Toggle v-model="draft.drill" :aria-label="l('drill')" />
        </div>
        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
          <label v-for="field in fields" :key="field.key">
            <span class="input-label">{{ l(field.key) }}</span>
            <input v-model.number="draft[field.key]" class="input" type="number" :name="field.key"
              required min="1" :max="field.max" step="1" />
            <span class="input-hint">1 – {{ field.max.toLocaleString() }}</span>
          </label>
        </div>
        <p class="input-hint">{{ l('guardrails') }}</p>
        <div class="flex flex-wrap justify-end gap-2">
          <button type="button" class="btn btn-secondary" @click="edit">{{ l('cancel') }}</button>
          <button type="submit" class="btn btn-primary" :disabled="!dirty || (draft.enabled && !hasPlan)">{{ l('save') }}</button>
        </div>
      </form>
      <div class="flex flex-wrap items-center gap-3">
        <select class="input min-w-0 flex-1 basis-52" :value="plan" :aria-label="l('all')"
          @change="refresh(days, Number(($event.target as HTMLSelectElement).value))">
          <option :value="0">{{ l('all') }}</option>
          <option v-for="p in plans" :key="p.id" :value="p.id">
            #{{ p.id }} · {{ p.settings.model }} · {{ l('group') }} {{ p.settings.group }} · {{ p.settings.protocol }} / {{ p.settings.effort }}
          </option>
        </select>
        <div class="tabs w-full sm:w-auto">
          <button v-for="d in [1,7,30]" :key="d" class="tab flex-1 whitespace-nowrap" :class="{ 'tab-active': days === d }"
            :aria-pressed="days === d" @click="refresh(d)">{{ l('days' + d) }}</button>
        </div>
      </div>
      <h4 class="text-sm font-medium">{{ l('actualTitle') }}</h4>
      <div class="grid grid-cols-2 gap-3 lg:grid-cols-4">
        <div v-for="metric in metrics" :key="metric.key" class="card p-4">
          <div class="flex items-center justify-between gap-2 text-xs text-gray-500 dark:text-dark-300">
            {{ l(metric.key) }}<Icon :name="metric.icon" size="sm" :class="metric.color" />
          </div>
          <p class="mt-2 text-2xl font-semibold tabular-nums" :class="metric.color">{{ view[metric.key].toLocaleString() }}</p>
        </div>
      </div>
      <section v-if="view.settings.drill || view.drill_total" class="card space-y-3 p-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h4 class="text-sm font-medium">{{ l('drill') }}</h4>
          <span class="text-sm tabular-nums">{{ l('coverage') }}
            <strong class="text-primary-600 dark:text-primary-400">{{ coverage }}</strong>
          </span>
        </div>
        <dl class="grid grid-cols-2 gap-3 lg:grid-cols-4">
          <div v-for="key in drillKeys" :key="key">
            <dt class="text-xs text-gray-500 dark:text-dark-300">{{ l(key) }}</dt>
            <dd class="mt-1 text-xl font-semibold tabular-nums">{{ view[key].toLocaleString() }}</dd>
          </div>
        </dl>
        <p class="input-hint">{{ l('drillNote') }}</p>
      </section>
      <div class="flex flex-wrap gap-x-4 gap-y-1 text-xs text-gray-500 dark:text-dark-300">
        <span>{{ l('node') }} r{{ view.active_revision }} / r{{ view.settings.revision }} · {{ date(view.updated) }}</span>
        <span>{{ l('sample') }} {{ view.settings.sample_percent }}%</span>
        <span :class="{ 'text-amber-600 dark:text-amber-400': view.dropped }">{{ l('dropped') }} {{ view.dropped }}</span>
      </div>
      <EmptyState v-if="!view.items.length" :title="l('empty')" :description="l(!hasPlan ? 'needPlan' : view.settings.enabled ? 'waiting' : 'start')" />
      <template v-else>
        <div class="flex flex-wrap items-baseline justify-between gap-2">
          <h4 class="font-semibold">{{ l('history') }}</h4>
          <span class="input-hint">{{ l('limit') }}</span>
        </div>
        <div class="table-container">
          <table class="table">
            <thead class="hidden md:table-header-group">
              <tr><th v-for="key in ['time','model','account','decision','details']" :key="key">{{ l(key) }}</th></tr>
            </thead>
            <tbody>
              <template v-for="(row, index) in view.items" :key="index">
                <tr class="grid grid-cols-2 items-center border-b border-gray-100 dark:border-dark-700 md:table-row">
                  <td class="text-xs tabular-nums">{{ date(row.at) }}<p class="input-hint">{{ row.entry }}</p></td>
                  <td class="[overflow-wrap:anywhere]">{{ row.model || '—' }}
                    <p class="input-hint">{{ l('group') }} {{ row.group }} · {{ row.effort || '—' }}</p>
                  </td>
                  <td>
                    <span class="inline-flex items-center gap-2 whitespace-nowrap font-medium tabular-nums">
                      #{{ row.actual }}<Icon name="arrowRight" size="sm" class="text-gray-400" />
                      <span :class="{ 'text-emerald-600 dark:text-emerald-400': row.outcome === 'switch' }">{{ row.outcome === 'unknown' ? '—' : '#' + row.proposed }}</span>
                    </span>
                  </td>
                  <td>
                    <span class="badge" :class="badge[row.outcome]">{{ l(row.outcome) }}</span>
                    <p class="input-hint">{{ l(row.reason) }}</p>
                  </td>
                  <td class="col-span-2">
                    <button class="inline-flex items-center gap-1 text-primary-600 dark:text-primary-400"
                      :aria-expanded="expanded === index" @click="expanded = expanded === index ? -1 : index">
                      {{ l('details') }}<Icon :name="expanded === index ? 'chevronUp' : 'chevronDown'" size="sm" />
                    </button>
                  </td>
                </tr>
                <tr v-if="expanded === index" class="block md:table-row">
                  <td colspan="5" class="block space-y-3 bg-gray-50 text-xs leading-5 [overflow-wrap:anywhere] dark:bg-dark-900/50 md:table-cell">
                    <p>{{ l('snapshot') }} {{ date(row.snapshot) }} · r{{ row.settings.revision }} · {{ row.protocol || row.entry }}
                      · {{ l('fresh_minutes') }} {{ row.settings.fresh_minutes }} · {{ l('min_spare') }} {{ row.settings.min_spare }}
                      · {{ l('min_samples') }} {{ row.settings.min_samples }}</p>
                    <p v-if="row.drill" class="flex flex-wrap items-center gap-2">
                      <strong>{{ l('drill') }}</strong>
                      <span class="badge" :class="badge[row.drill.outcome]">{{ l(row.drill.outcome) }}</span>
                      <span v-if="row.drill.outcome === 'switch'">#{{ row.drill.proposed }}</span>
                      {{ l(row.drill.reason) }}
                      <span v-if="row.drill.spare">{{ l('drill_spare') }}</span>
                    </p>
                    <p v-if="row.source.event">{{ l('event') }} #{{ row.source.event }} · {{ date(row.source.confirmed) }} → {{ date(row.source.deadline) }}</p>
                    <p v-if="row.source.plan">{{ l('source') }} {{ proofText(row.source) }}</p>
                    <p v-if="row.order.path">{{ l(row.order.path) }} · {{ l('remaining') }} {{ row.order.remaining }}</p>
                    <div v-for="(check, i) in row.checks" :key="i" class="space-y-1 border-t border-gray-200 pt-2 dark:border-dark-600">
                      <strong>#{{ row.order.candidates?.[i].account }} · {{ l(check.reason) }}</strong>
                      <p v-if="row.order.candidates?.[i].known">{{ l('used') }} {{ row.order.candidates[i].used }}/{{ row.order.candidates[i].capacity }} · {{ l('queue') }} {{ row.order.candidates[i].waiting }}</p>
                      <p v-if="check.proof.plan">{{ proofText(check.proof) }}</p>
                    </div>
                  </td>
                </tr>
              </template>
            </tbody>
          </table>
        </div>
      </template>
    </fieldset>
  </section>
  <TotpStepUpDialog :controller="stepUp" />
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { probeAPI, type ProbePlan, type ShadowProof, type ShadowSettings, type ShadowView } from '@/api/admin/candyProbe'
import { useStepUp, isStepUpCancelled, isStepUpBlocked } from '@/composables/useStepUp'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import Toggle from '@/components/common/Toggle.vue'
import Icon from '@/components/icons/Icon.vue'
import { date, money } from './candySimFormat'

const props = defineProps<{ account: number, plans: ProbePlan[], selected: number }>()
const api = probeAPI(props.account)
const { t } = useI18n()
const l = (key: string) => t('admin.candyShadow.' + key)
const stepUp = useStepUp()
const view = ref<ShadowView>()
const draft = ref<ShadowSettings>()
const editing = ref(false)
const expanded = ref(-1)
const plan = ref(props.selected)
const days = ref(1)
const busy = ref(false)
const saved = ref(false)
const error = ref('')
const hasPlan = computed(() => props.plans.some(p => !p.archived))
const dirty = computed(() => JSON.stringify(draft.value) !== JSON.stringify(view.value?.settings))
const status = computed(() => {
  if (!view.value?.settings.enabled) return 'off'
  return view.value.active_revision === view.value.settings.revision ? 'active' : 'pending'
})
const fields = [
  { key: 'sample_percent', max: 100 }, { key: 'fresh_minutes', max: 1440 },
  { key: 'backup_fresh_minutes', max: 1440 },
  { key: 'min_spare', max: 1000 }, { key: 'min_samples', max: 1000000 }
] as const
const drillKeys = ['drill_total', 'drill_spare', 'drill_switch', 'drill_unknown'] as const
const coverage = computed(() => {
  const data = view.value
  if (!data?.drill_total || !data.drill_assessed) return '—'
  return (100 * data.drill_switch / data.drill_total).toFixed(1) + '%'
})
const metrics = [
  { key: 'total', icon: 'chart', color: 'text-primary-600 dark:text-primary-400' },
  { key: 'switch', icon: 'arrowRight', color: 'text-emerald-600 dark:text-emerald-400' },
  { key: 'keep', icon: 'link', color: '' },
  { key: 'unknown', icon: 'clock', color: 'text-amber-600 dark:text-amber-400' }
] as const
const badge = {
  switch: 'badge-success', keep: 'badge-gray', unknown: 'badge-warning',
  active: 'badge-primary', pending: 'badge-warning', off: 'badge-gray'
}

function proofText(proof: ShadowProof) {
  const supply = proof.supply
  const parts = [l('plan') + ' #' + proof.plan + ' r' + proof.revision, proof.mapped]
  if (proof.correct) parts.push(l('correct') + ' ' + date(proof.correct))
  if (supply) {
    parts.push(supply.domain + ' v' + supply.version, date(supply.measured_at) + ' → ' + date(supply.valid_until))
    for (const key of ['market', 'continuation'] as const) {
      const stat = supply[key]
      const rate = Math.floor(stat.hits * 10000 / stat.total) / 100
      parts.push(l(key + 'Rate') + ' ' + rate + '% (' + stat.samples + ')')
    }
    parts.push(l('cost') + ' ' + money(supply.price_micros) + ' / ' + money(supply.limit_micros))
  }
  return parts.filter(Boolean).join(' · ')
}

function edit() {
  draft.value = { ...view.value!.settings }
  editing.value = !editing.value
}

async function refresh(windowDays = days.value, filter = plan.value, submit = false) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  saved.value = false
  try {
    if (submit) {
      const input = { ...draft.value! }
      await stepUp.run(() => api.saveShadow(input))
      editing.value = false
      saved.value = true
    }
    const result = await api.shadow(windowDays, filter)
    if (!editing.value || !dirty.value) draft.value = { ...result.settings }
    view.value = result
    days.value = windowDays
    plan.value = filter
    expanded.value = -1
  } catch (err) {
    if (isStepUpCancelled(err)) return
    const statusCode = (err as { status?: number }).status
    error.value = isStepUpBlocked(err) ? t('stepUp.notEnabled') : l(statusCode === 409 ? 'conflict' : 'error')
  } finally {
    busy.value = false
  }
}

function save() {
  if (dirty.value && (!draft.value?.enabled || hasPlan.value)) return refresh(days.value, plan.value, true)
}

onMounted(() => refresh())
</script>
