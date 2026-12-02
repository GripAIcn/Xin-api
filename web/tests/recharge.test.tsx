import assert from 'node:assert/strict'
import { beforeEach, test } from 'node:test'
import apiClient from '../src/lib/api-client'
import { useAuthStore } from '../src/stores/auth'
import { pendingRecharges, useUsersStore } from '../src/stores/users'

const storage = new Map<string, string>()
const tabStorage = new Map<string, string>()
function installStorage(name: 'localStorage' | 'sessionStorage', entries: Map<string, string>) {
  Object.defineProperty(globalThis, name, { configurable: true, value: {
    get length() { return entries.size },
    key: (index: number) => Array.from(entries.keys())[index] ?? null,
    getItem: (key: string) => entries.get(key) ?? null,
    setItem: (key: string, value: string) => entries.set(key, value),
    removeItem: (key: string) => entries.delete(key),
  } })
}
installStorage('sessionStorage', tabStorage)
installStorage('localStorage', storage)

beforeEach(() => {
  storage.clear()
  tabStorage.clear()
  useAuthStore.setState({ username: 'admin' })
})

test('同额新充值独立入账，重开后显式重试原单只确认一次', async () => {
  const ledger = new Map<string, number>()
  const sent: string[] = []
  let loseResponse = true
  let balance = 0
  apiClient.defaults.adapter = async (config) => {
    if (config.method === 'get') throw new Error('offline')
    const { operation_id, amount } = JSON.parse(config.data)
    sent.push(operation_id)
    if (!ledger.has(operation_id)) {
      ledger.set(operation_id, amount)
      balance += amount
    }
    if (loseResponse) throw new Error('response lost')
    return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 20000, data: { id: 1, balance } } }
  }

  const { recharge } = useUsersStore.getState()
  await assert.rejects(recharge(1, 100), /response lost/)
  assert.equal(balance, 100)
  assert.match(sent[0], /^[a-f0-9]{32}$/)
  assert.deepEqual(pendingRecharges(1).map((p) => p.operationID), [sent[0]])

  // 同一标签页再次打开弹窗，选择另一笔充值，同时保留原单的重试入口。
  await assert.rejects(recharge(1, 100), /response lost/)
  assert.notEqual(sent[1], sent[0])
  assert.equal(balance, 200)
  assert.deepEqual(pendingRecharges(1).map((p) => p.operationID).sort(), sent.slice().sort())

  loseResponse = false
  await recharge(1, 100, sent[1])
  assert.equal(sent[2], sent[1])
  assert.deepEqual(pendingRecharges(1).map((p) => p.operationID), [sent[0]])
  await recharge(1, 100, sent[0])
  assert.equal(sent[3], sent[0])
  assert.equal(balance, 200)
  assert.equal(storage.size, 0)
  await recharge(1, 100)
  assert.equal(balance, 300)
})

test('升级后可重试旧充值，其他管理员、用户和金额不能复用原单', async () => {
  const oldID = '0'.repeat(32)
  tabStorage.set(JSON.stringify(['recharge', 'admin', 1, 50]), oldID)
  const { recharge } = useUsersStore.getState()
  let requests = 0
  apiClient.defaults.adapter = async (config) => {
    requests++
    assert.deepEqual(JSON.parse(config.data), { amount: 50, operation_id: oldID })
    return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 20000, data: { id: 1 } } }
  }
  assert.deepEqual(pendingRecharges(2), [])
  await assert.rejects(recharge(2, 50, oldID))
  await assert.rejects(recharge(1, 100, oldID))
  useAuthStore.setState({ username: 'another-admin' })
  assert.deepEqual(pendingRecharges(1), [])
  await assert.rejects(recharge(1, 50, oldID))
  assert.equal(requests, 0)
  useAuthStore.setState({ username: 'admin' })
  await recharge(1, 50, pendingRecharges(1)[0].operationID)
  assert.equal(requests, 1)
  assert.equal(tabStorage.size, 0)
  assert.equal(storage.size, 0)
})

test('忽略损坏的充值键和单号，时间损坏的可识别订单仍可恢复', () => {
  const validID = '1'.repeat(32)
  storage.set('["recharge","admin",1,', validID)
  storage.set(JSON.stringify(['recharge', 'admin', 1, 20]), 'broken-id')
  storage.set(JSON.stringify(['recharge', 'admin', 1, 10, 9e19, validID]), validID)
  const pending = pendingRecharges(1)
  assert.equal(pending.length, 1)
  assert.equal(pending[0].operationID, validID)
  assert.equal(pending[0].createdAt, undefined)
})

test('充值响应丢失后只读查询，已入账时确认并刷新余额', async () => {
  const calls: string[] = []
  let operation = ''
  apiClient.defaults.adapter = async (config) => {
    calls.push(config.method!)
    if (config.method === 'post') {
      operation = JSON.parse(config.data).operation_id
      throw new Error('response lost')
    }
    assert.equal(config.url, `/v1/users/1/recharges/${operation}`)
    return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 20000, data: { posted: true, amount: 100, balance: 120 } } }
  }
  useUsersStore.setState({ users: [{ id: 1, balance: 20 } as import('../src/types/api').User] })
  await useUsersStore.getState().recharge(1, 100)
  assert.deepEqual(calls, ['post', 'get'])
  assert.equal(useUsersStore.getState().users[0].balance, 120)
  assert.deepEqual(pendingRecharges(1), [])
})

test('标签页关闭后仍可查询原单，未确认的重试即使被拒绝也保留原单', async () => {
  const { recharge, checkRecharge } = useUsersStore.getState()
  let posted = false
  let rejectRetry = false
  let posts = 0
  apiClient.defaults.adapter = async (config) => {
    if (config.method === 'post') {
      posts++
      if (!rejectRetry) throw new Error('timeout')
      return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 40301, message: 'forbidden' } }
    }
    return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 20000, data: { posted, amount: posted ? 50 : undefined, balance: posted ? 50 : 0 } } }
  }
  await assert.rejects(recharge(1, 50), /timeout/)
  tabStorage.clear()
  const [record] = pendingRecharges(1)
  assert.equal(await checkRecharge(1, record.operationID), false)
  rejectRetry = true
  await assert.rejects(recharge(1, 50, record.operationID), /forbidden/)
  assert.deepEqual(pendingRecharges(1), [record])
  posted = true
  assert.equal(await checkRecharge(1, record.operationID), true)
  assert.equal(posts, 2)
  assert.deepEqual(pendingRecharges(1), [])
})

test('明确拒绝的新单不留在待确认列表', async () => {
  apiClient.defaults.adapter = async (config) => {
    assert.equal(config.method, 'post')
    return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 40001, message: 'invalid' } }
  }
  await assert.rejects(useUsersStore.getState().recharge(1, 100), /invalid/)
  assert.deepEqual(pendingRecharges(1), [])
})

test('订单查询发现金额冲突时保留待核对记录', async () => {
  const operation = '7'.repeat(32)
  storage.set(JSON.stringify(['recharge', 'admin', 1, 100, null, operation]), operation)
  apiClient.defaults.adapter = async (config) => ({
    config, status: 200, statusText: 'OK', headers: {},
    data: { code: 20000, data: { posted: true, amount: 50, balance: 60 } },
  })
  await assert.rejects(useUsersStore.getState().checkRecharge(1, operation), /入账金额/)
  assert.equal(pendingRecharges(1)[0].operationID, operation)
})
