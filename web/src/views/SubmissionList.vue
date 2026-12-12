<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { ArrowLeft, Download } from '@element-plus/icons-vue'
import { downloadSubmissionFile, listGroupSubmissions } from '@/api/submission'
import { listExperiments } from '@/api/experiment'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import type { ExperimentSummary, SubmissionRecord } from '@/api/types'

const route = useRoute()
const router = useRouter()

const submissions = ref<SubmissionRecord[]>([])
const experiments = ref<ExperimentSummary[]>([])
const loading = ref(true)
const downloadingId = ref<number | null>(null)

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

async function load() {
  loading.value = true
  try {
    const [history, list] = await Promise.all([
      listGroupSubmissions(experimentFilter.value ?? undefined),
      experiments.value.length ? Promise.resolve(experiments.value) : listExperiments(),
    ])
    submissions.value = history
    experiments.value = list
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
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

function scoreText(record: SubmissionRecord) {
  if (record.valid_run_seq === null) return '-'
  return `${record.auto_score}`
}

onMounted(load)
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <h1 class="page-title">我的提交</h1>
        <p class="page-subtitle">
          本组提交历史与正式计分版本；客观分在评测完成后更新，批阅固化分由助教批阅后确定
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
          </template>
        </el-table-column>
        <el-table-column label="评测状态" width="150">
          <template #default="{ row }">
            <el-tag :type="statusOf(row).type" effect="light" size="small">{{ statusOf(row).label }}</el-tag>
            <div class="sub-meta tabular">run_seq {{ row.run_seq }}</div>
          </template>
        </el-table-column>
        <el-table-column label="客观分" width="150">
          <template #default="{ row }">
            <div class="tabular score-main">{{ scoreText(row) }}</div>
            <div v-if="row.graded_auto_score !== null" class="sub-meta tabular">
              批阅固化 {{ row.graded_auto_score }}
            </div>
          </template>
        </el-table-column>
        <el-table-column label="评阅" width="170">
          <template #default="{ row }">
            <template v-if="row.reviewed_at">
              <div class="tabular score-main">{{ row.my_final_score ?? '-' }}</div>
              <div v-if="row.review_comment" class="sub-meta">{{ row.review_comment }}</div>
            </template>
            <span v-else class="muted">未批阅</span>
          </template>
        </el-table-column>
        <el-table-column label="文件" min-width="200">
          <template #default="{ row }">
            <div class="file-cell">
              <el-button size="small" plain :loading="downloadingId === row.id" @click="download(row, 'report')">
                <el-icon><Download /></el-icon>
                <span>{{ row.report_filename || '报告' }}</span>
              </el-button>
              <el-button size="small" plain :loading="downloadingId === row.id" @click="download(row, 'code')">
                <el-icon><Download /></el-icon>
                <span>{{ row.code_filename || '源码' }}</span>
              </el-button>
            </div>
            <div v-if="row.last_error" class="sub-meta error">{{ row.last_error }}</div>
          </template>
        </el-table-column>
      </el-table>
      <el-empty v-if="!loading && submissions.length === 0" description="本组还没有提交记录" />
    </div>
  </div>
</template>

<style scoped>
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

.muted {
  color: var(--ink-muted);
  font-size: 12.5px;
}

.file-cell {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
</style>
