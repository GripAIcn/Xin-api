import assert from 'node:assert/strict'
import { test } from 'node:test'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import BillingUsageBreakdown from '@/components/BillingUsageBreakdown'
import { ReviewForm } from '@/components/BillingReviewDialog'
import { BillingDetailContent } from '@/pages/BillingView'
import type { BillingLogItem } from '@/types/api'

test('消费展示入账的用量与写入单价，充值和退款仅展示资金信息', () => {
  const row: BillingLogItem = {
    id: 1,
    request_id: 'sample',
    source: 'consumption',
    model: 'sample',
    status: 'settled',
    currency: 'CNY',
    settle_currency: 'CNY',
    amount: -0.000265,
    settle_cost: 0.000265,
    created_at: '2026-01-01T00:00:00Z',
    ratio: 1,
    input_tokens: 100,
    cached_input_tokens: 10,
    cache_creation_tokens: 20,
    output_tokens: 5,
    total_tokens: 105,
    input_price: 2,
    output_price: 3,
    cached_input_price: 1,
    cache_creation_price: 5,
    input_cost: 0.00025,
    output_cost: 0.000015,
    cached_input_cost: 0.00001,
    cache_creation_cost: 0.0001,
  }
  const detail = (patch: Partial<BillingLogItem>) =>
    renderToStaticMarkup(<BillingDetailContent row={{ ...row, ...patch }} isAdmin={false} />)
  const legacy = detail({})
  assert.match(legacy, /计费用量/)
  assert.match(legacy, /普通输入/)
  assert.match(legacy, /缓存写入单价<\/dt><dd[^>]*>5<\/dd>/)
  assert.match(legacy, /写入时长明细　未记录/)
  assert.doesNotMatch(legacy, /短时写入/)

  const split = detail({
    cache_write_short_tokens: 10,
    cache_write_short_price: '4',
    cache_write_long_tokens: 10,
    cache_write_long_price: '6',
  })
  assert.match(split, /长时写入<\/td><td>10<\/td><td>6<\/td>/)
  assert.doesNotMatch(split, /缓存写入单价/)
  assert.doesNotMatch(detail({ reconciliation_result: 'zero_charge' }), /缓存写入单价/)
  for (const source of ['recharge', 'refund'] as const) {
    assert.doesNotMatch(detail({ source }), /计费用量|普通输入|缓存写入/)
  }
})

test('账单展示原单价精度、已核实零用量和未分类写入的小计', () => {
  const html = renderToStaticMarkup(
    <BillingUsageBreakdown
      currency="CNY"
      bill={{
        billing_mode: 'standard',
        pricing_basis: '上游未报实际模式，按标准价计费',
        cache_write_short_tokens: 0,
        cache_write_unclassified_tokens: 20,
        cache_write_short_price: '0.152407407255',
        cache_write_short_cost: '0',
        cache_write_unclassified_cost: '0.0000030481481451',
      }}
    />,
  )
  for (const value of [
    '0.152407407255',
    '0.0000030481481451',
    '时长未分类（按短时价）',
    '上游未报实际模式',
  ])
    assert.ok(html.includes(value))
  assert.match(html, /短时写入<\/td><td>0<\/td>/)
  assert.match(html, /长时写入<\/td><td>—<\/td>/)
})

test('异常账单显示批准的结案说明和各分项的承担方，旧账不虚构模式或缓存明细', () => {
  const html = renderToStaticMarkup(
    <BillingUsageBreakdown
      currency="USD"
      bill={{
        pricing_basis: '渠道仅核实输出量',
        reconciliation_result: 'partial_charge',
        charged_items: '输出 1000 token',
        platform_items: '普通输入',
      }}
    />,
  )
  assert.ok(
    html.includes('仅收可核实分项') &&
      html.includes('渠道仅核实输出量') &&
      html.includes('输出 1000 token') &&
      html.includes('普通输入（金额未核实）'),
  )
  const legacy = renderToStaticMarkup(<BillingUsageBreakdown currency="USD" bill={{}} />)
  assert.ok(legacy.includes('未记录') && !legacy.includes('<table'))
})

test('已核实账单无平台承担分项，待办快照保留可核实模式', () => {
  const settled = renderToStaticMarkup(
    <BillingUsageBreakdown
      currency="CNY"
      bill={{ reconciliation_result: 'verified', charged_items: '输出 100 token' }}
    />,
  )
  assert.ok(settled.includes('平台承担分项　无') && !settled.includes('金额未核实'))
  const form = renderToStaticMarkup(
    <ReviewForm
      item={{
        request_id: 'pending',
        channel_id: 1,
        user_id: 3,
        model: 'example',
        created_at: '2026-01-01T00:00:00Z',
        reason: '缓存计数冲突',
        usage: {},
        known_usage: {},
        known_mode: 'anthropic_fast',
        pricing: {},
      }}
      ledger="local"
      onPosted={() => {}}
      goBack={() => {}}
    />,
  )
  assert.match(form, /known_mode[^\n]*anthropic_fast/)
})
