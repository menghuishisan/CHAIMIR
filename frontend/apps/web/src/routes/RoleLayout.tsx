import type { ReactNode } from 'react'
import { useSession } from '../components/RoleGuard/session'
import { NotificationInboxProvider } from '../features/notify/NotificationInboxProvider'
import { NotificationBell } from '../features/notify/components/NotificationBell'
import { MainLayout } from '../layouts/main/MainLayout'
import type { RoleNavigationConfig } from '../layouts/main/navigation'

export function RoleLayout({ config, taskCenter }: { config: RoleNavigationConfig; taskCenter?: ReactNode }) {
  const { me } = useSession()
  const shell = <MainLayout config={config} actions={
    <>
      {taskCenter}
      {config.hasNotificationInbox ? <NotificationBell allPath={`${config.pathPrefix}/notifications`} /> : null}
    </>
  } />

  return config.hasNotificationInbox
    ? <NotificationInboxProvider key={`${me.account.tenant_id}:${me.account.id}`}>{shell}</NotificationInboxProvider>
    : shell
}
