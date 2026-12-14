<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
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
import {
  businessCode,
  conflictChoices,
  groupTotalScore,
  ownershipConflicts,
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
const submissionId = Number(route.params.id)

const loading = ref(true)
const saving = ref(false)
const switching = ref(false)
const running = ref(false)
const downloading = ref(false)
const progress = ref<ExperimentProgress | null>(null)
const currentId = ref(submissionId)
const resultVisible = ref(false)
const conflictVisible = ref(false)
const conflicts = ref<OwnershipConflict[]>([])
const conflictMode = ref<'review' | 'set-final'>('review')
const conflictSubmitting = ref(false)

const manualScore = ref(0)
const bonusScore = ref(0)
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

const scoreView = computed(() =>
  current.value
    ? reviewScoreView(current.value, Boolean(progress.value?.pure_manual))
    : null,
)

const groupTotal = computed(() =>
  scoreView.value
    ? groupTotalScore(
        scoreView.value.objective,
        manualScore.value,
        bonusScore.value,
        progress.value?.score_cap ?? null,
      )
    : null,
)

const pdfUrl = computed(() => `/api/submissions/${currentId.value}/report`)

/** 加载实验进度并定位当前提交（支持直接 F5 刷新）。 */
async function load() {
  loading.value = true
  try {
    const result = await getJudgeResult(currentId.value)
    progress.value = await getExperimentProgress(result.experiment_id)
    syncForm()
    polling.resume(result)
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

/** 用当前提交已固化的评分回填表单。 */
function syncForm() {
  const record = current.value
  if (!record) return
  manualScore.value = record.manual_score ?? 0
  bonusScore.value = record.bonus_score ?? 0
  reviewComment.value = record.review_comment ?? ''
  adjustments.value = { ...record.member_adjustments }
}

// 评测轮询：QUEUED 3s / TESTING 1s，终态自动停止；完成后刷新进度以更新正式版。
const polling = usePolling<JudgeResult>({
  fetcher: () => getJudgeResult(currentId.value),
  interval: (data) => (isPendingStatus(data.test_status) ? pollingInterval(data.test_status) : null),
  onData: async (data) => {
    if (!isPendingStatus(data.test_status)) {
      progress.value = await getExperimentProgress(data.experiment_id)
      syncForm()
    }
  },
  onError: (error) => {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  },
})

async function switchVersion(id: number) {
  currentId.value = id
  polling.stop()
  await load()
}

async function triggerJudge() {
  running.value = true
  try {
    await runJudge(currentId.value)
    ElMessage.success('已加入评测队列')
    await load()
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
    ElMessage.warning('提交版本已更新，请刷新后核对最新成绩')
    void load()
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
  if (!record) return
  saving.value = true
  conflictSubmitting.value = true
  try {
    await saveReview(record.id, {
      expected_run_seq: record.run_seq,
      manual_score: manualScore.value,
      bonus_score: bonusScore.value,
      review_comment: reviewComment.value,
      member_adjustments: adjustments.value,
      conflict_resolutions: resolutions ? toConflictResolutions(resolutions) : undefined,
    })
    ElMessage.success('评分已保存并固化为正式版')
    conflictVisible.value = false
    await load()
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

watch(currentId, () => {
  // 切换版本后地址同步，便于分享与刷新。
  router.replace(`/admin/submissions/${currentId.value}/review`)
})

onMounted(load)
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
        <el-select
          :model-value="currentId"
          style="width: 260px"
          placeholder="选择提交版本"
          @change="switchVersion"
        >
          <el-option
            v-for="version in versions"
            :key="version.id"
            :value="version.id"
            :label="`#${version.id} · ${version.test_status}${version.is_final ? ' · 正式版' : ''}`"
          />
        </el-select>
        <el-tag v-if="current?.is_final" type="success" effect="light" size="small">正式版</el-tag>
        <el-tag v-if="current?.reviewed_at" type="success" effect="plain" size="small">已批阅</el-tag>
      </div>
      <div class="toolbar-right">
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
        <el-button plain @click="resultVisible = true">评测明细</el-button>
        <el-button :loading="downloading" :icon="Download" plain @click="download('code')">
          源码包
        </el-button>
        <el-button
          :loading="switching"
          type="warning"
          plain
          :disabled="!current || current.is_final"
          @click="markFinal()"
        >
          设为正式版
        </el-button>
      </div>
    </div>

    <el-alert
      v-if="current?.last_error"
      class="review-alert"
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

    <div class="review-body">
      <PdfViewer v-if="current" :pdf-url="pdfUrl" />
      <el-empty v-else description="提交不存在或无权访问" />
    </div>

    <div class="review-scorebar surface-card">
      <div class="score-line">
        <div class="score-block">
          <span class="score-k">客观分</span>
          <span class="score-v tabular">{{ scoreView?.objective ?? '—' }}</span>
          <span class="score-note">{{ scoreView?.objectiveNote }}</span>
        </div>
        <div v-if="scoreView?.graded !== null" class="score-block">
          <span class="score-k">批阅固化客观分</span>
          <span class="score-v tabular">{{ scoreView?.graded }}</span>
          <span class="score-note">固化版本 run_seq {{ current?.graded_run_seq }}</span>
        </div>
        <div class="score-block">
          <span class="score-k">小组总评</span>
          <span class="score-v tabular">{{ groupTotal ?? '—' }}</span>
          <span v-if="progress?.score_cap !== null" class="score-note">
            封顶 {{ progress?.score_cap }}
          </span>
        </div>
      </div>

      <div class="score-form">
        <el-input-number
          v-model="manualScore"
          :min="0"
          :max="progress?.manual_max_score ?? 0"
          :precision="2"
          controls-position="right"
        />
        <span class="form-label">主观分（满分 {{ progress?.manual_max_score ?? 0 }}）</span>
        <el-input-number
          v-model="bonusScore"
          :min="0"
          :max="9999.99"
          :precision="2"
          controls-position="right"
        />
        <span class="form-label">加分</span>
        <el-button text type="primary" @click="showAdjustments = !showAdjustments">
          {{ showAdjustments ? '收起个人系数' : '展开个人系数' }}
        </el-button>
        <el-button
          type="primary"
          :loading="saving"
          :disabled="!scoreView?.canReview"
          @click="submitReview()"
        >
          保存评分
        </el-button>
      </div>

      <el-input
        v-model="reviewComment"
        type="textarea"
        :rows="2"
        placeholder="评语（学生可见）"
        class="comment-input"
      />

      <div v-if="showAdjustments" class="adjustments">
        <div v-for="member in currentGroup?.members ?? []" :key="member.user_id" class="adjust-row">
          <span class="adjust-name">{{ member.real_name }}</span>
          <span class="mono adjust-id">{{ member.student_id }}</span>
          <el-input-number
            :model-value="adjustmentOf(member.user_id).weight"
            :min="0"
            :max="2"
            :step="0.1"
            :precision="2"
            size="small"
            controls-position="right"
            @update:model-value="(value: number | undefined) => updateAdjustment(member.user_id, { weight: value ?? 1 })"
          />
          <span class="form-label">权重</span>
          <el-input-number
            :model-value="adjustmentOf(member.user_id).offset"
            :min="-100"
            :max="100"
            :step="1"
            :precision="2"
            size="small"
            controls-position="right"
            @update:model-value="(value: number | undefined) => updateAdjustment(member.user_id, { offset: value ?? 0 })"
          />
          <span class="form-label">加减分</span>
        </div>
      </div>
    </div>

    <JudgeResultModal v-model="resultVisible" :submission-id="currentId" />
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
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.review-toolbar {
  position: sticky;
  top: 62px;
  z-index: 20;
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
  margin: 0;
}

.review-body {
  width: 100%;
}

.review-scorebar {
  position: sticky;
  bottom: 0;
  z-index: 20;
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.score-line {
  display: flex;
  gap: 24px;
  flex-wrap: wrap;
}

.score-block {
  display: flex;
  align-items: baseline;
  gap: 6px;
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

.score-form {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.form-label {
  font-size: 12.5px;
  color: var(--ink-muted);
}

.comment-input {
  width: 100%;
}

.adjustments {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.adjust-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.adjust-name {
  font-weight: 600;
  min-width: 80px;
}

.adjust-id {
  font-size: 12px;
  color: var(--ink-muted);
  min-width: 90px;
}
</style>
