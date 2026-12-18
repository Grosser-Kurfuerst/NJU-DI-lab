import type { PostReviewUpdate, SubmissionRecord, SubmissionSpec } from '../api/types'

/** 上传候选文件（仅依赖 name/size，便于直接校验留存信息）。 */
export interface UploadMeta {
  name: string
  size: number
}

/** 增量提交状态评估输入。 */
export interface IncrementalStateInput {
  spec: SubmissionSpec
  submitMode: 'full' | 'incremental'
  /** 增量模式下历史已加载成功且无错误。 */
  historyReady: boolean
  base: SubmissionRecord | null
  evalMode: 'ONLINE' | 'OFFLINE'
  report: UploadMeta | null
  code: UploadMeta | null
  watermark: UploadMeta | null
  replaceCHAuth: boolean
  chDatabase: string
  chUsername: string
  offlineFiles: Record<string, UploadMeta | null | undefined>
}

/** 增量提交状态评估结果。 */
export interface IncrementalStateResult {
  basePending: boolean
  modeForcedChanged: boolean
  sendCHAuth: boolean
  changedFields: string[]
  evalChanged: boolean
  missingItems: string[]
  offlineTotalExceeded: boolean
  canSubmit: boolean
}

/** 基准为在线且已有保存凭据时，可默认沿用而不勾选更新凭据。 */
export function canReuseCHAuth(base: SubmissionRecord | null): boolean {
  return base !== null && base.used_eval_mode === 'ONLINE' && base.has_ch_auth
}

/** 当前在线模式下是否需要发送 ClickHouse 凭据字段。 */
export function shouldSendCHAuth(
  onlineActive: boolean,
  base: SubmissionRecord | null,
  replaceCHAuth: boolean,
): boolean {
  return onlineActive && (!canReuseCHAuth(base) || replaceCHAuth)
}

/** 依据规则支持模式与所选基准决定初始评测模式。 */
export function resolveInitialEvalMode(
  spec: SubmissionSpec,
  base: SubmissionRecord | null,
): 'ONLINE' | 'OFFLINE' {
  if (spec.pure_manual) return 'OFFLINE'
  const allowed = spec.eval_mode
  if (base !== null) {
    if (base.used_eval_mode === 'ONLINE' && (allowed === 'ONLINE' || allowed === 'BOTH')) {
      return 'ONLINE'
    }
    if (base.used_eval_mode === 'OFFLINE' && (allowed === 'OFFLINE' || allowed === 'BOTH')) {
      return 'OFFLINE'
    }
  }
  if (allowed === 'OFFLINE' || allowed === 'BOTH') return 'OFFLINE'
  return 'ONLINE'
}

export type SubmitMode = 'full' | 'incremental'

export interface BaseSelection {
  submitMode: SubmitMode
  baseSubmissionId: number | null
  notice: string
}

function incrementalBaseSelection(
  records: readonly { id: number }[],
  initialBaseId: number | null,
): BaseSelection {
  if (initialBaseId !== null) {
    if (records.some((record) => record.id === initialBaseId)) {
      return { submitMode: 'incremental', baseSubmissionId: initialBaseId, notice: '' }
    }
    return {
      submitMode: 'incremental',
      baseSubmissionId: null,
      notice: `指定的基准提交 #${initialBaseId} 不存在，请刷新或手动选择基准版本`,
    }
  }
  return { submitMode: 'incremental', baseSubmissionId: records[0].id, notice: '' }
}

/** 历史加载成功后的首次基准选择：无历史默认全新提交，有历史默认最近一次。 */
export function resolveInitialBaseSelection(
  records: readonly { id: number }[],
  initialBaseId: number | null,
): BaseSelection {
  if (records.length === 0) {
    if (initialBaseId !== null) {
      return {
        submitMode: 'incremental',
        baseSubmissionId: null,
        notice: `指定的基准提交 #${initialBaseId} 不存在，请刷新或切换为全新提交`,
      }
    }
    return { submitMode: 'full', baseSubmissionId: null, notice: '' }
  }
  return incrementalBaseSelection(records, initialBaseId)
}

/** 切换提交方式时的基准选择：显式指定的基准不存在时绝不回退到最近一次提交。 */
export function resolveModeBaseSelection(
  mode: SubmitMode,
  records: readonly { id: number }[],
  historyLoaded: boolean,
  initialBaseId: number | null,
): BaseSelection {
  if (mode === 'full') {
    return { submitMode: 'full', baseSubmissionId: null, notice: '' }
  }
  if (!historyLoaded) {
    return { submitMode: 'incremental', baseSubmissionId: null, notice: '' }
  }
  if (records.length === 0) {
    return {
      submitMode: 'incremental',
      baseSubmissionId: null,
      notice:
        initialBaseId !== null
          ? `指定的基准提交 #${initialBaseId} 不存在，请刷新或切换为全新提交`
          : '',
    }
  }
  return incrementalBaseSelection(records, initialBaseId)
}

/** 合并本次新选 CSV 与基准离线文件，供 checkOfflineReplacement 计算合计大小。 */
export function mergedOfflineCandidates(
  spec: SubmissionSpec,
  base: SubmissionRecord | null,
  selected: Record<string, UploadMeta | null | undefined>,
): Record<string, UploadMeta | null> {
  const merged: Record<string, UploadMeta | null> = {}
  for (const slot of spec.offline_slots ?? []) {
    const picked = selected[slot.slot_key]
    if (picked) {
      merged[slot.slot_key] = picked
      continue
    }
    const reused =
      base !== null && base.used_eval_mode === 'OFFLINE'
        ? base.offline_files?.[slot.slot_key]
        : undefined
    merged[slot.slot_key] = reused ? { name: reused.filename, size: reused.size } : null
  }
  return merged
}

/** 统一评估提交模式、沿用/替换材料、缺项与可提交状态。 */
export function evaluateIncrementalState(input: IncrementalStateInput): IncrementalStateResult {
  const activeBase = input.submitMode === 'incremental' ? input.base : null
  const pureManual = Boolean(input.spec.pure_manual)
  const onlineActive = !pureManual && input.evalMode === 'ONLINE'
  const offlineActive = !pureManual && input.evalMode === 'OFFLINE'
  const basePending =
    activeBase !== null &&
    (activeBase.test_status === 'QUEUED' || activeBase.test_status === 'TESTING')
  const modeForcedChanged =
    activeBase !== null &&
    !pureManual &&
    ((input.spec.eval_mode === 'ONLINE' && activeBase.used_eval_mode !== 'ONLINE') ||
      (input.spec.eval_mode === 'OFFLINE' && activeBase.used_eval_mode !== 'OFFLINE'))
  const sendCHAuth = shouldSendCHAuth(onlineActive, activeBase, input.replaceCHAuth)

  const changedFields: string[] = []
  if (input.report) changedFields.push('report')
  if (input.code) changedFields.push('code')
  if (!pureManual) {
    if (activeBase !== null && input.evalMode !== activeBase.used_eval_mode) {
      changedFields.push('mode')
    }
    if (input.watermark) changedFields.push('watermark')
    if (onlineActive && sendCHAuth) changedFields.push('ch_auth')
    if (offlineActive) {
      const slotKeys = (input.spec.offline_slots ?? [])
        .map((slot) => slot.slot_key)
        .filter((slotKey) => Boolean(input.offlineFiles[slotKey]))
      slotKeys.sort()
      for (const slotKey of slotKeys) changedFields.push(`csv:${slotKey}`)
    }
  }
  const evalChanged = changedFields.some((field) => field !== 'report' && field !== 'code')

  const missingItems: string[] = []
  const hasReport = Boolean(input.report) || Boolean(activeBase?.report_filename)
  if (!hasReport) missingItems.push('实验报告 PDF')
  const hasCode = Boolean(input.code) || Boolean(activeBase?.code_filename)
  if (!hasCode) missingItems.push('源码包')
  if (!pureManual) {
    if (input.spec.requires_watermark) {
      const hasWatermark = Boolean(input.watermark) || Boolean(activeBase?.has_watermark)
      if (!hasWatermark) missingItems.push('水印文本')
    }
    if (onlineActive && sendCHAuth && (!input.chDatabase.trim() || !input.chUsername.trim())) {
      missingItems.push('ClickHouse 数据库名与用户名')
    }
    if (offlineActive) {
      for (const slot of input.spec.offline_slots ?? []) {
        const picked = Boolean(input.offlineFiles[slot.slot_key])
        const inherited =
          activeBase !== null &&
          activeBase.used_eval_mode === 'OFFLINE' &&
          Boolean(activeBase.offline_files?.[slot.slot_key])
        if (!picked && !inherited && slot.required) {
          missingItems.push(`离线 CSV（${slot.filename}）`)
        }
      }
    }
  }

  const merged = mergedOfflineCandidates(input.spec, activeBase, input.offlineFiles)
  let offlineTotalBytes = 0
  for (const candidate of Object.values(merged)) {
    offlineTotalBytes += candidate?.size ?? 0
  }
  const maxMB = input.spec.offline_csv_total_max_mb ?? 0
  const offlineTotalExceeded =
    offlineActive && maxMB > 0 && offlineTotalBytes > maxMB * 1024 * 1024

  let canSubmit =
    !basePending && missingItems.length === 0 && !offlineTotalExceeded
  if (input.submitMode === 'incremental' && (!input.historyReady || activeBase === null)) {
    canSubmit = false
  }
  if (activeBase !== null && changedFields.length === 0) {
    canSubmit = false
  }

  return {
    basePending,
    modeForcedChanged,
    sendCHAuth,
    changedFields,
    evalChanged,
    missingItems,
    offlineTotalExceeded,
    canSubmit,
  }
}

/** 把后端改动字段转为简短中文摘要。 */
export function formatChangedFields(fields: string[]): string {
  if (fields.length === 0) return '全新提交'
  return fields
    .map((field) => {
      if (field === 'report') return '报告'
      if (field === 'code') return '源码'
      if (field === 'mode') return '评测模式'
      if (field === 'watermark') return '水印'
      if (field === 'ch_auth') return 'ClickHouse 凭据'
      if (field.startsWith('csv:')) return `CSV（${field.slice(4)}）`
      return field
    })
    .join('、')
}

/** 增量提交前摘要：区分纯人工与自动评测，并说明已批阅版本的保护规则。 */
export function incrementalSummaryText(input: {
  base: SubmissionRecord
  changedFields: string[]
  evalChanged: boolean
  pureManual: boolean
}): string {
  const { base, changedFields, evalChanged, pureManual } = input
  let text = `将基于 #${base.id} 生成新版本：替换「${formatChangedFields(changedFields)}」`
  if (pureManual) {
    text += '；提交后由助教人工批阅'
  } else {
    const inheritable =
      !evalChanged && ['PASSED', 'PARTIAL_PASSED', 'FAILED'].includes(base.test_status)
    text += inheritable
      ? `；若评测规则与水印未变化，可沿用原客观分（${base.auto_score} 分），最终以提交结果为准`
      : '；提交后请在「我的提交」点击「开始测试」'
  }
  if (base.reviewed_at !== null) {
    text += pureManual
      ? '（原版本已批阅，不会替换已批阅正式版与主观分）'
      : '（原版本已批阅，不会替换已批阅正式版与主观分；若新版本跑出更高客观分，最终总评会自动按最高客观分重算）'
  }
  return text
}

/** 助教端批阅后更新徽章展示；NONE 不展示。 */
export function postReviewBadgeView(
  kind: PostReviewUpdate,
): { label: string; type: 'warning' | 'info' | 'muted' } | null {
  if (kind === 'REPORT') return { label: '有新报告', type: 'warning' }
  if (kind === 'CODE') return { label: '有新源码', type: 'info' }
  if (kind === 'EVAL_ONLY') return { label: '仅更新评测材料', type: 'muted' }
  return null
}
