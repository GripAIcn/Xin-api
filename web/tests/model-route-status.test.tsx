import assert from 'node:assert/strict'
import { test } from 'node:test'

import { summarizeStatus } from '../src/lib/models'
import type { ModelChannelEntry } from '../src/types/api'

test('模型开关启用时，汇总仍按实际可路由的渠道计数', () => {
  const enabled: ModelChannelEntry = {
    model_id: 1, channel_id: 1, channel_name: 'a', channel_provider: 'openai',
    upstream_model: 'shared', channel_status: 'active', status: 'active',
    capabilities: [], ratio: 1, routable: true,
  }
  const invalidPrice = { ...enabled, routable: false }
  const circuitOpen = { ...enabled, channel_status: 'circuit_open', routable: false }
  assert.deepEqual(summarizeStatus([invalidPrice, circuitOpen]), { tone: 'muted', label: '无可用路由' })
  assert.deepEqual(summarizeStatus([enabled, invalidPrice, circuitOpen]), { tone: 'warning', label: '1 / 3 可路由' })
  assert.deepEqual(summarizeStatus([enabled]), { tone: 'success', label: '全部可路由' })
})
