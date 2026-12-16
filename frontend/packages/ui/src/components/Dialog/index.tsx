import { Dialog as DialogPrimitive } from "radix-ui";
import { cva } from "class-variance-authority";
import { X } from "lucide-react";
import { useRef, type ComponentPropsWithRef, type HTMLAttributes } from "react";
import { cn } from "../../lib/cn";
import { IconButton } from "../IconButton";

export const Dialog = DialogPrimitive.Root;
export const DialogTrigger = DialogPrimitive.Trigger;

const panel = cva("fixed flex flex-col shadow-lg", {
  variants: {
    variant: {
      center:
        "inset-x-0 bottom-0 z-modal max-h-dialog overflow-y-auto overscroll-contain rounded-t-pane pb-safe-area-bottom md:inset-x-4 md:inset-y-0 md:m-auto md:h-fit md:rounded-lg md:pb-0 max-md:data-[state=open]:animate-slide-in-bottom max-md:data-[state=closed]:animate-slide-out-bottom md:data-[state=open]:animate-modal-in md:data-[state=closed]:animate-modal-out",
      right:
        "inset-y-0 right-0 z-drawer h-dvh w-full overflow-y-auto overscroll-contain pb-safe-area-bottom md:max-w-lg data-[state=open]:animate-slide-in-right data-[state=closed]:animate-slide-out-right",
      left:
        "inset-y-0 left-0 z-drawer h-full w-full max-w-xs data-[state=open]:animate-slide-in-left data-[state=closed]:animate-slide-out-left",
    },
    onDark: {
      true: "bg-dark-bg text-on-dark",
      false: "bg-surface text-ink",
    },
  },
});

const sizeClass = {
  default: undefined,
  sm: "md:max-w-md",
  md: "md:max-w-lg",
  lg: "md:max-w-2xl",
  xl: "md:max-w-4xl",
  wide: "md:max-w-220",
};

type DialogContentProps = ComponentPropsWithRef<typeof DialogPrimitive.Content> &
  (
    | { variant?: "center"; size?: "sm" | "md" | "lg" | "xl" }
    | { variant: "right"; size?: "wide" }
    | { variant: "left"; size?: never }
  ) & { onDark?: boolean; showClose?: boolean };

export function DialogContent({
  variant = "center",
  size,
  onDark = false,
  showClose = true,
  className,
  children,
  onOpenAutoFocus,
  onCloseAutoFocus,
  ...props
}: DialogContentProps) {
  const returnFocus = useRef<HTMLElement | null>(null);
  const centered = variant === "center";
  return (
    <DialogPrimitive.Portal>
      <DialogPrimitive.Overlay
        className={cn(
          "fixed inset-0 bg-substrate/60 animate-fade-in data-[state=closed]:animate-fade-out",
          centered ? "z-modal" : "z-drawer",
        )}
      />
      <DialogPrimitive.Content
        className={cn(panel({ variant, onDark }), sizeClass[size ?? (centered ? "md" : "default")], className)}
        onOpenAutoFocus={(event) => {
          const active = document.activeElement;
          returnFocus.current = active instanceof HTMLElement && active.matches(":focus-visible") ? active : null;
          onOpenAutoFocus?.(event);
        }}
        onCloseAutoFocus={(event) => {
          onCloseAutoFocus?.(event);
          const target = returnFocus.current;
          returnFocus.current = null;
          // Radix 没有 Trigger 时不会恢复焦点。若页面已移走焦点，尊重新的位置。
          if (!event.defaultPrevented && document.activeElement === document.body && target?.isConnected) {
            target.focus({ preventScroll: true });
            if (document.activeElement === target) event.preventDefault();
          }
        }}
        {...props}
      >
        {children}
        {showClose && (
          <DialogPrimitive.Close asChild>
            <IconButton
              icon={X}
              aria-label="关闭"
              variant={onDark ? "on-dark" : "ghost"}
              className={cn("absolute right-4 top-4", onDark && "border-0")}
            />
          </DialogPrimitive.Close>
        )}
      </DialogPrimitive.Content>
    </DialogPrimitive.Portal>
  );
}

export function DialogHeader({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      className={cn("flex shrink-0 flex-col gap-1 border-b border-line px-4 py-4 pr-16 md:px-6 md:pr-16", className)}
      {...props}
    />
  );
}

export function DialogTitle({ className, ...props }: ComponentPropsWithRef<typeof DialogPrimitive.Title>) {
  return <DialogPrimitive.Title className={cn("text-lg font-semibold", className)} {...props} />;
}

export function DialogDescription({
  className,
  ...props
}: ComponentPropsWithRef<typeof DialogPrimitive.Description>) {
  return <DialogPrimitive.Description className={cn("text-sm text-ink-sub", className)} {...props} />;
}

export function DialogBody({ className, ...props }: ComponentPropsWithRef<"div">) {
  return <div className={cn("min-h-20 grow overflow-y-auto px-4 py-4 md:px-6", className)} {...props} />;
}

export function DialogFooter({ className, ...props }: HTMLAttributes<HTMLDivElement>) {
  return (
    <div
      className={cn(
        "flex shrink-0 flex-wrap items-center justify-end gap-3 border-t border-line px-4 py-4 md:px-6",
        className,
      )}
      {...props}
    />
  );
}
