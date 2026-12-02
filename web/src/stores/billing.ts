import { fetchBillingLogs } from '@/api/modules/billing'
import type { BillingLogQuery, BillingLogItem } from '@/types/api'
import { createPagedLogStore, type PageQuery } from './paged-logs'

export type BillingQuery = PageQuery<BillingLogQuery>
export const useBillingStore = createPagedLogStore<BillingLogItem, BillingLogQuery>(fetchBillingLogs, {}, '加载账单列表失败')
