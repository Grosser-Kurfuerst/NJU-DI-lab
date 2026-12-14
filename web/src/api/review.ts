import { get, http, post } from './http'
import type {
  ConflictResolution,
  ExperimentProgress,
  ReviewPayload,
  ReviewSubmissionRecord,
} from './types'

/** 全量小组批阅进度（TA/ADMIN）。 */
export function getExperimentProgress(
  experimentId: number,
  params?: { status?: string; keyword?: string },
) {
  return get<ExperimentProgress>(`/admin/experiments/${experimentId}/submissions`, {
    status: params?.status || undefined,
    keyword: params?.keyword || undefined,
  })
}

/** 手动指定正式计分版；遇 40911 时附 conflict_resolutions 重试。 */
export function setFinalSubmission(submissionId: number, resolutions?: ConflictResolution[]) {
  return post<ReviewSubmissionRecord>(`/admin/submissions/${submissionId}/set-final`, {
    conflict_resolutions: resolutions ?? [],
  })
}

/** 保存评分并固化为唯一正式版。 */
export function saveReview(submissionId: number, payload: ReviewPayload) {
  return post<ReviewSubmissionRecord>(`/admin/submissions/${submissionId}/review`, payload)
}

/** 导出全班成绩（CSV 含 UTF-8 BOM / XLSX），失败时抛出业务错误。 */
export async function exportGrades(experimentId: number, format: 'csv' | 'xlsx') {
  const response = await http.get(`/admin/experiments/${experimentId}/export-grades`, {
    params: { format },
    responseType: 'blob',
    timeout: 0,
  })
  const blob: Blob = response.data
  // 业务错误以 JSON 返回（即使 responseType=blob），需还原后抛出。
  if (blob.type.includes('application/json')) {
    const text = await blob.text()
    const parsed = JSON.parse(text) as { code: number; message: string; details?: unknown }
    const error = new Error(parsed.message) as Error & { businessCode?: number; details?: unknown }
    error.businessCode = parsed.code
    error.details = parsed.details
    throw error
  }
  const disposition = String(response.headers['content-disposition'] || '')
  const extended = /filename\*=UTF-8''([^;]+)/i.exec(disposition)
  let filename = `成绩表-${experimentId}.${format}`
  if (extended) {
    try {
      filename = decodeURIComponent(extended[1])
    } catch {
      // 保留回退文件名。
    }
  }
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
