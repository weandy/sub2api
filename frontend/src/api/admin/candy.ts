import { apiClient } from '../client'

export interface CandySettings {
  enabled: boolean
  effort: string
  interval_minutes: number
  first_seconds: number
  second_seconds: number
  window_minutes: number
  cooldown_minutes: number
  estimate_micros: number
}

interface CandyTarget {
  account_id: number
  model: string
  mapped: string
  protocol: string
  auth: string
  version: string
}

export interface CandyRule {
  id: number
  revision: number
  target: CandyTarget
  settings: CandySettings
  state: {
    wrong: number
    first?: string
    last?: string
    passed?: string
    deadline?: string
    next?: string
  }
}

export interface Budget {
  revision: number
  daily_micros: number
  routine_micros: number
}

export interface Overview {
  models: string[]
  rules: CandyRule[]
  prompt: string
  version: string
  budget: Budget
  forecast_micros: number
  defaults: CandySettings
}

export interface Sample {
  key: string
  at: string
  outcome: string
  text: string
}

interface Result {
  id: number
  revision: number
  target: CandyTarget
  effort: string
  at: string
  answer: string
  verdict: string
  reason: string
  confirmed: boolean
  purpose: string
  event_start?: string
  step: number
}

export interface History {
  items: Result[]
  counts: Record<'correct' | 'wrong' | 'unknown' | 'availability' | 'confirmed' | 'diagnostics' | 'followups', number>
  more: boolean
}

const path = (account: number) => `/admin/candy/accounts/${account}`

export const candyAPI = {
  async overview(account: number) {
    return (await apiClient.get<Overview>(path(account))).data
  },
  async saveRule(account: number, model: string, settings: CandySettings, current?: CandyRule) {
    return (await apiClient.put<CandyRule>(path(account) + '/rules', {
      id: current?.id ?? 0, revision: current?.revision ?? 0, model, settings
    })).data
  },
  async saveBudget(budget: Budget) {
    return (await apiClient.put<Budget>('/admin/candy/budget', budget)).data
  },
  async record(rule: CandyRule, mode: 'diagnostic' | 'replay', samples: Sample[]) {
    return (await apiClient.post<Result[]>(path(rule.target.account_id) + '/observations', {
      rule_id: rule.id, revision: rule.revision, model: rule.target.model, mode, samples
    })).data
  },
  async history(rule: CandyRule, days: number, page: number) {
    return (await apiClient.get<History>(path(rule.target.account_id) + '/history', {
      params: { rule_id: rule.id, days, page }
    })).data
  }
}
