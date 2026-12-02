import axios, { AxiosError, type AxiosResponse, type InternalAxiosRequestConfig } from 'axios'
import type { AdminResponse } from '@/types/api'

// import.meta.env 是 Vite 注入的；SSR 预渲染脚本（tsx 直接执行）中为 undefined，
// 用可选链兜底为 '/'
const apiClient = axios.create({
  baseURL: import.meta.env?.VITE_API_URL || '/',
  timeout: 30000,
  headers: { 'Content-Type': 'application/json' },
})

apiClient.interceptors.request.use((config) => {
  const token = localStorage.getItem('token')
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
    const data = response.data
    if (data.code !== undefined && data.code !== 20000) {
      if (data.code === 40101) await handleUnauthorized(response.config)
      throw new Error(data.message || 'Request failed')
    }
    return response
  },
  async (error: AxiosError<AdminResponse<unknown>>) => {
    if (error.response?.status === 401 || error.response?.data?.code === 40101) {
      await handleUnauthorized(error.config)
    }
    throw new Error(error.response?.data?.message || error.message || 'Network error')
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