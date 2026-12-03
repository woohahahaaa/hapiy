import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { AppIcon } from '@/components/wooh/AppIcon'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { toast } from '@/components/ui/toast'
import { dashboardApi, DashboardApiError } from '@/lib/dashboard-api'
import { useSystemStatus } from '@/lib/system'

export const OVERLOAD_ENABLED_SETTING_KEY = 'overload_enabled'
export const OVERLOAD_MEMORY_PERCENT_SETTING_KEY = 'overload_memory_percent'

const DEFAULT_MEMORY_PERCENT = 90

function formatBytes(bytes: number): string {
  if (bytes <= 0) return '—'
  const mib = bytes / (1024 * 1024)
  if (mib < 1024) return `${Math.round(mib)} MiB`
  return `${(mib / 1024).toFixed(1)} GiB`
}

// MemoryGuardSection 配置内存保护：开关与阈值，并显示当前占用。触发后
// 只有转发请求被拒绝，登录与设置页仍可用——所以这里也放着重启按钮。
export function MemoryGuardSection() {
  const { t } = useTranslation('system')
  const { status, restart, restarting } = useSystemStatus()
  const [enabled, setEnabled] = useState(true)
  const [percent, setPercent] = useState(String(DEFAULT_MEMORY_PERCENT))
  const [saving, setSaving] = useState(false)
  const [loaded, setLoaded] = useState(false)

  useEffect(() => {
    let cancelled = false
    void dashboardApi
      .getSettings()
      .then((settings) => {
        if (cancelled) return
        const enabledValue = settings.find((s) => s.key === OVERLOAD_ENABLED_SETTING_KEY)?.value
        const percentValue = settings.find((s) => s.key === OVERLOAD_MEMORY_PERCENT_SETTING_KEY)?.value
        if (enabledValue) setEnabled(enabledValue !== 'false' && enabledValue !== '0')
        if (percentValue) setPercent(percentValue)
      })
      .catch(() => {})
      .finally(() => {
        if (!cancelled) setLoaded(true)
      })
    return () => {
      cancelled = true
    }
  }, [])

  const handleToggle = (next: boolean) => {
    setEnabled(next)
    void dashboardApi.updateSetting(OVERLOAD_ENABLED_SETTING_KEY, String(next)).catch(() => {
      setEnabled(!next)
      toast(t('settings.saveFailed'))
    })
  }

  const savePercent = () => {
    const parsed = Number.parseInt(percent, 10)
    if (!Number.isFinite(parsed) || parsed < 1 || parsed > 100) {
      toast(t('settings.saveFailed'))
      return
    }
    setSaving(true)
    void dashboardApi
      .updateSetting(OVERLOAD_MEMORY_PERCENT_SETTING_KEY, String(parsed))
      .then(() => toast(t('settings.saved')))
      .catch((error: unknown) =>
        toast(error instanceof DashboardApiError && error.message ? error.message : t('settings.saveFailed')),
      )
      .finally(() => setSaving(false))
  }

  const handleRestart = () => {
    void restart()
  }

  const overload = status?.overload

  return (
    <div className="rounded-xl border border-border bg-card p-4">
      <div className="flex items-center justify-between gap-4">
        <div className="text-sm font-medium">{t('settings.title')}</div>
        <Switch
          checked={loaded && enabled}
          onCheckedChange={(v) => handleToggle(v === true)}
          aria-label={t('settings.enabled')}
          className="shrink-0"
        />
      </div>
      <div className="mt-2 whitespace-pre-line text-xs text-muted-foreground">{t('settings.description')}</div>

      <div className="mt-3 flex items-center gap-2">
        <span className="text-xs text-muted-foreground">{t('settings.threshold')}</span>
        <Input
          className="w-20"
          value={percent}
          inputMode="numeric"
          onChange={(event) => setPercent(event.target.value)}
          aria-label={t('settings.threshold')}
        />
        <span className="text-xs text-muted-foreground">{t('settings.thresholdUnit')}</span>
        <Button size="sm" variant="outline" onClick={savePercent} disabled={saving}>
          {t('common:action.save')}
        </Button>
      </div>
      <div className="mt-2 text-xs text-muted-foreground">{t('settings.thresholdHint')}</div>

      {overload ? (
        <div className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
          <span>
            {t('settings.current', {
              percent: overload.memoryPercent,
              heap: formatBytes(overload.heapInuseBytes),
              total: formatBytes(overload.totalMemoryBytes),
            })}
          </span>
          <span>{t('settings.limit', { limit: formatBytes(status?.memoryLimitBytes ?? 0) })}</span>
        </div>
      ) : null}

      <div className="mt-3 flex items-center gap-2">
        <Button size="sm" variant="outline" onClick={handleRestart} disabled={restarting}>
          <AppIcon name="refresh" size={16} />
          {restarting ? t('overload.restarting') : t('settings.restart')}
        </Button>
        <span className="text-xs text-muted-foreground">{t('settings.restartHint')}</span>
      </div>
    </div>
  )
}
