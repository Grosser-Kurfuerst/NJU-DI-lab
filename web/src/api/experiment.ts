import { get, http } from './http'
import type { DataSourceStatus, ExperimentDetail, ExperimentSummary } from './types'

export function listExperiments(params: { category?: string; include_archived?: boolean } = {}) {
  return get<ExperimentSummary[]>('/experiments', {
    category: params.category,
    include_archived: params.include_archived ? 'true' : undefined,
  })
}

export function getExperiment(id: number) {
  return get<ExperimentDetail>(`/experiments/${id}`)
}

export function datasourceStatus() {
  return get<DataSourceStatus>('/datasource/status')
}

export interface DownloadHandle {
  promise: Promise<Blob>
  abort: () => void
}

export function downloadAttachment(id: number, onProgress?: (percent: number) => void): DownloadHandle {
  const controller = new AbortController()
  const promise = http
    .get(`/experiments/${id}/attachment`, {
      responseType: 'blob',
      signal: controller.signal,
      timeout: 0,
      onDownloadProgress: (event) => {
        if (onProgress && event.total) {
          onProgress(Math.round((event.loaded / event.total) * 100))
        }
      },
    })
    .then((response) => {
      const blob: Blob = response.data
      const disposition = String(response.headers['content-disposition'] || '')
      const extended = /filename\*=UTF-8''([^;]+)/i.exec(disposition)
      const plain = /filename="?([^";]+)"?/i.exec(disposition)
      let filename = `attachment-${id}.bin`
      try {
        if (extended) filename = decodeURIComponent(extended[1])
        else if (plain) filename = plain[1]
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
