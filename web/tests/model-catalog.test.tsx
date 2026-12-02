import assert from 'node:assert/strict'
import { test } from 'node:test'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { fetchModelCatalog } from '../src/api/modules/models'
import apiClient from '../src/lib/api-client'
import { ModelCatalogRow } from '../src/pages/ModelCatalogView'
import type { ModelCatalogItem } from '../src/types/api'

function renderRow(model: ModelCatalogItem, initiallyExpanded = false) {
  return renderToStaticMarkup(
    <table><tbody><ModelCatalogRow model={model} initiallyExpanded={initiallyExpanded} /></tbody></table>,
  )
}

test('控制台使用登录凭证读取模型列表，并保留十进制倍率精度', async (t) => {
  const expected: ModelCatalogItem[] = [
    { id: 'catalog/test-model', paid_ratios: ['0.8125', '1', '10'], has_free_route: true },
  ]
  const originalAdapter = apiClient.defaults.adapter
  const previousStorage = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  t.after(() => {
    apiClient.defaults.adapter = originalAdapter
    if (previousStorage) Object.defineProperty(globalThis, 'localStorage', previousStorage)
    else Reflect.deleteProperty(globalThis, 'localStorage')
  })
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: { getItem: (key: string) => key === 'token' ? 'catalog-test-session' : null },
  })
  apiClient.defaults.adapter = async (config) => {
    assert.equal(config.method, 'get')
    assert.equal(config.url, '/v1/model-catalog')
    assert.equal(config.headers.Authorization, 'Bearer catalog-test-session')
    return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 20000, data: expected } }
  }
  assert.deepEqual(await fetchModelCatalog(), expected)
})

test('免费模型和单一倍率各自显示，保留可复制的完整模型 ID', () => {
  const model = { id: 'group/model-v1', paid_ratios: [], has_free_route: true }
  const free = renderRow(model)
  assert.match(free, /aria-label="复制 group\/model-v1"/)
  assert.match(free, /免费/)
  assert.doesNotMatch(free, /\d×| aria-expanded="/)
  const paid = renderRow({ ...model, paid_ratios: ['0.8125'], has_free_route: false })
  assert.match(paid, /0\.8125×/)
  assert.doesNotMatch(paid, /免费| aria-expanded="/)
  const mixed = renderRow({ ...model, paid_ratios: ['0.8125'] })
  assert.match(mixed, /免费或 0\.8125×/)
  assert.doesNotMatch(mixed, / aria-expanded="/)
})

test('存在免费配置时，倍率范围及展开值完整呈现', () => {
  const mixed = { id: 'multi', paid_ratios: ['0.8125', '1', '10'], has_free_route: true }
  const collapsed = renderRow(mixed)
  assert.match(collapsed, /免费/)
  assert.match(collapsed, /0\.8125×/)
  assert.match(collapsed, /10×/)
  assert.match(collapsed, /aria-expanded="false"/)
  const expanded = renderRow(mixed, true)
  assert.match(expanded, /aria-expanded="true"/)
  assert.match(expanded, />1×</)
})
