import assert from 'node:assert/strict'
import { beforeEach, test, type TestContext } from 'node:test'
import apiClient from '../src/lib/api-client'
import { useAuthStore } from '../src/stores/auth'
import { lastConfirmedRecharge, pendingRecharges, watchPendingRecharges, useUsersStore } from '../src/stores/users'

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

function replaceGlobal(t: TestContext, key: string, value: unknown) {
  const original = Object.getOwnPropertyDescriptor(globalThis, key)
  Object.defineProperty(globalThis, key, { configurable: true, value })
  t.after(() => {
    if (original) Object.defineProperty(globalThis, key, original)
    else Reflect.deleteProperty(globalThis, key)
  })
}

// Node 20 未提供 Web Locks。普通用例只需执行临界区，事务互斥由并发用例单独验证。
if (!globalThis.navigator?.locks) {
  Object.defineProperty(globalThis, 'navigator', { configurable: true,
    value: { locks: { request: (_scope: string, run: () => void) => run() } },
  })
}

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
  await assert.rejects(recharge(1, 100, { acknowledgedPending: [sent[0]] }), /response lost/)
  assert.notEqual(sent[1], sent[0])
  assert.equal(balance, 200)
  assert.deepEqual(pendingRecharges(1).map((p) => p.operationID).sort(), sent.slice().sort())

  loseResponse = false
  await recharge(1, 100, { retryOperationID: sent[1] })
  assert.equal(sent[2], sent[1])
  assert.deepEqual(pendingRecharges(1).map((p) => p.operationID), [sent[0]])
  await recharge(1, 100, { retryOperationID: sent[0] })
  assert.equal(sent[3], sent[0])
  assert.equal(balance, 200)
  assert.equal(lastConfirmedRecharge(1), sent[0])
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
    return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 20000, data: { id: 1, balance: 50 } } }
  }
  assert.deepEqual(pendingRecharges(2), [])
  await assert.rejects(recharge(2, 50, { retryOperationID: oldID }))
  await assert.rejects(recharge(1, 100, { retryOperationID: oldID }))
  useAuthStore.setState({ username: 'another-admin' })
  assert.deepEqual(pendingRecharges(1), [])
  await assert.rejects(recharge(1, 50, { retryOperationID: oldID }))
  assert.equal(requests, 0)
  useAuthStore.setState({ username: 'admin' })
  await recharge(1, 50, { retryOperationID: pendingRecharges(1)[0].operationID })
  assert.equal(requests, 1)
  assert.equal(tabStorage.size, 0)
  assert.equal(lastConfirmedRecharge(1), oldID)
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
  await assert.rejects(recharge(1, 50, { retryOperationID: record.operationID }), /forbidden/)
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

test('预先打开的充值弹窗接收跨页登记，事件送达前提交也不会新建重复单', async (t) => {
  const events = new EventTarget()
  Object.defineProperty(globalThis, 'window', { configurable: true, value: events })
  const changes: string[][] = []
  const stop = watchPendingRecharges(1, (items) => changes.push(items.map((item) => item.operationID)))
  t.after(() => {
    stop()
    Reflect.deleteProperty(globalThis, 'window')
  })
  let posts = 0
  let online = false
  apiClient.defaults.adapter = async (config) => {
    if (config.method === 'post') {
      posts++
      throw new Error('response lost')
    }
    if (!online) throw new Error('offline')
    return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 20000, data: { posted: true, amount: 50, balance: 60 } } }
  }
  const { recharge, checkRecharge } = useUsersStore.getState()
  await assert.rejects(recharge(1, 50), /response lost/)
  assert.deepEqual(changes, [[]])
  // 标签页尚未收到 storage 事件，此时旧表单仍认为没有待确认单。
  await assert.rejects(recharge(1, 50, { acknowledgedPending: changes[0] }), /新的待确认/)
  const [order] = pendingRecharges(1)
  const notify = () => events.dispatchEvent(Object.assign(new Event('storage'), {
    storageArea: localStorage, key: order.storageKey,
  }))
  notify()
  assert.deepEqual(changes, [[], [order.operationID]])
  online = true
  assert.equal(await checkRecharge(1, order.operationID), true)
  notify()
  assert.deepEqual(changes.at(-1), [])
  assert.equal(posts, 1)
})

test('另一页签确认后刷新余额并通知清空旧草稿，延迟收到事件也不能按原金额再发新单', async (t) => {
  const events = new EventTarget()
  replaceGlobal(t, 'window', events)
  const seen: string[] = []
  useUsersStore.setState({ users: [{ id: 1, balance: 10 } as import('../src/types/api').User] })
  const startingReceipt = lastConfirmedRecharge(1)
  const stop = watchPendingRecharges(1, () => {}, (op) => seen.push(op), startingReceipt)
  let posts = 0
  apiClient.defaults.adapter = async (config) => {
    assert.equal(config.method, 'post')
    posts++
    return { config, status: 200, statusText: 'OK', headers: {},
      data: { code: 20000, data: { id: 1, balance: 11.25 } } }
  }
  const { recharge } = useUsersStore.getState()
  await recharge(1, 1.25)
  const op = lastConfirmedRecharge(1)
  assert.ok(op)
  assert.equal(pendingRecharges(1).length, 0)
  // 使用与确认页签不同的、仍展示旧余额的视图。
  useUsersStore.setState({ users: [{ id: 1, balance: 10 } as import('../src/types/api').User] })
  await assert.rejects(recharge(1, 1.25, { lastConfirmed: startingReceipt }), /重新输入金额/)
  const [key] = storage.keys()
  for (let i = 0; i < 2; i++) {
    events.dispatchEvent(Object.assign(new Event('storage'), { storageArea: localStorage, key }))
  }
  assert.deepEqual(seen, [op])
  assert.equal(useUsersStore.getState().users[0]?.balance, 11.25)
  assert.equal(posts, 1)
  await recharge(1, 2, { lastConfirmed: op })
  assert.equal(posts, 2)
  stop()
})

test('没有 Web Locks 时两个新充值必须依次取得同一 IndexedDB 写事务，只有第一笔会提交', async (t) => {
  replaceGlobal(t, 'navigator', {})
  const transactions: { acquire: () => void, complete: () => void }[] = []
  const requests: string[] = []
  const db = {
    createObjectStore: () => {},
    close: () => {},
    transaction: (name: string, mode: string) => {
      assert.equal(mode, 'readwrite')
      const acquire = { onsuccess: () => {} }
      const tx = {
        oncomplete: () => {},
        objectStore: (store: string) => {
          assert.equal(store, name)
          return { get: (scope: string) => {
            requests.push(JSON.stringify([name, scope]))
            return acquire
          } }
        },
      }
      transactions.push({ acquire: () => acquire.onsuccess(), complete: () => tx.oncomplete() })
      return tx
    },
  }
  replaceGlobal(t, 'indexedDB', { open: () => {
    const open = { result: db, onupgradeneeded: () => {}, onsuccess: () => {} }
    queueMicrotask(() => open.onsuccess())
    return open
  } })
  let posts = 0
  apiClient.defaults.adapter = async (config) => {
    if (config.method === 'post') posts++
    throw new Error('offline')
  }
  const { recharge } = useUsersStore.getState()
  const results = Promise.allSettled([recharge(1, 15), recharge(1, 15)])
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(transactions.length, 2)
  assert.equal(requests[0], requests[1])
  assert.equal(storage.size, 0)
  transactions[0]!.acquire()
  assert.equal(storage.size, 1)
  assert.equal(posts, 0)
  transactions[0]!.complete()
  transactions[1]!.acquire()
  transactions[1]!.complete()
  const [first, second] = await results
  assert.ok(first?.status === 'rejected' && /offline/.test(first.reason.message))
  assert.ok(second?.status === 'rejected' && /新的待确认/.test(second.reason.message))
  assert.equal(posts, 1)
  assert.equal(pendingRecharges(1).length, 1)
})

test('浏览器无法提供跨页互斥时阻止新单，仍能查询和重试旧单', async (t) => {
  const browser: { locks?: { request: () => Promise<never> } } = {}
  replaceGlobal(t, 'navigator', browser)
  replaceGlobal(t, 'indexedDB', undefined)
  const operationID = '3'.repeat(32)
  tabStorage.set(JSON.stringify(['recharge', 'admin', 1, 15]), operationID)
  const calls: string[] = []
  apiClient.defaults.adapter = async (config) => {
    calls.push(config.method!)
    if (config.method === 'post') assert.deepEqual(JSON.parse(config.data), { amount: 15, operation_id: operationID })
    return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 20000,
      data: config.method === 'get' ? { posted: false, balance: 0 } : { id: 1, balance: 15 },
    } }
  }
  const { recharge, checkRecharge } = useUsersStore.getState()
  await assert.rejects(recharge(1, 15, { acknowledgedPending: [operationID] }), /无法安全创建充值单/)
  browser.locks = { request: async () => { throw new DOMException('Permission denied', 'SecurityError') } }
  await assert.rejects(recharge(1, 15, { acknowledgedPending: [operationID] }), /无法安全创建充值单/)
  assert.deepEqual(calls, [])
  assert.equal(await checkRecharge(1, operationID), false)
  await recharge(1, 15, { retryOperationID: operationID })
  assert.deepEqual(calls, ['get', 'post'])
  assert.deepEqual(pendingRecharges(1), [])
})
