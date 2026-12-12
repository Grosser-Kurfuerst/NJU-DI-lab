import { get, http } from './http'
import type { SubmissionRecord } from './types'

export interface SubmissionUploadPayload {
  usedEvalMode: 'ONLINE' | 'OFFLINE'
  report: File
  code: File
  watermark?: File | null
  chDatabase?: string
  chUsername?: string
  chPassword?: string
  offlineCSV: Record<string, File>
}

/** 双模提交：multipart 流式上传，带进度回调。 */
export async function submitExperiment(
  experimentId: number,
  payload: SubmissionUploadPayload,
  onProgress?: (percent: number) => void,
): Promise<SubmissionRecord> {
  const form = new FormData()
  form.append('used_eval_mode', payload.usedEvalMode)
  form.append('report', payload.report, payload.report.name)
  form.append('code', payload.code, payload.code.name)
  if (payload.watermark) form.append('watermark', payload.watermark, payload.watermark.name)
  if (payload.usedEvalMode === 'ONLINE') {
    form.append('ch_database', payload.chDatabase || '')
    form.append('ch_username', payload.chUsername || '')
    form.append('ch_password', payload.chPassword || '')
  }
  for (const [slotKey, file] of Object.entries(payload.offlineCSV)) {
    form.append(`csv_${slotKey}`, file, file.name)
  }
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
      const disposition = String(response.headers['content-disposition'] || '')
      const extended = /filename\*=UTF-8''([^;]+)/i.exec(disposition)
      let filename = fallbackName
      try {
        if (extended) filename = decodeURIComponent(extended[1])
      } catch {
        // 保留回退文件名。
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
      return blob
    })
  return { promise, abort: () => controller.abort() }
}
