import type { ClickHouseCredentials, ClickHousePingRequest, ClickHousePingResult } from '../api/types'

/** 由共享凭据构建预检请求：MyEnv 入口不传 experiment_id，提交入口带上当前实验。 */
export function buildPingRequest(
  experimentId: number | undefined,
  credentials: ClickHouseCredentials,
): ClickHousePingRequest {
  const request: ClickHousePingRequest = {
    database: credentials.database.trim(),
    username: credentials.username.trim(),
    password: credentials.password,
  }
  if (experimentId !== undefined) request.experiment_id = experimentId
  return request
}

/** 判断两份凭据是否完全一致（用于丢弃过期预检响应）。 */
export function sameCredentials(a: ClickHouseCredentials, b: ClickHouseCredentials): boolean {
  return a.database === b.database && a.username === b.username && a.password === b.password
}

/** 预检结果是过期响应时返回 true（等待期间凭据被修改）。 */
export function isStaleResponse(
  snapshot: ClickHouseCredentials,
  current: ClickHouseCredentials,
): boolean {
  return !sameCredentials(snapshot, current)
}

/** 预检结果展示模型：连接/认证失败为 bad，缺表为 warn，全部匹配为 ok。 */
export interface PingView {
  state: 'ok' | 'warn' | 'bad' | ''
  title: string
  missingText: string
}

export function pingView(result: ClickHousePingResult | null): PingView {
  if (!result) return { state: '', title: '', missingText: '' }
  const missing = result.missing_tables ?? []
  if (!result.ok) return { state: 'bad', title: '预检失败', missingText: '' }
  if (missing.length > 0) {
    return {
      state: 'warn',
      title: '预检通过（缺表）',
      missingText: `缺少 ${missing.length} 张预期表：${missing.join('、')}`,
    }
  }
  return { state: 'ok', title: '预检通过', missingText: '' }
}
