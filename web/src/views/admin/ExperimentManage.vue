<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useRouter } from 'vue-router'
import { Document, FolderOpened, Plus, Upload } from '@element-plus/icons-vue'
import {
  createExperiment,
  deleteExperiment,
  deleteExperimentFile,
  updateExperiment,
  uploadExperimentFile,
  type ExperimentInput,
} from '@/api/admin'
import { getExperiment, listExperiments } from '@/api/experiment'
import { bindExperimentTestUnit, listTestUnits } from '@/api/testunit'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import MarkdownViewer from '@/components/MarkdownViewer.vue'
import type { ExperimentSummary, TestUnit } from '@/api/types'

const router = useRouter()
const items = ref<ExperimentSummary[]>([])
const loading = ref(false)
const dialogVisible = ref(false)
const editingId = ref<number | null>(null)
const preview = ref(false)
const saving = ref(false)
let editSeq = 0

const form = reactive({
  category: '',
  title: '',
  description: '',
  markdown_content: '',
  eval_mode: 'BOTH',
  auto_max_score: 60,
  manual_max_score: 40,
  score_cap: undefined as number | undefined,
  deadline: null as Date | null,
  archived: false,
})

const uploadVisible = ref(false)
const uploadTarget = ref<ExperimentSummary | null>(null)
const uploadKind = ref<'pdf' | 'attachment'>('pdf')
const uploadFile = ref<File | null>(null)
const uploadPercent = ref(0)
const uploading = ref(false)
const removingFile = ref(false)
const fileInput = ref<HTMLInputElement | null>(null)

const ruleVisible = ref(false)
const ruleTarget = ref<ExperimentSummary | null>(null)
const ruleUnits = ref<TestUnit[]>([])
const ruleLoading = ref(false)
const ruleSaving = ref(false)
const selectedUnitId = ref<number | null | undefined>(null)

const selectedUnit = computed(() => ruleUnits.value.find((unit) => unit.id === selectedUnitId.value) || null)

// 规则总分与评测模式必须与实验一致才能绑定，界面提前给出可绑定提示。
function ruleCompatible(unit: TestUnit): boolean {
  const target = ruleTarget.value
  if (!target) return false
  if (Math.abs(unit.total_score - target.auto_max_score) > 1e-6) return false
  const hasOnline = (unit.payload.online_rules?.length || 0) > 0
  const hasOffline = (unit.payload.offline_slots_and_rules?.rules?.length || 0) > 0
  if (target.eval_mode === 'ONLINE') return hasOnline
  if (target.eval_mode === 'OFFLINE') return hasOffline
  return hasOnline && hasOffline
}

function compatibleHint(unit: TestUnit): string {
  const target = ruleTarget.value
  if (!target) return ''
  if (Math.abs(unit.total_score - target.auto_max_score) > 1e-6) {
    return `规则总分 ${unit.total_score} 与实验满分 ${target.auto_max_score} 不一致，需先调整（可先解绑后修改规则）`
  }
  if (!ruleCompatible(unit)) return `规则未覆盖实验的 ${target.eval_mode} 评测模式`
  return '满分与评测模式均匹配，可直接绑定'
}

async function openRule(item: ExperimentSummary) {
  ruleTarget.value = item
  selectedUnitId.value = item.test_unit_id
  ruleVisible.value = true
  ruleLoading.value = true
  try {
    ruleUnits.value = await listTestUnits()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    ruleLoading.value = false
  }
}

async function saveRule() {
  if (!ruleTarget.value || ruleSaving.value) return
  // el-select 清空后可能置为 undefined，必须显式归一成 null 才会触发后端解绑。
  const unitId = selectedUnitId.value ?? null
  ruleSaving.value = true
  try {
    await bindExperimentTestUnit(ruleTarget.value.id, unitId)
    ElMessage.success(unitId === null ? '已解绑评测规则' : '已绑定评测规则')
    ruleVisible.value = false
    await load()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    ruleSaving.value = false
  }
}

const currentUploadFilename = computed(() => {
  if (!uploadTarget.value) return ''
  return uploadKind.value === 'pdf'
    ? uploadTarget.value.has_pdf
      ? uploadTarget.value.pdf_filename || '已上传 PDF'
      : ''
    : uploadTarget.value.has_attachment
      ? uploadTarget.value.attachment_filename || '已上传附件'
      : ''
})

const publishedCount = computed(() => items.value.filter((i) => !i.archived).length)
const archivedCount = computed(() => items.value.filter((i) => i.archived).length)

async function load() {
  loading.value = true
  try {
    items.value = await listExperiments({ include_archived: true })
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

function openCreate() {
  editSeq++
  editingId.value = null
  Object.assign(form, {
    category: '',
    title: '',
    description: '',
    markdown_content: '',
    eval_mode: 'BOTH',
    auto_max_score: 60,
    manual_max_score: 40,
    score_cap: undefined,
    deadline: null,
    archived: false,
  })
  preview.value = false
  dialogVisible.value = true
}

async function openEdit(item: ExperimentSummary) {
  const seq = ++editSeq
  try {
    const detail = await getExperiment(item.id)
    if (seq !== editSeq) return
    editingId.value = item.id
    Object.assign(form, {
      category: detail.category,
      title: detail.title,
      description: detail.description,
      markdown_content: detail.markdown_content,
      eval_mode: detail.eval_mode,
      auto_max_score: detail.auto_max_score,
      manual_max_score: detail.manual_max_score,
      score_cap: detail.score_cap ?? undefined,
      deadline: detail.deadline ? new Date(detail.deadline) : null,
      archived: detail.archived,
    })
    preview.value = false
    dialogVisible.value = true
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  }
}

function buildInput(): ExperimentInput {
  return {
    category: form.category,
    title: form.title,
    description: form.description,
    markdown_content: form.markdown_content,
    eval_mode: form.eval_mode,
    auto_max_score: form.auto_max_score,
    manual_max_score: form.manual_max_score,
    score_cap: form.score_cap ?? null,
    deadline: form.deadline ? form.deadline.toISOString() : null,
    archived: form.archived,
  }
}

async function save() {
  if (saving.value) return
  saving.value = true
  try {
    if (editingId.value === null) {
      await createExperiment(buildInput())
      ElMessage.success('实验已创建')
    } else {
      await updateExperiment(editingId.value, buildInput())
      ElMessage.success('实验已更新')
    }
    dialogVisible.value = false
    await load()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    saving.value = false
  }
}

async function remove(item: ExperimentSummary) {
  try {
    await ElMessageBox.confirm(`确认永久删除实验「${item.title}」及其全部文件？`, '删除实验', { type: 'warning' })
    await deleteExperiment(item.id)
    ElMessage.success('实验已删除')
    await load()
  } catch (error) {
    if (error !== 'cancel' && !isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  }
}

function openUpload(item: ExperimentSummary, kind: 'pdf' | 'attachment') {
  uploadTarget.value = item
  uploadKind.value = kind
  uploadFile.value = null
  uploadPercent.value = 0
  if (fileInput.value) fileInput.value.value = ''
  uploadVisible.value = true
}

function pickFile(event: Event) {
  const input = event.target as HTMLInputElement
  uploadFile.value = input.files?.[0] || null
}

async function submitUpload() {
  if (!uploadTarget.value || !uploadFile.value) {
    ElMessage.error('请选择要上传的文件')
    return
  }
  uploading.value = true
  try {
    await uploadExperimentFile(uploadTarget.value.id, uploadKind.value, uploadFile.value, (percent) => {
      uploadPercent.value = percent
    })
    ElMessage.success('上传完成')
    uploadVisible.value = false
    if (fileInput.value) fileInput.value.value = ''
    await load()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    uploading.value = false
  }
}

async function removeUploadedFile() {
  if (!uploadTarget.value) return
  const label = uploadKind.value === 'pdf' ? 'PDF 文档' : '附件压缩包'
  try {
    await ElMessageBox.confirm(`确认移除实验「${uploadTarget.value.title}」当前的${label}？`, `移除${label}`, {
      type: 'warning',
    })
  } catch {
    return
  }
  removingFile.value = true
  try {
    await deleteExperimentFile(uploadTarget.value.id, uploadKind.value)
    ElMessage.success(`已移除${label}`)
    uploadVisible.value = false
    await load()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    removingFile.value = false
  }
}

onMounted(load)
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <h1 class="page-title">实验管理</h1>
        <p class="page-subtitle">发布和编辑实验，上传或替换 PDF 指导书和附件。</p>
      </div>
      <div class="page-actions">
        <el-button type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>
          <span>新建实验</span>
        </el-button>
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat-card">
        <div class="stat-label">实验总数</div>
        <div class="stat-value">{{ items.length }}</div>
      </div>
      <div class="stat-card">
        <div class="stat-label">已发布</div>
        <div class="stat-value">{{ publishedCount }}</div>
      </div>
      <div class="stat-card">
        <div class="stat-label">已归档</div>
        <div class="stat-value">{{ archivedCount }}</div>
      </div>
    </div>

    <div class="surface-card table-wrap">
      <el-table v-loading="loading" :data="items">
        <el-table-column label="实验" min-width="220">
          <template #default="{ row }">
            <div class="exp-name">{{ row.title }}</div>
            <div class="exp-cat">{{ row.category }} · {{ row.eval_mode }}</div>
          </template>
        </el-table-column>
        <el-table-column label="分值设置" width="160">
          <template #default="{ row }">
            <span class="tabular">{{ row.auto_max_score }} + {{ row.manual_max_score }}</span>
            <span v-if="row.score_cap" class="cap tabular">（顶 {{ row.score_cap }}）</span>
          </template>
        </el-table-column>
        <el-table-column label="文档与附件" min-width="200">
          <template #default="{ row }">
            <div class="files-cell">
              <span v-if="row.has_pdf" class="file-pill" :title="row.pdf_filename">
                <el-icon><Document /></el-icon>{{ row.pdf_filename || 'PDF' }}
              </span>
              <span v-if="row.has_attachment" class="file-pill zip" :title="row.attachment_filename">
                <el-icon><FolderOpened /></el-icon>{{ row.attachment_filename || '附件' }}
              </span>
              <span v-if="!row.has_pdf && !row.has_attachment" class="muted">仅 Markdown</span>
            </div>
          </template>
        </el-table-column>
        <el-table-column label="截止时间" width="180">
          <template #default="{ row }">
            <span class="tabular">{{ row.deadline ? new Date(row.deadline).toLocaleString('zh-CN', { hour12: false }) : '未设置' }}</span>
          </template>
        </el-table-column>
        <el-table-column label="评测规则" width="150">
          <template #default="{ row }">
            <el-tag v-if="row.test_unit_id" size="small" effect="light" type="info">
              规则 #{{ row.test_unit_id }}
            </el-tag>
            <span v-else class="muted">未绑定</span>
          </template>
        </el-table-column>
        <el-table-column label="状态" width="90">
          <template #default="{ row }">
            <el-tag :type="row.archived ? 'info' : 'success'" effect="light" size="small">
              {{ row.archived ? '归档' : '发布' }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="400" align="right">
          <template #default="{ row }">
            <div class="row-actions">
              <el-button
                size="small"
                type="primary"
                plain
                @click="router.push(`/admin/experiments/${row.id}/submissions`)"
              >
                批阅与成绩
              </el-button>
              <el-button size="small" plain @click="openEdit(row)">编辑</el-button>
              <el-button size="small" plain @click="openRule(row)">绑定规则</el-button>
              <el-button size="small" plain @click="openUpload(row, 'pdf')">PDF</el-button>
              <el-button size="small" plain @click="openUpload(row, 'attachment')">附件</el-button>
              <el-button size="small" type="danger" text @click="remove(row)">删除</el-button>
            </div>
          </template>
        </el-table-column>
      </el-table>
    </div>

    <el-dialog v-model="dialogVisible" :title="editingId === null ? '新建实验' : '编辑实验'" width="820px" top="4vh">
      <el-form label-position="top">
        <div class="form-row">
          <el-form-item label="阶段 / 分类">
            <el-input v-model="form.category" maxlength="64" placeholder="如：第一阶段 · 批处理集成" />
          </el-form-item>
          <el-form-item label="实验标题">
            <el-input v-model="form.title" maxlength="128" placeholder="如：数据集成作业三" />
          </el-form-item>
        </div>

        <el-form-item label="简介摘要">
          <el-input v-model="form.description" type="textarea" :rows="2" placeholder="展示在实验大厅卡片上的简短介绍" />
        </el-form-item>

        <div class="form-row-4">
          <el-form-item label="评测模式">
            <el-select v-model="form.eval_mode" style="width: 100%">
              <el-option label="BOTH（在线/离线）" value="BOTH" />
              <el-option label="ONLINE（在线）" value="ONLINE" />
              <el-option label="OFFLINE（离线）" value="OFFLINE" />
            </el-select>
          </el-form-item>
          <el-form-item label="自动评测满分">
            <el-input-number v-model="form.auto_max_score" :min="0" :max="9999.99" style="width: 100%" />
          </el-form-item>
          <el-form-item label="人工批阅满分">
            <el-input-number v-model="form.manual_max_score" :min="0" :max="9999.99" style="width: 100%" />
          </el-form-item>
          <el-form-item label="分数封顶（可选）">
            <el-input-number
              v-model="form.score_cap"
              :min="0.01"
              :max="9999.99"
              :step="0.5"
              placeholder="不封顶"
              style="width: 100%"
            />
          </el-form-item>
        </div>

        <div class="form-row">
          <el-form-item label="截止时间（留空清除）">
            <el-date-picker v-model="form.deadline" type="datetime" placeholder="选择截止时间" style="width: 100%" />
          </el-form-item>
          <el-form-item v-if="editingId !== null" label="归档状态">
            <div class="archive-switch">
              <el-switch v-model="form.archived" />
              <span class="muted">{{ form.archived ? '已归档（对学生四条读路径隐藏）' : '正常发布（对全班学生可见）' }}</span>
            </div>
          </el-form-item>
        </div>

        <el-form-item label="Markdown 实验指导正文">
          <div class="md-editor">
            <div class="md-head">
              <span class="muted">支持代码块语法高亮与自动 DOMPurify 安全清洗</span>
              <el-button size="small" @click="preview = !preview">{{ preview ? '返回编辑' : '安全预览' }}</el-button>
            </div>
            <el-input
              v-if="!preview"
              v-model="form.markdown_content"
              type="textarea"
              :rows="12"
              class="mono-input"
              placeholder="# 实验目标&#10;&#10;在此编写 Markdown 指导文档…"
            />
            <div v-else class="md-preview">
              <MarkdownViewer :content="form.markdown_content" />
            </div>
          </div>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="save">保存实验</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="ruleVisible" title="绑定评测规则" width="640px">
      <p class="dialog-hint">
        目标实验：<strong>{{ ruleTarget?.title }}</strong>（{{ ruleTarget?.eval_mode }}，自动评测满分
        {{ ruleTarget?.auto_max_score }}）
      </p>
      <el-select v-model="selectedUnitId" clearable filterable placeholder="未绑定（纯人工或暂不评测）" style="width: 100%">
        <el-option v-for="unit in ruleUnits" :key="unit.id" :value="unit.id" :label="`#${unit.id} · ${unit.description || '未命名规则'} · v${unit.version} · 总分 ${unit.total_score}`">
          <div class="rule-option">
            <span class="rule-option-title">#{{ unit.id }} · {{ unit.description || '未命名规则' }}</span>
            <span class="rule-option-meta">
              v{{ unit.version }} · 总分 {{ unit.total_score }} ·
              {{ ruleCompatible(unit) ? '可绑定' : '不兼容' }}
            </span>
          </div>
        </el-option>
      </el-select>
      <div v-if="selectedUnit" class="rule-hint" :class="{ warn: !ruleCompatible(selectedUnit) }">
        {{ compatibleHint(selectedUnit) }}
      </div>
      <p v-else class="rule-hint">清空选择即解除绑定，可用于纯人工批阅实验或暂不开放提交。</p>
      <template #footer>
        <el-button @click="ruleVisible = false">取消</el-button>
        <el-button type="primary" :loading="ruleSaving" @click="saveRule">保存绑定</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="uploadVisible" :title="uploadKind === 'pdf' ? '管理实验 PDF 文档' : '管理实验附件压缩包'" width="500px">
      <p class="dialog-hint">
        目标实验：<strong>{{ uploadTarget?.title }}</strong>（{{
          uploadKind === 'pdf' ? '仅支持真实 %PDF- 魔数，上限 50MB' : '仅支持 .zip / .tar.gz / .tgz，上限 200MB'
        }}）
      </p>
      <div v-if="currentUploadFilename" class="current-file-bar">
        <div class="current-file-meta">
          <span class="muted">当前已绑定</span>
          <span class="current-file-name mono" :title="currentUploadFilename">{{ currentUploadFilename }}</span>
        </div>
        <el-button size="small" type="danger" plain :loading="removingFile" @click="removeUploadedFile">
          移除当前{{ uploadKind === 'pdf' ? ' PDF' : '附件' }}
        </el-button>
      </div>
      <label class="file-drop">
        <input
          ref="fileInput"
          type="file"
          :accept="uploadKind === 'pdf' ? '.pdf' : '.zip,.tar.gz,.tgz'"
          @change="pickFile"
        />
        <el-icon class="drop-icon"><Upload /></el-icon>
        <span>{{ uploadFile ? uploadFile.name : currentUploadFilename ? '点击选择新文件以覆盖替换' : '点击选择本地文件' }}</span>
      </label>
      <el-progress v-if="uploadPercent > 0" :percentage="uploadPercent" class="progress" />
      <template #footer>
        <el-button @click="uploadVisible = false">取消</el-button>
        <el-button type="primary" :loading="uploading" @click="submitUpload">开始上传</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.table-wrap {
  padding: 6px;
}

.row-actions {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  align-items: center;
  gap: 6px;
}

.row-actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.exp-name {
  font-weight: 650;
  color: var(--ink-primary);
}

.exp-cat {
  font-size: 12px;
  color: var(--ink-muted);
}

.cap {
  font-size: 12px;
  color: var(--ink-muted);
}

.files-cell {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.file-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border-radius: 6px;
  font-size: 12px;
  background: var(--surface-muted);
  color: var(--ink-secondary);
  max-width: 180px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.file-pill.zip {
  background: #ecfdf5;
  color: #047857;
}

.muted {
  color: var(--ink-muted);
  font-size: 12.5px;
}

.form-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}

.form-row-4 {
  display: grid;
  grid-template-columns: 1.2fr 1fr 1fr 1fr;
  gap: 12px;
}

.archive-switch {
  display: flex;
  align-items: center;
  gap: 10px;
  height: 32px;
}

.md-editor {
  width: 100%;
}

.md-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;
}

.mono-input :deep(textarea) {
  font-family: var(--font-mono);
  font-size: 13px;
}

.md-preview {
  border: 1px solid var(--line-subtle);
  border-radius: 8px;
  padding: 16px 20px;
  min-height: 220px;
  max-height: 400px;
  overflow-y: auto;
  background: #ffffff;
}

.rule-option {
  display: flex;
  flex-direction: column;
  line-height: 1.4;
}

.rule-option-title {
  font-size: 13px;
  color: var(--ink-primary);
}

.rule-option-meta {
  font-size: 11.5px;
  color: var(--ink-muted);
}

.rule-hint {
  margin: 12px 0 0;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--surface-subtle);
  font-size: 12.5px;
  color: var(--ink-secondary);
}

.rule-hint.warn {
  background: #fffbeb;
  color: #b45309;
}

.dialog-hint {
  margin: 0 0 14px;
  font-size: 13px;
  color: var(--ink-secondary);
}

.current-file-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 12px;
  margin-bottom: 12px;
  border-radius: 8px;
  background: var(--surface-subtle);
  border: 1px solid var(--line-subtle);
}

.current-file-meta {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.current-file-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--ink-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.file-drop {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 28px 16px;
  border: 1.5px dashed var(--line-strong);
  border-radius: 10px;
  background: var(--surface-subtle);
  font-size: 13.5px;
  color: var(--ink-secondary);
  cursor: pointer;
  transition: border-color 0.16s ease, background-color 0.16s ease;
}

.file-drop:hover {
  border-color: var(--nju-purple);
  background: var(--nju-purple-soft);
}

.file-drop input {
  display: none;
}

.drop-icon {
  font-size: 24px;
  color: var(--nju-purple);
}

.progress {
  margin-top: 14px;
}
</style>
