import { downloadBlob, get, post } from './http'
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

/** 导出全班成绩（CSV 含 UTF-8 BOM / XLSX）；HTTP 409 等业务错误会还原为带 code/details 的错误。 */
export function exportGrades(experimentId: number, format: 'csv' | 'xlsx') {
  return downloadBlob(
    `/admin/experiments/${experimentId}/export-grades`,
    { format },
    `成绩表-${experimentId}.${format}`,
  )
}
