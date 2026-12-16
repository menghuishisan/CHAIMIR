/**
 * Input:单行文本输入框。
 * 变体 boxed(默认,纸面语境)/ dark(认证页与工作台的深色变体,有底色,比只有一条底线更好辨认);
 * 两种变体的轮廓都用 ≥3:1 的控件边线令牌(WCAG 1.4.11);窄屏字号 16 防 iOS 自动放大;
 * 支持左图标，错误边框读取 aria-invalid;
 * type="password" 时内置显隐切换按钮(Eye/EyeOff,带中文 aria-label)。
 */
import { useState } from "react";
import type { ComponentPropsWithRef } from "react";
import { cva, type VariantProps } from "class-variance-authority";
import { Eye, EyeOff } from "lucide-react";
import type { LucideIcon } from "lucide-react";
import { cn } from "../../lib/cn";
import { Icon } from "../../lib/icon";

/** 输入框本体样式:boxed 白底盒式,dark 墨底盒式 */
const inputVariants = cva(
  "h-9 w-full pointer-coarse:min-h-11 text-md md:text-base transition-colors duration-fast disabled:pointer-events-none disabled:opacity-50",
  {
    variants: {
      variant: {
        boxed:
          "rounded-md border border-line-control bg-surface px-3 text-ink placeholder:text-ink-sub read-only:bg-surface-sunken hover:border-ink-sub focus:border-primary field-invalid:border-danger",
        dark:
          "rounded-md border border-dark-control bg-dark-elevated px-3 text-on-dark placeholder:text-on-dark-sub hover:border-on-dark-sub focus:border-accent field-invalid:border-on-dark-danger",
      },
    },
    defaultVariants: { variant: "boxed" },
  },
);

export interface InputProps
  extends ComponentPropsWithRef<"input">,
    VariantProps<typeof inputVariants> {
  /** 左侧装饰图标(Lucide 组件) */
  leftIcon?: LucideIcon;
}

export function Input({ ref, className, variant, leftIcon, type, disabled, ...rest }: InputProps) {
  // 密码显隐:仅 type="password" 时启用切换按钮
  const isPassword = type === "password";
  const [passwordVisible, setPasswordVisible] = useState(false);
  const effectiveType = isPassword && passwordVisible ? "text" : type;
  const onDark = variant === "dark";

  return (
    <div className="relative w-full">
      {leftIcon && (
        <span
          className={cn(
            "pointer-events-none absolute left-3 top-1/2 -translate-y-1/2",
            onDark ? "text-on-dark-faint" : "text-ink-faint",
          )}
        >
          <Icon icon={leftIcon} size="sm" />
        </span>
      )}
      <input
        ref={ref}
        type={effectiveType}
        disabled={disabled}
        className={cn(
          inputVariants({ variant }),
          // 为左图标与密码切换按钮让出内边距
          leftIcon && "pl-9",
          isPassword && "pr-9 pointer-coarse:pr-12",
          className,
        )}
        {...rest}
      />
      {isPassword && (
        <button
          type="button"
          disabled={disabled}
          aria-label={passwordVisible ? "隐藏密码" : "显示密码"}
          onClick={() => setPasswordVisible((v) => !v)}
          className={cn(
            "absolute right-2 top-1/2 inline-flex size-6 -translate-y-1/2 items-center justify-center rounded-sm transition-colors duration-fast pointer-coarse:right-0 pointer-coarse:size-11 disabled:pointer-events-none disabled:opacity-50",
            onDark ? "text-on-dark-sub hover:text-on-dark" : "text-ink-sub hover:text-ink",
          )}
        >
          <Icon icon={passwordVisible ? EyeOff : Eye} size="sm" />
        </button>
      )}
    </div>
  );
}
