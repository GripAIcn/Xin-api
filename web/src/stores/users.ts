import { create } from 'zustand'
import type {
  User,
  CreateUserRequest,
  UpdateUserStatusRequest,
  AdminResetPasswordRequest,
} from '@/types/api'
import * as usersApi from '@/api/modules/users'
import { ApiError } from '@/lib/api-client'
import { useAuthStore } from '@/stores/auth'

interface PendingRecharge {
  amount: number
  operationID: string
  storageKey: string
  createdAt?: number
}

// 对齐后端 decimal.Round(8) 的十进制入账精度。
const rechargePrecision = new Intl.NumberFormat('en-US', { useGrouping: false, maximumFractionDigits: 8 })

function rechargeScope(id: number) {
  return ['recharge', useAuthStore.getState().username, id]
}

function readPending(storage: Storage, id: number): PendingRecharge[] {
  const scope = rechargeScope(id)
  const prefix = JSON.stringify(scope).slice(0, -1) + ','
  const pending: PendingRecharge[] = []
  for (let i = storage.length - 1; i >= 0; i--) {
    const key = storage.key(i)
    if (!key?.startsWith(prefix)) continue
    let parts: unknown
    try {
      parts = JSON.parse(key)
    } catch {
      continue
    }
    if (!Array.isArray(parts) || (parts.length !== 4 && parts.length !== 6)) continue
    const [, , , amount, timestamp, storedID] = parts
    const operationID = storage.getItem(key)
    if (typeof amount !== 'number' || !Number.isFinite(amount) || amount <= 0) continue
    if (!operationID || !/^[a-f0-9]{32}$/i.test(operationID)) continue
    if (parts.length === 6 && storedID !== operationID) continue
    const createdAt = typeof timestamp === 'number' && Number.isFinite(new Date(timestamp).getTime())
      ? timestamp : undefined
    pending.push({ amount, operationID, createdAt, storageKey: key })
  }
  return pending
}

export function pendingRecharges(id: number): PendingRecharge[] {
  // 迁移仍可访问的旧标签页单号。用操作号区分不同标签页留下的同额单。
  for (const old of readPending(sessionStorage, id)) {
    const key = JSON.stringify([...rechargeScope(id), old.amount, old.createdAt ?? null, old.operationID])
    localStorage.setItem(key, old.operationID)
    sessionStorage.removeItem(old.storageKey)
  }
  return readPending(localStorage, id).sort((a, b) => (a.createdAt ?? 0) - (b.createdAt ?? 0))
}

interface RechargeConfirmation {
  operationID: string
  balance: number
}

function confirmationKey(id: number) {
  return JSON.stringify([...rechargeScope(id), 'confirmed'])
}

function readConfirmation(id: number): RechargeConfirmation | null {
  const raw = localStorage.getItem(confirmationKey(id))
  if (!raw) return null
  try {
    const receipt = JSON.parse(raw)
    return typeof receipt?.operationID === 'string' && /^[a-f0-9]{32}$/i.test(receipt.operationID) &&
      Number.isFinite(receipt.balance) ? receipt : null
  } catch {
    return null
  }
}

export function lastConfirmedRecharge(id: number): string | null {
  return readConfirmation(id)?.operationID ?? null
}

function confirmRecharge(id: number, storageKey: string, operationID: string, balance: number) {
  if (localStorage.getItem(storageKey) !== operationID) return
  // 先发布服务端回执，再删除待确认单，防止其他页签在两步之间提交旧表单。
  localStorage.setItem(confirmationKey(id), JSON.stringify({ operationID, balance }))
  localStorage.removeItem(storageKey)
}

export function watchPendingRecharges(
  id: number,
  onChange: (items: PendingRecharge[]) => void,
  onConfirmed?: (operationID: string) => void,
  observed = lastConfirmedRecharge(id),
) {
  const prefix = JSON.stringify(rechargeScope(id)).slice(0, -1) + ','
  const key = confirmationKey(id)
  const sync = () => {
    const receipt = readConfirmation(id)
    if (receipt && receipt.operationID !== observed) {
      observed = receipt.operationID
      useUsersStore.setState((state) => ({
        users: state.users.map((user) => user.id === id ? { ...user, balance: receipt.balance } : user),
      }))
      onConfirmed?.(observed)
    }
    onChange(pendingRecharges(id))
  }
  const handleStorage = (event: StorageEvent) => {
    if (event.storageArea === localStorage && (event.key === null || event.key.startsWith(prefix))) {
      if (event.key === key || event.key === null) sync()
      else onChange(pendingRecharges(id))
    }
  }
  window.addEventListener('storage', handleStorage)
  sync()
  return () => window.removeEventListener('storage', handleStorage)
}

interface RechargeOptions {
  retryOperationID?: string
  acknowledgedPending?: readonly string[]
  lastConfirmed?: string | null
}

// 同源标签页对同一对象仓库的读写事务互斥。已有待确认单仍保存在 localStorage。
async function withRechargeTransaction<T>(scope: string, create: () => T): Promise<T> {
  const store = 'orders'
  const db = await new Promise<IDBDatabase>((resolve, reject) => {
    const open = indexedDB.open('xin-recharge-locks', 1)
    open.onupgradeneeded = () => open.result.createObjectStore(store)
    open.onsuccess = () => resolve(open.result)
    open.onerror = () => reject(open.error)
    open.onblocked = () => {
      open.onsuccess = () => open.result.close()
      reject(new Error('充值互斥数据库被占用'))
    }
  })

  try {
    const tx = db.transaction(store, 'readwrite')
    const acquire = tx.objectStore(store).get(scope)
    return new Promise<T>((resolve, reject) => {
      tx.onabort = () => reject(tx.error)
      acquire.onsuccess = () => {
        try {
          const pending = create()
          tx.oncomplete = () => resolve(pending)
        } catch (error) {
          reject(error)
        }
      }
    })
  } finally {
    db.close()
  }
}

async function createPendingRecharge(id: number, amount: number, acknowledged: readonly string[], lastConfirmed: string | null) {
  const create = () => {
    if (lastConfirmedRecharge(id) !== lastConfirmed) return '其他页签已确认充值，请核对余额并重新输入金额'
    if (pendingRecharges(id).some((item) => !acknowledged.includes(item.operationID))) {
      return '发现新的待确认充值，请先查询原单，或选择发起另一笔充值'
    }
    const bytes = crypto.getRandomValues(new Uint8Array(16))
    const operationID = Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')
    const storageKey = JSON.stringify([...rechargeScope(id), amount, Date.now(), operationID])
    localStorage.setItem(storageKey, operationID)
    return { operationID, storageKey }
  }
  // 只串行化浏览器内的检查和登记。网络请求各自按原单号完成。
  const scope = JSON.stringify(rechargeScope(id))
  let pending: ReturnType<typeof create>
  try {
    const locks = globalThis.navigator?.locks
    pending = locks ? await locks.request(scope, create) : await withRechargeTransaction(scope, create)
  } catch (cause) {
    throw new Error('当前浏览器无法安全创建充值单，请启用网站存储或通过 HTTPS 打开后重试', { cause })
  }
  if (typeof pending === 'string') throw new Error(pending)
  return pending
}

interface UsersState {
  users: User[]
  loading: boolean
  fetchAll: () => Promise<void>
  create: (data: CreateUserRequest) => Promise<void>
  updateStatus: (id: number, data: UpdateUserStatusRequest) => Promise<void>
  resetPassword: (id: number, data: AdminResetPasswordRequest) => Promise<void>
  checkRecharge: (id: number, operationID: string) => Promise<boolean>
  recharge: (id: number, amount: number, options?: RechargeOptions) => Promise<void>
}

export const useUsersStore = create<UsersState>()((set, get) => ({
  users: [],
  loading: false,

  fetchAll: async () => {
    set({ loading: true })
    try {
      const users = await usersApi.fetchUsers()
      set({ users, loading: false })
    } catch (error) {
      set({ loading: false })
      throw error
    }
  },

  create: async (data) => {
    await usersApi.createUser(data)
    await get().fetchAll()
  },

  updateStatus: async (id, data) => {
    await usersApi.updateUserStatus(id, data)
    await get().fetchAll()
  },

  resetPassword: async (id, data) => {
    await usersApi.resetUserPassword(id, data)
  },

  checkRecharge: async (id, operationID) => {
    const pending = pendingRecharges(id).find((item) => item.operationID === operationID)
    const status = await usersApi.fetchRechargeStatus(id, operationID)
    if (status.posted && pending) {
      if (status.amount !== Number(rechargePrecision.format(pending.amount))) {
        throw new Error('该单号的实际入账金额与待确认金额不同，请核对充值记录')
      }
      confirmRecharge(id, pending.storageKey, operationID, status.balance)
    }
    set((state) => ({
      users: state.users.map((user) => user.id === id ? { ...user, balance: status.balance } : user),
    }))
    return status.posted
  },

  recharge: async (id, amount, { retryOperationID, acknowledgedPending = [], lastConfirmed = lastConfirmedRecharge(id) } = {}) => {
    let operationID: string
    let storageKey: string
    if (retryOperationID !== undefined) {
      const pending = pendingRecharges(id).find((item) => item.operationID === retryOperationID)
      if (!pending || pending.amount !== amount) throw new Error('找不到对应的待确认充值')
      operationID = pending.operationID
      storageKey = pending.storageKey
    } else {
      const created = await createPendingRecharge(id, amount, acknowledgedPending, lastConfirmed)
      operationID = created.operationID
      storageKey = created.storageKey
    }
    let updated: User
    try {
      updated = await usersApi.rechargeBalance(id, { amount, operation_id: operationID })
    } catch (error) {
      // 一笔新操作被明确拒绝可以移除。拒绝本次重试不能证明先前请求未入账。
      if (!retryOperationID && error instanceof ApiError &&
          [40001, 40101, 40301, 40302, 40402, 40901].includes(error.code ?? 0)) {
        localStorage.removeItem(storageKey)
      } else if (await get().checkRecharge(id, operationID).catch(() => false)) {
        return
      }
      throw error
    }
    confirmRecharge(id, storageKey, operationID, updated.balance)
    set((state) => ({ users: state.users.map((user) => (user.id === id ? updated : user)) }))
  },
}))
