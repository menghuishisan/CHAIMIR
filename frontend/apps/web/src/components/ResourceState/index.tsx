import type { ReactNode } from 'react'
import { RefreshCw, type LucideIcon } from 'lucide-react'
import { Button, Empty, Skeleton, cn } from '@chaimir/ui'
import type { AsyncResourceState } from '../../hooks/useAsyncResource'
import { RESOURCE_LOAD_FAILED_MESSAGE, traceHintText } from '../../utils/userFacingError'

export interface ResourceStateProps<T> {
  /** 只消费资源展示状态,刷新次数由列表与统计自行绑定。 */
  resource: Pick<AsyncResourceState<T>, 'status' | 'data' | 'error' | 'reload'>
  /** 空态图标(Lucide) */
  emptyIcon: LucideIcon
  /** 空态标题:说明这里本该有什么 */
  emptyTitle: string
  /** 空态说明:为什么是空的、可以做什么 */
  emptyDescription: string
  /** 空态行动按钮(可选,如「用邀请码加入课程」) */
  emptyAction?: ReactNode
  /** 加载骨架:默认按列表形态渲染,复杂页面可传入与真实内容同形的骨架 */
  skeleton?: ReactNode
  /** 数据就绪后的渲染;仅在 success 时调用 */
  children: (data: T) => ReactNode
}

/**
 * ResourceState 展示加载、空数据、失败和成功结果。
 * 资源边界已转换用户向错误文案；报障编号只展示后端签发的 trace_id。
 */
export function ResourceState<T>({
  resource,
  emptyIcon,
  emptyTitle,
  emptyDescription,
  emptyAction,
  skeleton,
  children,
}: ResourceStateProps<T>) {
  if (resource.status === 'loading') {
    return (
      <>
        {skeleton ?? (
          <div className="flex flex-col gap-3">
            <Skeleton variant="block" />
            <Skeleton variant="line" lines={3} />
          </div>
        )}
      </>
    )
  }

  if (resource.status === 'error') {
    return (
      <ResourceError
        message={resource.error?.message ?? RESOURCE_LOAD_FAILED_MESSAGE}
        traceId={resource.error?.traceId}
        onRetry={resource.reload}
      />
    )
  }

  if (resource.status === 'empty') {
    return (
      <Empty
        icon={emptyIcon}
        title={emptyTitle}
        description={emptyDescription}
        action={emptyAction}
      />
    )
  }

  return <>{resource.data === null ? null : children(resource.data)}</>
}

const ERROR_SURFACE = {
  page: { layout: 'gap-3 px-6 py-12', message: 'text-base text-ink' },
  popover: { layout: 'gap-3 px-4 py-8', message: 'text-sm text-ink-sub' },
  immersive: { layout: 'gap-2 py-3', message: 'text-sm text-on-dark' },
}

export interface ResourceErrorProps {
  /** 用户向失败文案 */
  message: string
  /** 后端签发的报障编号;不存在时不显示编号 */
  traceId?: string
  onRetry: () => void
  surface?: keyof typeof ERROR_SURFACE
}

/** ResourceError 展示读取失败原因、服务端报障编号和重试入口。 */
export function ResourceError({ message, traceId, onRetry, surface = 'page' }: ResourceErrorProps) {
  const onDark = surface === 'immersive'
  const style = ERROR_SURFACE[surface]
  return (
    <div
      role="alert"
      aria-live="assertive"
      className={cn('flex flex-col items-center text-center', style.layout)}
    >
      <p className={cn('max-w-full break-words', style.message)}>{message}</p>
      {traceId ? (
        <p className={'break-all font-mono text-xs ' + (onDark ? 'text-on-dark-sub' : 'text-ink-sub')}>{traceHintText(traceId)}</p>
      ) : null}
      <Button
        variant={onDark ? 'on-dark' : 'outline'}
        size={surface === 'popover' ? 'sm' : undefined}
        leftIcon={RefreshCw}
        onClick={onRetry}
      >
        重新加载
      </Button>
    </div>
  )
}
