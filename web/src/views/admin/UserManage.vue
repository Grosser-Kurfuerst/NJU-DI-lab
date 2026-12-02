<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox, type UploadFile, type UploadInstance } from 'element-plus'
import { Plus, Search, Upload } from '@element-plus/icons-vue'
import {
  changeRole,
  createUser,
  importRoster,
  listRoster,
  listUsers,
  resetPassword,
  type RosterEntry,
} from '@/api/admin'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import type { UserSummary } from '@/api/types'
import { passwordError } from '@/utils/password'

const tab = ref('roster')
const loadingRoster = ref(false)
const loadingUsers = ref(false)

const roster = ref<RosterEntry[]>([])
const rosterTotal = ref(0)
const rosterQuery = reactive({ keyword: '', registered: 'all', page: 1, page_size: 20 })
const importFile = ref<File | null>(null)
const importing = ref(false)
const uploadRef = ref<UploadInstance>()

const users = ref<UserSummary[]>([])
const usersTotal = ref(0)
const userQuery = reactive({ keyword: '', role: '', page: 1, page_size: 20 })

const createVisible = ref(false)
const creating = ref(false)
const createForm = reactive({
  student_id: '',
  real_name: '',
  username: '',
  email: '',
  password: '',
  role: 'STUDENT',
})

const createPasswordBytes = computed(() => new TextEncoder().encode(createForm.password).length)

async function loadRoster(resetPage = false) {
  if (resetPage) rosterQuery.page = 1
  loadingRoster.value = true
  try {
    const page = await listRoster({
      keyword: rosterQuery.keyword || undefined,
      registered: rosterQuery.registered === 'all' ? undefined : rosterQuery.registered,
      page: rosterQuery.page,
      page_size: rosterQuery.page_size,
    })
    roster.value = page.items
    rosterTotal.value = page.total
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loadingRoster.value = false
  }
}

async function loadUsers(resetPage = false) {
  if (resetPage) userQuery.page = 1
  loadingUsers.value = true
  try {
    const page = await listUsers({
      keyword: userQuery.keyword || undefined,
      role: userQuery.role || undefined,
      page: userQuery.page,
      page_size: userQuery.page_size,
    })
    users.value = page.items
    usersTotal.value = page.total
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loadingUsers.value = false
  }
}

function handleFileChange(file: UploadFile) {
  importFile.value = file.raw || null
}

function handleFileRemove() {
  importFile.value = null
}

async function doImport() {
  if (!importFile.value) {
    ElMessage.error('请先选择 .csv 或 .xlsx 名册文件')
    return
  }
  importing.value = true
  try {
    const result = await importRoster(importFile.value)
    ElMessage.success(
      `导入完成：共 ${result.total} 条（新增 ${result.inserted}，更新 ${result.updated}，未变 ${result.unchanged}，同步用户 ${result.synced_users}）`,
    )
    importFile.value = null
    uploadRef.value?.clearFiles()
    await Promise.all([loadRoster(true), loadUsers()])
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    importing.value = false
  }
}

async function submitCreate() {
  const passwordProblem = passwordError(createForm.password)
  if (passwordProblem) {
    ElMessage.error(passwordProblem)
    return
  }
  creating.value = true
  try {
    await createUser(createForm)
    ElMessage.success('用户已创建')
    createVisible.value = false
    Object.assign(createForm, { student_id: '', real_name: '', username: '', email: '', password: '', role: 'STUDENT' })
    await Promise.all([loadRoster(), loadUsers(true)])
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    creating.value = false
  }
}

async function handleRoleChange(user: UserSummary, role: string) {
  try {
    await ElMessageBox.confirm(`确认将 ${user.real_name} 的角色改为 ${role}？该用户所有旧令牌将立即失效。`, '修改角色', {
      type: 'warning',
    })
    await changeRole(user.id, role)
    ElMessage.success('角色已更新')
    await loadUsers()
  } catch (error) {
    if (error !== 'cancel' && !isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
    await loadUsers()
  }
}

async function handleResetPassword(user: UserSummary) {
  try {
    const { value } = await ElMessageBox.prompt(`为 ${user.real_name}（${user.student_id}）设置新密码（8~72 字节）`, '重置密码', {
      inputType: 'password',
      confirmButtonText: '确认重置',
      cancelButtonText: '取消',
    })
    const passwordProblem = passwordError(value)
    if (passwordProblem) {
      ElMessage.error(passwordProblem)
      return
    }
    await resetPassword(user.id, value)
    ElMessage.success('密码已重置，该用户旧令牌已失效')
  } catch (error) {
    if (error !== 'cancel' && !isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  }
}

onMounted(() => {
  void loadRoster()
  void loadUsers()
})
</script>

<template>
  <div>
    <div class="page-header">
      <div>
        <h1 class="page-title">用户与课程名册</h1>
        <p class="page-subtitle">导入课程权威名册（支持 CSV/XLSX 幂等更新与姓名同步），管理全站账号与角色权限</p>
      </div>
      <div class="page-actions">
        <el-button type="primary" @click="createVisible = true">
          <el-icon><Plus /></el-icon>
          <span>手动建号</span>
        </el-button>
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat-card">
        <div class="stat-label">名册检索结果</div>
        <div class="stat-value">{{ rosterTotal }}</div>
      </div>
      <div class="stat-card">
        <div class="stat-label">平台账号总数</div>
        <div class="stat-value">{{ usersTotal }}</div>
      </div>
    </div>

    <div class="surface-card panel">
      <el-tabs v-model="tab">
        <el-tab-pane label="课程名册" name="roster">
          <div class="sub-toolbar">
            <div class="toolbar-group">
              <el-upload
                ref="uploadRef"
                :auto-upload="false"
                :limit="1"
                accept=".csv,.xlsx"
                :on-change="handleFileChange"
                :on-remove="handleFileRemove"
                :show-file-list="true"
                class="upload-inline"
              >
                <el-button plain>
                  <el-icon><Upload /></el-icon>
                  <span>选择 CSV / XLSX</span>
                </el-button>
              </el-upload>
              <el-button type="primary" :loading="importing" :disabled="!importFile" @click="doImport">
                导入名册
              </el-button>
            </div>
            <div class="toolbar-group">
              <el-input
                v-model="rosterQuery.keyword"
                placeholder="搜索学号 / 姓名"
                class="search"
                clearable
                :prefix-icon="Search"
                @keyup.enter="loadRoster(true)"
              />
              <el-select v-model="rosterQuery.registered" class="select" @change="loadRoster(true)">
                <el-option label="全部状态" value="all" />
                <el-option label="已注册" value="yes" />
                <el-option label="未注册" value="no" />
              </el-select>
              <el-button @click="loadRoster(true)">查询</el-button>
            </div>
          </div>

          <el-table v-loading="loadingRoster" :data="roster">
            <el-table-column prop="student_id" label="学号" width="180">
              <template #default="{ row }"><span class="mono">{{ row.student_id }}</span></template>
            </el-table-column>
            <el-table-column prop="real_name" label="真实姓名" width="180" />
            <el-table-column label="注册状态" width="130">
              <template #default="{ row }">
                <el-tag :type="row.registered ? 'success' : 'info'" effect="light" size="small">
                  {{ row.registered ? '已注册' : '未注册' }}
                </el-tag>
              </template>
            </el-table-column>
            <el-table-column label="入册时间" min-width="200">
              <template #default="{ row }">
                <span class="tabular">{{ new Date(row.created_at).toLocaleString('zh-CN', { hour12: false }) }}</span>
              </template>
            </el-table-column>
          </el-table>

          <div class="pager-wrap">
            <el-pagination
              v-model:current-page="rosterQuery.page"
              v-model:page-size="rosterQuery.page_size"
              :total="rosterTotal"
              layout="total, prev, pager, next"
              @current-change="() => loadRoster()"
            />
          </div>
        </el-tab-pane>

        <el-tab-pane label="用户列表" name="users">
          <div class="sub-toolbar">
            <div class="toolbar-group">
              <el-input
                v-model="userQuery.keyword"
                placeholder="搜索学号 / 姓名 / 昵称 / 邮箱"
                class="search-wide"
                clearable
                :prefix-icon="Search"
                @keyup.enter="loadUsers(true)"
              />
              <el-select
                v-model="userQuery.role"
                class="select"
                clearable
                placeholder="全部角色"
                @change="loadUsers(true)"
              >
                <el-option label="STUDENT" value="STUDENT" />
                <el-option label="TA" value="TA" />
                <el-option label="ADMIN" value="ADMIN" />
              </el-select>
              <el-button @click="loadUsers(true)">查询</el-button>
            </div>
          </div>

          <el-table v-loading="loadingUsers" :data="users">
            <el-table-column label="学号 / 姓名" min-width="190">
              <template #default="{ row }">
                <div class="user-cell-name">{{ row.real_name }}</div>
                <div class="user-cell-id mono">{{ row.student_id }}</div>
              </template>
            </el-table-column>
            <el-table-column prop="username" label="昵称" width="140" />
            <el-table-column prop="email" label="邮箱" min-width="180">
              <template #default="{ row }">{{ row.email || '—' }}</template>
            </el-table-column>
            <el-table-column label="角色" width="150">
              <template #default="{ row }">
                <el-select :model-value="row.role" size="small" @change="(role: string) => handleRoleChange(row, role)">
                  <el-option label="STUDENT" value="STUDENT" />
                  <el-option label="TA" value="TA" />
                  <el-option label="ADMIN" value="ADMIN" />
                </el-select>
              </template>
            </el-table-column>
            <el-table-column label="操作" width="120" align="right">
              <template #default="{ row }">
                <el-button size="small" plain @click="handleResetPassword(row)">重置密码</el-button>
              </template>
            </el-table-column>
          </el-table>

          <div class="pager-wrap">
            <el-pagination
              v-model:current-page="userQuery.page"
              v-model:page-size="userQuery.page_size"
              :total="usersTotal"
              layout="total, prev, pager, next"
              @current-change="() => loadUsers()"
            />
          </div>
        </el-tab-pane>
      </el-tabs>
    </div>

    <el-dialog v-model="createVisible" title="手动建号" width="500px">
      <el-form label-position="top">
        <div class="form-row">
          <el-form-item label="学号 / 工号"><el-input v-model="createForm.student_id" /></el-form-item>
          <el-form-item label="真实姓名"><el-input v-model="createForm.real_name" /></el-form-item>
        </div>
        <div class="form-row">
          <el-form-item label="显示昵称"><el-input v-model="createForm.username" /></el-form-item>
          <el-form-item label="角色">
            <el-select v-model="createForm.role" style="width: 100%">
              <el-option label="STUDENT（同步写入名册）" value="STUDENT" />
              <el-option label="TA（助教）" value="TA" />
              <el-option label="ADMIN（管理员）" value="ADMIN" />
            </el-select>
          </el-form-item>
        </div>
        <el-form-item label="邮箱（可选）"><el-input v-model="createForm.email" /></el-form-item>
        <el-form-item label="初始密码">
          <el-input v-model="createForm.password" type="password" show-password placeholder="8~72 UTF-8 字节" />
          <div class="byte-hint" :class="{ over: createPasswordBytes > 72 }">
            UTF-8 长度：<span class="mono tabular">{{ createPasswordBytes }} / 72</span> 字节
          </div>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="createVisible = false">取消</el-button>
        <el-button type="primary" :loading="creating" @click="submitCreate">创建账号</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.panel {
  padding: 18px 22px 22px;
}

.sub-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 16px;
}

.upload-inline {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.upload-inline :deep(.el-upload-list) {
  margin: 0;
}

.search {
  width: 210px;
}

.search-wide {
  width: 260px;
}

.select {
  width: 136px;
}

.user-cell-name {
  font-weight: 600;
  color: var(--ink-primary);
}

.user-cell-id {
  font-size: 12px;
  color: var(--ink-muted);
}

.pager-wrap {
  display: flex;
  justify-content: flex-end;
  margin-top: 16px;
}

.form-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}

.byte-hint {
  margin-top: 4px;
  font-size: 12px;
  color: var(--ink-muted);
}

.byte-hint.over {
  color: var(--el-color-danger);
  font-weight: 600;
}
</style>
