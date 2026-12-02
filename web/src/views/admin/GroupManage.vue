<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Plus, Search, Switch, Upload } from '@element-plus/icons-vue'
import {
  createAdminGroup,
  deleteAdminGroup,
  importWatermarks,
  listAdminGroups,
  moveMember,
  setGroupLock,
} from '@/api/admin'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import type { AdminGroup, StudentCandidate } from '@/api/types'

const groups = ref<AdminGroup[]>([])
const candidates = ref<StudentCandidate[]>([])
const loading = ref(false)
const query = reactive({ keyword: '', locked: 'all' })

const ungrouped = computed(() => candidates.value.filter((item) => item.group_id === null))
const lockedCount = computed(() => groups.value.filter((g) => g.locked).length)

const createVisible = ref(false)
const createForm = reactive({ name: '', member_ids: [] as number[] })
const moveVisible = ref(false)
const moveForm = reactive({ user_id: undefined as number | undefined, target: '' })
const watermarkVisible = ref(false)
const watermarkText = ref('[\n  { "group_no": 1, "watermarks": ["msg1", "msg2"] }\n]')
const watermarkFile = ref<File | null>(null)
const watermarkInput = ref<HTMLInputElement | null>(null)

async function load() {
  loading.value = true
  try {
    const data = await listAdminGroups({
      keyword: query.keyword || undefined,
      locked: query.locked === 'all' ? undefined : query.locked === 'locked',
      include_candidates: true,
    })
    groups.value = data.groups
    candidates.value = data.candidates || []
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

function openCreate() {
  createForm.name = ''
  createForm.member_ids = []
  createVisible.value = true
}

async function submitCreate() {
  try {
    await createAdminGroup(createForm.name, createForm.member_ids)
    ElMessage.success('小组已创建')
    createVisible.value = false
    await load()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  }
}

function openMove() {
  moveForm.user_id = undefined
  moveForm.target = ''
  moveVisible.value = true
}

async function submitMove() {
  if (!moveForm.user_id) {
    ElMessage.error('请选择学生')
    return
  }
  if (!moveForm.target) {
    ElMessage.error('请选择目标小组或移出')
    return
  }
  const target = moveForm.target === '__none__' ? null : Number(moveForm.target)
  try {
    await moveMember(moveForm.user_id, target)
    ElMessage.success('成员调整成功')
    moveVisible.value = false
    await load()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  }
}

async function toggleLock(group: AdminGroup) {
  try {
    await setGroupLock(group.id, !group.locked)
    ElMessage.success(group.locked ? '已解锁小组' : '已锁定小组')
    await load()
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  }
}

async function removeGroup(group: AdminGroup) {
  try {
    await ElMessageBox.confirm(`确认删除第 ${group.group_no} 组「${group.name}」？仅未锁定空组可删除。`, '删除小组', {
      type: 'warning',
    })
    await deleteAdminGroup(group.id)
    ElMessage.success('小组已删除')
    await load()
  } catch (error) {
    if (error !== 'cancel' && !isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  }
}

function pickWatermarkFile(event: Event) {
  const input = event.target as HTMLInputElement
  watermarkFile.value = input.files?.[0] || null
}

function openWatermark() {
  watermarkFile.value = null
  if (watermarkInput.value) watermarkInput.value.value = ''
  watermarkVisible.value = true
}

async function submitWatermarks() {
  try {
    if (watermarkFile.value) {
      await importWatermarks(watermarkFile.value)
    } else {
      const parsed = JSON.parse(watermarkText.value)
      if (!Array.isArray(parsed)) throw new Error('JSON 必须为数组')
      await importWatermarks(parsed)
    }
    ElMessage.success('Kafka 水印已导入')
    watermarkVisible.value = false
    watermarkFile.value = null
    if (watermarkInput.value) watermarkInput.value.value = ''
    await load()
  } catch (error) {
    if (error instanceof SyntaxError) {
      ElMessage.error('JSON 格式错误')
    } else if (!isForbiddenHandled(error)) {
      ElMessage.error(errorMessage(error))
    }
  }
}

onMounted(load)
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <h1 class="page-title">小组管理</h1>
        <p class="page-subtitle">查看全班实验小组与成员明细，支持强制建组、跨组调人、锁定状态控制与 Kafka 水印导入</p>
      </div>
      <div class="page-actions">
        <el-button @click="openWatermark">
          <el-icon><Upload /></el-icon>
          <span>导入水印</span>
        </el-button>
        <el-button @click="openMove">
          <el-icon><Switch /></el-icon>
          <span>调整成员</span>
        </el-button>
        <el-button type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>
          <span>强制建组</span>
        </el-button>
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat-card">
        <div class="stat-label">实验小组数</div>
        <div class="stat-value">{{ groups.length }}</div>
      </div>
      <div class="stat-card">
        <div class="stat-label">已锁定小组</div>
        <div class="stat-value">{{ lockedCount }}</div>
      </div>
      <div class="stat-card">
        <div class="stat-label">未入组学生</div>
        <div class="stat-value">{{ ungrouped.length }}</div>
      </div>
      <div class="stat-card">
        <div class="stat-label">已注册学生</div>
        <div class="stat-value">{{ candidates.length }}</div>
      </div>
    </div>

    <div class="toolbar-bar">
      <div class="toolbar-group">
        <el-input
          v-model="query.keyword"
          placeholder="搜索组号 / 名称"
          class="search"
          clearable
          :prefix-icon="Search"
          @keyup.enter="load"
        />
        <el-select v-model="query.locked" class="select" @change="load">
          <el-option label="全部状态" value="all" />
          <el-option label="已锁定" value="locked" />
          <el-option label="未锁定" value="open" />
        </el-select>
        <el-button @click="load">查询</el-button>
      </div>
    </div>

    <div class="surface-card table-wrap">
      <el-table v-loading="loading" :data="groups">
        <el-table-column type="expand">
          <template #default="{ row }">
            <div class="expand">
              <div class="expand-meta">
                <span>Kafka 消费组：<code class="mono">group_student_{{ String(row.group_no).padStart(2, '0') }}</code></span>
              </div>
              <el-table :data="row.members" size="small" empty-text="空组（暂无成员）">
                <el-table-column prop="student_id" label="学号" width="150">
                  <template #default="scope"><span class="mono">{{ scope.row.student_id }}</span></template>
                </el-table-column>
                <el-table-column prop="real_name" label="真实姓名" width="150" />
                <el-table-column prop="username" label="昵称" />
                <el-table-column label="身份" width="100">
                  <template #default="scope">
                    <el-tag v-if="scope.row.is_leader" size="small" effect="light">组长</el-tag>
                    <span v-else class="muted">成员</span>
                  </template>
                </el-table-column>
              </el-table>
              <div class="watermarks">
                <span class="wm-label">预期 Kafka 水印：</span>
                <el-tag v-for="(wm, idx) in row.expected_watermarks" :key="idx" size="small" effect="plain" class="wm mono">
                  {{ wm }}
                </el-tag>
                <span v-if="row.expected_watermarks.length === 0" class="muted">暂未导入</span>
              </div>
            </div>
          </template>
        </el-table-column>
        <el-table-column label="组号" width="90">
          <template #default="{ row }">
            <span class="mono tabular">#{{ String(row.group_no).padStart(2, '0') }}</span>
          </template>
        </el-table-column>
        <el-table-column prop="name" label="小组名称" min-width="160" />
        <el-table-column prop="leader_name" label="组长" width="130">
          <template #default="{ row }">{{ row.leader_name || '—' }}</template>
        </el-table-column>
        <el-table-column label="人数" width="100">
          <template #default="{ row }">
            <span class="tabular">{{ row.member_count }} / {{ row.max_members }}</span>
          </template>
        </el-table-column>
        <el-table-column label="水印数" width="90">
          <template #default="{ row }">
            <span class="tabular">{{ row.expected_watermarks.length }}</span>
          </template>
        </el-table-column>
        <el-table-column label="锁定" width="90">
          <template #default="{ row }">
            <el-switch :model-value="row.locked" @change="toggleLock(row)" />
          </template>
        </el-table-column>
        <el-table-column label="操作" width="90" align="right">
          <template #default="{ row }">
            <el-button size="small" type="danger" text @click="removeGroup(row)">删除</el-button>
          </template>
        </el-table-column>
      </el-table>
    </div>

    <el-dialog v-model="createVisible" title="强制建组" width="500px">
      <el-form label-position="top">
        <el-form-item label="小组名称">
          <el-input v-model="createForm.name" maxlength="64" placeholder="请输入小组名称" />
        </el-form-item>
        <el-form-item label="初始成员（可留空建空组）">
          <el-select v-model="createForm.member_ids" multiple filterable placeholder="选择未分组学生" style="width: 100%">
            <el-option
              v-for="student in ungrouped"
              :key="student.user_id"
              :label="`${student.real_name}（${student.student_id}）`"
              :value="student.user_id"
            />
          </el-select>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="createVisible = false">取消</el-button>
        <el-button type="primary" @click="submitCreate">创建小组</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="moveVisible" title="调整成员归属" width="500px">
      <p class="dialog-hint">助教/管理员调人可越过小组锁定状态，但目标小组仍受最大人数限制。</p>
      <el-form label-position="top">
        <el-form-item label="选择学生">
          <el-select v-model="moveForm.user_id" filterable placeholder="按姓名或学号检索" style="width: 100%">
            <el-option
              v-for="student in candidates"
              :key="student.user_id"
              :label="`${student.real_name}（${student.student_id}${student.group_no ? ` · 第 ${student.group_no} 组` : ' · 未入组'}）`"
              :value="student.user_id"
            />
          </el-select>
        </el-form-item>
        <el-form-item label="目标小组">
          <el-select v-model="moveForm.target" filterable placeholder="选择目标小组或移出小组" style="width: 100%">
            <el-option label="移出当前小组（置为未分组）" value="__none__" />
            <el-option
              v-for="group in groups"
              :key="group.id"
              :label="`第 ${group.group_no} 组 · ${group.name}（${group.member_count}/${group.max_members}）`"
              :value="String(group.id)"
            />
          </el-select>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="moveVisible = false">取消</el-button>
        <el-button type="primary" @click="submitMove">确认调整</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="watermarkVisible" title="批量导入 Kafka 水印" width="580px">
      <p class="dialog-hint">支持上传 CSV（表头 `group_no,watermark`）或直接粘贴 JSON 数组；将按组号覆盖写入。</p>
      <label class="file-drop">
        <input ref="watermarkInput" type="file" accept=".csv" @change="pickWatermarkFile" />
        <span>{{ watermarkFile ? `已选择 CSV：${watermarkFile.name}` : '点击选择 CSV 文件（可选，不选则读取下方 JSON）' }}</span>
      </label>
      <el-input v-model="watermarkText" type="textarea" :rows="8" class="json mono" />
      <template #footer>
        <el-button @click="watermarkVisible = false">取消</el-button>
        <el-button type="primary" @click="submitWatermarks">开始导入</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.search {
  width: 220px;
}

.select {
  width: 136px;
}

.table-wrap {
  padding: 6px;
}

.expand {
  padding: 14px 20px 16px;
  background: var(--surface-subtle);
}

.expand-meta {
  font-size: 12.5px;
  color: var(--ink-secondary);
  margin-bottom: 10px;
}

.watermarks {
  margin-top: 12px;
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.wm-label {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--ink-secondary);
}

.muted {
  color: var(--ink-muted);
  font-size: 12.5px;
}

.dialog-hint {
  margin: 0 0 14px;
  font-size: 13px;
  color: var(--ink-muted);
}

.file-drop {
  display: block;
  padding: 12px 14px;
  border: 1px dashed var(--line-strong);
  border-radius: 8px;
  background: var(--surface-subtle);
  font-size: 13px;
  color: var(--ink-secondary);
  cursor: pointer;
  margin-bottom: 12px;
}

.file-drop input {
  display: none;
}

.json :deep(textarea) {
  font-family: var(--font-mono);
  font-size: 12.5px;
}
</style>
