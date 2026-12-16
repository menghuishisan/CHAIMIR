// AuthLayout 公共认证壳:统一承载品牌介绍、认证内容和页脚。

import { useLayoutEffect, useRef } from 'react'
import { Link, Outlet, useLocation, useMatches } from 'react-router'
import { api } from '../../app/api'
import { useAsyncResource } from '../../hooks/useAsyncResource'
import { useAppConfig } from '../../app/config'
import { AuthIntro } from './AuthIntro'
import { authFooterContent } from './authFooter'

/** 认证域的统一布局;路由内容用地址作为 key,切换时由 CSS 负责入场动画。 */
export default function AuthLayout() {
  const { pathname } = useLocation()
  const { platformLayerEnabled } = useAppConfig()
  const matches = useMatches()
  const route = matches[matches.length - 1]
  const { data } = useAsyncResource(() => platformLayerEnabled ? Promise.resolve(null) : api.identity.getTenantBrand(), [])
  const brand = typeof data?.display_name === 'string' && data.display_name.trim() ? data : undefined
  const footer = authFooterContent(route?.handle, platformLayerEnabled)
  const content = useRef<HTMLElement>(null)
  const previousPath = useRef(pathname)

  useLayoutEffect(() => {
    if (previousPath.current === pathname) return
    previousPath.current = pathname
    const main = content.current
    if (!main || main.contains(document.activeElement)) return
    main.focus({ preventScroll: true })
    window.scrollTo({ top: 0, behavior: 'instant' })
  }, [pathname])

  return (
    <div className="relative flex min-h-dvh flex-col overflow-hidden bg-substrate text-on-dark">
      <div className="relative z-base flex flex-1 flex-col lg:flex-row">
        <AuthIntro brand={brand} />
        <main ref={content} tabIndex={-1} className="relative flex basis-2/5 items-center justify-center px-6 py-10 lg:justify-start lg:px-16">
          <div
            aria-hidden
            className="pointer-events-none absolute inset-0 hidden bg-gradient-to-r from-substrate/50 via-dark-bg/60 to-dark-bg lg:block"
          />
          <div className="relative w-full max-w-sm">
            <div className="motion-safe:animate-fade-in" key={pathname}>
              <Outlet context={brand} />
            </div>
          </div>
        </main>
      </div>

      <footer className="relative z-base border-t border-dark-line/70">
        <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2 px-6 py-4 text-sm text-on-dark-sub lg:px-14">
          {footer.showSchoolHelp && <span>遇到问题?请联系本校管理员</span>}
          <div className="ml-auto flex items-center gap-5">
            {footer.link ? (
              <Link
                to={footer.link.to}
                className="inline-flex min-h-11 items-center rounded-sm transition-colors duration-fast hover:text-on-dark lg:min-h-0"
              >
                {footer.link.label}
              </Link>
            ) : null}
            <span className="font-mono text-xs">Chaimir © {new Date().getFullYear()}</span>
          </div>
        </div>
      </footer>
    </div>
  )
}
