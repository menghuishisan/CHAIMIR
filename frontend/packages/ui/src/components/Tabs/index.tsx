import type { ComponentPropsWithoutRef } from 'react'
import { Tabs as TabsPrimitive } from 'radix-ui'
import type { LucideIcon } from 'lucide-react'
import { cn } from '../../lib/cn'
import { Icon } from '../../lib/icon'

export const Tabs = TabsPrimitive.Root

export interface TabsListProps extends ComponentPropsWithoutRef<typeof TabsPrimitive.List> {
  onDark?: boolean
}

export function TabsList({ className, onDark = false, ...props }: TabsListProps) {
  return (
    <TabsPrimitive.List
      data-on-dark={onDark || undefined}
      className={cn(
        'group/tabs flex max-w-full items-center gap-1 overflow-x-auto border-b',
        onDark ? 'border-dark-line' : 'border-line',
        className
      )}
      {...props}
    />
  )
}

export interface TabsTriggerProps extends ComponentPropsWithoutRef<typeof TabsPrimitive.Trigger> {
  /** 可选前置图标(Lucide) */
  icon?: LucideIcon
  /** 标签上的计数,如「成员 42」;未知时不传 */
  count?: number
}

/** TabsTrigger 一个选项卡标签,可带图标与数量 */
export function TabsTrigger({ icon, count, className, children, ...rest }: TabsTriggerProps) {
  return (
    <TabsPrimitive.Trigger
      className={cn(
        'inline-flex pointer-coarse:min-h-11 shrink-0 items-center gap-1.5 rounded-sm px-3 py-2.5 text-base text-ink-sub',
        'transition-colors duration-fast hover:text-ink',
        'relative data-[state=active]:font-semibold data-[state=active]:text-primary',
        'data-[state=active]:after:absolute data-[state=active]:after:inset-x-0 data-[state=active]:after:bottom-0 data-[state=active]:after:h-0.5 data-[state=active]:after:bg-primary',
        'group-data-on-dark/tabs:text-on-dark-sub group-data-on-dark/tabs:hover:text-on-dark',
        'group-data-on-dark/tabs:data-[state=active]:text-accent group-data-on-dark/tabs:data-[state=active]:after:bg-accent',
        'focus-visible:-outline-offset-2',
        'disabled:pointer-events-none disabled:opacity-50',
        className
      )}
      {...rest}
    >
      {icon && <Icon icon={icon} size="sm" />}
      {children}
      {count !== undefined && <span className="text-sm font-normal tabular-nums">{count}</span>}
    </TabsPrimitive.Trigger>
  )
}

export type TabsContentProps = ComponentPropsWithoutRef<typeof TabsPrimitive.Content>

/** TabsContent 一个选项卡的内容区 */
export function TabsContent({ className, ...rest }: TabsContentProps) {
  return (
    <TabsPrimitive.Content
      className={cn(
        'pt-4',
        className
      )}
      {...rest}
    />
  )
}
