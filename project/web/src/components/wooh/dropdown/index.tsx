import {
  useId,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from 'react'
import { AppIcon } from '@/components/wooh/AppIcon'
import { Checkbox } from '@/components/wooh/checkbox'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from '@/components/wooh/tooltip'
import { cn } from '@/lib/utils'

export type DropdownOption = {
  readonly value: string
  readonly label: ReactNode
  /** 搜索用的纯文本；label 不是字符串时按需提供。 */
  readonly searchText?: string
  readonly group?: string
  readonly icon?: ReactNode
  readonly description?: ReactNode
  readonly trailing?: ReactNode
  readonly disabled?: boolean
  readonly className?: string
}

export type DropdownAction = {
  readonly label: ReactNode
  readonly onClick: () => void
  readonly icon?: ReactNode
  readonly variant?: 'outline' | 'ghost'
  readonly disabled?: boolean
  readonly className?: string
}

export type DropdownValue = string | readonly string[] | null | undefined

type DropdownCommonProps = {
  readonly options?: readonly DropdownOption[]
  /** 自定义内容区（菜单、加载失败等），提供时替代 options 列表。 */
  readonly children?: ReactNode
  readonly placeholder?: ReactNode
  /** 自定义默认触发器里展示的内容（值文案、快照数字等）。 */
  readonly renderValue?: (state: {
    readonly selectedOptions: readonly DropdownOption[]
    readonly value: DropdownValue
    readonly open: boolean
  }) => ReactNode
  /** 完全自定义触发器元素（需为单个可接收 ref 的按钮类元素）。 */
  readonly trigger?: ReactNode
  readonly tooltip?: ReactNode
  readonly tooltipClassName?: string
  readonly size?: 'sm' | 'default'
  readonly className?: string
  readonly contentClassName?: string
  readonly listClassName?: string
  readonly align?: 'start' | 'center' | 'end'
  readonly side?: 'top' | 'bottom' | 'left' | 'right'
  readonly sideOffset?: number
  readonly matchTriggerWidth?: boolean
  readonly disabled?: boolean
  readonly invalid?: boolean
  readonly loading?: boolean
  readonly loadingText?: ReactNode
  readonly searchable?: boolean
  readonly searchPlaceholder?: string
  readonly onSearchChange?: (query: string) => void
  readonly emptyText?: ReactNode
  readonly header?: ReactNode
  readonly hint?: ReactNode
  readonly actions?: readonly DropdownAction[]
  readonly onOpenChange?: (open: boolean) => void
  readonly open?: boolean
  readonly defaultOpen?: boolean
  readonly id?: string
  readonly ariaLabel?: string
  readonly title?: string
  readonly renderOption?: (option: DropdownOption, state: { selected: boolean; active: boolean }) => ReactNode
}

export type SingleDropdownProps = DropdownCommonProps & {
  readonly value?: string | null
  readonly onValueChange?: (value: string) => void
  readonly multiple?: false
  readonly selectionIndicator?: 'check' | 'none'
}

export type MultiDropdownProps = DropdownCommonProps & {
  readonly value?: readonly string[]
  readonly onValueChange?: (value: string[]) => void
  readonly multiple: true
  readonly selectionIndicator?: 'check' | 'checkbox' | 'none'
}

export type DropdownProps = SingleDropdownProps | MultiDropdownProps

type DropdownInternalProps = Omit<DropdownCommonProps, 'selectionIndicator'> & {
  readonly value?: DropdownValue
  readonly onValueChange?: (value: string | string[]) => void
  readonly multiple?: boolean
  readonly selectionIndicator?: 'check' | 'checkbox' | 'none'
}

const EMPTY_OPTIONS: readonly DropdownOption[] = []

function optionText(option: DropdownOption): string {
  if (option.searchText !== undefined) return option.searchText
  return typeof option.label === 'string' || typeof option.label === 'number'
    ? String(option.label)
    : ''
}

// Dropdown — 全站统一的下拉组件。简单单选、多选、带搜索/提示/底部操作按钮、
// 自定义触发器和自定义列表内容都在这一层统一，业务代码不再直接拼
// Select / Button + Popover。
export function Dropdown(props: DropdownProps) {
  const input = props as DropdownInternalProps
  const {
    value,
    onValueChange,
    options,
    children,
    placeholder,
    renderValue,
    trigger,
    tooltip,
    tooltipClassName,
    size = 'default',
    className,
    contentClassName,
    listClassName,
    align = 'start',
    side,
    sideOffset = 4,
    matchTriggerWidth = true,
    multiple = false,
    disabled = false,
    invalid = false,
    loading = false,
    loadingText,
    searchable = false,
    searchPlaceholder,
    onSearchChange,
    emptyText,
    header,
    hint,
    actions,
    onOpenChange,
    open: controlledOpen,
    defaultOpen = false,
    id,
    ariaLabel,
    title,
    selectionIndicator,
    renderOption,
  } = input
  const baseId = useId()
  const listId = `${baseId}-list`
  const [uncontrolledOpen, setUncontrolledOpen] = useState(defaultOpen)
  const isOpen = controlledOpen ?? uncontrolledOpen
  const [query, setQuery] = useState('')
  const [activeIndex, setActiveIndex] = useState(-1)
  const listRef = useRef<HTMLDivElement | null>(null)
  const searchRef = useRef<HTMLInputElement | null>(null)
  const typeaheadRef = useRef({ text: '', at: 0 })

  const optionList = options ?? EMPTY_OPTIONS
  const selectedValues = useMemo<string[]>(() => {
    if (Array.isArray(value)) return value.filter((v): v is string => typeof v === 'string')
    return typeof value === 'string' ? [value] : []
  }, [value])
  const selectedOptions = useMemo(
    () => optionList.filter((option) => selectedValues.includes(option.value)),
    [optionList, selectedValues],
  )
  const hasValue = selectedOptions.length > 0 || selectedValues.some((item) => item !== '')

  const normalizedQuery = query.trim().toLowerCase()
  const visibleOptions = useMemo(
    () =>
      optionList
        .map((option, index) => ({ option, index }))
        .filter(({ option }) => normalizedQuery === '' || optionText(option).toLowerCase().includes(normalizedQuery)),
    [optionList, normalizedQuery],
  )

  const hasCustomContent = children != null

  const setOpen = (next: boolean) => {
    if (controlledOpen === undefined) setUncontrolledOpen(next)
    if (!next) setQuery('')
    setActiveIndex(-1)
    onOpenChange?.(next)
  }

  const selectOption = (option: DropdownOption) => {
    if (option.disabled) return
    if (multiple) {
      const current = Array.isArray(value) ? value : []
      const next = current.includes(option.value)
        ? current.filter((item) => item !== option.value)
        : [...current, option.value]
      onValueChange?.(next)
      return
    }
    onValueChange?.(option.value)
    setOpen(false)
  }

  const enabledIndexes = useMemo(
    () =>
      visibleOptions
        .map(({ option }, index) => (option.disabled ? -1 : index))
        .filter((index) => index >= 0),
    [visibleOptions],
  )

  const moveActive = (delta: number | 'first' | 'last') => {
    if (enabledIndexes.length === 0) return
    if (delta === 'first') {
      setActiveIndex(enabledIndexes[0])
      return
    }
    if (delta === 'last') {
      setActiveIndex(enabledIndexes[enabledIndexes.length - 1])
      return
    }
    const position = enabledIndexes.indexOf(activeIndex)
    const nextPosition =
      position < 0
        ? delta > 0
          ? 0
          : enabledIndexes.length - 1
        : (position + delta + enabledIndexes.length) % enabledIndexes.length
    setActiveIndex(enabledIndexes[nextPosition])
  }

  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (hasCustomContent) return
    if (event.key === 'ArrowDown') {
      event.preventDefault()
      moveActive(1)
    } else if (event.key === 'ArrowUp') {
      event.preventDefault()
      moveActive(-1)
    } else if (event.key === 'Home') {
      event.preventDefault()
      moveActive('first')
    } else if (event.key === 'End') {
      event.preventDefault()
      moveActive('last')
    } else if (event.key === 'Enter') {
      const entry = visibleOptions[activeIndex]
      if (entry && !entry.option.disabled) {
        event.preventDefault()
        selectOption(entry.option)
      }
    } else if (
      event.key.length === 1 &&
      !event.metaKey &&
      !event.ctrlKey &&
      !event.altKey &&
      !searchable &&
      !(event.target instanceof HTMLInputElement)
    ) {
      const now = Date.now()
      const buffer = now - typeaheadRef.current.at > 700 ? event.key : typeaheadRef.current.text + event.key
      typeaheadRef.current = { text: buffer, at: now }
      const needle = buffer.toLowerCase()
      const start = activeIndex >= 0 ? activeIndex + 1 : 0
      const ordered = [...visibleOptions.slice(start), ...visibleOptions.slice(0, start)]
      const match = ordered.find(
        ({ option }) => !option.disabled && optionText(option).toLowerCase().startsWith(needle),
      )
      if (match) {
        const matchIndex = visibleOptions.findIndex((entry) => entry.index === match.index)
        if (matchIndex >= 0) setActiveIndex(matchIndex)
      }
    }
  }

  const handleOpenChange = (next: boolean) => {
    if (next && !hasCustomContent && !loading) {
      const selectedIndex = visibleOptions.findIndex(
        ({ option }) => !option.disabled && selectedValues.includes(option.value),
      )
      const firstEnabled = visibleOptions.findIndex(({ option }) => !option.disabled)
      setActiveIndex(selectedIndex >= 0 ? selectedIndex : firstEnabled)
    }
    setOpen(next)
  }

  const handleSearchChange = (next: string) => {
    setQuery(next)
    setActiveIndex(-1)
    onSearchChange?.(next)
  }

  const defaultTrigger = (
    <button
      type="button"
      id={id}
      disabled={disabled}
      aria-label={ariaLabel}
      aria-haspopup="listbox"
      aria-expanded={isOpen}
      aria-controls={isOpen ? listId : undefined}
      title={title}
      data-slot="dropdown-trigger"
      data-size={size}
      className={cn(
        'nodrag nopan flex w-fit items-center justify-between gap-1.5 rounded-lg border border-input bg-transparent py-2 pr-2 pl-2.5 text-xs whitespace-nowrap transition-colors outline-none select-none focus-visible:border-ring focus-visible:ring-1 focus-visible:ring-ring/50 disabled:cursor-not-allowed disabled:opacity-50 dark:bg-input/30 dark:hover:bg-input/50',
        size === 'sm' ? 'h-7' : 'h-8',
        invalid && 'border-destructive ring-1 ring-destructive/30',
        className,
      )}
    >
      <span
        className={cn(
          'flex min-w-0 flex-1 items-center gap-1.5 truncate text-left',
          !hasValue && !renderValue && 'text-muted-foreground',
        )}
      >
        {renderValue
          ? renderValue({ selectedOptions, value, open: isOpen })
          : hasValue
            ? multiple
              ? selectedOptions.length > 0
                ? selectedOptions.map((option, index) => (
                    <span key={`${option.value}-${index}`} className="truncate">
                      {index > 0 ? '、' : ''}
                      {option.label}
                    </span>
                  ))
                : selectedValues.join('、')
              : (selectedOptions[0]?.label ?? selectedValues[0])
            : placeholder}
      </span>
      <AppIcon
        name="expand_more"
        className="pointer-events-none shrink-0 text-muted-foreground"
        size={16}
      />
    </button>
  )

  const triggerNode = trigger ?? defaultTrigger

  const interactiveTrigger = tooltip ? (
    <TooltipProvider delayDuration={200}>
      <Tooltip>
        <TooltipTrigger asChild onFocus={(event) => event.preventDefault()}>
          <PopoverTrigger asChild>{triggerNode}</PopoverTrigger>
        </TooltipTrigger>
        <TooltipContent
          side="bottom"
          align="start"
          className={cn('max-w-none flex-col items-start gap-0.5', tooltipClassName)}
        >
          {tooltip}
        </TooltipContent>
      </Tooltip>
    </TooltipProvider>
  ) : (
    <PopoverTrigger asChild>{triggerNode}</PopoverTrigger>
  )

  const indicator = selectionIndicator ?? (multiple ? 'checkbox' : 'check')
  const hasListContent = hasCustomContent || (!loading && visibleOptions.length > 0)
  const showEmpty = !hasCustomContent && !loading && visibleOptions.length === 0 && emptyText != null

  return (
    <Popover open={isOpen} onOpenChange={handleOpenChange}>
      {interactiveTrigger}
      <PopoverContent
        align={align}
        side={side}
        sideOffset={sideOffset}
        className={cn(
          'flex w-auto min-w-36 flex-col p-1 outline-none',
          matchTriggerWidth && 'min-w-(--radix-popover-trigger-width)',
          contentClassName,
        )}
        onOpenAutoFocus={(event) => {
          event.preventDefault()
          if (searchable) searchRef.current?.focus()
          else listRef.current?.focus()
        }}
        onKeyDown={handleKeyDown}
        onClick={(event) => event.stopPropagation()}
      >
        {header != null && (
          <div className="px-2 py-1 text-[11px] text-muted-foreground">{header}</div>
        )}
        {searchable && (
          <div className="relative px-0.5 pb-1">
            <AppIcon
              name="search"
              size={14}
              className="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-muted-foreground"
            />
            <Input
              ref={searchRef}
              value={query}
              onChange={(event) => handleSearchChange(event.target.value)}
              placeholder={searchPlaceholder}
              className="h-7 pl-7 text-xs"
            />
          </div>
        )}
        {loading ? (
          <div className="flex items-center justify-center gap-1.5 px-2 py-2 text-xs text-muted-foreground">
            <AppIcon name="progress_activity" size={12} className="animate-spin" />
            {loadingText}
          </div>
        ) : hasCustomContent ? (
          <div ref={listRef} tabIndex={-1} className={cn('min-h-0 outline-none', listClassName)}>
            {children}
          </div>
        ) : (
          <div
            ref={listRef}
            id={listId}
            role="listbox"
            aria-multiselectable={multiple || undefined}
            aria-activedescendant={
              activeIndex >= 0 && visibleOptions[activeIndex]
                ? `${baseId}-option-${visibleOptions[activeIndex].index}`
                : undefined
            }
            tabIndex={-1}
            className={cn('max-h-60 overflow-y-auto outline-none', listClassName)}
          >
            {visibleOptions.map(({ option, index }, visibleIndex) => {
              const selected = selectedValues.includes(option.value)
              const active = visibleIndex === activeIndex
              const previousGroup = visibleIndex > 0 ? visibleOptions[visibleIndex - 1].option.group : undefined
              const showGroup = option.group !== undefined && option.group !== previousGroup
              return (
                <div key={`${option.value}-${index}`}>
                  {showGroup && (
                    <div className="px-2 pt-1.5 pb-1 text-[11px] text-muted-foreground">{option.group}</div>
                  )}
                  <div
                    id={`${baseId}-option-${index}`}
                    role="option"
                    aria-selected={selected}
                    aria-disabled={option.disabled || undefined}
                    onMouseDown={(event) => event.preventDefault()}
                    onMouseMove={() => {
                      if (!option.disabled && activeIndex !== visibleIndex) setActiveIndex(visibleIndex)
                    }}
                    onClick={() => selectOption(option)}
                    className={cn(
                      'relative flex w-full cursor-default items-center gap-2 rounded-md py-2 pr-8 pl-2 text-left text-xs outline-hidden select-none transition-colors',
                      active && 'bg-accent text-accent-foreground',
                      selected && 'font-medium',
                      option.disabled && 'pointer-events-none opacity-50',
                      option.className,
                    )}
                  >
                    {indicator === 'checkbox' && (
                      <Checkbox
                        checked={selected}
                        aria-hidden
                        tabIndex={-1}
                        className="pointer-events-none"
                      />
                    )}
                    {option.icon != null && <span className="shrink-0">{option.icon}</span>}
                    <span className="min-w-0 flex-1">
                      {renderOption ? (
                        renderOption(option, { selected, active })
                      ) : (
                        <>
                          <span className="block truncate">{option.label}</span>
                          {option.description != null && (
                            <span className="mt-0.5 block truncate text-[11px] text-muted-foreground">
                              {option.description}
                            </span>
                          )}
                        </>
                      )}
                    </span>
                    {option.trailing != null && <span className="shrink-0">{option.trailing}</span>}
                    {indicator === 'check' && selected && (
                      <span className="pointer-events-none absolute right-2 flex size-4 items-center justify-center">
                        <AppIcon name="check" size={16} />
                      </span>
                    )}
                  </div>
                </div>
              )
            })}
            {showEmpty && (
              <div className="px-2 py-2 text-xs text-muted-foreground">{emptyText}</div>
            )}
          </div>
        )}
        {hint != null && <p className="px-2 py-1 text-xs text-muted-foreground">{hint}</p>}
        {actions != null && actions.length > 0 && (
          <div
            className={cn(
              'flex flex-col gap-1',
              (hasListContent || showEmpty || loading) && 'mt-0.5 border-t border-border pt-1',
            )}
          >
            {actions.map((action, index) => (
              <Button
                key={index}
                type="button"
                variant={action.variant ?? 'outline'}
                size="sm"
                disabled={action.disabled}
                className={cn(
                  'w-full',
                  action.variant === 'ghost' && 'justify-start font-normal',
                  action.className,
                )}
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => {
                  action.onClick()
                  setOpen(false)
                }}
              >
                {action.icon}
                {action.label}
              </Button>
            ))}
          </div>
        )}
      </PopoverContent>
    </Popover>
  )
}
