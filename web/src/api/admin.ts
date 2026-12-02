import { del, get, http, post, put } from './http'
import type {
  AdminGroupList,
  ExperimentDetail,
  Page,
  UserSummary,
} from './types'

export interface RosterEntry {
  student_id: string
  real_name: string
  registered: boolean
  user_id: number | null
  created_at: string
}

export function importRoster(file: File) {
  const form = new FormData()
  form.append('file', file)
  return post<{ total: number; inserted: number; updated: number; unchanged: number; synced_users: number }>(
    '/admin/roster/import',
    form,
    { headers: { 'Content-Type': 'multipart/form-data' } },
  )
}

export function listRoster(params: { keyword?: string; registered?: string; page?: number; page_size?: number }) {
  return get<Page<RosterEntry>>('/admin/roster', params)
}

export function listUsers(params: { keyword?: string; role?: string; page?: number; page_size?: number }) {
  return get<Page<UserSummary>>('/admin/users', params)
}

export function createUser(body: {
  student_id: string
  real_name: string
  username: string
  email: string
  password: string
  role: string
}) {
  return post<UserSummary>('/admin/users', body)
}

export function changeRole(id: number, role: string) {
  return put<UserSummary>(`/admin/users/${id}/role`, { role })
}

export function resetPassword(id: number, new_password: string) {
  return post<null>(`/admin/users/${id}/reset-password`, { new_password })
}

export function listAdminGroups(params: { keyword?: string; locked?: boolean; include_candidates?: boolean }) {
  return get<AdminGroupList>('/admin/groups', {
    keyword: params.keyword,
    locked: params.locked === undefined ? undefined : String(params.locked),
    include_candidates: params.include_candidates ? 'true' : undefined,
  })
}

export function createAdminGroup(name: string, member_user_ids: number[]) {
  return post('/admin/groups', { name, member_user_ids })
}

export function moveMember(user_id: number, target_group_id: number | null) {
  return post<null>('/admin/groups/move-member', { user_id, target_group_id })
}

export function setGroupLock(id: number, locked: boolean) {
  return put(`/admin/groups/${id}/lock`, { locked })
}

export function deleteAdminGroup(id: number) {
  return del<null>(`/admin/groups/${id}`)
}

export function importWatermarks(payload: { group_no: number; watermarks: string[] }[] | File) {
  if (payload instanceof File) {
    const form = new FormData()
    form.append('file', payload)
    return post<null>('/admin/groups/watermarks/import', form, {
      headers: { 'Content-Type': 'multipart/form-data' },
    })
  }
  return post<null>('/admin/groups/watermarks/import', payload)
}

export interface ExperimentInput {
  category: string
  title: string
  description: string
  markdown_content: string
  eval_mode: string
  auto_max_score: number
  manual_max_score: number
  score_cap: number | null
  deadline: string | null
  archived?: boolean
}

export function createExperiment(body: ExperimentInput) {
  return post<ExperimentDetail>('/admin/experiments', body)
}

export function updateExperiment(id: number, body: ExperimentInput) {
  return put<ExperimentDetail>(`/admin/experiments/${id}`, body)
}

export function deleteExperiment(id: number) {
  return del<null>(`/admin/experiments/${id}`)
}

export async function uploadExperimentFile(id: number, kind: 'pdf' | 'attachment', file: File,
  onProgress?: (percent: number) => void): Promise<void> {
  const form = new FormData()
  form.append('file', file)
  await http.post(`/admin/experiments/${id}/${kind}`, form, {
    headers: { 'Content-Type': 'multipart/form-data' },
    timeout: 0,
    onUploadProgress: (event) => {
      if (onProgress && event.total) onProgress(Math.round((event.loaded / event.total) * 100))
    },
  })
}

export function deleteExperimentFile(id: number, kind: 'pdf' | 'attachment') {
  return del<null>(`/admin/experiments/${id}/${kind}`)
}

