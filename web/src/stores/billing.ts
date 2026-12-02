import { create } from 'zustand'
import type { BillingLogItem, BillingLogQuery } from '@/types/api'
import * as billingApi from '@/api/modules/billing'

export interface BillingQuery {
  filters?: BillingLogQuery
  page?: number
  pageSize?: number
}

interface BillingState {
  list: BillingLogItem[]
  total: number
  page: number
  pageSize: number
  // 筛选条件（不含分页，分页由 page / pageSize 单独维护）
  filters: BillingLogQuery
  loading: boolean
  error: string | null
  fetchList: (query?: BillingQuery) => Promise<void>
}

let requestSeq = 0

export const useBillingStore = create<BillingState>()((set, get) => ({
  list: [],
  total: 0,
  page: 1,
  pageSize: 20,
  filters: {},
  loading: false,
  error: null,

  fetchList: async (query = {}) => {
    const seq = ++requestSeq
    const current = get()
    const filters = query.filters ?? current.filters
    const pageSize = query.pageSize ?? current.pageSize
    const resetPage = query.filters !== undefined || query.pageSize !== undefined
    const page = resetPage ? 1 : Math.max(1, query.page ?? current.page)
    set({ loading: true, error: null })
    try {
      const data = await billingApi.fetchBillingLogs({
        ...filters,
        page,
        page_size: pageSize,
      })
      if (seq !== requestSeq) return
      set({
        filters,
        list: data?.list ?? [],
        total: data?.total ?? 0,
        page: data?.page ?? page,
        pageSize: data?.page_size ?? pageSize,
        loading: false,
      })
    } catch (e) {
      if (seq !== requestSeq) return
      set({
        loading: false,
        error: e instanceof Error && e.message ? e.message : '加载账单列表失败',
      })
      throw e
    }
  },
}))
