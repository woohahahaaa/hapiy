import type { ComponentProps, ReactNode } from "react"
import { Button } from "@/components/ui/button"
import { PopoverContent } from "@/components/ui/popover"
import { cn } from "@/lib/utils"

// DropdownList — 通用列表下拉内容：一列可滚动的选项，下面可带一句提示文字
// 和一个整宽操作按钮（如「应用到所有」）。
// 触发器（按钮、可编辑输入框等）由调用方自己提供：两者的布局和交互差别太大
// （输入框需要在 blur 时提交、失焦判定要豁免锚点元素），所以这里只统一弹出
// 面板本身，不接管触发行为。
export type DropdownListOption = {
  readonly value: string
  readonly label: ReactNode
  readonly onSelect: () => void
}

export type DropdownListProps = ComponentProps<typeof PopoverContent> & {
  readonly options: readonly DropdownListOption[]
  // 选项区下方的一句提示文字。
  readonly hint?: ReactNode
  // 面板底部的操作按钮（整宽 outline），如「应用到所有」。
  readonly action?: {
    readonly label: ReactNode
    readonly onClick: () => void
  }
  // 选项区的高度上限/布局微调；默认 max-h-48。
  readonly listClassName?: string
}

export function DropdownList({ options, hint, action, listClassName, className, ...props }: DropdownListProps) {
  return (
    <PopoverContent className={cn("flex flex-col gap-2 p-2", className)} {...props}>
      <div className={cn("flex max-h-48 flex-col gap-0.5 overflow-y-auto", listClassName)}>
        {options.map((option) => (
          <Button
            key={option.value}
            type="button"
            variant="ghost"
            size="sm"
            className="justify-start font-normal"
            // 阻止按下时触发器（可编辑输入框）失焦：由 onSelect 自己决定是否收起。
            onMouseDown={(event) => event.preventDefault()}
            onClick={option.onSelect}
          >
            {option.label}
          </Button>
        ))}
      </div>
      {hint != null && <p className="text-xs text-muted-foreground">{hint}</p>}
      {action && (
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="w-full"
          onMouseDown={(event) => event.preventDefault()}
          onClick={action.onClick}
        >
          {action.label}
        </Button>
      )}
    </PopoverContent>
  )
}
