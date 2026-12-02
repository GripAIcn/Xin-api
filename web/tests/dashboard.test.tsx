import assert from 'node:assert/strict'
import { afterEach, beforeEach, test } from 'node:test'
import type { InternalAxiosRequestConfig } from 'axios'
import apiClient from '../src/lib/api-client'
import { dashboardBuckets } from '../src/lib/dashboard-trend'
import { useDashboardStore } from '../src/stores/dashboard'
import type { DashboardStats, DashboardTrendPoint } from '../src/types/api'

function stats(overrides: Partial<DashboardStats> = {}): DashboardStats {
  return {
    range: 'today',
    start_time: '2026-12-02T00:00:00+08:00',
    end_time: '2026-12-02T04:35:00+08:00',
    overview: {
      request_count: 0,
      success_count: 0,
      error_count: 0,
      success_rate: 0,
      input_tokens: 0,
      output_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      currency: 'CNY',
      avg_latency_ms: 0,
      avg_ttft_ms: 0,
    },
    trend: [],
    top_models: [],
    top_channels: [],
    top_errors: [],
    ...overrides,
  }
}

function point(bucket_start: string, count: number): DashboardTrendPoint {
  return {
    bucket_start,
    request_count: count,
    success_count: count,
    error_count: 0,
    input_tokens: count * 6,
    output_tokens: count * 4,
    total_tokens: count * 10,
    total_cost: count / 2,
  }
}

test('今日趋势保留首尾和中间没有调用的小时，并把三项指标补为零', () => {
  const buckets = dashboardBuckets(
    stats({
      trend: [point('2026-12-02T01:00:00+08:00', 2), point('2026-12-02T03:00:00+08:00', 3)],
    }),
  )
  assert.deepEqual(
    buckets.map((b) => [b.request_count, b.total_tokens, b.total_cost]),
    [
      [0, 0, 0],
      [2, 20, 1],
      [0, 0, 0],
      [3, 30, 1.5],
      [0, 0, 0],
    ],
  )
  assert.equal(new Set(buckets.map((b) => b.label)).size, 5)
})

test('近 7 天跨越非整日起止点时保留首尾两个部分日期桶', () => {
  const buckets = dashboardBuckets(
    stats({
      range: '7d',
      start_time: '2026-11-25T14:35:00+08:00',
      end_time: '2026-12-02T14:35:00+08:00',
      trend: [
        point('2026-11-25T00:00:00Z', 5),
        point('2026-11-27T00:00:00Z', 6),
        point('2026-12-02T00:00:00Z', 7),
      ],
    }),
  )
  assert.deepEqual(
    buckets.map((b) => b.request_count),
    [5, 0, 6, 0, 0, 0, 0, 7],
  )
  assert.equal(new Set(buckets.map((b) => b.label)).size, 8)
})

test('整个时段都没有活动时保留空趋势', () => {
  assert.deepEqual(dashboardBuckets(stats()), [])
  assert.deepEqual(dashboardBuckets(null), [])
})

function success(config: InternalAxiosRequestConfig, data: DashboardStats) {
  return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 20000, data } }
}

const originalAdapter = apiClient.defaults.adapter
const originalStorage = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')

beforeEach(() => {
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: { getItem: () => 'test-session' },
  })
  useDashboardStore.setState(useDashboardStore.getInitialState())
})

afterEach(() => {
  apiClient.defaults.adapter = originalAdapter
  if (originalStorage) Object.defineProperty(globalThis, 'localStorage', originalStorage)
  else Reflect.deleteProperty(globalThis, 'localStorage')
})

test('同一范围刷新失败时保留上次结果，重试成功后清除错误并更新统计', async () => {
  const store = useDashboardStore.getState()
  const first = stats()
  const updated = stats({ trend: [point('2026-12-02T01:00:00+08:00', 3)] })
  apiClient.defaults.adapter = async (config) => success(config, first)
  await store.fetchStats()

  apiClient.defaults.adapter = async () => {
    throw new Error('服务暂时不可用')
  }
  const refresh = store.fetchStats()
  assert.equal(useDashboardStore.getState().loading, true)
  assert.deepEqual(useDashboardStore.getState().stats, first)
  await refresh
  assert.equal(useDashboardStore.getState().loading, false)
  assert.equal(useDashboardStore.getState().error, '服务暂时不可用')
  assert.deepEqual(useDashboardStore.getState().stats, first)

  apiClient.defaults.adapter = async (config) => success(config, updated)
  await store.fetchStats()
  assert.equal(useDashboardStore.getState().error, null)
  assert.equal(useDashboardStore.getState().loading, false)
  assert.deepEqual(useDashboardStore.getState().stats, updated)
})

test('切换范围立即清除旧数据，上一范围的在途响应不能在新范围请求前回填', async () => {
  const store = useDashboardStore.getState()
  const today = stats()
  apiClient.defaults.adapter = async (config) => success(config, today)
  await store.fetchStats()
  let finishOld!: () => void
  const pending = new Promise<void>((resolve) => {
    finishOld = resolve
  })
  apiClient.defaults.adapter = async (config) => {
    await pending
    return success(config, today)
  }
  const oldRequest = store.fetchStats()
  store.setRange('7d')
  assert.equal(useDashboardStore.getState().stats, null)
  assert.equal(useDashboardStore.getState().loading, true)
  finishOld()
  await oldRequest
  assert.equal(useDashboardStore.getState().range, '7d')
  assert.equal(useDashboardStore.getState().stats, null)
  assert.equal(useDashboardStore.getState().loading, true)

  const week = stats({ range: '7d' })
  apiClient.defaults.adapter = async (config) => {
    assert.equal(config.params.range, '7d')
    return success(config, week)
  }
  await store.fetchStats()
  assert.deepEqual(useDashboardStore.getState().stats, week)
  assert.equal(useDashboardStore.getState().error, null)
  assert.equal(useDashboardStore.getState().loading, false)
})

test('新范围已经加载完成后，旧范围较晚返回的错误不影响当前结果', async () => {
  const store = useDashboardStore.getState()
  const month = stats({ range: '30d' })
  let finishOld!: () => void
  const pending = new Promise<void>((resolve) => {
    finishOld = resolve
  })
  apiClient.defaults.adapter = async (config) => {
    if (config.params.range === 'today') {
      await pending
      throw new Error('旧请求超时')
    }
    return success(config, month)
  }
  const oldRequest = store.fetchStats('today')
  store.setRange('30d')
  await store.fetchStats()
  finishOld()
  await oldRequest
  assert.equal(useDashboardStore.getState().error, null)
  assert.equal(useDashboardStore.getState().loading, false)
  assert.deepEqual(useDashboardStore.getState().stats, month)
})
