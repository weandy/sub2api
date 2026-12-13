import { onBeforeUnmount, ref, watch, type Ref } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'

export function useDraftGuard(dirty: Readonly<Ref<boolean>>, saving: Readonly<Ref<boolean>>) {
  const confirming = ref(false)
  let resolve: ((discard: boolean) => void) | undefined

  function decide(discard: boolean) {
    confirming.value = false
    resolve?.(discard)
    resolve = undefined
  }

  function requestLeave() {
    if (saving.value || confirming.value) return false
    if (!dirty.value) return true
    confirming.value = true
    return new Promise<boolean>(finish => { resolve = finish })
  }

  function beforeUnload(event: BeforeUnloadEvent) {
    event.preventDefault()
    event.returnValue = true
  }

  watch(dirty, (value, _, onCleanup) => {
    if (!value) return
    window.addEventListener('beforeunload', beforeUnload)
    onCleanup(() => window.removeEventListener('beforeunload', beforeUnload))
  }, { immediate: true })
  onBeforeRouteLeave(requestLeave)
  onBeforeUnmount(() => decide(false))

  return { confirming, requestLeave, decide }
}
