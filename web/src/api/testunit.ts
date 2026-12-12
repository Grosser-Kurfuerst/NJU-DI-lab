import { get, post, put } from './http'
import type { TestUnit, TestUnitPayload } from './types'

export interface TestUnitInput {
  description: string
  payload: TestUnitPayload
}

export function listTestUnits() {
  return get<TestUnit[]>('/admin/test-units')
}

export function createTestUnit(body: TestUnitInput) {
  return post<TestUnit>('/admin/test-units', body)
}

export function updateTestUnit(id: number, body: TestUnitInput) {
  return put<TestUnit>(`/admin/test-units/${id}`, body)
}

export function bindExperimentTestUnit(experimentId: number, testUnitId: number | null) {
  return put<null>(`/admin/experiments/${experimentId}/test-unit`, { test_unit_id: testUnitId })
}

/** 解析编辑器中的规则 JSON，非对象内容直接拒绝。 */
export function parseTestUnitPayload(text: string): TestUnitPayload {
  let parsed: unknown
  try {
    parsed = JSON.parse(text)
  } catch (error) {
    throw new Error(`规则 JSON 解析失败：${(error as Error).message}`)
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error('规则 JSON 顶层必须是对象')
  }
  return parsed as TestUnitPayload
}

/**
 * 新建规则时展示的可直接改写的样板。
 * 在线与离线必须衡量同一逻辑对象：双方都把范围限定到同一批目标表，
 * 在线先按 table 聚合 sum(rows)（合并同表多分片）再计数，离线用 COUNT(DISTINCT table_name) 对齐。
 */
export const TEST_UNIT_TEMPLATE = {
  expected_tables: ['pri_cust_contact_info', 'dm_v_tr_etc_mx'],
  watermark_rule: {
    check_id: 'wm_group_verify',
    title: 'Kafka 专属水印核验',
    score: 10,
    min_match_ratio: 1,
    match_mode: 'line',
  },
  online_rules: [
    {
      check_id: 'target_tables_nonempty_count',
      title: '2 张目标表存在且非空核验（在线）',
      score: 10,
      sql:
        "SELECT count() AS cnt FROM (" +
        "SELECT table, sum(rows) AS total_rows FROM system.parts " +
        "WHERE database = {db:String} AND active = 1 " +
        "AND table IN ('pri_cust_contact_info', 'dm_v_tr_etc_mx') " +
        "GROUP BY table HAVING total_rows > 0)",
      assertion: { op: 'eq', column: 'cnt', expected: 2 },
    },
  ],
  offline_slots_and_rules: {
    slots: [
      {
        slot_key: 'tables_summary',
        filename: 'tables_summary.csv',
        table_name: 'tables_summary',
        required: true,
        max_rows: 500,
        columns: [
          { name: 'table_name', type: 'TEXT', required: true },
          { name: 'row_count', type: 'INTEGER', required: true },
        ],
      },
    ],
    rules: [
      {
        check_id: 'target_tables_nonempty_count',
        title: '2 张目标表存在且非空核验（离线）',
        score: 10,
        sql:
          "SELECT COUNT(DISTINCT table_name) AS cnt FROM tables_summary " +
          "WHERE table_name IN ('pri_cust_contact_info', 'dm_v_tr_etc_mx') AND row_count > 0",
        assertion: { op: 'eq', column: 'cnt', expected: 2 },
      },
    ],
  },
  export_script_hint: '',
}
