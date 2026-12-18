/** 提交表单载荷：与 SubmitDialog 的表单项一一对应。 */
export interface SubmissionUploadPayload {
  usedEvalMode: 'ONLINE' | 'OFFLINE'
  baseSubmissionId?: number | null
  sendCHAuth?: boolean
  report?: File | null
  code?: File | null
  watermark?: File | null
  chDatabase?: string
  chUsername?: string
  chPassword?: string
  offlineCSV: Record<string, File>
}

/**
 * 构造提交 multipart 表单。凭据字段与预检请求共用同一份来源，
 * 密码按原值提交（不裁剪、不记录）。
 */
export function buildSubmissionForm(payload: SubmissionUploadPayload): FormData {
  const form = new FormData()
  const isIncremental = payload.baseSubmissionId != null
  form.append('used_eval_mode', payload.usedEvalMode)
  if (isIncremental) {
    form.append('base_submission_id', String(payload.baseSubmissionId))
  }
  if (payload.report) {
    form.append('report', payload.report, payload.report.name)
  }
  if (payload.code) {
    form.append('code', payload.code, payload.code.name)
  }
  if (payload.watermark) {
    form.append('watermark', payload.watermark, payload.watermark.name)
  }
  if (payload.usedEvalMode === 'ONLINE' && (!isIncremental || payload.sendCHAuth)) {
    form.append('ch_database', payload.chDatabase || '')
    form.append('ch_username', payload.chUsername || '')
    form.append('ch_password', payload.chPassword || '')
  }
  for (const [slotKey, file] of Object.entries(payload.offlineCSV)) {
    form.append(`csv_${slotKey}`, file, file.name)
  }
  return form
}
