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

interface UsersState {
  users: User[]
  loading: boolean
  fetchAll: () => Promise<void>
  create: (data: CreateUserRequest) => Promise<void>
  updateStatus: (id: number, data: UpdateUserStatusRequest) => Promise<void>
  resetPassword: (id: number, data: AdminResetPasswordRequest) => Promise<void>
  checkRecharge: (id: number, operationID: string) => Promise<boolean>
  recharge: (id: number, amount: number, retryOperationID?: string) => Promise<void>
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
      localStorage.removeItem(pending.storageKey)
    }
    set((state) => ({
      users: state.users.map((user) => user.id === id ? { ...user, balance: status.balance } : user),
    }))
    return status.posted
  },

  recharge: async (id, amount, retryOperationID) => {
    let operationID: string
    let storageKey: string
    if (retryOperationID !== undefined) {
      const pending = pendingRecharges(id).find((item) => item.operationID === retryOperationID)
      if (!pending || pending.amount !== amount) throw new Error('找不到对应的待确认充值')
      operationID = pending.operationID
      storageKey = pending.storageKey
    } else {
      const bytes = crypto.getRandomValues(new Uint8Array(16))
      operationID = Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')
      storageKey = JSON.stringify([...rechargeScope(id), amount, Date.now(), operationID])
      localStorage.setItem(storageKey, operationID)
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
    localStorage.removeItem(storageKey)
    set((state) => ({ users: state.users.map((user) => (user.id === id ? updated : user)) }))
  },
}))
