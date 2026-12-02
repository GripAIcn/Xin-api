import type { ChannelModelStatus, UpdateChannelModelRequest } from '@/types/api'

interface ModelFormValues {
  name: string
  upstream_model: string
  context_length: string
  max_output_tokens: string
  capabilities: string
  status: ChannelModelStatus
  model_price_id: string
  ratio: string
}

interface OriginalPricing {
  model_price_id?: number | null
  ratio: number
}

function optionalNumber(value: string) {
  if (!value.trim()) return undefined
  const num = Number(value)
  return Number.isFinite(num) ? num : undefined
}

export function buildModelPayload(values: ModelFormValues, original?: OriginalPricing): UpdateChannelModelRequest {
  const payload: UpdateChannelModelRequest = {
    name: values.name.trim(),
    upstream_model: values.upstream_model.trim(),
    context_length: optionalNumber(values.context_length),
    max_output_tokens: optionalNumber(values.max_output_tokens),
    capabilities: values.capabilities.split(',').map(s => s.trim()).filter(Boolean),
    status: values.status,
  }
  const priceID = optionalNumber(values.model_price_id) ?? 0
  const ratio = optionalNumber(values.ratio) ?? (priceID > 0 ? 1 : original?.ratio)
  if (!original) {
    if (priceID > 0) payload.model_price_id = priceID
    if (ratio !== undefined) payload.ratio = ratio
    return payload
  }

  const originalID = original.model_price_id ?? 0
  if (priceID !== originalID) payload.model_price_id = priceID
  if (ratio !== original.ratio) payload.ratio = ratio
  if (priceID !== originalID || ratio !== original.ratio) {
    payload.expected_pricing = { model_price_id: originalID, ratio: original.ratio }
  }
  return payload
}
