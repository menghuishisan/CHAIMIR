/** 一个地址参数的规则:默认值,以及可选的合法取值清单(不给则任意文本都接受,如搜索词)。 */
export interface QueryFieldSpec {
  defaultValue: string
  allowed?: readonly string[]
}

/** 一个页面全部地址参数的规则,键即参数名(英文小写短词,如 status、q、tab)。 */
export type QuerySchema = Record<string, QueryFieldSpec>

/** 按规则读出的参数值,每个键都有值(缺失时是默认值)。 */
export type QueryValues<S extends QuerySchema> = { [K in keyof S]: string }

function normalizeValue(raw: string | null, spec: QueryFieldSpec): string {
  const value = (raw ?? '').trim()
  if (value === '') return spec.defaultValue
  if (spec.allowed && !spec.allowed.includes(value)) return spec.defaultValue
  return value
}

/** readQuery 按规则读取地址参数;不认识的值回到默认值。 */
export function readQuery<S extends QuerySchema>(params: Pick<URLSearchParams, 'get'>, schema: S): QueryValues<S> {
  const values = {} as QueryValues<S>
  for (const key of Object.keys(schema) as (keyof S & string)[]) {
    values[key] = normalizeValue(params.get(key), schema[key])
  }
  return values
}

/**
 * writeQuery 将筛选的变化写入本次导航的参数草稿。
 * 等于默认值的参数从地址里去掉,地址保持最短;不属于本规则的参数(如另一个组件的 tab)原样保留。
 * resetKeys 用于筛选变化时清掉页码:筛选后停在第 5 页往往越界,用户看到的是「没有数据」。
 */
export function writeQuery<S extends QuerySchema>(
  draft: URLSearchParams,
  schema: S,
  patch: Partial<QueryValues<S>>,
  resetKeys: readonly string[] = [],
): void {
  let changed = false
  for (const key of Object.keys(patch) as (keyof S & string)[]) {
    const spec = schema[key]
    if (!spec) continue
    const value = normalizeValue(patch[key] ?? null, spec)
    if (normalizeValue(draft.get(key), spec) !== value) changed = true
    if (value === spec.defaultValue) draft.delete(key)
    else draft.set(key, value)
  }
  if (changed) for (const key of resetKeys) draft.delete(key)
}

/** readPage 只接受可精确表示的十进制正整数，非法页码按第一页处理。 */
export function readPage(params: Pick<URLSearchParams, 'get'>, key: string): number {
  const raw = params.get(key) ?? ''
  if (!/^[1-9]\d*$/.test(raw)) return 1
  const page = Number(raw)
  return Number.isSafeInteger(page) ? page : 1
}

export function writePage(draft: URLSearchParams, key: string, page: number): void {
  if (Number.isSafeInteger(page) && page > 1) draft.set(key, String(page))
  else draft.delete(key)
}
