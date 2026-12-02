import type { ModelPrice } from '@/types/api'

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
