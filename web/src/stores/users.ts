import { create } from 'zustand'
import type {
  User,
  CreateUserRequest,
  UpdateUserStatusRequest,
  AdminResetPasswordRequest,
} from '@/types/api'
import * as usersApi from '@/api/modules/users'
import { useAuthStore } from '@/stores/auth'

interface PendingRecharge {
  amount: number
  operationID: string
  storageKey: string
  createdAt?: number
}

function rechargeScope(id: number) {
  return ['recharge', useAuthStore.getState().username, id]
}

export function pendingRecharges(id: number): PendingRecharge[] {
  const prefix = JSON.stringify(rechargeScope(id)).slice(0, -1) + ','
  const pending: PendingRecharge[] = []
  for (let i = 0; i < sessionStorage.length; i++) {
    const storageKey = sessionStorage.key(i)
    if (!storageKey?.startsWith(prefix)) continue
    let parts: unknown
    try {
      parts = JSON.parse(storageKey)
    } catch {
      continue
    }
    if (!Array.isArray(parts) || (parts.length !== 4 && parts.length !== 6)) continue
    // 旧版单号以金额作为最后一段，新版追加时间和单号以区分同额充值。
    const [, , , amount, timestamp, storedID] = parts
    const operationID = sessionStorage.getItem(storageKey)
    if (typeof amount !== 'number' || !Number.isFinite(amount) || amount <= 0) continue
    if (!operationID || !/^[a-f0-9]{32}$/i.test(operationID)) continue
    if (parts.length === 6 && storedID !== operationID) continue
    const createdAt =
      typeof timestamp === 'number' && Number.isFinite(new Date(timestamp).getTime())
        ? timestamp
        : undefined
    pending.push({ amount, operationID, storageKey, createdAt })
  }
  return pending.sort((a, b) => (a.createdAt ?? 0) - (b.createdAt ?? 0))
}

interface UsersState {
  users: User[]
  loading: boolean
  fetchAll: () => Promise<void>
  create: (data: CreateUserRequest) => Promise<void>
  updateStatus: (id: number, data: UpdateUserStatusRequest) => Promise<void>
  resetPassword: (id: number, data: AdminResetPasswordRequest) => Promise<void>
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
      sessionStorage.setItem(storageKey, operationID)
    }
    const updated = await usersApi.rechargeBalance(id, { amount, operation_id: operationID })
    if (sessionStorage.getItem(storageKey) === operationID) sessionStorage.removeItem(storageKey)
    set((state) => ({ users: state.users.map((user) => (user.id === id ? updated : user)) }))
  },
}))
