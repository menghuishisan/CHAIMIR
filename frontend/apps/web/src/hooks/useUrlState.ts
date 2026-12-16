// useUrlState 把列表页的筛选、搜索、标签页与地址参数双向同步(规范 §6.2,全站只用这一种写法)。
// 刷新、返回、分享链接都保留当前视图;写入用替换历史记录,不给后退键增加一串筛选步骤。
// 筛选变化时同时清掉页码(筛选后停在第 5 页往往越界);页码本身由 usePagedResource 的 urlPageKey 读写。

import { useCallback, useMemo } from 'react'
import { useRouteSearch } from './useRouteSearch'
import { readQuery, writeQuery, type QuerySchema, type QueryValues } from '../utils/urlQuery'

/**
 * useUrlState 返回当前地址里的参数值(不认识的值已回到默认值)和一个更新函数。
 * schema 必须是模块级常量(不要在组件里临时创建),否则每次渲染都会得到新的结果对象。
 */
export function useUrlState<S extends QuerySchema & { page?: never }>(
  schema: S,
): readonly [QueryValues<S>, (patch: Partial<QueryValues<S>>) => void] {
  const [params, editSearch] = useRouteSearch()
  const values = useMemo(() => readQuery(params, schema), [params, schema])

  const update = useCallback(
    (patch: Partial<QueryValues<S>>) => {
      editSearch((params) => writeQuery(params, schema, patch, ['page']))
    },
    [schema, editSearch],
  )

  return [values, update] as const
}
