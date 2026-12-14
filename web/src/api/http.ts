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

/** 业务错误（含 blob 响应还原出的错误）附带的业务码与明细。 */
export interface BusinessError extends Error {
  businessCode?: number
  details?: unknown
}

/** 把 JSON Blob 还原为业务错误；非 JSON 返回 null。 */
export async function blobBusinessError(blob: Blob): Promise<BusinessError | null> {
  if (!blob.type.includes('application/json')) return null
  const parsed = JSON.parse(await blob.text()) as {
    code: number
    message: string
    details?: unknown
  }
  const error: BusinessError = new Error(parsed.message)
  error.businessCode = parsed.code
  error.details = parsed.details
  return error
}

/** 触发浏览器下载并在稍后释放对象 URL。 */
export function saveBlobAs(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = filename
  link.style.display = 'none'
  document.body.appendChild(link)
  link.click()
  link.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

/** 从 Content-Disposition 解析中文文件名，失败时回退。 */
export function dispositionFilename(headers: unknown, fallback: string): string {
  const disposition = String((headers as Record<string, unknown>)?.['content-disposition'] || '')
  const extended = /filename\*=UTF-8''([^;]+)/i.exec(disposition)
  if (!extended) return fallback
  try {
    return decodeURIComponent(extended[1])
  } catch {
    return fallback
  }
}

/**
 * 下载二进制响应：成功与失败分支都还原 JSON 业务错误，
 * 保证 409/40911 等场景能拿到 code/message/details。
 */
export async function downloadBlob(
  url: string,
  params: Record<string, unknown>,
  fallbackName: string,
): Promise<void> {
  let response
  try {
    response = await http.get(url, { params, responseType: 'blob', timeout: 0 })
  } catch (error) {
    const data = (error as { response?: { data?: unknown } })?.response?.data
    if (data instanceof Blob) {
      const business = await blobBusinessError(data)
      if (business) {
        // 透传 403 已处理标记，避免全局提示之外再弹一条重复错误。
        if ((error as { __handled403?: boolean }).__handled403) {
          ;(business as BusinessError & { __handled403?: boolean }).__handled403 = true
        }
        throw business
      }
    }
    throw error
  }
  const blob: Blob = response.data
  const business = await blobBusinessError(blob)
  if (business) throw business
  saveBlobAs(blob, dispositionFilename(response.headers, fallbackName))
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
