import { useId, useState, type ReactNode } from 'react'
import { ChevronRight } from 'lucide-react'
import { cn, Icon } from '@chaimir/ui'

interface RuntimeFormGroupProps {
  title: string
  /** 标题右侧的一句摘要,如「已填 3 个端口」 */
  summary?: string
  /** 这一组里有校验错误:标出提示并强制展开 */
  invalid?: boolean
  /** 默认是否展开 */
  defaultOpen?: boolean
  children: ReactNode
}

export function RuntimeFormGroup({
  title,
  summary,
  invalid = false,
  defaultOpen = false,
  children,
}: RuntimeFormGroupProps) {
  const [open, setOpen] = useState(defaultOpen)
  const panelId = useId()
  const expanded = open || invalid
  return (
    <section className="border-b border-line last:border-b-0">
      <h3>
        <button
          type="button"
          aria-expanded={expanded}
          aria-controls={panelId}
          aria-disabled={invalid || undefined}
          onClick={() => {
            if (!invalid) setOpen(!open)
          }}
          className="flex w-full items-center gap-2 py-3 text-left"
        >
          <Icon
            icon={ChevronRight}
            size="sm"
            className={cn(
              'shrink-0 text-ink-sub transition-transform duration-fast',
              expanded && 'rotate-90'
            )}
          />
          <span className="min-w-0 flex-1 text-base font-semibold text-ink">{title}</span>
          {invalid ? (
            <span className="shrink-0 text-xs font-medium text-danger">有需要修改的项</span>
          ) : summary ? (
            <span className="shrink-0 text-xs text-ink-sub">{summary}</span>
          ) : null}
        </button>
      </h3>
      <div id={panelId} hidden={!expanded}>
        <div className="flex flex-col gap-3 pb-4">{children}</div>
      </div>
    </section>
  )
}
