import type { AriaAttributes } from 'react'
import {
  useEffect,
  useId,
  useState,
  type DependencyList,
  type KeyboardEvent,
  type ReactNode,
} from 'react'
import { Check, ChevronDown, Search } from 'lucide-react'
import {
  cn,
  Icon,
  Input,
  Popover,
  PopoverContent,
  PopoverScrollArea,
  PopoverTrigger,
  Skeleton,
  selectTriggerVariants,
} from '@chaimir/ui'
import { useAsyncResource } from '../../hooks'
import { ResourceError } from '../ResourceState'

const RESULT_LIMIT = 20
const SEARCH_DELAY_MS = 300
/** 清除选择那一项的键;查到的条目一律带 item: 前缀,不会与它撞上 */
const CLEAR_KEY = 'clear'

/** 一次查找的结果:本次列出的条目与符合条件的总数 */
export interface SearchPickerPage<T> {
  list: T[]
  total: number
}

export interface SearchPickerProps<T> {
  'aria-describedby'?: string
  'aria-invalid'?: AriaAttributes['aria-invalid']
  /** 触发器的 id:表单里传它,由表单标签给触发器命名(读屏连「必填」一起读);筛选栏里不传,改用 label 命名 */
  id?: string
  /** 结果列表与浮层的无障碍名称;没有 id(没有表单标签)时也用它给触发器命名 */
  label: string
  /** 触发器上的文字:当前选中项的说法,或没有选中时的占位 */
  triggerText: string
  /** 当前没有选中任何项:触发器按占位样式显示 */
  empty: boolean
  /** 搜索框的提示文字 */
  searchPlaceholder: string
  /** 按关键词查找(空串为不带关键词),最多取 limit 条 */
  search: (keyword: string, limit: number) => Promise<SearchPickerPage<T>>
  /** 关键词以外、变化时要重新查找的条件(如身份、题型) */
  searchDeps?: DependencyList
  itemKey: (item: T) => string
  renderItem: (item: T) => ReactNode
  isSelected: (item: T) => boolean
  onSelect: (item: T) => void
  /** 清除选择那一项的文字(如「全部学生」);不传则没有这一项 */
  clearLabel?: string
  onClear?: () => void
  /** 没有结果时的说法;keyword 为空表示集合本身是空的 */
  emptyText: (keyword: string) => string
  disabled?: boolean
  className?: string
}

/** 结果列表里的一项:清除选择与查到的条目合成同一种形状,上下键按这个顺序移动 */
interface PickerOption {
  key: string
  selected: boolean
  content: ReactNode
  choose: () => void
}

/** SearchPicker 触发器显示当前选择;点开后输入关键词,由服务端查找并点选一项 */
export function SearchPicker<T>({
  id,
  'aria-describedby': describedBy,
  'aria-invalid': invalid,
  disabled = false,
  className,
  triggerText,
  ...results
}: SearchPickerProps<T>) {
  const [open, setOpen] = useState(false)
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        id={id}
        aria-describedby={describedBy}
        aria-label={id ? undefined : results.label}
        aria-invalid={invalid}
        disabled={disabled}
        data-placeholder={results.empty ? '' : undefined}
        className={cn(selectTriggerVariants(), className)}
      >
        <span className="min-w-0 truncate">{triggerText}</span>
        <Icon icon={ChevronDown} size="sm" className="shrink-0 text-ink-sub" />
      </PopoverTrigger>
      <PopoverContent align="start" aria-label={results.label} className="z-modal w-picker-popover min-w-popover-trigger p-2">
        {open && <SearchResults {...results} close={() => setOpen(false)} />}
      </PopoverContent>
    </Popover>
  )
}

type SearchResultsProps<T> = Omit<SearchPickerProps<T>,
  'id' | 'aria-describedby' | 'aria-invalid' | 'disabled' | 'className' | 'triggerText'
> & { close: () => void }

function SearchResults<T>({
  label,
  empty,
  searchPlaceholder,
  search,
  searchDeps = [],
  itemKey,
  renderItem,
  isSelected,
  onSelect,
  clearLabel,
  onClear,
  emptyText,
  close,
}: SearchResultsProps<T>) {
  const listId = useId()
  const [keyword, setKeyword] = useState('')
  const [query, setQuery] = useState('')
  const [composing, setComposing] = useState(false)
  const [activeKey, setActiveKey] = useState<string>()

  useEffect(() => {
    if (composing) return
    const timer = window.setTimeout(() => setQuery(keyword.trim()), SEARCH_DELAY_MS)
    return () => window.clearTimeout(timer)
  }, [keyword, composing])

  const results = useAsyncResource(() => search(query, RESULT_LIMIT), [query, ...searchDeps])

  const pending = composing || keyword.trim() !== query || results.status === 'loading'
  const ready = !pending && results.status !== 'error'
  const list = ready ? (results.data?.list ?? []) : []
  const more = ready && results.data ? Math.max(0, results.data.total - list.length) : 0

  const options: PickerOption[] = []
  if (clearLabel && onClear) {
    options.push({
      key: CLEAR_KEY,
      selected: empty,
      content: clearLabel,
      choose: () => {
        onClear()
        close()
      },
    })
  }
  for (const item of list) {
    options.push({
      key: `item:${itemKey(item)}`,
      selected: isSelected(item),
      content: renderItem(item),
      choose: () => {
        onSelect(item)
        close()
      },
    })
  }
  const activeIndex = options.findIndex((option) => option.key === activeKey)
  const optionId = (index: number) => `${listId}-${index}`

  const moveActive = (step: number) => {
    if (options.length === 0) return
    const next = activeIndex < 0
      ? (step === 1 ? 0 : options.length - 1)
      : Math.min(options.length - 1, Math.max(0, activeIndex + step))
    setActiveKey(options[next].key)
    document.getElementById(optionId(next))?.scrollIntoView({ block: 'nearest' })
  }

  const handleSearchKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (event.defaultPrevented || composing || event.nativeEvent.isComposing) return
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      moveActive(event.key === 'ArrowDown' ? 1 : -1)
    } else if (event.key === 'Enter') {
      // 回车只用来选中,不提交外层表单
      event.preventDefault()
      options[activeIndex]?.choose()
    }
  }

  return (
    <>
      <Input
        role="combobox"
        aria-label={searchPlaceholder}
        aria-expanded
        aria-controls={listId}
        aria-autocomplete="list"
        aria-activedescendant={activeIndex >= 0 ? optionId(activeIndex) : undefined}
        placeholder={searchPlaceholder}
        leftIcon={Search}
        value={keyword}
        onChange={(event) => {
          setKeyword(event.target.value)
          setActiveKey(undefined)
        }}
        onCompositionStart={() => {
          setComposing(true)
          setActiveKey(undefined)
        }}
        onCompositionEnd={(event) => {
          setKeyword(event.currentTarget.value)
          setComposing(false)
        }}
        onKeyDown={handleSearchKeyDown}
      />
      <p role="status" className="sr-only">
        {ready ? (list.length ? `已显示 ${list.length} 条结果${more ? `，还有 ${more} 条，继续输入以缩小范围` : ''}。` : emptyText(query)) : ''}
      </p>
      <PopoverScrollArea className="mt-2 max-h-72">
        <ul id={listId} role="listbox" aria-label={label} className="flex flex-col">
          {options.map((option, index) => (
            <li
              key={option.key}
              id={optionId(index)}
              role="option"
              aria-selected={index === activeIndex}
              onMouseMove={() => setActiveKey(option.key)}
              onClick={option.choose}
              className={cn(
                'relative flex cursor-pointer items-center rounded-sm py-1.5 pl-2 pr-8 text-base text-ink transition-colors duration-fast',
                index === activeIndex && 'bg-surface-hover outline-2 outline-focus -outline-offset-2'
              )}
            >
              {option.content}
              {option.selected ? (
                <>
                  <Icon icon={Check} size="sm" className="absolute right-2 text-primary" />
                  <span className="sr-only">,当前选择</span>
                </>
              ) : null}
            </li>
          ))}
        </ul>
        {pending ? (
          <div className="p-2">
            <Skeleton variant="line" lines={4} />
          </div>
        ) : null}
        {!pending && results.status === 'error' ? (
          <ResourceError resource={results} surface="compact" />
        ) : null}
        {ready && list.length === 0 ? (
          <p className="px-2 py-3 text-sm text-ink-sub">{emptyText(query)}</p>
        ) : null}
        {more > 0 ? (
          <p className="px-2 py-2 text-xs text-ink-sub">还有 {more} 条,继续输入以缩小范围。</p>
        ) : null}
      </PopoverScrollArea>
    </>
  )
}
