import { apiClient } from '../client'
import type { SimEvent, SimFilter, SimPlan, SimPolicy, SimPreview, SimSettings, Simulation } from './candySimulation'

export interface ProbeSettings extends Omit<SimSettings, 'fixture' | 'scenario' | 'group'> {
  group: number
  binding: string
  jitter_percent: number
}

export interface ProbePlan extends Omit<SimPlan, 'settings'> {
  settings: ProbeSettings
  account_id: number
  calibrated: boolean
}

export interface Preflight extends SimPreview {
  manual_blocked: string
  route: string
  request_id_header: string
  verified_account_at: string | null
  feed_until: string | null
  issuer: string
  until: string | null
}

export interface ProbeView {
  can_unfreeze: boolean
  policy: Simulation['policy']
  defaults: ProbeSettings
  plans: ProbePlan[]
  bindings: Record<string, string>
  ledger: Omit<Simulation['ledger'], 'pending'> & {
    incidents: {
      id: number
      disposition: 'bill_conflict' | 'overrun' | 'unmatched'
      received_at: string
      resolved_by: number | null
      attempt_id: number | null
      account_id: number | null
      day: string | null
      reserved: number | null
      actual: number | null
      micros: number
      binding: string | null
      revoked: boolean
    }[]
    pending: { id: number; account_id: number; intent_at: string; reserved: number }[]
  }
  history: Omit<Simulation['history'], 'items'> & {
    items: (Omit<Simulation['history']['items'][number], 'settings'> & { settings: ProbeSettings })[]
  }
}

export function probeAPI(account: number) {
  const base = '/admin/candy/accounts/' + account + '/probes'
  return {
    async view(params: SimFilter) {
      return (await apiClient.get<ProbeView>(base, { params })).data
    },
    async policy(input: SimPolicy) {
      await apiClient.put(base + '/policy', input)
    },
    async stop(revision: number) {
      return (await apiClient.post<ProbeView>(base + '/stop', { revision })).data
    },
    async unfreeze(revision: number) {
      await apiClient.post(base + '/unfreeze', { revision })
    },
    async preview(settings: ProbeSettings) {
      return (await apiClient.post<Preflight>(base + '/preview', settings)).data
    },
    async plan(settings: ProbeSettings, evidence: string, plan?: ProbePlan, action?: 'archive' | 'pause') {
      return (await apiClient.put<ProbePlan>(base + '/plan', {
        id: plan?.id ?? 0, revision: plan?.revision ?? 0, evidence, settings,
        archive: action === 'archive', pause: action === 'pause'
      })).data
    },
    async diagnose({ id, revision, evidence }: ProbePlan, key: string) {
      return (await apiClient.post<{ id: number }>(base + '/diagnose', { id, revision, evidence, key })).data
    },
    async review(event: SimEvent, label: string) {
      await apiClient.put(base + '/review', { id: event.id, version: event.review_version, label })
    }
  }
}
