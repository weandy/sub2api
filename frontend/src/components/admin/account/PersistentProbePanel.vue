<template>
  <section class="space-y-4">
    <div class="space-y-2">
      <label class="input-label" for="persistent-probe-source">{{ t(key('model')) }}</label>
      <select id="persistent-probe-source" v-model="source" class="input" :disabled="busy">
        <option value="catalog">{{ t(key('catalog')) }}</option>
        <option value="manual">{{ t(key('manual')) }}</option>
      </select>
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
        type="text"
        class="input"
        :aria-label="t(key('model'))"
        :placeholder="t(key('model'))"
        :disabled="busy"
        autocomplete="off"
      />
      <p v-if="source === 'catalog' && !loadingModels && models.length === 0" class="text-sm text-gray-500 dark:text-gray-400">
        {{ t(key('catalogUnavailable')) }}
      </p>
    </div>

    <button type="button" class="btn btn-primary" :disabled="busy || !modelID" @click="run">
      {{ t(key(busy ? 'running' : 'run')) }}
    </button>

    <div aria-live="polite">
      <p v-if="errorKey" class="text-sm text-red-700 dark:text-red-300">{{ t(key(errorKey)) }}</p>
      <dl v-if="result" class="space-y-2 rounded-lg bg-gray-50 p-3 text-sm dark:bg-dark-800">
        <div>
          <dt class="font-medium">{{ t(key('actualModel')) }}</dt>
          <dd class="break-all">{{ result.model }}</dd>
        </div>
        <div>
          <dt class="sr-only">{{ t(key('title')) }}</dt>
          <dd class="inline-block rounded-full px-2 py-1 font-medium" :class="verdictClasses[result.verdict]">
            {{ t(key(`verdict.${result.verdict}`)) }}
          </dd>
        </div>
        <div>
          <dt class="font-medium">{{ t(key('httpStatus')) }}</dt>
          <dd>{{ result.http_status || t(key('noResponse')) }}</dd>
        </div>
        <div>
          <dt class="font-medium">{{ t(key('reason')) }}</dt>
          <dd>{{ t(key(`reasons.${result.reason}`)) }}</dd>
        </div>
      </dl>
    </div>
    <p class="text-sm text-gray-500 dark:text-gray-400">{{ t(key('comparison')) }}</p>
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
  accepted: 'bg-green-100 text-green-800 dark:bg-green-950 dark:text-green-300',
  rejected: 'bg-red-100 text-red-800 dark:bg-red-950 dark:text-red-300',
  inconclusive: 'bg-gray-200 text-gray-800 dark:bg-dark-600 dark:text-gray-200'
}
const errorKeys: Record<string, string> = {
  PERSISTENT_PROBE_BUSY: 'busy',
  PERSISTENT_PROBE_ACCOUNT_UNSUPPORTED: 'unsupportedAccount',
  PERSISTENT_PROBE_MODEL_UNSUPPORTED: 'unsupportedModel',
  INVALID_PROBE_MODEL: 'invalidModel'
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
