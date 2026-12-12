<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import axios from 'axios'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Plus } from '@element-plus/icons-vue'
import {
  TEST_UNIT_TEMPLATE,
  createTestUnit,
  listTestUnits,
  parseTestUnitPayload,
  updateTestUnit,
} from '@/api/testunit'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import TestUnitEditor from '@/components/TestUnitEditor.vue'
import type { TestUnit } from '@/api/types'

const items = ref<TestUnit[]>([])
const loading = ref(false)
const dialogVisible = ref(false)
const saving = ref(false)
const editingId = ref<number | null>(null)
const description = ref('')
const payloadText = ref('')
let loadSeq = 0

const boundCount = computed(() => items.value.filter((i) => i.bound_experiment_ids.length > 0).length)

async function load() {
  const seq = ++loadSeq
  loading.value = true
  try {
    const data = await listTestUnits()
    if (seq === loadSeq) items.value = data
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

function openCreate() {
  editingId.value = null
  description.value = ''
  payloadText.value = JSON.stringify(TEST_UNIT_TEMPLATE, null, 2)
  dialogVisible.value = true
}

function openEdit(unit: TestUnit) {
  editingId.value = unit.id
  description.value = unit.description
  payloadText.value = JSON.stringify(unit.payload, null, 2)
  dialogVisible.value = true
}

function formatValue(value: number) {
  return Number.isInteger(value) ? String(value) : value.toFixed(2)
}

function conflictMessage(error: unknown): string {
  if (!axios.isAxiosError(error)) return ''
  const details = (error.response?.data as { details?: { conflicting_experiment_ids?: number[] } } | undefined)?.details
  const ids = details?.conflicting_experiment_ids
  if (!ids || ids.length === 0) return ''
  return `规则与已绑定实验（ID：${ids.join('、')}）不兼容，请先解绑实验或对齐满分与评测模式`
}

async function save() {
  if (saving.value) return
  let payload
  try {
    payload = parseTestUnitPayload(payloadText.value)
  } catch (error) {
    ElMessage.error((error as Error).message)
    return
  }
  saving.value = true
  try {
    if (editingId.value === null) {
      await createTestUnit({ description: description.value, payload })
      ElMessage.success('评测规则已创建')
    } else {
      await updateTestUnit(editingId.value, { description: description.value, payload })
      ElMessage.success('评测规则已更新并生成新版本快照')
    }
    dialogVisible.value = false
    await load()
  } catch (error) {
    if (isForbiddenHandled(error)) return
    const conflict = conflictMessage(error)
    if (conflict) {
      ElMessageBox.alert(conflict, '规则与已绑定实验不兼容', { type: 'warning' }).catch(() => undefined)
      return
    }
    ElMessage.error(errorMessage(error))
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <h1 class="page-title">评测规则</h1>
        <p class="page-subtitle">
          维护自动评测规则单元；每次保存都会生成不可变版本快照，已入队的评测始终按当时快照执行
        </p>
      </div>
      <div class="page-actions">
        <el-button type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>
          <span>新建规则</span>
        </el-button>
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat-card">
        <div class="stat-label">规则单元</div>
        <div class="stat-value">{{ items.length }}</div>
      </div>
      <div class="stat-card">
        <div class="stat-label">已绑定实验</div>
        <div class="stat-value">{{ boundCount }}</div>
      </div>
    </div>

    <div class="surface-card table-wrap">
      <el-table v-loading="loading" :data="items">
        <el-table-column label="规则" min-width="260">
          <template #default="{ row }">
            <div class="unit-name">{{ row.description || '（未填写描述）' }}</div>
            <div class="unit-meta mono">
              #{{ row.id }} · v{{ row.version }} · {{ row.payload.expected_tables?.length || 0 }} 张预期表
            </div>
          </template>
        </el-table-column>
        <el-table-column label="规则总分" width="110">
          <template #default="{ row }">
            <span class="tabular">{{ formatValue(row.total_score) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="检查项" width="200">
          <template #default="{ row }">
            <span class="muted">
              水印 {{ formatValue(row.payload.watermark_rule?.score || 0) }} · 在线
              {{ row.payload.online_rules?.length || 0 }} · 离线
              {{ row.payload.offline_slots_and_rules?.rules?.length || 0 }}
            </span>
          </template>
        </el-table-column>
        <el-table-column label="绑定实验" min-width="180">
          <template #default="{ row }">
            <template v-if="row.bound_experiment_ids.length">
              <el-tag v-for="id in row.bound_experiment_ids" :key="id" size="small" effect="light" class="bound-tag">
                实验 #{{ id }}
              </el-tag>
            </template>
            <span v-else class="muted">未绑定</span>
          </template>
        </el-table-column>
        <el-table-column label="最近更新" width="170">
          <template #default="{ row }">
            <span class="tabular">{{ new Date(row.updated_at).toLocaleString('zh-CN', { hour12: false }) }}</span>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="110" align="right">
          <template #default="{ row }">
            <el-button size="small" plain @click="openEdit(row)">编辑规则</el-button>
          </template>
        </el-table-column>
      </el-table>
    </div>

    <el-dialog
      v-model="dialogVisible"
      :title="editingId === null ? '新建评测规则' : `编辑评测规则 #${editingId}`"
      width="900px"
      top="4vh"
    >
      <el-form label-position="top">
        <el-form-item label="规则描述">
          <el-input v-model="description" maxlength="200" placeholder="如：数据集成作业三 · 典型规则" />
        </el-form-item>
        <el-form-item label="规则 JSON">
          <TestUnitEditor v-model="payloadText" :rows="22" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="save">
          {{ editingId === null ? '创建并生成首版快照' : '保存并生成新版本快照' }}
        </el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.table-wrap {
  padding: 6px;
}

.unit-name {
  font-weight: 650;
  color: var(--ink-primary);
}

.unit-meta {
  font-size: 12px;
  color: var(--ink-muted);
}

.muted {
  color: var(--ink-muted);
  font-size: 12.5px;
}

.bound-tag {
  margin-right: 4px;
}
</style>
