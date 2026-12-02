import { create } from 'zustand'
import type { PageData } from '@/types/api'

export interface PageQuery<Filters> {
  filters?: Filters
  page?: number
  pageSize?: number
}

export interface PageState<Item, Filters> {
  list: Item[]
  total: number
  page: number
  pageSize: number
  // 筛选条件（不含分页，分页由 page / pageSize 单独维护）
  filters: Filters
  loading: boolean
  error: string | null
  fetchList: (query?: PageQuery<Filters>) => Promise<void>
}

export function createPagedLogStore<Item, Filters extends object>(
  fetchPage: (query: Filters & { page: number; page_size: number }) => Promise<PageData<Item>>,
  initialFilters: Filters,
  errorMessage: string,
) {
  let requestSeq = 0
  return create<PageState<Item, Filters>>()((set, get) => ({
    list: [],
    total: 0,
    page: 1,
    pageSize: 20,
    filters: initialFilters,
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
        const data = await fetchPage({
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
          error: e instanceof Error && e.message ? e.message : errorMessage,
        })
        throw e
      }
    },
  }))
}
