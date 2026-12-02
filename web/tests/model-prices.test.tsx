import assert from 'node:assert/strict'
import { test } from 'node:test'
import { buildPriceRules, editTiers, effectiveRate, emptyTier } from '@/lib/price-plan'
import { fetchPriceModels } from '@/api/modules/prices'
import apiClient from '@/lib/api-client'

import { buildModelPayload } from '../src/lib/model-payload'
import { modelPriceLabel, modelPriceOptions } from '../src/lib/model-price-options'

test('零绑定的价格方案可打开编辑，空响应解码为空列表', async (t) => {
  t.mock.method(apiClient, 'get', async () => ({ data: { code: 20000, message: 'ok' } }))
  assert.deepEqual(await fetchPriceModels(5), [])
})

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
    value: '3',
    label: '当前方案 #3（暂不可选）',
    disabled: true,
  })
})

test('编辑其他设置会保留并发更新的价格，只在主动改价时提交原始定价', () => {
  const values = {
    name: 'shared',
    upstream_model: 'upstream',
    status: 'active' as const,
    context_length: '8192',
    max_output_tokens: '',
    capabilities: '',
    model_price_id: '0',
    ratio: '2',
  }
  const original = { model_price_id: null, ratio: 2 }
  const unchanged = buildModelPayload(values, original)
  assert.equal(unchanged.context_length, 8192)
  assert.ok(
    !('model_price_id' in unchanged) &&
      !('ratio' in unchanged) &&
      !('expected_pricing' in unchanged),
  )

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
  const plan = {
    effective_price_id: 7,
    effective_price_name: '标准',
    effective_price_status: 'active',
  }
  assert.equal(modelPriceLabel({ ...plan, price_source: 'direct' }), '标准 · 直接绑定')
  assert.equal(modelPriceLabel({ ...plan, price_source: 'inherited' }), '标准 · 同名继承')
  assert.equal(
    modelPriceLabel({ ...plan, price_source: 'inherited', effective_price_status: 'disabled' }),
    '标准（已禁用） · 同名继承',
  )
  assert.equal(
    modelPriceLabel({ price_source: 'direct', effective_price_id: 7 }),
    '方案 #7（缺失） · 直接绑定',
  )
  assert.equal(modelPriceLabel({ price_source: 'unbound' }), '未定价')
})



test('兼容旧写价，完整保留分档精度和零倍率', () => {
  const tier = emptyTier()
  tier.rates = {
    input_price: '999999999999.12345678',
    output_price: '1',
    cached_input_price: '0',
    cache_write_short_price: '0.15',
    cache_write_long_price: '0.15',
  }
  tier.splitPrices = false
  const single = buildPriceRules([tier])
  assert.equal(single[0]?.cache_write_short_price, null)
  assert.deepEqual(buildPriceRules(editTiers(single)), single)
  tier.modes = { anthropic_fast: '0' }
  const long = { ...tier, minimum: '100001', modes: { anthropic_fast: '2.1234' } }
  const advanced = buildPriceRules([tier, long])
  assert.equal(advanced.length, 4)
  assert.equal(advanced[0]?.input_price, '999999999999.12345678')
  assert.equal(advanced[3]?.input_price, null)
  assert.equal(advanced[1]?.mode_multiplier, '0')
  assert.deepEqual(buildPriceRules(editTiers(advanced)), advanced)
  assert.equal(effectiveRate('0.12345678', '1.2345'), '0.15240739491')
  assert.equal(effectiveRate('15.00', '0'), '0')
  tier.rates.cache_write_short_price = ''
  assert.throws(() => buildPriceRules([tier]), /短时缓存写入/)
})
