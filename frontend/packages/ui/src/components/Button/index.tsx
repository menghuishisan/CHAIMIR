/**
 * Button:平台统一按钮组件。
 * CVA 变体:primary(玉实底)/ secondary(玉浅底 + 玉字,卡内次要操作)/ seal(朱砂落印,仅限提交作答、
 * 成绩报送、发布、归档结算)/ outline / ghost / danger(删除、移除类确认)/ on-dark(深色语境描边)/
 * on-dark-warning(深色语境需注意描边);尺寸 sm 30 / md 36 / lg 42,触屏上最小高 44(§3.2);
 * 按压反馈走 pressable 工具类。
 * loading 时以 LoaderCircle 旋转图标替换左图标,但不设原生 disabled:
 * 原生 disabled 会让浏览器把焦点甩回 body,读屏用户丢失上下文;
 * 改用 aria-disabled + aria-busy + onClick 守卫拦截,元素保持可聚焦。
 */
import type { ComponentPropsWithRef, MouseEvent } from "react";
import { cva, type VariantProps } from "class-variance-authority";
import { LoaderCircle } from "lucide-react";
import type { LucideIcon } from "lucide-react";
import { cn } from "../../lib/cn";
import { Icon, type IconSize } from "../../lib/icon";

/** 变体与尺寸样式(仅主题工具类,零任意值;四态齐全)。
 * 对外导出:少数必须是链接的按钮(如认证页成功态的「前往登录」)需要同一套视觉,
 * 由调用方把它套到 <Link> 上,避免把类名再抄一遍写出第二套落印按钮。 */
export const buttonVariants = cva(
  "pressable inline-flex pointer-coarse:min-h-11 select-none items-center justify-center gap-2 whitespace-nowrap rounded-md font-medium disabled:pointer-events-none disabled:opacity-50",
  {
    variants: {
      variant: {
        primary: "bg-primary text-on-solid hover:bg-primary-hover",
        // 卡内或列表里的次要操作:玉色但不抢主按钮(每页最多一个实底主按钮,§6.5.0 通则 3)
        secondary: "bg-primary-soft text-primary hover:bg-primary-soft-hover hover:text-primary-hover",
        seal: "bg-seal-action text-on-solid hover:bg-seal-action-hover",
        outline: "border border-line-strong bg-transparent text-ink hover:bg-surface-hover",
        ghost: "text-ink-sub hover:bg-surface-hover hover:text-ink",
        danger: "bg-danger text-on-solid hover:bg-danger-hover",
        "on-dark": "border border-dark-line text-on-dark-sub hover:bg-dark-elevated hover:text-on-dark",
        // 深色语境的「需注意」描边按钮:仿真里的扰动类操作用它,与玉实底的推进/修复、
        // 朱砂实底的攻击三者一眼可分(§7.2 B 交互分四类)
        "on-dark-warning":
          "border border-on-dark-amber bg-transparent text-on-dark-amber hover:bg-dark-elevated",
      },
      size: {
        sm: "h-7.5 px-3 text-sm",
        md: "h-9 px-4 text-base",
        lg: "h-10.5 px-5 text-md",
      },
    },
    defaultVariants: { variant: "primary", size: "md" },
  },
);

/** 按钮尺寸 → 图标尺寸阶映射(与字号节奏匹配) */
const ICON_SIZE_BY_BUTTON: Record<"sm" | "md" | "lg", IconSize> = {
  sm: "sm",
  md: "sm",
  lg: "md",
};

export interface ButtonProps
  extends ComponentPropsWithRef<"button">,
    VariantProps<typeof buttonVariants> {
  /** 异步进行中:旋转图标替换左图标,点击被守卫拦截(aria-disabled/aria-busy,不设原生 disabled 以保持可聚焦) */
  loading?: boolean;
  /** 左侧图标(Lucide 组件) */
  leftIcon?: LucideIcon;
}

export function Button({
  className,
  variant,
  size,
  loading = false,
  leftIcon,
  ref,
  disabled,
  "aria-disabled": ariaDisabled,
  "aria-busy": ariaBusy,
  type = "button",
  onClick,
  children,
  ...rest
}: ButtonProps) {
  const iconSize = ICON_SIZE_BY_BUTTON[size ?? "md"];
  const blocked = disabled || loading || ariaDisabled === true || ariaDisabled === "true";
  // 保留焦点的禁用状态由点击入口拦截，包含 Enter 和空格产生的点击。
  const handleClick = (event: MouseEvent<HTMLButtonElement>) => {
    if (blocked) {
      event.preventDefault();
      return;
    }
    onClick?.(event);
  };
  return (
    <button
      ref={ref}
      type={type}
      disabled={disabled}
      aria-disabled={blocked || undefined}
      aria-busy={loading || ariaBusy}
      onClick={handleClick}
      className={cn(
        buttonVariants({ variant, size }),
        // 非原生禁用仍匹配 pressable 的按压规则，单独取消缩放。
        blocked && !disabled && "opacity-50 active:transform-none!",
        className,
      )}
      {...rest}
    >
      {/* loading 时旋转图标顶替左图标位,保持内容节奏不跳动 */}
      {loading ? (
        <Icon icon={LoaderCircle} size={iconSize} className="animate-spin" />
      ) : (
        leftIcon && <Icon icon={leftIcon} size={iconSize} />
      )}
      {children}
    </button>
  );
}
