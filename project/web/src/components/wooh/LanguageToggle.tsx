import { useTranslation } from 'react-i18next'

import { Button } from "@/components/ui/button"
import { AppIcon } from "@/components/wooh/AppIcon"
import { Dropdown } from "@/components/wooh/dropdown"
import { useLanguage } from "@/i18n/language-context"
import { SUPPORTED_LANGUAGES, type Language } from "@/i18n/languages"

interface LanguageToggleProps {
  className?: string
  size?: "icon-sm" | "icon" | "icon-xs"
}

const LANGUAGE_LABEL_KEY: Record<Language, string> = {
  zh: 'language.zh',
  en: 'language.en',
}

export function LanguageToggle({ className, size = "icon-sm" }: LanguageToggleProps) {
  const { t } = useTranslation('common')
  const { language, setLanguage } = useLanguage()

  return (
    <Dropdown
      value={language}
      onValueChange={(next) => setLanguage(next as Language)}
      align="center"
      side="bottom"
      sideOffset={6}
      selectionIndicator="check"
      options={SUPPORTED_LANGUAGES.map((lng) => ({
        value: lng,
        label: t(LANGUAGE_LABEL_KEY[lng]),
      }))}
      trigger={
        <Button
          data-sidebar="language-toggle"
          data-slot="language-toggle"
          variant="ghost"
          size={size}
          className={className}
          aria-label={t('language.switch')}
          title={t('language.switch')}
        >
          <AppIcon name="translate" size={16} />
        </Button>
      }
    />
  )
}
