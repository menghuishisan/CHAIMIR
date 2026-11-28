import { createContext, useCallback, useContext, useState, type ReactNode } from 'react'
import { api } from '../../app/api'
import { useAsyncResource, type AsyncResourceState } from '../../hooks'
import { useEventSubscription } from './useEventSubscription'

interface NotificationInbox {
  unread: AsyncResourceState<number>
  messageRevision: number
  markRead: (id: string) => Promise<void>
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

  const refreshMessages = useCallback(() => {
    reload()
    setMessageRevision((current) => current + 1)
  }, [reload])

  useEventSubscription({ kind: 'inbox' }, refreshMessages)

  const markRead = useCallback(async (id: string) => {
    await api.notify.markAsRead(id)
    refreshMessages()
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
    <InboxContext.Provider value={{ unread, messageRevision, markRead, markAllRead, remove }}>
      {children}
    </InboxContext.Provider>
  )
}
