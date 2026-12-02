<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  createAdminGroup,
  deleteAdminGroup,
  importWatermarks,
  listAdminGroups,
  moveMember,
  setGroupLock,
} from '@/api/admin'
import { errorMessage } from '@/api/http'
import type { AdminGroup, StudentCandidate } from '@/api/types'

const groups = ref<AdminGroup[]>([])
const candidates = ref<StudentCandidate[]>([])
const loading = ref(false)
const query = reactive({ keyword: '', locked: 'all' })

const ungrouped = computed(() => candidates.value.filter((item) => item.group_id === null))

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
    ElMessage.error(errorMessage(error))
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
    ElMessage.error(errorMessage(error))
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
    ElMessage.success('调人成功')
    moveVisible.value = false
    await load()
  } catch (error) {
    ElMessage.error(errorMessage(error))
  }
}

async function toggleLock(group: AdminGroup) {
  try {
    await setGroupLock(group.id, !group.locked)
    ElMessage.success(group.locked ? '已解锁' : '已锁定')
    await load()
  } catch (error) {
    ElMessage.error(errorMessage(error))
  }
}

async function removeGroup(group: AdminGroup) {
  try {
    await ElMessageBox.confirm(`确认删除第 ${group.group_no} 组「${group.name}」？仅空组可删除。`, '删除小组')
    await deleteAdminGroup(group.id)
    ElMessage.success('小组已删除')
    await load()
  } catch (error) {
    if (error !== 'cancel') ElMessage.error(errorMessage(error))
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
    ElMessage.success('水印已导入')
    watermarkVisible.value = false
    watermarkFile.value = null
    if (watermarkInput.value) watermarkInput.value.value = ''
    await load()
  } catch (error) {
    ElMessage.error(error instanceof SyntaxError ? 'JSON 格式错误' : errorMessage(error))
  }
}

onMounted(load)
</script>

<template>
  <div>
    <h2>小组管理</h2>
    <div class="toolbar">
      <el-input v-model="query.keyword" placeholder="组号/名称" class="search" clearable @keyup.enter="load" />
      <el-select v-model="query.locked" class="select" @change="load">
        <el-option label="全部" value="all" />
        <el-option label="已锁定" value="locked" />
        <el-option label="未锁定" value="open" />
      </el-select>
      <el-button @click="load">查询</el-button>
      <el-button type="primary" @click="openCreate">强制建组</el-button>
      <el-button @click="openMove">调人</el-button>
      <el-button @click="openWatermark">导入水印</el-button>
    </div>

    <el-table v-loading="loading" :data="groups" border>
      <el-table-column type="expand">
        <template #default="{ row }">
          <div class="expand">
            <el-table :data="row.members" size="small" border>
              <el-table-column prop="student_id" label="学号" width="140" />
              <el-table-column prop="real_name" label="姓名" width="140" />
              <el-table-column prop="username" label="昵称" />
              <el-table-column label="组长" width="80">
                <template #default="scope">{{ scope.row.is_leader ? '是' : '' }}</template>
              </el-table-column>
            </el-table>
            <div class="watermarks">
              <strong>水印：</strong>
              <el-tag v-for="(wm, idx) in row.expected_watermarks" :key="idx" size="small" class="wm">{{ wm }}</el-tag>
              <span v-if="row.expected_watermarks.length === 0" class="muted">未导入</span>
            </div>
          </div>
        </template>
      </el-table-column>
      <el-table-column prop="group_no" label="组号" width="80" />
      <el-table-column prop="name" label="名称" />
      <el-table-column prop="leader_name" label="组长" width="120" />
      <el-table-column label="人数" width="90">
        <template #default="{ row }">{{ row.member_count }} / {{ row.max_members }}</template>
      </el-table-column>
      <el-table-column label="锁定" width="90">
        <template #default="{ row }">
          <el-switch :model-value="row.locked" @change="toggleLock(row)" />
        </template>
      </el-table-column>
      <el-table-column label="操作" width="100">
        <template #default="{ row }">
          <el-button size="small" type="danger" text @click="removeGroup(row)">删除</el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-dialog v-model="createVisible" title="强制建组" width="480px">
      <el-form label-width="90px">
        <el-form-item label="小组名称"><el-input v-model="createForm.name" maxlength="64" /></el-form-item>
        <el-form-item label="初始成员">
          <el-select v-model="createForm.member_ids" multiple filterable placeholder="可留空建空组">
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
        <el-button type="primary" @click="submitCreate">创建</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="moveVisible" title="调整成员" width="480px">
      <el-form label-width="90px">
        <el-form-item label="学生">
          <el-select v-model="moveForm.user_id" filterable placeholder="选择学生">
            <el-option
              v-for="student in candidates"
              :key="student.user_id"
              :label="`${student.real_name}（${student.student_id}${student.group_no ? ` · 第${student.group_no}组` : ''}）`"
              :value="student.user_id"
            />
          </el-select>
        </el-form-item>
        <el-form-item label="目标小组">
          <el-select v-model="moveForm.target" placeholder="选择目标小组或移出">
            <el-option label="移出小组" value="__none__" />
            <el-option
              v-for="group in groups"
              :key="group.id"
              :label="`第${group.group_no}组 ${group.name}`"
              :value="String(group.id)"
            />
          </el-select>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="moveVisible = false">取消</el-button>
        <el-button type="primary" @click="submitMove">提交</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="watermarkVisible" title="导入 Kafka 水印" width="560px">
      <p class="muted">上传 CSV（group_no,watermark）或直接粘贴 JSON 数组；按组覆盖。</p>
      <input ref="watermarkInput" type="file" accept=".csv" @change="pickWatermarkFile" />
      <el-input v-model="watermarkText" type="textarea" :rows="8" class="json" />
      <template #footer>
        <el-button @click="watermarkVisible = false">取消</el-button>
        <el-button type="primary" @click="submitWatermarks">导入</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.toolbar {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 12px;
}
.search {
  width: 200px;
}
.select {
  width: 130px;
}
.expand {
  padding: 12px;
}
.watermarks {
  margin-top: 10px;
}
.wm {
  margin-right: 6px;
}
.muted {
  color: var(--el-text-color-secondary);
  font-size: 13px;
}
.json {
  margin-top: 12px;
}
</style>
