<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { getJudgeResult } from '@/api/judge'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { usePolling } from '@/composables/usePolling'
import { isPendingStatus, pollingInterval } from '@/utils/judgePolling'
import type { JudgeCheckItem, JudgeResult } from '@/api/types'

const props = defineProps<{ modelValue: boolean; submissionId: number | null }>()
const emit = defineEmits<{ 'update:modelValue': [boolean]; refreshed: [JudgeResult] }>()

const visible = computed({
  get: () => props.modelValue,
  set: (value) => emit('update:modelValue', value),
})

const result = ref<JudgeResult | null>(null)
const loading = ref(false)
const onlyFailed = ref(false)
const loadError = ref('')

const statusLabel: Record<string, string> = {
  NOT_TESTED: '未测试',
  QUEUED: '排队中',
  TESTING: '评测中',
  PASSED: '全部通过',
  PARTIAL_PASSED: '部分通过',
  FAILED: '未通过',
  SYSTEM_ERROR: '系统异常',
}

const totalScore = computed(() => {
  const items = result.value?.validation_results ?? []
  return items.reduce((sum, item) => sum + item.score, 0)
})

// 未产生有效成绩时只显示占位符，绝不展示 0/0。
const scoreMain = computed(() => {
  const current = result.value
  if (!current || current.valid_run_seq === null) return '-'
  return `${current.auto_score}`
})

const scoreTotal = computed(() => {
  const current = result.value
  if (!current || current.valid_run_seq === null) return ''
  return `/ ${totalScore.value}`
})

const passedCount = computed(
  () => (result.value?.validation_results ?? []).filter((item) => item.status === 'PASS').length,
)
const failedCount = computed(
  () => (result.value?.validation_results ?? []).filter((item) => item.status !== 'PASS').length,
)

// 展示「本次结果」与「上一次有效成绩」的口径差异，避免把历史分当成最新分。
const validHint = computed(() => {
  const current = result.value
  if (!current || current.valid_run_seq === null) return ''
  if (current.test_status === 'TESTING' || current.test_status === 'QUEUED') {
    return `本次重测仍在进行，当前展示的是 run_seq ${current.valid_run_seq} 的有效成绩`
  }
  if (current.test_status === 'SYSTEM_ERROR') {
    return `最新重测系统异常，已保留 run_seq ${current.valid_run_seq} 的有效成绩 ${current.auto_score} 分`
  }
  return ''
})

const items = computed<JudgeCheckItem[]>(() => {
  const all = result.value?.validation_results ?? []
  return onlyFailed.value ? all.filter((item) => item.status !== 'PASS') : all
})

// 明细仍在评测中时自行轮询（QUEUED 3s / TESTING 1s），完成后自动停止；
// 关闭弹窗只 stop，不销毁调度器，重新打开时 load 会 resume。
const polling = usePolling<JudgeResult>({
  fetcher: () => getJudgeResult(props.submissionId as number),
  interval: (data) => (isPendingStatus(data.test_status) ? pollingInterval(data.test_status) : null),
  onData: (data) => {
    result.value = data
    emit('refreshed', data)
  },
})

async function load() {
  if (props.submissionId === null) return
  loading.value = true
  loadError.value = ''
  const target = props.submissionId
  try {
    const data = await getJudgeResult(target)
    // 快速切换提交时，旧响应不得覆盖新提交的明细。
    if (props.submissionId !== target) return
    result.value = data
    emit('refreshed', data)
    polling.resume(data)
  } catch (error) {
    if (props.submissionId !== target) return
    loadError.value = isForbiddenHandled(error) ? '' : errorMessage(error)
  } finally {
    if (props.submissionId === target) loading.value = false
  }
}

// 换提交或重新打开时重新拉取，避免展示上一次的明细。
watch(
  () => [props.modelValue, props.submissionId] as const,
  ([open]) => {
    polling.stop()
    if (open) void load()
    else {
      onlyFailed.value = false
      result.value = null
    }
  },
  { immediate: true },
)

defineExpose({ reload: load })
</script>

<template>
  <el-dialog v-model="visible" title="评测明细" width="760px" top="8vh">
    <div v-loading="loading">
      <el-alert
        v-if="loadError"
        class="modal-tip"
        type="error"
        :closable="false"
        :title="loadError"
      />
      <template v-if="result">
        <div class="score-head">
          <div>
            <div class="score-value tabular">
              {{ scoreMain }}
              <span v-if="scoreTotal" class="score-total tabular">{{ scoreTotal }}</span>
            </div>
            <div class="score-meta">
              {{ statusLabel[result.test_status] ?? result.test_status }} · run_seq {{ result.run_seq }}
              <template v-if="result.valid_run_seq !== null"> · 有效版本 {{ result.valid_run_seq }}</template>
              · {{ result.used_eval_mode === 'ONLINE' ? '在线评测' : '离线评测' }}
            </div>
          </div>
          <div class="score-counts">
            <el-tag type="success" effect="light" size="small">通过 {{ passedCount }}</el-tag>
            <el-tag type="danger" effect="light" size="small">未通过 {{ failedCount }}</el-tag>
          </div>
        </div>

        <el-alert
          v-if="result.last_error"
          class="modal-tip"
          type="error"
          :closable="false"
          :title="`系统级错误：${result.last_error}`"
        />
        <el-alert
          v-if="validHint"
          class="modal-tip"
          type="warning"
          :closable="false"
          :title="validHint"
        />

        <el-checkbox v-model="onlyFailed" class="filter">仅看失败项</el-checkbox>
        <el-table :data="items" size="small">
          <el-table-column label="检查项" min-width="200">
            <template #default="{ row }">
              <div class="check-title">{{ row.title }}</div>
              <div class="check-id mono">{{ row.check_id }}</div>
            </template>
          </el-table-column>
          <el-table-column label="结果" width="100">
            <template #default="{ row }">
              <el-tag
                :type="row.status === 'PASS' ? 'success' : row.status === 'TIMEOUT' ? 'warning' : 'danger'"
                effect="light"
                size="small"
              >
                {{ row.status === 'PASS' ? '通过' : row.status === 'TIMEOUT' ? '超时' : '未通过' }}
              </el-tag>
            </template>
          </el-table-column>
          <el-table-column label="得分" width="110">
            <template #default="{ row }">
              <span class="tabular">{{ row.awarded }} / {{ row.score }}</span>
            </template>
          </el-table-column>
          <el-table-column label="诊断" min-width="240">
            <template #default="{ row }">
              <span class="diagnosis">{{ row.message || '-' }}</span>
            </template>
          </el-table-column>
        </el-table>
        <el-empty
          v-if="items.length === 0"
          :description="onlyFailed ? '没有失败项' : '暂无评测明细'"
        />
      </template>
    </div>
  </el-dialog>
</template>

<style scoped>
.modal-tip {
  margin-bottom: 10px;
}

.score-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 10px;
}

.score-value {
  font-size: 26px;
  font-weight: 700;
  color: var(--ink-primary);
}

.score-total {
  font-size: 14px;
  font-weight: 500;
  color: var(--ink-muted);
}

.score-meta {
  margin-top: 2px;
  font-size: 12.5px;
  color: var(--ink-muted);
}

.score-counts {
  display: flex;
  gap: 6px;
}

.filter {
  margin: 4px 0 8px;
}

.check-title {
  font-weight: 600;
  color: var(--ink-primary);
}

.check-id {
  font-size: 12px;
  color: var(--ink-muted);
}

.diagnosis {
  font-size: 12.5px;
  color: var(--ink-secondary);
  white-space: pre-wrap;
}
</style>
