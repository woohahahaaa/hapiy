import { Children, createContext, isValidElement, useContext, type ReactNode } from 'react'
import { AppIcon } from '@/components/wooh/AppIcon'
import { PageHeader } from '@/components/wooh/PageHeader'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { cn } from '@/lib/utils'

const SoleGroupContext = createContext(false)

type SettingsPageProps = {
  title?: string
  description?: string
  children: ReactNode
  contentClassName?: string
}

/**
 * Settings page shell. When the page renders exactly one SettingsGroup the
 * group drops its card and title: the page header already names the page, so
 * repeating it inside a card only adds noise.
 */
export function SettingsPage({ title, description, children, contentClassName }: SettingsPageProps) {
  const items = Children.toArray(children)
  const groupCount = items.filter(
    (child) => isValidElement(child) && child.type === SettingsGroup,
  ).length
  const soleGroup = groupCount === 1 && items.length === 1

  return (
    <div className="flex h-full flex-col">
      <PageHeader title={title} description={description} />
      <div className={cn('flex-1 overflow-auto p-6', contentClassName)}>
        <SoleGroupContext.Provider value={soleGroup}>{children}</SoleGroupContext.Provider>
      </div>
    </div>
  )
}

type SettingsGroupProps = {
  title?: ReactNode
  description?: ReactNode
  icon?: string
  children: ReactNode
  className?: string
  contentClassName?: string
}

/**
 * One group of settings. A page with several groups renders each as a card;
 * a page with only one group renders the content bare (description kept as an
 * intro line) because the card header would repeat the page header.
 */
export function SettingsGroup({
  title,
  description,
  icon,
  children,
  className,
  contentClassName,
}: SettingsGroupProps) {
  const soleGroup = useContext(SoleGroupContext)

  if (soleGroup) {
    return (
      <section className={cn('flex flex-col gap-4', className)}>
        {description && (
          <p className="max-w-xl text-sm text-muted-foreground">{description}</p>
        )}
        <div className={contentClassName}>{children}</div>
      </section>
    )
  }

  return (
    <Card className={className}>
      {(title || description) && (
        <CardHeader>
          {title && (
            <CardTitle className="flex items-center gap-2 text-base">
              {icon && <AppIcon name={icon} size={16} />}
              {title}
            </CardTitle>
          )}
          {description && <CardDescription>{description}</CardDescription>}
        </CardHeader>
      )}
      <CardContent className={contentClassName}>{children}</CardContent>
    </Card>
  )
}
