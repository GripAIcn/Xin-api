import assert from 'node:assert/strict'
import { test } from 'node:test'

import { buildModelPayload } from '../src/lib/model-payload'
import { modelPriceLabel, modelPriceOptions } from '../src/lib/model-price-options'

test('模型定价表单只允许新选启用方案，并展示已绑定的禁用或缺失方案', () => {
  const prices = [
    { id: 1, name: '标准价', status: 'active' },
    { id: 2, name: '旧方案', status: 'disabled' },
  ] as const
  for (const selected of ['0', '2']) {
    assert.deepEqual(modelPriceOptions([...prices], selected), [
      { value: '1', label: '标准价', disabled: false },
      { value: '2', label: '旧方案（已禁用）', disabled: true },
    ])
  }
  assert.deepEqual(modelPriceOptions([...prices], '3').at(-1), {
    value: '3', label: '当前方案 #3（暂不可选）', disabled: true,
  })
})

test('编辑其他设置会保留并发更新的价格，只在主动改价时提交原始定价', () => {
  const values = {
    name: 'shared', upstream_model: 'upstream', status: 'active' as const,
    context_length: '8192', max_output_tokens: '', capabilities: '', model_price_id: '0', ratio: '2',
  }
  const original = { model_price_id: null, ratio: 2 }
  const unchanged = buildModelPayload(values, original)
  assert.equal(unchanged.context_length, 8192)
  assert.ok(!('model_price_id' in unchanged) && !('ratio' in unchanged) && !('expected_pricing' in unchanged))

  const bound = buildModelPayload({ ...values, model_price_id: '7' }, original)
  assert.equal(bound.model_price_id, 7)
  assert.ok(!('ratio' in bound))
  assert.deepEqual(bound.expected_pricing, { model_price_id: 0, ratio: 2 })
  const changedRatio = buildModelPayload({ ...values, ratio: '1.5' }, original)
  assert.equal(changedRatio.ratio, 1.5)
  assert.ok(!('model_price_id' in changedRatio))
  assert.deepEqual(changedRatio.expected_pricing, bound.expected_pricing)
  const unbound = buildModelPayload(values, { model_price_id: 7, ratio: 2 })
  assert.equal(unbound.model_price_id, 0)
  assert.deepEqual(unbound.expected_pricing, { model_price_id: 7, ratio: 2 })
})


test('模型明细展示直接、继承、失效和无定价', () => {
  const plan = { effective_price_id: 7, effective_price_name: '标准', effective_price_status: 'active' }
  assert.equal(modelPriceLabel({ ...plan, price_source: 'direct' }), '标准 · 直接绑定')
  assert.equal(modelPriceLabel({ ...plan, price_source: 'inherited' }), '标准 · 同名继承')
  assert.equal(modelPriceLabel({ ...plan, price_source: 'inherited', effective_price_status: 'disabled' }), '标准（已禁用） · 同名继承')
  assert.equal(modelPriceLabel({ price_source: 'direct', effective_price_id: 7 }), '方案 #7（缺失） · 直接绑定')
  assert.equal(modelPriceLabel({ price_source: 'unbound' }), '未定价')
})
