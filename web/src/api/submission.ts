import { dispositionFilename, get, http, saveBlobAs } from './http'
import { buildSubmissionForm, type SubmissionUploadPayload } from '@/utils/submissionForm'
import type { MyGrade, SubmissionRecord } from './types'

export type { SubmissionUploadPayload } from '@/utils/submissionForm'

/** 双模提交：multipart 流式上传，带进度回调。 */
export async function submitExperiment(
  experimentId: number,
  payload: SubmissionUploadPayload,
  onProgress?: (percent: number) => void,
): Promise<SubmissionRecord> {
  const form = buildSubmissionForm(payload)
  const { data } = await http.post<{ code: number; data: SubmissionRecord }>(
    `/experiments/${experimentId}/submit`,
    form,
    {
      headers: { 'Content-Type': 'multipart/form-data' },
      timeout: 0,
      onUploadProgress: (event) => {
        if (onProgress && event.total) {
          onProgress(Math.round((event.loaded / event.total) * 100))
        }
      },
    },
  )
  return data.data
}

/** 我的实验维度个人成绩：独立于本组提交历史，批后调组/移出小组仍可见。 */
export function listMyGrades(experimentId?: number) {
  return get<MyGrade[]>('/submissions/my-grades', {
    experiment_id: experimentId ? String(experimentId) : undefined,
  })
}

export function listGroupSubmissions(experimentId?: number) {
  return get<SubmissionRecord[]>('/submissions/group', {
    experiment_id: experimentId ? String(experimentId) : undefined,
  })
}

export interface SubmissionDownloadHandle {
  promise: Promise<Blob>
  abort: () => void
}

/** 下载本组提交的报告或源码包（学生与助教共用同一受控端点）。 */
export function downloadSubmissionFile(
  submissionId: number,
  kind: 'report' | 'code',
  fallbackName: string,
): SubmissionDownloadHandle {
  const controller = new AbortController()
  const promise = http
    .get(`/submissions/${submissionId}/${kind}`, {
      responseType: 'blob',
      signal: controller.signal,
      timeout: 0,
    })
    .then((response) => {
      const blob: Blob = response.data
      saveBlobAs(blob, dispositionFilename(response.headers, fallbackName))
      return blob
    })
  return { promise, abort: () => controller.abort() }
}
