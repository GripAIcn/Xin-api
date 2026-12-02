import apiClient, { handleApiResponse } from '@/lib/api-client'

export interface ReviewItem {
  request_id: string
  channel_id: number
  user_id: number
  model: string
  created_at: string
  reason: string
  period?: string
  period_start?: string
  period_end?: string
  usage: unknown
  known_usage?: unknown
  known_mode?: string
  pricing: unknown
}
export interface ReviewPage {
  ledger_id: string
  items: ReviewItem[]
  next?: string
}
export interface StatementEvidence {
  scope: 'request' | 'period'
  ledger_id: string
  channel_id: number
  request_id?: string
  period?: string
  reference: string
  start?: string
  end?: string
}
export interface ReviewDecision {
  ledger_id: string
  evidence_id: number
  result: 'verified' | 'partial_charge' | 'zero_charge'
  reason: string
  reported_mode?: string
  input_tokens?: number
  output_tokens?: number
  cached_input_tokens?: number
  cache_write_total_tokens?: number
  cache_write_short_tokens?: number
  cache_write_long_tokens?: number
  cache_write_unclassified_tokens?: number
}
export interface ReviewPreview {
  charged_items?: string
  platform_items?: string
  settle_cost: number
  settle_currency: string
  billing_mode?: string
  input_cost: number
  output_cost: number
  cached_input_cost: number
  cache_creation_cost: number
  currency: string
}
export const listReviews = (channelID?: string, period?: string, after?: string) =>
  apiClient
    .get('/v1/reconciliations', {
      params: { channel_id: channelID || undefined, period: period || undefined, after },
    })
    .then((res) => handleApiResponse<ReviewPage>(res))
export const registerEvidence = (body: StatementEvidence) =>
  apiClient
    .post('/v1/reconciliations/evidence', body)
    .then((res) => handleApiResponse<{ evidence_id: number }>(res))
export const evaluateReview = (id: string, body: ReviewDecision, commit: boolean) =>
  apiClient
    .post(`/v1/reconciliations/${encodeURIComponent(id)}/${commit ? 'close' : 'preview'}`, body)
    .then((res) => handleApiResponse<ReviewPreview>(res))

export interface ClosureAudit {
  request_id: string
  audit_id: number
  actor: string
  closed_at: string
  after: {
    statement_id: number
    statement: StatementEvidence
    evidence: { reason: string }
    review: { usage: unknown; pricing: unknown }
  }
}

export const readClosure = (id: string) =>
  apiClient
    .get(`/v1/reconciliations/${encodeURIComponent(id)}/audit`)
    .then((res) => handleApiResponse<ClosureAudit>(res))
