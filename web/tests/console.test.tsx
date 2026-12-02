import React from 'react'
import assert from 'node:assert/strict'
import { beforeEach, test } from 'node:test'
import { AxiosError, type AxiosResponse, type InternalAxiosRequestConfig } from 'axios'
import { renderToStaticMarkup } from 'react-dom/server'
import DashboardTrendChart from '../src/components/DashboardTrendChart'
import { resolveRange } from '../src/lib/billing-range'
import apiClient from '../src/lib/api-client'
import { useAuthStore } from '../src/stores/auth'
import { useBillingStore } from '../src/stores/billing'

const values = new Map<string, string>()
const redirects: string[] = []
Object.defineProperty(globalThis, 'localStorage', {
  configurable: true,
  value: {
    setItem: (key: string, value: string) => values.set(key, value),
    getItem: (key: string) => values.get(key) ?? null,
    removeItem: (key: string) => values.delete(key),
  },
})
Object.defineProperty(globalThis, 'window', {
  configurable: true,
  value: {
    location: { pathname: '/dashboard', assign: (path: string) => redirects.push(path) },
  },
})

function response(
  config: InternalAxiosRequestConfig,
  code: number,
  data: unknown = null,
  status = 200,
): AxiosResponse {
  return {
    config,
    status,
    statusText: '',
    headers: {},
    data: { code, data, message: String(code) },
  }
}

beforeEach(() => {
  values.clear()
  values.set('token', 'session')
  values.set('role', 'user')
  values.set('username', 'demo')
  redirects.length = 0
  useAuthStore.getState().recoverFromStorage()
})

test('临时断网和服务故障保留会话，重试后恢复', async () => {
  const auth = useAuthStore.getState()
  for (const code of ['ERR_NETWORK', 'ECONNABORTED', 'ERR_BAD_RESPONSE']) {
    apiClient.defaults.adapter = async (config) => {
      throw new AxiosError(
        'unavailable',
        code,
        config,
        null,
        code === 'ERR_BAD_RESPONSE' ? response(config, 50001, null, 503) : undefined,
      )
    }
    assert.equal(await auth.validateToken(), false)
    assert.equal(useAuthStore.getState().validationFailed, true)
    assert.equal(values.get('token'), 'session')
    assert.deepEqual(redirects, [])
  }
  apiClient.defaults.adapter = async (config) =>
    response(config, 20000, { role: 'admin', must_change_password: true })
  assert.equal(await auth.validateToken(), true)
  assert.equal(useAuthStore.getState().isAdmin, true)
  assert.equal(useAuthStore.getState().mustChangePassword, true)
  assert.equal(useAuthStore.getState().validationFailed, false)
})

for (const status of [200, 401]) {
  test(`接口返回 HTTP ${status} 的认证失败会清理凭证`, async () => {
    apiClient.defaults.adapter = async (config) => {
      if (status === 401)
        throw new AxiosError(
          'Unauthorized',
          'ERR_BAD_REQUEST',
          config,
          null,
          response(config, 0, null, 401),
        )
      return response(config, 40101)
    }
    await assert.rejects(apiClient.get('/v1/users/profile'))
    assert.equal(values.size, 0)
    assert.deepEqual(redirects, ['/login'])
  })
}

test('旧密码错误时确认登录态，保留有效会话', async () => {
  apiClient.defaults.adapter = async (config) =>
    config.method === 'put' ? response(config, 40101) : response(config, 20000, { role: 'user' })
  await assert.rejects(apiClient.put('/v1/users/password', {}))
  assert.equal(values.get('token'), 'session')
  assert.deepEqual(redirects, [])
})

test('当天账单从本地零点开始，重置清掉旧筛选并回到第一页', async () => {
  const now = new Date(2026, 11, 2, 12, 34, 56)
  const range = resolveRange('today', now)
  assert.equal(range.start_time, new Date(2026, 11, 2, 0, 0).toISOString())
  assert.equal(range.end_time, now.toISOString())
  const store = useBillingStore.getState()
  store.setFilter({ model: 'previous' })
  store.setPage(3)
  store.setFilter(range)
  apiClient.defaults.adapter = async (config) => {
    assert.deepEqual(config.params, { ...range, page: 1, page_size: 20 })
    return response(config, 20000, { list: [], total: 0, page: 1, page_size: 20 })
  }
  await store.fetchList()
})

test('趋势图使用 CSS 像素刻度，提供可通过键盘和触摸切换的时间点', () => {
  const markup = renderToStaticMarkup(
    <DashboardTrendChart
      data={[
        { label: '08:00', title: '08:00 · 请求数 7', value: 7 },
        { label: '09:00', title: '09:00 · 请求数 9', value: 9 },
      ]}
      color="blue"
      formatValue={String}
      ariaLabel="请求量趋势"
    />,
  )
  assert.doesNotMatch(markup, /viewBox=/)
  assert.match(markup, /font-size="12"/)
  assert.match(markup, /type="range"/)
  assert.match(markup, /aria-label="请求量趋势时间点"/)
  assert.match(markup, /aria-valuetext="08:00 · 请求数 7"/)
})

test('旧账单查询晚于新查询返回时保留新结果', async () => {
  let finishOld!: () => void
  const oldPending = new Promise<void>((resolve) => { finishOld = resolve })
  apiClient.defaults.adapter = async (config) => {
    const isOld = config.params.model === 'old'
    if (isOld) await oldPending
    const id = isOld ? 41 : 42
    return response(config, 20000, { list: [{ id }], total: 1, page: 1, page_size: 20 })
  }
  const store = useBillingStore.getState()
  store.setFilter({ model: 'old' })
  const oldRequest = store.fetchList()
  store.setFilter(resolveRange('today'))
  await store.fetchList()
  finishOld()
  await oldRequest
  assert.equal(useBillingStore.getState().list[0]?.id, 42)
})
