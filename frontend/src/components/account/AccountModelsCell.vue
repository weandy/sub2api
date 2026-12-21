<template>
  <div class="relative max-w-56">
    <div class="flex flex-wrap items-center gap-1">
      <template v-if="entries.length > 0">
        <span
          v-for="entry in displayEntries"
          :key="entry.key"
          :title="entry.fullLabel"
          class="inline-flex max-w-full items-center gap-1 rounded-md px-1.5 py-0.5 font-mono text-[11px] font-medium whitespace-nowrap"
          :class="
            entry.isMapped
              ? 'bg-indigo-50 text-indigo-700 ring-1 ring-inset ring-indigo-200 dark:bg-indigo-900/30 dark:text-indigo-300 dark:ring-indigo-800/60'
              : 'bg-sky-50 text-sky-700 ring-1 ring-inset ring-sky-200 dark:bg-sky-900/30 dark:text-sky-300 dark:ring-sky-800/60'
          "
        >
          <span class="truncate max-w-[150px]">{{ entry.shortLabel }}</span>
        </span>
        <button
          v-if="hiddenCount > 0"
          ref="moreButtonRef"
          type="button"
          :title="fullSummaryTooltip"
          data-testid="account-models-more"
          @click.stop="showPopover = !showPopover"
          class="inline-flex cursor-pointer items-center gap-0.5 whitespace-nowrap rounded-md bg-gray-100 px-1.5 py-0.5 text-[11px] font-medium text-gray-600 transition-colors hover:bg-gray-200 dark:bg-dark-600 dark:text-gray-300 dark:hover:bg-dark-500"
        >
          <span>+{{ hiddenCount }}</span>
        </button>
      </template>
      <span
        v-else
        data-testid="account-models-all"
        class="inline-flex items-center rounded-md bg-gray-100 px-1.5 py-0.5 text-[11px] font-medium text-gray-600 dark:bg-dark-700 dark:text-gray-300"
      >
        {{ t('admin.accounts.modelsCell.allModels') }}
      </span>
    </div>

    <div v-if="cacheMultiplierBadge" class="mt-1 flex flex-wrap items-center gap-1">
      <span
        data-testid="account-models-cache-badge"
        :title="cacheMultiplierBadge.tooltip"
        class="inline-flex max-w-full items-center rounded-md bg-amber-50 px-1.5 py-0.5 font-mono text-[10px] font-medium text-amber-700 ring-1 ring-inset ring-amber-200 dark:bg-amber-900/30 dark:text-amber-300 dark:ring-amber-800/60"
      >
        <span class="truncate max-w-[190px]">{{ cacheMultiplierBadge.label }}</span>
      </span>
    </div>

    <Teleport to="body">
      <Transition
        enter-active-class="transition duration-150 ease-out"
        enter-from-class="opacity-0 scale-95"
        enter-to-class="opacity-100 scale-100"
        leave-active-class="transition duration-100 ease-in"
        leave-from-class="opacity-100 scale-100"
        leave-to-class="opacity-0 scale-95"
      >
        <div
          v-if="showPopover"
          ref="popoverRef"
          data-testid="account-models-popover"
          class="fixed z-50 min-w-52 max-w-96 rounded-lg border border-gray-200 bg-white p-3 shadow-lg dark:border-dark-600 dark:bg-dark-800"
          :style="popoverStyle"
        >
          <div class="mb-2 flex items-center justify-between gap-2">
            <span class="text-xs font-medium text-gray-500 dark:text-gray-400">
              {{ t('admin.accounts.modelsCell.totalModels', { count: entries.length }) }}
            </span>
            <button
              type="button"
              @click="showPopover = false"
              class="rounded p-0.5 text-gray-400 hover:bg-gray-100 hover:text-gray-600 dark:hover:bg-dark-700 dark:hover:text-gray-300"
            >
              <svg class="h-3.5 w-3.5" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2">
                <path stroke-linecap="round" stroke-linejoin="round" d="M6 18L18 6M6 6l12 12" />
              </svg>
            </button>
          </div>
          <div class="flex max-h-64 flex-wrap gap-1.5 overflow-y-auto">
            <span
              v-for="entry in entries"
              :key="entry.key"
              class="inline-flex items-center rounded-md px-1.5 py-0.5 font-mono text-xs font-medium"
              :class="
                entry.isMapped
                  ? 'bg-indigo-50 text-indigo-700 ring-1 ring-inset ring-indigo-200 dark:bg-indigo-900/30 dark:text-indigo-300 dark:ring-indigo-800/60'
                  : 'bg-sky-50 text-sky-700 ring-1 ring-inset ring-sky-200 dark:bg-sky-900/30 dark:text-sky-300 dark:ring-sky-800/60'
              "
            >
              {{ entry.fullLabel }}
            </span>
          </div>
        </div>
      </Transition>
    </Teleport>

    <div
      v-if="showPopover"
      class="fixed inset-0 z-40"
      @click="showPopover = false"
    />
  </div>
</template>

<script setup lang="ts">
import { ref, computed, onMounted, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AccountListItem } from '@/types'

interface ModelDisplayEntry {
  key: string
  from: string
  to: string
  isMapped: boolean
  shortLabel: string
  fullLabel: string
}

interface Props {
  account: Pick<AccountListItem, 'credentials' | 'extra'>
  maxDisplay?: number
}

const props = withDefaults(defineProps<Props>(), {
  maxDisplay: 2
})

const { t } = useI18n()

const moreButtonRef = ref<HTMLElement | null>(null)
const popoverRef = ref<HTMLElement | null>(null)
const showPopover = ref(false)

const entries = computed<ModelDisplayEntry[]>(() => {
  const creds = props.account?.credentials as Record<string, unknown> | undefined
  const rawMapping = creds?.model_mapping
  const list: ModelDisplayEntry[] = []

  if (rawMapping && typeof rawMapping === 'object' && !Array.isArray(rawMapping)) {
    const pairs = Object.entries(rawMapping as Record<string, unknown>)
      .map(([k, v]) => [k.trim(), typeof v === 'string' ? v.trim() : ''] as const)
      .filter(([k]) => k.length > 0)
      .sort(([a], [b]) => a.localeCompare(b))

    for (const [from, to] of pairs) {
      const isMapped = to.length > 0 && to !== from
      const fullLabel = isMapped ? `${from} -> ${to}` : from
      list.push({
        key: `${from}=>${to}`,
        from,
        to: to || from,
        isMapped,
        shortLabel: isMapped ? `${from} -> ${to}` : from,
        fullLabel
      })
    }
  }

  if (list.length === 0) {
    const extra = props.account?.extra as Record<string, unknown> | undefined
    const allowed = extra?.allowed_models
    if (Array.isArray(allowed)) {
      const seen = new Set<string>()
      const models = allowed
        .filter((item): item is string => typeof item === 'string')
        .map((item) => item.trim())
        .filter((item) => item.length > 0)
        .sort((a, b) => a.localeCompare(b))

      for (const model of models) {
        if (seen.has(model)) continue
        seen.add(model)
        list.push({
          key: model,
          from: model,
          to: model,
          isMapped: false,
          shortLabel: model,
          fullLabel: model
        })
      }
    }
  }

  return list
})

const displayEntries = computed(() => {
  if (entries.value.length <= props.maxDisplay) {
    return entries.value
  }
  return entries.value.slice(0, props.maxDisplay)
})

const hiddenCount = computed(() => {
  if (entries.value.length <= props.maxDisplay) return 0
  return entries.value.length - props.maxDisplay
})

const fullSummaryTooltip = computed(() =>
  entries.value.map((entry) => entry.fullLabel).join('\n')
)

const formatCacheMultiplier = (value: number): string => {
  return Number(value.toFixed(4)).toString()
}

const cacheMultiplierBadge = computed(() => {
  const extra = props.account?.extra as Record<string, unknown> | undefined
  if (!extra) return null
  const rawMult = extra.cache_read_billing_multiplier
  const mult = typeof rawMult === 'number' ? rawMult : typeof rawMult === 'string' ? Number(rawMult) : NaN
  if (!Number.isFinite(mult) || mult <= 0 || Math.abs(mult - 1) < 1e-9) {
    return null
  }
  const multText = formatCacheMultiplier(mult)
  const rawModels = extra.cache_read_billing_models
  const patterns = Array.isArray(rawModels)
    ? rawModels
        .filter((item): item is string => typeof item === 'string')
        .map((item) => item.trim())
        .filter((item) => item.length > 0)
    : []

  if (patterns.length === 0) {
    const scope = t('admin.accounts.modelsCell.cacheScopeAll')
    return {
      label: t('admin.accounts.modelsCell.cacheBadge', { multiplier: multText, scope }),
      tooltip: t('admin.accounts.modelsCell.cacheBadgeTooltipAll', { multiplier: multText })
    }
  }

  const scope = patterns.length === 1 ? patterns[0] : `${patterns[0]} +${patterns.length - 1}`
  return {
    label: t('admin.accounts.modelsCell.cacheBadge', { multiplier: multText, scope }),
    tooltip: t('admin.accounts.modelsCell.cacheBadgeTooltipModels', {
      multiplier: multText,
      models: patterns.join(', ')
    })
  }
})

const popoverStyle = computed(() => {
  if (!moreButtonRef.value) return {}
  const rect = moreButtonRef.value.getBoundingClientRect()
  const viewportWidth = window.innerWidth
  const viewportHeight = window.innerHeight
  const popoverWidth = 320
  const popoverMaxHeight = 280

  let left = rect.left
  if (left + popoverWidth > viewportWidth - 16) {
    left = Math.max(16, viewportWidth - popoverWidth - 16)
  }

  let top = rect.bottom + 4
  if (top + popoverMaxHeight > viewportHeight - 16) {
    top = Math.max(16, rect.top - popoverMaxHeight - 4)
  }

  return {
    left: `${left}px`,
    top: `${top}px`
  }
})

const handleKeydown = (e: KeyboardEvent) => {
  if (e.key === 'Escape' && showPopover.value) {
    showPopover.value = false
  }
}

onMounted(() => {
  document.addEventListener('keydown', handleKeydown)
})

onUnmounted(() => {
  document.removeEventListener('keydown', handleKeydown)
})
</script>
