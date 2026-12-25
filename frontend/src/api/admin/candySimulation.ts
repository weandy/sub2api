import { apiClient } from '../client'
import type { Budget, CandySettings } from './candy'

export interface SimSettings extends CandySettings {
  fixture: string
  group: string
  model: string
  protocol: string
  scenario: string
  offset: number
  timeout: number
  output: number
  limit: number
}

export interface SimPolicy extends Budget {
  enabled: boolean
  auto: boolean
  manual: boolean
  concurrency: number
  pending_hours: number
}

export interface SimPlan {
  id: number
  revision: number
  settings: SimSettings
  state: { wrong: number; passed?: string; deadline?: string; cooldown?: string }
  next_at: string | null
  evidence: string
  blocked: string
  archived: boolean
}

export interface SimPreview {
  evidence: string
  version: string
  binding: string
  mapped: string
  reserve: number
  blocked: string
}

interface Attempt {
  id: number
  plan_id: number
  revision: number
  event_id?: number
  settings: SimSettings
  evidence: string
  step: number
  created_at: string
  sent_at: string | null
  completed_at: string | null
  purpose: string
  verdict: string
  reason: string
  answer: string
  transport_reason: string
  replay_of: number | null
  reserved: number
  actual: number | null
}

export interface SimEvent {
  id: number
  status: string
  first_at: string
  deadline: string
  confirmed_at: string | null
  passed_at: string | null
  reason: string
  label: string
  review_version: number
}

export interface SimFilter {
  question_version?: string
  plan: number
  revision: number
  purpose: string
  event: number
  days: number
  page: number
}

export interface Simulation {
  policy: SimPolicy & { epoch: number; frozen: string }
  defaults: SimSettings
  scenarios: string[]
  plans: SimPlan[]
  ledger: {
    today: string
    now: string
    days: { day: string; settled: number; pending: number; routine_settled: number; routine_pending: number }[]
    pending: { id: number; intent_at: string; reserved: number; fixture: string; transport_reason: string }[]
    inflight: number
    held: number
    cancelled: number
  }
  history: Record<'total' | 'correct' | 'wrong' | 'unknown' | 'availability' | 'skipped' | 'confirmed' | 'diagnostics' | 'followups', number> & {
    items: Attempt[]
    events: SimEvent[]
  }
}

const base = '/admin/candy/simulation'

export const simulationAPI = {
  async available() {
    return (await apiClient.get<{ available: boolean }>(base + '/status')).data.available
  },
  async view(params: SimFilter) {
    return (await apiClient.get<Simulation>(base, { params })).data
  },
  async policy(policy: SimPolicy) {
    await apiClient.put(base + '/policy', policy)
  },
  async stop(revision: number) {
    return (await apiClient.post<Simulation>(base + '/stop', { revision })).data
  },
  async acknowledge(revision: number) {
    await apiClient.post(base + '/acknowledge', { revision })
  },
  async receipt(id: number) {
    await apiClient.post(base + '/receipt', { id })
  },
  async preview(settings: SimSettings) {
    return (await apiClient.post<SimPreview>(base + '/preview', settings)).data
  },
  async plan(settings: SimSettings, plan?: SimPlan, archive = false) {
    return (await apiClient.put<SimPlan>(base + '/plan', {
      settings, id: plan?.id ?? 0, revision: plan?.revision ?? 0, archive
    })).data
  },
  async diagnose({ id, revision, evidence }: SimPlan, key: string) {
    return (await apiClient.post<{ id: number }>(base + '/diagnose', { id, revision, evidence, key })).data
  },
  async review(event: SimEvent, label: string) {
    await apiClient.put(base + '/review', { id: event.id, version: event.review_version, label })
  }
}
