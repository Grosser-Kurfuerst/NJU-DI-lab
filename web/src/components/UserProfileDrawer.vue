<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { changePassword, updateProfile } from '@/api/auth'
import { errorMessage } from '@/api/http'
import { passwordError } from '@/utils/password'
import { useAuthStore } from '@/stores/auth'

const props = defineProps<{ modelValue: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [boolean] }>()
const auth = useAuthStore()

const visible = ref(props.modelValue)
watch(() => props.modelValue, (value) => (visible.value = value))
watch(visible, (value) => emit('update:modelValue', value))

const profile = reactive({ username: '', email: '' })
const password = reactive({ old_password: '', new_password: '' })
watch(
  () => auth.user,
  (user) => {
    profile.username = user?.username || ''
    profile.email = user?.email || ''
  },
  { immediate: true },
)

async function saveProfile() {
  try {
    const updated = await updateProfile(profile)
    auth.user = updated
    ElMessage.success('资料已更新')
  } catch (error) {
    ElMessage.error(errorMessage(error))
  }
}

async function savePassword() {
  const passwordProblem = passwordError(password.new_password)
  if (passwordProblem) {
    ElMessage.error(passwordProblem)
    return
  }
  try {
    const result = await changePassword(password.old_password, password.new_password)
    auth.applyToken(result.token)
    password.old_password = ''
    password.new_password = ''
    ElMessage.success('密码已修改，其他设备已下线')
  } catch (error) {
    ElMessage.error(errorMessage(error))
  }
}
</script>

<template>
  <el-drawer v-model="visible" title="个人资料" size="420px">
    <el-descriptions :column="1" border class="info">
      <el-descriptions-item label="学号">{{ auth.user?.student_id }}</el-descriptions-item>
      <el-descriptions-item label="真实姓名">{{ auth.user?.real_name }}</el-descriptions-item>
      <el-descriptions-item label="角色">{{ auth.user?.role }}</el-descriptions-item>
    </el-descriptions>

    <el-form label-width="80px" class="form">
      <el-form-item label="昵称">
        <el-input v-model="profile.username" maxlength="64" />
      </el-form-item>
      <el-form-item label="邮箱">
        <el-input v-model="profile.email" maxlength="128" />
      </el-form-item>
      <el-form-item>
        <el-button type="primary" @click="saveProfile">保存资料</el-button>
      </el-form-item>
    </el-form>

    <el-divider>修改密码</el-divider>
    <el-form label-width="80px" class="form">
      <el-form-item label="原密码">
        <el-input v-model="password.old_password" type="password" show-password />
      </el-form-item>
      <el-form-item label="新密码">
        <el-input v-model="password.new_password" type="password" show-password />
      </el-form-item>
      <el-form-item>
        <el-button type="primary" @click="savePassword">修改密码</el-button>
      </el-form-item>
    </el-form>
  </el-drawer>
</template>

<style scoped>
.info {
  margin-bottom: 20px;
}
.form {
  margin-top: 12px;
}
</style>
