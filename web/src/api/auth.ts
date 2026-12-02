import { get, post, put } from './http'
import type { MeResponse, UserSummary } from './types'

export interface LoginResult {
  token: string
  expires_at: string
  user: UserSummary
}

export interface PasswordChangeResult {
  token: string
  expires_at: string
}

export function login(student_id: string, password: string) {
  return post<LoginResult>('/auth/login', { student_id, password })
}

export function register(body: {
  student_id: string
  real_name: string
  username: string
  email: string
  password: string
}) {
  return post<UserSummary>('/auth/register', body)
}

export function logout() {
  return post<null>('/auth/logout')
}

export function me() {
  return get<MeResponse>('/user/me')
}

export function updateProfile(body: { username: string; email: string }) {
  return put<UserSummary>('/user/profile', body)
}

export function changePassword(old_password: string, new_password: string) {
  return put<PasswordChangeResult>('/user/password', { old_password, new_password })
}
