import { useI18n } from 'vue-i18n'
import type { SimSettings } from '@/api/admin/candySimulation'

export function useSimLabels() {
  const { t, te } = useI18n()
  return (key: string) => t((te('admin.candySim.' + key) ? 'admin.candySim.' : 'admin.candy.') + key)
}

export function target(s: SimSettings) {
  return [s.fixture, s.group, s.model, s.protocol, s.effort].join(' / ')
}

export const money = (n: number) => '¥' + (n / 1000000).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 6 })

export function date(at?: string | null) {
  return at ? new Date(at).toLocaleString(undefined, { timeZone: 'Asia/Shanghai', hour12: false }) : '—'
}
