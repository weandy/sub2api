<template>
  <div class="grid gap-4 sm:grid-cols-2">
    <div>
      <label class="input-label">{{ t('admin.accounts.openai.cachePolicy') }}</label>
      <Select v-model="cacheMode" :options="cacheOptions" />
      <p class="mt-1 text-xs text-gray-500">{{ t('admin.accounts.openai.cachePolicyHint') }}</p>
    </div>
    <div>
      <label class="input-label">{{ t('admin.accounts.openai.compactionPolicy') }}</label>
      <Select v-model="compactionMode" :options="compactionOptions" />
      <p class="mt-1 text-xs text-gray-500">{{ t('admin.accounts.openai.compactionPolicyHint') }}</p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'

const { t } = useI18n()
const cacheMode = defineModel<string>('cacheMode', { required: true })
const compactionMode = defineModel<string>('compactionMode', { required: true })
const cacheOptions = computed(() => [
  { value: 'passthrough', label: t('admin.accounts.openai.cachePass') },
  { value: 'implicit', label: t('admin.accounts.openai.cacheImplicit') },
  { value: 'legacy', label: t('admin.accounts.openai.cacheLegacy') },
])
const compactionOptions = computed(() => [
  { value: 'supported', label: t('admin.accounts.openai.compactionNormal') },
  { value: 'input_only', label: t('admin.accounts.openai.compactionInput') },
  { value: 'unsupported', label: t('admin.accounts.openai.compactionNone') },
])
</script>
