/**
 * Menu:下拉菜单(Radix DropdownMenu 组合封装)。
 * 组合导出:Menu(Root)/ MenuTrigger / MenuContent / MenuItem / MenuLabel / MenuSeparator。
 * 键盘导航、typeahead、焦点管理由 Radix 保证。
 * 动效:pop-in / pop-out,transform-origin 对齐触发点(Radix 变量);
 * 定位 transform 由 Radix popper wrapper 独占,动画只写在 Content(§4.3)。
 */
import { DropdownMenu as DropdownMenuPrimitive } from 'radix-ui'
import type { LucideIcon } from 'lucide-react'
import type { ComponentPropsWithRef } from 'react'
import { cn } from '../../lib/cn'
import { Icon } from '../../lib/icon'

export const Menu = DropdownMenuPrimitive.Root
export const MenuTrigger = DropdownMenuPrimitive.Trigger

export type MenuContentProps = ComponentPropsWithRef<typeof DropdownMenuPrimitive.Content>

export function MenuContent({ ref, className, style, sideOffset = 6, collisionPadding = 8, ...props }: MenuContentProps) {
  return (
    <DropdownMenuPrimitive.Portal>
      <DropdownMenuPrimitive.Content
        ref={ref}
        sideOffset={sideOffset}
        collisionPadding={collisionPadding}
        className={cn(
          'z-dropdown min-w-44 max-h-(--radix-dropdown-menu-content-available-height) max-w-(--radix-dropdown-menu-content-available-width) overflow-y-auto overscroll-contain rounded-lg border border-line bg-surface p-1 shadow-md',
          'animate-pop-in data-[state=closed]:animate-pop-out',
          className
        )}
        /* 动态定位值:缩放原点跟随触发源(Radix 计算),属定位计算允许内联 */
        style={{ transformOrigin: 'var(--radix-dropdown-menu-content-transform-origin)', ...style }}
        {...props}
      />
    </DropdownMenuPrimitive.Portal>
  )
}

export interface MenuItemProps extends ComponentPropsWithRef<typeof DropdownMenuPrimitive.Item> {
  /** 项前置图标(Lucide),统一经 Icon 封装渲染 */
  icon?: LucideIcon
  /**
   * 危险项:删除/登出等破坏性操作。冷红(danger)呈现;
   * 使用时必须与普通项之间用 MenuSeparator 分隔成组,防止误触(§5.1)。
   */
  danger?: boolean
}

export function MenuItem({ ref, icon, danger = false, className, children, ...props }: MenuItemProps) {
  return (
    <DropdownMenuPrimitive.Item
      ref={ref}
      className={cn(
        'flex cursor-default select-none items-center gap-2 rounded-md px-2.5 py-1.5 text-sm',
        'transition-colors duration-fast focus-visible:-outline-offset-2',
        'data-[disabled]:pointer-events-none data-[disabled]:opacity-50',
        danger
          ? 'text-danger data-[highlighted]:bg-danger-bg'
          : 'text-ink data-[highlighted]:bg-surface-hover',
        className
      )}
      {...props}
    >
      {icon ? <Icon icon={icon} size="sm" /> : null}
      {children}
    </DropdownMenuPrimitive.Item>
  )
}

/** MenuLabel:分组标签,不可交互 */
export function MenuLabel({ ref, className, ...props }: ComponentPropsWithRef<typeof DropdownMenuPrimitive.Label>) {
  return (
    <DropdownMenuPrimitive.Label
      ref={ref}
      className={cn('px-2.5 py-1.5 text-xs text-ink-sub', className)}
      {...props}
    />
  )
}

/** MenuSeparator:分组分隔线;危险项组与普通项组之间必用 */
export function MenuSeparator({ ref, className, ...props }: ComponentPropsWithRef<typeof DropdownMenuPrimitive.Separator>) {
  return (
    <DropdownMenuPrimitive.Separator
      ref={ref}
      className={cn('my-1 h-px bg-line', className)}
      {...props}
    />
  )
}
