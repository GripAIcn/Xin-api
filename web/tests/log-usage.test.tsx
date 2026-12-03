import assert from 'node:assert/strict'
import { test } from 'node:test'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { TokenUsageSummary } from '@/components/TokenUsage'
import { LogDetailContent } from '@/pages/LogsView'
import type { LogDetail } from '@/types/api'

const pending: LogDetail = {
  id: 12, request_id: 'pending', log_type: 'consumption', status: 'success',
  model: 'example', total_cost: 0, currency: 'USD', created_at: '2026-01-01T00:00:00Z',
  is_stream: false, is_cancelled: false, retry_count: 0, retry_channels: [],
  usage_source: 'upstream', awaiting_reconciliation: true,
  input_tokens: 100, output_tokens: 10, total_tokens: 110, reasoning_tokens: 4,
  cached_input_tokens: 20, cache_creation_tokens: 30,
  cache_write_short_tokens: 0, cache_write_unclassified_tokens: 30,
}

function field(html: string, label: string, value: string) {
  assert.match(html, new RegExp(`>${label}</dt><dd[^>]*>${value}</dd>`))
}

test('待核对请求的原始用量在列表与无账单的日志详情均可查看', () => {
  const summary = renderToStaticMarkup(<TokenUsageSummary usage={pending} />)
  const detail = renderToStaticMarkup(<LogDetailContent detail={pending} isAdmin={false} />)
  for (const html of [summary, detail]) {
    field(html, '普通输入', '50')
    field(html, '输出中的推理', '4')
    field(html, '短时写入', '0')
    field(html, '长时写入', '—')
    field(html, '时长未分类写入', '30')
  }
  field(detail, '缓存写入合计', '30')
  field(detail, '总计', '110')
  assert.ok(detail.includes('待核对，尚未扣款'))
  const error = renderToStaticMarkup(
    <LogDetailContent detail={{ ...pending, log_type: 'error', status: 'error' }} isAdmin />,
  )
  field(error, '缓存写入合计', '30')
})

test('历史记录展示写入合计，缺失的时长和旧列表接口中的缓存分项不补零', () => {
  const legacy = { ...pending, cache_write_short_tokens: undefined, cache_write_unclassified_tokens: undefined }
  const html = renderToStaticMarkup(<TokenUsageSummary usage={legacy} />)
  assert.ok(html.includes('写 30') && html.includes('未记录'))
  assert.ok(!html.includes('时长未分类写入'))
  const oldList = renderToStaticMarkup(
    <TokenUsageSummary usage={{ input_tokens: 100, output_tokens: 10, total_tokens: 110 }} />,
  )
  assert.ok(oldList.includes('100 / 10 / 110') && !oldList.includes('缓存读'))
})
