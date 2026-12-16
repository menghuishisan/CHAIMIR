import { matchRoutes } from 'react-router'

/** 最具体的静态路径段优先，与实际路由匹配使用同一套规则。 */
export function routeSectionFor<T extends { path: string }>(sections: readonly T[], pathname: string): T | undefined {
  const matches = matchRoutes(sections.map((section) => ({ path: `${section.path}/*`, section })), pathname)
  return matches?.[0]?.route.section
}

export function exactRoutePath(path: string, pathname: string): boolean {
  return matchRoutes([{ path }], pathname) !== null
}
