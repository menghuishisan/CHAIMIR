import { createContext, useCallback, useContext, useRef, useState, type ReactNode } from 'react'
import type { Notification } from '@chaimir/api-client'
import { toast } from '@chaimir/ui'
import { api } from '../../app/api'
import { useAsyncResource, type AsyncResourceState } from '../../hooks'
import { useEventSubscription } from '../../hooks/useEventSubscription'
import { userFacingErrorMessage } from '../../utils/userFacingError'

type OpenedMessage = Pick<Notification, 'id' | 'is_read'>

interface NotificationInbox {
  unread: AsyncResourceState<number>
  messageRevision: number
  markOpened: (item: OpenedMessage) => void
  markAllRead: () => Promise<void>
  remove: (id: string) => Promise<void>
}

const InboxContext = createContext<NotificationInbox | null>(null)

export function useNotificationInbox(): NotificationInbox {
  const inbox = useContext(InboxContext)
  if (!inbox) throw new Error('通知收件箱必须位于已启用通知的日常壳内')
  return inbox
}

/** Owns unread state and refreshes mounted message lists after writes or personal hints. */
export function NotificationInboxProvider({ children }: { children: ReactNode }) {
  const unread = useAsyncResource(() => api.notify.getUnreadCount().then(({ unread }) => unread), [])
  const { reload } = unread
  const [messageRevision, setMessageRevision] = useState(0)
  const marking = useRef(new Set<string>())

  const refreshMessages = useCallback(() => {
    reload()
    setMessageRevision((current) => current + 1)
  }, [reload])

  useEventSubscription({ kind: 'inbox' }, refreshMessages)

  const markOpened = useCallback(({ id, is_read }: OpenedMessage) => {
    if (is_read || marking.current.has(id)) return
    marking.current.add(id)
    void api.notify.markAsRead(id)
      .then(refreshMessages)
      .catch((error: unknown) => {
        toast.error(userFacingErrorMessage(error, '标记已读没有成功,可重新打开消息再试。'))
      })
      .finally(() => marking.current.delete(id))
  }, [refreshMessages])

  const markAllRead = useCallback(async () => {
    await api.notify.markAllAsRead()
    refreshMessages()
  }, [refreshMessages])

  const remove = useCallback(async (id: string) => {
    await api.notify.deleteNotification(id)
    refreshMessages()
  }, [refreshMessages])

  return (
    <InboxContext.Provider value={{ unread, messageRevision, markOpened, markAllRead, remove }}>
      {children}
    </InboxContext.Provider>
  )
}
