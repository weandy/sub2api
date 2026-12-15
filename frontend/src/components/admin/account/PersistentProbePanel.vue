<template>
  <section class="space-y-4">
    <div class="space-y-2">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <label class="text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ t(key('model')) }}
        </label>
        <div
          role="group"
          :aria-label="t(key('model'))"
          class="inline-flex rounded-lg border border-gray-200 bg-gray-50 p-0.5 dark:border-dark-600 dark:bg-dark-800"
        >
          <button
            type="button"
            data-testid="persistent-probe-source-catalog"
            :disabled="busy"
            class="rounded-md px-2.5 py-1 text-xs font-medium transition-colors disabled:opacity-50"
            :class="
              source === 'catalog'
                ? 'bg-white text-gray-900 shadow-sm dark:bg-dark-700 dark:text-white'
                : 'text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200'
            "
            @click="source = 'catalog'"
          >
            {{ t(key('catalog')) }}
          </button>
          <button
            type="button"
            data-testid="persistent-probe-source-manual"
            :disabled="busy"
            class="rounded-md px-2.5 py-1 text-xs font-medium transition-colors disabled:opacity-50"
            :class="
              source === 'manual'
                ? 'bg-white text-gray-900 shadow-sm dark:bg-dark-700 dark:text-white'
                : 'text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200'
            "
            @click="source = 'manual'"
          >
            {{ t(key('manual')) }}
          </button>
        </div>
      </div>

      <Select
        v-if="source === 'catalog'"
        v-model="selectedModel"
        :options="catalogOptions"
        :disabled="loadingModels || busy"
        :placeholder="loadingModels ? t('common.loading') : t(key('model'))"
      />
      <input
        v-else
        v-model="manualModel"
        data-testid="persistent-probe-manual-input"
        type="text"
        class="input"
        :aria-label="t(key('model'))"
        :placeholder="t(key('model'))"
        :disabled="busy"
        autocomplete="off"
      />
      <p v-if="source === 'catalog' && !loadingModels && models.length === 0" class="text-xs text-gray-500 dark:text-gray-400">
        {{ t(key('catalogUnavailable')) }}
      </p>
    </div>

    <button
      type="button"
      data-testid="persistent-probe-run"
      class="btn btn-primary w-full sm:w-auto"
      :disabled="busy || !modelID"
      @click="run"
    >
      {{ t(key(busy ? 'running' : 'run')) }}
    </button>

    <div aria-live="polite">
      <p
        v-if="errorKey"
        class="rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-700 dark:border-red-900/50 dark:bg-red-950/30 dark:text-red-300"
      >
        {{ t(key(errorKey)) }}
      </p>
      <div
        v-if="result"
        class="rounded-lg border border-gray-200 bg-gray-50/70 p-4 text-sm dark:border-dark-600 dark:bg-dark-800/70"
      >
        <div class="flex flex-wrap items-center justify-between gap-2 pb-3 border-b border-gray-200/80 dark:border-dark-700">
          <span
            class="inline-flex items-center rounded-full px-2.5 py-0.5 text-xs font-semibold"
            :class="verdictClasses[result.verdict]"
          >
            {{ t(key(`verdict.${result.verdict}`)) }}
          </span>
          <span class="text-xs text-gray-500 dark:text-gray-400 tabular-nums">
            {{ t(key('httpStatus')) }}:
            <strong class="font-semibold text-gray-900 dark:text-white">
              {{ result.http_status || t(key('noResponse')) }}
            </strong>
          </span>
        </div>
        <dl class="mt-3 space-y-2 text-xs">
          <div class="flex items-start justify-between gap-4">
            <dt class="shrink-0 text-gray-500 dark:text-gray-400">{{ t(key('actualModel')) }}</dt>
            <dd class="break-all text-right font-mono font-medium text-gray-900 dark:text-white">
              {{ result.model }}
            </dd>
          </div>
          <div class="flex items-start justify-between gap-4">
            <dt class="shrink-0 text-gray-500 dark:text-gray-400">{{ t(key('reason')) }}</dt>
            <dd class="text-right font-medium text-gray-900 dark:text-white">
              {{ t(key(`reasons.${result.reason}`)) }}
            </dd>
          </div>
        </dl>
      </div>
    </div>
    <p class="text-xs text-gray-500 dark:text-gray-400">{{ t(key('comparison')) }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { PersistentProbeResult } from '@/api/admin/accounts'
import Select from '@/components/common/Select.vue'
import type { ClaudeModel } from '@/types'
import { extractApiErrorCode } from '@/utils/apiError'

const props = defineProps<{ accountId: number; models: ClaudeModel[]; loadingModels: boolean }>()
const emit = defineEmits<{ 'busy-change': [busy: boolean] }>()
const { t } = useI18n()
const key = (name: string) => `admin.accounts.openai.persistentProbe.${name}`
const verdictClasses = {
  accepted: 'bg-green-100 text-green-800 dark:bg-green-950/60 dark:text-green-300',
  rejected: 'bg-red-100 text-red-800 dark:bg-red-950/60 dark:text-red-300',
  inconclusive: 'bg-gray-200 text-gray-800 dark:bg-dark-600 dark:text-gray-200',
}
const errorKeys: Record<string, string> = {
  PERSISTENT_PROBE_BUSY: 'busy',
  PERSISTENT_PROBE_ACCOUNT_UNSUPPORTED: 'unsupportedAccount',
  PERSISTENT_PROBE_MODEL_UNSUPPORTED: 'unsupportedModel',
  INVALID_PROBE_MODEL: 'invalidModel',
}
const source = ref<'catalog' | 'manual'>(props.models.length || props.loadingModels ? 'catalog' : 'manual')
const catalogOptions = computed(() => props.models.map(model => ({ value: model.id, label: model.display_name })))
const selectedModel = ref('')
const manualModel = ref('')
const modelID = computed(() => (source.value === 'catalog' ? selectedModel.value : manualModel.value).trim())
const busy = ref(false)
const errorKey = ref('')
const result = ref<PersistentProbeResult>()
let controller: AbortController | undefined

watch(() => props.models, (models) => {
  if (!models.some(model => model.id === selectedModel.value)) {
    selectedModel.value = models[0]?.id ?? ''
  }
}, { immediate: true })
watch([source, modelID], () => {
  result.value = undefined
  errorKey.value = ''
})

function abort() {
  controller?.abort()
  controller = undefined
  busy.value = false
  emit('busy-change', false)
}

watch(() => props.accountId, () => {
  abort()
  result.value = undefined
  errorKey.value = ''
})
onBeforeUnmount(abort)
defineExpose({ abort })

async function run() {
  if (busy.value) return
  if (!modelID.value || [...modelID.value].length > 200) {
    errorKey.value = 'invalidModel'
    return
  }
  const request = new AbortController()
  controller = request
  busy.value = true
  emit('busy-change', true)
  errorKey.value = ''
  result.value = undefined
  try {
    const data = await adminAPI.accounts.persistentProbe(props.accountId, modelID.value, request.signal)
    if (request === controller) result.value = data
  } catch (error) {
    if (request === controller) {
      const reason = extractApiErrorCode(error)
      errorKey.value = reason && Object.prototype.hasOwnProperty.call(errorKeys, reason) ? errorKeys[reason] : 'failed'
    }
  } finally {
    if (request === controller) {
      controller = undefined
      busy.value = false
      emit('busy-change', false)
    }
  }
}
</script>
