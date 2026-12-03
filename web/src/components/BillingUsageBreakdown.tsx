import { useState } from 'react'
import { toast } from 'sonner'
import { readClosure, type ClosureAudit } from '@/api/modules/reconciliations'
import { Button } from '@/components/ui/button'
import { formatDate } from '@/lib/format'
import type { BillingBreakdown, PriceSnapshot } from '@/types/api'

const resultLabels = {
  verified: '全部核实',
  partial_charge: '仅收可核实分项',
  zero_charge: '零扣款结案',
}

export function BillingUnitPrices({
  bill,
  price,
}: {
  bill: BillingBreakdown
  price: PriceSnapshot
}) {
  const rates = [
    { label: '普通输入单价', value: bill.input_price_exact ?? price.input_price },
    { label: '输出单价', value: bill.output_price_exact ?? price.output_price },
    { label: '缓存读取单价', value: bill.cached_input_price_exact ?? price.cached_input_price },
  ]
  if (
    !bill.reconciliation_result &&
    bill.cache_write_short_price == null &&
    bill.cache_write_long_price == null
  ) {
    rates.push({ label: '缓存写入单价', value: price.cache_creation_price })
  }
  return (
    <div>
      <p className="mb-2 text-xs font-medium text-muted-foreground">
        单价（{price.currency}/百万 Token）
      </p>
      <dl className="grid grid-cols-2 gap-x-4 gap-y-3 sm:grid-cols-3">
        {[...rates, { label: '渠道模型倍率', value: price.ratio }].map(({ label, value }) => (
          <div key={label} className="flex flex-col gap-0.5">
            <dt className="text-xs text-muted-foreground">{label}</dt>
            <dd className="break-all text-sm">{value}</dd>
          </div>
        ))}
      </dl>
    </div>
  )
}

export function ReconciliationItems({
  charged_items,
  platform_items,
}: Pick<BillingBreakdown, 'charged_items' | 'platform_items'>) {
  return (
    <>
      <p>核实计费分项　{charged_items || '无'}</p>
      <p>平台承担分项　{platform_items ? `${platform_items}（金额未核实）` : '无'}</p>
    </>
  )
}

export default function BillingUsageBreakdown({
  bill,
  currency,
  auditRequestID,
}: {
  bill: BillingBreakdown & { cache_creation_tokens?: number }
  currency: string
  auditRequestID?: string
}) {
  const [audit, setAudit] = useState<ClosureAudit | null>(null)
  const [busy, setBusy] = useState(false)
  async function openAudit() {
    if (!auditRequestID) return
    setBusy(true)
    try {
      setAudit(await readClosure(auditRequestID))
    } catch (err) {
      toast.error(err instanceof Error ? err.message : '无法读取关账凭据')
    } finally {
      setBusy(false)
    }
  }
  const missing = bill.reconciliation_result ? '未核实' : '—'
  const writes = [
    [
      '短时写入',
      bill.cache_write_short_tokens,
      bill.cache_write_short_price,
      bill.cache_write_short_cost,
    ],
    [
      '长时写入',
      bill.cache_write_long_tokens,
      bill.cache_write_long_price,
      bill.cache_write_long_cost,
    ],
    [
      '时长未分类（按短时价）',
      bill.cache_write_unclassified_tokens,
      bill.cache_write_short_price,
      bill.cache_write_unclassified_cost,
    ],
  ] as const
  const hasDetails = writes.some(([, count, price]) => count != null || price != null)
  return (
    <section className="space-y-3 rounded-lg border p-4 text-sm">
      <h4 className="font-semibold">计费模式与缓存写入</h4>
      <p>计费模式　{bill.billing_mode ?? (bill.reconciliation_result ? '未核实' : '未记录')}</p>
      {bill.reconciliation_result && <p>结案结果　{resultLabels[bill.reconciliation_result]}</p>}
      {bill.reconciliation_result && (
        <ReconciliationItems
          charged_items={bill.charged_items}
          platform_items={bill.platform_items}
        />
      )}
      <p className="break-words">选价依据　{bill.pricing_basis || '未记录'}</p>
      {auditRequestID &&
        bill.reconciliation_result &&
        (audit && audit.request_id === auditRequestID ? (
          <div className="space-y-1 rounded-md bg-muted p-3">
            <p>
              关账凭据 #{audit.after.statement_id}　{audit.after.statement.reference}
            </p>
            <p>
              关账管理员 {audit.actor}　{formatDate(audit.closed_at)}
            </p>
            <details>
              <summary>原始计量和价格快照</summary>
              <pre className="max-h-44 overflow-auto text-xs">
                {JSON.stringify(audit.after.review, null, 2)}
              </pre>
            </details>
          </div>
        ) : (
          <Button variant="outline" size="sm" disabled={busy} onClick={() => void openAudit()}>
            查看关账凭据
          </Button>
        ))}
      {!hasDetails && (bill.cache_creation_tokens ?? 0) > 0 && <p>写入时长明细　未记录</p>}
      {hasDetails && (
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs tabular-nums">
            <thead>
              <tr>
                <th>写入类型</th>
                <th>Tokens</th>
                <th>单价（{currency}/百万）</th>
                <th>小计（{currency}）</th>
              </tr>
            </thead>
            <tbody>
              {writes.map(([label, count, rate, cost]) => (
                <tr key={label} className="border-t">
                  <td className="py-2">{label}</td>
                  <td>{count ?? missing}</td>
                  <td>{rate ?? missing}</td>
                  <td>{cost ?? missing}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}
