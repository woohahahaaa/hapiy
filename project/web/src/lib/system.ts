import { useCallback, useEffect, useState } from 'react'

import { dashboardApi, DashboardApiError, type SystemStatus } from '@/lib/dashboard-api'

// useSystemStatus polls the memory guard so an overloaded backend shows a banner
// instead of failing relay requests with nothing but a 503. After a restart the
// poll speeds up until the backend answers again, so the banner clears itself.
export function useSystemStatus(intervalMs = 30_000) {
  const [status, setStatus] = useState<SystemStatus | null>(null)
  const [restarting, setRestarting] = useState(false)

  const refresh = useCallback(async (): Promise<SystemStatus | null> => {
    try {
      const next = await dashboardApi.getSystemStatus()
      setStatus(next)
      return next
    } catch {
      return null
    }
  }, [])

  useEffect(() => {
    // 首帧异步触发，与轮询用同一条路径：效果体内不同步 setState。
    const tick = () => void refresh()
    const first = window.setTimeout(tick, 0)
    const id = window.setInterval(tick, intervalMs)
    return () => {
      window.clearTimeout(first)
      window.clearInterval(id)
    }
  }, [refresh, intervalMs])

  useEffect(() => {
    if (!restarting) return
    const id = window.setInterval(() => {
      void dashboardApi
        .getSystemStatus()
        .then((next) => {
          setStatus(next)
          setRestarting(false)
        })
        .catch(() => {
          // Still down: the supervisor needs a second or two.
        })
    }, 2_000)
    return () => window.clearInterval(id)
  }, [restarting])

  const restart = useCallback(async (): Promise<{ readonly ok: boolean; readonly message: string }> => {
    try {
      const result = await dashboardApi.restartSystem()
      setRestarting(true)
      return result
    } catch (error) {
      return { ok: false, message: error instanceof DashboardApiError ? error.message : '' }
    }
  }, [])

  return { status, restarting, refresh, restart }
}
