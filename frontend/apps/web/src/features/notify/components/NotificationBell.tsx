// NotificationBell 顶栏通知铃铛(规范 §6.3):未读角标(朱砂点)+ Radix Popover 弹出层。
// 弹出层:顶部「通知 · n 条未读」+「全部已读」,最近 5 条消息(未读圆点、标题、相对时间),底部「查看全部」。
// 公告在通知收件箱的公告标签里,不再挤进铃铛。数据全部来自 M10 notify,前端不自建通知存储;
// 弹出层只在打开时拉取(关闭状态不发请求),点条目就地标记已读并跳转对应链接。

import { useCallback, useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { Bell } from 'lucide-react'
import {
  Button,
  Empty,
  IconButton,
  ListRow,
  Popover,
  PopoverClose,
  PopoverContent,
  PopoverScrollArea,
  PopoverTrigger,
  Skeleton,
  buttonVariants,
  cn,
  toast,
} from '@chaimir/ui'
import { api } from '../../../app/api'
import { ResourceError } from '../../../components/ResourceState'
import { useNotificationInbox } from '../NotificationInboxProvider'
import { useAsyncResource } from '../../../hooks'
import { useShellOverlay } from '../../../hooks/shellNavigation'
import { formatDateTime, formatRelativeOccurrence } from '../../../utils/formatters'
import { safeInternalNavigation } from '../../../utils/browserUrl'
import { userFacingErrorMessage } from '../../../utils/userFacingError'

/** 弹出层里的消息条数:这里是「最近」摘要,全量在通知收件箱 */
const RECENT_SIZE = 5

interface NotificationBellProps {
  /** 通知收件箱路径(角色区内) */
  allPath: string
}

/**
 * NotificationBell 组合角标按钮与弹出层;未读数与弹出层数据分别读取,
 * 未读数在关闭态也需要(角标常显),弹出层数据仅在打开时读。
 */
export function NotificationBell({ allPath }: NotificationBellProps) {
  const { open, onOpenChange, onCloseAutoFocus } = useShellOverlay()
  const { unread } = useNotificationInbox()
  const unreadCount = unread.data ?? 0

  return (
    <Popover open={open} onOpenChange={onOpenChange}>
      <PopoverTrigger asChild>
        <IconButton
          variant="on-dark"
          icon={Bell}
          aria-label={unreadCount > 0 ? `通知,${unreadCount} 条未读` : '通知'}
          className="relative border-transparent"
        >
          {unreadCount > 0 ? (
            // 朱砂点:深底上的点睛,数字由 aria-label 与弹出层承载,点本身对读屏隐藏
            <span
              aria-hidden="true"
              className="pointer-events-none absolute right-1 top-1 size-2 rounded-full bg-seal"
            />
          ) : null}
        </IconButton>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-topbar-popover p-0" aria-label="通知" onCloseAutoFocus={onCloseAutoFocus}>
        <NotificationPanel allPath={allPath} unreadCount={unreadCount} onClose={() => onOpenChange(false)} />
      </PopoverContent>
    </Popover>
  )
}

interface NotificationPanelProps {
  allPath: string
  unreadCount: number
  onClose: () => void
}

/**
 * NotificationPanel 拉取最近消息;三态齐全(载/空/错),错误给报障编号与重试。
 */
function NotificationPanel({ allPath, unreadCount, onClose }: NotificationPanelProps) {
  const navigate = useNavigate()
  const { markOpened, markAllRead: markAllMessagesRead, messageRevision } = useNotificationInbox()
  const [markingAll, setMarkingAll] = useState(false)
  const recent = useAsyncResource(
    () => api.notify.getNotifications({ page: 1, size: RECENT_SIZE }).then((page) => page.list),
    [],
    undefined,
    messageRevision,
  )

  /** markAllRead 把全部消息标为已读;失败时就近提示,列表保持原样 */
  const markAllRead = useCallback(async () => {
    setMarkingAll(true)
    try {
      await markAllMessagesRead()
    } catch (error) {
      toast.error(userFacingErrorMessage(error, '暂时没能全部标为已读,请稍后重试。'))
    } finally {
      setMarkingAll(false)
    }
  }, [markAllMessagesRead])

  return (
    <>
      <div className="flex shrink-0 items-center justify-between gap-3 border-b border-line px-4 py-2.5">
        <p className="text-sm font-semibold text-ink">
          通知
          {unreadCount > 0 ? <span className="ml-1.5 font-normal text-ink-sub">· {unreadCount} 条未读</span> : null}
        </p>
        {unreadCount > 0 ? (
          <Button variant="ghost" size="sm" loading={markingAll} onClick={() => void markAllRead()}>
            全部已读
          </Button>
        ) : null}
      </div>

      <PopoverScrollArea>
        {recent.status === 'loading' && !recent.data ? (
          <div className="flex flex-col gap-3 p-4">
            <Skeleton variant="line" lines={4} />
          </div>
        ) : null}

        {recent.status === 'error' ? (
          <ResourceError resource={recent} surface="compact" />
        ) : null}

        {recent.data?.length === 0 ? (
          <Empty icon={Bell} title="还没有通知" description="作业、成绩、审核结果等消息会出现在这里。" />
        ) : null}

        {recent.data && recent.data.length > 0 ? (
          <ul className="divide-y divide-line">
            {recent.data.map((item) => (
              <li key={item.id}>
                <ListRow
                  href={safeInternalNavigation(item.link) ?? allPath}
                  onNavigate={(href) => {
                    markOpened(item)
                    onClose()
                    navigate(href)
                  }}
                  leading={
                    <span
                      aria-hidden="true"
                      className={cn('size-2 rounded-full', item.is_read ? 'bg-transparent' : 'bg-seal')}
                    />
                  }
                  title={
                    <span className={cn(item.is_read && 'font-normal text-ink-sub')}>
                      {item.title}
                      {!item.is_read ? <span className="sr-only">(未读)</span> : null}
                    </span>
                  }
                  meta={item.content}
                  trailing={
                    <time
                      dateTime={item.created_at}
                      title={formatDateTime(item.created_at)}
                      className="whitespace-nowrap text-xs text-ink-sub"
                    >
                      {formatRelativeOccurrence(item.created_at)}
                    </time>
                  }
                />
              </li>
            ))}
          </ul>
        ) : null}
      </PopoverScrollArea>

      <div className="shrink-0 border-t border-line p-2">
        <PopoverClose asChild>
          <Link to={allPath} className={cn(buttonVariants({ variant: 'ghost', size: 'sm' }), 'w-full')}>
            查看全部
          </Link>
        </PopoverClose>
      </div>
    </>
  )
}
