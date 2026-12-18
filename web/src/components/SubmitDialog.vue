<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { UploadFilled } from '@element-plus/icons-vue'
import { listGroupSubmissions, submitExperiment } from '@/api/submission'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import ChPingButton from '@/components/ChPingButton.vue'
import { isPendingStatus } from '@/utils/judgePolling'
import {
  canReuseCHAuth,
  evaluateIncrementalState,
  formatChangedFields,
  mergedOfflineCandidates,
  resolveInitialEvalMode,
} from '@/utils/submissionUpdate'
import {
  checkCodeFile,
  checkOfflineReplacement,
  checkReportFile,
  checkWatermarkFile,
  type FileCheck,
} from '@/utils/submissionUpload'
import type {
  ClickHouseCredentials,
  ExperimentDetail,
  SubmissionRecord,
  SubmissionSpec,
} from '@/api/types'

const props = defineProps<{
  modelValue: boolean
  experiment: ExperimentDetail
  initialBaseId?: number | null
}>()
const emit = defineEmits<{ 'update:modelValue': [boolean]; submitted: [number] }>()

const uploading = ref(false)
const progress = ref(0)

function closeDialog(force = false) {
  if (!force && uploading.value) return
  emit('update:modelValue', false)
}

function handleBeforeClose(done: () => void) {
  if (uploading.value) return
  done()
}

const visible = computed({
  get: () => props.modelValue,
  set: (value) => {
    if (!value && uploading.value) return
    emit('update:modelValue', value)
  },
})

const spec = computed<SubmissionSpec | null>(() => props.experiment.submission_spec)
const dialogTitle = computed(() => {
  const title = props.experiment.title?.trim()
  return title ? `提交作业 · ${title}` : '提交作业'
})

const pureManual = computed(() => Boolean(spec.value?.pure_manual))
const supportsOnline = computed(
  () => !pureManual.value && (spec.value?.eval_mode === 'ONLINE' || spec.value?.eval_mode === 'BOTH'),
)
const supportsOffline = computed(
  () => !pureManual.value && (spec.value?.eval_mode === 'OFFLINE' || spec.value?.eval_mode === 'BOTH'),
)

// 在线提交的 ClickHouse 凭据由本组件持有，预检组件通过 v-model 共用同一份对象。
const chCredentials = reactive<ClickHouseCredentials>({
  database: 'default',
  username: 'default',
  password: '',
})

const form = reactive({
  mode: 'OFFLINE' as 'ONLINE' | 'OFFLINE',
  report: null as File | null,
  code: null as File | null,
  watermark: null as File | null,
  replaceCHAuth: false,
})

const offlineFiles = reactive<Record<string, File | null>>({})

// 历史版本加载与选择状态：加载失败绝不当成无历史，必须显式重试或切换全新提交。
const history = ref<SubmissionRecord[]>([])
const loadingHistory = ref(false)
const historyError = ref('')
const historyLoaded = ref(false)
const selectionInitialized = ref(false)
const selectionNotice = ref('')
const submitMode = ref<'full' | 'incremental'>('incremental')
const baseSubmissionId = ref<number | null>(null)

let loadSeq = 0

const currentBase = computed<SubmissionRecord | null>(() => {
  if (baseSubmissionId.value === null) return null
  return history.value.find((record) => record.id === baseSubmissionId.value) ?? null
})
const isIncremental = computed(() => submitMode.value === 'incremental')
const historyReady = computed(
  () => historyLoaded.value && !loadingHistory.value && !historyError.value,
)
const showModeSelector = computed(
  () =>
    !loadingHistory.value &&
    (history.value.length > 0 || Boolean(historyError.value) || Boolean(selectionNotice.value)),
)

const onlineActive = computed(() => form.mode === 'ONLINE' && supportsOnline.value)
const offlineActive = computed(() => form.mode === 'OFFLINE' && supportsOffline.value)

const evaluation = computed(() => {
  if (!spec.value) return null
  const meta = (file: File | null) => (file ? { name: file.name, size: file.size } : null)
  const selected: Record<string, { name: string; size: number } | null> = {}
  for (const [slotKey, file] of Object.entries(offlineFiles)) {
    selected[slotKey] = file ? { name: file.name, size: file.size } : null
  }
  return evaluateIncrementalState({
    spec: spec.value,
    submitMode: submitMode.value,
    historyReady: historyReady.value,
    base: currentBase.value,
    evalMode: form.mode,
    report: meta(form.report),
    code: meta(form.code),
    watermark: meta(form.watermark),
    replaceCHAuth: form.replaceCHAuth,
    chDatabase: chCredentials.database,
    chUsername: chCredentials.username,
    offlineFiles: selected,
  })
})

const canSubmit = computed(() => Boolean(spec.value) && Boolean(evaluation.value?.canSubmit))

const activeBase = computed(() => (isIncremental.value ? currentBase.value : null))
const showReplace = computed(() => isIncremental.value && activeBase.value !== null)
const baseHasReport = computed(() => Boolean(activeBase.value?.report_filename))
const baseHasCode = computed(() => Boolean(activeBase.value?.code_filename))
const baseHasWatermark = computed(() => Boolean(activeBase.value?.has_watermark))

function resetForm() {
  form.mode = supportsOffline.value ? 'OFFLINE' : 'ONLINE'
  form.report = null
  form.code = null
  form.watermark = null
  form.replaceCHAuth = false
  chCredentials.database = 'default'
  chCredentials.username = 'default'
  chCredentials.password = ''
  progress.value = 0
  for (const key of Object.keys(offlineFiles)) delete offlineFiles[key]
  for (const slot of spec.value?.offline_slots ?? []) {
    offlineFiles[slot.slot_key] = null
  }
}

function resetModeForBase() {
  if (!spec.value) return
  form.mode = resolveInitialEvalMode(spec.value, isIncremental.value ? currentBase.value : null)
  form.replaceCHAuth = false
}

function applyInitialSelection(records: SubmissionRecord[]) {
  selectionInitialized.value = true
  const initial = props.initialBaseId ?? null
  if (records.length === 0) {
    if (initial !== null) {
      submitMode.value = 'incremental'
      baseSubmissionId.value = null
      selectionNotice.value = `指定的基准提交 #${initial} 不存在，请刷新或切换为全新提交`
    } else {
      submitMode.value = 'full'
      baseSubmissionId.value = null
      selectionNotice.value = ''
    }
  } else if (initial !== null) {
    submitMode.value = 'incremental'
    if (records.some((record) => record.id === initial)) {
      baseSubmissionId.value = initial
      selectionNotice.value = ''
    } else {
      baseSubmissionId.value = null
      selectionNotice.value = `指定的基准提交 #${initial} 不存在，请刷新或手动选择基准版本`
    }
  } else {
    submitMode.value = 'incremental'
    baseSubmissionId.value = records[0].id
    selectionNotice.value = ''
  }
  resetModeForBase()
}

async function loadHistory(seq: number, preserveSelection: boolean) {
  loadingHistory.value = true
  historyError.value = ''
  try {
    const records = await listGroupSubmissions(props.experiment.id)
    if (seq !== loadSeq) return
    history.value = records
    historyLoaded.value = true
    if (preserveSelection) {
      if (baseSubmissionId.value !== null) {
        if (records.some((record) => record.id === baseSubmissionId.value)) {
          selectionNotice.value = ''
        } else {
          selectionNotice.value = `所选基准提交 #${baseSubmissionId.value} 不存在，请刷新或手动选择基准版本`
          baseSubmissionId.value = null
        }
      }
    } else {
      applyInitialSelection(records)
    }
  } catch (error) {
    if (seq !== loadSeq) return
    historyLoaded.value = false
    historyError.value = errorMessage(error) || '历史提交加载失败'
  } finally {
    if (seq === loadSeq) loadingHistory.value = false
  }
}

async function initDialog(seq: number) {
  resetForm()
  history.value = []
  loadingHistory.value = true
  historyError.value = ''
  historyLoaded.value = false
  selectionInitialized.value = false
  selectionNotice.value = ''
  submitMode.value = 'incremental'
  baseSubmissionId.value = null
  await loadHistory(seq, false)
}

// 首次挂载即打开（列表页 v-if 快捷入口）与关闭后重开都走同一初始化入口；
// 关闭时递增 loadSeq 丢弃在途历史响应。
watch(
  () => [props.modelValue, props.experiment.id, props.initialBaseId] as const,
  ([open]) => {
    loadSeq += 1
    if (!open) return
    void initDialog(loadSeq)
  },
  { immediate: true },
)

/** 刷新历史/基准状态：保留用户已选基准、文件、凭据与更新凭据勾选，绝不悄悄换版。 */
async function refreshHistory() {
  const seq = ++loadSeq
  await loadHistory(seq, selectionInitialized.value)
}

function selectBase(id: number | null) {
  if (uploading.value) return
  baseSubmissionId.value = id
  selectionNotice.value = ''
  selectionInitialized.value = true
  resetModeForBase()
}

function onBaseSelect(value: unknown) {
  selectBase(typeof value === 'number' ? value : null)
}

function switchSubmitMode(mode: 'full' | 'incremental') {
  if (uploading.value) return
  submitMode.value = mode
  selectionInitialized.value = true
  if (mode === 'full') {
    baseSubmissionId.value = null
    selectionNotice.value = ''
    resetModeForBase()
    return
  }
  if (!historyLoaded.value) {
    baseSubmissionId.value = null
    selectionNotice.value = ''
  } else if (history.value.length === 0) {
    baseSubmissionId.value = null
    selectionNotice.value =
      props.initialBaseId != null
        ? `指定的基准提交 #${props.initialBaseId} 不存在，请刷新或切换为全新提交`
        : ''
  } else {
    const initial = props.initialBaseId ?? null
    const matched = history.value.find((record) => record.id === initial)
    if (initial !== null && matched) {
      baseSubmissionId.value = matched.id
      selectionNotice.value = ''
    } else if (initial === null) {
      baseSubmissionId.value = history.value[0].id
      selectionNotice.value = ''
    } else {
      baseSubmissionId.value = null
      selectionNotice.value = `指定的基准提交 #${initial} 不存在，请刷新或手动选择基准版本`
    }
  }
  resetModeForBase()
}

function onSubmitModeChange(value: string | number | boolean | undefined) {
  switchSubmitMode(value === 'incremental' ? 'incremental' : 'full')
}

function baseOptionLabel(record: SubmissionRecord) {
  const parts = [`#${record.id}`, record.test_status]
  if (record.is_final) parts.push('正式版')
  if (record.base_submission_id !== null) {
    parts.push(`更新：${formatChangedFields(record.changed_fields)}`)
  }
  return parts.join(' · ')
}

function slotReuse(slotKey: string): { filename: string } | null {
  const base = activeBase.value
  if (!base || base.used_eval_mode !== 'OFFLINE') return null
  const previous = base.offline_files?.[slotKey]
  return previous ? { filename: previous.filename } : null
}

function slotLabel(slot: { slot_key: string; filename: string; required: boolean; max_rows: number }) {
  if (!slot.required) return `${slot.filename}（可选） · 最多 ${slot.max_rows} 行`
  const suffix = slotReuse(slot.slot_key) ? '可替换' : '必传'
  return `${slot.filename}（${suffix}） · 最多 ${slot.max_rows} 行`
}

function clearFile(field: 'report' | 'code' | 'watermark') {
  if (uploading.value) return
  form[field] = null
}

function clearOffline(slotKey: string) {
  if (uploading.value) return
  offlineFiles[slotKey] = null
}

const summary = computed(() => {
  const state = evaluation.value
  const base = currentBase.value
  if (!isIncremental.value || !state?.canSubmit || !base || !spec.value) return ''
  let text = `将基于 #${base.id} 生成新版本：替换「${formatChangedFields(state.changedFields)}」`
  const inheritable =
    !state.evalChanged && ['PASSED', 'PARTIAL_PASSED', 'FAILED'].includes(base.test_status)
  if (pureManual.value) {
    text += '；提交后由助教人工批阅'
  } else if (inheritable) {
    text += `；若评测规则与水印未变化，可沿用原客观分（${base.auto_score} 分），最终以提交结果为准`
  } else {
    text += '；提交后请在「我的提交」点击「开始测试」'
  }
  if (base.reviewed_at !== null) {
    text += pureManual.value
      ? '（原版本已批阅，不会替换已批阅正式版与主观分）'
      : '（原版本已批阅，不会替换已批阅正式版与主观分；若新版本跑出更高客观分，最终总评会自动按最高客观分重算）'
  }
  return text
})

function reject(check: FileCheck) {
  if (!check.ok && check.message) ElMessage.error(check.message)
}

function pickFile(field: 'report' | 'code' | 'watermark', event: Event) {
  if (uploading.value) return
  const input = event.target as HTMLInputElement
  const file = input.files?.[0] || null
  form[field] = null
  if (input) input.value = ''
  if (!file) return
  const check =
    field === 'report'
      ? checkReportFile(spec.value, file)
      : field === 'code'
        ? checkCodeFile(spec.value, file)
        : checkWatermarkFile(spec.value, file)
  if (!check.ok) {
    reject(check)
    return
  }
  form[field] = file
}

function pickOffline(slotKey: string, event: Event) {
  if (uploading.value || !spec.value) return
  const input = event.target as HTMLInputElement
  const file = input.files?.[0] || null
  if (input) input.value = ''
  if (!file) {
    offlineFiles[slotKey] = null
    return
  }
  // 合并基准离线文件后校验替换，避免重复扣减旧文件并支持沿用槽位合计。
  const candidates = mergedOfflineCandidates(spec.value, activeBase.value, offlineFiles)
  const check = checkOfflineReplacement(spec.value, candidates, slotKey, file)
  if (!check.ok) {
    reject(check)
    return
  }
  offlineFiles[slotKey] = file
}

function fileSizeHint(file: File | null, maxMB: number) {
  if (!file) return `上限 ${maxMB}MB`
  return `${(file.size / 1024 / 1024).toFixed(2)}MB / 上限 ${maxMB}MB`
}

async function submit() {
  if (uploading.value || !spec.value) return
  const state = evaluation.value
  if (!canSubmit.value || !state) {
    ElMessage.error('请补齐必传文件后再提交')
    return
  }
  const offlineCSV: Record<string, File> = {}
  for (const [slotKey, file] of Object.entries(offlineFiles)) {
    if (file) offlineCSV[slotKey] = file
  }
  const wasIncremental = isIncremental.value
  uploading.value = true
  progress.value = 0
  try {
    const record = await submitExperiment(
      props.experiment.id,
      {
        usedEvalMode: pureManual.value ? 'OFFLINE' : form.mode,
        baseSubmissionId:
          wasIncremental && baseSubmissionId.value !== null ? baseSubmissionId.value : null,
        sendCHAuth: state.sendCHAuth,
        report: form.report,
        code: form.code,
        watermark: form.watermark,
        chDatabase: chCredentials.database,
        chUsername: chCredentials.username,
        chPassword: chCredentials.password,
        offlineCSV: offlineActive.value ? offlineCSV : {},
      },
      (percent) => (progress.value = percent),
    )
    if (record.score_inherited_from_id != null) {
      ElMessage.success(
        `更新成功（提交 #${record.id}），已沿用 #${record.score_inherited_from_id} 的客观分（${record.auto_score} 分），无需重新评测`,
      )
    } else if (
      wasIncremental &&
      !pureManual.value &&
      !state.evalChanged &&
      record.test_status === 'NOT_TESTED'
    ) {
      ElMessage.success(
        `提交成功（提交 #${record.id}），因评测规则或水印变更、或原版本无有效终态，未沿用旧成绩，请在「我的提交」点击「开始测试」`,
      )
    } else {
      ElMessage.success(`提交成功（提交 #${record.id}）`)
    }
    closeDialog(true)
    emit('submitted', record.id)
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    uploading.value = false
  }
}
</script>

<template>
  <el-dialog
    v-model="visible"
    :title="dialogTitle"
    width="760px"
    top="5vh"
    :close-on-click-modal="!uploading"
    :close-on-press-escape="!uploading"
    :show-close="!uploading"
    :before-close="handleBeforeClose"
  >
    <template v-if="spec">
      <el-alert
        v-if="pureManual"
        class="submit-tip"
        type="info"
        :closable="false"
        show-icon
        title="本实验仅需提交实验报告与源码包，由助教人工批阅"
      />
      <el-alert
        v-else
        class="submit-tip"
        type="info"
        :closable="false"
        show-icon
        :title="`自动评测模式：${spec.eval_mode}；报告 ≤ ${spec.report_max_mb}MB，源码包 ≤ ${spec.code_max_mb}MB`"
      />

      <el-alert
        v-if="loadingHistory"
        class="submit-tip"
        type="info"
        :closable="false"
        title="正在加载历史提交…"
      />
      <el-alert
        v-if="historyError"
        class="submit-tip"
        type="error"
        :closable="false"
        :title="`历史提交加载失败：${historyError}`"
      >
        <el-button
          size="small"
          plain
          :loading="loadingHistory"
          :disabled="uploading"
          @click="refreshHistory"
        >
          重试
        </el-button>
      </el-alert>
      <el-alert
        v-if="selectionNotice"
        class="submit-tip"
        type="warning"
        :closable="false"
        :title="selectionNotice"
      />
      <el-alert
        v-if="evaluation?.basePending"
        class="submit-tip"
        type="warning"
        :closable="false"
        :title="`基准提交 #${currentBase?.id} 正在排队或评测中，请等待本次评测完成后再更新`"
      >
        <el-button
          size="small"
          plain
          :loading="loadingHistory"
          :disabled="uploading"
          @click="refreshHistory"
        >
          刷新状态
        </el-button>
      </el-alert>

      <div v-if="showModeSelector" class="mode-switch">
        <el-radio-group
          v-model="submitMode"
          :disabled="loadingHistory || uploading"
          @change="onSubmitModeChange"
        >
          <el-radio-button value="incremental">基于历史版本更新</el-radio-button>
          <el-radio-button value="full">全新提交</el-radio-button>
        </el-radio-group>
        <el-select
          v-if="isIncremental"
          v-model="baseSubmissionId"
          class="base-select"
          placeholder="请选择基准版本"
          :disabled="loadingHistory || uploading"
          @change="onBaseSelect"
        >
          <el-option
            v-for="item in history"
            :key="item.id"
            :value="item.id"
            :label="baseOptionLabel(item)"
            :disabled="isPendingStatus(item.test_status)"
          />
        </el-select>
      </div>

      <el-form label-position="top">
        <el-form-item v-if="!pureManual && supportsOnline && supportsOffline" label="评测模式">
          <el-radio-group v-model="form.mode" :disabled="uploading">
            <el-radio-button value="OFFLINE">离线（上传导出的 CSV）</el-radio-button>
            <el-radio-button value="ONLINE">在线（平台直连容器内 ClickHouse）</el-radio-button>
          </el-radio-group>
        </el-form-item>

        <div class="file-grid">
          <el-form-item
            :label="`实验报告 PDF（上限 ${spec.report_max_mb}MB，${baseHasReport ? '可替换' : '必传'}）`"
          >
            <label class="file-drop" :class="{ disabled: uploading }">
              <input
                type="file"
                accept=".pdf"
                :disabled="uploading"
                @change="pickFile('report', $event)"
              />
              <el-icon><UploadFilled /></el-icon>
              <template v-if="form.report">
                <span>{{ showReplace ? `将替换：${form.report.name}` : form.report.name }}</span>
                <small>{{ fileSizeHint(form.report, spec.report_max_mb) }}</small>
                <el-button
                  v-if="showReplace"
                  size="small"
                  link
                  type="primary"
                  :disabled="uploading"
                  @click.stop.prevent="clearFile('report')"
                >
                  清除
                </el-button>
              </template>
              <template v-else-if="activeBase && baseHasReport">
                <span>沿用：{{ currentBase?.report_filename }}</span>
                <small>点击选择 PDF 替换</small>
              </template>
              <template v-else-if="activeBase">
                <span class="need-upload">需补传（原版本缺失）</span>
                <small>{{ fileSizeHint(null, spec.report_max_mb) }}</small>
              </template>
              <template v-else>
                <span>点击选择 PDF</span>
                <small>{{ fileSizeHint(null, spec.report_max_mb) }}</small>
              </template>
            </label>
          </el-form-item>
          <el-form-item
            :label="`源码包（上限 ${spec.code_max_mb}MB，${baseHasCode ? '可替换' : '必传'}）`"
          >
            <label class="file-drop" :class="{ disabled: uploading }">
              <input
                type="file"
                accept=".zip,.tar.gz,.tgz"
                :disabled="uploading"
                @change="pickFile('code', $event)"
              />
              <el-icon><UploadFilled /></el-icon>
              <template v-if="form.code">
                <span>{{ showReplace ? `将替换：${form.code.name}` : form.code.name }}</span>
                <small>{{ fileSizeHint(form.code, spec.code_max_mb) }}</small>
                <el-button
                  v-if="showReplace"
                  size="small"
                  link
                  type="primary"
                  :disabled="uploading"
                  @click.stop.prevent="clearFile('code')"
                >
                  清除
                </el-button>
              </template>
              <template v-else-if="activeBase && baseHasCode">
                <span>沿用：{{ currentBase?.code_filename }}</span>
                <small>点击选择 .zip / .tar.gz / .tgz 替换</small>
              </template>
              <template v-else-if="activeBase">
                <span class="need-upload">需补传（原版本缺失）</span>
                <small>{{ fileSizeHint(null, spec.code_max_mb) }}</small>
              </template>
              <template v-else>
                <span>点击选择 .zip / .tar.gz / .tgz</span>
                <small>{{ fileSizeHint(null, spec.code_max_mb) }}</small>
              </template>
            </label>
          </el-form-item>
        </div>

        <template v-if="!pureManual">
          <el-form-item
            v-if="spec.requires_watermark"
            :label="`水印文本（UTF-8，上限 ${spec.watermark_max_mb}MB，${baseHasWatermark ? '可替换' : '必传'}）`"
          >
            <label class="file-drop slim" :class="{ disabled: uploading }">
              <input
                type="file"
                accept=".txt"
                :disabled="uploading"
                @change="pickFile('watermark', $event)"
              />
              <el-icon><UploadFilled /></el-icon>
              <template v-if="form.watermark">
                <span>{{ showReplace ? `将替换：${form.watermark.name}` : form.watermark.name }}</span>
                <el-button
                  v-if="showReplace"
                  size="small"
                  link
                  type="primary"
                  :disabled="uploading"
                  @click.stop.prevent="clearFile('watermark')"
                >
                  清除
                </el-button>
              </template>
              <template v-else-if="activeBase && baseHasWatermark">
                <span>沿用 #{{ currentBase?.id }} 水印文件</span>
                <small>点击选择水印 txt 文件替换</small>
              </template>
              <template v-else-if="activeBase">
                <span class="need-upload">需补传（原版本缺失）</span>
              </template>
              <template v-else>
                <span>点击选择水印 txt 文件</span>
              </template>
            </label>
          </el-form-item>

          <template v-if="onlineActive">
            <div v-if="isIncremental && canReuseCHAuth(activeBase)" class="cred-reuse">
              <span>沿用 #{{ activeBase?.id }} 已保存的 ClickHouse 凭据</span>
              <el-checkbox v-model="form.replaceCHAuth" :disabled="uploading">更新凭据</el-checkbox>
            </div>
            <!-- 凭据只保留这一套输入，预检与正式提交共用同一份对象。 -->
            <ChPingButton
              v-if="evaluation?.sendCHAuth"
              :experiment-id="experiment.id"
              :credentials="chCredentials"
              :disabled="uploading"
              @update:credentials="(next) => Object.assign(chCredentials, next)"
            />
          </template>

          <template v-if="offlineActive">
            <el-alert
              v-if="spec.export_script_hint"
              class="submit-tip"
              type="warning"
              :closable="false"
              show-icon
              :title="spec.export_script_hint"
            />
            <el-form-item
              v-for="slot in spec.offline_slots || []"
              :key="slot.slot_key"
              :label="slotLabel(slot)"
            >
              <label class="file-drop slim" :class="{ disabled: uploading }">
                <input
                  type="file"
                  accept=".csv"
                  :disabled="uploading"
                  @change="pickOffline(slot.slot_key, $event)"
                />
                <el-icon><UploadFilled /></el-icon>
                <template v-if="offlineFiles[slot.slot_key]">
                  <span>{{
                    showReplace
                      ? `将替换：${offlineFiles[slot.slot_key]?.name}`
                      : offlineFiles[slot.slot_key]?.name
                  }}</span>
                  <el-button
                    v-if="showReplace"
                    size="small"
                    link
                    type="primary"
                    :disabled="uploading"
                    @click.stop.prevent="clearOffline(slot.slot_key)"
                  >
                    清除
                  </el-button>
                </template>
                <template v-else-if="activeBase && slotReuse(slot.slot_key)">
                  <span>沿用：{{ slotReuse(slot.slot_key)?.filename }}</span>
                  <small>点击选择 CSV 替换</small>
                </template>
                <template v-else-if="activeBase && slot.required">
                  <span class="need-upload">需补传（原版本缺失）</span>
                </template>
                <template v-else>
                  <span>点击选择 CSV</span>
                </template>
              </label>
              <div class="slot-columns">
                需包含列：
                <code v-for="column in slot.columns" :key="column.name">
                  {{ column.name }}:{{ column.type }}{{ column.required ? '*' : '' }}
                </code>
              </div>
            </el-form-item>
          </template>
        </template>
      </el-form>

      <el-alert
        v-if="summary"
        class="submit-tip submit-summary"
        type="info"
        :closable="false"
        :title="summary"
      />
      <el-progress v-if="uploading" :percentage="progress" :stroke-width="8" />
    </template>
    <el-empty v-else description="该实验暂未开放提交" />

    <template #footer>
      <el-button :disabled="uploading" @click="closeDialog()">取消</el-button>
      <el-button
        type="primary"
        :loading="uploading"
        :disabled="!spec || !canSubmit || uploading"
        @click="submit"
      >
        提交作业
      </el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.submit-tip {
  margin-bottom: 12px;
}

.mode-switch {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
  margin-bottom: 12px;
}

.base-select {
  flex: 1;
  min-width: 260px;
}

.file-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}

.file-drop {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 4px;
  width: 100%;
  padding: 18px 12px;
  border: 1.5px dashed var(--line-strong);
  border-radius: 10px;
  background: var(--surface-subtle);
  font-size: 13px;
  color: var(--ink-secondary);
  cursor: pointer;
  transition: border-color 0.16s ease, background-color 0.16s ease;
}

.file-drop.slim {
  padding: 12px;
}

.file-drop:hover {
  border-color: var(--nju-purple);
  background: var(--nju-purple-soft);
}

.file-drop.disabled {
  cursor: not-allowed;
  pointer-events: none;
  opacity: 0.65;
}

.file-drop.disabled:hover {
  border-color: var(--line-strong);
  background: var(--surface-subtle);
}

.file-drop input {
  display: none;
}

.file-drop small {
  font-size: 11.5px;
  color: var(--ink-muted);
}

.need-upload {
  color: #b45309;
  font-weight: 600;
}

.cred-reuse {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 10px;
  margin-bottom: 10px;
  font-size: 12.5px;
  color: var(--ink-secondary);
}

.slot-columns {
  margin-top: 6px;
  font-size: 12px;
  color: var(--ink-muted);
}

.slot-columns code {
  margin-right: 6px;
  padding: 1px 5px;
  border-radius: 4px;
  background: var(--surface-muted);
  font-family: var(--font-mono);
}

.submit-summary {
  margin-top: 4px;
}

@media (max-width: 768px) {
  .file-grid {
    grid-template-columns: 1fr;
  }
}
</style>
