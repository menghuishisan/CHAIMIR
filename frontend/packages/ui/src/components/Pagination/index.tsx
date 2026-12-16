import { ChevronLeft, ChevronRight } from "lucide-react";
import { cn } from "../../lib/cn";
import { Icon } from "../../lib/icon";

export interface PaginationProps {
  /** 当前页(从 1 起) */
  page: number;
  pageSize: number;
  /** 总记录数(非总页数);undefined 表示尚未取得当前查询的总数。 */
  total: number | undefined;
  onPageChange: (page: number) => void;
  label?: string;
  className?: string;
  onDark?: boolean;
}

/** 省略号占位:左右两侧最多各一个,用不同标记保证 React key 稳定 */
type PageItem = number | "gap-left" | "gap-right";

/**
 * 计算窗口化页码:首页/末页常显,当前页左右各留一位,
 * 与首末之间出现断档时以省略号占位;总页数少时全部展示。
 */
function buildPageItems(page: number, totalPages: number): PageItem[] {
  // 页数不多时无需省略,直接全量
  if (totalPages <= 7) {
    return Array.from({ length: totalPages }, (_, index) => index + 1);
  }
  const items: PageItem[] = [1];
  const windowStart = Math.max(2, page - 1);
  const windowEnd = Math.min(totalPages - 1, page + 1);
  if (windowStart > 2) items.push("gap-left");
  for (let current = windowStart; current <= windowEnd; current += 1) {
    items.push(current);
  }
  if (windowEnd < totalPages - 1) items.push("gap-right");
  items.push(totalPages);
  return items;
}

const BUTTON_BASE =
  "inline-flex h-8 min-w-8 pointer-coarse:min-h-11 pointer-coarse:min-w-11 items-center justify-center rounded-md px-1 text-sm tabular-nums pressable aria-disabled:opacity-50";

export function Pagination({ page, pageSize, total, onPageChange, label = "分页", className, onDark = false }: PaginationProps) {
  const totalPages = total === undefined ? 1 : Math.max(1, Math.ceil(total / pageSize));
  const count = `共 ${total ?? "—"} 条`;
  const tone = onDark ? "text-on-dark-sub" : "text-ink-sub";
  if (totalPages <= 1) {
    return <p className={cn("text-right text-sm tabular-nums", tone, className)}>{count}</p>;
  }

  const previous = Math.min(page - 1, totalPages);
  const next = page + 1;
  const arrowClass = cn(
    BUTTON_BASE,
    tone,
    onDark ? "aria-[disabled=false]:hover:bg-dark-surface" : "aria-[disabled=false]:hover:bg-surface-hover",
  );
  const enabledClass = onDark
    ? "text-on-dark-sub hover:bg-dark-surface hover:text-on-dark"
    : "text-ink-sub hover:bg-surface-hover hover:text-ink";

  return (
    <nav aria-label={label} className={cn("flex flex-wrap items-center gap-1", className)}>
      {/* Native disabled would blur the focused arrow as soon as the edge page is selected. */}
      <button
        type="button"
        aria-label="上一页"
        aria-disabled={previous < 1}
        tabIndex={previous < 1 ? -1 : undefined}
        onClick={previous >= 1 ? () => onPageChange(previous) : undefined}
        className={arrowClass}
      >
        <Icon icon={ChevronLeft} size="sm" />
      </button>
      {buildPageItems(Math.min(page, totalPages), totalPages).map((item) =>
        typeof item === "number" ? (
          <button
            key={item}
            type="button"
            aria-current={item === page ? "page" : undefined}
            onClick={item === page ? undefined : () => onPageChange(item)}
            className={cn(BUTTON_BASE, item === page ? "bg-primary text-on-solid" : enabledClass)}
          >
            {item}
          </button>
        ) : (
          <span key={item} aria-hidden="true" className={cn("px-1 text-sm", tone)}>
            …
          </span>
        ),
      )}
      <button
        type="button"
        aria-label="下一页"
        aria-disabled={next > totalPages}
        tabIndex={next > totalPages ? -1 : undefined}
        onClick={next <= totalPages ? () => onPageChange(next) : undefined}
        className={arrowClass}
      >
        <Icon icon={ChevronRight} size="sm" />
      </button>
      <span className={cn("ml-auto pl-3 text-sm tabular-nums", tone)}>{count}</span>
    </nav>
  );
}
