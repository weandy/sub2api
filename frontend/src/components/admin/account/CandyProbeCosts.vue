<template>
  <section class="card space-y-3 p-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h4 class="font-medium">{{ label('costByAccount') }} · {{ usd(total) }}</h4>
      <div class="tabs">
        <button v-for="key in dimensions" :key="key" class="tab px-3" :class="{ 'tab-active': dimension === key }"
          :aria-pressed="dimension === key" @click="dimension = key">{{ label('by_' + key) }}</button>
      </div>
    </div>
    <div class="max-h-64 overflow-auto">
      <table class="w-full text-left text-xs tabular-nums">
        <thead class="sticky top-0 bg-gray-50 text-gray-600 dark:bg-dark-700 dark:text-dark-300">
          <tr>
            <th class="p-2">{{ label('by_' + dimension) }}</th>
            <th class="p-2">{{ label('count') }}</th>
            <th class="min-w-28 p-2">{{ label('settled') }}</th>
            <th class="p-2">{{ label('accountEstimate') }}</th>
            <th class="p-2">{{ label('missing') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="[key, cost] in groups" :key="key" class="border-t border-gray-100 dark:border-dark-600">
            <th scope="row" class="max-w-56 break-words p-2 text-left font-medium">
              {{ dimension === 'purpose' ? label('purpose_' + key) : key }}
            </th>
            <td class="p-2">{{ cost.count }}</td>
            <td class="p-2">
              {{ usd(cost.charged) }}
              <p v-if="cost.missing" class="text-gray-500 dark:text-dark-300">{{ label('measured') }} {{ usd(cost.measured_micros) }}</p>
              <div class="mt-1 h-1 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-600">
                <div class="h-full bg-primary-500" :style="{ width: cost.charged / peak * 100 + '%' }" />
              </div>
            </td>
            <td class="p-2">{{ cost.estimated_count ? usd(cost.estimated) : '—' }}
              <span v-if="cost.estimated_count < cost.count" class="text-gray-500 dark:text-dark-300">
                ({{ cost.estimated_count }}/{{ cost.count }})
              </span>
            </td>
            <td class="p-2">{{ cost.missing }}<span v-if="cost.missing"> · {{ usd(cost.conservative_micros) }}</span></td>
          </tr>
        </tbody>
      </table>
    </div>
    <p class="input-hint">{{ label('costNotes') }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import type { ProbeCosts, ProbeCostRow } from '@/api/admin/candyProbe'
import { useSimLabels, usd } from './candySimFormat'

const props = defineProps<{ rows: ProbeCostRow[] }>()
const label = useSimLabels(true)
const dimensions = ['day', 'model', 'purpose'] as const
const dimension = ref<typeof dimensions[number]>('day')
const total = computed(() => props.rows.reduce((sum, row) => sum + row.charged, 0))
const groups = computed(() => {
  const grouped = new Map<string, ProbeCosts>()
  for (const row of props.rows) {
    const key = row[dimension.value]
    const cost = grouped.get(key) ?? { count: 0, charged: 0, estimated: 0, estimated_count: 0, missing: 0, conservative_micros: 0, measured_micros: 0 }
    cost.count += row.count
    cost.charged += row.charged
    cost.estimated += row.estimated
    cost.estimated_count += row.estimated_count
    cost.missing += row.missing
    cost.measured_micros += row.measured_micros
    cost.conservative_micros += row.conservative_micros
    grouped.set(key, cost)
  }
  return Array.from(grouped).sort(([a, left], [b, right]) =>
    dimension.value === 'day' ? b.localeCompare(a) : right.charged - left.charged)
})
const peak = computed(() => Math.max(1, ...groups.value.map(([, cost]) => cost.charged)))
</script>
