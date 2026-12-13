import { get, post } from './http'
import type {
  ClickHousePingRequest,
  ClickHousePingResult,
  JudgeResult,
  JudgeRunResult,
} from './types'

/** ClickHouse 同步预检：同组 3s 冷却，整次请求 3s 预算，零数据库写入。 */
export function pingClickHouse(body: ClickHousePingRequest) {
  return post<ClickHousePingResult>('/judge/ping-clickhouse', body)
}

/** 触发（或重测）一次异步评测：入队后由后端 Worker 池执行。 */
export function runJudge(submissionId: number) {
  return post<JudgeRunResult>('/judge/run', { submission_id: submissionId })
}

/** 查询评测状态与逐项诊断；不含水印原文与 ClickHouse 凭据。 */
export function getJudgeResult(submissionId: number) {
  return get<JudgeResult>(`/judge/result/${submissionId}`)
}
