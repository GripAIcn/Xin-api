import type { PricePlanState, PriceRule } from '@/types/api'

export const rateLabels = {
  input_price: '输入',
  output_price: '输出',
  cached_input_price: '缓存读取',
  cache_write_short_price: '短时缓存写入',
  cache_write_long_price: '长时缓存写入',
} as const

export const rateKeys = Object.keys(rateLabels) as (keyof typeof rateLabels)[]
type Rates = Record<keyof typeof rateLabels, string>

export const modeLabels: Record<string, string> = {
  openai_priority: 'GPT Priority',
  openai_flex: 'GPT Flex',
  openai_ultrafast: 'GPT UltraFast',
  anthropic_fast: 'Claude Fast',
}

export interface TierDraft {
  minimum: string
  rates: Rates
  modes: Record<string, string>
  legacyWrite: string | null
  splitPrices: boolean
}

export function emptyTier(minimum = '0'): TierDraft {
  return {
    minimum,
    rates: {
      input_price: '',
      output_price: '',
      cached_input_price: '',
      cache_write_short_price: '',
      cache_write_long_price: '',
    },
    modes: {},
    legacyWrite: null,
    splitPrices: true,
  }
}

export function pricePlanState(plan: PricePlanState): PricePlanState {
  return { name: plan.name, currency: plan.currency, status: plan.status, rules: plan.rules }
}

export function editTiers(rules: PriceRule[]): TierDraft[] {
  return rules
    .filter((r) => r.service_mode === 'standard')
    .sort((a, b) => a.tier_min_input_tokens - b.tier_min_input_tokens)
    .map((r) => {
      const draft = emptyTier(String(r.tier_min_input_tokens))
      for (const key of rateKeys) draft.rates[key] = r[key] ?? r.cache_creation_price ?? ''
      draft.legacyWrite = r.cache_creation_price
      draft.splitPrices = r.cache_write_short_price !== null
      for (const mode of rules) {
        if (
          mode.tier_min_input_tokens === r.tier_min_input_tokens &&
          mode.service_mode !== 'standard'
        ) {
          draft.modes[mode.service_mode] = mode.mode_multiplier
        }
      }
      return draft
    })
}

const validRate = /^\d{1,12}(\.\d{1,8})?$/
const validMultiplier = /^\d{1,8}(\.\d{1,4})?$/

export function buildPriceRules(tiers: TierDraft[]): PriceRule[] {
  return tiers.flatMap((t, i) => {
    if (
      !/^\d+$/.test(t.minimum) ||
      !Number.isSafeInteger(Number(t.minimum)) ||
      (i ? Number(t.minimum) <= 0 : Number(t.minimum) !== 0)
    )
      throw new Error('请填写有效的上下文下界')
    for (const key of rateKeys) {
      if (!validRate.test(t.rates[key]))
        throw new Error(`请填写${rateLabels[key]}单价，最多 8 位小数；免费请填 0`)
    }
    const min = Number(t.minimum)
    const oldSingle =
      !t.splitPrices &&
      tiers.length === 1 &&
      !Object.keys(t.modes).length &&
      t.rates.cache_write_short_price === t.rates.cache_write_long_price
    const standard: PriceRule = {
      tier_min_input_tokens: min,
      service_mode: 'standard',
      mode_multiplier: '1',
      ...t.rates,
      cache_creation_price: oldSingle
        ? t.rates.cache_write_short_price
        : (t.legacyWrite ?? t.rates.cache_write_short_price),
      cache_write_short_price: oldSingle ? null : t.rates.cache_write_short_price,
      cache_write_long_price: oldSingle ? null : t.rates.cache_write_long_price,
    }
    return [
      standard,
      ...Object.entries(t.modes).map(([mode, multiplier]) => {
        if (!validMultiplier.test(multiplier))
          throw new Error(`请填写 ${modeLabels[mode] ?? mode} 的倍率，最多 4 位小数`)
        return {
          tier_min_input_tokens: min,
          service_mode: mode,
          mode_multiplier: multiplier,
          input_price: null,
          output_price: null,
          cached_input_price: null,
          cache_creation_price: null,
          cache_write_short_price: null,
          cache_write_long_price: null,
        }
      }),
    ]
  })
}

// Use integer coefficients so a 12-place effective price is displayed exactly.
export function effectiveRate(rate: string, multiplier: string): string {
  if (!validRate.test(rate) || !validMultiplier.test(multiplier)) return '—'
  const digits = (rate.split('.')[1]?.length ?? 0) + (multiplier.split('.')[1]?.length ?? 0)
  const product = (BigInt(rate.replace('.', '')) * BigInt(multiplier.replace('.', '')))
    .toString()
    .padStart(digits + 1, '0')
  if (!digits) return product
  const fraction = product.slice(-digits).replace(/0+$/, '')
  return product.slice(0, -digits) + (fraction ? '.' + fraction : '')
}
