/** 批阅页的纯逻辑：状态展示、成绩口径与冲突裁定，便于无 DOM 环境校验。 */
import type {
  ConflictResolution,
  OwnershipConflict,
  ReviewStatus,
  ReviewSubmissionRecord,
} from '@/api/types'

/** 在既有来源说明后追加免重测继承来源；无继承时原样返回。 */
export function withInheritedSource(
  note: string,
  sourceId: number | null | undefined,
): string {
  if (sourceId == null) return note
  if (note.includes('（') || note.includes('）')) return `${note} · 沿用自 #${sourceId}`
  return `${note}（沿用自 #${sourceId}）`
}

/** 小组批阅状态文案与色调。 */
export function reviewStatusView(status: ReviewStatus): {
  label: string
  type: 'info' | 'warning' | 'success'
} {
  switch (status) {
    case 'REVIEWED':
      return { label: '已批阅', type: 'success' }
    case 'PENDING_REVIEW':
      return { label: '待批阅', type: 'warning' }
    default:
      return { label: '未提交', type: 'info' }
  }
}

/** 批阅页分数展示：区分实时客观分、批阅固化分与上一次有效成绩。 */
export interface ReviewScoreView {
  /** 当前可批阅的客观分（无有效成绩时为 null）。 */
  objective: number | null
  /** 客观分来源说明。 */
  objectiveNote: string
  /** 已批阅固化客观分（未批阅为 null）。 */
  graded: number | null
  /** 是否可保存评分。 */
  canReview: boolean
  /** 不可批阅原因（可批阅时为空）。 */
  blockedReason: string
}

/**
 * 依据提交状态与有效版本计算批阅页分数口径。
 * 重测中或 SYSTEM_ERROR 时 auto_score 仍是上一次有效成绩，必须明确标注来源。
 */
export function reviewScoreView(record: ReviewSubmissionRecord, pureManual: boolean): ReviewScoreView {
  const graded = record.reviewed_at !== null ? record.graded_auto_score : null
  if (pureManual) {
    return {
      objective: 0,
      objectiveNote: '纯人工批阅实验，客观分固定为 0',
      graded,
      canReview: record.test_status !== 'QUEUED' && record.test_status !== 'TESTING',
      blockedReason: '',
    }
  }
  if (record.test_status === 'QUEUED' || record.test_status === 'TESTING') {
    return {
      objective: record.valid_run_seq === null ? null : record.auto_score,
      objectiveNote:
        record.valid_run_seq === null
          ? '本次评测进行中，暂无有效成绩'
          : withInheritedSource(
              `评测进行中，展示第 ${record.valid_run_seq} 轮评测的有效得分`,
              record.score_inherited_from_id,
            ),
      graded,
      canReview: false,
      blockedReason: '该提交正在排队或评测中，请等待本次评测完成',
    }
  }
  if (record.valid_run_seq === null) {
    return {
      objective: null,
      objectiveNote:
        record.test_status === 'SYSTEM_ERROR' ? '系统异常，暂无有效成绩' : '尚未完成有效评测',
      graded,
      canReview: false,
      blockedReason:
        record.test_status === 'SYSTEM_ERROR'
          ? '最新评测系统异常且无历史有效成绩，无法批阅'
          : '该提交尚无有效评测成绩，无法批阅',
    }
  }
  if (record.test_status === 'SYSTEM_ERROR') {
    return {
      objective: record.auto_score,
      objectiveNote: withInheritedSource(
        `最新重测系统异常，按第 ${record.valid_run_seq} 轮评测的有效得分批阅`,
        record.score_inherited_from_id,
      ),
      graded,
      canReview: true,
      blockedReason: '',
    }
  }
  return {
    objective: record.auto_score,
    objectiveNote: withInheritedSource(
      record.auto_score === 0 ? '有效评测 0 分' : `最近一次有效评测（第 ${record.valid_run_seq} 轮）`,
      record.score_inherited_from_id,
    ),
    graded,
    canReview: true,
    blockedReason: '',
  }
}

/** 评分表单草稿。 */
export interface ReviewFormDraft {
  manualScore: number | null
  bonusScore: number | null
  reviewComment: string
  adjustments: Record<string, { weight: number; offset: number }>
}

/**
 * 由服务端提交记录初始化评分表单：
 * 未批阅时主观分留空（需助教显式填写），加分沿用服务端默认 0。
 */
export function initialReviewForm(record: {
  manual_score: number | null
  bonus_score: number | null
  review_comment: string
  member_adjustments: Record<string, { weight: number; offset: number }>
}): ReviewFormDraft {
  // 逐项拷贝系数，避免草稿修改污染服务端记录对象。
  const adjustments: Record<string, { weight: number; offset: number }> = {}
  for (const [userId, adjustment] of Object.entries(record.member_adjustments ?? {})) {
    adjustments[userId] = { weight: adjustment.weight, offset: adjustment.offset }
  }
  return {
    manualScore: record.manual_score,
    bonusScore: record.bonus_score ?? 0,
    reviewComment: record.review_comment ?? '',
    adjustments,
  }
}

/**
 * 仅保留当前小组成员的个人系数：成员调离后其历史系数不得带入新请求，
 * 在组成员已有的系数原样保留（后端成员归属校验不变）。
 */
export function currentMemberAdjustments(
  adjustments: Record<string, { weight: number; offset: number }>,
  members: { user_id: number }[],
): Record<string, { weight: number; offset: number }> {
  const memberIDs = new Set(members.map((member) => String(member.user_id)))
  const kept: Record<string, { weight: number; offset: number }> = {}
  for (const [userId, adjustment] of Object.entries(adjustments)) {
    if (!memberIDs.has(userId)) continue
    kept[userId] = { weight: adjustment.weight, offset: adjustment.offset }
  }
  return kept
}

/**
 * 必填分值齐备、当前状态可批阅且数据已加载完成时才允许保存。
 * ready=false 表示当前提交的评测/进度未成功加载，禁止用旧草稿保存。
 */
export function canSaveReview(
  view: { canReview: boolean } | null,
  manualScore: number | null,
  bonusScore: number | null,
  ready = true,
): boolean {
  return ready && Boolean(view?.canReview) && manualScore !== null && bonusScore !== null
}

const SCORE_EPSILON = 1e-6

/** 预览在批阅页保存当前版本后实际计入小组总评的客观分及其来源。 */
export function previewGroupObjective(
  currentObjective: number | null,
  currentId: number,
  bestScore: number | null,
  bestSourceId: number | null,
  pureManual: boolean,
): { score: number | null; sourceId: number | null } {
  if (currentObjective === null) return { score: null, sourceId: null }
  if (pureManual) return { score: 0, sourceId: currentId }
  if (bestScore !== null && bestSourceId !== null && bestScore > currentObjective + SCORE_EPSILON) {
    return { score: bestScore, sourceId: bestSourceId }
  }
  return { score: currentObjective, sourceId: currentId }
}

/** 生成学生「我的最终成绩」卡片中客观分的补充来源说明；无差异时返回空串。 */
export function gradeObjectiveNote(grade: {
  submission_id: number
  auto_score: number | null
  auto_source_submission_id: number | null
  graded_auto_score: number | null
}): string {
  if (grade.auto_score === null || grade.graded_auto_score === null) return ''
  const sameScore = Math.abs(grade.auto_score - grade.graded_auto_score) <= SCORE_EPSILON
  const sameSource =
    grade.auto_source_submission_id === null || grade.auto_source_submission_id === grade.submission_id
  if (sameScore && sameSource) return ''
  if (!sameSource) return `来自 #${grade.auto_source_submission_id}，批阅时 ${grade.graded_auto_score}`
  return `批阅时 ${grade.graded_auto_score}`
}

/** 小组总评：客观分 + 主观分 + 加分，按 score_cap 封顶。 */
export function groupTotalScore(
  objective: number | null,
  manualScore: number,
  bonusScore: number,
  scoreCap: number | null,
): number | null {
  if (objective === null) return null
  const raw = objective + manualScore + bonusScore
  return scoreCap !== null && raw > scoreCap ? scoreCap : raw
}

/** 冲突裁定弹窗行：默认保留原组，避免误改已有成绩归属。 */
export interface ConflictChoice extends OwnershipConflict {
  owner_group_id: number
}

/** 由 40911 明细构造裁定行，默认选择原归属组。 */
export function conflictChoices(conflicts: OwnershipConflict[]): ConflictChoice[] {
  return conflicts.map((conflict) => ({
    ...conflict,
    owner_group_id: conflict.previous_group_id,
  }))
}

/** 把裁定行转换为接口所需的 conflict_resolutions。 */
export function toConflictResolutions(choices: ConflictChoice[]): ConflictResolution[] {
  return choices.map((choice) => ({
    student_id: choice.student_id,
    owner_group_id: choice.owner_group_id,
  }))
}

/** 把归属冲突汇总为可读文本，供导出失败时提示助教到批阅页裁定。 */
export function conflictSummary(conflicts: OwnershipConflict[]): string {
  return conflicts
    .map(
      (conflict) =>
        `${conflict.real_name}（${conflict.student_id}）：第 ${conflict.previous_group_no} 组 · 提交 #${conflict.previous_submission_id}`,
    )
    .join('\n')
}

/** 从 axios 错误中提取业务码（兼容 blob 响应还原出的错误）。 */
export function businessCode(error: unknown): number | null {
  const direct = (error as { businessCode?: number } | null)?.businessCode
  if (typeof direct === 'number') return direct
  const response = (error as { response?: { data?: { code?: number } } } | null)?.response
  return typeof response?.data?.code === 'number' ? response.data.code : null
}

/** 从错误中提取跨组归属冲突明细。 */
export function ownershipConflicts(error: unknown): OwnershipConflict[] {
  const direct = (error as { details?: { conflicts?: OwnershipConflict[] } } | null)?.details
  if (Array.isArray(direct?.conflicts)) return direct.conflicts
  const response = (
    error as { response?: { data?: { details?: { conflicts?: OwnershipConflict[] } } } } | null
  )?.response
  const conflicts = response?.data?.details?.conflicts
  return Array.isArray(conflicts) ? conflicts : []
}
