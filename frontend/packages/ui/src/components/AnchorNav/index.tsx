/** 分组配置页目录：宽屏左侧吸顶，窄屏横向滚动。 */
import { cn } from "../../lib/cn";
import { linkActivation } from "../../lib/linkActivation";

export interface AnchorNavItem {
  /** 目标分组的 DOM id(不带 #) */
  id: string;
  /** 分组名(用户向) */
  label: string;
}

export interface AnchorNavProps {
  /** 无障碍名称,如「学校配置分组」 */
  label: string;
  items: readonly AnchorNavItem[];
  /** 当前所在分组 id */
  activeId?: string;
  /** 本页定位成功时返回 true，阻止浏览器重复跳转。 */
  onSelect?: (id: string) => boolean;
  className?: string;
}

/** AnchorNav 页内分组锚点导航(配置表单族) */
export function AnchorNav({ label, items, activeId, onSelect, className }: AnchorNavProps) {
  return (
    <nav
      aria-label={label}
      className={cn(
        // <lg:横向一条可滚 chips;≥lg:竖列吸顶。顶栏在纸面滚动区之外,
        // 吸顶位置只留与页面边距一致的空隙,不再让出顶栏高度
        "flex gap-2 overflow-x-auto pb-1",
        "lg:sticky lg:top-6 lg:flex-col lg:gap-0.5 lg:overflow-visible lg:pb-0",
        className,
      )}
    >
      {items.map((item) => {
        const isActive = item.id === activeId;
        return (
          <a
            key={item.id}
            href={`#${encodeURIComponent(item.id)}`}
            aria-current={isActive ? "true" : undefined}
            onClick={(event) => {
              if (!event.defaultPrevented && linkActivation(event) === "same-tab" && onSelect?.(item.id)) {
                event.preventDefault();
              }
            }}
            className={cn(
              "hit-target shrink-0 whitespace-nowrap rounded-full px-3 py-1.5 text-sm transition-colors duration-fast ease-out",
              // ≥lg 是竖列条目:去掉胶囊圆角,改用左侧激活条,与侧栏语言一致
              "lg:rounded-md lg:px-3 lg:py-2",
              isActive
                ? "bg-primary-soft font-medium text-primary"
                : "text-ink-sub hover:bg-surface-hover hover:text-ink",
            )}
          >
            {item.label}
          </a>
        );
      })}
    </nav>
  );
}
