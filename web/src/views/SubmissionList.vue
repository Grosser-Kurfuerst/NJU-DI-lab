<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { ArrowLeft, Download, VideoPlay } from '@element-plus/icons-vue'
import { downloadSubmissionFile, listGroupSubmissions, listMyGrades } from '@/api/submission'
import { runJudge } from '@/api/judge'
import { gradeObjectiveNote } from '@/utils/review'
import { getExperiment, listExperiments } from '@/api/experiment'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import JudgeResultModal from '@/components/JudgeResultModal.vue'
import SubmitDialog from '@/components/SubmitDialog.vue'
import { formatChangedFields } from '@/utils/submissionUpdate'
import { usePolling } from '@/composables/usePolling'
import {
  isPendingStatus,
  isPureManualExperiment,
  judgeActionLabel,
  listPollingInterval,
  newlyFinished,
  scoreView,
  statusSnapshot,
} from '@/utils/judgePolling'
import type { ExperimentDetail, ExperimentSummary, MyGrade, SubmissionRecord } from '@/api/types'

const route = useRoute()
const router = useRouter()

const submissions = ref<SubmissionRecord[]>([])
const myGrades = ref<MyGrade[]>([])
const gradesError = ref('')
const gradesLoading = ref(false)
const experiments = ref<ExperimentSummary[]>([])
const loading = ref(true)
const downloadingId = ref<number | null>(null)
const runningId = ref<number | null>(null)
const resultVisible = ref(false)
const resultSubmissionId = ref<number | null>(null)
const modal = ref<InstanceType<typeof JudgeResultModal> | null>(null)
const loadingUpdateId = ref<number | null>(null)
const updateVisible = ref(false)
const updateExperiment = ref<ExperimentDetail | null>(null)
const updateBaseId = ref<number | null>(null)

const experimentFilter = ref<number | null>(
  route.query.experiment_id ? Number(route.query.experiment_id) : null,
)

const experimentTitles = computed(() => {
  const map = new Map<number, string>()
  for (const experiment of experiments.value) map.set(experiment.id, experiment.title)
  return map
})

const statusMeta: Record<string, { label: string; type: 'info' | 'success' | 'warning' | 'danger' }> = {
  NOT_TESTED: { label: '未测试', type: 'info' },
  QUEUED: { label: '排队中', type: 'warning' },
  TESTING: { label: '评测中', type: 'warning' },
  PASSED: { label: '全部通过', type: 'success' },
  PARTIAL_PASSED: { label: '部分通过', type: 'warning' },
  FAILED: { label: '未通过', type: 'danger' },
  SYSTEM_ERROR: { label: '系统异常', type: 'danger' },
}

function statusOf(record: SubmissionRecord) {
  return statusMeta[record.test_status] ?? { label: record.test_status, type: 'info' as const }
}

function experimentTitle(id: number) {
  return experimentTitles.value.get(id) ?? `实验 #${id}`
}

// 加载与成绩刷新各用独立序号：筛选切换、轮询结果乱序返回或组件卸载后一律作废旧响应。
let loadSeq = 0
let gradeLoadSeq = 0

/**
 * 加载/刷新个人最终成绩（供列表加载、轮询完成与「刷新成绩」按钮共用）：
 * 失败时立即隐藏过期成绩并展示错误与重试入口，不向轮询器抛出未处理 Promise。
 */
async function refreshMyGrades(filter: number | null) {
  const gSeq = ++gradeLoadSeq
  gradesLoading.value = true
  try {
    const grades = await listMyGrades(filter ?? undefined)
    if (gSeq !== gradeLoadSeq || experimentFilter.value !== filter) return
    myGrades.value = grades
    gradesError.value = ''
  } catch (error) {
    if (gSeq !== gradeLoadSeq || experimentFilter.value !== filter) return
    // 立即隐藏过期成绩，避免接口失败时仍展示旧分数。
    myGrades.value = []
    gradesError.value = errorMessage(error) || '个人最终成绩加载失败'
    if (!isForbiddenHandled(error)) ElMessage.error(gradesError.value)
  } finally {
    if (gSeq === gradeLoadSeq) gradesLoading.value = false
  }
}

// 评测轮询：QUEUED 3s、TESTING 1s；由列表数据决定是否继续，卸载自动清理。
const polling = usePolling<SubmissionRecord[]>({
  fetcher: () => listGroupSubmissions(experimentFilter.value ?? undefined),
  interval: (records) => listPollingInterval(records),
  onData: (records) => {
    const finished = newlyFinished(statusSnapshot(submissions.value), records)
    submissions.value = records
    if (finished.length > 0) {
      // 评测完成后组最高客观分可能变化，单独刷新个人最终成绩。
      void refreshMyGrades(experimentFilter.value)
    }
    // 评测完成后同步刷新正式版状态：本次列表已含 is_final/auto_score，重开明细即可。
    if (finished.length > 0 && resultVisible.value && resultSubmissionId.value !== null) {
      if (finished.includes(resultSubmissionId.value)) void modal.value?.reload()
    }
  },
  onError: (error) => {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  },
})

async function load() {
  // 先停止轮询并递增序号，避免旧请求覆盖；重置成绩状态防止旧成绩残留或按钮卡在 loading。
  polling.stop()
  const seq = ++loadSeq
  gradeLoadSeq++
  loadingUpdateId.value = null
  const filter = experimentFilter.value
  myGrades.value = []
  gradesError.value = ''
  gradesLoading.value = false
  loading.value = true
  try {
    // 列表与实验加载同成绩加载解耦：成绩接口失败不影响列表切换与轮询恢复。
    const [history, list] = await Promise.all([
      listGroupSubmissions(filter ?? undefined),
      experiments.value.length ? Promise.resolve(experiments.value) : listExperiments(),
    ])
    if (seq !== loadSeq) return
    submissions.value = history
    experiments.value = list
    // 刷新页面后依据数据恢复轮询（存在 QUEUED/TESTING 才会继续）。
    polling.resume(history)
  } catch (error) {
    if (seq === loadSeq) {
      // 切换实验失败时清空旧记录，避免旧实验提交与「重新测试」按钮残留。
      submissions.value = []
      if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
    }
    return
  } finally {
    if (seq === loadSeq) loading.value = false
  }
  // 列表与实验加载成功后，再单独加载个人最终成绩（错误由 refreshMyGrades 内部处理）。
  await refreshMyGrades(filter)
}

/** 纯人工批阅实验不提供自动评测操作。 */
const pureManualExperiments = computed(() => {
  const ids = new Set<number>()
  for (const experiment of experiments.value) {
    if (isPureManualExperiment(experiment)) ids.add(experiment.id)
  }
  return ids
})

function canJudge(record: SubmissionRecord) {
  if (pureManualExperiments.value.has(record.experiment_id)) return false
  if (judgeActionLabel(record.test_status) === null) return false
  const experiment = experiments.value.find((item) => item.id === record.experiment_id)
  return !experiment || experiment.test_unit_id !== null
}

function actionLabel(record: SubmissionRecord) {
  return judgeActionLabel(record.test_status) ??
    (record.test_status === 'QUEUED' ? '排队中' : '评测中')
}

async function triggerJudge(record: SubmissionRecord) {
  runningId.value = record.id
  try {
    await runJudge(record.id)
    ElMessage.success('已加入评测队列')
    await load()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    runningId.value = null
  }
}

function openResult(record: SubmissionRecord) {
  resultSubmissionId.value = record.id
  resultVisible.value = true
}

/** 列表行快捷入口：归档、未绑定规则的非纯人工实验与本地已过截止时间均隐藏。 */
function canShowUpdate(record: SubmissionRecord) {
  const experiment = experiments.value.find((item) => item.id === record.experiment_id)
  if (!experiment) return false
  if (experiment.archived) return false
  if (!isPureManualExperiment(experiment) && experiment.test_unit_id === null) return false
  if (experiment.deadline) {
    const deadline = new Date(experiment.deadline).getTime()
    if (!Number.isNaN(deadline) && Date.now() >= deadline) return false
  }
  return true
}

async function openUpdate(record: SubmissionRecord) {
  if (loadingUpdateId.value !== null || pending(record)) return
  const seq = loadSeq
  loadingUpdateId.value = record.id
  try {
    const detail = await getExperiment(record.experiment_id)
    if (seq !== loadSeq) return
    updateBaseId.value = record.id
    updateExperiment.value = detail
    updateVisible.value = true
  } catch (error) {
    if (seq !== loadSeq) return
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    if (seq === loadSeq) loadingUpdateId.value = null
  }
}

async function download(record: SubmissionRecord, kind: 'report' | 'code') {
  downloadingId.value = record.id
  try {
    const fallback = kind === 'report' ? `report-${record.id}.pdf` : `code-${record.id}.zip`
    await downloadSubmissionFile(record.id, kind, fallback).promise
    ElMessage.success(kind === 'report' ? '报告下载完成' : '源码包下载完成')
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    downloadingId.value = null
  }
}

function formatTime(value: string) {
  return new Date(value).toLocaleString('zh-CN', { hour12: false })
}

function scoreOf(record: SubmissionRecord) {
  return scoreView(record)
}

function pending(record: SubmissionRecord) {
  return isPendingStatus(record.test_status)
}

function gradeText(grade: MyGrade) {
  return grade.final_score === null ? '未评分' : `${grade.final_score}`
}

onMounted(load)
// 卸载时作废所有在途请求，避免异步返回后写响应式状态（轮询销毁由 usePolling 自身负责）。
onBeforeUnmount(() => {
  loadSeq++
  gradeLoadSeq++
  loadingUpdateId.value = null
})
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <h1 class="page-title">我的提交</h1>
        <p class="page-subtitle">
          客观分取截止前各版最高分，重测会更新对应版本分数。
        </p>
      </div>
      <div class="page-actions">
        <el-select
          v-model="experimentFilter"
          clearable
          placeholder="全部实验"
          style="width: 240px"
          @change="load"
        >
          <el-option
            v-for="experiment in experiments"
            :key="experiment.id"
            :value="experiment.id"
            :label="experiment.title"
          />
        </el-select>
        <el-button :icon="ArrowLeft" @click="router.push('/experiments')">返回实验大厅</el-button>
      </div>
    </div>

    <div v-if="myGrades.length > 0 || gradesError" class="surface-card my-grades">
      <div class="grades-title">我的最终成绩</div>
      <div v-if="gradesError" class="grade-error">
        <span class="sub-meta error">个人最终成绩加载失败：{{ gradesError }}</span>
        <el-button
          size="small"
          :loading="gradesLoading"
          @click="refreshMyGrades(experimentFilter)"
        >
          刷新成绩
        </el-button>
      </div>
      <template v-else>
        <div v-for="grade in myGrades" :key="grade.experiment_id" class="grade-row">
          <span class="grade-exp">{{ experimentTitle(grade.experiment_id) }}</span>
          <span class="tabular grade-score">{{ gradeText(grade) }}</span>
          <span class="sub-meta">
            归属第 {{ grade.group_no }} 组（{{ grade.group_name }}）· 提交 #{{ grade.submission_id }}
          </span>
          <span class="sub-meta tabular">
            客观 {{ grade.auto_score ?? grade.graded_auto_score ?? '-' }}<template
              v-if="gradeObjectiveNote(grade)"
            >（{{ gradeObjectiveNote(grade) }}）</template> + 主观 {{ grade.manual_score ?? '-' }} + 加分
            {{ grade.bonus_score }}
          </span>
          <span v-if="grade.review_comment" class="sub-meta">评语：{{ grade.review_comment }}</span>
        </div>
      </template>
    </div>

    <div v-loading="loading" class="surface-card table-wrap">
      <el-table :data="submissions">
        <el-table-column label="实验 / 提交" min-width="240">
          <template #default="{ row }">
            <div class="sub-title">
              {{ experimentTitle(row.experiment_id) }}
              <el-tag v-if="row.is_final" size="small" type="success" effect="light">正式版</el-tag>
              <el-tag v-if="row.final_manual_selected" size="small" effect="plain">助教指定</el-tag>
            </div>
            <div class="sub-meta mono">
              #{{ row.id }} · {{ row.used_eval_mode }} · {{ row.submitter_name }} ·
              {{ formatTime(row.created_at) }}
            </div>
            <div v-if="row.base_submission_id !== null" class="sub-meta">
              {{ `基于 #${row.base_submission_id} 更新：${formatChangedFields(row.changed_fields)}` }}
              <template v-if="row.score_inherited_from_id !== null">
                · 成绩沿用自 #{{ row.score_inherited_from_id }}
              </template>
            </div>
          </template>
        </el-table-column>
        <el-table-column label="评测状态" width="150">
          <template #default="{ row }">
            <el-tag :type="statusOf(row).type" effect="light" size="small">{{ statusOf(row).label }}</el-tag>
            <div v-if="row.run_seq > 0" class="sub-meta tabular">第 {{ row.run_seq }} 轮评测</div>
            <div v-if="pending(row)" class="sub-meta">自动刷新中…</div>
          </template>
        </el-table-column>
        <el-table-column label="客观分" width="200">
          <template #default="{ row }">
            <div class="tabular score-main" :class="`tone-${scoreOf(row).tone}`">
              {{ scoreOf(row).main }}
            </div>
            <div class="sub-meta">{{ scoreOf(row).note }}</div>
          </template>
        </el-table-column>
        <el-table-column label="本版批阅" width="190">
          <template #default="{ row }">
            <template v-if="row.reviewed_at">
              <el-tag size="small" type="success" effect="plain">已批阅</el-tag>
              <div v-if="row.review_comment" class="sub-meta">{{ row.review_comment }}</div>
              <div class="sub-meta tabular">
                批阅时客观分 {{ row.graded_auto_score ?? '-' }} · 主观分 {{ row.manual_score ?? '-' }}
              </div>
            </template>
            <span v-else class="muted">未批阅</span>
          </template>
        </el-table-column>
        <el-table-column label="文件" min-width="200">
          <template #default="{ row }">
            <div class="file-cell">
              <el-button size="small" plain :loading="downloadingId === row.id" @click="download(row, 'report')">
                <el-icon><Download /></el-icon>
                <span class="file-btn-name" :title="row.report_filename || '报告'">{{
                  row.report_filename || '报告'
                }}</span>
              </el-button>
              <el-button size="small" plain :loading="downloadingId === row.id" @click="download(row, 'code')">
                <el-icon><Download /></el-icon>
                <span class="file-btn-name" :title="row.code_filename || '源码'">{{
                  row.code_filename || '源码'
                }}</span>
              </el-button>
            </div>
            <div v-if="canShowUpdate(row)" class="sub-actions">
              <el-button
                size="small"
                plain
                :loading="loadingUpdateId === row.id"
                :disabled="pending(row) || loadingUpdateId !== null"
                :title="pending(row) ? '评测完成后再更新' : undefined"
                @click="openUpdate(row)"
              >
                基于此版更新
              </el-button>
            </div>
            <div v-if="row.last_error" class="sub-meta error">{{ row.last_error }}</div>
          </template>
        </el-table-column>
        <el-table-column label="自动评测" width="192">
          <template #default="{ row }">
            <div class="file-cell">
              <el-button
                v-if="canJudge(row)"
                size="small"
                type="primary"
                plain
                :icon="VideoPlay"
                :loading="runningId === row.id"
                @click="triggerJudge(row)"
              >
                {{ actionLabel(row) }}
              </el-button>
              <el-button size="small" plain @click="openResult(row)">评测明细</el-button>
            </div>
            <div v-if="!canJudge(row) && pending(row)" class="sub-meta">
              {{ actionLabel(row) }}
            </div>
          </template>
        </el-table-column>
      </el-table>
      <el-empty v-if="!loading && submissions.length === 0" description="本组还没有提交记录" />
    </div>

    <JudgeResultModal
      ref="modal"
      v-model="resultVisible"
      :submission-id="resultSubmissionId"
    />
    <SubmitDialog
      v-if="updateExperiment"
      v-model="updateVisible"
      :experiment="updateExperiment"
      :initial-base-id="updateBaseId"
      @submitted="load"
    />
  </div>
</template>

<style scoped>
.my-grades {
  padding: 12px 14px;
  margin-bottom: 14px;
}

.grades-title {
  font-weight: 650;
  color: var(--ink-primary);
  margin-bottom: 6px;
}

.grade-row {
  display: flex;
  align-items: baseline;
  gap: 10px;
  flex-wrap: wrap;
  padding: 4px 0;
}

.grade-error {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.grade-exp {
  font-weight: 600;
  min-width: 140px;
}

.grade-score {
  font-size: 16px;
  font-weight: 700;
  color: var(--ink-primary);
}

.table-wrap {
  padding: 6px;
}

.sub-title {
  display: flex;
  align-items: center;
  gap: 6px;
  font-weight: 650;
  color: var(--ink-primary);
}

.sub-meta {
  font-size: 12px;
  color: var(--ink-muted);
}

.sub-meta.error {
  color: #b91c1c;
}

.score-main {
  font-size: 15px;
  font-weight: 650;
  color: var(--ink-primary);
}

.score-main.tone-muted {
  color: var(--ink-muted);
  font-weight: 500;
}

.score-main.tone-warn {
  color: #b45309;
}

.score-main.tone-danger {
  color: #b91c1c;
}

.muted {
  color: var(--ink-muted);
  font-size: 12.5px;
}

.table-wrap :deep(.el-table td.el-table__cell) {
  vertical-align: top;
}

.file-cell {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}

.file-cell :deep(.el-button) {
  margin-left: 0;
  max-width: 100%;
}

.file-cell :deep(.el-button > span) {
  min-width: 0;
}

.file-btn-name {
  display: inline-block;
  max-width: 140px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  vertical-align: bottom;
}

.file-cell + .sub-meta {
  margin-top: 4px;
}

.sub-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  margin-top: 6px;
}

.sub-actions :deep(.el-button) {
  margin-left: 0;
}
</style>
