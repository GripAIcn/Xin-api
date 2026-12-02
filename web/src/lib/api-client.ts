import axios, { AxiosError, type AxiosResponse, type InternalAxiosRequestConfig } from 'axios'
import type { AdminResponse } from '@/types/api'

// import.meta.env 是 Vite 注入的；SSR 预渲染脚本（tsx 直接执行）中为 undefined，
// 用可选链兜底为 '/'
const apiClient = axios.create({
  baseURL: import.meta.env?.VITE_API_URL || '/',
  timeout: 30000,
  headers: { 'Content-Type': 'application/json' },
})

// 身份变化时重载整页，使所有页面、弹窗和数据 store 一起重新初始化。
let getTabToken: (() => string | null) | undefined
let reloading = false
export function watchSession(getToken: () => string | null) {
  getTabToken = getToken
  const onStorage = (event: StorageEvent) => {
    if (event.storageArea === localStorage && (event.key === 'token' || event.key === null)) {
      checkSession()
    }
  }
  window.addEventListener('storage', onStorage)
  checkSession()
  return () => {
    window.removeEventListener('storage', onStorage)
    getTabToken = undefined
    reloading = false
  }
}

function checkSession(): boolean {
  if (reloading) return false
  if (!getTabToken || getTabToken() === localStorage.getItem('token')) return true
  reloading = true
  window.location.reload()
  return false
}

export class ApiError extends Error {
  constructor(message: string, readonly code?: number) {
    super(message)
  }
}

apiClient.interceptors.request.use((config) => {
  if (!checkSession()) throw new Error('登录账号已切换')
  const token = getTabToken ? getTabToken() : localStorage.getItem('token')
  if (token) {
    config.headers.Authorization = `Bearer ${token}`
  }
  return config
})

// 账号编辑也用 40101 表示旧密码错误。先验证会话，再决定是否要求重新登录。
async function handleUnauthorized(config: InternalAxiosRequestConfig | undefined) {
  const token = localStorage.getItem('token')
  if (!token || config?.headers.Authorization !== `Bearer ${token}`) return
  if (config.url === '/v1/auth/login') return
  if (config.method === 'put' && ['/v1/users/password', '/v1/users/profile'].includes(config.url ?? '')) {
    // GET profile 自身收到明确的认证失败时会进入下面的清理分支。
    await apiClient.get('/v1/users/profile').catch(() => {})
    return
  }

  localStorage.removeItem('token')
  localStorage.removeItem('username')
  localStorage.removeItem('role')
  if (window.location.pathname !== '/login') window.location.assign('/login')
}

apiClient.interceptors.response.use(
  async (response: AxiosResponse<AdminResponse<unknown>>) => {
    if (!checkSession()) throw new Error('登录账号已切换')
    const data = response.data
    if (data.code !== undefined && data.code !== 20000) {
      if (data.code === 40101) await handleUnauthorized(response.config)
      throw new ApiError(data.message || 'Request failed', data.code)
    }
    return response
  },
  async (error: AxiosError<AdminResponse<unknown>>) => {
    if (!checkSession()) throw new Error('登录账号已切换')
    if (error.response?.status === 401 || error.response?.data?.code === 40101) {
      await handleUnauthorized(error.config)
    }
    throw new ApiError(error.response?.data?.message || error.message || 'Network error',
      error.response?.data?.code)
  },
)

export function handleApiResponse<T>(response: {
  data: { code: number; message: string; data?: T }
}): T {
  const { code, message, data } = response.data
  // 后端业务状态码：20000 表示成功
  if (code !== 20000) {
    throw new Error(message || 'Request failed')
  }
  return data as T
}

export default apiClient
