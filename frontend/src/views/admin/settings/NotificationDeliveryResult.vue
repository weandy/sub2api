<template>
  <span class="inline-flex flex-wrap items-center gap-x-2 gap-y-1 text-xs tabular-nums" :class="tone">
    <Icon :name="status === 'accepted' ? 'checkCircle' : 'exclamationTriangle'" size="sm" />
    {{ t(`admin.settings.notifications.results.${status}`) }}
    <span v-if="status !== 'unknown'">{{ t('admin.settings.notifications.counts', { accepted: result.accepted, failed: result.failed }) }}</span>
    <span v-if="result.reason">{{ t(notificationReason(result.reason)) }}</span>
    <time>{{ formatDateTimeToMinute(result.at, locale) }}</time>
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import type { NotificationResult } from '@/api/admin/notifications'
import { formatDateTimeToMinute } from '@/utils/format'
import { notificationReason } from '../notificationFeedback'

const props = defineProps<{ result: NotificationResult }>()
const { t, locale } = useI18n()
const status = computed(() => ['accepted', 'partial', 'failed'].includes(props.result.status) ? props.result.status : 'unknown')
const tone = computed(() => status.value === 'accepted' ? 'text-emerald-700 dark:text-emerald-300'
  : status.value === 'failed' ? 'text-red-700 dark:text-red-300' : 'text-amber-700 dark:text-amber-300')
</script>
