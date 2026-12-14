import axios, { type AxiosRequestConfig } from 'axios'

let unauthorizedHandler: (() => void) | null = null
let forbiddenHandler: ((message: string) => void) | null = null

export function setUnauthorizedHandler(handler: () => void) {
  unauthorizedHandler = handler
}

export function setForbiddenHandler(handler: (message: string) => void) {
  forbiddenHandler = handler
}

export const http = axios.create({ baseURL: '/api', timeout: 60000 })

http.interceptors.request.use((config) => {
  const token = localStorage.getItem('token')
  if (token) config.headers.Authorization = `Bearer ${token}`
  return config
})

http.interceptors.response.use(
  (response) => response,
  (error) => {
    const status = error.response?.status
    if (status === 401) {
      localStorage.removeItem('token')
      unauthorizedHandler?.()
    } else if (status === 403) {
      const msg = error.response?.data?.message || '当前角色无权执行该操作'
      forbiddenHandler?.(msg)
      ;(error as { __handled403?: boolean }).__handled403 = true
    }
    return Promise.reject(error)
  },
)

interface Envelope<T> {
  code: number
  message: string
  data: T
  details: unknown
}

export async function get<T>(url: string, params?: Record<string, unknown>): Promise<T> {
  const { data } = await http.get<Envelope<T>>(url, { params })
  return data.data
}

export async function post<T>(url: string, body?: unknown, config?: AxiosRequestConfig): Promise<T> {
  const { data } = await http.post<Envelope<T>>(url, body, config)
  return data.data
}

export async function put<T>(url: string, body?: unknown): Promise<T> {
  const { data } = await http.put<Envelope<T>>(url, body)
  return data.data
}

export async function del<T>(url: string): Promise<T> {
  const { data } = await http.delete<Envelope<T>>(url)
  return data.data
}

export function isForbiddenHandled(error: unknown): boolean {
  return Boolean((error as { __handled403?: boolean } | null)?.__handled403)
}

export function errorMessage(error: unknown): string {
  if (axios.isAxiosError(error)) {
    return error.response?.data?.message || error.message
  }
  if (error instanceof Error) return error.message
  return String(error)
}
