import type { DashboardStats, DashboardTrendPoint } from '@/types/api'

// input_tokens includes both cache reads and cache writes.
export function ordinaryInput(usage: {
  input_tokens: number
  cached_input_tokens?: number | null
  cache_creation_tokens?: number | null
}) {
  const { input_tokens, cached_input_tokens, cache_creation_tokens } = usage
  if (cached_input_tokens == null || cache_creation_tokens == null) return null
  return input_tokens - cached_input_tokens - cache_creation_tokens
}

export function cacheHitRate(input: number, reads: number | null | undefined) {
  return input > 0 && reads != null ? reads / input : null
}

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
      input_tokens: point?.input_tokens ?? 0,
      output_tokens: point?.output_tokens ?? 0,
      ordinary_input_tokens: point ? ordinaryInput(point) : 0,
      cached_input_tokens: point ? (point.cached_input_tokens ?? null) : 0,
      cache_creation_tokens: point ? (point.cache_creation_tokens ?? null) : 0,
      cache_hit_rate: point ? cacheHitRate(point.input_tokens, point.cached_input_tokens) : null,
      total_tokens: point?.total_tokens ?? 0,
      total_cost: point?.total_cost ?? 0,
    }
  })
}
