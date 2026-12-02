import React from 'react'
import assert from 'node:assert/strict'
import { beforeEach, test } from 'node:test'
import { AxiosError, type AxiosResponse, type InternalAxiosRequestConfig } from 'axios'
import { renderToStaticMarkup } from 'react-dom/server'
import DashboardTrendChart from '../src/components/DashboardTrendChart'
import { resolveRange } from '../src/lib/time-range'
import apiClient, { watchSession } from '../src/lib/api-client'
import { formatDate } from '../src/lib/format'
import { useAuthStore } from '../src/stores/auth'
import { useBillingStore } from '../src/stores/billing'
import { useLogsStore } from '../src/stores/logs'

const values = new Map<string, string>()
const redirects: string[] = []
const events = new EventTarget()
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
    addEventListener: events.addEventListener.bind(events),
    removeEventListener: events.removeEventListener.bind(events),
    location: { pathname: '/dashboard', assign: (path: string) => redirects.push(path), reload: () => redirects.push('reload') },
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
  useBillingStore.setState({ filters: { model: 'previous' }, page: 3 })
  apiClient.defaults.adapter = async (config) => {
    assert.deepEqual(config.params, { ...range, page: 1, page_size: 20 })
    return response(config, 20000, { list: [], total: 0, page: 1, page_size: 20 })
  }
  await store.fetchList({ filters: range })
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
  const oldRequest = store.fetchList({ filters: { model: 'old' } })
  await store.fetchList({ filters: resolveRange('today') })
  finishOld()
  await oldRequest
  assert.equal(useBillingStore.getState().list[0]?.id, 42)
})

for (const [label, store] of [['账单', useBillingStore], ['日志', useLogsStore]] as const) {
  test(`${label}翻页和切换每页条数失败时保留成功查询的页码、行和筛选`, async () => {
    const { fetchList } = store.getState()
    apiClient.defaults.adapter = async (config) =>
      response(config, 20000, { list: [{ id: 11 }], total: 25, page: 1, page_size: 20 })
    await fetchList({ filters: { model: 'ModelA' } })
    const success = store.getState()
    apiClient.defaults.adapter = async (config) => {
      throw new AxiosError('service unavailable', 'ERR_BAD_RESPONSE', config, null, response(config, 50001, null, 503))
    }
    for (const query of [{ page: 2 }, { pageSize: 50 }, { filters: { model: 'ModelB' } }]) {
      await assert.rejects(fetchList(query))
      const state = store.getState()
      assert.equal(state.page, 1)
      assert.equal(state.pageSize, 20)
      assert.equal(state.total, 25)
      assert.deepEqual(state.filters, { model: 'ModelA' })
      assert.deepEqual(state.list, success.list)
      assert.ok(state.error)
    }
    apiClient.defaults.adapter = async (config) => {
      assert.deepEqual(config.params, { model: 'ModelA', page: 2, page_size: 20 })
      return response(config, 20000, { list: [{ id: 22 }], total: 25, page: 2, page_size: 20 })
    }
    await fetchList({ page: 2 })
    assert.equal(store.getState().page, 2)
    assert.equal(store.getState().list[0]?.id, 22)
  })
}

test('日志筛选使用浏览器所在时区的日历边界，并发送带时区的时间', async (t) => {
  const previousTZ = process.env.TZ
  t.after(() => {
    if (previousTZ === undefined) delete process.env.TZ
    else process.env.TZ = previousTZ
  })
  process.env.TZ = 'Asia/Shanghai'
  const now = new Date('2026-12-02T04:34:56.987Z')
  assert.equal(formatDate('2026-12-01T16:01:02Z'), '2026-12-02 00:01:02')
  assert.equal(formatDate('2026-12-02T01:01:02+09:00'), '2026-12-02 00:01:02')
  const store = useLogsStore.getState()
  for (const [range, start] of [
    ['today', '2026-12-01T16:00:00.000Z'],
    ['week', '2026-11-29T16:00:00.000Z'],
    ['month', '2026-11-30T16:00:00.000Z'],
  ] as const) {
    apiClient.defaults.adapter = async (config) => {
      assert.equal(config.params.start_time, start)
      assert.equal(config.params.end_time, '2026-12-02T04:34:56.987Z')
      return response(config, 20000, { list: [], total: 0, page: 1, page_size: 20 })
    }
    await store.fetchList({ filters: resolveRange(range, now) })
  }
  process.env.TZ = 'America/New_York'
  const afterClockChange = new Date('2026-03-08T15:00:00Z')
  assert.equal(formatDate(afterClockChange.toISOString()), '2026-03-08 11:00:00')
  assert.equal(resolveRange('today', afterClockChange).start_time, '2026-03-08T05:00:00.000Z')
})

test('另一标签页切换账号时阻止旧页面发送操作和接收在途响应', async (t) => {
  const unwatch = watchSession(() => useAuthStore.getState().token)
  t.after(unwatch)
  let release!: () => void
  let signal!: () => void
  const started = new Promise<void>((resolve) => { signal = resolve })
  const gate = new Promise<void>((resolve) => { release = resolve })
  let sends = 0
  apiClient.defaults.adapter = async (config) => {
    sends++
    assert.equal(config.headers.Authorization, 'Bearer session')
    signal()
    await gate
    return response(config, 20000)
  }
  const pending = apiClient.get('/v1/users/profile')
  await started
  values.set('token', 'another-user')
  // storage 事件可能尚未投递，派发请求时也必须检查。
  await assert.rejects(apiClient.post('/v1/users/1/recharge', {}), /登录账号已切换/)
  release()
  await assert.rejects(pending, /登录账号已切换/)
  assert.equal(sends, 1)
  assert.deepEqual(redirects, ['reload'])
})
