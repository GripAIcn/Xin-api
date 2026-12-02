import assert from 'node:assert/strict'
import { test } from 'node:test'
import apiClient from '../src/lib/api-client'
import { useUsersStore } from '../src/stores/users'

test('充值重试复用操作标识，换金额或已成功后再次充值使用新标识', async () => {
  const pending = new Map<string, string>()
  Object.defineProperty(globalThis, 'sessionStorage', {
    configurable: true,
    value: {
      getItem: (key: string) => pending.get(key) ?? null,
      setItem: (key: string, value: string) => pending.set(key, value),
      removeItem: (key: string) => pending.delete(key),
    },
  })
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true, value: { getItem: () => null },
  })
  const sent: string[] = []
  let loseResponse = true
  apiClient.defaults.adapter = async (config) => {
    sent.push(JSON.parse(config.data).operation_id)
    if (loseResponse) throw new Error('response lost')
    return { config, status: 200, statusText: 'OK', headers: {}, data: { code: 20000, data: { id: 1 } } }
  }

  const { recharge } = useUsersStore.getState()
  await assert.rejects(recharge(1, 50))
  await assert.rejects(recharge(1, 100))
  loseResponse = false
  await recharge(1, 50)
  await recharge(1, 50)
  await recharge(1, 100)
  assert.match(sent[0], /^[a-f0-9]{32}$/)
  assert.notEqual(sent[1], sent[0])
  assert.equal(sent[2], sent[0])
  assert.notEqual(sent[3], sent[0])
  assert.equal(sent[4], sent[1])
  assert.equal(pending.size, 0)
})
