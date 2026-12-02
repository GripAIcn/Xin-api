import TrendChart from '@/components/TrendChart'
import type { ChannelMetricRange, ChannelMetricTrendPoint } from '@/types/api'

interface MetricTrendChartProps {
  points: ChannelMetricTrendPoint[]
  range: ChannelMetricRange
}

const TTFT_COLOR = 'var(--color-chart-2)'
const LATENCY_COLOR = 'var(--color-chart-1)'

// 毫秒展示：>= 1s 转为秒
function formatMs(value: number): string {
  if (value >= 1000) return `${(value / 1000).toFixed(1)}s`
  return `${Math.round(value)}ms`
}

function formatBucket(iso: string, range: ChannelMetricRange): string {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return iso
  const pad = (n: number) => String(n).padStart(2, '0')
  const time = `${pad(date.getHours())}:${pad(date.getMinutes())}`
  if (range === '7d') {
    return `${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${time}`
  }
  return time
}

/**
 * TTFT / 平均延迟双折线图（纯 SVG，无第三方图表依赖）
 */
export default function MetricTrendChart({ points, range }: MetricTrendChartProps) {
  if (points.length === 0) return null

  const samples = points.map((p) => {
    const label = formatBucket(p.bucket_start, range)
    return {
      label,
      title: `${label} · TTFT ${formatMs(p.avg_ttft_ms)} · 平均延迟 ${formatMs(p.avg_latency_ms)}`,
      values: [p.avg_ttft_ms, p.avg_latency_ms],
    }
  })

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center gap-4 text-xs text-muted-foreground">
        <span className="inline-flex items-center gap-1.5">
          <span
            aria-hidden
            className="h-0.5 w-4 rounded-full"
            style={{ backgroundColor: TTFT_COLOR }}
          />
          TTFT
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span
            aria-hidden
            className="h-0.5 w-4 rounded-full"
            style={{ backgroundColor: LATENCY_COLOR }}
          />
          平均延迟
        </span>
      </div>

      <TrendChart
        points={samples}
        colors={[TTFT_COLOR, LATENCY_COLOR]}
        formatValue={formatMs}
        label="TTFT 与平均延迟趋势"
        height={238}
      />
    </div>
  )
}
