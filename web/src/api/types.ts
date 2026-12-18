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
  test_unit_id: number | null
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
  submission_spec: SubmissionSpec | null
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

export interface LockedPort {
  host_port: number
  container_port: number
  remark: string
}

export interface PortMapping {
  host_port: number
  container_port: number
  remark: string
}

export interface MyEnvView {
  state: 'UNPROVISIONED' | 'MANAGED' | 'STATIC'
  mode?: 'MANAGED' | 'STATIC'
  status?: 'PROVISIONING' | 'RUNNING' | 'STOPPED' | 'RESETTING' | 'STATIC_ONLY' | 'ERROR'
  last_error?: string
  group_id?: number
  group_no?: number
  group_name?: string
  gateway_sync_warning: boolean
  ssh_command?: string
  ssh_user?: string
  ssh_password?: string
  port_config_version?: number
  locked_ports?: LockedPort[]
  custom_ports?: PortMapping[]
  static_note?: string
  port_range_hint?: string
}

export interface HostView {
  id: number
  name: string
  ip: string
  public_ip: string
  docker_port: number
  tls_cert_dir: string
  gateway_container: string
  gateway_conf_dir: string
  base_image: string
  managed: boolean
  max_groups: number
  occupied: number
  allowed_group_range: string | null
  cpu_limit_cores: number
  memory_limit_mb: number
  enabled: boolean
  desired_config_version: number
  applied_config_version: number
  online: boolean
}

export interface HostPayload {
  name: string
  ip: string
  public_ip: string
  docker_port: number
  tls_cert_dir: string
  gateway_container?: string
  gateway_conf_dir?: string
  base_image: string
  managed: boolean
  max_groups: number
  allowed_group_range: string | null
  cpu_limit_cores: number
  memory_limit_mb: number
  enabled: boolean
}

export interface HostPingResult {
  docker_ok: boolean
  gateway_ok: boolean
  gateway_version: string
  error?: string
}

export interface AdminHostEnv {
  id: number
  group_id: number
  group_no: number
  group_name: string
  container_id: string
  container_ip: string
  base_port: number
  status: string
  last_error: string
  port_mappings: PortMapping[]
  static_note?: string
}

export interface StaticEnvPayload {
  host_id: number
  base_port: number
  ssh_host?: string
  ssh_port?: number
  ssh_user: string
  ssh_password: string
  ch_http_host: string
  ch_http_port: number
  ch_tcp_port: number
  port_range_hint: string
  note: string
}

export type AssertionOp = 'eq' | 'range' | 'not_empty' | 'set_equals'

export interface JudgeAssertion {
  op: AssertionOp
  column?: string
  columns?: string[]
  expected?: string | number
  tolerance?: number
  min?: number
  max?: number
  min_rows?: number
  expected_rows?: (string | number | null)[][]
}

export interface CheckRule {
  check_id: string
  title: string
  score: number
  sql: string
  assertion: JudgeAssertion
}

export interface WatermarkRule {
  check_id: string
  title: string
  score: number
  min_match_ratio?: number
  match_mode?: 'line' | 'contains'
}

export interface OfflineColumn {
  name: string
  type: 'TEXT' | 'INTEGER' | 'REAL'
  required: boolean
}

export interface OfflineSlot {
  slot_key: string
  filename: string
  table_name: string
  required: boolean
  max_rows: number
  columns: OfflineColumn[]
}

export interface TestUnitPayload {
  version?: number
  expected_tables: string[]
  watermark_rule: WatermarkRule
  online_rules: CheckRule[]
  offline_slots_and_rules: {
    slots: OfflineSlot[]
    rules: CheckRule[]
  }
  export_script_hint: string
}

export interface TestUnit {
  id: number
  version: number
  description: string
  payload: TestUnitPayload
  total_score: number
  bound_experiment_ids: number[]
  created_at: string
  updated_at: string
}

export interface ClickHouseCredentials {
  database: string
  username: string
  password: string
}

export interface ClickHousePingRequest {
  database: string
  username: string
  password: string
  experiment_id?: number
}

export interface ClickHousePingResult {
  ok: boolean
  stage: 'CONNECT' | 'AUTH' | 'TABLES'
  version?: string
  matched_count: number
  total_expected: number
  missing_tables?: string[]
  message?: string
  hint?: string
}

export interface SubmissionSlotSpec {
  slot_key: string
  filename: string
  required: boolean
  max_rows: number
  columns: { name: string; type: 'TEXT' | 'INTEGER' | 'REAL'; required: boolean }[]
}

export interface SubmissionSpec {
  pure_manual?: boolean
  eval_mode?: 'ONLINE' | 'OFFLINE' | 'BOTH'
  requires_watermark?: boolean
  report_max_mb: number
  code_max_mb: number
  watermark_max_mb?: number
  offline_csv_total_max_mb?: number
  export_script_hint?: string
  offline_slots?: SubmissionSlotSpec[]
}

export interface SubmissionOfflineFile {
  path: string
  filename: string
  size: number
}

export interface JudgeRunResult {
  submission_id: number
  run_seq: number
  test_status: 'QUEUED'
}

export interface JudgeCheckItem {
  check_id: string
  title: string
  score: number
  awarded: number
  status: 'PASS' | 'FAIL' | 'TIMEOUT'
  message: string
}

export interface JudgeResult {
  submission_id: number
  experiment_id: number
  group_id: number
  used_eval_mode: 'ONLINE' | 'OFFLINE'
  test_status: 'NOT_TESTED' | 'QUEUED' | 'TESTING' | 'PASSED' | 'PARTIAL_PASSED' | 'FAILED' | 'SYSTEM_ERROR'
  run_seq: number
  valid_run_seq: number | null
  last_error: string
  auto_score: number
  score_inherited_from_id: number | null
  graded_auto_score: number | null
  validation_results: JudgeCheckItem[]
  queued_at: string | null
  started_at: string | null
  judged_at: string | null
}

export interface MyGrade {
  experiment_id: number
  submission_id: number
  group_id: number
  group_no: number
  group_name: string
  final_score: number | null
  auto_score: number | null
  auto_source_submission_id: number | null
  graded_auto_score: number | null
  manual_score: number | null
  bonus_score: number
  review_comment: string
  reviewed_at: string | null
}

export interface MemberSnapshot {
  user_id: number
  student_id: string
  real_name: string
  weight: number
  offset: number
}

export interface MemberAdjustment {
  weight: number
  offset: number
}

export interface ReviewSubmissionRecord extends SubmissionRecord {
  member_snapshot: MemberSnapshot[]
  member_adjustments: Record<string, MemberAdjustment>
  graded_results_snapshot: JudgeCheckItem[]
}

export interface ProgressMember {
  user_id: number
  student_id: string
  real_name: string
  weight: number
  offset: number
}

export type ReviewStatus = 'NOT_SUBMITTED' | 'PENDING_REVIEW' | 'REVIEWED'

export type PostReviewUpdate = 'NONE' | 'REPORT' | 'CODE' | 'EVAL_ONLY'

export interface GroupProgress {
  group_id: number
  group_no: number
  name: string
  locked: boolean
  latest_submitted_at: string | null
  final_submission: ReviewSubmissionRecord | null
  best_auto_score: number | null
  best_auto_submission_id: number | null
  effective_auto_score: number | null
  effective_auto_source_id: number | null
  post_review_update: PostReviewUpdate
  latest_report_submission_id: number | null
  submission_count: number
  review_status: ReviewStatus
  members: ProgressMember[]
  submissions: ReviewSubmissionRecord[]
}

export interface ExperimentProgress {
  experiment_id: number
  title: string
  eval_mode: 'ONLINE' | 'OFFLINE' | 'BOTH'
  pure_manual: boolean
  auto_max_score: number
  manual_max_score: number
  score_cap: number | null
  deadline: string | null
  groups: GroupProgress[]
}

export interface ConflictResolution {
  student_id: string
  owner_group_id: number
}

export interface OwnershipConflict {
  student_id: string
  real_name: string
  previous_group_no: number
  previous_group_id: number
  previous_submission_id: number
}

export interface ReviewPayload {
  expected_run_seq: number
  manual_score: number
  bonus_score: number
  review_comment: string
  member_adjustments?: Record<string, MemberAdjustment>
  conflict_resolutions?: ConflictResolution[]
}

export interface SubmissionRecord {
  id: number
  experiment_id: number
  group_id: number
  submitter_id: number
  submitter_name: string
  used_eval_mode: 'ONLINE' | 'OFFLINE'
  base_submission_id: number | null
  changed_fields: string[]
  has_ch_auth: boolean
  is_final: boolean
  final_manual_selected: boolean
  report_filename: string
  code_filename: string
  has_watermark: boolean
  offline_files: Record<string, SubmissionOfflineFile>
  test_status: 'NOT_TESTED' | 'QUEUED' | 'TESTING' | 'PASSED' | 'PARTIAL_PASSED' | 'FAILED' | 'SYSTEM_ERROR'
  run_seq: number
  valid_run_seq: number | null
  last_error: string
  auto_score: number
  score_inherited_from_id: number | null
  graded_auto_score: number | null
  graded_run_seq: number | null
  validation_results: JudgeCheckItem[]
  manual_score: number | null
  bonus_score: number
  review_comment: string
  reviewed_at: string | null
  my_final_score: number | null
  created_at: string
}
