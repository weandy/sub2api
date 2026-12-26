<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import { useAdminSettingsStore } from '@/stores'
import OpsAccessSources from './components/OpsAccessSources.vue'
import OpsRequestDiagnostics from './components/OpsRequestDiagnostics.vue'

const route = useRoute()
const router = useRouter()
const { t } = useI18n()
const settings = useAdminSettingsStore()
const initialized = ref(false)
const ready = computed(() => initialized.value && (settings.loaded || !settings.loading))

onMounted(async () => {
  await settings.fetch()
  initialized.value = true
})

watch([ready, () => settings.opsMonitoringEnabled], ([loaded, enabled]) => {
  if (loaded && !enabled) void router.replace('/admin/settings')
})

const lookup = computed(() => {
  const { user_id: user, account_id: account } = route.query
  if (user === undefined && account === undefined) return undefined
  if (route.name === 'AdminOpsSources' && account !== undefined) return null
  if (user !== undefined && account !== undefined) return null
  const id = user === undefined ? account : user
  if (typeof id !== 'string' || !/^[1-9]\d{0,18}$/.test(id)) return null
  if (id.length === 19 && id > '9223372036854775807') return null
  return { mode: user === undefined ? 'upstreams' : 'users', id } as const
})
</script>

<template>
  <AppLayout>
    <div v-if="!ready" role="status" class="card p-6">{{ t('opsDiagnostics.loading') }}</div>
    <template v-else-if="settings.opsMonitoringEnabled">
      <div v-if="lookup === null" class="card p-6" role="alert">
        {{ t('opsDiagnostics.invalidLink') }}
        <RouterLink class="text-primary-600" to="/admin/ops/diagnostics">{{ t('opsDiagnostics.title') }}</RouterLink>
      </div>
      <OpsAccessSources
        v-else-if="route.name === 'AdminOpsSources'"
        :key="route.fullPath"
        :initial-user="lookup?.id"
      />
      <OpsRequestDiagnostics
        v-else
        :key="route.fullPath"
        :initial-lookup="lookup"
      />
    </template>
  </AppLayout>
</template>
