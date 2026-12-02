<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  createExperiment,
  deleteExperiment,
  updateExperiment,
  uploadExperimentFile,
  type ExperimentInput,
} from '@/api/admin'
import { getExperiment, listExperiments } from '@/api/experiment'
import { errorMessage } from '@/api/http'
import MarkdownViewer from '@/components/MarkdownViewer.vue'
import type { ExperimentSummary } from '@/api/types'

const items = ref<ExperimentSummary[]>([])
const loading = ref(false)
const dialogVisible = ref(false)
const editingId = ref<number | null>(null)
const preview = ref(false)
const saving = ref(false)
let editSeq = 0
const form = reactive({
  category: '', title: '', description: '', markdown_content: '',
  eval_mode: 'BOTH', auto_max_score: 60, manual_max_score: 40,
  score_cap: undefined as number | undefined,
  deadline: null as Date | null,
  archived: false,
})

const uploadVisible = ref(false)
const uploadTarget = ref<ExperimentSummary | null>(null)
const uploadKind = ref<'pdf' | 'attachment'>('pdf')
const uploadFile = ref<File | null>(null)
const uploadPercent = ref(0)
const fileInput = ref<HTMLInputElement | null>(null)

async function load() {
  loading.value = true
  try {
    items.value = await listExperiments({ include_archived: true })
  } catch (error) {
    ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

function openCreate() {
  editSeq++
  editingId.value = null
  Object.assign(form, {
    category: '', title: '', description: '', markdown_content: '',
    eval_mode: 'BOTH', auto_max_score: 60, manual_max_score: 40,
    score_cap: undefined, deadline: null, archived: false,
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
    ElMessage.error(errorMessage(error))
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
    ElMessage.error(errorMessage(error))
  } finally {
    saving.value = false
  }
}

async function remove(item: ExperimentSummary) {
  try {
    await ElMessageBox.confirm(`确认删除实验「${item.title}」？`, '删除实验')
    await deleteExperiment(item.id)
    ElMessage.success('实验已删除')
    await load()
  } catch (error) {
    if (error !== 'cancel') ElMessage.error(errorMessage(error))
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
    ElMessage.error('请选择文件')
    return
  }
  try {
    await uploadExperimentFile(uploadTarget.value.id, uploadKind.value, uploadFile.value, (percent) => {
      uploadPercent.value = percent
    })
    ElMessage.success('上传完成')
    uploadVisible.value = false
    if (fileInput.value) fileInput.value.value = ''
    await load()
  } catch (error) {
    ElMessage.error(errorMessage(error))
  }
}

onMounted(load)
</script>

<template>
  <div>
    <div class="toolbar">
      <h2>实验管理</h2>
      <el-button type="primary" @click="openCreate">新建实验</el-button>
    </div>

    <el-table v-loading="loading" :data="items" border>
      <el-table-column prop="title" label="标题" />
      <el-table-column prop="category" label="分类" width="130" />
      <el-table-column prop="eval_mode" label="模式" width="100" />
      <el-table-column label="实验文档" width="170">
        <template #default="{ row }">
          <el-tag v-if="row.has_pdf" size="small">PDF</el-tag>
          <el-tag v-if="row.has_attachment" size="small" type="success">附件</el-tag>
        </template>
      </el-table-column>
      <el-table-column label="截止时间" width="180">
        <template #default="{ row }">{{ row.deadline ? new Date(row.deadline).toLocaleString() : '未设置' }}</template>
      </el-table-column>
      <el-table-column label="状态" width="90">
        <template #default="{ row }">
          <el-tag :type="row.archived ? 'info' : 'success'">{{ row.archived ? '归档' : '发布' }}</el-tag>
        </template>
      </el-table-column>
      <el-table-column label="操作" width="330">
        <template #default="{ row }">
          <el-button size="small" @click="openEdit(row)">编辑</el-button>
          <el-button size="small" @click="openUpload(row, 'pdf')">上传 PDF</el-button>
          <el-button size="small" @click="openUpload(row, 'attachment')">上传附件</el-button>
          <el-button size="small" type="danger" text @click="remove(row)">删除</el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-dialog v-model="dialogVisible" :title="editingId === null ? '新建实验' : '编辑实验'" width="760px" top="5vh">
      <el-form label-width="110px">
        <el-form-item label="分类"><el-input v-model="form.category" maxlength="64" /></el-form-item>
        <el-form-item label="标题"><el-input v-model="form.title" maxlength="128" /></el-form-item>
        <el-form-item label="简介"><el-input v-model="form.description" type="textarea" :rows="2" /></el-form-item>
        <el-form-item label="评测模式">
          <el-select v-model="form.eval_mode">
            <el-option label="ONLINE" value="ONLINE" />
            <el-option label="OFFLINE" value="OFFLINE" />
            <el-option label="BOTH" value="BOTH" />
          </el-select>
        </el-form-item>
        <el-form-item label="自动/人工分">
          <div class="scores">
            <el-input-number v-model="form.auto_max_score" :min="0" />
            <el-input-number v-model="form.manual_max_score" :min="0" />
          </div>
        </el-form-item>
        <el-form-item label="分数封顶">
          <el-input-number v-model="form.score_cap" :min="0.01" :step="0.5" placeholder="不封顶" />
        </el-form-item>
        <el-form-item label="截止时间">
          <el-date-picker v-model="form.deadline" type="datetime" placeholder="留空为不设置" />
        </el-form-item>
        <el-form-item v-if="editingId !== null" label="归档">
          <el-switch v-model="form.archived" />
        </el-form-item>
        <el-form-item label="Markdown">
          <div class="md-editor">
            <div class="md-head">
              <el-button size="small" @click="preview = !preview">{{ preview ? '编辑' : '预览' }}</el-button>
            </div>
            <el-input v-if="!preview" v-model="form.markdown_content" type="textarea" :rows="12" />
            <MarkdownViewer v-else :content="form.markdown_content" />
          </div>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="save">保存</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="uploadVisible" :title="uploadKind === 'pdf' ? '上传实验 PDF' : '上传附件'" width="480px">
      <input ref="fileInput" type="file" :accept="uploadKind === 'pdf' ? '.pdf' : '.zip,.tar.gz,.tgz'" @change="pickFile" />
      <el-progress v-if="uploadPercent > 0" :percentage="uploadPercent" class="progress" />
      <template #footer>
        <el-button @click="uploadVisible = false">取消</el-button>
        <el-button type="primary" @click="submitUpload">上传</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.scores {
  display: flex;
  gap: 12px;
}
.md-editor {
  width: 100%;
}
.md-head {
  margin-bottom: 8px;
}
.progress {
  margin-top: 12px;
}
</style>
