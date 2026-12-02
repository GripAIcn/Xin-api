import { useEffect, useMemo, useState } from 'react'
import {
  Activity,
  CalendarDays,
  ChartNoAxesCombined,
  CircleCheck,
  CircleAlert,
  Coins,
  Globe2,
  Hash,
  RefreshCw,
  Timer,
  UserRound,
} from 'lucide-react'

import { DashboardRanking } from '@/components/DashboardRankings'
import DashboardTrendChart from '@/components/DashboardTrendChart'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { dashboardBuckets, type UsageMetric } from '@/lib/dashboard-trend'
import { compactNumber, formatMoney, formatTime, numberText, percent } from '@/lib/format'
import { cn } from '@/lib/utils'
import { useAuthStore } from '@/stores/auth'
import { useDashboardStore } from '@/stores/dashboard'
import type { DashboardRange, DashboardStats } from '@/types/api'

const ranges: { value: DashboardRange; label: string }[] = [
  { value: 'today', label: '今日' },
  { value: '7d', label: '近 7 天' },
  { value: '30d', label: '近 30 天' },
]

const metrics = {
  request_count: { label: '请求量', color: 'var(--color-primary)' },
  total_tokens: { label: 'Token 用量', color: 'var(--color-chart-2)' },
  total_cost: { label: '费用', color: 'var(--color-violet-500)' },
} satisfies Record<UsageMetric, { label: string; color: string }>

const day = new Intl.DateTimeFormat('zh-CN', { month: 'short', day: 'numeric' })
const time = new Intl.DateTimeFormat('zh-CN', {
  hour: '2-digit',
  minute: '2-digit',
  hourCycle: 'h23',
})

function periodText(stats: DashboardStats) {
  const start = new Date(stats.start_time)
  const end = new Date(stats.end_time)
  if (start.toDateString() === end.toDateString()) {
    return `${day.format(start)} ${time.format(start)} – ${time.format(end)}`
  }
  return `${day.format(start)} ${time.format(start)} – ${day.format(end)} ${time.format(end)}`
}

export default function DashboardView() {
  const isAdmin = useAuthStore((s) => s.isAdmin)
  const { range, stats, loading, error, setRange, fetchStats } = useDashboardStore()
  const [metric, setMetric] = useState<UsageMetric>('request_count')

  useEffect(() => {
    void fetchStats(range)
  }, [fetchStats, range])

  const buckets = useMemo(() => dashboardBuckets(stats), [stats])
  const overview = stats?.overview
  const ttftSamples = overview?.ttft_sample_count
  const hasTTFT = ttftSamples === undefined ? (overview?.avg_ttft_ms ?? 0) > 0 : ttftSamples > 0
  const currency = overview?.currency ?? 'CNY'
  const awaitingData = !stats && !error
  const ScopeIcon = isAdmin ? Globe2 : UserRound
  const unit = range === 'today' ? '小时' : '日'
  const selected = metrics[metric]
  const displayValue = (value: number) =>
    metric === 'total_cost' ? formatMoney(value, currency) : numberText(value)
  const points = buckets.map((bucket) => ({
    label: bucket.label,
    value: bucket[metric],
    title: `${bucket.label} · ${selected.label} ${displayValue(bucket[metric])}`,
  }))
  const peak = Math.max(0, ...points.map((point) => point.value))
  const requestPeak = Math.max(0, ...buckets.map((bucket) => bucket.request_count))

  const cards = [
    {
      label: '成功率',
      icon: CircleCheck,
      color: 'text-emerald-700 bg-emerald-500/10 dark:text-emerald-400',
      value: overview?.request_count ? percent(overview.success_rate) : '—',
      detail:
        overview &&
        `${numberText(overview.success_count)} 成功 · ${numberText(overview.error_count)} 失败`,
    },
    {
      label: 'Token 用量',
      icon: Hash,
      color: 'text-teal-700 bg-teal-500/10 dark:text-teal-400',
      value: overview && compactNumber(overview.total_tokens),
      detail:
        overview &&
        `输入 ${compactNumber(overview.input_tokens)} · 输出 ${compactNumber(overview.output_tokens)}`,
    },
    {
      label: '累计费用',
      icon: Coins,
      color: 'text-violet-700 bg-violet-500/10 dark:text-violet-400',
      value: overview && formatMoney(overview.total_cost, currency),
      detail: `结算币种 ${currency}`,
    },
    {
      label: '平均首字时间',
      icon: Timer,
      color: 'text-amber-700 bg-amber-500/10 dark:text-amber-400',
      value: overview && hasTTFT ? formatTime(Math.round(overview.avg_ttft_ms)) : '—',
      detail:
        hasTTFT && ttftSamples !== undefined
          ? `基于 ${numberText(ttftSamples)} 次请求`
          : hasTTFT
            ? '收到首个 Token 的耗时'
            : '暂无首字时间样本',
    },
  ]

  return (
    <div className="@container mx-auto w-full max-w-[100rem] space-y-5">
      <header className="flex flex-wrap items-center justify-between gap-x-5 gap-y-3">
        <div>
          <h1 className="text-[1.75rem] leading-tight font-semibold tracking-tight">用量概览</h1>
          <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
            <span className="inline-flex items-center gap-1.5">
              <ScopeIcon aria-hidden className="size-3.5" />
              {isAdmin ? '全平台数据' : '我的账户'}
            </span>
            {stats && (
              <span className="inline-flex items-center gap-1.5">
                <CalendarDays aria-hidden className="size-3.5" />
                {periodText(stats)}
              </span>
            )}
          </div>
        </div>
        <div className="flex items-center gap-2">
          <div
            role="group"
            aria-label="统计时间范围"
            className="inline-flex rounded-lg border bg-card p-1"
          >
            {ranges.map((item) => (
              <button
                key={item.value}
                type="button"
                aria-pressed={range === item.value}
                className="rounded-md px-3 py-1.5 text-xs font-medium text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:outline-ring aria-pressed:bg-primary/10 aria-pressed:text-primary"
                onClick={() => setRange(item.value)}
              >
                {item.label}
              </button>
            ))}
          </div>
          <Button
            type="button"
            variant="outline"
            size="icon"
            aria-label="刷新仪表盘"
            title="刷新仪表盘"
            disabled={loading}
            onClick={() => void fetchStats(range)}
          >
            <RefreshCw
              aria-hidden
              className={cn('size-4', loading && 'motion-safe:animate-spin')}
            />
          </Button>
        </div>
      </header>

      {error && (
        <div
          role="alert"
          className="flex flex-wrap items-center gap-3 rounded-xl border border-destructive/25 bg-card px-4 py-3 text-sm"
        >
          <CircleAlert aria-hidden className="size-5 shrink-0 text-destructive" />
          <div className="min-w-0 flex-1">
            <p className="font-semibold">
              {stats ? '刷新失败，当前显示上次数据' : '仪表盘加载失败'}
            </p>
            <p className="mt-0.5 text-xs break-words text-muted-foreground">{error}</p>
          </div>
          <Button variant="outline" size="sm" onClick={() => void fetchStats(range)}>
            重试
          </Button>
        </div>
      )}

      {(stats || !error) && (
        <>
          <section
            aria-label="核心指标"
            aria-busy={awaitingData}
            className="grid grid-cols-2 gap-3 @min-[38rem]:grid-cols-3 @min-[58rem]:grid-cols-[1.28fr_repeat(4,minmax(0,1fr))]"
          >
            <div className="col-span-2 flex min-w-0 flex-col justify-between gap-3 overflow-hidden rounded-xl border border-blue-600 bg-linear-to-br from-blue-600 to-blue-800 p-4 text-white dark:border-blue-700 dark:from-blue-700 dark:to-blue-900 @min-[38rem]:col-span-1 @min-[38rem]:row-span-2 @min-[58rem]:row-span-1">
              <div className="flex items-center gap-2 text-sm font-medium">
                <span className="grid size-7 place-items-center rounded-lg bg-white/15">
                  <Activity aria-hidden className="size-4" />
                </span>
                请求总数
              </div>
              {awaitingData ? (
                <Skeleton className="h-9 w-20 bg-white/20" />
              ) : (
                <p
                  className="text-3xl leading-tight font-semibold tabular-nums tracking-tight [overflow-wrap:anywhere]"
                  title={numberText(overview?.request_count ?? 0)}
                >
                  {numberText(overview?.request_count ?? 0)}
                </p>
              )}
              <div className="flex items-end justify-between gap-2">
                <span className="text-xs text-blue-100">按{unit}统计</span>
                {requestPeak > 0 && (
                  <div aria-hidden className="flex h-6 w-2/5 max-w-24 items-end gap-px">
                    {buckets.map((bucket, index) => (
                      <span
                        key={index}
                        className="min-w-0 flex-1 rounded-t-[2px] bg-white/60"
                        style={{ height: `${(bucket.request_count / requestPeak) * 100}%` }}
                      />
                    ))}
                  </div>
                )}
              </div>
            </div>
            {cards.map(({ label, icon: Icon, color, value, detail }) => (
              <Card key={label} className="min-w-0 gap-3 p-4">
                <div className="flex items-center gap-2 text-sm font-medium">
                  <span className={cn('grid size-7 shrink-0 place-items-center rounded-lg', color)}>
                    <Icon aria-hidden className="size-4" />
                  </span>
                  {label}
                </div>
                {awaitingData ? (
                  <Skeleton className="h-8 w-3/4" />
                ) : (
                  <p className="text-2xl leading-tight font-semibold tabular-nums tracking-tight [overflow-wrap:anywhere]">
                    {value}
                  </p>
                )}
                <p className="mt-auto min-h-4 text-xs leading-4 break-words text-muted-foreground">
                  {awaitingData ? <span className="sr-only">加载中</span> : detail}
                </p>
              </Card>
            ))}
          </section>

          <div
            className={cn(
              'grid items-stretch gap-4',
              isAdmin && '@min-[54rem]:grid-cols-[minmax(0,1.8fr)_minmax(16rem,1fr)]',
            )}
          >
            <Card className="min-w-0 gap-0 p-5">
              <div className="flex flex-wrap items-start justify-between gap-3">
                <div>
                  <h2 className="text-base font-semibold tracking-tight">用量趋势</h2>
                  <p className="mt-1 text-xs text-muted-foreground">按{unit}统计</p>
                </div>
                <div
                  role="group"
                  aria-label="趋势指标"
                  className="inline-flex rounded-lg bg-muted p-1"
                >
                  {(Object.keys(metrics) as UsageMetric[]).map((key) => (
                    <button
                      key={key}
                      type="button"
                      aria-pressed={metric === key}
                      className="rounded-md px-2.5 py-1 text-xs font-medium text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:outline-ring aria-pressed:bg-card aria-pressed:text-foreground aria-pressed:shadow-xs"
                      onClick={() => setMetric(key)}
                    >
                      {metrics[key].label}
                    </button>
                  ))}
                </div>
              </div>
              <div className="my-4 flex flex-wrap items-center justify-between gap-2 border-t pt-3 text-xs text-muted-foreground">
                <span className="inline-flex items-center gap-1.5">
                  <span
                    aria-hidden
                    className="h-0.5 w-4 rounded-full"
                    style={{ backgroundColor: selected.color }}
                  />
                  {selected.label}
                  {metric === 'total_cost' && `（${currency}）`}
                </span>
                {points.length > 0 && (
                  <span>
                    单{unit}峰值{' '}
                    <strong className="ml-1 font-semibold text-foreground tabular-nums">
                      {displayValue(peak)}
                    </strong>
                  </span>
                )}
              </div>
              {awaitingData ? (
                <Skeleton className="h-[232px] w-full" />
              ) : points.length ? (
                <DashboardTrendChart
                  key={range}
                  data={points}
                  color={selected.color}
                  formatValue={metric === 'total_cost' ? displayValue : compactNumber}
                  integerTicks={metric !== 'total_cost'}
                  ariaLabel={`${selected.label}趋势`}
                />
              ) : (
                <div className="grid min-h-[232px] place-content-center justify-items-center gap-3 rounded-lg bg-muted/35 text-sm text-muted-foreground">
                  <ChartNoAxesCombined aria-hidden className="size-7" />
                  此时段暂无请求
                </div>
              )}
            </Card>
            {isAdmin && (
              <DashboardRanking
                kind="model"
                stats={stats}
                loading={awaitingData}
                isAdmin={isAdmin}
              />
            )}
          </div>
          <div className="grid gap-4 @min-[40rem]:grid-cols-2">
            <DashboardRanking
              kind={isAdmin ? 'channel' : 'model'}
              stats={stats}
              loading={awaitingData}
              isAdmin={isAdmin}
            />
            <DashboardRanking kind="error" stats={stats} loading={awaitingData} isAdmin={isAdmin} />
          </div>
        </>
      )}
    </div>
  )
}
