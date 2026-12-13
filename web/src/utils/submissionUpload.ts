import type { SubmissionSpec } from '../api/types'

/** 待校验的上传文件（仅依赖 name/size，便于在脚本环境中复用同一套校验）。 */
export interface UploadCandidate {
  name: string
  size: number
}

export interface FileCheck {
  ok: boolean
  message?: string
}

export const REPORT_EXTENSIONS = ['.pdf']
export const CODE_EXTENSIONS = ['.zip', '.tar.gz', '.tgz']
export const WATERMARK_EXTENSIONS = ['.txt']
export const OFFLINE_EXTENSIONS = ['.csv']

/** 扩展名匹配忽略大小写。 */
export function matchesExtension(name: string, allowed: string[]): boolean {
  const lower = name.toLowerCase()
  return allowed.some((ext) => lower.endsWith(ext))
}

/** 大小上限校验，maxMB 缺省视为不限。 */
export function withinLimit(file: UploadCandidate, maxMB: number | undefined): boolean {
  if (!maxMB) return true
  return file.size <= maxMB * 1024 * 1024
}

function checkFile(label: string, file: UploadCandidate, allowed: string[], maxMB: number | undefined): FileCheck {
  if (!matchesExtension(file.name, allowed)) {
    return { ok: false, message: `${label}仅支持 ${allowed.join(' / ')} 格式` }
  }
  if (!withinLimit(file, maxMB)) {
    return { ok: false, message: `${label}超过 ${maxMB}MB 上限` }
  }
  return { ok: true }
}

/** 实验报告：仅 .pdf，上限取 submission_spec.report_max_mb。 */
export function checkReportFile(spec: SubmissionSpec | null, file: UploadCandidate): FileCheck {
  return checkFile('实验报告', file, REPORT_EXTENSIONS, spec?.report_max_mb)
}

/** 源码包：仅 .zip/.tar.gz/.tgz，上限取 submission_spec.code_max_mb。 */
export function checkCodeFile(spec: SubmissionSpec | null, file: UploadCandidate): FileCheck {
  return checkFile('源码包', file, CODE_EXTENSIONS, spec?.code_max_mb)
}

/** 水印：仅 .txt，上限取 submission_spec.watermark_max_mb。 */
export function checkWatermarkFile(spec: SubmissionSpec | null, file: UploadCandidate): FileCheck {
  return checkFile('水印文件', file, WATERMARK_EXTENSIONS, spec?.watermark_max_mb)
}

/** 汇总已选离线文件的字节数（忽略空槽位）。 */
export function sumSelectedBytes(files: Record<string, UploadCandidate | null | undefined>): number {
  return Object.values(files).reduce((sum, file) => sum + (file?.size ?? 0), 0)
}

/**
 * 校验某个槽位的新文件：先从合计中剔除该槽位的旧文件，再加上新文件。
 * 调用方不需要（也不应该）先清空旧文件再自行相减，避免重复扣减导致少算。
 */
export function checkOfflineReplacement(
  spec: SubmissionSpec | null,
  files: Record<string, UploadCandidate | null | undefined>,
  slotKey: string,
  file: UploadCandidate,
): FileCheck {
  const othersBytes = sumSelectedBytes(files) - (files[slotKey]?.size ?? 0)
  return checkOfflineFile(spec, file, othersBytes)
}

/** 离线槽位：仅 .csv，且与已选文件合计不超过 submission_spec.offline_csv_total_max_mb。 */
export function checkOfflineFile(
  spec: SubmissionSpec | null,
  file: UploadCandidate,
  currentTotalBytes: number,
): FileCheck {
  const basic = checkFile('离线 CSV', file, OFFLINE_EXTENSIONS, undefined)
  if (!basic.ok) return basic
  const maxMB = spec?.offline_csv_total_max_mb
  if (maxMB && currentTotalBytes + file.size > maxMB * 1024 * 1024) {
    return { ok: false, message: `离线 CSV 合计超过 ${maxMB}MB 上限` }
  }
  return { ok: true }
}
