import { useEffect, useState } from 'react'
import { Plus, X } from 'lucide-react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { createPrice, fetchPriceModels, updatePrice } from '@/api/modules/prices'
import {
  buildPriceRules,
  editTiers,
  effectiveRate,
  emptyTier,
  modeLabels,
  pricePlanState,
  rateKeys,
  rateLabels,
} from '@/lib/price-plan'
import type { TierDraft } from '@/lib/price-plan'
import type { ModelPrice, PriceBoundModelEntry } from '@/types/api'

interface PriceFormSheetProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  editing: ModelPrice | null
  template?: ModelPrice | null
  onSuccess: () => void
}

export default function PriceFormSheet({
  open,
  onOpenChange,
  editing,
  template,
  onSuccess,
}: PriceFormSheetProps) {
  const [name, setName] = useState('')
  const [currency, setCurrency] = useState('USD')
  const [tiers, setTiers] = useState<TierDraft[]>([emptyTier()])
  const [saving, setSaving] = useState(false)
  const [affected, setAffected] = useState<PriceBoundModelEntry[]>([])
  const [impactError, setImpactError] = useState(false)

  useEffect(() => {
    if (!open) return
    const initial = editing ?? template
    setName(editing?.name ?? '')
    setCurrency(initial?.currency ?? 'USD')
    setTiers(initial ? editTiers(initial.rules) : [emptyTier()])
    setAffected([])
    setImpactError(false)
    let cancelled = false
    if (editing)
      void fetchPriceModels(editing.id)
        .then((rows) => {
          if (!cancelled) setAffected(rows)
        })
        .catch(() => {
          if (!cancelled) setImpactError(true)
        })
    return () => {
      cancelled = true
    }
  }, [open, editing, template])

  function changeTier(i: number, update: Partial<TierDraft>) {
    setTiers((current) => current.map((t, n) => (n === i ? { ...t, ...update } : t)))
  }

  async function save(event: React.FormEvent) {
    event.preventDefault()
    if (saving) return
    setSaving(true)
    try {
      if (!name.trim()) throw new Error('请输入价格方案名')
      const data = { name: name.trim(), currency, rules: buildPriceRules(tiers) }
      if (editing)
        await updatePrice(editing.id, {
          ...data,
          status: editing.status,
          expected: pricePlanState(editing),
        })
      else await createPrice(data)
      toast.success('价格方案已保存')
      onOpenChange(false)
      onSuccess()
    } catch (e) {
      toast.error(e instanceof Error ? e.message : '保存失败')
    } finally {
      setSaving(false)
    }
  }

  const modes = Object.keys(tiers[0]?.modes ?? {})
  const singleStandard = tiers.length === 1 && modes.length === 0
  const unifiedWrite = singleStandard && !tiers[0]?.splitPrices
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent className="overflow-y-auto sm:max-w-2xl">
        <SheetHeader>
          <SheetTitle>
            {editing ? '编辑价格方案' : template ? '复制价格方案' : '新增价格方案'}
          </SheetTitle>
          <SheetDescription>按每百万 token 配置标准单价。渠道模型绑定整套价格。</SheetDescription>
        </SheetHeader>
        <form onSubmit={save} className="space-y-5 px-4 pb-4">
          <div className="grid grid-cols-[1fr_6rem] gap-3">
            <label className="grid gap-1 text-sm">
              方案名
              <Input
                required
                maxLength={128}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </label>
            <label className="grid gap-1 text-sm">
              币种
              <select
                className="rounded-md border bg-background px-2"
                value={currency}
                onChange={(e) => setCurrency(e.target.value)}
              >
                <option>USD</option>
                <option>CNY</option>
              </select>
            </label>
          </div>
          {tiers.map((tier, index) => (
            <fieldset key={index} className="space-y-3 rounded-lg border px-4 pb-4">
              <legend className="px-1 font-medium">{index === 0 ? '基础档' : '长上下文档'}</legend>
              {index > 0 && (
                <div className="flex items-end gap-2">
                  <label className="grid flex-1 gap-1 text-sm">
                    总输入下界（含，token）
                    <Input
                      inputMode="numeric"
                      required
                      value={tier.minimum}
                      onChange={(e) => changeTier(index, { minimum: e.target.value })}
                    />
                  </label>
                  <Button
                    type="button"
                    variant="outline"
                    onClick={() => setTiers((current) => current.slice(0, 1))}
                  >
                    移除长档
                  </Button>
                </div>
              )}
              {singleStandard && (
                <label className="flex items-center gap-2 text-sm">
                  <input
                    type="checkbox"
                    checked={unifiedWrite}
                    onChange={(e) =>
                      changeTier(index, {
                        splitPrices: !e.target.checked,
                        rates: e.target.checked
                          ? {
                              ...tier.rates,
                              cache_write_long_price: tier.rates.cache_write_short_price,
                            }
                          : tier.rates,
                      })
                    }
                  />
                  使用旧版统一缓存写入价
                </label>
              )}
              <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
                {rateKeys
                  .filter((key) => !unifiedWrite || key !== 'cache_write_long_price')
                  .map((key) => (
                    <label key={key} className="grid gap-1 text-sm">
                      {unifiedWrite && key === 'cache_write_short_price'
                        ? '缓存写入'
                        : rateLabels[key]}
                      <Input
                        inputMode="decimal"
                        required
                        placeholder="免费填 0"
                        value={tier.rates[key]}
                        onChange={(e) =>
                          changeTier(index, {
                            rates: {
                              ...tier.rates,
                              [key]: e.target.value,
                              ...(unifiedWrite && key === 'cache_write_short_price'
                                ? { cache_write_long_price: e.target.value }
                                : {}),
                            },
                          })
                        }
                      />
                    </label>
                  ))}
              </div>
              {modes.map((mode) => (
                <div key={mode} className="space-y-1 border-t pt-3">
                  <label className="flex items-center justify-between gap-3 text-sm">
                    {modeLabels[mode] ?? mode} 倍率
                    <Input
                      className="w-28"
                      required
                      inputMode="decimal"
                      value={tier.modes[mode]}
                      onChange={(e) =>
                        changeTier(index, { modes: { ...tier.modes, [mode]: e.target.value } })
                      }
                    />
                  </label>
                  <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-xs text-muted-foreground sm:grid-cols-3">
                    {rateKeys.map((key) => (
                      <div key={key}>
                        <dt>{rateLabels[key]}</dt>
                        <dd className="break-all font-mono">
                          {effectiveRate(tier.rates[key], tier.modes[mode] ?? '')}
                        </dd>
                      </div>
                    ))}
                  </dl>
                </div>
              ))}
            </fieldset>
          ))}
          {tiers.length === 1 && (
            <Button
              type="button"
              variant="outline"
              onClick={() =>
                setTiers((current) => [
                  ...current.map((t) => ({ ...t, splitPrices: true })),
                  { ...emptyTier(''), modes: { ...current[0]?.modes } },
                ])
              }
            >
              <Plus />
              添加长上下文档
            </Button>
          )}
          <fieldset className="space-y-2">
            <legend className="text-sm font-medium">服务模式</legend>
            <div className="flex flex-wrap gap-2">
              {modes.map((mode) => (
                <Button
                  key={mode}
                  type="button"
                  variant="secondary"
                  size="sm"
                  aria-label={`移除 ${modeLabels[mode] ?? mode}`}
                  onClick={() =>
                    setTiers((current) =>
                      current.map((t) => {
                        const next = { ...t.modes }
                        delete next[mode]
                        return { ...t, modes: next }
                      }),
                    )
                  }
                >
                  {modeLabels[mode] ?? mode}
                  <X />
                </Button>
              ))}
            </div>
            <select
              aria-label="添加服务模式"
              className="rounded-md border bg-background px-2 py-1.5 text-sm"
              value=""
              onChange={(e) => {
                const mode = e.target.value
                if (mode)
                  setTiers((current) =>
                    current.map((t) => ({
                      ...t,
                      splitPrices: true,
                      modes: { ...t.modes, [mode]: '' },
                    })),
                  )
              }}
            >
              <option value="">添加服务模式…</option>
              {Object.entries(modeLabels)
                .filter(([id]) => !modes.includes(id))
                .map(([id, label]) => (
                  <option key={id} value={id}>
                    {label}
                  </option>
                ))}
            </select>
          </fieldset>
          {impactError && (
            <p role="status" className="text-sm text-muted-foreground">
              受影响的模型列表暂时无法读取。
            </p>
          )}
          {affected.length > 0 && (
            <details className="text-sm">
              <summary>受影响的渠道模型（{affected.length}）</summary>
              <ul className="mt-2 space-y-1">
                {affected.map((m) => (
                  <li key={m.model_id}>
                    {m.channel_name} / {m.model_name} ·{' '}
                    {m.price_source === 'inherited' ? '同名继承' : '直接绑定'}
                  </li>
                ))}
              </ul>
            </details>
          )}
          <SheetFooter className="p-0 sm:flex-row sm:justify-end">
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              取消
            </Button>
            <Button type="submit" disabled={saving}>
              {saving ? '保存中…' : '保存'}
            </Button>
          </SheetFooter>
        </form>
      </SheetContent>
    </Sheet>
  )
}
