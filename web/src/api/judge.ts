import { post } from './http'
import type { ClickHousePingRequest, ClickHousePingResult } from './types'

/** ClickHouse 同步预检：同组 3s 冷却，整次请求 3s 预算，零数据库写入。 */
export function pingClickHouse(body: ClickHousePingRequest) {
  return post<ClickHousePingResult>('/judge/ping-clickhouse', body)
}
