import { useState, type ReactNode } from 'react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import {
  evaluateReview,
  listReviews,
  registerEvidence,
  type ReviewDecision,
  type ReviewItem,
  type ReviewPage,
  type ReviewPreview,
} from '@/api/modules/reconciliations'
import { formatDate } from '@/lib/format'
import { ReconciliationItems } from '@/components/BillingUsageBreakdown'

const counts = [
  ['input_tokens', '总输入'],
  ['output_tokens', '输出'],
  ['cached_input_tokens', '缓存命中'],
  ['cache_write_total_tokens', '已核实写入合计'],
  ['cache_write_short_tokens', '短时写入'],
  ['cache_write_long_tokens', '长时写入'],
  ['cache_write_unclassified_tokens', '时长未分类写入'],
] as const
type Count = (typeof counts)[number][0]
const selectClass = 'h-9 rounded-md border bg-background px-2 text-sm'

function Field({ title, children }: { title: string; children: ReactNode }) {
  return (
    <label className="grid gap-1 text-xs text-muted-foreground">
      {title}
      {children}
    </label>
  )
}

export function ReviewForm({
  item,
  ledger,
  onPosted,
  goBack,
}: {
  item: ReviewItem
  ledger: string
  onPosted: () => void
  goBack: () => void
}) {
  const [result, setResult] = useState<ReviewDecision['result']>('verified')
  const [scope, setScope] = useState<'request' | 'period'>('request')
  const [reference, setReference] = useState('')
  const hasPeriod = !!(item.period && item.period_start && item.period_end)
  const [reason, setReason] = useState('')
  const [mode, setMode] = useState('')
  const [amounts, setAmounts] = useState<Partial<Record<Count, string>>>({})
  const [evidenceID, setEvidenceID] = useState('')
  const [preview, setPreview] = useState<{ request: ReviewDecision; bill: ReviewPreview } | null>(
    null,
  )
  const [busy, setBusy] = useState(false)
  async function submit(post: boolean) {
    setBusy(true)
    try {
      if (post) {
        if (!preview) return
        await evaluateReview(item.request_id, preview.request, true)
        toast.success('已关账')
        onPosted()
        return
      }
      if (!reason.trim()) throw new Error('请填写用户可见的选价依据、已收费及平台承担分项')
      if (!evidenceID.trim() && !reference.trim())
        throw new Error('请填写凭据引用或已登记的凭据 ID')
      const verified: Partial<Record<Count, number>> = {}
      for (const [key, label] of counts) {
        const raw = amounts[key]?.trim()
        if (!raw) continue
        if (!/^\d+$/.test(raw) || !Number.isSafeInteger(Number(raw)))
          throw new Error(`${label}数量无效`)
        verified[key] = Number(raw)
      }
      let id = Number(evidenceID)
      if (evidenceID && (!Number.isSafeInteger(id) || id <= 0)) throw new Error('凭据 ID 无效')
      if (!id) {
        const doc = await registerEvidence({
          ledger_id: ledger,
          channel_id: item.channel_id,
          scope,
          reference: reference.trim(),
          period: item.period,
          request_id: scope === 'request' ? item.request_id : undefined,
          start: scope === 'period' ? item.period_start : undefined,
          end: scope === 'period' ? item.period_end : undefined,
        })
        id = doc.evidence_id
        setEvidenceID(String(id))
      }
      const request: ReviewDecision = {
        ...verified,
        result,
        reason: reason.trim(),
        reported_mode: mode.trim() || undefined,
        ledger_id: ledger,
        evidence_id: id,
      }
      const bill = await evaluateReview(item.request_id, request, false)
      setPreview({ request, bill })
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '对账操作失败')
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="space-y-4">
      <p className="break-all text-sm">
        {item.model} · 渠道 #{item.channel_id} · {item.request_id}
      </p>
      <p className="text-sm">{item.reason}</p>
      <p className="text-xs text-muted-foreground">
        {hasPeriod
          ? `渠道账期 ${item.period}`
          : '该请求尚无已配置的渠道账期，可凭单笔明细全部核实。'}
      </p>
      <details className="text-sm">
        <summary>请求时的计量与价格快照</summary>
        <pre className="max-h-56 overflow-auto rounded-md bg-muted p-2 text-xs">
          {JSON.stringify(
            {
              usage: item.usage,
              known_usage: item.known_usage,
              known_mode: item.known_mode,
              pricing: item.pricing,
            },
            null,
            2,
          )}
        </pre>
      </details>
      <p className="text-sm text-muted-foreground">
        留空的分项沿用请求时可独立核实的用量。渠道仅确认缓存写入总量时，填写写入合计，剩余未分类写入按短时价预览。
      </p>
      <fieldset
        disabled={busy}
        className="grid gap-3 sm:grid-cols-2"
        onChange={() => setPreview(null)}
      >
        <Field title="结案结果">
          <select
            className={selectClass}
            value={result}
            onChange={(e) => {
              const value = e.target.value as ReviewDecision['result']
              setResult(value)
              if (value !== 'verified') setScope('period')
            }}
          >
            <option value="verified">全部核实</option>
            <option value="partial_charge" disabled={!hasPeriod}>
              仅收可核实分项
            </option>
            <option value="zero_charge" disabled={!hasPeriod}>
              零扣款结案
            </option>
          </select>
        </Field>
        <Field title="使用已登记凭据 ID">
          <Input
            value={evidenceID}
            inputMode="numeric"
            onChange={(e) => setEvidenceID(e.target.value)}
            placeholder="留空可登记新凭据"
          />
        </Field>
        {!evidenceID && (
          <>
            <Field title="凭据范围">
              <select
                className={selectClass}
                value={scope}
                onChange={(e) => setScope(e.target.value as typeof scope)}
              >
                {result === 'verified' && <option value="request">单笔渠道明细</option>}
                <option value="period" disabled={!hasPeriod}>
                  已完成对账的渠道账期
                </option>
              </select>
            </Field>
            <Field title="可追溯的凭据引用">
              <Input
                value={reference}
                onChange={(e) => setReference(e.target.value)}
                placeholder="账单编号或归档地址"
              />
            </Field>
            {scope === 'period' && (
              <>
                <Field title="账期开始（含）">
                  <Input readOnly value={item.period_start || ''} />
                </Field>
                <Field title="账期结束（不含）">
                  <Input readOnly value={item.period_end || ''} />
                </Field>
              </>
            )}
          </>
        )}
        <Field title="已核实的执行模式">
          <Input
            value={mode}
            onChange={(e) => setMode(e.target.value)}
            placeholder="未核实可留空"
          />
        </Field>
        {counts.map(([key, label]) => (
          <Field key={key} title={`${label} token 数`}>
            <Input
              inputMode="numeric"
              value={amounts[key] || ''}
              onChange={(e) => setAmounts({ ...amounts, [key]: e.target.value })}
              placeholder="未核实留空，确认无用量填 0"
            />
          </Field>
        ))}
        <label className="grid gap-1 text-xs text-muted-foreground sm:col-span-2">
          用户可见的选价依据、已收费和平台承担分项
          <textarea
            className="min-h-16 rounded-md border p-2 text-foreground"
            value={reason}
            maxLength={2000}
            onChange={(e) => setReason(e.target.value)}
          />
        </label>
      </fieldset>
      {preview && (
        <div className="rounded-md border p-3 text-sm" role="status">
          <strong>
            本次实扣 {preview.bill.settle_cost} {preview.bill.settle_currency}
          </strong>
          <p>
            输入合计 {preview.bill.input_cost}（含缓存读取 {preview.bill.cached_input_cost}、写入{' '}
            {preview.bill.cache_creation_cost}） · 输出 {preview.bill.output_cost}{' '}
            {preview.bill.currency}
          </p>
          <ReconciliationItems
            charged_items={preview.bill.charged_items}
            platform_items={preview.bill.platform_items}
          />
          <p>{reason}</p>
        </div>
      )}
      <div className="flex justify-end gap-2">
        <Button variant="outline" disabled={busy} onClick={goBack}>
          返回待办
        </Button>
        <Button disabled={busy} onClick={() => void submit(Boolean(preview))}>
          {preview ? '确认关账' : '核算预览'}
        </Button>
      </div>
    </div>
  )
}

export default function BillingReviewDialog({ onPosted }: { onPosted: () => Promise<void> }) {
  const [open, setOpen] = useState(false)
  const [page, setPage] = useState<ReviewPage | null>(null)
  const [item, setItem] = useState<ReviewItem | null>(null)
  const [channel, setChannel] = useState('')
  const [period, setPeriod] = useState('')
  const [busy, setBusy] = useState(false)
  const [lateRequest, setLateRequest] = useState('')
  const [lateChannel, setLateChannel] = useState('')
  const [lateReference, setLateReference] = useState('')
  async function saveLateEvidence() {
    if (
      !page ||
      !lateRequest.trim() ||
      !lateReference.trim() ||
      !Number.isSafeInteger(Number(lateChannel)) ||
      Number(lateChannel) <= 0
    ) {
      toast.error('请填写渠道 ID、请求 ID 和凭据引用')
      return
    }
    setBusy(true)
    try {
      const result = await registerEvidence({
        ledger_id: page.ledger_id,
        channel_id: Number(lateChannel),
        request_id: lateRequest.trim(),
        reference: lateReference.trim(),
        scope: 'request',
      })
      setLateReference('')
      toast.success(`已登记凭据 #${result.evidence_id}`)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '凭据登记失败')
    } finally {
      setBusy(false)
    }
  }
  async function load(after?: string) {
    setBusy(true)
    try {
      setPage(await listReviews(channel, period, after))
    } catch (err) {
      setPage(null)
      toast.error(err instanceof Error ? err.message : '无法加载待办')
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      <Button
        variant="outline"
        onClick={() => {
          setOpen(true)
          setItem(null)
          void load()
        }}
      >
        异常对账
      </Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-3xl">
          <DialogHeader>
            <DialogTitle>{item ? '核实异常账单' : '待核对账单'}</DialogTitle>
            <DialogDescription>根据渠道明细或已完成的账期凭据核实费用。</DialogDescription>
          </DialogHeader>
          {item && page ? (
            <ReviewForm
              key={item.request_id}
              item={item}
              ledger={page.ledger_id}
              goBack={() => setItem(null)}
              onPosted={() => {
                setItem(null)
                void load()
                void onPosted()
              }}
            />
          ) : (
            <div className="space-y-3">
              <div className="flex flex-wrap items-end gap-2">
                <Field title="渠道 ID">
                  <Input
                    className="w-24"
                    value={channel}
                    onChange={(e) => setChannel(e.target.value)}
                  />
                </Field>
                <Field title="账期（可选，起止时间含时区）">
                  <Input
                    className="sm:w-80"
                    value={period}
                    onChange={(e) => setPeriod(e.target.value)}
                    placeholder="2026-01-01T00:00:00Z/2026-02-01T00:00:00Z"
                  />
                </Field>
                <Button disabled={busy} variant="outline" onClick={() => void load()}>
                  查询
                </Button>
              </div>
              {page && (
                <details className="text-sm">
                  <summary>登记单笔凭据或补充迟到明细</summary>
                  <div className="mt-3 grid gap-2 sm:grid-cols-2">
                    <Field title="渠道 ID">
                      <Input
                        inputMode="numeric"
                        value={lateChannel}
                        onChange={(e) => setLateChannel(e.target.value)}
                      />
                    </Field>
                    <Field title="请求 ID">
                      <Input value={lateRequest} onChange={(e) => setLateRequest(e.target.value)} />
                    </Field>
                    <Field title="凭据编号或归档地址">
                      <Input
                        value={lateReference}
                        onChange={(e) => setLateReference(e.target.value)}
                      />
                    </Field>
                    <Button
                      className="self-end"
                      variant="outline"
                      disabled={busy}
                      onClick={() => void saveLateEvidence()}
                    >
                      登记凭据
                    </Button>
                  </div>
                </details>
              )}
              {busy && <p role="status">正在读取待办…</p>}
              {!busy && page?.items.length === 0 && (
                <p className="py-4 text-sm text-muted-foreground">当前范围没有待核对账单。</p>
              )}
              {page?.items.map((row) => (
                <div
                  key={row.request_id}
                  className="flex items-center justify-between gap-2 border-t py-2 text-sm"
                >
                  <div className="min-w-0">
                    <strong>
                      {row.model} · 渠道 #{row.channel_id}
                    </strong>
                    <p className="break-all">
                      {row.request_id} · {formatDate(row.created_at)}
                    </p>
                    <p>{row.reason}</p>
                  </div>
                  <Button disabled={busy} variant="outline" onClick={() => setItem(row)}>
                    核对
                  </Button>
                </div>
              ))}
              {page?.next && (
                <Button disabled={busy} variant="outline" onClick={() => void load(page.next)}>
                  下一页
                </Button>
              )}
            </div>
          )}
        </DialogContent>
      </Dialog>
    </>
  )
}
