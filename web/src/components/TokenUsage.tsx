import { ordinaryInput } from '@/lib/dashboard-trend'
import { numberText } from '@/lib/format'
import type { LogItem } from '@/types/api'

type Usage = Pick<LogItem, 'input_tokens' | 'output_tokens' | 'total_tokens'> &
  Partial<Pick<LogItem,
    | 'cached_input_tokens'
    | 'cache_creation_tokens'
    | 'cache_write_short_tokens'
    | 'cache_write_long_tokens'
    | 'cache_write_unclassified_tokens'
    | 'reasoning_tokens'
  >>

function count(value: number | null | undefined) {
  return value == null ? '—' : numberText(value)
}

function TokenCount({ label, value }: { label: string; value: number | null | undefined }) {
  return (
    <div>
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="text-sm tabular-nums">{count(value)}</dd>
    </div>
  )
}

function WriteDurations({ usage }: { usage: Usage }) {
  const {
    cache_write_short_tokens: short,
    cache_write_long_tokens: long,
    cache_write_unclassified_tokens: unclassified,
  } = usage
  if (short == null && long == null && unclassified == null) {
    return usage.cache_creation_tokens != null && usage.cache_creation_tokens > 0 ? (
      <div className="col-span-full text-xs text-muted-foreground">
        <dt className="inline">写入时长明细</dt>{' '}
        <dd className="inline">未记录</dd>
      </div>
    ) : null
  }
  return (
    <>
      <TokenCount label="短时写入" value={short} />
      <TokenCount label="长时写入" value={long} />
      <TokenCount label="时长未分类写入" value={unclassified} />
    </>
  )
}

export function TokenUsageSummary({ usage }: { usage: Usage }) {
  const hasCacheUsage = usage.cached_input_tokens != null || usage.cache_creation_tokens != null
  return (
    <div className="space-y-1 text-xs tabular-nums">
      <p>{count(usage.input_tokens)} / {count(usage.output_tokens)} / {count(usage.total_tokens)}</p>
      {hasCacheUsage && (
        <details>
          <summary className="w-fit cursor-pointer text-muted-foreground">
            缓存读 {count(usage.cached_input_tokens)} · 写 {count(usage.cache_creation_tokens)}
          </summary>
          <dl className="mt-2 grid grid-cols-2 gap-x-3 gap-y-1.5">
            <TokenCount label="普通输入" value={ordinaryInput(usage)} />
            {usage.reasoning_tokens != null && (
              <TokenCount label="输出中的推理" value={usage.reasoning_tokens} />
            )}
            <WriteDurations usage={usage} />
          </dl>
        </details>
      )}
    </div>
  )
}

export function TokenUsageDetails({
  usage,
  showWriteDurations = false,
}: {
  usage: Usage
  showWriteDurations?: boolean
}) {
  return (
    <dl className="grid grid-cols-2 gap-x-4 gap-y-3 sm:grid-cols-3">
      <TokenCount label="总输入" value={usage.input_tokens} />
      <TokenCount label="输出" value={usage.output_tokens} />
      <TokenCount label="总计" value={usage.total_tokens} />
      <TokenCount label="普通输入" value={ordinaryInput(usage)} />
      <TokenCount label="缓存读取" value={usage.cached_input_tokens} />
      <TokenCount label="缓存写入合计" value={usage.cache_creation_tokens} />
      {showWriteDurations && <WriteDurations usage={usage} />}
      {usage.reasoning_tokens != null && (
        <TokenCount label="输出中的推理" value={usage.reasoning_tokens} />
      )}
    </dl>
  )
}
