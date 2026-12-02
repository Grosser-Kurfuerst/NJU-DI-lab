<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { changePassword, updateProfile } from '@/api/auth'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { passwordError } from '@/utils/password'
import { useAuthStore } from '@/stores/auth'

const props = defineProps<{ modelValue: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [boolean] }>()
const auth = useAuthStore()

const visible = ref(props.modelValue)
watch(() => props.modelValue, (value) => (visible.value = value))
watch(visible, (value) => emit('update:modelValue', value))

const savingProfile = ref(false)
const savingPassword = ref(false)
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

const newPasswordBytes = computed(() => new TextEncoder().encode(password.new_password).length)
const roleText = computed(() => {
  switch (auth.user?.role) {
    case 'ADMIN':
      return '管理员'
    case 'TA':
      return '助教'
    default:
      return '学生'
  }
})

async function saveProfile() {
  if (!profile.username.trim()) {
    ElMessage.error('昵称不能为空')
    return
  }
  savingProfile.value = true
  try {
    const updated = await updateProfile(profile)
    auth.user = updated
    ElMessage.success('个人资料已更新')
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    savingProfile.value = false
  }
}

async function savePassword() {
  const passwordProblem = passwordError(password.new_password)
  if (passwordProblem) {
    ElMessage.error(passwordProblem)
    return
  }
  savingPassword.value = true
  try {
    const result = await changePassword(password.old_password, password.new_password)
    auth.applyToken(result.token)
    password.old_password = ''
    password.new_password = ''
    ElMessage.success('密码已修改，本设备已自动续期，其他设备已下线')
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    savingPassword.value = false
  }
}
</script>

<template>
  <el-drawer v-model="visible" title="个人资料与安全" size="430px">
    <div class="identity-card">
      <div class="identity-avatar">{{ (auth.user?.real_name || 'U').slice(0, 1).toUpperCase() }}</div>
      <div class="identity-info">
        <div class="identity-top">
          <span class="identity-name">{{ auth.user?.real_name }}</span>
          <el-tag size="small" effect="light">{{ roleText }}</el-tag>
        </div>
        <div class="identity-sub mono">学号 / 工号：{{ auth.user?.student_id }}</div>
        <div class="identity-note">学号与真实姓名绑定自课程名册，仅支持只读查看</div>
      </div>
    </div>

    <div class="section">
      <h4 class="section-title">基本资料</h4>
      <el-form label-position="top">
        <el-form-item label="显示昵称">
          <el-input v-model="profile.username" maxlength="64" placeholder="用于页面展示" />
        </el-form-item>
        <el-form-item label="联系邮箱">
          <el-input v-model="profile.email" maxlength="128" placeholder="可选，如 xxx@smail.nju.edu.cn" />
        </el-form-item>
        <el-button type="primary" :loading="savingProfile" @click="saveProfile">保存资料</el-button>
      </el-form>
    </div>

    <el-divider />

    <div class="section">
      <h4 class="section-title">修改登录密码</h4>
      <p class="section-hint">修改后当前会话自动切换新令牌，其他已登录设备将立即失效。</p>
      <el-form label-position="top">
        <el-form-item label="当前密码">
          <el-input v-model="password.old_password" type="password" show-password autocomplete="current-password" />
        </el-form-item>
        <el-form-item label="新密码">
          <el-input
            v-model="password.new_password"
            type="password"
            show-password
            autocomplete="new-password"
            placeholder="至少 8 个字符，UTF-8 编码不超过 72 字节"
          />
          <div class="byte-meter" :class="{ over: newPasswordBytes > 72 }">
            UTF-8 长度：<span class="mono tabular">{{ newPasswordBytes }} / 72</span> 字节
          </div>
        </el-form-item>
        <el-button type="primary" :loading="savingPassword" @click="savePassword">更新密码</el-button>
      </el-form>
    </div>
  </el-drawer>
</template>

<style scoped>
.identity-card {
  display: flex;
  align-items: center;
  gap: 14px;
  padding: 16px;
  border-radius: var(--radius-md);
  background: var(--surface-subtle);
  border: 1px solid var(--line-subtle);
  margin-bottom: 22px;
}

.identity-avatar {
  width: 48px;
  height: 48px;
  border-radius: 12px;
  background: linear-gradient(135deg, var(--nju-purple), #82349e);
  color: #fff;
  font-size: 20px;
  font-weight: 700;
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.identity-info {
  min-width: 0;
}

.identity-top {
  display: flex;
  align-items: center;
  gap: 8px;
}

.identity-name {
  font-size: 16px;
  font-weight: 700;
  color: var(--ink-primary);
}

.identity-sub {
  margin-top: 2px;
  font-size: 12.5px;
  color: var(--ink-secondary);
}

.identity-note {
  margin-top: 4px;
  font-size: 11.5px;
  color: var(--ink-faint);
}

.section-title {
  margin: 0 0 10px;
  font-size: 14.5px;
  font-weight: 650;
  color: var(--ink-primary);
}

.section-hint {
  margin: -4px 0 14px;
  font-size: 12.5px;
  color: var(--ink-muted);
}

.byte-meter {
  margin-top: 6px;
  font-size: 12px;
  color: var(--ink-muted);
}

.byte-meter.over {
  color: var(--el-color-danger);
  font-weight: 600;
}
</style>
