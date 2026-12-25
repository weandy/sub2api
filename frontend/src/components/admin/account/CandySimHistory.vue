<template>
  <div class="space-y-4">
    <div class="flex flex-wrap gap-2">
      <select class="input min-w-0 flex-1" :value="filter.plan" :aria-label="label('plans')"
        @change="change({ plan: Number(value($event)), revision: 0 })">
        <option :value="0">{{ label('allPlans') }}</option>
        <option v-for="p in data.plans" :key="p.id" :value="p.id">#{{ p.id }} · {{ target(p.settings) }}</option>
      </select>
      <label v-if="filter.plan">r
        <input class="input w-20" type="number" min="0" :value="filter.revision" :title="label('allVersions')"
          @change="change({ revision: Number(value($event)) })" />
      </label>
      <select v-if="'bindings' in data" class="input w-auto" name="question_version" :aria-label="label('questionVersion')"
        :value="filter.question_version" @change="change({ question_version: value($event), revision: 0 })">
        <option :value="data.defaults.question_version">{{ label('baseline') }} · {{ data.defaults.question_version }}</option>
        <option value="candy-v1">{{ label('legacyQuestion') }} · candy-v1</option>
      </select>
      <select class="input w-auto" :value="filter.purpose" :aria-label="label('purpose')" @change="change({ purpose: value($event) })">
        <option value="">{{ label('purpose') }}</option>
        <option v-for="key in ['routine','confirmation','diagnostic']" :key="key" :value="key">{{ label(key) }}</option>
      </select>
      <button v-for="n in [1,7,30]" :key="n" class="btn" :class="filter.days === n && !filter.event ? 'btn-primary' : 'btn-secondary'"
        @click="change({ days: n })">{{ n === 1 ? '24h' : n + 'd' }}</button>
    </div>
    <button v-if="filter.event" class="btn btn-secondary" @click="change({})">← {{ label('records') }} · #{{ filter.event }}</button>
    <p class="text-xs">{{ label('countsSim') }}</p>
    <dl class="flex flex-wrap gap-4">
      <div v-for="key in counts" :key="key">
        <dt class="text-xs">{{ label(key) }}</dt>
        <dd class="text-lg font-semibold tabular-nums">{{ data.history[key] }}</dd>
      </div>
    </dl>
    <CandyProbeCosts v-if="'costs' in data.history && data.history.costs.length" :rows="data.history.costs" />
    <div v-for="e in data.history.events" :key="e.id" class="space-y-2 rounded-lg bg-gray-50 p-3 dark:bg-dark-700">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <button class="font-semibold text-primary-600 dark:text-primary-400" @click="change({ event: e.id, purpose: '' })">
          {{ label('event') }} #{{ e.id }} · {{ label(e.status) }} ↗
        </button>
        <select class="input w-auto" :value="e.label" :aria-label="label('review')" @change="emit('review',e,value($event))">
          <option v-for="key in ['pending','supported','false_positive','insufficient']" :key="key" :value="key">{{ label(key) }}</option>
        </select>
      </div>
      <p class="text-xs">{{ date(e.first_at) }} → {{ label('deadline') }} {{ date(e.deadline) }}
        <span v-if="e.confirmed_at"> · {{ label('confirmed') }} {{ date(e.confirmed_at) }}</span>
        <span v-if="e.passed_at"> · {{ label('passed') }} {{ date(e.passed_at) }}</span>
        <span v-if="e.reason"> · {{ label(e.reason) }}</span>
      </p>
    </div>
    <p v-if="!data.history.total">{{ label('emptyHistory') }}</p>
    <div v-else class="overflow-x-auto">
      <table class="w-full text-left text-xs">
        <thead><tr><th>UTC+8</th><th>{{ label('target') }}</th><th>{{ label('detail') }}</th><th>{{ label('reserveSim') }} / {{ label('settled') }}</th></tr></thead>
        <tbody>
          <tr v-for="a in data.history.items" :key="a.id" class="border-t border-gray-200 dark:border-dark-600">
            <td class="py-3">#{{ a.id }} · {{ date(a.created_at) }}<br />{{ label('sent') }} {{ date(a.sent_at) }}<br />{{ label('finished') }} {{ date(a.completed_at) }}</td>
            <td>#{{ a.plan_id }} r{{ a.revision }} · {{ a.evidence.slice(0, 12) }}<br />{{ target(a.settings) }}<br />
              <span v-if="'scenario' in a.settings">{{ label(a.settings.scenario) }}</span>
              <span v-else>{{ a.settings.question_version || 'candy-v1' }}</span></td>
            <td>{{ label(a.purpose) }} {{ a.step ? a.step + '/3' : '' }} · {{ label(a.verdict) }} {{ a.answer }}<br />
              {{ a.reason ? label(a.reason) : '' }} {{ a.replay_of ? '#' + a.replay_of : '' }}
              <span v-if="a.transport_reason && a.transport_reason !== a.reason"> · {{ label(a.transport_reason) }}</span>
            </td>
            <td class="min-w-40 py-2 tabular-nums">
              <template v-if="'currency' in a && a.currency === 'USD'">
                {{ usd(a.reserved) }} / {{ a.actual !== null ? usd(a.actual) : a.reserved ? label('held') : '—' }}
                <p v-if="a.cost_status" :class="{ 'text-amber-600 dark:text-amber-400': a.cost_status === 'conservative' || a.cost_status === 'overrun' }">{{ label(a.cost_status) }}</p>
                <p v-if="a.account_micros != null">{{ label('accountEstimate') }} {{ usd(a.account_micros) }}</p>
                <details v-if="a.usage || a.price_version">
                  <summary class="cursor-pointer text-primary-600 dark:text-primary-400">{{ label('usageDetails') }}</summary>
                  <div class="space-y-1 break-all py-1">
                    <template v-if="a.usage">
                      <p>{{ a.usage.model }} {{ a.usage.tier }}</p>
                      <p>{{ label('tokenIO') }} {{ a.usage.input }} / {{ a.usage.output }}</p>
                      <p>{{ label('reasoning') }} {{ a.usage.reasoning }}</p>
                      <p>{{ label('cacheIO') }} {{ a.usage.cache_read }} / {{ a.usage.cache_write }}</p>
                    </template>
                    <p v-if="a.price_version">{{ label('priceVersion') }} {{ a.price_version }}</p>
                  </div>
                </details>
              </template>
              <template v-else>
                {{ money(a.reserved) }} / {{ a.actual !== null ? money(a.actual) : a.reserved ? label('held') : '—' }}
              </template>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-if="data.history.total > 20" class="flex items-center gap-3">
      <button class="btn btn-secondary" :disabled="filter.page === 1" @click="change({ page: filter.page - 1, event: filter.event })">{{ label('previous') }}</button>
      {{ filter.page }}
      <button class="btn btn-secondary" :disabled="filter.page * 20 >= data.history.total" @click="change({ page: filter.page + 1, event: filter.event })">{{ label('more') }}</button>
    </div>
  </div>
</template>

<script setup lang="ts">
import type { ProbeView } from '@/api/admin/candyProbe'
import type { Simulation, SimFilter, SimEvent } from '@/api/admin/candySimulation'
import CandyProbeCosts from './CandyProbeCosts.vue'
import { useSimLabels, target, money, usd, date } from './candySimFormat'

const props = defineProps<{ data: Simulation | ProbeView; filter: SimFilter }>()
const emit = defineEmits<{ filter: [SimFilter]; review: [SimEvent, string] }>()
const label = useSimLabels('bindings' in props.data)
const counts = ['correct', 'wrong', 'unknown', 'availability', 'skipped', 'followups', 'confirmed', 'diagnostics'] as const
const value = (e: Event) => (e.target as HTMLInputElement).value
function change(fields: Partial<SimFilter>) {
  emit('filter', { ...props.filter, page: 1, event: 0, ...fields })
}
</script>
