/** 评测轮询与展示的纯逻辑，便于在无 DOM 环境下直接校验。 */

/** 排队中轮询间隔（毫秒）。 */
export const QUEUED_POLL_MS = 3000

/** 评测中轮询间隔（毫秒）。 */
export const TESTING_POLL_MS = 1000

/** 评测终态集合（进入后不再自动轮询）。 */
const TERMINAL_STATUSES = ['NOT_TESTED', 'PASSED', 'PARTIAL_PASSED', 'FAILED', 'SYSTEM_ERROR']

/** 按评测状态给出轮询间隔；非 QUEUED/TESTING 返回 null 表示停止轮询。 */
export function pollingInterval(status: string): number | null {
  if (status === 'QUEUED') return QUEUED_POLL_MS
  if (status === 'TESTING') return TESTING_POLL_MS
  return null
}

/** 单条提交是否仍在评测流程中。 */
export function isPendingStatus(status: string): boolean {
  return status === 'QUEUED' || status === 'TESTING'
}

/** 是否为评测终态（可再次触发测试/重测）。 */
export function isJudgeTerminal(status: string): boolean {
  return TERMINAL_STATUSES.includes(status)
}

/** 列表级轮询间隔：任一提交处于 QUEUED/TESTING 时按其最紧间隔轮询，否则停止。 */
export function listPollingInterval(records: { test_status: string }[]): number | null {
  let interval: number | null = null
  for (const record of records) {
    const current = pollingInterval(record.test_status)
    if (current === null) continue
    if (interval === null || current < interval) interval = current
  }
  return interval
}

/** 对比前后两次状态，返回刚刚进入终态的提交 ID（用于完成后刷新正式版状态）。 */
export function newlyFinished(
  before: Record<number, string>,
  after: { id: number; test_status: string }[],
): number[] {
  const finished: number[] = []
  for (const record of after) {
    const previous = before[record.id]
    if (previous !== undefined && isPendingStatus(previous) && !isPendingStatus(record.test_status)) {
      finished.push(record.id)
    }
  }
  return finished
}

/** 抓取当前状态快照，供 newlyFinished 对比。 */
export function statusSnapshot(records: { id: number; test_status: string }[]): Record<number, string> {
  const snapshot: Record<number, string> = {}
  for (const record of records) snapshot[record.id] = record.test_status
  return snapshot
}

/** 可触发测试/重测的操作文案；排队或评测中返回 null 表示不可操作。 */
export function judgeActionLabel(status: string): string | null {
  if (isPendingStatus(status)) return null
  if (status === 'NOT_TESTED') return '开始测试'
  return '重新测试'
}

/** 评分展示所需的提交字段。 */
export interface ScoreRecord {
  test_status: string
  auto_score: number
  valid_run_seq: number | null
  score_inherited_from_id?: number | null
  graded_auto_score: number | null
  reviewed_at: string | null
}

/** 在既有来源说明后追加免重测继承来源；无继承时原样返回。 */
export function withInheritedSource(
  note: string,
  sourceId: number | null | undefined,
): string {
  if (sourceId == null) return note
  if (note.includes('（') || note.includes('）')) return `${note} · 沿用自 #${sourceId}`
  return `${note}（沿用自 #${sourceId}）`
}

/** 评分展示结果：main 为主分数，note 明确分数来源。 */
export interface ScoreView {
  main: string
  note: string
  tone: 'muted' | 'normal' | 'warn' | 'danger'
}

/**
 * 区分未评测、有效零分、历史有效成绩（重测中/系统异常）、最新重测分与批阅固化分。
 * 重测中或 SYSTEM_ERROR 时 auto_score 仍是上一次有效成绩，不能当作本次结果展示。
 */
export function scoreView(record: ScoreRecord): ScoreView {
  if (record.valid_run_seq === null) {
    if (isPendingStatus(record.test_status)) {
      return { main: '-', note: '评测中，暂无有效成绩', tone: 'warn' }
    }
    if (record.test_status === 'SYSTEM_ERROR') {
      return { main: '-', note: '系统异常，暂无有效成绩', tone: 'danger' }
    }
    return { main: '-', note: '未评测', tone: 'muted' }
  }
  const main = `${record.auto_score}`
  const sourceId = record.score_inherited_from_id
  if (record.test_status === 'SYSTEM_ERROR') {
    return {
      main,
      note: withInheritedSource('历史有效成绩（最新重测系统异常）', sourceId),
      tone: 'danger',
    }
  }
  if (isPendingStatus(record.test_status)) {
    return {
      main,
      note: withInheritedSource('历史有效成绩（重测中）', sourceId),
      tone: 'warn',
    }
  }
  if (record.reviewed_at !== null && record.graded_auto_score !== null) {
    return {
      main,
      note: withInheritedSource(
        `最近一次评测（批阅时 ${record.graded_auto_score}）`,
        sourceId,
      ),
      tone: 'normal',
    }
  }
  if (record.auto_score === 0) {
    return { main, note: withInheritedSource('有效零分', sourceId), tone: 'warn' }
  }
  return { main, note: withInheritedSource('最新评测', sourceId), tone: 'normal' }
}

/** 评测明细弹窗的分数展示：未产生有效成绩时只显示占位符，绝不显示 0/0。 */
export interface JudgeScoreDisplay {
  main: string
  total: string
}

/** 由评测结果计算弹窗主分数与总分文案。 */
export function judgeScoreDisplay(result: {
  auto_score: number
  valid_run_seq: number | null
  validation_results: { score: number }[]
}): JudgeScoreDisplay {
  if (result.valid_run_seq === null) return { main: '-', total: '' }
  const total = result.validation_results.reduce((sum, item) => sum + item.score, 0)
  return { main: `${result.auto_score}`, total: `/ ${total}` }
}

/** 判定实验是否为纯人工批阅实验（无自动评测规则）。 */
export function isPureManualExperiment(experiment: { auto_max_score: number; test_unit_id: number | null }): boolean {
  return experiment.auto_max_score === 0 && experiment.test_unit_id === null
}
