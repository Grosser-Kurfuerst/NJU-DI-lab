export interface UserSummary {
  id: number
  student_id: string
  real_name: string
  username: string
  email: string
  role: 'STUDENT' | 'TA' | 'ADMIN'
  auth_source: string
  created_at: string
}

export interface GroupMember {
  user_id: number
  student_id: string
  real_name: string
  username: string
  is_leader: boolean
  joined_at: string
}

export interface MyGroup {
  id: number
  group_no: number
  name: string
  leader_id: number | null
  locked: boolean
  kafka_group_id: string
  max_members: number
  members: GroupMember[]
}

export interface PublicGroup {
  id: number
  group_no: number
  name: string
  leader_id: number | null
  leader_name: string
  member_count: number
  max_members: number
  locked: boolean
}

export interface StudentCandidate {
  user_id: number
  student_id: string
  real_name: string
  group_id: number | null
  group_no: number | null
}

export interface AdminGroup extends PublicGroup {
  expected_watermarks: string[]
  members: GroupMember[]
}

export interface AdminGroupList {
  groups: AdminGroup[]
  candidates?: StudentCandidate[]
}

export interface ExperimentSummary {
  id: number
  category: string
  title: string
  description: string
  eval_mode: 'ONLINE' | 'OFFLINE' | 'BOTH'
  auto_max_score: number
  manual_max_score: number
  score_cap: number | null
  deadline: string | null
  archived: boolean
  has_pdf: boolean
  pdf_filename: string
  has_attachment: boolean
  attachment_filename: string
  created_at: string
  updated_at: string
}

export interface ExperimentDetail extends ExperimentSummary {
  markdown_content: string
  submission_spec: unknown | null
}

export interface ProbeItem {
  name: string
  addr: string
  online: boolean
  latency_ms: number
  checked_at: string
  error: string
}

export interface DataSourceStatus {
  hive: ProbeItem
  kafka: ProbeItem
  group_no: number | null
  kafka_group_id: string | null
}

export interface MeResponse extends UserSummary {
  group: MyGroup | null
}

export interface Page<T> {
  items: T[]
  total: number
  page: number
  page_size: number
}
