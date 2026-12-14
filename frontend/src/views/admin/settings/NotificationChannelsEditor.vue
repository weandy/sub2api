<template>
  <section id="notification-channels" tabindex="-1" class="card scroll-mt-36" aria-labelledby="notification-channels-title">
    <header class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-100 px-4 py-4 dark:border-dark-700 sm:px-6">
      <div>
        <h2 id="notification-channels-title" class="text-lg font-semibold text-gray-900 dark:text-white">
          {{ t('admin.settings.notifications.title') }}
        </h2>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t('admin.settings.notifications.description') }}</p>
      </div>
      <div v-if="saved" class="flex flex-wrap gap-2">
        <button type="button" class="btn btn-secondary btn-sm" :disabled="busy" @click="refresh">
          <Icon name="refresh" size="sm" /> {{ t('common.refresh') }}
        </button>
        <button v-for="kind in channelTypes" :key="kind" type="button" class="btn btn-secondary btn-sm"
          :data-test="`add-${kind}`" :disabled="busy" @click="add(kind)">
          <Icon name="plus" size="sm" /> {{ t(`admin.settings.notifications.add.${kind}`) }}
        </button>
      </div>
    </header>
    <div class="space-y-4 p-4 text-sm text-gray-700 dark:text-gray-200 sm:p-6">
      <p v-if="loading" role="status">{{ t('common.loading') }}</p>
      <p v-if="loadFailed" class="flex flex-wrap items-center gap-2 text-red-700 dark:text-red-300" role="alert">
        <Icon name="exclamationCircle" size="sm" /> {{ t('admin.settings.notifications.loadFailed') }}
        <button type="button" class="underline" :disabled="busy" @click="refresh">{{ t('common.tryAgain') }}</button>
      </p>
      <template v-if="saved">
        <p v-if="smtpDirty" class="flex items-start gap-2 text-amber-700 dark:text-amber-300" role="status">
          <Icon name="exclamationTriangle" size="sm" class="shrink-0" /> {{ t('admin.settings.notifications.smtpDirty') }}
        </p>
        <div v-if="!rows.length && saved.data.smtp_configured"
          class="flex flex-wrap items-center justify-between gap-3 rounded-lg bg-gray-50 p-4 dark:bg-dark-700"
          role="status" data-test="smtp-quick-setup">
          <div class="flex min-w-0 items-start gap-2.5">
            <Icon name="mail" size="sm" class="mt-0.5 shrink-0 text-emerald-600 dark:text-emerald-400" />
            <div class="min-w-0">
              <div class="flex flex-wrap items-center gap-2">
                <strong class="text-gray-900 dark:text-white">{{ t('admin.settings.notifications.smtpReadyTitle') }}</strong>
                <span class="rounded-full bg-emerald-50 px-2 py-0.5 text-xs font-medium text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300">
                  {{ t('admin.settings.notifications.smtpReusedBadge') }}
                </span>
              </div>
              <p class="mt-1 text-xs leading-5 text-gray-500 dark:text-gray-400">
                {{ t('admin.settings.notifications.smtpReadyDescription') }}
              </p>
            </div>
          </div>
          <button type="button" class="btn btn-primary btn-sm shrink-0" data-test="quick-add-smtp-email"
            :disabled="busy" @click="addSiteEmail">
            <Icon name="plus" size="sm" /> {{ t('admin.settings.notifications.quickAddEmail') }}
          </button>
        </div>
        <p v-else-if="!rows.length" class="rounded-lg bg-gray-50 p-4 dark:bg-dark-700" role="status">
          {{ t('admin.settings.notifications.emptyNoSmtp') }}
        </p>
        <fieldset v-for="({ draft, original, changed, problem, test, last, testable }, index) in rows"
          :key="draft.key" class="min-w-0 space-y-3 rounded-xl border border-gray-200 p-4 dark:border-dark-600"
          :disabled="busy" :data-test="`channel-${draft.key}`" :aria-label="draft.name || t(`admin.settings.notifications.types.${draft.type}`)">
          <div class="flex flex-wrap items-center justify-between gap-3">
            <div class="flex min-w-0 flex-wrap items-center gap-2">
              <Icon :name="draft.type === 'email' ? 'mail' : 'chat'" size="md" />
              <h3 class="break-all font-semibold text-gray-900 dark:text-white">
                {{ draft.name || t('admin.settings.notifications.new') }} · {{ t(`admin.settings.notifications.types.${draft.type}`) }}
              </h3>
              <span class="rounded-full px-2 py-0.5 text-xs" :class="draft.enabled
                ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300'
                : 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'">
                {{ t(stateLabel(draft, original)) }}
              </span>
              <span v-if="changed" class="text-xs font-medium text-amber-700 dark:text-amber-300">{{ t('admin.settings.notifications.unsaved') }}</span>
            </div>
            <div class="flex items-center gap-3">
              <Toggle v-model="draft.enabled" :disabled="busy || draft.clearToken"
                :aria-label="t('admin.settings.notifications.toggle', { name: draft.name || index + 1 })" />
              <button type="button" class="btn btn-secondary btn-sm text-red-600 dark:text-red-400" data-test="remove-channel" @click="remove(index)">
                <Icon name="trash" size="sm" /> {{ t('common.remove') }}
              </button>
            </div>
          </div>
          <div class="grid gap-3 md:grid-cols-3">
            <div>
              <label class="input-label" :for="`channel-name-${index}`">{{ t('admin.settings.notifications.name') }}</label>
              <input :id="`channel-name-${index}`" v-model="draft.name" form="notification-channels-form" maxlength="64"
                autocomplete="off" type="text" class="input" @keydown.enter.prevent />
              <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.settings.notifications.nameHint') }}</p>
            </div>
            <template v-if="draft.type === 'email'">
              <div>
                <label class="input-label" :for="`channel-source-${index}`">{{ t('admin.settings.notifications.source') }}</label>
                <Select :id="`channel-source-${index}`" v-model="draft.source" :options="sourceOptions"
                  :disabled="busy" :aria-label="t('admin.settings.notifications.source')" />
                <p v-if="!saved.data.ops_available" class="mt-1 text-xs text-amber-700 dark:text-amber-300">
                  {{ t('admin.settings.notifications.reasons.ops_unavailable') }}
                </p>
              </div>
              <div>
                <label class="input-label" :for="`channel-language-${index}`">{{ t('admin.settings.notifications.language') }}</label>
                <Select :id="`channel-language-${index}`" v-model="draft.language" :options="languageOptions"
                  :disabled="busy" :aria-label="t('admin.settings.notifications.language')" />
              </div>
              <div v-if="draft.source === 'direct'" class="md:col-span-3">
                <div class="mb-1 flex flex-wrap items-center justify-between gap-2">
                  <label class="input-label !mb-0" :for="`channel-recipients-${index}`">{{ t('admin.settings.notifications.recipients') }}</label>
                  <div v-if="quickEmails(draft).length" class="flex flex-wrap items-center gap-3 text-xs font-medium">
                    <button v-for="item in quickEmails(draft)" :key="item.kind" type="button"
                      :data-test="`fill-${item.kind}-email`" :disabled="busy"
                      class="text-primary-700 hover:underline disabled:cursor-not-allowed disabled:opacity-50 dark:text-primary-300"
                      @click="appendRecipient(draft, item.email)">
                      + {{ t(`admin.settings.notifications.fill.${item.kind}`) }}
                    </button>
                  </div>
                </div>
                <input :id="`channel-recipients-${index}`" v-model="draft.recipients" form="notification-channels-form"
                  class="input" type="text" autocomplete="off" @keydown.enter.prevent />
              </div>
              <div class="flex flex-wrap items-center justify-between gap-2 text-xs md:col-span-3">
                <p :class="saved.data.smtp_configured ? 'text-gray-500 dark:text-gray-400' : 'text-amber-700 dark:text-amber-300'">
                  {{ t(saved.data.smtp_configured ? 'admin.settings.notifications.smtp' : 'admin.settings.notifications.smtpMissingHint') }}
                  {{ draft.source === 'ops' ? t('admin.settings.notifications.opsHint') : '' }}
                </p>
                <button type="button" class="font-medium text-primary-700 hover:underline dark:text-primary-300" @click="focusTemplates">
                  {{ t('admin.settings.notifications.templates') }} →
                </button>
              </div>
            </template>
            <template v-else>
              <div>
                <label class="input-label" :for="`channel-chat-${index}`">{{ t('admin.settings.notifications.chat') }}</label>
                <input :id="`channel-chat-${index}`" v-model="draft.chatID" form="notification-channels-form"
                  type="text" class="input" autocomplete="off" @keydown.enter.prevent />
              </div>
              <div>
                <label class="input-label" :for="`channel-token-${index}`">{{ t('admin.settings.notifications.token') }}</label>
                <input :id="`channel-token-${index}`" v-model="draft.botToken" form="notification-channels-form" type="password"
                  class="input" autocomplete="new-password" :disabled="draft.clearToken || !saved.data.token_storage_available"
                  :placeholder="original?.token_configured ? t('admin.settings.notifications.keepToken') : ''" @keydown.enter.prevent />
                <label v-if="original?.token_configured" class="mt-2 flex items-center gap-2 text-xs">
                  <input v-model="draft.clearToken" form="notification-channels-form" type="checkbox"
                    class="rounded text-primary-600" @change="clearToken(draft)" />
                  {{ t('admin.settings.notifications.clearToken') }}
                </label>
              </div>
              <div class="space-y-1 text-xs md:col-span-3">
                <p v-if="!saved.data.token_storage_available" class="text-amber-700 dark:text-amber-300" role="status">
                  {{ t('admin.settings.notifications.storage') }}
                </p>
                <p class="flex items-start gap-2 text-amber-700 dark:text-amber-300">
                  <Icon name="exclamationTriangle" size="sm" class="shrink-0" /> {{ t('admin.settings.notifications.groupHint') }}
                </p>
              </div>
            </template>
          </div>
          <p v-if="problem" role="alert" class="flex items-center gap-2 text-xs text-red-700 dark:text-red-300">
            <Icon name="exclamationCircle" size="sm" /> {{ t(problem) }}
          </p>
          <p v-else-if="!changed && original && !original.available" class="flex items-center gap-2 text-xs text-amber-700 dark:text-amber-300">
            <Icon name="exclamationTriangle" size="sm" /> {{ t(notificationReason(original.reason)) }}
          </p>
          <div class="space-y-2 border-t border-gray-100 pt-3 text-xs dark:border-dark-700">
            <div class="flex flex-wrap items-center gap-2" data-test="recent-delivery">
              <strong>{{ t('admin.settings.notifications.delivery') }}</strong>
              <NotificationDeliveryResult v-if="last" :result="last" />
              <span v-else>{{ t('admin.settings.notifications.noDelivery') }}</span>
            </div>
            <div class="flex flex-wrap items-center justify-between gap-2">
              <span :class="changed ? 'text-amber-700 dark:text-amber-300' : 'text-gray-500 dark:text-gray-400'">
                {{ changed ? t('admin.settings.notifications.testDirty') : t('admin.settings.notifications.testHint') }}
              </span>
              <button type="button" class="btn btn-secondary btn-sm" data-test="test-channel"
                :disabled="!testable || test?.sending || busy" @click="testChannel(index)">
                {{ test?.sending ? t('common.sending') : t('admin.settings.notifications.test') }}
              </button>
            </div>
            <div v-if="!changed && (test?.result || test?.error)" role="status" data-test="test-result"
              class="flex flex-wrap items-center gap-2 rounded-lg bg-gray-50 p-3 dark:bg-dark-700">
              <strong>{{ t('admin.settings.notifications.testResult') }}</strong>
              <NotificationDeliveryResult v-if="test.result" :result="test.result" />
              <span v-else-if="test.error" class="flex items-center gap-1 text-red-700 dark:text-red-300">
                <Icon name="exclamationCircle" size="sm" /> {{ t(test.error) }}
              </span>
            </div>
          </div>
        </fieldset>
        <p v-if="removed" role="status" class="text-amber-700 dark:text-amber-300">
          {{ t('admin.settings.notifications.removed', { count: removed }) }}
        </p>
        <p v-if="saveError" role="alert" class="flex items-center gap-2 text-red-700 dark:text-red-300">
          <Icon name="exclamationCircle" size="sm" /> {{ t(saveError) }}
        </p>
        <div class="flex flex-wrap items-center justify-between gap-3">
          <span class="text-xs text-gray-500 dark:text-gray-400" role="status">
            {{ dirty ? t('admin.settings.notifications.dirty') : notice ? t(notice) : '' }}
          </span>
          <div class="flex flex-wrap gap-2">
            <button type="button" data-test="discard-channels" class="btn btn-secondary" :disabled="busy || (!dirty && !conflict)" @click="discard">
              {{ conflict ? t('admin.settings.notifications.reload') : t('admin.settings.notifications.discard') }}
            </button>
            <button type="button" data-test="save-channels" class="btn btn-primary" :disabled="!canSave" @click="save">
              {{ saving ? t('common.saving') : t('admin.settings.notifications.save') }}
            </button>
          </div>
        </div>
      </template>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api'
import type {
  NotificationChannel, NotificationChannelInput, NotificationChannels, NotificationChannelType,
  NotificationResult, Versioned
} from '@/api/admin/notifications'
import type { StepUpController } from '@/composables/useStepUp'
import Icon from '@/components/icons/Icon.vue'
import Select from '@/components/common/Select.vue'
import Toggle from '@/components/common/Toggle.vue'
import { notificationError, notificationReason } from '../notificationFeedback'
import NotificationDeliveryResult from './NotificationDeliveryResult.vue'

const props = defineProps<{
  stepUp: StepUpController
  smtpDirty: boolean
  adminEmail?: string
  smtpFromEmail?: string
}>()
const { t, locale } = useI18n()
const channelTypes = ['email', 'telegram'] as const
const validEmailPattern = /^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$/
const placeholderEmailPattern = /@(?:example\.(?:com|net|org|invalid)|[^@\s]+\.invalid)$/i

function normalizedEmail(value?: string) {
  const trimmed = value?.trim() ?? ''
  return validEmailPattern.test(trimmed) ? trimmed : ''
}

function isPlaceholderEmail(email: string) {
  return placeholderEmailPattern.test(email)
}

const adminRecipient = computed(() => normalizedEmail(props.adminEmail))
const smtpFromRecipient = computed(() => {
  const email = normalizedEmail(props.smtpFromEmail)
  return email && email.toLowerCase() !== adminRecipient.value.toLowerCase() ? email : ''
})
const saved = ref<Versioned<NotificationChannels>>()
const loading = ref(false)
const loadFailed = ref(false)
const saving = ref(false)
const busy = computed(() => saving.value || loading.value)
const saveError = ref('')
const notice = ref('')
const conflict = computed(() => saveError.value === 'admin.settings.notifications.conflict')
const tests = ref(new Map<string, { version: number; sending: boolean; result?: NotificationResult; error?: string }>())
const sourceOptions = computed(() => [
  { value: 'direct', label: t('admin.settings.notifications.direct') },
  { value: 'ops', label: t('admin.settings.notifications.ops'), disabled: !saved.value?.data.ops_available }
])
const languageOptions = computed(() => [
  { value: 'zh', label: t('admin.settings.emailTemplates.localeZh') },
  { value: 'en', label: t('admin.settings.emailTemplates.localeEn') }
])
let nextKey = 0

type Draft = Pick<NotificationChannel, 'type' | 'name' | 'enabled' | 'source' | 'language'> & {
  key: string
  id?: string
  recipients: string
  chatID: string
  botToken: string
  clearToken: boolean
}
function makeDraft(type: NotificationChannelType, original?: NotificationChannel): Draft {
  return {
    key: original?.id ?? `new-${++nextKey}`, id: original?.id, name: original?.name ?? '', type,
    enabled: original?.enabled ?? false, source: original?.source || 'direct',
    language: original?.language || (locale.value.startsWith('zh') ? 'zh' : 'en'),
    recipients: original?.recipients?.join(', ') ?? '', chatID: original?.chat_id ?? '',
    botToken: '', clearToken: false
  }
}
const drafts = ref<Draft[]>([])

function changed(draft: Draft, original?: NotificationChannel) {
  if (!original || draft.name !== original.name || draft.enabled !== original.enabled) return true
  if (draft.type === 'telegram') return draft.chatID !== (original.chat_id ?? '') || !!draft.botToken || draft.clearToken
  return draft.language !== original.language || draft.source !== original.source ||
    (draft.source === 'direct' && draft.recipients !== (original.recipients?.join(', ') ?? ''))
}

function recipients(text: string) {
  return [...new Set(text.split(/[,，;]/).map(address => address.trim()).filter(Boolean))]
}

function quickEmails(draft: Draft) {
  const existing = new Set(recipients(draft.recipients).map(item => item.toLowerCase()))
  const suggestions: Array<{ kind: 'admin' | 'smtp'; email: string }> = []
  if (adminRecipient.value && !existing.has(adminRecipient.value.toLowerCase())) {
    suggestions.push({ kind: 'admin', email: adminRecipient.value })
  }
  if (smtpFromRecipient.value && !existing.has(smtpFromRecipient.value.toLowerCase())) {
    suggestions.push({ kind: 'smtp', email: smtpFromRecipient.value })
  }
  return suggestions
}

function appendRecipient(draft: Draft, email: string) {
  const current = recipients(draft.recipients)
  if (current.some(item => item.toLowerCase() === email.toLowerCase())) return
  draft.recipients = [...current, email].join(', ')
}

function validate(draft: Draft, original?: NotificationChannel) {
  const name = draft.name.trim()
  if (!name || /[@:\r\n]|\d{6}|^[+-]?\d+$/.test(name)) return 'admin.settings.notifications.invalidName'
  if (draft.type === 'telegram') {
    if (draft.chatID.trim() && !/^-?[1-9]\d*$/.test(draft.chatID.trim())) return 'admin.settings.notifications.invalidChat'
    if (draft.chatID.trim() && name.includes(draft.chatID.trim())) return 'admin.settings.notifications.invalidName'
    if (draft.enabled && (!draft.chatID.trim() || !(draft.botToken.trim() || original?.token_configured))) {
      return notificationReason('not_configured')
    }
  } else if (draft.source === 'direct') {
    const emails = recipients(draft.recipients)
    if ((draft.enabled && !emails.length) || /[\r\n]/.test(draft.recipients) ||
        emails.some(email => !/^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$/.test(email))) return 'common.invalidEmail'
  } else if (!saved.value?.data.ops_available && (original?.source !== 'ops' || (draft.enabled && !original.enabled))) {
    return notificationReason('ops_unavailable')
  }
  return ''
}

function stateLabel(draft: Draft, original?: NotificationChannel) {
  if (draft.enabled !== (original?.enabled ?? false)) {
    return draft.enabled ? 'admin.settings.notifications.willEnable' : 'admin.settings.notifications.willDisable'
  }
  return draft.enabled ? 'common.enabled' : 'admin.settings.notifications.disabled'
}

const rows = computed(() => drafts.value.map(draft => {
  const config = saved.value?.data
  const original = config?.channels.find(channel => channel.id === draft.id)
  const modified = changed(draft, original)
  const test = original && tests.value.get(original.id)
  const configured = original?.type === 'email'
    ? config?.smtp_configured && (original.source === 'ops' ? config.ops_available : original.recipients?.length)
    : original?.token_configured && original.chat_id
  return {
    draft, original, changed: modified, problem: modified ? validate(draft, original) : '',
    test: test?.version === original?.version ? test : undefined,
    last: original && config?.last_results?.[original.id],
    testable: !modified && !conflict.value && !loadFailed.value && !!configured &&
      (original?.available || original?.reason === 'disabled')
  }
}))
const removed = computed(() => (saved.value?.data.channels.length ?? 0) - drafts.value.filter(draft => draft.id).length)
const dirty = computed(() => !!removed.value || rows.value.some(row => row.changed))
const canSave = computed(() => !!saved.value && !busy.value && dirty.value && !loadFailed.value &&
  !conflict.value && !rows.value.some(row => row.problem))

function clearTokens() {
  for (const draft of drafts.value) draft.botToken = ''
}

function clearToken(draft: Draft) {
  if (draft.clearToken) {
    draft.botToken = ''
    draft.enabled = false
  }
}

function reset(config: Versioned<NotificationChannels>) {
  clearTokens()
  saved.value = config
  drafts.value = config.data.channels.map(channel => makeDraft(channel.type, channel))
  for (const [id, test] of tests.value) {
    if (!config.data.channels.some(channel => channel.id === id && channel.version === test.version)) tests.value.delete(id)
  }
  saveError.value = ''
}

async function refresh() {
  if (busy.value) return
  loading.value = true
  loadFailed.value = false
  notice.value = ''
  try {
    const config = await adminAPI.notifications.getChannels()
    if (!dirty.value) reset(config)
    else if (config.etag === saved.value?.etag) saved.value = config
    else saveError.value = 'admin.settings.notifications.conflict'
  } catch {
    loadFailed.value = true
  } finally {
    loading.value = false
  }
}

function add(type: NotificationChannelType) {
  drafts.value.push(makeDraft(type))
  nextTick(() => document.getElementById(`channel-name-${drafts.value.length - 1}`)?.focus())
}

function addSiteEmail() {
  const draft = makeDraft('email')
  draft.name = t('admin.settings.notifications.defaultEmailName')
  draft.enabled = true
  if (adminRecipient.value && !isPlaceholderEmail(adminRecipient.value)) {
    draft.recipients = adminRecipient.value
  }
  drafts.value.push(draft)
  const index = drafts.value.length - 1
  nextTick(() => document.getElementById(`channel-recipients-${index}`)?.focus())
}

function remove(index: number) {
  drafts.value[index].botToken = ''
  drafts.value.splice(index, 1)
}

function discard() {
  if (!saved.value || busy.value) return
  const reload = conflict.value
  reset(saved.value)
  notice.value = 'admin.settings.notifications.discarded'
  if (reload) void refresh()
}

function payload(draft: Draft): NotificationChannelInput {
  const { id, name, type, enabled, source, language } = draft
  if (type === 'email') {
    return { id, name, type, enabled, source, language, ...(source === 'direct' && { recipients: recipients(draft.recipients) }) }
  }
  const token = draft.botToken.trim()
  return {
    id, name, type, enabled, chat_id: draft.chatID,
    ...(draft.clearToken ? { clear_token: true } : token && { bot_token: token })
  }
}

async function save() {
  if (!saved.value || !canSave.value) return
  saving.value = true
  saveError.value = notice.value = ''
  const etag = saved.value.etag
  const channels = drafts.value.map(payload)
  try {
    reset(await props.stepUp.run(() => adminAPI.notifications.saveChannels(channels, etag)))
    notice.value = 'admin.settings.notifications.saved'
  } catch (error) {
    saveError.value = notificationError(error, 'admin.settings.notifications.saveFailed')
  } finally {
    clearTokens()
    saving.value = false
  }
}

async function testChannel(index: number) {
  const { original, test, testable } = rows.value[index]
  if (busy.value || !original || !testable || test?.sending) return
  const { id, version } = original
  tests.value.set(id, { version, sending: true })
  try {
    const result = await props.stepUp.run(() => adminAPI.notifications.testChannel(id, version))
    if (tests.value.get(id)?.version === version) tests.value.set(id, { version, sending: false, result })
  } catch (error) {
    if (tests.value.get(id)?.version !== version) return
    const message = notificationError(error, 'admin.settings.notifications.testFailed')
    tests.value.set(id, { version, sending: false, error: message })
    if (message === 'admin.settings.notifications.conflict') saveError.value = message
  }
}

function focusTemplates() {
  document.getElementById('email-template-event')?.focus()
}

onMounted(() => {
  void refresh()
  window.addEventListener('pagehide', clearTokens)
})
onBeforeUnmount(() => {
  window.removeEventListener('pagehide', clearTokens)
  clearTokens()
})
defineExpose({ dirty, saving, refresh })
</script>
