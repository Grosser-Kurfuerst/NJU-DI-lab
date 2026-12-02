<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { ElMessage, ElMessageBox, type UploadFile, type UploadInstance } from 'element-plus'
import {
  changeRole,
  createUser,
  importRoster,
  listRoster,
  listUsers,
  resetPassword,
  type RosterEntry,
} from '@/api/admin'
import { errorMessage } from '@/api/http'
import type { UserSummary } from '@/api/types'
import { passwordError } from '@/utils/password'

const tab = ref('roster')
const loading = ref(false)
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
const createForm = reactive({
  student_id: '', real_name: '', username: '', email: '', password: '', role: 'STUDENT',
})

async function loadRoster() {
  loading.value = true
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
    ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

async function loadUsers() {
  loading.value = true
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
    ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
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
    ElMessage.error('请选择 .csv 或 .xlsx 名册')
    return
  }
  importing.value = true
  try {
    const result = await importRoster(importFile.value)
    ElMessage.success(
      `导入完成：总计 ${result.total}，新增 ${result.inserted}，更新 ${result.updated}，未变 ${result.unchanged}，同步用户 ${result.synced_users}`,
    )
    importFile.value = null
    uploadRef.value?.clearFiles()
    await Promise.all([loadRoster(), loadUsers()])
  } catch (error) {
    ElMessage.error(errorMessage(error))
  } finally {
    importing.value = false
  }
}

async function submitCreate() {
  try {
    await createUser(createForm)
    ElMessage.success('用户已创建')
    createVisible.value = false
    Object.assign(createForm, { student_id: '', real_name: '', username: '', email: '', password: '', role: 'STUDENT' })
    await Promise.all([loadRoster(), loadUsers()])
  } catch (error) {
    ElMessage.error(errorMessage(error))
  }
}

async function handleRoleChange(user: UserSummary, role: string) {
  try {
    await ElMessageBox.confirm(`确认将 ${user.real_name} 的角色改为 ${role}？该用户所有旧令牌将立即失效。`, '修改角色')
    await changeRole(user.id, role)
    ElMessage.success('角色已更新')
    await loadUsers()
  } catch (error) {
    if (error !== 'cancel') ElMessage.error(errorMessage(error))
    await loadUsers()
  }
}

async function handleResetPassword(user: UserSummary) {
  try {
    const { value } = await ElMessageBox.prompt(`为 ${user.real_name} 设置新密码（8~72 字节）`, '重置密码', {
      inputType: 'password',
    })
    const passwordProblem = passwordError(value)
    if (passwordProblem) {
      ElMessage.error(passwordProblem)
      return
    }
    await resetPassword(user.id, value)
    ElMessage.success('密码已重置，旧令牌已失效')
  } catch (error) {
    if (error !== 'cancel') ElMessage.error(errorMessage(error))
  }
}

onMounted(() => {
  void loadRoster()
  void loadUsers()
})
</script>

<template>
  <div>
    <h2>用户管理</h2>
    <el-tabs v-model="tab">
      <el-tab-pane label="课程名册" name="roster">
        <div class="toolbar">
          <el-upload ref="uploadRef" :auto-upload="false" :limit="1" accept=".csv,.xlsx" :on-change="handleFileChange" :on-remove="handleFileRemove" :show-file-list="true">
            <el-button>选择名册文件</el-button>
          </el-upload>
          <el-button type="primary" :loading="importing" @click="doImport">导入名册</el-button>
          <el-input v-model="rosterQuery.keyword" placeholder="学号/姓名" class="search" clearable @keyup.enter="loadRoster" />
          <el-select v-model="rosterQuery.registered" class="select" @change="loadRoster">
            <el-option label="全部" value="all" />
            <el-option label="已注册" value="yes" />
            <el-option label="未注册" value="no" />
          </el-select>
          <el-button @click="loadRoster">查询</el-button>
        </div>
        <el-table v-loading="loading" :data="roster" border>
          <el-table-column prop="student_id" label="学号" width="160" />
          <el-table-column prop="real_name" label="姓名" width="160" />
          <el-table-column label="注册状态" width="120">
            <template #default="{ row }">
              <el-tag :type="row.registered ? 'success' : 'info'">{{ row.registered ? '已注册' : '未注册' }}</el-tag>
            </template>
          </el-table-column>
          <el-table-column prop="created_at" label="加入名册时间" />
        </el-table>
        <el-pagination
          v-model:current-page="rosterQuery.page"
          v-model:page-size="rosterQuery.page_size"
          :total="rosterTotal"
          layout="total, prev, pager, next"
          class="pager"
          @current-change="loadRoster"
        />
      </el-tab-pane>

      <el-tab-pane label="用户列表" name="users">
        <div class="toolbar">
          <el-button type="primary" @click="createVisible = true">手动建号</el-button>
          <el-input v-model="userQuery.keyword" placeholder="学号/姓名/昵称/邮箱" class="search" clearable @keyup.enter="loadUsers" />
          <el-select v-model="userQuery.role" class="select" clearable placeholder="全部角色" @change="loadUsers">
            <el-option label="STUDENT" value="STUDENT" />
            <el-option label="TA" value="TA" />
            <el-option label="ADMIN" value="ADMIN" />
          </el-select>
          <el-button @click="loadUsers">查询</el-button>
        </div>
        <el-table v-loading="loading" :data="users" border>
          <el-table-column prop="student_id" label="学号" width="150" />
          <el-table-column prop="real_name" label="真实姓名" width="130" />
          <el-table-column prop="username" label="昵称" width="130" />
          <el-table-column prop="email" label="邮箱" />
          <el-table-column label="角色" width="150">
            <template #default="{ row }">
              <el-select :model-value="row.role" size="small" @change="(role: string) => handleRoleChange(row, role)">
                <el-option label="STUDENT" value="STUDENT" />
                <el-option label="TA" value="TA" />
                <el-option label="ADMIN" value="ADMIN" />
              </el-select>
            </template>
          </el-table-column>
          <el-table-column label="操作" width="130">
            <template #default="{ row }">
              <el-button size="small" @click="handleResetPassword(row)">重置密码</el-button>
            </template>
          </el-table-column>
        </el-table>
        <el-pagination
          v-model:current-page="userQuery.page"
          v-model:page-size="userQuery.page_size"
          :total="usersTotal"
          layout="total, prev, pager, next"
          class="pager"
          @current-change="loadUsers"
        />
      </el-tab-pane>
    </el-tabs>

    <el-dialog v-model="createVisible" title="手动建号" width="480px">
      <el-form label-width="90px">
        <el-form-item label="学号"><el-input v-model="createForm.student_id" /></el-form-item>
        <el-form-item label="真实姓名"><el-input v-model="createForm.real_name" /></el-form-item>
        <el-form-item label="昵称"><el-input v-model="createForm.username" /></el-form-item>
        <el-form-item label="邮箱"><el-input v-model="createForm.email" /></el-form-item>
        <el-form-item label="密码"><el-input v-model="createForm.password" type="password" show-password /></el-form-item>
        <el-form-item label="角色">
          <el-select v-model="createForm.role">
            <el-option label="STUDENT" value="STUDENT" />
            <el-option label="TA" value="TA" />
            <el-option label="ADMIN" value="ADMIN" />
          </el-select>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="createVisible = false">取消</el-button>
        <el-button type="primary" @click="submitCreate">创建</el-button>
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
  width: 220px;
}
.select {
  width: 140px;
}
.pager {
  margin-top: 12px;
}
</style>
