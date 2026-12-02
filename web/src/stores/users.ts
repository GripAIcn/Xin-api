import { create } from 'zustand'
import type {
  User,
  CreateUserRequest,
  UpdateUserStatusRequest,
  AdminResetPasswordRequest,
} from '@/types/api'
import * as usersApi from '@/api/modules/users'
import { useAuthStore } from '@/stores/auth'

interface UsersState {
  users: User[]
  loading: boolean
  fetchAll: () => Promise<void>
  create: (data: CreateUserRequest) => Promise<void>
  updateStatus: (id: number, data: UpdateUserStatusRequest) => Promise<void>
  resetPassword: (id: number, data: AdminResetPasswordRequest) => Promise<void>
  recharge: (id: number, amount: number) => Promise<void>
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

  recharge: async (id, amount) => {
    // 页面重开后，相同操作沿用未确认的标识；收到成功响应后才为下次充值换新标识。
    const storageKey = JSON.stringify(['recharge', useAuthStore.getState().username, id, amount])
    let operationID = sessionStorage.getItem(storageKey)
    if (!operationID) {
      const bytes = crypto.getRandomValues(new Uint8Array(16))
      operationID = Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')
      sessionStorage.setItem(storageKey, operationID)
    }
    const updated = await usersApi.rechargeBalance(id, { amount, operation_id: operationID })
    if (sessionStorage.getItem(storageKey) === operationID) sessionStorage.removeItem(storageKey)
    set((state) => ({ users: state.users.map((user) => (user.id === id ? updated : user)) }))
  },
}))
