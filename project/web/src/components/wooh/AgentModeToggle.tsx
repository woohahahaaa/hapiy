import { useTranslation } from 'react-i18next'
import { cn } from '@/lib/utils'
import type { ChatSendMode } from '@/lib/dashboard-api'

export type AgentModeToggleProps = {
  readonly mode: ChatSendMode
  readonly onChange: (next: ChatSendMode) => void
}

type ModeOption = {
  readonly value: ChatSendMode
  readonly labelKey: 'modeChat' | 'modeExecute'
  readonly hintKey: 'modeChatHint' | 'modeExecuteHint'
}

const MODES: readonly ModeOption[] = [
  { value: 'chat', labelKey: 'modeChat', hintKey: 'modeChatHint' },
  { value: 'execute', labelKey: 'modeExecute', hintKey: 'modeExecuteHint' },
]

// AgentModeToggle is the two-mode switch in the composer. "Chat" is read-only:
// the turn may look things up and answer, but the backend withholds every write
// tool. "Execute" keeps the full console agent, which can carry out changes
// through the UI.
export function AgentModeToggle({ mode, onChange }: AgentModeToggleProps) {
  const { t } = useTranslation('agentPanel')

  return (
    <div
      role="group"
      aria-label={t('modeLabel')}
      className="flex h-7 items-center gap-0.5 rounded-lg bg-muted p-0.5"
    >
      {MODES.map((option) => {
        const active = mode === option.value
        return (
          <button
            key={option.value}
            type="button"
            aria-pressed={active}
            title={t(option.hintKey)}
            onClick={() => onChange(option.value)}
            className={cn(
              'h-6 rounded-md px-2 text-[11px] whitespace-nowrap transition-colors',
              active
                ? 'bg-background font-medium text-foreground shadow-sm'
                : 'text-muted-foreground hover:text-foreground',
            )}
          >
            {t(option.labelKey)}
          </button>
        )
      })}
    </div>
  )
}
