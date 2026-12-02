import type { EffectiveModelPrice, ModelPrice } from '@/types/api'

export function modelPriceOptions(prices: Pick<ModelPrice, 'id' | 'name' | 'status'>[], selected: string) {
  const options = prices.map((price) => ({
    value: String(price.id),
    label: price.status === 'active' ? price.name : `${price.name}（已禁用）`,
    disabled: price.status !== 'active',
  }))
  if (selected !== '0' && !options.some((option) => option.value === selected)) {
    options.push({ value: selected, label: `当前方案 #${selected}（暂不可选）`, disabled: true })
  }
  return options
}

// Older servers only supply the directly bound name.
export function modelPriceLabel(row: EffectiveModelPrice & { price_name?: string | null }) {
  if (!row.price_source) return row.price_name || '—'
  if (row.price_source === 'unbound') return '未定价'
  const plan = row.effective_price_name ?? `方案 #${row.effective_price_id}（缺失）`
  const state = row.effective_price_status === 'disabled' ? '（已禁用）' : ''
  return `${plan}${state} · ${row.price_source === 'inherited' ? '同名继承' : '直接绑定'}`
}
