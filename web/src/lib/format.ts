export function formatDate(date?: string): string {
  if (!date) return '-'
  const local = new Date(date)
  if (!Number.isFinite(local.getTime())) return '-'
  const pad = (value: number) => String(value).padStart(2, '0')
  return `${local.getFullYear()}-${pad(local.getMonth() + 1)}-${pad(local.getDate())} ${pad(local.getHours())}:${pad(local.getMinutes())}:${pad(local.getSeconds())}`
}

export function formatTime(ms: number): string {
  if (ms < 1000) {
    return `${ms}ms`
  }
  return `${(ms / 1000).toFixed(2)}s`
}

export const percent = (rate: number) => `${(rate * 100).toFixed(2)}%`

export const numberText = (value: number) => value.toLocaleString('en-US')

export function compactNumber(value: number): string {
  if (value >= 1e9) return `${(value / 1e9).toFixed(2)}B`
  if (value >= 1e6) return `${(value / 1e6).toFixed(2)}M`
  if (value >= 1e3) return `${(value / 1e3).toFixed(2)}K`
  return String(value)
}

export function formatMoney(value: number, currency: string): string {
  const unit = currency === 'USD' ? '$' : currency === 'CNY' ? '¥' : currency
  const decimals = value !== 0 && Math.abs(value) < 1 ? 4 : 2
  return (
    unit +
    value.toLocaleString('en-US', {
      minimumFractionDigits: decimals,
      maximumFractionDigits: decimals,
    })
  )
}
