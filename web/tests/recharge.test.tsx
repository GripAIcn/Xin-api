import assert from 'node:assert/strict'
import { beforeEach, test } from 'node:test'
import apiClient from '../src/lib/api-client'
import { useAuthStore } from '../src/stores/auth'
import { pendingRecharges, useUsersStore } from '../src/stores/users'

const storage = new Map<string, string>()
Object.defineProperty(globalThis, 'sessionStorage', {
  configurable: true,
  value: {
    get length() { return storage.size },
    key: (index: number) => Array.from(storage.keys())[index] ?? null,
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
    removeItem: (key: string) => storage.delete(key),
  },
})
Object.defineProperty(globalThis, 'localStorage', {
  configurable: true, value: { getItem: () => null },
})

beforeEach(() => {
  storage.clear()
  useAuthStore.setState({ username: 'admin' })
})

test('同额新充值独立入账，重开后显式重试原单只确认一次', async () => {
  const ledger = new Map<string, number>()
  const sent: string[] = []
  let loseResponse = true
  let balance = 0
  apiClient.defaults.adapter = async (config) => {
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
  storage.set(JSON.stringify(['recharge', 'admin', 1, 50]), oldID)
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
