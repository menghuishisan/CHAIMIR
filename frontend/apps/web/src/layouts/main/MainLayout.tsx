// MainLayout 日常页外框(规范 FE-6 / §1.2):墨色侧栏与顶栏 + 浅色内容纸面。
// 纸面直接贴住侧栏和顶栏,不留缝、不加投影;侧栏常驻(≥lg)时左上角收成圆角(paper-surface)。
// 顶栏左侧是「当前位置」(页面经 usePageLocation 声明,规范 §6.2),右侧是任务与下载、通知铃铛、头像菜单;
// 浏览器标题随当前位置变化。内容区不再放面包屑。
// 断点(§6.4):≥lg 侧栏常驻可折叠 224↔64;<lg 侧栏收进抽屉(品牌在抽屉顶部),
// 顶栏依次是菜单按钮、返回上级、当前页名。路由切换只动纸面内容的淡入(§4.4)。

import { Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Outlet, useLocation } from 'react-router'
import { LoaderCircle, Menu as MenuIcon } from 'lucide-react'
import { Dialog, DialogContent, DialogTitle, DialogTrigger, IconButton, cn, useDesktopLayout, useLayoutPreference } from '@chaimir/ui'
import { RouteErrorBoundary } from '../../components/RouteErrorBoundary'
import { AppStatusScreen } from '../../components/AppStatusScreen'
import { ShellNavigationContext, useShellOverlay } from '../../hooks/shellNavigation'
import { PageLocationContext, type PageLocationItem } from '../../hooks/pageLocation'
import type { RoleNavigationConfig } from './navigation'
import { AppSidebar } from './AppSidebar'
import { TopBarTrail } from './TopBarTrail'
import { UserMenu } from './UserMenu'
import { pageTitle, resolvePageTrail } from './pageTrail'

interface MainLayoutProps {
  /** 本角色区的导航配置,由 routes/ 层在该区懒加载壳内注入(铁律 2:壳层不持有全角色清单) */
  config: RoleNavigationConfig
  actions: ReactNode
}

/**
 * MainLayout 组装导航、顶栏与内容纸面。
 * 导航配置由所属角色区注入,壳层本身不认识其他角色 —— 这样打包时
 * 各角色的路径清单只进各自的懒加载块,不会汇聚到入口包。
 */
export function MainLayout({ config, actions }: MainLayoutProps) {
  const location = useLocation()
  const isDesktop = useDesktopLayout()

  const [collapsed, setCollapsed] = useLayoutPreference('chaimir.sidebar_collapsed')
  const [declared, setDeclared] = useState<PageLocationItem[] | null>(null)

  // 记住每个路径最近一次的查询串(筛选、搜索、页码):从详情页经顶栏点回列表时,视图还在(规范 §6.2)。
  // 只在内存里、只在本角色区内有效,刷新后由地址本身承担。
  const recentSearch = useRef(new Map<string, string>())
  useEffect(() => {
    if (location.search) recentSearch.current.set(location.pathname, location.search)
    else recentSearch.current.delete(location.pathname)
  }, [location.pathname, location.search])
  const hrefOf = useCallback((to: string) => {
    if (to.includes('?')) return to
    return `${to}${recentSearch.current.get(to) ?? ''}`
  }, [])

  const navItems = useMemo(() => config.groups.flatMap((group) => group.items), [config.groups])
  const trail = useMemo(
    () => resolvePageTrail(navItems, location.pathname, declared),
    [declared, location.pathname, navItems]
  )

  /** 浏览器标题随当前位置变化,离开外框时恢复进入前的标题。 */
  useEffect(() => {
    const original = document.title
    document.title = pageTitle(trail)
    return () => {
      document.title = original
    }
  }, [trail])

  const content = useRef<HTMLElement>(null)
  const scrollport = useRef<HTMLDivElement>(null)
  const previousPath = useRef(location.pathname)
  const removedNavigationHadFocus = useRef(false)
  const trackResponsiveNavigation = useCallback((node: HTMLElement | null) => {
    if (!node) return
    return () => {
      removedNavigationHadFocus.current = node.contains(document.activeElement)
    }
  }, [])
  const focusContent = useCallback(() => {
    const main = content.current
    if (!main?.contains(document.activeElement) && !main?.closest('[aria-hidden="true"]')) {
      main?.focus({ preventScroll: true })
    }
  }, [])
  useLayoutEffect(() => {
    if (previousPath.current === location.pathname) return
    previousPath.current = location.pathname
    focusContent()
  }, [location.pathname, focusContent])

  useLayoutEffect(() => {
    if (!removedNavigationHadFocus.current) return
    removedNavigationHadFocus.current = false
    if (document.activeElement === document.body) focusContent()
  }, [isDesktop, focusContent])

  const shell = useMemo(() => ({ scrollport, focusContent }), [focusContent])
  const profilePath = `${config.pathPrefix}/profile`

  return (
    <ShellNavigationContext.Provider value={shell}>
      <PageLocationContext.Provider value={setDeclared}>
        {/* 外框恰好一屏高、自身不滚动:只有纸面内层(paper-scrollport)滚动,
            页面里的吸顶、吸底元素(保存条、答题卡、阅读目录)以它为准 */}
        <NavigationShell config={config} enabled={!isDesktop}>
          <a href="#main-content" className="skip-link">
            跳到主要内容
          </a>

          {/* 常驻侧栏(≥lg):固定宽度走令牌,折叠只改宽度不改结构 */}
          {isDesktop ? (
            <div
              ref={trackResponsiveNavigation}
              className="h-full shrink-0 transition-sidebar duration-base ease-out"
              style={{ width: collapsed ? 'var(--sidebar-w-collapsed)' : 'var(--sidebar-w)' }}
            >
              <AppSidebar config={config} collapsed={collapsed} onToggleCollapsed={() => setCollapsed(!collapsed)} />
            </div>
          ) : null}

          {/* 右侧:顶栏 + 内容纸面;min-w-0 防子元素撑破布局产生非预期横向滚动 */}
          <div className="flex min-h-0 min-w-0 flex-1 flex-col">
            <header
              className={cn(
                'z-sticky flex shrink-0 items-center gap-2 bg-substrate',
                isDesktop ? 'pl-9 pr-4' : 'px-3'
              )}
              style={{ height: 'var(--topnav-h)' }}
            >
              {!isDesktop ? (
                <DialogTrigger asChild>
                  <IconButton
                    ref={trackResponsiveNavigation}
                    variant="on-dark"
                    icon={MenuIcon}
                    aria-label="打开主导航"
                    className="border-transparent"
                  />
                </DialogTrigger>
              ) : null}

              <TopBarTrail trail={trail} compact={!isDesktop} hrefOf={hrefOf} />

              <div className="flex shrink-0 items-center gap-1">
                {actions}
                <UserMenu profilePath={profilePath} loginPath={config.loginPath} />
              </div>
            </header>

            {/* 内容纸面:贴住侧栏与顶栏,外层固定形状,内层独立滚动 */}
            <main
              ref={content}
              id="main-content"
              tabIndex={-1}
              /* key 绑定路径:切页时重放入场动画,只动 opacity/translateY(§4.4) */
              key={location.pathname}
              className="paper-surface animate-pane-in"
            >
              <div ref={scrollport} className="paper-scrollport">
                {/* 只换掉内容区:失败提示铺在纸面上,侧栏与顶栏留着,用户可以直接去别的页面 */}
                <RouteErrorBoundary placement="content">
                  <Suspense fallback={<AppStatusScreen icon={LoaderCircle} spinning title="正在打开" placement="content" />}>
                    <Outlet />
                  </Suspense>
                </RouteErrorBoundary>
              </div>
            </main>
          </div>
        </NavigationShell>
      </PageLocationContext.Provider>
    </ShellNavigationContext.Provider>
  )
}

function NavigationShell({ config, enabled, children }: {
  config: RoleNavigationConfig
  enabled: boolean
  children: ReactNode
}) {
  const { open, onOpenChange, onCloseAutoFocus } = useShellOverlay(enabled)
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <div className="flex h-dvh overflow-hidden bg-substrate">{children}</div>
      <DialogContent
        variant="left"
        onDark
        aria-describedby={undefined}
        className="max-w-64 p-0"
        onCloseAutoFocus={onCloseAutoFocus}
      >
        <DialogTitle className="sr-only">主导航</DialogTitle>
        <AppSidebar config={config} />
      </DialogContent>
    </Dialog>
  )
}
