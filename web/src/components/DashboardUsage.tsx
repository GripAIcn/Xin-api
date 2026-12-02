import { useMemo, useState } from 'react'
import { ChartColumn, ChevronDown } from 'lucide-react'

import DashboardTrendChart from '@/components/DashboardTrendChart'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { cacheHitRate, dashboardBuckets, ordinaryInput } from '@/lib/dashboard-trend'
import { compactNumber, formatMoney, numberText, percent } from '@/lib/format'
import type { DashboardOverview, DashboardRange, DashboardStats } from '@/types/api'

const metrics = [
  { key: 'request_count', label: '请求量' },
  { key: 'total_tokens', label: 'Token 用量' },
  { key: 'cache_hit_rate', label: '命中率' },
  { key: 'total_cost', label: '费用' },
] as const

type Metric = (typeof metrics)[number]['key']

const tokenSeries = {
  input: { key: 'input_tokens', label: '总输入', color: 'var(--color-primary)' },
  ordinary: { key: 'ordinary_input_tokens', label: '普通输入', color: 'var(--color-primary)' },
  read: { key: 'cached_input_tokens', label: '缓存读取', color: '#159780' },
  write: { key: 'cache_creation_tokens', label: '缓存写入', color: '#d58c19' },
  output: { key: 'output_tokens', label: '输出', color: '#9363d5' },
} as const

function CacheSummary({ overview, loading }: { overview?: DashboardOverview; loading: boolean }) {
  const reads = overview?.cached_input_tokens
  const writes = overview?.cache_creation_tokens
  const rate = cacheHitRate(overview?.input_tokens ?? 0, reads)
  const writeParts = [
    { label: '短时写入', value: overview?.cache_write_short_tokens },
    { label: '长时写入', value: overview?.cache_write_long_tokens },
    { label: '时长未分类', value: overview?.cache_write_unclassified_tokens },
  ]
  return (
    <Card className="min-w-0 gap-0 p-5">
      <h2 className="text-base font-semibold tracking-tight">缓存命中率</h2>
      <p className="mt-1 text-xs text-muted-foreground">缓存读取 Token ÷ 总输入 Token</p>
      {loading ? (
        <Skeleton className="my-5 h-9 w-28" />
      ) : (
        <div className="mt-4 text-4xl font-semibold tracking-tight tabular-nums">
          {rate == null ? '—' : percent(rate)}
        </div>
      )}
      {rate == null && !loading ? (
        <p className="mt-2 text-xs text-muted-foreground">
          {reads == null ? '当前数据未提供缓存明细' : '此时段没有输入 Token'}
        </p>
      ) : (
        <div aria-hidden className="mt-3 h-1.5 overflow-hidden rounded-full bg-muted">
          <div
            className="h-full rounded-full"
            style={{ width: `${(rate ?? 0) * 100}%`, background: tokenSeries.read.color }}
          />
        </div>
      )}
      <dl className="mt-4 divide-y border-y text-sm">
        {[
          { label: '总输入', value: overview?.input_tokens },
          { label: '缓存读取', value: reads },
          { label: '缓存写入', value: writes },
        ].map(({ label, value }) => (
          <div key={label} className="flex items-baseline justify-between gap-3 py-2">
            <dt className="text-muted-foreground">{label}</dt>
            <dd className="font-medium tabular-nums">{value == null ? '—' : numberText(value)}</dd>
          </div>
        ))}
      </dl>
      {writeParts.some((part) => part.value != null) && (
        <details className="group mt-3 text-xs">
          <summary className="flex w-fit cursor-pointer list-none items-center gap-1 font-medium text-foreground focus-visible:outline-2 focus-visible:outline-ring [&::-webkit-details-marker]:hidden">
            缓存写入明细{' '}
            <ChevronDown
              aria-hidden
              className="size-3.5 transition-transform group-open:rotate-180"
            />
          </summary>
          <dl className="mt-2 grid gap-1.5 rounded-md bg-muted/50 p-3 text-muted-foreground">
            {writeParts.map(({ label, value }) => (
              <div key={label} className="flex justify-between gap-2">
                <dt>{label}</dt>
                <dd className="text-foreground tabular-nums">
                  {value == null ? '—' : numberText(value)}
                </dd>
              </div>
            ))}
          </dl>
        </details>
      )}
      <p className="mt-auto pt-3 text-xs leading-relaxed text-muted-foreground">
        含日志中的估算输入量。上游未报告缓存读取时，日志按 0 计。
      </p>
    </Card>
  )
}

export default function DashboardUsage({
  stats,
  range,
  loading,
}: {
  stats: DashboardStats | null
  range: DashboardRange
  loading: boolean
}) {
  const [metric, setMetric] = useState<Metric>('request_count')
  const buckets = useMemo(() => dashboardBuckets(stats), [stats])
  const overview = stats?.overview
  const ordinary = overview ? ordinaryInput(overview) : null
  const unit = range === 'today' ? '小时' : '日'
  const currency = overview?.currency ?? 'CNY'
  // Keep each stack additive. Older responses without cache details can still
  // show the full input/output split for every bucket.
  const hasBreakdown =
    overview?.cached_input_tokens != null &&
    overview.cache_creation_tokens != null &&
    buckets.every((bucket) => bucket.ordinary_input_tokens != null)
  const parts = hasBreakdown
    ? [tokenSeries.ordinary, tokenSeries.read, tokenSeries.write, tokenSeries.output]
    : [tokenSeries.input, tokenSeries.output]
  const labels = buckets.map((bucket) => bucket.label)
  const isTokens = metric === 'total_tokens'
  const isRate = metric === 'cache_hit_rate'
  const seriesName = metric === 'total_cost' ? '费用' : '请求量'
  const color = metric === 'total_cost' ? tokenSeries.output.color : 'var(--color-primary)'
  const moneyOrCount = (value: number) =>
    metric === 'total_cost' ? formatMoney(value, currency) : numberText(value)
  const points =
    metric === 'request_count' || metric === 'total_cost'
      ? buckets.map((bucket) => ({
          label: bucket.label,
          value: bucket[metric],
          title: `${bucket.label} · ${seriesName} ${moneyOrCount(bucket[metric])}`,
        }))
      : []
  const noRate = isRate && buckets.every((bucket) => bucket.cache_hit_rate == null)

  return (
    <div className="grid items-stretch gap-4 @min-[51rem]:grid-cols-[minmax(0,2fr)_minmax(15rem,1fr)]">
      <Card className="min-w-0 gap-0 p-5">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <h2 className="text-base font-semibold tracking-tight">用量趋势</h2>
            <p className="mt-1 text-xs text-muted-foreground">
              按{unit}统计{isTokens && ' · 单位 Token'}
            </p>
          </div>
          <div
            role="group"
            aria-label="趋势指标"
            className="flex max-w-full flex-wrap rounded-lg bg-muted p-1"
          >
            {metrics.map(({ key, label }) => (
              <button
                key={key}
                type="button"
                aria-pressed={metric === key}
                className="rounded-md px-2.5 py-1.5 text-xs font-medium text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:outline-ring aria-pressed:bg-card aria-pressed:text-foreground aria-pressed:shadow-xs"
                onClick={() => setMetric(key)}
              >
                {label}
              </button>
            ))}
          </div>
        </div>
        <div className="my-4 flex flex-wrap items-center justify-between gap-2 border-t pt-3 text-xs text-muted-foreground">
          {isTokens ? (
            <ul aria-label="Token 用量图例" className="flex flex-wrap gap-x-4 gap-y-2">
              {parts.map((part) => (
                <li key={part.key} className="inline-flex items-center gap-1.5">
                  <span
                    aria-hidden
                    className="size-2.5 rounded-xs"
                    style={{ background: part.color }}
                  />
                  {part.label}
                </li>
              ))}
            </ul>
          ) : (
            <span className="inline-flex items-center gap-1.5">
              <span
                aria-hidden
                className="h-0.5 w-4 rounded-full"
                style={{ backgroundColor: isRate ? tokenSeries.read.color : color }}
              />
              {isRate ? '缓存命中率' : seriesName}
              {metric === 'total_cost' && `（${currency}）`}
            </span>
          )}
          {points.length > 0 && (
            <span>
              单{unit}峰值{' '}
              <strong className="ml-1 font-semibold text-foreground tabular-nums">
                {moneyOrCount(Math.max(...points.map((point) => point.value)))}
              </strong>
            </span>
          )}
        </div>
        {loading ? (
          <Skeleton className="h-[232px] w-full" />
        ) : !buckets.length || noRate ? (
          <div className="grid min-h-[232px] place-content-center justify-items-center gap-3 rounded-lg bg-muted/35 text-sm text-muted-foreground">
            <ChartColumn aria-hidden className="size-7" />
            {noRate && buckets.length ? '此时段没有可计算命中率的输入数据' : '此时段暂无请求'}
          </div>
        ) : isTokens ? (
          <DashboardTrendChart
            key={range}
            kind="stacked-bar"
            labels={labels}
            series={parts.map(({ key, label, color }) => ({
              label,
              color,
              values: buckets.map((bucket) => bucket[key]),
            }))}
            formatValue={compactNumber}
            formatPointValue={numberText}
            integerTicks
            ariaLabel="Token 用量堆叠柱状图"
          />
        ) : isRate ? (
          <DashboardTrendChart
            key={range}
            kind="line"
            labels={labels}
            series={[
              {
                label: '缓存命中率',
                color: tokenSeries.read.color,
                values: buckets.map((b) => b.cache_hit_rate),
              },
            ]}
            maxValue={1}
            formatValue={(v) => `${Math.round(v * 100)}%`}
            formatPointValue={percent}
            ariaLabel="缓存命中率趋势"
          />
        ) : (
          <DashboardTrendChart
            key={range}
            data={points}
            color={color}
            formatValue={metric === 'total_cost' ? moneyOrCount : compactNumber}
            integerTicks={metric === 'request_count'}
            ariaLabel={`${seriesName}趋势`}
          />
        )}
        {isTokens && overview && (
          <div className="mt-3 flex flex-wrap items-baseline gap-x-5 gap-y-1 border-t pt-3 text-xs text-muted-foreground">
            <span>
              总输入{' '}
              <strong className="font-medium text-foreground tabular-nums">
                {numberText(overview.input_tokens)}
              </strong>
            </span>
            {ordinary != null && (
              <span title="普通输入 = 总输入 − 缓存读取 − 缓存写入">
                其中普通输入{' '}
                <strong className="font-medium text-foreground tabular-nums">
                  {numberText(ordinary)}
                </strong>
              </span>
            )}
            <span>
              总输出{' '}
              <strong className="font-medium text-foreground tabular-nums">
                {numberText(overview.output_tokens)}
              </strong>
            </span>
            {overview.reasoning_tokens != null && (
              <span>
                其中推理{' '}
                <strong className="font-medium text-foreground tabular-nums">
                  {numberText(overview.reasoning_tokens)}
                </strong>
              </span>
            )}
          </div>
        )}
      </Card>
      <CacheSummary overview={overview} loading={loading} />
    </div>
  )
}
