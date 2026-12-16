/**
 * Popover:轻量浮层面板(Radix Popover 封装)。
 * 承载筛选器、快捷设置等小块交互内容;必读信息与复杂流程用 Dialog。
 * 组合导出 Root、Trigger、Close、Content 和可选列表滚动区。
 * 动效:pop-in / pop-out,transform-origin 对齐触发点(Radix 变量)。
 * transform 所有权(§4.3):定位 transform 由 Radix popper wrapper 独占,
 * 动画 transform 只写在 Content 本体。
 */
import { Popover as PopoverPrimitive } from 'radix-ui'
import type { ComponentPropsWithRef, HTMLAttributes } from 'react'
import { cn } from '../../lib/cn'

export const Popover = PopoverPrimitive.Root
export const PopoverTrigger = PopoverPrimitive.Trigger
export const PopoverClose = PopoverPrimitive.Close

export type PopoverContentProps = ComponentPropsWithRef<typeof PopoverPrimitive.Content>

export function PopoverContent({ ref, className, style, align = 'center', sideOffset = 6, collisionPadding = 8, ...props }: PopoverContentProps) {
  return (
    <PopoverPrimitive.Portal>
      <PopoverPrimitive.Content
        ref={ref}
        align={align}
        sideOffset={sideOffset}
        collisionPadding={collisionPadding}
        className={cn(
          'z-dropdown flex max-h-(--radix-popover-content-available-height) max-w-(--radix-popover-content-available-width) flex-col overflow-y-auto overscroll-contain rounded-lg border border-line bg-surface p-4 text-ink shadow-md',
          'animate-pop-in data-[state=closed]:animate-pop-out',
          className
        )}
        /* 动态定位值:缩放原点跟随触发源(Radix 计算),属定位计算允许内联 */
        style={{ transformOrigin: 'var(--radix-popover-content-transform-origin)', ...style }}
        {...props}
      />
    </PopoverPrimitive.Portal>
  )
}

/** 短视口仍保留可操作的列表区域；到达列表边缘后由浮层本身承接滚动。 */
export function PopoverScrollArea({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return <div className={cn('min-h-16 max-h-96 overflow-y-auto', className)} {...props} />
}
