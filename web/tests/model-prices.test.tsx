import assert from 'node:assert/strict'
import { test } from 'node:test'

import { modelPriceOptions } from '../src/lib/model-price-options'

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
