/**
 * Checkbox:复选框(基于 Radix Checkbox 封装)。
 * 部分选中显示短横，全部选中显示对勾；传 label 时整行可点。
 * 键盘与 aria-checked 语义由 Radix 保证。
 * 深色面板(沉浸式工作台,§7.1)传 onDark,改用墨底语义令牌 —— 页面不在深色语境里另拼一套配色。
 */
import type { ComponentPropsWithRef } from "react";
import { Checkbox as CheckboxPrimitive } from "radix-ui";
import { Check, Minus } from "lucide-react";
import { cn } from "../../lib/cn";
import { Icon } from "../../lib/icon";

export interface CheckboxProps extends ComponentPropsWithRef<typeof CheckboxPrimitive.Root> {
  /** 复选项文字:传入后整行可点 */
  label?: string;
  /** 深色面板语境(沉浸式工作台):改用墨底语义令牌 */
  onDark?: boolean;
}

export function Checkbox({ ref, className, label, disabled, onDark = false, ...rest }: CheckboxProps) {
  const box = (
    <CheckboxPrimitive.Root
      ref={ref}
      disabled={disabled}
      className={cn(
        // hover 边框转主色作可点暗示;选中态边框已是主色,叠加无视觉冲突
        "hit-target relative flex h-4 w-4 shrink-0 items-center justify-center rounded-sm border transition-colors duration-fast disabled:pointer-events-none",
        onDark
          ? "border-accent bg-accent data-[state=unchecked]:border-dark-control data-[state=unchecked]:bg-dark-elevated data-[state=unchecked]:hover:border-accent"
          : "border-primary bg-primary data-[state=unchecked]:border-line-control data-[state=unchecked]:bg-surface data-[state=unchecked]:hover:border-primary",
        // 无 label 时禁用态在框上弱化;有 label 时由外层 label 统一弱化,避免二次叠加
        !label && "disabled:opacity-50",
        !label && className,
      )}
      {...rest}
    >
      <CheckboxPrimitive.Indicator className={cn("group/mark flex items-center justify-center", onDark ? "text-dark-bg" : "text-on-solid")}>
        <Icon icon={Check} size="xs" className="group-data-[state=indeterminate]/mark:hidden" />
        <Icon icon={Minus} size="xs" className="hidden group-data-[state=indeterminate]/mark:block" />
      </CheckboxPrimitive.Indicator>
    </CheckboxPrimitive.Root>
  );

  if (!label) return box;

  // label 包裹使文字区域同样可点;禁用时整行弱化并阻断点击手势。
  // 文字色定义在外层(内层继承),深色语境由 onDark 决定,仍可经 className 覆写。
  return (
    <label
      className={cn(
        "inline-flex items-center gap-2",
        onDark ? "text-on-dark" : "text-ink",
        disabled ? "cursor-not-allowed opacity-50" : "cursor-pointer",
        className,
      )}
    >
      {box}
      <span className="select-none text-base">{label}</span>
    </label>
  );
}
