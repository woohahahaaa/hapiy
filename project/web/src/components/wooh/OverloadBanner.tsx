import { useTranslation } from 'react-i18next'

import { AppIcon } from '@/components/wooh/AppIcon'
import { Button } from '@/components/ui/button'
import { useSystemStatus } from '@/lib/system'

// OverloadBanner sits above every page in the shell and only appears while the
// backend's memory guard is rejecting relay requests. It states the reason and
// offers the way out (restart), because the dashboard itself stays reachable
// when the guard trips and a 503 on its own says nothing.
export function OverloadBanner() {
  const { t } = useTranslation('system')
  const { status, restart, restarting } = useSystemStatus()
  const overload = status?.overload

  if (!overload?.overloaded) {
    return null
  }

  const reason =
    overload.reason === 'too_many_active_requests'
      ? t('overload.reasonActive', {
          active: overload.activeRequests,
          max: overload.maxActiveRequests,
        })
      : t('overload.reasonMemory', {
          percent: overload.memoryPercent,
          threshold: overload.memoryThreshold,
        })

  const handleRestart = () => {
    void restart()
  }

  return (
    <div
      role="alert"
      className="flex flex-wrap items-center gap-x-3 gap-y-2 border-b border-destructive/30 bg-destructive/10 px-4 py-2.5 text-xs text-destructive"
    >
      <AppIcon name="warning" size={16} className="shrink-0" fill="currentColor" />
      <span className="font-medium">{t('overload.title')}</span>
      <span className="min-w-0 flex-1 break-words text-destructive/90">
        {reason} {t('overload.hint')}
      </span>
      <Button size="sm" variant="outline" onClick={handleRestart} disabled={restarting}>
        {restarting ? t('overload.restarting') : t('overload.restart')}
      </Button>
    </div>
  )
}
