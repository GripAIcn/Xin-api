import { useEffect } from 'react'
import {
  Activity,
  CalendarDays,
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
import DashboardUsage from '@/components/DashboardUsage'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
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

  useEffect(() => {
    void fetchStats(range)
  }, [fetchStats, range])

  const overview = stats?.overview
  const ttftSamples = overview?.ttft_sample_count
  const hasTTFT = ttftSamples === undefined ? (overview?.avg_ttft_ms ?? 0) > 0 : ttftSamples > 0
  const currency = overview?.currency ?? 'CNY'
  const awaitingData = !stats && !error
  const ScopeIcon = isAdmin ? Globe2 : UserRound
  const cards = [
    {
      label: '请求总数',
      icon: Activity,
      color: 'text-blue-700 bg-blue-500/10 dark:text-blue-400',
      value: overview && numberText(overview.request_count),
      detail:
        overview &&
        `成功 ${numberText(overview.success_count)} · 失败 ${numberText(overview.error_count)}`,
    },
    {
      label: '成功率',
      icon: CircleCheck,
      color: 'text-emerald-700 bg-emerald-500/10 dark:text-emerald-400',
      value: overview?.request_count ? percent(overview.success_rate) : '—',
      detail: '成功请求占比',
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
                  <Hash aria-hidden className="size-4" />
                </span>
                Token 总用量
              </div>
              {awaitingData ? (
                <Skeleton className="h-9 w-20 bg-white/20" />
              ) : (
                <p
                  className="text-3xl leading-tight font-semibold tabular-nums tracking-tight [overflow-wrap:anywhere]"
                  title={numberText(overview?.total_tokens ?? 0)}
                >
                  {compactNumber(overview?.total_tokens ?? 0)}
                </p>
              )}
              <p className="min-h-4 text-xs leading-4 text-blue-100">
                {overview &&
                  `输入 ${compactNumber(overview.input_tokens)} · 输出 ${compactNumber(overview.output_tokens)}`}
              </p>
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

          <DashboardUsage stats={stats} range={range} loading={awaitingData} />
          <div
            className={cn(
              'grid gap-4 @min-[40rem]:grid-cols-2',
              isAdmin && '@min-[54rem]:grid-cols-3',
            )}
          >
            <DashboardRanking kind="model" stats={stats} loading={awaitingData} isAdmin={isAdmin} />
            {isAdmin && (
              <DashboardRanking
                kind="channel"
                stats={stats}
                loading={awaitingData}
                isAdmin={isAdmin}
              />
            )}
            <DashboardRanking kind="error" stats={stats} loading={awaitingData} isAdmin={isAdmin} />
          </div>
        </>
      )}
    </div>
  )
}
