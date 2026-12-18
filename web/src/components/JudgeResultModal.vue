<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { getJudgeResult } from '@/api/judge'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { usePolling } from '@/composables/usePolling'
import { isPendingStatus, judgeScoreDisplay, pollingInterval } from '@/utils/judgePolling'
import type { JudgeCheckItem, JudgeResult } from '@/api/types'

const props = defineProps<{
  modelValue: boolean
  submissionId: number | null
  /** 批阅固化明细（批阅页传入，用于与最新评测明细分别查看）。 */
  gradedResults?: JudgeCheckItem[] | null
  gradedRunSeq?: number | null
  gradedAutoScore?: number | null
}>()
const emit = defineEmits<{ 'update:modelValue': [boolean]; refreshed: [JudgeResult] }>()

const visible = computed({
  get: () => props.modelValue,
  set: (value) => emit('update:modelValue', value),
})

const result = ref<JudgeResult | null>(null)
const loading = ref(false)
const onlyFailed = ref(false)
const loadError = ref('')
const view = ref<'latest' | 'graded'>('latest')

const hasGraded = computed(() => (props.gradedResults?.length ?? 0) > 0)
const showingGraded = computed(() => view.value === 'graded' && hasGraded.value)

/** 当前视图的明细与分数来源。 */
const activeItems = computed<JudgeCheckItem[]>(() =>
  showingGraded.value ? (props.gradedResults ?? []) : (result.value?.validation_results ?? []),
)
const activeScore = computed(() =>
  showingGraded.value ? (props.gradedAutoScore ?? 0) : (result.value?.auto_score ?? 0),
)
const activeTotal = computed(() => activeItems.value.reduce((sum, item) => sum + item.score, 0))

const statusLabel: Record<string, string> = {
  NOT_TESTED: '未测试',
  QUEUED: '排队中',
  TESTING: '评测中',
  PASSED: '全部通过',
  PARTIAL_PASSED: '部分通过',
  FAILED: '未通过',
  SYSTEM_ERROR: '系统异常',
}

// 分数文案统一由 judgeScoreDisplay 计算：未产生有效成绩时只显示占位符。
const scoreDisplay = computed(() => {
  if (showingGraded.value) {
    return { main: `${activeScore.value}`, total: `/ ${activeTotal.value}` }
  }
  return result.value ? judgeScoreDisplay(result.value) : { main: '-', total: '' }
})

const sourceNote = computed(() => {
  if (showingGraded.value) {
    if (props.gradedRunSeq === null || props.gradedRunSeq === undefined) return '批阅时的评测明细'
    if (props.gradedRunSeq === 0) return '批阅时的评测明细（纯人工批阅）'
    return `批阅时的评测明细（第 ${props.gradedRunSeq} 轮评测）`
  }
  const current = result.value
  if (!current) return ''
  let base = '评测明细'
  if (current.run_seq > 0) {
    const validPart =
      current.valid_run_seq === null
        ? '，暂无有效结果'
        : current.valid_run_seq !== current.run_seq
          ? `，有效结果来自第 ${current.valid_run_seq} 轮`
          : ''
    base = `评测明细（第 ${current.run_seq} 轮${validPart}）`
  }
  if (current.score_inherited_from_id != null) {
    return `${base}（沿用自 #${current.score_inherited_from_id}）`
  }
  return base
})

const passedCount = computed(() => activeItems.value.filter((item) => item.status === 'PASS').length)
const failedCount = computed(() => activeItems.value.filter((item) => item.status !== 'PASS').length)

// 展示「本次结果」与「上一次有效成绩」的口径差异，避免把历史分当成最新分。
const validHint = computed(() => {
  const current = result.value
  if (!current || current.valid_run_seq === null) return ''
  if (current.test_status === 'TESTING' || current.test_status === 'QUEUED') {
    return `本次重测仍在进行，当前展示的是第 ${current.valid_run_seq} 轮评测的有效得分`
  }
  if (current.test_status === 'SYSTEM_ERROR') {
    return `最新重测系统异常，已保留第 ${current.valid_run_seq} 轮评测的有效得分 ${current.auto_score} 分`
  }
  return ''
})

const items = computed<JudgeCheckItem[]>(() =>
  onlyFailed.value ? activeItems.value.filter((item) => item.status !== 'PASS') : activeItems.value,
)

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
  // 关闭弹窗或切换提交后，在途响应一律丢弃，避免关闭后继续排程轮询。
  const stale = () => !props.modelValue || props.submissionId !== target
  try {
    const data = await getJudgeResult(target)
    if (stale()) return
    result.value = data
    emit('refreshed', data)
    polling.resume(data)
  } catch (error) {
    if (stale()) return
    loadError.value = isForbiddenHandled(error) ? '' : errorMessage(error)
  } finally {
    if (!stale()) loading.value = false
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
      view.value = 'latest'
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
        <el-radio-group v-if="hasGraded" v-model="view" size="small" class="view-switch">
          <el-radio-button value="latest">最新评测明细</el-radio-button>
          <el-radio-button value="graded">批阅时的明细</el-radio-button>
        </el-radio-group>
        <div class="score-head">
          <div>
            <div class="score-value tabular">
              {{ scoreDisplay.main }}
              <span v-if="scoreDisplay.total" class="score-total tabular">{{ scoreDisplay.total }}</span>
            </div>
            <div class="score-meta">
              {{ sourceNote }}
              <template v-if="!showingGraded">
                · {{ statusLabel[result.test_status] ?? result.test_status }}
                · {{ result.used_eval_mode === 'ONLINE' ? '在线评测' : '离线评测' }}
              </template>
            </div>
          </div>
          <div class="score-counts">
            <el-tag type="success" effect="light" size="small">通过 {{ passedCount }}</el-tag>
            <el-tag type="danger" effect="light" size="small">未通过 {{ failedCount }}</el-tag>
          </div>
        </div>

        <el-alert
          v-if="!showingGraded && result.last_error"
          class="modal-tip"
          type="error"
          :closable="false"
          :title="`系统级错误：${result.last_error}`"
        />
        <el-alert
          v-if="!showingGraded && validHint"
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

.view-switch {
  margin-bottom: 10px;
}

.score-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  flex-wrap: wrap;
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
