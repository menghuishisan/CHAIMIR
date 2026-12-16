import type { ReactNode, Ref } from "react";
import { cn } from "../../lib/cn";

export interface StickySaveBarProps {
  dirtyCount: number;
  /** 写入已发出时隐藏放弃动作。 */
  saving?: boolean;
  saveAction: ReactNode;
  discardAction?: ReactNode;
  hint?: string;
  className?: string;
  ref?: Ref<HTMLDivElement>;
}

export function StickySaveBar({
  dirtyCount,
  saving = false,
  saveAction,
  discardAction,
  hint,
  className,
  ref,
}: StickySaveBarProps) {
  const isDirty = dirtyCount > 0;
  if (!isDirty && !saving) return null;
  return (
    <div
      ref={ref}
      className={cn(
        "sticky bottom-0 z-sticky mt-4 flex flex-wrap items-center justify-between gap-3",
        "rounded-lg bg-dark-surface px-4 py-3 text-sm text-on-dark shadow-md",
        className,
      )}
    >
      <div className="min-w-0">
        <span role="status" className="tabular-nums">
          {saving ? "正在保存…" : `有 ${dirtyCount} 处改动未保存`}
        </span>
        {hint && <span className="ml-3 text-on-dark-sub">{hint}</span>}
      </div>
      <div className="flex w-full flex-wrap items-center gap-2 sm:w-auto sm:justify-end">
        {saving ? null : discardAction}
        {saveAction}
      </div>
    </div>
  );
}
