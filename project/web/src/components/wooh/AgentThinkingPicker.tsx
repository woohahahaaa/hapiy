import { useTranslation } from 'react-i18next'
import { Dropdown } from '@/components/wooh/dropdown'
import type { ChatReasoningEffort } from '@/lib/dashboard-api'

export type AgentThinkingPickerProps = {
  readonly effort: ChatReasoningEffort
  readonly onChange: (next: ChatReasoningEffort) => void
}

type ThinkingKey = 'thinkingDefault' | 'thinkingLow' | 'thinkingMedium' | 'thinkingHigh'

const LEVELS: readonly { value: ChatReasoningEffort; key: ThinkingKey }[] = [
  { value: '', key: 'thinkingDefault' },
  { value: 'low', key: 'thinkingLow' },
  { value: 'medium', key: 'thinkingMedium' },
  { value: 'high', key: 'thinkingHigh' },
]

// AgentThinkingPicker is the composer's thinking-level chip. '' means the
// provider default; a picked level is forwarded with the turn as
// reasoning.effort, so it only affects this conversation's next messages.
export function AgentThinkingPicker({ effort, onChange }: AgentThinkingPickerProps) {
  const { t } = useTranslation('agentPanel')
  const active = LEVELS.find((level) => level.value === effort) ?? LEVELS[0]

  return (
    <Dropdown
      value={effort}
      onValueChange={(next) => onChange(next as ChatReasoningEffort)}
      align="end"
      contentClassName="w-40"
      header={t('thinkingLabel')}
      options={LEVELS.map((level) => ({ value: level.value, label: t(level.key) }))}
      trigger={
        <button
          type="button"
          aria-label={t('thinkingLabel')}
          title={t('thinkingHint')}
          className="flex h-7 items-center gap-1 rounded-lg bg-muted px-2 text-xs whitespace-nowrap text-muted-foreground transition-colors outline-none hover:bg-muted/70 hover:text-foreground focus-visible:ring-1 focus-visible:ring-ring/50"
        >
          <span className="whitespace-nowrap">
            {t('thinkingLabelColon')} {t(active.key)}
          </span>
        </button>
      }
    />
  )
}
