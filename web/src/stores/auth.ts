import { computed, ref } from 'vue'
import { defineStore } from 'pinia'
import * as authApi from '@/api/auth'
import type { MeResponse, MyGroup, UserSummary } from '@/api/types'

export const useAuthStore = defineStore('auth', () => {
  const token = ref(localStorage.getItem('token') || '')
  const user = ref<UserSummary | null>(null)
  const group = ref<MyGroup | null>(null)

  const isLoggedIn = computed(() => token.value !== '')
  const isAdmin = computed(() => user.value?.role === 'ADMIN')
  const isStaff = computed(() => user.value?.role === 'TA' || user.value?.role === 'ADMIN')

  function setToken(value: string) {
    token.value = value
    localStorage.setItem('token', value)
  }

  async function login(studentId: string, password: string) {
    const result = await authApi.login(studentId, password)
    setToken(result.token)
    user.value = result.user
    await fetchMe()
  }

  async function register(body: Parameters<typeof authApi.register>[0]) {
    return authApi.register(body)
  }

  async function fetchMe() {
    const data: MeResponse = await authApi.me()
    user.value = data
    group.value = data.group
  }

  function resetSession() {
    token.value = ''
    user.value = null
    group.value = null
    localStorage.removeItem('token')
  }

  function applyToken(tokenValue: string) {
    setToken(tokenValue)
  }

  async function logout() {
    try {
      await authApi.logout()
    } catch {
      // 令牌可能已失效，本地状态仍需清理。
    } finally {
      resetSession()
    }
  }

  return {
    token, user, group, isLoggedIn, isAdmin, isStaff,
    login, register, fetchMe, logout, applyToken, resetSession,
  }
})
