import type { DashboardStats, DashboardTrendPoint } from '@/types/api'

export type UsageMetric = 'request_count' | 'total_tokens' | 'total_cost'

// The API returns only occupied buckets, aligned to Unix hours or days.
// Include idle intervals so equal horizontal distances represent equal time.
export function dashboardBuckets(stats: DashboardStats | null) {
  if (!stats?.trend.length) return []

  const hourly = stats.range === 'today'
  const step = (hourly ? 1 : 24) * 3_600_000
  const first = Math.floor(Date.parse(stats.start_time) / step)
  const end = Math.ceil(Date.parse(stats.end_time) / step)
  const points = new Map<number, DashboardTrendPoint>()
  for (const point of stats.trend) {
    points.set(Math.floor(Date.parse(point.bucket_start) / step), point)
  }

  const timeFormat = new Intl.DateTimeFormat(
    'zh-CN',
    hourly
      ? { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }
      : { month: '2-digit', day: '2-digit' },
  )
  return Array.from({ length: end - first }, (_, index) => {
    const bucket = first + index
    const point = points.get(bucket)
    return {
      label: timeFormat.format(bucket * step),
      request_count: point?.request_count ?? 0,
      total_tokens: point?.total_tokens ?? 0,
      total_cost: point?.total_cost ?? 0,
    }
  })
}
