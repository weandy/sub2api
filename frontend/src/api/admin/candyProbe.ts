import { apiClient } from '../client'
import type { SimEvent, SimFilter, SimPlan, SimPolicy, SimPreview, SimSettings, Simulation } from './candySimulation'

export interface ProbeSettings extends Omit<SimSettings, 'fixture' | 'scenario' | 'group'> {
  group: number
  identity: 'account' | 'dedicated' | ''
  binding: string
  jitter_percent: number
  question_version?: string
  missing_limit: number
}

export interface ProbePlan extends Omit<SimPlan, 'settings'> {
  settings: ProbeSettings
  account_id: number
  calibrated: boolean
  missing_streak: number
  metering_paused: boolean
  last?: {
    completed_at: string
    verdict: string
    answer: string
    reason: string
    cost_status: string
  }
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

export interface ProbeCosts {
  count: number
  charged: number
  estimated: number
  estimated_count: number
  missing: number
  conservative_micros: number
  measured_micros: number
}

export interface ProbeCostRow extends ProbeCosts {
  day: string
  model: string
  purpose: string
}

interface ProbeAttempt extends Omit<Simulation['history']['items'][number], 'settings'> {
  settings: ProbeSettings
  currency: 'USD' | 'CNY'
  cost_status: 'usage' | 'conservative' | 'overrun' | 'unsent' | ''
  price_version: string
  account_micros: number | null
  usage: {
    input: number
    output: number
    cache_read: number
    cache_write: number
    reasoning: number
    model: string
    tier: string
  } | null
}

export type ProbePolicy = SimPolicy & { currency: 'USD' }

export interface ProbeView {
  can_unfreeze: boolean
  policy: Simulation['policy'] & ProbePolicy
  defaults: ProbeSettings
  plans: ProbePlan[]
  bindings: Record<string, string>
  ledger: Omit<Simulation['ledger'], 'pending'> & {
    summary: ProbeCosts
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
    items: ProbeAttempt[]
    costs: ProbeCostRow[]
  }
}

export interface ShadowSettings {
  revision: number
  enabled: boolean
  sample_percent: number
  drill: boolean
  backup_fresh_minutes: number
  fresh_minutes: number
  min_spare: number
  min_samples: number
}

interface CacheProof {
  hits: number
  total: number
  samples: number
}

export interface ShadowProof {
  plan: number
  revision: number
  event?: number
  confirmed?: string
  deadline?: string
  correct?: string
  mapped?: string
  supply?: {
    version: number
    domain: string
    market: CacheProof
    continuation: CacheProof
    price_micros: number
    limit_micros: number
    measured_at: string
    valid_until: string
    discount_verified: boolean
    baseline: boolean
  }
}

export interface ShadowView {
  drill_assessed: number
  drill_total: number
  drill_switch: number
  drill_unknown: number
  drill_spare: number
  settings: ShadowSettings
  active_revision: number
  updated: string | null
  dropped: number
  total: number
  keep: number
  switch: number
  unknown: number
  items: {
    at: string
    snapshot: string
    settings: ShadowSettings
    entry: string
    group: number
    model?: string
    protocol?: string
    effort?: string
    actual: number
    proposed: number
    outcome: 'switch' | 'keep' | 'unknown'
    reason: string
    drill?: { outcome: 'switch' | 'unknown' | 'keep', proposed: number, reason: string, spare: boolean }
    source: ShadowProof
    order: {
      path: string
      remaining: number
      candidates?: { account: number, known: boolean, used: number, capacity: number, waiting: number }[]
    }
    checks?: { proof: ShadowProof, reason: string }[]
  }[]
}

export function probeAPI(account: number) {
  const base = '/admin/candy/accounts/' + account + '/probes'
  return {
    async shadow(days: number, plan: number) {
      return (await apiClient.get<ShadowView>(base + '/shadow', { params: { days, plan } })).data
    },
    async saveShadow(input: ShadowSettings) {
      await apiClient.put(base + '/shadow', input)
    },
    async view(params: SimFilter) {
      return (await apiClient.get<ProbeView>(base, { params })).data
    },
    async policy(input: ProbePolicy) {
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
