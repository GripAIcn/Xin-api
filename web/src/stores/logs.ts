import { fetchLogs } from '@/api/modules/logs'
import type { LogListQuery, LogItem } from '@/types/api'
import { createPagedLogStore, type PageQuery } from './paged-logs'

export type LogsQuery = PageQuery<LogListQuery>
export const useLogsStore = createPagedLogStore<LogItem, LogListQuery>(fetchLogs, {}, '加载日志列表失败')
