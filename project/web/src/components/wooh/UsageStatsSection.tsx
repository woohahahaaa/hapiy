import { useState, useEffect, useCallback, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { AppIcon } from '@/components/wooh/AppIcon'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogScrollBody,
  DialogTitle,
} from '@/components/wooh/dialog'
import { DateRangeFilter } from '@/components/wooh/DateRangeFilter'
import { toast } from '@/components/ui/toast'
import { cn } from '@/lib/utils'
import { formatCompactNumber } from '@/lib/compact-number'
import { usePersistedState } from '@/hooks/use-persisted-state'
import { dashboardApi, type LogStats, type DateRange } from '@/lib/dashboard-api'

// 缓存命中率展示：不足 100% 的绝不进位成 100.0%，只有完全相等才显示 100.0%。
function cacheHitRateText(rate: number): string {
  if (rate >= 1) return '100.0'
  return Math.min(rate * 100, 99.9).toFixed(1)
}

// 数值与单位拆开渲染：单位字号为数值的 2/3（text-2xl 24px → text-base 16px）。
type MetricParts = { value: string; unit: string }

function formatLatency(ms: number): MetricParts {
  if (ms >= 1000) return { value: (ms / 1000).toFixed(1), unit: 's' }
  return { value: String(ms), unit: 'ms' }
}

// 紧凑格式（「1.3亿」「1.3M」）拆成数字和单位。
function splitCompact(text: string): MetricParts {
  const m = /^([\d.,]+)\s*(.*)$/.exec(text)
  return m ? { value: m[1], unit: m[2] } : { value: text, unit: '' }
}

type MetricCardProps = {
  icon: React.ReactNode
  label: string
  value: string
  unit?: string
  sub?: string
  className?: string
}

function MetricCard({ icon, label, value, unit, sub, className }: MetricCardProps) {
  // 数值一行放不下时（如「45902.4 tokens/s」），让卡片横向占两格，
  // 避免数字被折成好几行、把同一行的卡片都撑高。
  const cardRef = useRef<HTMLDivElement>(null)
  const valueBoxRef = useRef<HTMLDivElement>(null)
  const probeRef = useRef<HTMLSpanElement>(null)
  const [wide, setWide] = useState(false)

  useEffect(() => {
    const card = cardRef.current
    const box = valueBoxRef.current
    const probe = probeRef.current
    if (!card || !box || !probe) return
    const measure = () => {
      const grid = card.parentElement
      if (!grid) return
      const style = getComputedStyle(grid)
      const gap = parseFloat(style.columnGap) || 0
      const track = parseFloat(style.gridTemplateColumns) || 0
      // 始终换算回「单格」时数值区的可用宽度，占两格时减掉多出的一格加间距，
      // 这样放大/缩小窗口都能稳定判断，不会来回切换。
      const available = box.getBoundingClientRect().width - (wide ? track + gap : 0)
      const needed = probe.getBoundingClientRect().width
      setWide(needed > available + 0.01)
    }
    let raf = 0
    const schedule = () => {
      if (raf !== 0) return
      raf = requestAnimationFrame(() => {
        raf = 0
        if (!cancelled) measure()
      })
    }
    let cancelled = false
    const refont = () => {
      schedule()
    }
    const fonts = typeof document !== 'undefined' ? document.fonts : undefined
    void fonts?.ready.then(refont)
    fonts?.addEventListener?.('loadingdone', refont)
    const ro = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(schedule) : null
    ro?.observe(card)
    ro?.observe(probe)
    measure()
    return () => {
      cancelled = true
      if (raf !== 0) cancelAnimationFrame(raf)
      ro?.disconnect()
      fonts?.removeEventListener?.('loadingdone', refont)
    }
  }, [value, unit, wide])

  const valueNode = (
    <>
      {value}
      {unit && value !== '-' && (
        <span className="ml-0.5 whitespace-nowrap text-base">{unit}</span>
      )}
    </>
  )

  return (
    <Card ref={cardRef} size="sm" className={cn('min-w-0', wide && 'col-span-2', className)}>
      <CardContent className="relative">
        {/* 不可见的单行副本：只用来量数值需要的宽度，不参与布局。 */}
        <span
          ref={probeRef}
          aria-hidden
          className="pointer-events-none invisible absolute left-0 top-0 w-max whitespace-nowrap text-2xl font-bold tabular-nums"
        >
          {valueNode}
        </span>
        <div className="flex items-start justify-between">
          <div ref={valueBoxRef} className="min-w-0 flex-1">
            <p className="text-xs text-muted-foreground truncate">{label}</p>
            <p className="mt-1 text-2xl font-bold tabular-nums break-words">{valueNode}</p>
            {sub && <p className="mt-0.5 text-xs text-muted-foreground truncate">{sub}</p>}
          </div>
          <div className="ml-2 flex size-8 shrink-0 items-center justify-center rounded-md bg-muted text-muted-foreground">
            {icon}
          </div>
        </div>
      </CardContent>
    </Card>
  )
}

function MetricSkeleton() {
  return (
    <Card size="sm">
      <CardContent>
        <Skeleton className="mb-2 h-3 w-16" />
        <Skeleton className="h-8 w-24" />
      </CardContent>
    </Card>
  )
}

export function UsageStatsSection() {
  const { t, i18n } = useTranslation('logs')
  const locale = i18n.language?.startsWith('en') ? 'en-US' : 'zh-CN'
  // 统计区顶部的时间筛选同样缓存（usePersistedState）：刷新保留，切走本页即清除。
  const [dateRange, setDateRange] = usePersistedState<DateRange>('monitor.stats.dateRange', {})
  const [stats, setStats] = useState<LogStats | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const [clearOpen, setClearOpen] = useState(false)
  const [clearConfirmOpen, setClearConfirmOpen] = useState(false)
  const [clearing, setClearing] = useState(false)
  const mountedRef = useRef(true)

  const fetchStats = useCallback(async (r: DateRange) => {
    setLoading(true)
    setError(null)
    try {
      const data = await dashboardApi.getLogStats(r)
      if (!mountedRef.current) return
      setStats(data)
    } catch (err) {
      if (!mountedRef.current) return
      setError(err instanceof Error ? err.message : t('error.statsFailed'))
    } finally {
      if (mountedRef.current) setLoading(false)
    }
  }, [t])

  useEffect(() => {
    mountedRef.current = true
    return () => { mountedRef.current = false }
  }, [])

  useEffect(() => {
    void fetchStats(dateRange)
  }, [dateRange, fetchStats])

  const handleRetry = useCallback(() => {
    void fetchStats(dateRange)
  }, [dateRange, fetchStats])

  // With from/to the backend aggregates the dedicated usage_stats table
  // (per-batch stats history, independent of the usage-logs table);
  // without them it returns the lifetime usage counter. The filter is
  // always rendered either way.
  // 成功率的分母剔除「中断」（客户端断开/掐断）：它们既不算成功也不算失败，
  // 单独有一张卡片，不该拉低成功率。
  const settled = stats ? stats.successCount + stats.failedCount : 0
  const successRate = stats && settled > 0
    ? ((stats.successCount / settled) * 100).toFixed(1)
    : '-'

  const totalCost = stats?.totalCost ?? 0
  const throughput = stats?.throughput ?? 0
  const cacheHitRate = stats?.cacheHitRate ?? 0
  // 总 Token（缓存命中去重）：把缓存命中部分从总量里去掉，只统计真正消耗的 Token。
  const dedupedTokens = stats ? Math.max(0, stats.totalTokens - stats.cacheHitTokens) : 0
  const totalTokensParts = stats
    ? splitCompact(formatCompactNumber(stats.totalTokens, locale))
    : { value: '-', unit: '' }
  const dedupedTokensParts = stats
    ? splitCompact(formatCompactNumber(dedupedTokens, locale))
    : { value: '-', unit: '' }
  const latencyParts = stats ? formatLatency(stats.averageLatency) : { value: '-', unit: '' }
  const cacheActivity = stats && (stats.successCount > 0 || stats.totalRequests > 0)

  const handleClearUsage = useCallback(async () => {
    if (clearing) return
    setClearing(true)
    try {
      await dashboardApi.clearUsage()
      toast(t('monitor.clear.done'))
      setClearConfirmOpen(false)
      void fetchStats(dateRange)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('error.clearFailed'))
    } finally {
      setClearing(false)
    }
  }, [clearing, fetchStats, dateRange, t])

  const closeClearDialog = useCallback((open: boolean) => {
    if (clearing) return
    setClearOpen(open)
  }, [clearing])

  const closeClearConfirmDialog = useCallback((open: boolean) => {
    if (clearing) return
    setClearConfirmOpen(open)
  }, [clearing])

  return (
    <section className="mb-6">
      <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-sm font-medium">{t('monitor.stats.title')}</h3>
        <div className="flex flex-wrap items-center gap-2">
          <DateRangeFilter value={dateRange} onChange={setDateRange} />
        </div>
      </div>

      {/* Loading state: first load only */}
      {loading && !stats ? (
        <div className="grid grid-cols-2 gap-3 md:grid-cols-3 lg:grid-cols-4 xl:grid-cols-6">
          {Array.from({ length: 10 }).map((_, i) => <MetricSkeleton key={i} />)}
        </div>
      ) : error && !stats ? (
        <div className="flex items-center justify-center py-8">
          <div className="text-center">
            <AppIcon name="error" size={40} className="mx-auto mb-3 text-destructive" />
            <p className="max-w-full break-words text-sm text-muted-foreground">{error}</p>
            <Button variant="outline" size="sm" className="mt-3" onClick={handleRetry}>
              <AppIcon name="refresh" data-icon="inline-start" />
              {t('common:action.retry')}
            </Button>
          </div>
        </div>
      ) : stats ? (
        <>
          <div className="grid grid-cols-2 gap-3 md:grid-cols-3 lg:grid-cols-4 xl:grid-cols-6">
            <MetricCard
              icon={<AppIcon name="hashtag" />}
              label={t('monitor.metrics.totalRequests')}
              value={String(stats.totalRequests)}
            />
            <MetricCard
              icon={<AppIcon name="check_circle" />}
              label={t('monitor.metrics.successRequests')}
              value={String(stats.successCount)}
            />
            <MetricCard
              icon={<AppIcon name="cancel" />}
              label={t('monitor.metrics.failedRequests')}
              value={String(stats.failedCount)}
            />
            <MetricCard
              icon={<AppIcon name="warning" />}
              label={t('monitor.metrics.interruptedRequests')}
              value={String(stats.interruptedCount)}
            />
            <MetricCard
              icon={<AppIcon name="dns" />}
              label={t('monitor.metrics.successRate')}
              value={successRate}
              unit="%"
            />
            <MetricCard
              icon={<AppIcon name="chat" />}
              label={t('monitor.metrics.totalTokens')}
              value={totalTokensParts.value}
              unit={totalTokensParts.unit}
            />
            <MetricCard
              icon={<AppIcon name="layers" />}
              label={t('monitor.metrics.totalTokensDedup')}
              value={dedupedTokensParts.value}
              unit={dedupedTokensParts.unit}
            />
            <MetricCard
              icon={<AppIcon name="refresh" />}
              label={t('monitor.metrics.cacheHitRate')}
              value={cacheActivity && cacheHitRate > 0 ? cacheHitRateText(cacheHitRate) : '-'}
              unit="%"
            />
            <MetricCard
              icon={<AppIcon name="bolt" />}
              label={t('monitor.metrics.throughput')}
              value={throughput > 0 ? throughput.toFixed(2) : '-'}
              unit="tokens/s"
            />
            <MetricCard
              icon={<AppIcon name="schedule" />}
              label={t('monitor.metrics.averageLatency')}
              value={latencyParts.value}
              unit={latencyParts.unit}
            />
            <MetricCard
              icon={<AppIcon name="sell" />}
              label={t('monitor.metrics.cost')}
              value={`¥${totalCost.toFixed(2)}`}
            />
            {/* 清空用量：固定在最后一行的最右一列并沉底；该列已被卡片占满时
                自动落到下一行的同一列（纯 CSS 网格自动布局，不需要测量）。 */}
            <Button
              variant="destructive"
              size="sm"
              className="[grid-column:-2/-1] self-end justify-self-end"
              onClick={() => setClearOpen(true)}
              title={t('monitor.clear.tooltip')}
            >
              <AppIcon name="delete" data-icon="inline-start" />
              {t('monitor.clear.button')}
            </Button>
          </div>
        </>
      ) : null}

      {/* Error banner (with existing data) */}
      {error && stats && (
        <div className="mt-4 rounded-lg border border-destructive/30 bg-destructive/5 px-3 py-2">
          <span className="break-words text-xs text-destructive">{error}</span>
        </div>
      )}

      <Dialog open={clearOpen} onOpenChange={closeClearDialog}>
        <DialogContent width="xs" scrollFooter>
          <DialogHeader>
            <DialogTitle>{t('monitor.clear.button')}</DialogTitle>
            <DialogDescription>
              {t('monitor.clear.dialogDescription')}
            </DialogDescription>
          </DialogHeader>
          <DialogScrollBody footer={
            <>
              <Button
                variant="destructive"
                size="sm"
                disabled={clearing}
                onClick={() => {
                  setClearOpen(false)
                  setClearConfirmOpen(true)
                }}
              >
                {t('common:action.clear')}
              </Button>
            </>
          }>
          </DialogScrollBody>
        </DialogContent>
      </Dialog>

      <Dialog open={clearConfirmOpen} onOpenChange={closeClearConfirmDialog}>
        <DialogContent width="xs" scrollFooter>
          <DialogHeader>
            <DialogTitle>{t('monitor.clear.confirmTitle')}</DialogTitle>
          </DialogHeader>
          <DialogScrollBody footer={
            <>
              <Button variant="destructive" size="sm" onClick={() => void handleClearUsage()} disabled={clearing}>
                {clearing ? t('monitor.clear.clearing') : t('monitor.clear.confirm')}
              </Button>
            </>
          }>
          </DialogScrollBody>
        </DialogContent>
      </Dialog>
    </section>
  )
}
