import { useI18n } from 'vue-i18n'
import type { SimSettings } from '@/api/admin/candySimulation'

import type { ProbeSettings } from '@/api/admin/candyProbe'

export function useSimLabels(probe = false) {
  const { t, te } = useI18n()
  return (key: string) => probe && te('admin.candyProbe.' + key)
    ? t('admin.candyProbe.' + key)
    : t((te('admin.candySim.' + key) ? 'admin.candySim.' : 'admin.candy.') + key)
}

export function target(s: SimSettings | ProbeSettings) {
  return ['fixture' in s ? s.fixture : s.binding, s.group, s.model, s.protocol, s.effort].join(' / ')
}

export const money = (n: number) => '¥' + (n / 1000000).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 6 })

export function date(at?: string | null) {
  return at ? new Date(at).toLocaleString(undefined, { timeZone: 'Asia/Shanghai', hour12: false }) : '—'
}
