import { onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { ContentModerationLog, ContentModerationLogInput } from '@/api/admin/riskControl'
import { useAdminComplianceStore } from '@/stores/adminCompliance'
import { useAppStore } from '@/stores/app'
import { riskReviewID } from '@/utils/riskReview'

export function useRiskReview() {
  const route = useRoute()
  const router = useRouter()
  const compliance = useAdminComplianceStore()
  const app = useAppStore()
  const { t } = useI18n()
  const inputDetailRow = ref<ContentModerationLog | null>(null)
  const fullInput = ref<ContentModerationLogInput | null>(null)
  const inputLoadFailed = ref(false)
  const locating = ref(false)
  const reviewNumber = ref('')
  let request: AbortController | null = null

  function clearDetail() {
    request?.abort()
    request = null
    locating.value = false
    fullInput.value = null
    inputLoadFailed.value = false
    inputDetailRow.value = null
  }

  function closeInputDetail() {
    clearDetail()
    if (route.query.log_id !== undefined) {
      void router.replace({ query: { ...route.query, log_id: undefined }, hash: route.hash })
    }
  }

  async function openInputDetail(row: ContentModerationLog) {
    clearDetail()
    inputDetailRow.value = row
    if (!row.flagged || !row.has_full_text) return
    const controller = new AbortController()
    request = controller
    try {
      const input = await adminAPI.riskControl.getLogInput(row.id, controller.signal)
      if (!controller.signal.aborted) fullInput.value = input
    } catch {
      if (!controller.signal.aborted) inputLoadFailed.value = true
    }
  }

  async function locate(raw: unknown) {
    clearDetail()
    const id = riskReviewID(raw)
    if (id === null) {
      app.showError(t('admin.riskControl.invalidRecordID'))
      return
    }
    const controller = new AbortController()
    request = controller
    locating.value = true
    try {
      const { items } = await adminAPI.riskControl.listLogs({ log_id: id, page: 1, page_size: 1 }, controller.signal)
      if (controller.signal.aborted) return
      if (items.length !== 1 || items[0].id !== id) {
        app.showError(t('admin.riskControl.recordUnavailable'))
        return
      }
      await openInputDetail(items[0])
    } catch {
      if (!controller.signal.aborted) app.showError(t('admin.riskControl.logsFailed'))
    } finally {
      if (!controller.signal.aborted) locating.value = false
    }
  }

  function locateByNumber() {
    const id = riskReviewID(reviewNumber.value)
    if (id === null) {
      app.showError(t('admin.riskControl.invalidRecordID'))
      return
    }
    if (route.query.log_id === String(id)) {
      void locate(String(id))
      return
    }
    void router.replace({ query: { ...route.query, log_id: String(id) }, hash: route.hash })
  }

  watch([() => route.query.log_id, () => compliance.shouldShow], ([id, blocked]) => {
    clearDetail()
    if (blocked || id === undefined) return
    reviewNumber.value = riskReviewID(id)?.toString() ?? ''
    void locate(id)
  }, { immediate: true })
  onUnmounted(clearDetail)

  return {
    inputDetailRow, fullInput, inputLoadFailed, openInputDetail, closeInputDetail,
    locating, reviewNumber, locateByNumber, compliance
  }
}
