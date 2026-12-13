<template>
  <section class="space-y-5 text-sm text-gray-900 dark:text-white" data-test="risk-subscription">
    <p v-if="loading" role="status">{{ t('common.loading') }}</p>
    <p v-else-if="loadFailed" class="flex flex-wrap items-center gap-2 text-red-700 dark:text-red-300" role="alert">
      <Icon name="exclamationCircle" size="sm" /> {{ t('admin.riskControl.notifications.loadFailed') }}
      <button type="button" class="underline" @click="load">{{ t('common.tryAgain') }}</button>
    </p>
    <template v-else-if="saved">
      <div class="flex items-center justify-between gap-4 rounded-lg border border-gray-200 p-4 dark:border-dark-600">
        <div>
          <h3 class="font-semibold">{{ t('admin.riskControl.notifications.enable') }}</h3>
          <p class="mt-1 text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t('admin.riskControl.notifications.hint') }}</p>
        </div>
        <Toggle id="admin-notifications-toggle" :model-value="draft.enabled" :disabled="saving"
          :aria-label="t('admin.riskControl.notifications.enable')" @update:model-value="toggle" />
      </div>
      <div v-if="!draft.enabled" class="flex flex-wrap items-center justify-between gap-3 rounded-lg bg-gray-50 p-4 dark:bg-dark-700" role="status">
        <div class="flex items-start gap-2">
          <Icon name="infoCircle" size="sm" class="mt-0.5 shrink-0" />
          <div>
            <strong>{{ t(saved.data.enabled ? 'admin.riskControl.notifications.willDisable' : 'admin.riskControl.notifications.disabled') }}</strong>
            <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
              {{ t('admin.riskControl.notifications.retained', { channels: draft.channel_ids.length, events: draft.events.length }) }}
            </p>
          </div>
        </div>
        <button type="button" class="font-medium text-primary-700 hover:underline dark:text-primary-300"
          :aria-expanded="expanded" aria-controls="retained-notifications" @click="expanded = !expanded">
          {{ t(expanded ? 'admin.riskControl.notifications.hide' : 'admin.riskControl.notifications.show') }}
        </button>
      </div>
      <div v-if="optionsFailed" role="alert" class="flex flex-wrap items-center gap-2 text-red-700 dark:text-red-300">
        <Icon name="exclamationCircle" size="sm" /> {{ t('admin.riskControl.notifications.optionsFailed') }}
        <button type="button" class="underline" :disabled="refreshing" @click="refresh">{{ t('common.tryAgain') }}</button>
      </div>
      <div v-show="draft.enabled || expanded" id="retained-notifications" class="space-y-5" :class="{ 'opacity-75': !draft.enabled }">
        <div>
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-2">
              <h3 id="risk-channels" class="font-semibold">{{ t('admin.riskControl.notifications.channels') }}</h3>
              <span class="rounded-full px-2.5 py-1 text-xs tabular-nums" role="status" data-test="channel-count"
                :class="paused && draft.enabled ? 'bg-amber-50 text-amber-800 dark:bg-amber-900/30 dark:text-amber-300' : 'bg-gray-100 dark:bg-dark-700'">
                {{ t(dirty ? 'admin.riskControl.notifications.pendingCount' : 'admin.riskControl.notifications.count',
                  { selected: draft.channel_ids.length, active: previewEvent ? active.length : 0 }) }}
              </span>
            </div>
            <div class="flex flex-wrap gap-4 text-xs font-medium">
              <button type="button" class="inline-flex items-center gap-1 text-gray-600 hover:underline dark:text-gray-300"
                :disabled="refreshing || saving" @click="refresh">
                <Icon name="refresh" size="sm" :class="{ 'animate-spin': refreshing }" /> {{ t('admin.riskControl.notifications.refresh') }}
              </button>
              <a :href="settingsHref" target="_blank" rel="noopener noreferrer" class="inline-flex items-center gap-1 text-primary-700 hover:underline dark:text-primary-300">
                {{ t('admin.riskControl.notifications.manage') }} <Icon name="externalLink" size="sm" />
              </a>
            </div>
          </div>
          <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.riskControl.notifications.channelHint') }}</p>
          <p v-if="refreshed" class="mt-1 text-xs text-gray-500 dark:text-gray-400" role="status">
            {{ t(dirty ? 'admin.riskControl.notifications.refreshedDraft' : 'admin.riskControl.notifications.refreshed') }}
          </p>
          <div v-if="cards.length" role="group" aria-labelledby="risk-channels" class="mt-3 grid gap-3 md:grid-cols-3">
            <label v-for="card in cards" :key="card.id" :data-state="card.state"
              class="flex min-w-0 items-start gap-3 rounded-lg border p-3 focus-within:ring-2 focus-within:ring-primary-500"
              :class="[card.tone, card.disabled ? 'cursor-not-allowed' : 'cursor-pointer']">
              <input v-model="draft.channel_ids" :value="card.id" :disabled="card.disabled"
                type="checkbox" class="mt-0.5 h-4 w-4 shrink-0 rounded text-primary-600" />
              <span class="min-w-0 flex-1">
                <span class="flex flex-wrap items-center justify-between gap-2">
                  <span class="inline-flex min-w-0 items-center gap-1.5 break-all font-medium">
                    <Icon :name="card.type === 'email' ? 'mail' : card.type === 'telegram' ? 'chat' : 'bell'" size="sm" class="shrink-0" />
                    {{ card.name }}
                  </span>
                  <span class="inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-xs font-medium"
                    :class="card.available ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300'
                      : 'bg-amber-50 text-amber-800 dark:bg-amber-900/30 dark:text-amber-300'">
                    <Icon :name="card.available ? 'checkCircle' : 'exclamationTriangle'" size="xs" /> {{ card.badge }}
                  </span>
                </span>
                <span class="mt-1.5 block text-xs leading-5 text-gray-600 dark:text-gray-300">{{ card.detail }}</span>
              </span>
            </label>
          </div>
          <div v-if="draft.enabled && !optionsFailed && !refreshing && (paused || !available)"
            class="mt-3 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-amber-200 bg-amber-50 p-3 text-xs text-amber-900 dark:border-amber-800 dark:bg-amber-900/20 dark:text-amber-200" role="status">
            <span class="inline-flex items-start gap-2">
              <Icon name="exclamationTriangle" size="sm" class="shrink-0" />
              {{ t(available ? 'admin.riskControl.notifications.paused' : options.length ? 'admin.riskControl.notifications.noneAvailable' : 'admin.riskControl.notifications.empty') }}
            </span>
            <div v-if="!available" class="flex flex-wrap items-center gap-2">
              <a :href="settingsHref" target="_blank" rel="noopener noreferrer" class="btn btn-secondary btn-sm">
                {{ t('admin.riskControl.notifications.restore') }}
              </a>
              <button type="button" class="btn btn-secondary btn-sm" :disabled="saving" @click="turnOff">
                {{ t('admin.riskControl.notifications.turnOff') }}
              </button>
            </div>
          </div>
          <p v-if="draft.enabled && available && !active.length && !optionsFailed && !refreshing"
            role="alert" class="mt-2 flex items-center gap-2 text-xs text-red-700 dark:text-red-300">
            <Icon name="exclamationCircle" size="sm" /> {{ t('admin.riskControl.notifications.needChannel') }}
          </p>
        </div>
        <div>
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h3 id="risk-events" class="font-semibold">{{ t('admin.riskControl.notifications.eventsTitle') }}</h3>
            <button v-if="draft.enabled" type="button" :disabled="saving" data-test="event-preset"
              class="text-xs font-medium text-primary-700 hover:underline dark:text-primary-300" @click="preset">
              {{ t(onlyBan ? 'admin.riskControl.notifications.restoreEvents' : 'admin.riskControl.notifications.onlyBan') }}
            </button>
          </div>
          <p class="mt-1 text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t('admin.riskControl.notifications.eventHint') }}</p>
          <div role="group" aria-labelledby="risk-events" class="mt-2 grid grid-cols-1 gap-2 sm:grid-cols-2 min-[841px]:grid-cols-3">
            <label v-for="event in riskEvents" :key="event"
              class="flex min-h-11 items-center gap-2 rounded-lg border border-gray-200 px-3 py-2 focus-within:ring-2 focus-within:ring-primary-500 dark:border-dark-600 sm:min-h-9 sm:border-transparent sm:dark:border-transparent"
              :class="draft.enabled ? 'cursor-pointer hover:bg-gray-50 dark:hover:bg-dark-700' : 'cursor-not-allowed'">
              <input v-model="draft.events" :value="event" type="checkbox" :disabled="saving || !draft.enabled"
                class="h-4 w-4 shrink-0 rounded text-primary-600" />
              {{ t(`admin.riskControl.notifications.events.${event}`) }}
            </label>
          </div>
          <p v-if="draft.enabled && !draft.events.length" role="alert" class="mt-2 flex items-center gap-2 text-xs text-red-700 dark:text-red-300">
            <Icon name="exclamationCircle" size="sm" /> {{ t('admin.riskControl.notifications.needEvent') }}
          </p>
        </div>
        <div>
          <div class="flex flex-wrap items-center gap-2">
            <h3 class="font-semibold">{{ t('admin.riskControl.notifications.preview') }}</h3>
            <span class="break-all text-xs text-gray-500 dark:text-gray-400" role="status">
              {{ previewEvent ? t('admin.riskControl.notifications.targets', { names: active.map(channel => channel.name).join(' / ') }) : t('admin.riskControl.notifications.noSend') }}
            </span>
          </div>
          <div class="mt-2 rounded-lg border border-gray-100 bg-gray-50 p-4 dark:border-dark-600 dark:bg-dark-700" data-test="safe-preview">
            <template v-if="previewEvent">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <strong>{{ t(previewEvent === 'auto_ban' ? 'admin.riskControl.notifications.banned' : `admin.riskControl.notifications.events.${previewEvent}`) }} #20731</strong>
                <span class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.riskControl.notifications.sampleTime') }}</span>
              </div>
              <p class="mt-2 text-sm tabular-nums">{{ previewFacts }}</p>
              <p class="mt-3 inline-flex items-center gap-1 text-xs font-medium text-primary-700 dark:text-primary-300">
                {{ t('admin.riskControl.notifications.review') }} <Icon name="externalLink" size="xs" />
              </p>
            </template>
            <p v-else role="status">{{ t(!draft.enabled ? 'admin.riskControl.notifications.disabled' : 'admin.riskControl.notifications.previewHint') }}</p>
          </div>
          <p class="mt-2 flex items-start gap-1.5 text-xs leading-5 text-gray-500 dark:text-gray-400">
            <Icon name="lock" size="sm" class="shrink-0" /> {{ t('admin.riskControl.notifications.privacy') }}
          </p>
        </div>
      </div>
      <p v-if="saveError" role="alert" class="flex items-center gap-2 text-sm text-red-700 dark:text-red-300">
        <Icon name="exclamationCircle" size="sm" /> {{ t(saveError) }}
      </p>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import {
  riskEvents, type AdminNotificationSubscription, type NotificationChannelOption, type RiskEvent, type Versioned
} from '@/api/admin/notifications'
import Icon from '@/components/icons/Icon.vue'
import Toggle from '@/components/common/Toggle.vue'
import type { StepUpController } from '@/composables/useStepUp'
import { notificationError, notificationReason } from './notificationFeedback'

const props = defineProps<{ stepUp: StepUpController }>()
const { t } = useI18n()
const settingsHref = `${import.meta.env.BASE_URL}admin/settings?tab=email#notification-channels`
const defaultEvents: RiskEvent[] = ['engine', 'auto_ban']
const saved = ref<Versioned<AdminNotificationSubscription>>()
const draft = ref<AdminNotificationSubscription>({ enabled: false, events: [], channel_ids: [] })
const options = ref<NotificationChannelOption[]>([])
const lastCustomEvents = ref<RiskEvent[]>([...defaultEvents])
const expanded = ref(false)
const loading = ref(false)
const loadFailed = ref(false)
const refreshing = ref(false)
const refreshed = ref(false)
const optionsFailed = ref(false)
const saving = ref(false)
const saveError = ref('')
const notice = ref('')
const conflict = computed(() => saveError.value === 'admin.settings.notifications.conflict')

function sameSet(first: string[], second: string[]) {
  return first.length === second.length && first.every(value => second.includes(value))
}

const dirty = computed(() => {
  const current = saved.value?.data
  return !!current && (current.enabled !== draft.value.enabled ||
    !sameSet(current.events, draft.value.events) || !sameSet(current.channel_ids, draft.value.channel_ids))
})
const onlyBan = computed(() => draft.value.events.length === 1 && draft.value.events[0] === 'auto_ban')
const available = computed(() => options.value.some(option => option.available))
const active = computed(() => options.value.filter(option => option.available && draft.value.channel_ids.includes(option.id)))
const paused = computed(() => draft.value.channel_ids.length > active.value.length)
const previewEvent = computed(() => draft.value.enabled && !optionsFailed.value && active.value.length
  ? riskEvents.find(event => draft.value.events.includes(event)) : undefined)
const canSave = computed(() => !saving.value && !loading.value && !loadFailed.value && !refreshing.value &&
  !optionsFailed.value && !conflict.value && dirty.value && (!draft.value.enabled || !!previewEvent.value))
const canDiscard = computed(() => !saving.value && !loading.value && !refreshing.value && (dirty.value || conflict.value))
const status = computed(() => {
  if (saveError.value || loadFailed.value || optionsFailed.value) return ''
  if (dirty.value) return t('admin.riskControl.notifications.dirty')
  return notice.value ? t(notice.value) : ''
})

const cards = computed(() => {
  const previous = saved.value?.data.channel_ids ?? []
  const missing = optionsFailed.value || refreshing.value ? [] : previous.filter(id => !options.value.some(option => option.id === id))
  const choices = [
    ...options.value,
    ...missing.map((id, index) => ({
      id, name: t('admin.riskControl.notifications.missing', { index: index + 1 }),
      type: null, available: false, reason: 'unavailable'
    }))
  ]
  return choices.map(option => {
    const selected = draft.value.channel_ids.includes(option.id)
    const retained = !option.available && previous.includes(option.id)
    const state = option.available ? (selected ? 'active' : 'idle') : retained ? (selected ? 'paused-kept' : 'paused-removed') : 'unavailable'
    const type = option.type ? t(`admin.settings.notifications.types.${option.type}`) : ''
    const reason = t(notificationReason(option.reason))
    const badge = option.available ? t('common.available') : retained && !selected ? t('admin.riskControl.notifications.removing') : reason
    const detail = [type]
    if (retained && !selected) detail.push(reason, t('admin.riskControl.notifications.reselect'))
    else if (retained) detail.push(t('admin.riskControl.notifications.kept'))
    else if (!option.available) detail.push(t('admin.riskControl.notifications.unselectable'))
    else if (!selected) detail.push(t('admin.riskControl.notifications.unsubscribed'))
    const tone = retained ? 'border-amber-300 bg-amber-50/70 dark:border-amber-700 dark:bg-amber-900/20'
      : selected ? 'border-primary-400 bg-primary-50 dark:border-primary-600 dark:bg-primary-900/20'
        : 'border-gray-200 dark:border-dark-600'
    return {
      id: option.id, name: option.name, type: option.type, available: option.available,
      state, tone, badge, detail: detail.filter(Boolean).join(' · '),
      disabled: !draft.value.enabled || saving.value || optionsFailed.value || (!option.available && !retained)
    }
  })
})

const previewFacts = computed(() => {
  const event = previewEvent.value
  const ban = event === 'auto_ban'
  const upstream = event === 'image_safety' || event === 'cyber_policy'
  const facts = [t('admin.riskControl.notifications.sampleUser'), t(upstream
    ? 'admin.riskControl.notifications.rejected' : ban ? 'admin.riskControl.notifications.banAction' : 'admin.riskControl.notifications.blocked')]
  if (ban) facts.push(t('admin.riskControl.notifications.events.engine'))
  if (event === 'engine' || ban) facts.push(t('admin.riskControl.notifications.score'))
  if (event === 'engine' || event === 'keyword' || ban) facts.push(t('admin.riskControl.notifications.window', { count: ban ? 5 : 3 }))
  return facts.join(' · ')
})

function toggle(enabled: boolean) {
  draft.value.enabled = enabled
  expanded.value = false
}

function turnOff() {
  toggle(false)
  nextTick(() => document.getElementById('admin-notifications-toggle')?.focus())
}

function preset() {
  if (onlyBan.value) draft.value.events = [...lastCustomEvents.value]
  else {
    if (draft.value.events.length) lastCustomEvents.value = [...draft.value.events]
    draft.value.events = ['auto_ban']
  }
}

function reset(config: Versioned<AdminNotificationSubscription>) {
  const { enabled, events, channel_ids } = config.data
  const selected = !enabled && !events.length && !channel_ids.length && config.etag === '"0"' ? defaultEvents : events
  saved.value = { etag: config.etag, data: { enabled, events: [...selected], channel_ids: [...channel_ids] } }
  draft.value = { enabled, events: [...selected], channel_ids: [...channel_ids] }
  expanded.value = false
  saveError.value = ''
}

async function refresh() {
  if (refreshing.value || saving.value || loading.value || !saved.value) return
  refreshing.value = true
  refreshed.value = false
  try {
    const channels = await adminAPI.notifications.listOptions()
    options.value = channels
    const previous = saved.value.data.channel_ids
    draft.value.channel_ids = draft.value.channel_ids.filter(id =>
      previous.includes(id) || channels.some(option => option.id === id && option.available))
    optionsFailed.value = false
    refreshed.value = true
  } catch {
    optionsFailed.value = true
  } finally {
    refreshing.value = false
  }
}

async function load() {
  loading.value = true
  loadFailed.value = false
  try {
    reset(await adminAPI.notifications.getSubscription())
    lastCustomEvents.value = [...defaultEvents]
  } catch {
    loadFailed.value = true
  } finally {
    loading.value = false
  }
  if (!loadFailed.value) {
    await refresh()
    refreshed.value = false
  }
}

async function save() {
  if (!canSave.value || !saved.value) return
  saving.value = true
  saveError.value = notice.value = ''
  const etag = saved.value.etag
  const payload = {
    enabled: draft.value.enabled,
    channel_ids: [...draft.value.channel_ids],
    events: riskEvents.filter(event => draft.value.events.includes(event))
  }
  try {
    reset(await props.stepUp.run(() => adminAPI.notifications.saveSubscription(payload, etag)))
    notice.value = 'admin.riskControl.notifications.saved'
  } catch (error) {
    saveError.value = notificationError(error, 'admin.riskControl.notifications.saveFailed')
  } finally {
    saving.value = false
  }
}

function discard() {
  if (!saved.value || !canDiscard.value) return
  if (conflict.value) {
    void load()
    return
  }
  reset(saved.value)
  notice.value = 'admin.riskControl.notifications.discarded'
}

function onReturn() {
  if (document.visibilityState !== 'hidden') void refresh()
}

watch(dirty, () => { notice.value = '' }, { flush: 'sync' })
onMounted(() => {
  void load()
  window.addEventListener('focus', onReturn)
  document.addEventListener('visibilitychange', onReturn)
})
onBeforeUnmount(() => {
  window.removeEventListener('focus', onReturn)
  document.removeEventListener('visibilitychange', onReturn)
})
defineExpose({ dirty, saving, canSave, canDiscard, conflict, save, discard, status })
</script>
