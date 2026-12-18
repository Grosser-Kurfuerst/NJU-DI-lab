<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { ArrowLeft, Download, Refresh, VideoPlay } from '@element-plus/icons-vue'
import PdfViewer from '@/components/PdfViewer.vue'
import JudgeResultModal from '@/components/JudgeResultModal.vue'
import ConflictResolutionDialog from '@/components/ConflictResolutionDialog.vue'
import { downloadSubmissionFile } from '@/api/submission'
import { getJudgeResult, runJudge } from '@/api/judge'
import { getExperimentProgress, saveReview, setFinalSubmission } from '@/api/review'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { usePolling } from '@/composables/usePolling'
import { isPendingStatus, pollingInterval } from '@/utils/judgePolling'
import { formatChangedFields } from '@/utils/submissionUpdate'
import {
  businessCode,
  canSaveReview,
  conflictChoices,
  currentMemberAdjustments,
  initialReviewForm,
  groupTotalScore,
  ownershipConflicts,
  previewGroupObjective,
  reviewScoreView,
  toConflictResolutions,
  type ConflictChoice,
} from '@/utils/review'
import type {
  ExperimentProgress,
  JudgeResult,
  MemberAdjustment,
  OwnershipConflict,
  ReviewSubmissionRecord,
} from '@/api/types'

const route = useRoute()
const router = useRouter()

const loading = ref(true)
const saving = ref(false)
const switching = ref(false)
const running = ref(false)
const downloading = ref(false)
const progress = ref<ExperimentProgress | null>(null)
// 当前提交始终由路由决定：切版由 router.replace 触发重挂载，无需可变副本。
const currentId = computed(() => Number(route.params.id))
const loadFailed = ref(false)
// ready 标记当前提交的评测与进度均已成功加载；未就绪时禁止保存，避免把旧草稿写到新版本。
const ready = ref(false)
const resultVisible = ref(false)
const conflictVisible = ref(false)
const conflicts = ref<OwnershipConflict[]>([])
const conflictMode = ref<'review' | 'set-final'>('review')
const conflictSubmitting = ref(false)

// 主观分/加分为必填：null 表示尚未填写，禁止保存（显式 0 合法）。
const manualScore = ref<number | null>(null)
const bonusScore = ref<number | null>(null)
const reviewComment = ref('')
const adjustments = ref<Record<string, MemberAdjustment>>({})
const showAdjustments = ref(false)

const current = computed<ReviewSubmissionRecord | null>(() => {
  for (const group of progress.value?.groups ?? []) {
    const found = group.submissions.find((item) => item.id === currentId.value)
    if (found) return found
  }
  return null
})

const currentGroup = computed(() => {
  const record = current.value
  if (!record) return null
  return (progress.value?.groups ?? []).find((group) => group.group_id === record.group_id) ?? null
})

const versions = computed<ReviewSubmissionRecord[]>(() => currentGroup.value?.submissions ?? [])

// 仅当前查看的是已批阅正式版且之后出现新报告时提示助教查看。
const newReportId = computed<number | null>(() => {
  const group = currentGroup.value
  if (!group || group.post_review_update !== 'REPORT' || group.latest_report_submission_id == null) {
    return null
  }
  if (current.value?.id !== group.final_submission?.id) return null
  return group.latest_report_submission_id
})

const scoreView = computed(() =>
  current.value
    ? reviewScoreView(current.value, Boolean(progress.value?.pure_manual))
    : null,
)

// 保存当前版本后实际计入小组总评的客观分：纯人工固定 0，否则取当前提交与组最高候选的较大值。
const previewObjective = computed(() =>
  previewGroupObjective(
    scoreView.value?.objective ?? null,
    currentId.value,
    currentGroup.value?.best_auto_score ?? null,
    currentGroup.value?.best_auto_submission_id ?? null,
    Boolean(progress.value?.pure_manual),
  ),
)

const groupTotal = computed(() =>
  previewObjective.value.score !== null
    ? groupTotalScore(
        previewObjective.value.score,
        manualScore.value ?? 0,
        bonusScore.value ?? 0,
        progress.value?.score_cap ?? null,
      )
    : null,
)

/** 数据已加载、必填分数齐备且当前状态可批阅时才允许保存。 */
const canSave = computed(() =>
  canSaveReview(scoreView.value, manualScore.value, bonusScore.value, ready.value),
)

const pdfUrl = computed(() => `/api/submissions/${currentId.value}/report`)

/**
 * 加载实验进度并定位当前提交（支持直接 F5 刷新）。
 * resetForm 仅在首次进入、主动切换版本与保存成功后为真，
 * 重测/轮询/40910 刷新一律保留未保存的评分草稿。
 */
async function load(options: { resetForm?: boolean } = {}) {
  loading.value = true
  ready.value = false
  loadFailed.value = false
  try {
    const result = await getJudgeResult(currentId.value)
    progress.value = await getExperimentProgress(result.experiment_id)
    if (options.resetForm) initForm()
    ready.value = true
    polling.resume(result)
  } catch (error) {
    loadFailed.value = true
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

/** 用服务端结果初始化表单（会丢弃当前草稿，只在明确的初始化时机调用）。 */
function initForm() {
  const record = current.value
  if (!record) return
  const draft = initialReviewForm(record)
  manualScore.value = draft.manualScore
  bonusScore.value = draft.bonusScore
  reviewComment.value = draft.reviewComment
  adjustments.value = draft.adjustments
}

// 评测轮询：QUEUED 3s / TESTING 1s，终态自动停止；完成后刷新进度以更新正式版。
const polling = usePolling<JudgeResult>({
  fetcher: () => getJudgeResult(currentId.value),
  interval: (data) => (isPendingStatus(data.test_status) ? pollingInterval(data.test_status) : null),
  onData: async (data) => {
    if (!isPendingStatus(data.test_status)) {
      // 只刷新评测数据，绝不覆盖助教未保存的评分草稿。
      progress.value = await getExperimentProgress(data.experiment_id)
    }
  },
  onError: (error) => {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  },
})

/**
 * 版本切换的唯一入口：用 router.replace 交由 router-view 的 route.fullPath 重新挂载，
 * 新实例按路由参数重新加载并初始化表单，提交 ID、PDF 与保存目标始终一致。
 */
async function switchVersion(id: number) {
  if (id === currentId.value) return
  // 重挂载时 usePolling 的 dispose 已停止旧实例轮询，这里无需再手动 stop。
  await router.replace(`/admin/submissions/${id}/review`)
}

async function triggerJudge() {
  running.value = true
  try {
    await runJudge(currentId.value)
    ElMessage.success('已加入评测队列')
    await load()  // 保留草稿
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    running.value = false
  }
}

async function download(kind: 'report' | 'code') {
  downloading.value = true
  try {
    const fallback = kind === 'report' ? `report-${currentId.value}.pdf` : `code-${currentId.value}.zip`
    await downloadSubmissionFile(currentId.value, kind, fallback).promise
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    downloading.value = false
  }
}

/** 统一处理 40910（版本前进）与 40911（跨组归属冲突）。 */
function handleBusinessError(error: unknown, mode: 'review' | 'set-final'): boolean {
  const code = businessCode(error)
  if (code === 40910) {
    ElMessage.warning('提交版本已更新，请核对最新评测结果后再保存（评分草稿已保留）')
    void load()  // 只刷新数据，不自动重新提交评分
    return true
  }
  if (code === 40911) {
    conflicts.value = ownershipConflicts(error)
    conflictMode.value = mode
    conflictVisible.value = true
    return true
  }
  if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  return false
}

async function submitReview(resolutions?: ConflictChoice[]) {
  const record = current.value
  if (!record || !ready.value) return
  saving.value = true
  conflictSubmitting.value = true
  try {
    await saveReview(record.id, {
      expected_run_seq: record.run_seq,
      manual_score: manualScore.value as number,
      bonus_score: bonusScore.value as number,
      review_comment: reviewComment.value,
      // 只提交当前小组成员的系数，成员调离后的历史系数不随请求带出。
      member_adjustments: currentMemberAdjustments(
        adjustments.value,
        currentGroup.value?.members ?? [],
      ),
      conflict_resolutions: resolutions ? toConflictResolutions(resolutions) : undefined,
    })
    ElMessage.success('评分已保存，当前版本已设为正式版')
    conflictVisible.value = false
    await load({ resetForm: true })
  } catch (error) {
    handleBusinessError(error, 'review')
  } finally {
    saving.value = false
    conflictSubmitting.value = false
  }
}

async function markFinal(resolutions?: ConflictChoice[]) {
  const record = current.value
  if (!record) return
  switching.value = true
  conflictSubmitting.value = true
  try {
    await setFinalSubmission(record.id, resolutions ? toConflictResolutions(resolutions) : undefined)
    ElMessage.success('已设为正式计分版')
    conflictVisible.value = false
    await load()
  } catch (error) {
    handleBusinessError(error, 'set-final')
  } finally {
    switching.value = false
    conflictSubmitting.value = false
  }
}

function onConflictConfirm(choices: ConflictChoice[]) {
  if (conflictMode.value === 'review') void submitReview(choices)
  else void markFinal(choices)
}

function adjustmentOf(userId: number): MemberAdjustment {
  return adjustments.value[String(userId)] ?? { weight: 1, offset: 0 }
}

function updateAdjustment(userId: number, patch: Partial<MemberAdjustment>) {
  const next = { ...adjustmentOf(userId), ...patch }
  adjustments.value = { ...adjustments.value, [String(userId)]: next }
}

onMounted(() => load({ resetForm: true }))
</script>

<template>
  <div v-loading="loading" class="review-page">
    <div class="review-toolbar surface-card">
      <div class="toolbar-left">
        <el-button :icon="ArrowLeft" plain @click="router.push(`/admin/experiments/${progress?.experiment_id ?? ''}/submissions`)">
          返回进度
        </el-button>
        <span v-if="currentGroup" class="group-label">
          第 {{ currentGroup.group_no }} 组 · {{ currentGroup.name }}
        </span>
        <el-tag v-if="current?.is_final" type="success" effect="light" size="small">正式版</el-tag>
        <el-tag v-if="current?.reviewed_at" type="success" effect="plain" size="small">已批阅</el-tag>
      </div>
      <div class="toolbar-right">
        <el-button plain @click="resultVisible = true">评测明细</el-button>
        <el-button :loading="downloading" :icon="Download" plain @click="download('code')">
          源码包
        </el-button>
      </div>
    </div>

    <el-alert
      v-if="loadFailed"
      class="review-alert"
      type="error"
      :closable="false"
      title="当前提交数据加载失败，暂无法保存评分（评分草稿不会被提交）"
    >
      <el-button size="small" plain @click="load({ resetForm: true })">重新加载</el-button>
    </el-alert>
    <el-alert
      v-if="current?.last_error"
      class="review-alert review-error-alert"
      type="error"
      :closable="false"
      :title="`最新评测系统异常：${current.last_error}`"
    />
    <el-alert
      v-if="scoreView && !scoreView.canReview"
      class="review-alert"
      type="warning"
      :closable="false"
      :title="scoreView.blockedReason"
    />
    <el-alert
      v-if="newReportId !== null"
      class="review-alert"
      type="warning"
      :closable="false"
      title="该已批阅正式版之后提交了新报告"
    >
      <el-button size="small" plain @click="switchVersion(newReportId)">查看新报告</el-button>
    </el-alert>

    <div class="review-main">
      <div class="review-body">
        <PdfViewer v-if="current" :pdf-url="pdfUrl" fill />
        <el-empty v-else description="提交不存在或无权访问" />
      </div>

      <aside class="review-side surface-card">
        <div class="side-section version-section">
          <span class="side-title">提交版本</span>
          <el-select
            :model-value="currentId"
            style="width: 100%"
            placeholder="选择提交版本"
            @change="switchVersion"
          >
            <el-option
              v-for="version in versions"
              :key="version.id"
              :value="version.id"
              :label="`#${version.id} · ${version.test_status}${version.is_final ? ' · 正式版' : ''}${version.base_submission_id !== null ? ` · 更新：${formatChangedFields(version.changed_fields)}` : ''}`"
            />
          </el-select>
          <div class="side-btn-row">
            <el-button
              :loading="switching"
              type="warning"
              plain
              :disabled="!current || current.is_final"
              @click="markFinal()"
            >
              设为正式版
            </el-button>
            <el-button
              v-if="!progress?.pure_manual"
              type="primary"
              plain
              :icon="VideoPlay"
              :loading="running"
              :disabled="current ? isPendingStatus(current.test_status) : true"
              @click="triggerJudge"
            >
              {{ current?.test_status === 'NOT_TESTED' ? '开始测试' : '重新测试' }}
            </el-button>
          </div>
        </div>

        <div class="score-grid">
          <div class="score-block">
            <span class="score-k">当前有效客观分</span>
            <span class="score-v tabular">{{ scoreView?.objective ?? '—' }}</span>
            <span class="score-note">{{ scoreView?.objectiveNote }}</span>
          </div>
          <div v-if="scoreView && scoreView.graded !== null" class="score-block">
            <span class="score-k">批阅时的客观分</span>
            <span class="score-v tabular">{{ scoreView?.graded }}</span>
            <span
              v-if="current?.graded_run_seq !== null && current?.graded_run_seq !== undefined"
              class="score-note"
            >
              {{ current.graded_run_seq === 0 ? '纯人工批阅' : `来自第 ${current.graded_run_seq} 轮评测` }}
            </span>
          </div>
          <div class="score-block wide">
            <span class="score-k">小组总评预览</span>
            <span class="score-v tabular">{{ groupTotal ?? '—' }}</span>
            <span
              v-if="previewObjective.sourceId !== null && previewObjective.sourceId !== currentId"
              class="score-note"
            >
              按 #{{ previewObjective.sourceId }} 最高客观分 {{ previewObjective.score }} 计算
            </span>
            <span
              v-if="
                current?.is_final &&
                current?.reviewed_at &&
                currentGroup &&
                currentGroup.effective_auto_score !== null &&
                previewObjective.score !== null &&
                Math.abs(currentGroup.effective_auto_score - previewObjective.score) > 1e-6
              "
              class="score-note"
            >
              重新保存后生效；当前已生效客观分 {{ currentGroup.effective_auto_score }}
            </span>
            <span v-if="progress?.score_cap !== null" class="score-note">
              封顶 {{ progress?.score_cap }}
            </span>
          </div>
        </div>

        <div class="score-fields">
          <div class="field-item">
            <span class="form-label">主观分（满分 {{ progress?.manual_max_score ?? 0 }}）</span>
            <el-input-number
              v-model="manualScore"
              :min="0"
              :max="progress?.manual_max_score ?? 0"
              :precision="2"
              controls-position="right"
              style="width: 100%"
            />
          </div>
          <div class="field-item">
            <span class="form-label">加分</span>
            <el-input-number
              v-model="bonusScore"
              :min="0"
              :max="9999.99"
              :precision="2"
              controls-position="right"
              style="width: 100%"
            />
          </div>
        </div>

        <el-input
          v-model="reviewComment"
          type="textarea"
          :rows="4"
          placeholder="评语（学生可见）"
          class="comment-input"
        />

        <el-button text type="primary" class="adjust-toggle" @click="showAdjustments = !showAdjustments">
          {{ showAdjustments ? '收起个人系数' : '展开个人系数' }}
        </el-button>

        <div v-if="showAdjustments" class="adjustments">
          <div v-for="member in currentGroup?.members ?? []" :key="member.user_id" class="adjust-row">
            <div class="adjust-head">
              <span class="adjust-name">{{ member.real_name }}</span>
              <span class="mono adjust-id">{{ member.student_id }}</span>
            </div>
            <div class="score-fields">
              <div class="field-item">
                <span class="form-label">权重</span>
                <el-input-number
                  :model-value="adjustmentOf(member.user_id).weight"
                  :min="0"
                  :max="2"
                  :step="0.1"
                  :precision="2"
                  size="small"
                  controls-position="right"
                  style="width: 100%"
                  @update:model-value="(value: number | undefined) => updateAdjustment(member.user_id, { weight: value ?? 1 })"
                />
              </div>
              <div class="field-item">
                <span class="form-label">加减分</span>
                <el-input-number
                  :model-value="adjustmentOf(member.user_id).offset"
                  :min="-100"
                  :max="100"
                  :step="1"
                  :precision="2"
                  size="small"
                  controls-position="right"
                  style="width: 100%"
                  @update:model-value="(value: number | undefined) => updateAdjustment(member.user_id, { offset: value ?? 0 })"
                />
              </div>
            </div>
          </div>
        </div>

        <div class="side-footer">
          <el-button
            type="primary"
            :loading="saving"
            :disabled="!canSave"
            style="width: 100%"
            @click="submitReview()"
          >
            保存评分
          </el-button>
          <span v-if="manualScore === null || bonusScore === null" class="form-label">
            请填写主观分与加分：清空或留空时无法保存，0 分需显式填写
          </span>
        </div>
      </aside>
    </div>

    <JudgeResultModal
      v-model="resultVisible"
      :submission-id="currentId"
      :graded-results="current?.graded_results_snapshot ?? null"
      :graded-run-seq="current?.graded_run_seq ?? null"
      :graded-auto-score="current?.graded_auto_score ?? null"
    />
    <ConflictResolutionDialog
      v-model="conflictVisible"
      :conflicts="conflicts"
      :target-group-id="currentGroup?.group_id ?? 0"
      :target-group-no="currentGroup?.group_no ?? 0"
      :submitting="conflictSubmitting"
      @confirm="onConflictConfirm"
    />
  </div>
</template>

<style scoped>
.review-page {
  flex: 1;
  min-height: 0;
  height: 100%;
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.review-toolbar {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 14px;
  flex-wrap: wrap;
}

.toolbar-left,
.toolbar-right {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.group-label {
  font-weight: 650;
  color: var(--ink-primary);
}

.review-alert {
  flex-shrink: 0;
  margin: 0;
}

/* 超长 last_error 限高内滚，避免把 PDF 区域压扁。 */
.review-error-alert {
  max-height: 96px;
  overflow-y: auto;
  align-items: flex-start;
}

.review-error-alert :deep(.el-alert__content),
.review-error-alert :deep(.el-alert__title) {
  overflow-wrap: anywhere;
  word-break: break-word;
}

.review-main {
  flex: 1;
  min-height: 0;
  display: flex;
  gap: 12px;
}

/* 左侧 PDF 阅读区，仅其内部滚动。 */
.review-body {
  flex: 1;
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.review-side {
  width: 360px;
  flex-shrink: 0;
  min-height: 0;
  overflow-y: auto;
  padding: 14px;
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.side-section {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.side-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--ink-muted);
}

.side-btn-row {
  display: flex;
  gap: 8px;
}

.side-btn-row :deep(.el-button) {
  flex: 1;
  margin-left: 0;
}

.score-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
}

.score-block {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 2px;
  min-width: 0;
}

.score-block.wide {
  grid-column: 1 / -1;
}

.score-k {
  font-size: 12.5px;
  color: var(--ink-muted);
}

.score-v {
  font-size: 18px;
  font-weight: 700;
  color: var(--ink-primary);
}

.score-note {
  font-size: 12px;
  color: var(--ink-muted);
}

.score-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}

.field-item {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.form-label {
  font-size: 12.5px;
  color: var(--ink-muted);
}

.comment-input {
  width: 100%;
}

.adjust-toggle {
  align-self: flex-start;
}

.adjustments {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.adjust-row {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding-top: 6px;
  border-top: 1px solid var(--line-subtle);
}

.adjust-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 8px;
}

.adjust-name {
  font-weight: 600;
}

.adjust-id {
  font-size: 12px;
  color: var(--ink-muted);
}

.side-footer {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding-top: 4px;
}

@media (max-width: 1279px) {
  .review-side {
    width: 320px;
  }
}

@media (max-width: 1024px) {
  .review-main {
    flex-direction: column;
  }
  .review-side {
    width: 100%;
    max-height: 45%;
  }
}
</style>
