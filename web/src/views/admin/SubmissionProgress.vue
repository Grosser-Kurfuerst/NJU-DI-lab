<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import { ArrowLeft, Download, Refresh } from '@element-plus/icons-vue'
import { exportGrades, getExperimentProgress } from '@/api/review'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { businessCode, conflictSummary, ownershipConflicts, reviewStatusView } from '@/utils/review'
import { postReviewBadgeView } from '@/utils/submissionUpdate'
import type { ExperimentProgress, GroupProgress } from '@/api/types'

const route = useRoute()
const router = useRouter()
const experimentId = Number(route.params.id)

const progress = ref<ExperimentProgress | null>(null)
const loading = ref(true)
const exporting = ref<'csv' | 'xlsx' | null>(null)
const status = ref<string>((route.query.status as string) || 'all')
const keyword = ref<string>((route.query.keyword as string) || '')

const filters = [
  { value: 'all', label: '全部小组' },
  { value: 'not_submitted', label: '未提交' },
  { value: 'pending_review', label: '待批阅' },
  { value: 'reviewed', label: '已批阅' },
]

const groups = computed<GroupProgress[]>(() => progress.value?.groups ?? [])
const rows = computed(() =>
  groups.value.map((group) => ({
    ...group,
    postReviewBadge:
      group.review_status === 'REVIEWED' ? postReviewBadgeView(group.post_review_update) : null,
  })),
)

async function load() {
  loading.value = true
  try {
    progress.value = await getExperimentProgress(experimentId, {
      status: status.value,
      keyword: keyword.value,
    })
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

async function download(format: 'csv' | 'xlsx') {
  exporting.value = format
  try {
    await exportGrades(experimentId, format)
    ElMessage.success('成绩单导出完成')
  } catch (error) {
    if (businessCode(error) === 40911) {
      // 导出被双归属中断：展示具体学生与小组，指引到批阅页裁定。
      const summary = conflictSummary(ownershipConflicts(error))
      ElMessageBox.alert(
        `${errorMessage(error)}\n\n${summary}\n\n请到对应小组的批阅页裁定归属后重新导出。`,
        '成绩归属冲突',
        { confirmButtonText: '知道了', customClass: 'conflict-alert' },
      ).catch(() => undefined)
    } else if (!isForbiddenHandled(error)) {
      ElMessage.error(errorMessage(error))
    }
  } finally {
    exporting.value = null
  }
}

function openReview(group: GroupProgress) {
  const target = group.final_submission ?? group.submissions[0]
  if (!target) {
    ElMessage.info('该小组还没有提交记录')
    return
  }
  router.push(`/admin/submissions/${target.id}/review`)
}

function formatTime(value: string | null) {
  if (!value) return '—'
  return new Date(value).toLocaleString('zh-CN', { hour12: false })
}

function finalTime(group: GroupProgress) {
  return group.final_submission ? formatTime(group.final_submission.created_at) : '—'
}

function objectiveText(group: GroupProgress) {
  if (!group.final_submission) return '—'
  if (group.effective_auto_score !== null) return `${group.effective_auto_score}`
  return '未测'
}

onMounted(load)
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <h1 class="page-title">批阅与成绩</h1>
        <p class="page-subtitle">
          {{ progress?.title || `实验 #${experimentId}` }} ·
          共 {{ groups.length }} 个小组；最新提交时间与正式版时间独立展示
        </p>
      </div>
      <div class="page-actions">
        <el-button :icon="Refresh" :loading="loading" @click="load">刷新</el-button>
        <el-button :loading="exporting === 'csv'" :icon="Download" @click="download('csv')">
          导出 CSV
        </el-button>
        <el-button :loading="exporting === 'xlsx'" :icon="Download" @click="download('xlsx')">
          导出 XLSX
        </el-button>
        <el-button :icon="ArrowLeft" @click="router.push('/experiments')">返回实验大厅</el-button>
      </div>
    </div>

    <div class="surface-card filter-bar">
      <el-radio-group v-model="status" @change="load">
        <el-radio-button v-for="item in filters" :key="item.value" :value="item.value">
          {{ item.label }}
        </el-radio-button>
      </el-radio-group>
      <el-input
        v-model="keyword"
        placeholder="按学号或姓名搜索"
        clearable
        style="width: 240px"
        @keyup.enter="load"
        @clear="load"
      />
      <el-button type="primary" plain @click="load">搜索</el-button>
      <span v-if="progress?.pure_manual" class="pure-manual">纯人工批阅实验</span>
    </div>

    <div v-loading="loading" class="surface-card table-wrap">
      <el-table :data="rows">
        <el-table-column label="小组" min-width="160">
          <template #default="{ row }">
            <div class="group-title">第 {{ row.group_no }} 组 · {{ row.name }}</div>
            <div class="group-meta">
              {{ row.members.length }} 人 · 提交 {{ row.submission_count }} 次
              <el-tag v-if="row.locked" size="small" effect="plain">已锁定</el-tag>
            </div>
          </template>
        </el-table-column>
        <el-table-column label="批阅状态" width="148">
          <template #default="{ row }">
            <el-tag :type="reviewStatusView(row.review_status).type" effect="light" size="small">
              {{ reviewStatusView(row.review_status).label }}
            </el-tag>
            <template v-if="row.postReviewBadge">
              <div
                v-if="row.postReviewBadge.type === 'muted'"
                class="group-meta post-update-note"
              >
                {{ row.postReviewBadge.label }}
              </div>
              <el-tag
                v-else
                class="post-update-tag"
                size="small"
                effect="light"
                :type="row.postReviewBadge.type === 'warning' ? 'warning' : 'info'"
              >
                {{ row.postReviewBadge.label }}
              </el-tag>
            </template>
          </template>
        </el-table-column>
        <el-table-column label="最新提交时间" min-width="170">
          <template #default="{ row }">
            <span class="tabular">{{ formatTime(row.latest_submitted_at) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="正式版提交时间" min-width="170">
          <template #default="{ row }">
            <span class="tabular">{{ finalTime(row) }}</span>
            <div v-if="row.final_submission?.final_manual_selected" class="group-meta">
              助教指定
            </div>
          </template>
        </el-table-column>
        <el-table-column label="客观分" width="160">
          <template #default="{ row }">
            <div class="tabular score-main">{{ objectiveText(row) }}</div>
            <div
              v-if="
                row.effective_auto_score !== null &&
                row.final_submission &&
                row.effective_auto_source_id !== null &&
                row.effective_auto_source_id !== row.final_submission.id
              "
              class="group-meta tabular"
            >
              来自 #{{ row.effective_auto_source_id }}
            </div>
            <div
              v-if="
                row.effective_auto_score === null &&
                row.best_auto_score !== null &&
                row.best_auto_submission_id !== null
              "
              class="group-meta tabular"
            >
              最高 {{ row.best_auto_score }}（#{{ row.best_auto_submission_id }}）
            </div>
            <div v-if="row.final_submission?.graded_auto_score != null" class="group-meta tabular">
              批阅时 {{ row.final_submission.graded_auto_score }}
            </div>
          </template>
        </el-table-column>
        <el-table-column label="成员" min-width="200">
          <template #default="{ row }">
            <div v-for="member in row.members" :key="member.user_id" class="member-line">
              {{ member.real_name }}
              <span class="mono">{{ member.student_id }}</span>
              <span v-if="member.weight !== 1 || member.offset !== 0" class="tabular">
                ×{{ member.weight }} {{ member.offset >= 0 ? '+' : '' }}{{ member.offset }}
              </span>
            </div>
            <span v-if="row.members.length === 0" class="group-meta">暂无成员</span>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="120">
          <template #default="{ row }">
            <el-button size="small" type="primary" plain @click="openReview(row)">
              进入批阅
            </el-button>
          </template>
        </el-table-column>
      </el-table>
      <el-empty v-if="!loading && groups.length === 0" description="没有符合条件的小组" />
    </div>
  </div>
</template>

<style scoped>
.filter-bar {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 12px 14px;
  margin-bottom: 14px;
  flex-wrap: wrap;
}

.pure-manual {
  font-size: 12.5px;
  color: var(--ink-muted);
}

.table-wrap {
  padding: 6px;
}

.group-title {
  font-weight: 650;
  color: var(--ink-primary);
}

.group-meta {
  font-size: 12px;
  color: var(--ink-muted);
}

.score-main {
  font-size: 15px;
  font-weight: 650;
}

.member-line {
  font-size: 12.5px;
  color: var(--ink-secondary);
}

.post-update-tag,
.post-update-note {
  margin-top: 4px;
}
</style>
