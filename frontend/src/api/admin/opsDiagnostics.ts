import { apiClient } from '../client'

export interface UploadCohort {
  requests: number
  tagged: number
  users: number
  top1?: number
  top3?: number
}

export interface UploadDistribution {
  samples: number
  bands: [number, number, number, number, number]
  matched_users: number
  speed_users: number
  below_1: UploadCohort
  below_0_5: UploadCohort
  ge_60s: UploadCohort
}

export interface UploadProfile {
  edge: string
  size: string
  success: number
  zero_ms: number
  samples: number
  p50_mbps?: number
  p50_read_ms?: number
  compared_users: number
  user_median_mbps?: number
  users_below_1: number
}

export interface UploadTotals {
  profiles?: UploadProfile[]
  requests: number
  success: number
  matched: number
  complete: number
  incomplete: number
  timed: number
  ge_30s: number
  ge_60s: number
  ge_120s: number
  gap_ge_5s: number
  upload?: UploadDistribution
}

export interface IngressObservation {
  cdn: string
  node: string
  http: string
  tls: string
  origin: string
  large: boolean
  requests: number
  non_200: number
  timed: number
  mean_ms: number | null
  slow: number
  users: number
  sessions: number
  paired: number
  delta: number | null
  tool_delta: number | null
  shape_pairs: number
  repeated_pct: number | null
  cache_pairs: number
  drops: number
  account_changes: number
  model_changes: number
  route_changes: number
  tool_changes: number
  known_tools: number
  response_changes: number
  known_responses: number
}

export interface CDNComparison {
  large: boolean
  cloudflare: number
  dooki: number
  pairs: number
  users: number
  visible_pairs: number
  cloudflare_ms: number | null
  dooki_ms: number | null
  cloudflare_visible: number | null
  dooki_visible: number | null
  delta_pct: number | null
}

export type WaitDimension = 'uncached' | 'active' | 'occupancy' | 'growth' | 'repeat'
export interface WaitFactors {
  startup?: { samples: number; with_heartbeat: number; long_gaps_after: Record<string, number>; metrics: Stages }
  size_pairs?: { small: number; large: number; pairs: number; users: number; slower: number; evicted: number; metrics: Stages }
  samples: number
  groups: Record<WaitDimension, Array<{ from: number; metrics: Stages }>>
}
export type WaitScopes = Record<'all' | 'large', WaitFactors>

export interface UploadOverview {
  http11_stalls?: {
    requests: number
    missing: number
    truncated: number
    none: number
    insufficient: number
    irregular: number
    repeated: number
    periodic: number
    both: number
  }
  wait_factors?: WaitScopes
  excluded_probes?: { all: number; large: number }
  upload_coverage?: { linked: number; measured: number; users: number; measured_users: number; since: number; compact_since: number }
  large: UploadTotals
  hours: Record<string, UploadTotals>
  sizes: Record<string, number>
  users: number
  slow_users: number
  user_matched: number
  unmatched_app: number
}

export interface DiagnosticSnapshot<T> {
  hosts?: string[]
  cdn_pairs?: CDNComparison[]
  observations?: IngressObservation[]
  observations_since?: number
  start: number
  end: number
  since: number
  until: number
  parse_errors?: number
  partial: boolean
  outside: boolean
  data: T
}

export interface RequestTiming {
  at: number
  status: number
  complete: boolean | null
  ratio: number | null
  metrics: Record<string, number> | null
}

export type Stages = Record<string, { n: number; p50: number; p95: number; max: number }>
export type TrafficCategory = 'ai' | 'user' | 'admin' | 'system'

export interface SourceGroup {
  host: string
  cdn: string
  edge: string
  peer_country: string
  country: string
  province: string
  city: string
  exit?: string
  source: 'verified' | 'unknown'
  version: number
  isp: string
  asn: number
  kind: string
  category?: TrafficCategory
  automation: boolean
  size: string
  first: number
  last: number
  requests: number
  non_200: number
  slow: number
  received: number
  sent: number
  metrics: Stages
}

export interface SourceReport {
  requests: number
  verified: number
  matched: number
  switches: number
  groups: SourceGroup[]
  truncated: boolean
}

export interface AccessEntry {
  id: number
  at: number
  host: string
  cdn: string
  client_ip: string
  country: string
  province: string
  city: string
  isp: string
  asn: number
  category?: TrafficCategory
  automation: boolean
  method?: string
  path?: string
  user_id?: string | null
  size: string
  status: number
  duration_ms?: number | null
  received?: number
  sent?: number
  read_ms: number | null
  visible_ms: number | null
}

export interface AccessLogPage {
  entries: AccessEntry[]
  next?: string
  total?: number
  unique_ips?: number
  unique_users?: number
  can_view_users?: boolean
}

export interface Views {
  'access-log': AccessLogPage
  sources: SourceReport
  'user-sources': SourceReport
  overview: UploadOverview
  'body-sizes': Record<string, number>
  stages: Stages
  edges: Record<string, UploadTotals>
  shapes: Record<string, Record<string, number>>
  failures: Record<string, number>
  requests: RequestTiming[]
  users: { large: UploadTotals; stages: Stages; profiles?: UploadProfile[] | null }
  upstreams: { requests: number; stages: Stages; wait_factors?: WaitScopes }
}

export const ACCESS_FILTER_IP_HEADER = 'X-Access-Filter-IP'

export async function getDiagnostics<K extends keyof Views>(
  view: K,
  params: Record<string, string>,
  signal: AbortSignal
): Promise<DiagnosticSnapshot<Views[K]>> {
  if (view === 'access-log' && Object.prototype.hasOwnProperty.call(params, 'ip')) {
    const { ip, ...queryParams } = params
    const headers = ip ? { [ACCESS_FILTER_IP_HEADER]: ip } : undefined
    const { data } = await apiClient.get<DiagnosticSnapshot<Views[K]>>(
      '/admin/ops/diagnostics/' + view,
      headers ? { params: queryParams, headers, signal } : { params: queryParams, signal }
    )
    return data
  }
  const { data } = await apiClient.get<DiagnosticSnapshot<Views[K]>>(
    '/admin/ops/diagnostics/' + view, { params, signal }
  )
  return data
}
