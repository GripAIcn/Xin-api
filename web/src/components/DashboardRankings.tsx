import { Card } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import { compactNumber, formatMoney, formatTime, numberText, percent } from '@/lib/format'
import type { DashboardStats } from '@/types/api'

const rankings = {
  model: {
    title: '模型调用排行',
    sort: '按请求数排序 · 前 5 名',
    empty: '此时段暂无模型调用',
    bar: 'bg-primary/70',
  },
  channel: {
    title: '渠道调用排行',
    sort: '按请求数排序 · 前 5 名',
    empty: '此时段暂无渠道调用',
    bar: 'bg-primary/70',
  },
  error: {
    title: '错误排行',
    sort: '按发生次数排序 · 前 5 类',
    empty: '此时段未记录错误',
    bar: 'bg-destructive/65',
  },
}

type RankingKind = keyof typeof rankings

interface RankingRow {
  name: string
  key: string | number
  count: number
  detail?: string
}

function rankingRows(kind: RankingKind, stats: DashboardStats): RankingRow[] {
  switch (kind) {
    case 'model':
      return (stats.top_models ?? []).map((row) => ({
        key: row.model,
        name: row.model,
        count: row.request_count,
        detail: `${compactNumber(row.total_tokens)} Tokens · ${formatMoney(row.total_cost, stats.overview.currency)}`,
      }))
    case 'channel':
      return (stats.top_channels ?? []).map((row) => {
        const ttft = row.avg_ttft_ms == null ? '—' : formatTime(Math.round(row.avg_ttft_ms))
        return {
          key: row.channel_id,
          name: row.channel_name || `渠道 #${row.channel_id}`,
          count: row.request_count,
          detail: `成功率 ${percent(row.success_rate)} · 平均首字时间 ${ttft}`,
        }
      })
    case 'error':
      return (stats.top_errors ?? []).map((row) => ({
        key: row.error_type,
        name: row.error_type,
        count: row.count,
      }))
  }
}

interface RankingProps {
  kind: RankingKind
  stats: DashboardStats | null
  isAdmin: boolean
  loading: boolean
}

export function DashboardRanking({ kind, stats, isAdmin, loading }: RankingProps) {
  if (kind === 'channel' && !isAdmin) return null

  const { title, sort, empty, bar } = rankings[kind]
  const rows = stats ? rankingRows(kind, stats) : []
  const maxCount = Math.max(1, ...rows.map((row) => row.count))

  return (
    <Card className="min-w-0 gap-0 py-0 shadow-none">
      <header className="px-5 pt-5">
        <h2 className="text-base font-semibold tracking-tight">{title}</h2>
        <p className="mt-1 text-xs text-muted-foreground">{sort}</p>
      </header>
      {loading ? (
        <div role="status" className="space-y-5 p-5">
          <span className="sr-only">正在加载{title}</span>
          {[1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-8 w-full" />
          ))}
        </div>
      ) : rows.length === 0 ? (
        <p className="grid min-h-32 flex-1 place-items-center px-5 py-8 text-center text-sm text-muted-foreground">
          {stats ? empty : '统计数据暂不可用'}
        </p>
      ) : (
        <ol className="space-y-4 p-5">
          {rows.map(({ key, name, count, detail }, index) => (
            <li key={key} className="grid grid-cols-[1.25rem_minmax(0,1fr)] items-baseline gap-x-2">
              <span
                aria-hidden="true"
                className="text-xs font-medium text-muted-foreground tabular-nums"
              >
                {String(index + 1).padStart(2, '0')}
              </span>
              <div className="min-w-0">
                <div className="flex items-baseline justify-between gap-3 text-sm">
                  <span className="min-w-0 font-medium [overflow-wrap:anywhere]">{name}</span>
                  <span className="shrink-0 font-semibold tabular-nums">
                    {numberText(count)}{' '}
                    <span className="text-xs font-normal text-muted-foreground">次</span>
                  </span>
                </div>
                <div
                  aria-hidden="true"
                  className="mt-1.5 h-1 overflow-hidden rounded-full bg-muted"
                >
                  <div
                    className={`h-full rounded-full ${bar}`}
                    style={{ width: `${(count / maxCount) * 100}%` }}
                  />
                </div>
                {detail && (
                  <p className="mt-1.5 text-xs leading-4 text-muted-foreground tabular-nums">
                    {detail}
                  </p>
                )}
              </div>
            </li>
          ))}
        </ol>
      )}
    </Card>
  )
}
