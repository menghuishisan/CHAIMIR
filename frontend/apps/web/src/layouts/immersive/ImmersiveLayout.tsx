import { Suspense, type ReactNode } from 'react'
import { LoaderCircle } from 'lucide-react'
import { resolvePath, useLocation, useNavigate } from 'react-router'
import { RouteErrorBoundary } from '../../components/RouteErrorBoundary'
import { ImmersiveContext } from './context'
import { ImmersiveExitLink, ImmersiveStatusScreen } from './ImmersiveStatusScreen'

/** 沉浸路由提供标题与退出目标，布局只负责壳与工作台上下文。 */
export function ImmersiveLayout({
  title,
  exitTo,
  exitLabel,
  children,
}: {
  title: string
  exitTo: string
  exitLabel: string
  children: ReactNode
}) {
  const { pathname } = useLocation()
  const navigate = useNavigate()
  const exitPath = resolvePath(exitTo, pathname)

  return (
    <ImmersiveContext.Provider value={{ title, exitPath, exitLabel, exit: () => navigate(exitPath) }}>
      <div role="region" aria-label={title} tabIndex={-1} className="animate-immersive-in fixed inset-0 z-immersive flex flex-col bg-substrate text-on-dark">
        <RouteErrorBoundary placement="immersive" recoveryAction={<ImmersiveExitLink />}>
          <Suspense fallback={<ImmersiveStatusScreen icon={LoaderCircle} spinning title={`正在打开${title}`} />}>
            {children}
          </Suspense>
        </RouteErrorBoundary>
      </div>
    </ImmersiveContext.Provider>
  )
}
