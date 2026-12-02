import { useEffect, useId, useRef, useState } from 'react'
import { ChevronDown, Copy, Info, Search } from 'lucide-react'
import { toast } from 'sonner'

import { fetchModelCatalog } from '@/api/modules/models'
import PageHeader from '@/components/PageHeader'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import type { ModelCatalogItem } from '@/types/api'

export function ModelCatalogRow({
  model,
  initiallyExpanded = false,
}: {
  model: ModelCatalogItem
  initiallyExpanded?: boolean
}) {
  const [expanded, setExpanded] = useState(initiallyExpanded)
  const detailsId = useId()
  const modelName = useRef<HTMLElement>(null)
  const ratios = model.paid_ratios
  const multiple = ratios.length > 1
  const firstRatio = ratios[0]
  const range = multiple ? `${firstRatio}×–${ratios.at(-1)}×` : firstRatio ? `${firstRatio}×` : '—'
  const price = model.has_free_route ? `免费或 ${range}` : range

  async function copyId() {
    try {
      await navigator.clipboard.writeText(model.id)
      toast.success(`已复制 ${model.id}`)
    } catch {
      const selection = window.getSelection()
      if (selection && modelName.current) {
        const text = document.createRange()
        text.selectNodeContents(modelName.current)
        selection.removeAllRanges()
        selection.addRange(text)
        toast.info('已选中模型 ID，可手动复制')
      } else {
        toast.error('请手动复制模型 ID')
      }
    }
  }

  return (
    <>
      <TableRow>
        <TableCell className="px-2 py-2 whitespace-normal sm:px-4 sm:py-3">
          <div className="flex items-center gap-0.5 sm:gap-1.5">
            <code
              ref={modelName}
              className="min-w-0 text-xs font-semibold [overflow-wrap:anywhere] sm:text-sm"
            >
              {model.id}
            </code>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              className="text-muted-foreground pointer-coarse:min-h-11 pointer-coarse:min-w-11"
              aria-label={`复制 ${model.id}`}
              onClick={copyId}
            >
              <Copy aria-hidden="true" className="size-3.5" />
            </Button>
          </div>
        </TableCell>
        <TableCell className="px-2 py-2 text-right whitespace-normal sm:px-4 sm:py-3">
          {ratios.length === 0 && model.has_free_route ? (
            <Badge className="rounded-md bg-success/10 text-green-800 dark:text-green-300">
              免费
            </Badge>
          ) : multiple ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="ml-auto h-auto max-w-full gap-0.5 px-0 py-1 font-mono text-xs font-semibold whitespace-normal text-primary pointer-coarse:min-h-11 sm:text-sm"
              aria-expanded={expanded}
              aria-controls={detailsId}
              aria-label={`${model.id} 的价格倍率明细，${price}`}
              onClick={() => setExpanded(!expanded)}
            >
              <span className="min-w-0 text-right [overflow-wrap:anywhere]">{price}</span>
              <ChevronDown
                aria-hidden="true"
                className={expanded ? 'size-3.5 rotate-180' : 'size-3.5'}
              />
            </Button>
          ) : (
            <span className="font-mono text-xs font-semibold [overflow-wrap:anywhere] sm:text-sm">
              {price}
            </span>
          )}
        </TableCell>
      </TableRow>
      {multiple && (
        <TableRow id={detailsId} hidden={!expanded} className="bg-primary/5 hover:bg-primary/5">
          <TableCell colSpan={2} className="px-2 py-2.5 whitespace-normal sm:px-4">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-xs text-muted-foreground">可能命中的倍率</span>
              {model.has_free_route && (
                <Badge variant="outline" className="rounded bg-card">
                  免费
                </Badge>
              )}
              {ratios.map((ratio) => (
                <Badge
                  key={ratio}
                  variant="outline"
                  className="rounded bg-card font-mono text-primary"
                >
                  {ratio}×
                </Badge>
              ))}
            </div>
          </TableCell>
        </TableRow>
      )}
    </>
  )
}

type CatalogState =
  { status: 'loading' | 'error' } | { status: 'ready'; models: ModelCatalogItem[] }

export default function ModelCatalogView() {
  const [state, setState] = useState<CatalogState>({ status: 'loading' })
  const [attempt, setAttempt] = useState(0)
  const [query, setQuery] = useState('')

  useEffect(() => {
    const controller = new AbortController()
    fetchModelCatalog(controller.signal)
      .then((models) => {
        if (!controller.signal.aborted) setState({ status: 'ready', models })
      })
      .catch(() => {
        if (!controller.signal.aborted) setState({ status: 'error' })
      })
    return () => controller.abort()
  }, [attempt])

  function retry() {
    setState({ status: 'loading' })
    setAttempt((n) => n + 1)
  }

  const models = state.status === 'ready' ? state.models : []
  const needle = query.trim().toLowerCase()
  const matches = models.filter((model) => model.id.toLowerCase().includes(needle))
  const firstRangeId = models.find((model) => model.paid_ratios.length > 1)?.id

  return (
    <div className="space-y-5 max-sm:-mx-3">
      <PageHeader title="模型列表" description="复制模型 ID，填入 API 请求的 model 字段。" />
      <Card className="gap-0 overflow-hidden py-0">
        <div className="flex items-center justify-between gap-3 border-b p-3 sm:px-4">
          <label className="relative min-w-0 flex-1 sm:max-w-72">
            <span className="sr-only">搜索模型 ID</span>
            <Search
              aria-hidden="true"
              className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground"
            />
            <Input
              type="search"
              placeholder="搜索模型 ID"
              className="pl-9"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
            />
          </label>
          <span role="status" className="shrink-0 text-xs text-muted-foreground">
            {state.status === 'ready' && `${matches.length} 个模型`}
            {state.status === 'loading' && <span className="sr-only">正在加载模型</span>}
          </span>
        </div>
        <Table
          aria-label="可用模型及价格倍率"
          aria-busy={state.status === 'loading'}
          className="table-fixed"
        >
          <TableHeader>
            <TableRow>
              <TableHead scope="col" className="w-[56%] px-2 sm:px-4">
                模型 ID
              </TableHead>
              <TableHead scope="col" className="px-2 text-right sm:px-4">
                价格倍率
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {state.status === 'loading' &&
              [0, 1, 2].map((row) => (
                <TableRow key={row} aria-hidden="true">
                  <TableCell className="h-14 px-4">
                    <Skeleton className="h-4 w-2/3 max-w-44" />
                  </TableCell>
                  <TableCell className="px-4">
                    <Skeleton className="ml-auto h-4 w-12" />
                  </TableCell>
                </TableRow>
              ))}
            {state.status === 'error' && (
              <TableRow>
                <TableCell colSpan={2} className="h-32 text-center">
                  <div role="alert" className="mb-2 text-sm text-muted-foreground">
                    暂时无法加载模型
                  </div>
                  <Button type="button" variant="outline" size="sm" onClick={retry}>
                    重试
                  </Button>
                </TableCell>
              </TableRow>
            )}
            {state.status === 'ready' && matches.length === 0 && (
              <TableRow>
                <TableCell colSpan={2} className="h-32 text-center text-muted-foreground">
                  {models.length === 0 ? '暂无可用模型' : '没有匹配的模型'}
                </TableCell>
              </TableRow>
            )}
            {matches.map((model) => (
              <ModelCatalogRow
                key={model.id}
                model={model}
                initiallyExpanded={model.id === firstRangeId}
              />
            ))}
          </TableBody>
        </Table>
      </Card>
      <p className="flex items-start gap-2 text-xs leading-5 text-muted-foreground">
        <Info aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
        1× 表示按本次调用采用的价格方案原价计费。实际倍率可在使用日志中核对。
      </p>
    </div>
  )
}
