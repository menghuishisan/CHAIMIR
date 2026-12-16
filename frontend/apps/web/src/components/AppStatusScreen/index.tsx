// AppStatusScreen 是壳层场景的全屏/区块状态屏:
// 供路由守卫校验、403/404、页面出错等场景复用,统一图标 + 标题 + 说明 + 动作的层级。
// 默认铺在墨色底层(没有壳、或沉浸壳);日常壳里只换掉内容区时铺在宣纸纸面上,导航与顶栏照常留着。

import { useEffect, useRef, type ReactNode } from 'react'
import type { LucideIcon } from 'lucide-react'
import { Icon, cn } from '@chaimir/ui'
import { handOffRemovedFocus } from '../../utils/handOffRemovedFocus'
import { traceHintText } from '../../utils/userFacingError'

/** 状态语气:accent 用于进行中/中性状态,danger 用于失败(错误不用品牌色,规范 §6.7 D)。 */
type AppStatusTone = 'accent' | 'danger'

export type AppStatusPlacement = 'page' | 'immersive' | 'content'
type AppStatusSurface = 'substrate' | 'paper'

export interface AppStatusScreenProps {
  icon: LucideIcon
  /** 图标是否旋转(仅用于「正在进行」类状态,属加载指示) */
  spinning?: boolean
  /** 语气,默认中性;失败态必须传 danger —— 玉色图标配「没能打开」是语义错位 */
  tone?: AppStatusTone
  title: string
  description?: string
  /** 报障编号:仅在后端提供 trace_id 时展示 */
  traceId?: string
  /** 动作插槽(按钮/链接) */
  actions?: ReactNode
  /** content 保留日常壳；immersive 接替工作台并填充沉浸布局。 */
  placement?: AppStatusPlacement
}

/** 语气 → 图标色:错误一律用独立冷红令牌(墨底用深底版本,对墨底 ≈8.9:1),不复用朱砂。 */
const TONE_ICON_CLASS: Record<AppStatusSurface, Record<AppStatusTone, string>> = {
  substrate: { accent: 'text-accent', danger: 'text-on-dark-danger' },
  paper: { accent: 'text-primary', danger: 'text-danger' },
}

/** 各层的底色与正文色、图标底盘、说明文字色 */
const SURFACE_CLASS: Record<AppStatusSurface, { root: string; badge: string; sub: string }> = {
  substrate: { root: 'bg-substrate text-on-dark', badge: 'bg-dark-elevated', sub: 'text-on-dark-sub' },
  paper: { root: 'text-ink', badge: 'bg-surface-hover', sub: 'text-ink-sub' },
}

/**
 * AppStatusScreen 渲染居中的状态信息;文案面向用户(FE-4),技术细节不外露。
 */
export function AppStatusScreen({
  icon,
  spinning,
  tone = 'accent',
  title,
  description,
  traceId,
  actions,
  placement = 'page',
}: AppStatusScreenProps) {
  const replacesMain = placement !== 'content'
  const Container = replacesMain ? 'main' : 'div'
  const surface = replacesMain ? 'substrate' : 'paper'
  const focusHeading = replacesMain && !spinning
  const headingRef = useRef<HTMLHeadingElement>(null)
  useEffect(() => {
    const heading = headingRef.current
    if (focusHeading && heading && heading.ownerDocument.activeElement === heading.ownerDocument.body) {
      heading.focus()
    }
  }, [focusHeading, title])

  const surfaceClass = SURFACE_CLASS[surface]
  return (
    <Container
      className={cn(
        'flex flex-col px-6 py-6 text-center sm:py-10',
        surfaceClass.root,
        placement === 'page' ? 'min-h-dvh' : 'min-h-0 flex-1',
        placement === 'immersive' && 'overflow-y-auto overscroll-contain',
      )}
    >
      <div className="my-auto flex shrink-0 flex-col items-center">
        <div className={cn('flex size-14 items-center justify-center rounded-full', surfaceClass.badge)}>
          <Icon
            icon={icon}
            size="lg"
            className={cn(TONE_ICON_CLASS[surface][tone], spinning && 'animate-spin')}
          />
        </div>
        <h1 ref={headingRef} tabIndex={focusHeading ? -1 : undefined} className="mt-5 text-2xl font-bold">
          {title}
        </h1>
        {description ? (
          <p className={cn('mt-2 max-w-md text-base', surfaceClass.sub)}>{description}</p>
        ) : null}
        {traceId ? (
          <p className={cn('mt-3 font-mono text-xs', surfaceClass.sub)}>{traceHintText(traceId)}</p>
        ) : null}
        {actions ? (
          <div ref={handOffRemovedFocus} className="mt-7 flex flex-wrap items-center justify-center gap-3">{actions}</div>
        ) : null}
      </div>
    </Container>
  )
}
