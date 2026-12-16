/**
 * Textarea:多行文本输入框。
 * 盒式风格与 Input 的 boxed 变体一致;rows 默认 4;
 * 错误边框读取 aria-invalid。
 * 深色面板(沉浸式工作台,§7.1)传 onDark,改用墨底语义令牌 —— 页面不在深色语境里另拼一套配色。
 */
import type { ComponentPropsWithRef } from "react";
import { cn } from "../../lib/cn";

export interface TextareaProps extends ComponentPropsWithRef<"textarea"> {
  /** 深色面板语境(沉浸式工作台):改用墨底语义令牌 */
  onDark?: boolean;
}

export function Textarea({ ref, className, onDark = false, rows = 4, ...rest }: TextareaProps) {
  return (
    <textarea
      ref={ref}
      rows={rows}
      className={cn(
        "w-full rounded-md border px-3 py-2 text-md md:text-base transition-colors duration-fast disabled:pointer-events-none disabled:opacity-50",
        onDark
          ? "border-dark-control bg-dark-elevated text-on-dark placeholder:text-on-dark-sub hover:border-on-dark-sub focus:border-accent field-invalid:border-on-dark-danger"
          : "border-line-control bg-surface text-ink placeholder:text-ink-sub read-only:bg-surface-sunken hover:border-ink-sub focus:border-primary field-invalid:border-danger",
        className,
      )}
      {...rest}
    />
  );
}
