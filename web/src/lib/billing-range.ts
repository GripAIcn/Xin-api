export type RangeKey = 'today' | '1d' | '7d' | 'week' | '30d' | 'month'

export function resolveRange(key: RangeKey, now = new Date()) {
  const start = new Date(now)
  switch (key) {
    case 'today':
      start.setHours(0, 0, 0, 0)
      break
    case '1d':
      start.setTime(now.getTime() - 24 * 60 * 60 * 1000)
      break
    case '7d':
      start.setTime(now.getTime() - 7 * 24 * 60 * 60 * 1000)
      break
    case 'week': {
      const day = now.getDay() // 0 = 周日
      start.setDate(now.getDate() - (day === 0 ? 6 : day - 1)) // 以周一为一周起点
      start.setHours(0, 0, 0, 0)
      break
    }
    case '30d':
      start.setTime(now.getTime() - 30 * 24 * 60 * 60 * 1000)
      break
    case 'month':
      start.setDate(1)
      start.setHours(0, 0, 0, 0)
      break
  }
  return { start_time: start.toISOString(), end_time: now.toISOString() }
}
