import { ChevronLeft } from "lucide-react";
import { Toolbar } from "radix-ui";
import { useLayoutEffect, useRef, type ReactNode } from "react";
import { useDesktopLayout } from "../../hooks/useMediaQuery";
import { cn } from "../../lib/cn";
import { Button } from "../Button";

interface ReviewQueuePosition {
  index: number;
  pagination: { page: number; pageSize: number; total: number | undefined };
  unit?: "条" | "份";
}

export interface QueueDetailLayoutProps {
  queue: ReactNode;
  detail: ReactNode;
  detailActions?: ReactNode;
  view: "queue" | "detail";
  onBack: () => void;
  position?: ReviewQueuePosition;
}

export function QueueDetailLayout({
  queue,
  detail,
  detailActions,
  view,
  onBack,
  position,
}: QueueDetailLayoutProps) {
  const showQueue = view === "queue";
  const desktop = useDesktopLayout();
  const previousView = useRef(view);
  const queueRegion = useRef<HTMLElement>(null);
  const back = useRef<HTMLButtonElement>(null);

  useLayoutEffect(() => {
    const changed = previousView.current !== view;
    previousView.current = view;
    if (!changed || desktop) return;
    if (view === "detail") {
      back.current?.focus();
    } else {
      const region = queueRegion.current;
      const target = region?.querySelector<HTMLButtonElement>('button[aria-current="true"]') ?? region;
      target?.focus();
    }
  }, [desktop, view]);

  const unit = position?.unit ?? "条";
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4 lg:flex-row">
      <section
        ref={queueRegion}
        aria-label="待处理队列"
        tabIndex={-1}
        className={cn("flex min-w-0 flex-col lg:w-84 lg:shrink-0", !showQueue && "hidden lg:flex")}
      >
        {queue}
      </section>
      <section
        aria-label="当前条目详情"
        className={cn("flex min-w-0 flex-1 flex-col gap-3", showQueue && "hidden lg:flex")}
      >
        <div className="flex items-center gap-2 lg:hidden">
          <Button ref={back} variant="ghost" size="sm" leftIcon={ChevronLeft} onClick={onBack}>
            返回队列
          </Button>
          {position && (
            <span className="text-sm tabular-nums text-ink-sub">
              {`第 ${(position.pagination.page - 1) * position.pagination.pageSize + position.index + 1} ${unit} / 共 ${position.pagination.total ?? "—"} ${unit}`}
            </span>
          )}
        </div>
        <div className="flex min-h-0 flex-1 flex-col">{detail}</div>
        {detailActions && (
          <div className="sticky bottom-0 z-sticky rounded-lg bg-surface px-4 py-3 shadow-md lg:static lg:z-auto lg:rounded-none lg:bg-transparent lg:px-0 lg:py-0 lg:shadow-none">
            {detailActions}
          </div>
        )}
      </section>
    </div>
  );
}

interface ReviewQueueListProps<T> {
  label: string;
  items: readonly T[];
  getId: (item: T) => string;
  selectedId?: string;
  onOpen: (id: string) => void;
  renderItem: (item: T) => ReactNode;
  submitLabel?: string;
}

export function ReviewQueueList<T>({
  label,
  items,
  getId,
  selectedId,
  onOpen,
  renderItem,
  submitLabel,
}: ReviewQueueListProps<T>) {
  return (
    <>
      <Toolbar.Root orientation="vertical" loop={false} aria-label={label}>
        {items.map((item) => {
          const id = getId(item);
          return (
            <Toolbar.Button
              key={id}
              aria-current={id === selectedId || undefined}
              onClick={() => onOpen(id)}
              className="block w-full cursor-pointer border-t border-line px-4 py-3 text-start first:border-t-0 hover:bg-surface-hover aria-[current=true]:bg-primary-soft focus-visible:-outline-offset-2"
            >
              {renderItem(item)}
            </Toolbar.Button>
          );
        })}
      </Toolbar.Root>
      <p className="hidden border-t border-line px-4 py-2 text-xs text-ink-sub lg:block">
        ↑↓ 移动 · 回车打开{submitLabel && ` · Ctrl/⌘ + 回车${submitLabel}`}
      </p>
    </>
  );
}
