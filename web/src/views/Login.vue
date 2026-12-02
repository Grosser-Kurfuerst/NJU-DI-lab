<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { errorMessage } from '@/api/http'
import { passwordError } from '@/utils/password'
import { useAuthStore } from '@/stores/auth'

const auth = useAuthStore()
const router = useRouter()
const route = useRoute()
const mode = ref<'login' | 'register'>('login')
const loading = ref(false)

const loginForm = reactive({ student_id: '', password: '' })
const registerForm = reactive({ student_id: '', real_name: '', username: '', email: '', password: '' })

async function submitLogin() {
  if (!loginForm.student_id || !loginForm.password) {
    ElMessage.error('请输入学号与密码')
    return
  }
  loading.value = true
  try {
    await auth.login(loginForm.student_id, loginForm.password)
    ElMessage.success('登录成功')
    const redirect = (route.query.redirect as string) || '/experiments'
    router.replace(redirect)
  } catch (error) {
    ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

async function submitRegister() {
  if (!registerForm.student_id || !registerForm.real_name || !registerForm.username) {
    ElMessage.error('学号、真实姓名与昵称均不能为空')
    return
  }
  const passwordProblem = passwordError(registerForm.password)
  if (passwordProblem) {
    ElMessage.error(passwordProblem)
    return
  }
  loading.value = true
  try {
    await auth.register(registerForm)
    ElMessage.success('注册成功，请登录')
    loginForm.student_id = registerForm.student_id
    loginForm.password = ''
    mode.value = 'login'
  } catch (error) {
    ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="page">
    <el-card class="card">
      <h2 class="title">数据集成实验平台</h2>
      <el-tabs v-model="mode">
        <el-tab-pane label="登录" name="login">
          <el-form label-width="90px" @submit.prevent="submitLogin">
            <el-form-item label="学号">
              <el-input v-model="loginForm.student_id" autocomplete="username" />
            </el-form-item>
            <el-form-item label="密码">
              <el-input v-model="loginForm.password" type="password" show-password autocomplete="current-password" />
            </el-form-item>
            <el-form-item>
              <el-button type="primary" :loading="loading" native-type="submit">登录</el-button>
            </el-form-item>
          </el-form>
        </el-tab-pane>
        <el-tab-pane label="注册" name="register">
          <el-form label-width="90px" @submit.prevent="submitRegister">
            <el-form-item label="学号">
              <el-input v-model="registerForm.student_id" />
            </el-form-item>
            <el-form-item label="真实姓名">
              <el-input v-model="registerForm.real_name" placeholder="须与课程名册一致" />
            </el-form-item>
            <el-form-item label="昵称">
              <el-input v-model="registerForm.username" />
            </el-form-item>
            <el-form-item label="邮箱">
              <el-input v-model="registerForm.email" />
            </el-form-item>
            <el-form-item label="密码">
              <el-input v-model="registerForm.password" type="password" show-password placeholder="8~72 字节" />
            </el-form-item>
            <el-form-item>
              <el-button type="primary" :loading="loading" native-type="submit">注册</el-button>
            </el-form-item>
          </el-form>
        </el-tab-pane>
      </el-tabs>
    </el-card>
  </div>
</template>

<style scoped>
.page {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  background: linear-gradient(135deg, #eef4ff, #f7f9fc);
}
.card {
  width: 420px;
}
.title {
  text-align: center;
  margin: 4px 0 16px;
}
</style>
