import type { ActiveRequest } from './dashboard-api'

// 活动监视列表排序：活跃（未结束）的请求始终置顶，非活跃的排在下面；
// 两个分组内部都按开始时间倒序，越新的越靠上。此前只按开始时间排序，
// 保留时间调长后活跃请求会被新结束的请求挤到中间，因此单独抽出便于测试。
export function sortActiveRequests(rows: readonly ActiveRequest[]): ActiveRequest[] {
  return [...rows].sort((a, b) => {
    const aActive = a.endTime === null
    const bActive = b.endTime === null
    if (aActive !== bActive) return aActive ? -1 : 1
    return a.startTime < b.startTime ? 1 : a.startTime > b.startTime ? -1 : 0
  })
}

// Total tokens for an active/finished live request. The backend already
// fills totalTokens; older snapshots and partial live updates only carry
// prompt/completion counters, so fall back to their sum.
export function activeRequestTotalTokens(
  row: Pick<ActiveRequest, 'promptTokens' | 'completionTokens' | 'totalTokens'>,
): number {
  if (row.totalTokens > 0) return row.totalTokens
  return row.promptTokens + row.completionTokens
}

// Speed = total tokens / full elapsed time in seconds, matching the 使用记录
// speed column (total includes prompt and completion, connect time included).
// Returns null until the request has both token usage and elapsed time.
export function activeRequestSpeed(
  row: Pick<ActiveRequest, 'promptTokens' | 'completionTokens' | 'totalTokens' | 'elapsedMs'>,
): string | null {
  const tokens = activeRequestTotalTokens(row)
  if (tokens <= 0 || row.elapsedMs <= 0) return null
  return `${(tokens * 1000 / row.elapsedMs).toFixed(1)} tok/s`
}
