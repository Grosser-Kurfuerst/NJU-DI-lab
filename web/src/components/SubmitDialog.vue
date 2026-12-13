<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { UploadFilled } from '@element-plus/icons-vue'
import { submitExperiment } from '@/api/submission'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import ChPingButton from '@/components/ChPingButton.vue'
import {
  checkCodeFile,
  checkOfflineFile,
  checkReportFile,
  checkWatermarkFile,
  type FileCheck,
} from '@/utils/submissionUpload'
import type { ClickHouseCredentials, ExperimentDetail, SubmissionSpec } from '@/api/types'

const props = defineProps<{ modelValue: boolean; experiment: ExperimentDetail }>()
const emit = defineEmits<{ 'update:modelValue': [boolean]; submitted: [number] }>()

const visible = computed({
  get: () => props.modelValue,
  set: (value) => emit('update:modelValue', value),
})

const spec = computed<SubmissionSpec | null>(() => props.experiment.submission_spec)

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
})

const offlineFiles = reactive<Record<string, File | null>>({})
const uploading = ref(false)
const progress = ref(0)

watch(
  () => props.modelValue,
  (open) => {
    if (!open) return
    form.mode = supportsOffline.value ? 'OFFLINE' : 'ONLINE'
    form.report = null
    form.code = null
    form.watermark = null
    chCredentials.database = 'default'
    chCredentials.username = 'default'
    chCredentials.password = ''
    progress.value = 0
    for (const slot of spec.value?.offline_slots ?? []) {
      offlineFiles[slot.slot_key] = null
    }
  },
)

const onlineActive = computed(() => form.mode === 'ONLINE' && supportsOnline.value)
const offlineActive = computed(() => form.mode === 'OFFLINE' && supportsOffline.value)

const canSubmit = computed(() => {
  if (!form.report || !form.code) return false
  if (spec.value?.requires_watermark && !form.watermark) return false
  if (onlineActive.value && (!chCredentials.database.trim() || !chCredentials.username.trim())) return false
  if (offlineActive.value) {
    for (const slot of spec.value?.offline_slots ?? []) {
      if (slot.required && !offlineFiles[slot.slot_key]) return false
    }
  }
  return true
})

function reject(check: FileCheck) {
  if (!check.ok && check.message) ElMessage.error(check.message)
}

function pickFile(field: 'report' | 'code' | 'watermark', event: Event) {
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

function offlineTotalBytes() {
  return Object.values(offlineFiles).reduce((sum, file) => sum + (file?.size ?? 0), 0)
}

function pickOffline(slotKey: string, event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0] || null
  if (input) input.value = ''
  const previous = offlineFiles[slotKey]
  offlineFiles[slotKey] = null
  if (!file) return
  const totalWithoutPrevious = offlineTotalBytes() - (previous?.size ?? 0)
  const check = checkOfflineFile(spec.value, file, totalWithoutPrevious)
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
  if (!canSubmit.value) {
    ElMessage.error('请补齐必传文件后再提交')
    return
  }
  const offlineCSV: Record<string, File> = {}
  for (const [slotKey, file] of Object.entries(offlineFiles)) {
    if (file) offlineCSV[slotKey] = file
  }
  uploading.value = true
  progress.value = 0
  try {
    const record = await submitExperiment(
      props.experiment.id,
      {
        usedEvalMode: pureManual.value ? 'OFFLINE' : form.mode,
        report: form.report!,
        code: form.code!,
        watermark: form.watermark,
        chDatabase: chCredentials.database,
        chUsername: chCredentials.username,
        chPassword: chCredentials.password,
        offlineCSV: offlineActive.value ? offlineCSV : {},
      },
      (percent) => (progress.value = percent),
    )
    ElMessage.success(`提交成功（提交 #${record.id}）`)
    visible.value = false
    emit('submitted', record.id)
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    uploading.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" title="提交作业" width="760px" top="5vh">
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

      <el-form label-position="top">
        <el-form-item v-if="!pureManual && supportsOnline && supportsOffline" label="评测模式">
          <el-radio-group v-model="form.mode">
            <el-radio-button value="OFFLINE">离线（上传导出的 CSV）</el-radio-button>
            <el-radio-button value="ONLINE">在线（平台直连容器内 ClickHouse）</el-radio-button>
          </el-radio-group>
        </el-form-item>

        <div class="file-grid">
          <el-form-item :label="`实验报告 PDF（上限 ${spec.report_max_mb}MB，必传）`">
            <label class="file-drop">
              <input type="file" accept=".pdf" @change="pickFile('report', $event)" />
              <el-icon><UploadFilled /></el-icon>
              <span>{{ form.report ? form.report.name : '点击选择 PDF' }}</span>
              <small>{{ fileSizeHint(form.report, spec.report_max_mb) }}</small>
            </label>
          </el-form-item>
          <el-form-item :label="`源码包（上限 ${spec.code_max_mb}MB，必传）`">
            <label class="file-drop">
              <input type="file" accept=".zip,.tar.gz,.tgz" @change="pickFile('code', $event)" />
              <el-icon><UploadFilled /></el-icon>
              <span>{{ form.code ? form.code.name : '点击选择 .zip / .tar.gz / .tgz' }}</span>
              <small>{{ fileSizeHint(form.code, spec.code_max_mb) }}</small>
            </label>
          </el-form-item>
        </div>

        <template v-if="!pureManual">
          <el-form-item v-if="spec.requires_watermark" :label="`水印文本（UTF-8，上限 ${spec.watermark_max_mb}MB，必传）`">
            <label class="file-drop slim">
              <input type="file" accept=".txt" @change="pickFile('watermark', $event)" />
              <el-icon><UploadFilled /></el-icon>
              <span>{{ form.watermark ? form.watermark.name : '点击选择水印 txt 文件' }}</span>
            </label>
          </el-form-item>

          <template v-if="onlineActive">
            <!-- 凭据只保留这一套输入，预检与正式提交共用同一份对象。 -->
            <ChPingButton
              :experiment-id="experiment.id"
              :credentials="chCredentials"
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
              :label="`${slot.filename}${slot.required ? '（必传）' : '（可选）'} · 最多 ${slot.max_rows} 行`"
            >
              <label class="file-drop slim">
                <input type="file" accept=".csv" @change="pickOffline(slot.slot_key, $event)" />
                <el-icon><UploadFilled /></el-icon>
                <span>{{ offlineFiles[slot.slot_key]?.name || '点击选择 CSV' }}</span>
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

      <el-progress v-if="uploading" :percentage="progress" :stroke-width="8" />
    </template>
    <el-empty v-else description="该实验暂未开放提交" />

    <template #footer>
      <el-button @click="visible = false">取消</el-button>
      <el-button type="primary" :loading="uploading" :disabled="!spec || !canSubmit" @click="submit">
        提交作业
      </el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.submit-tip {
  margin-bottom: 12px;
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

.file-drop input {
  display: none;
}

.file-drop small {
  font-size: 11.5px;
  color: var(--ink-muted);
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

@media (max-width: 768px) {
  .file-grid {
    grid-template-columns: 1fr;
  }
}
</style>
