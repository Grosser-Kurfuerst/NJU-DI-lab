<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import { errorMessage, isForbiddenHandled } from '@/api/http'
import { passwordError } from '@/utils/password'
import { useAuthStore } from '@/stores/auth'

const auth = useAuthStore()
const router = useRouter()
const route = useRoute()
const mode = ref<'login' | 'register'>('login')
const loading = ref(false)

const loginForm = reactive({ student_id: '', password: '' })
const registerForm = reactive({ student_id: '', real_name: '', username: '', email: '', password: '' })

const registerPasswordBytes = computed(() => new TextEncoder().encode(registerForm.password).length)

async function submitLogin() {
  if (!loginForm.student_id.trim() || !loginForm.password) {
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
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}

async function submitRegister() {
  if (!registerForm.student_id.trim() || !registerForm.real_name.trim() || !registerForm.username.trim()) {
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
    ElMessage.success('注册成功，请使用新账号登录')
    loginForm.student_id = registerForm.student_id.trim()
    loginForm.password = ''
    mode.value = 'login'
  } catch (error) {
    if (!isForbiddenHandled(error)) ElMessage.error(errorMessage(error))
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <div class="auth-page">
    <aside class="hero-panel">
      <div class="hero-bg" aria-hidden="true" />
      <div class="hero-content">
        <div class="hero-badge">南京大学 · 软件学院</div>
        <h1 class="hero-title">数据集成实验平台</h1>
        <p class="hero-desc">面向《数据集成》课程的实验教学与评测平台。</p>

        <div class="hero-footer mono">NJU-DI Lab · Data Integration Course</div>
      </div>
    </aside>

    <main class="form-panel">
      <div class="auth-card">
        <div class="card-head">
          <div class="mobile-brand">NJU-DI Lab</div>
          <h2>{{ mode === 'login' ? '欢迎回来' : '激活课程账号' }}</h2>
          <p>
            {{
              mode === 'login'
                ? '使用学号或工号登录实验平台'
                : '须填写真实学号与姓名，系统将与课程名册实时核验'
            }}
          </p>
        </div>

        <div class="mode-switch" role="tablist">
          <button
            type="button"
            role="tab"
            :aria-selected="mode === 'login'"
            class="mode-btn"
            :class="{ active: mode === 'login' }"
            @click="mode = 'login'"
          >
            账号登录
          </button>
          <button
            type="button"
            role="tab"
            :aria-selected="mode === 'register'"
            class="mode-btn"
            :class="{ active: mode === 'register' }"
            @click="mode = 'register'"
          >
            学生注册
          </button>
        </div>

        <el-form v-if="mode === 'login'" label-position="top" @submit.prevent="submitLogin">
          <el-form-item label="学号 / 工号">
            <el-input
              v-model="loginForm.student_id"
              size="large"
              placeholder="请输入学号或工号"
              autocomplete="username"
            />
          </el-form-item>
          <el-form-item label="密码">
            <el-input
              v-model="loginForm.password"
              size="large"
              type="password"
              show-password
              placeholder="请输入登录密码"
              autocomplete="current-password"
            />
          </el-form-item>
          <el-button type="primary" size="large" :loading="loading" native-type="submit" class="submit-btn">
            登录平台
          </el-button>
        </el-form>

        <el-form v-else label-position="top" @submit.prevent="submitRegister">
          <div class="form-row">
            <el-form-item label="学号">
              <el-input v-model="registerForm.student_id" placeholder="与教务名册一致" />
            </el-form-item>
            <el-form-item label="真实姓名">
              <el-input v-model="registerForm.real_name" placeholder="注册后不可修改" />
            </el-form-item>
          </div>
          <div class="form-row">
            <el-form-item label="显示昵称">
              <el-input v-model="registerForm.username" placeholder="页面展示昵称" />
            </el-form-item>
            <el-form-item label="联系邮箱（可选）">
              <el-input v-model="registerForm.email" placeholder="xxx@smail.nju.edu.cn" />
            </el-form-item>
          </div>
          <el-form-item label="设置密码">
            <el-input
              v-model="registerForm.password"
              type="password"
              show-password
              placeholder="至少 8 个字符，UTF-8 不超过 72 字节"
              autocomplete="new-password"
            />
            <div class="byte-hint" :class="{ over: registerPasswordBytes > 72 }">
              当前长度：<span class="mono tabular">{{ registerPasswordBytes }} / 72</span> 字节
            </div>
          </el-form-item>
          <el-button type="primary" size="large" :loading="loading" native-type="submit" class="submit-btn">
            核验名册并注册
          </el-button>
        </el-form>
      </div>
    </main>
  </div>
</template>

<style scoped>
.auth-page {
  min-height: 100vh;
  display: grid;
  grid-template-columns: minmax(340px, 0.9fr) 1.1fr;
  background: var(--surface-page);
}

.hero-panel {
  position: relative;
  overflow: hidden;
  background: linear-gradient(155deg, #3b1349 0%, #5e1d6d 52%, #2d123a 100%);
  color: #ffffff;
  padding: 52px 48px;
  display: flex;
  align-items: center;
  justify-content: center;
}

.hero-bg {
  position: absolute;
  inset: 0;
  background-image: radial-gradient(rgba(255, 255, 255, 0.12) 1px, transparent 1px);
  background-size: 26px 26px;
  mask-image: linear-gradient(180deg, rgba(0, 0, 0, 0.7), transparent 95%);
  pointer-events: none;
}

.hero-content {
  position: relative;
  max-width: 460px;
}

.hero-badge {
  display: inline-flex;
  align-items: center;
  padding: 5px 12px;
  border-radius: 999px;
  font-size: 12px;
  font-weight: 500;
  background: rgba(255, 255, 255, 0.14);
  border: 1px solid rgba(255, 255, 255, 0.2);
  letter-spacing: 0.02em;
}

.hero-title {
  margin: 20px 0 12px;
  font-size: 34px;
  font-weight: 750;
  letter-spacing: -0.025em;
  line-height: 1.2;
}

.hero-desc {
  margin: 0 0 34px;
  font-size: 15px;
  line-height: 1.7;
  color: rgba(255, 255, 255, 0.82);
}

.hero-footer {
  margin-top: 44px;
  font-size: 12px;
  color: rgba(255, 255, 255, 0.55);
}

.form-panel {
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 36px 24px;
}

.auth-card {
  width: 100%;
  max-width: 440px;
  background: var(--surface-card);
  border: 1px solid var(--line-subtle);
  border-radius: var(--radius-lg);
  padding: 34px 32px;
  box-shadow: var(--shadow-md);
}

.mobile-brand {
  display: none;
  font-size: 12px;
  font-weight: 700;
  color: var(--nju-purple);
  margin-bottom: 6px;
}

.card-head h2 {
  margin: 0;
  font-size: 24px;
  font-weight: 700;
  letter-spacing: -0.02em;
  color: var(--ink-primary);
}

.card-head p {
  margin: 6px 0 0;
  font-size: 13.5px;
  color: var(--ink-muted);
}

.mode-switch {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 4px;
  padding: 4px;
  margin: 22px 0;
  border-radius: 10px;
  background: var(--surface-muted);
}

.mode-btn {
  border: none;
  background: transparent;
  padding: 8px 12px;
  border-radius: 7px;
  font-size: 13.5px;
  font-weight: 600;
  color: var(--ink-secondary);
  cursor: pointer;
  transition: all 0.16s ease;
}

.mode-btn.active {
  background: #ffffff;
  color: var(--nju-purple);
  box-shadow: var(--shadow-xs);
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

.submit-btn {
  width: 100%;
  margin-top: 6px;
}

@media (max-width: 900px) {
  .auth-page {
    grid-template-columns: 1fr;
  }
  .hero-panel {
    display: none;
  }
  .mobile-brand {
    display: block;
  }
  .auth-card {
    padding: 26px 22px;
  }
  .form-row {
    grid-template-columns: 1fr;
    gap: 0;
  }
}
</style>
