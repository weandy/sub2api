<template>
  <div class="relative inline-flex max-w-[408px]">
    <div
      data-testid="account-models-tray"
      class="inline-flex flex-wrap items-center gap-1 rounded-lg border border-gray-200/80 bg-gray-50/90 px-1.5 py-1 dark:border-dark-600/80 dark:bg-dark-800/70"
    >
      <template v-if="entries.length > 0">
        <span
          v-for="entry in displayEntries"
          :key="entry.key"
          :title="entry.fullLabel"
          :data-model-tone="entry.tone"
          class="inline-flex max-w-full items-center gap-1 whitespace-nowrap rounded-md px-1.5 py-0.5 font-mono text-[11px] font-semibold leading-snug"
          :class="[toneBadgeClass(entry.tone), entry.isMapped ? 'border border-dashed' : '']"
        >
          <span class="h-1.5 w-1.5 shrink-0 rounded-full" :class="toneDotClass(entry.tone)" />
          <span class="max-w-[160px] truncate">{{ entry.shortLabel }}</span>
        </span>
        <button
          v-if="hiddenCount > 0"
          ref="moreButtonRef"
          type="button"
          :title="fullSummaryTooltip"
          data-testid="account-models-more"
          @click.stop="showPopover = !showPopover"
          class="inline-flex cursor-pointer items-center gap-0.5 whitespace-nowrap rounded-md border border-gray-200 bg-white px-1.5 py-0.5 font-mono text-[11px] font-semibold text-gray-600 transition-colors hover:bg-gray-100 dark:border-dark-500 dark:bg-dark-700 dark:text-gray-300 dark:hover:bg-dark-600"
        >
          <span>+{{ hiddenCount }}</span>
        </button>
      </template>
      <span
        v-else
        data-testid="account-models-all"
        class="inline-flex items-center rounded-md px-1.5 py-0.5 text-[11px] font-medium text-gray-600 dark:text-gray-300"
      >
        {{ t('admin.accounts.modelsCell.allModels') }}
      </span>

      <span
        v-if="cacheMultiplierBadge"
        data-testid="account-models-cache-badge"
        :title="cacheMultiplierBadge.tooltip"
        class="inline-flex max-w-full items-center whitespace-nowrap rounded-md bg-amber-50 px-1.5 py-0.5 font-mono text-[10.5px] font-semibold leading-snug text-amber-700 ring-1 ring-inset ring-amber-300/70 dark:bg-amber-900/30 dark:text-amber-300 dark:ring-amber-700/60"
      >
        <span class="max-w-[180px] truncate">{{ cacheMultiplierBadge.label }}</span>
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
          class="fixed z-50 min-w-56 max-w-md rounded-lg border border-gray-200 bg-white p-3 shadow-lg dark:border-dark-600 dark:bg-dark-800"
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
              :data-model-tone="entry.tone"
              class="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 font-mono text-xs font-semibold"
              :class="[toneBadgeClass(entry.tone), entry.isMapped ? 'border border-dashed' : '']"
            >
              <span class="h-1.5 w-1.5 shrink-0 rounded-full" :class="toneDotClass(entry.tone)" />
              <span>{{ entry.fullLabel }}</span>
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
import {
  buildModelDisplayEntries,
  type ModelDisplayEntry,
  type ModelSeriesTone
} from './accountModelDisplay'

interface Props {
  account: Pick<AccountListItem, 'credentials' | 'extra'>
  maxDisplay?: number
}

const props = withDefaults(defineProps<Props>(), {
  maxDisplay: 9
})

const { t } = useI18n()

const moreButtonRef = ref<HTMLElement | null>(null)
const popoverRef = ref<HTMLElement | null>(null)
const showPopover = ref(false)

const TONE_BADGE_CLASSES: Record<ModelSeriesTone, string> = {
  flagship:
    'bg-violet-50 text-violet-700 ring-1 ring-inset ring-violet-200/90 dark:bg-violet-900/30 dark:text-violet-300 dark:ring-violet-700/60',
  mainstream:
    'bg-teal-50 text-teal-700 ring-1 ring-inset ring-teal-200/90 dark:bg-teal-900/30 dark:text-teal-300 dark:ring-teal-700/60',
  light:
    'bg-blue-50 text-blue-700 ring-1 ring-inset ring-blue-200/90 dark:bg-blue-900/30 dark:text-blue-300 dark:ring-blue-700/60',
  image:
    'bg-rose-50 text-rose-700 ring-1 ring-inset ring-rose-200/90 dark:bg-rose-900/30 dark:text-rose-300 dark:ring-rose-700/60',
  legacy:
    'bg-slate-100 text-slate-600 ring-1 ring-inset ring-slate-200/90 dark:bg-slate-800/80 dark:text-slate-300 dark:ring-slate-700/70'
}

const TONE_DOT_CLASSES: Record<ModelSeriesTone, string> = {
  flagship: 'bg-violet-500 dark:bg-violet-400',
  mainstream: 'bg-teal-500 dark:bg-teal-400',
  light: 'bg-blue-500 dark:bg-blue-400',
  image: 'bg-rose-500 dark:bg-rose-400',
  legacy: 'bg-slate-400 dark:bg-slate-400'
}

const toneBadgeClass = (tone: ModelSeriesTone): string => TONE_BADGE_CLASSES[tone]
const toneDotClass = (tone: ModelSeriesTone): string => TONE_DOT_CLASSES[tone]

const entries = computed<ModelDisplayEntry[]>(() => {
  const creds = props.account?.credentials as Record<string, unknown> | undefined
  const extra = props.account?.extra as Record<string, unknown> | undefined
  return buildModelDisplayEntries(creds, extra)
})

const displayEntries = computed(() => {
  const limit = Math.max(1, props.maxDisplay)
  if (entries.value.length <= limit) {
    return entries.value
  }
  // Reserve 1 slot in the 3x3 budget for the +N badge so the tray stays compact
  return entries.value.slice(0, Math.max(1, limit - 1))
})

const hiddenCount = computed(() => {
  const limit = Math.max(1, props.maxDisplay)
  if (entries.value.length <= limit) return 0
  return entries.value.length - Math.max(1, limit - 1)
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
  const popoverWidth = 360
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
