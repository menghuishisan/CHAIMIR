/**
 * Table:列定义驱动的泛型数据表格(§5.1)。
 * 支持列对齐、等宽数字列、加载骨架与空态插槽；
 * 宽屏溢出时在容器内独立横向滚动,不带动整页。
 *
 * 行的两种可点方式(二选一):
 * - `getRowHref` + `onNavigate`:整行是链接(规范 §6.5.0 通则 4)。主列(primary,缺省第一列)的内容包在真实 `<a>` 里,
 *   键盘焦点、读屏、右键复制链接都落在它上;行内其它位置的点击按 linkActivation 处理 ——
 *   普通左键交给路由做本页跳转,中键与 Ctrl/⌘/Shift 点击在新标签页打开;悬停有底色,行尾箭头淡入。
 *   拖动选择文字时不跳转,行内按钮、勾选框等交互元素不触发整行。
 * - `onRowClick`:整行触发一个页内动作(如打开详情抽屉),主列为原生按钮。
 *
 * 传 `mobileCard` 时 `<md` 改渲行卡(§6.4.1 规则 3),只挂载当前形态，避免隐藏行的浮层和交互继续存活。
 */
import type { MouseEvent, ReactNode } from "react";
import { ChevronRight } from "lucide-react";
import { useMediaQuery } from "../../hooks/useMediaQuery";
import { cn } from "../../lib/cn";
import { Icon } from "../../lib/icon";
import { ListRow } from "../ListRow";
import { linkActivation } from "../../lib/linkActivation";

export interface TableColumn<T> {
  /** 列唯一标识；无 render 时按此键从行对象取值。 */
  key: string;
  header: ReactNode;
  align?: "left" | "right" | "center";
  /** 列宽(如 "120px" / "20%"),经 style 传入(尺寸计算属例外,不违反零任意值) */
  width?: string;
  /** 数字/哈希列:font-mono tabular-nums,保证纵向对齐 */
  mono?: boolean;
  /**
   * 整行可点时,链接或按钮位于这一列(通常是对象名所在列);都不标时用第一列。
   * 这一列的内容不得再放按钮或链接(链接和按钮里不能套交互元素)。
   */
  primary?: boolean;
  render?: (row: T) => ReactNode;
}

/** 窄屏行卡的内容(§6.4.1 规则 3):主字段一行、次要信息一行、状态徽标与箭头在右 */
export interface TableMobileCard {
  /** 主字段,如课程名;整行是链接时它就是链接文字 */
  title: ReactNode;
  /** 次要信息,如「3 学分 · 2026/09/01 起 · CHAIN26A」 */
  meta?: ReactNode;
  /** 状态徽标槽位 */
  badge?: ReactNode;
  /** 行尾动作槽位;不传且行可点时显示右向箭头示意可进入 */
  action?: ReactNode;
}

interface TableBaseProps<T> {
  columns: TableColumn<T>[];
  data: T[];
  /** 行唯一键,用于 React key */
  rowKey: (row: T) => string;
  /** loading 时渲染的骨架行数,默认 5 */
  skeletonRows?: number;
  /** 空态插槽(data 为空且非 loading 时占满整行居中渲染),由页面注入引导内容 */
  empty?: ReactNode;
  /**
   * 是否自带白卡外观(底色 + 落影 + 圆角),默认 true。
   * 放进 `DataPanel` 时传 false —— 那时容器本身就是白卡,表格再画一层就成了卡里套卡。
   */
  elevated?: boolean;
  className?: string;
}

/** 行的可点方式:整行链接(须同时给 onNavigate,交给路由做本页跳转)与页内动作二选一 */
type TableRowAction<T> =
  | { getRowHref: (row: T) => string; onNavigate: (href: string) => void; onRowClick?: never }
  | { getRowHref?: never; onNavigate?: never; onRowClick?: (row: T) => void };

/** 只有不溢出的短值对照表可显式选择在窄屏保留列。 */
type TableResponsive<T> =
  | { mobileCard: (row: T) => TableMobileCard; compact?: never; loading?: boolean }
  | { mobileCard?: never; compact: true; loading?: boolean }
  | { mobileCard?: never; compact?: never; loading: true };

export type TableProps<T> = TableBaseProps<T> & TableRowAction<T> & TableResponsive<T>;

/** 对齐方式 → 文本对齐工具类 */
const ALIGN_CLASS = {
  left: "text-left",
  right: "text-right",
  center: "text-center",
} as const;

/** 行内交互元素:事件源自它们时整行不响应 */
const INTERACTIVE_SELECTOR =
  'button, a, input, select, textarea, label, [role="button"], [role="menuitem"], [role="checkbox"], [role="switch"]';

/**
 * 无 render 时的默认取值:按 key 从行对象读取。
 * null/undefined 渲染「—」占位;string/number/boolean 直接渲染;
 * 其他类型(对象/数组等)一律渲染「—」—— 复杂值必须经 column.render 显式渲染,
 * 防止对象直塞 React 导致运行时崩溃。
 */
function defaultCell<T>(row: T, key: string): ReactNode {
  const value = (row as Record<string, unknown>)[key];
  if (value == null) return "—";
  if (typeof value === "string" || typeof value === "number") return value;
  if (typeof value === "boolean") return String(value);
  return "—";
}

function isRowSurface(event: MouseEvent<HTMLTableRowElement>): boolean {
  const { target, currentTarget } = event;
  return !event.defaultPrevented && target instanceof Element
    && currentTarget.contains(target) && !target.closest(INTERACTIVE_SELECTOR);
}

/** Table 列定义驱动的泛型数据表格;窄屏可换成行卡 */
export function Table<T>({
  columns,
  data,
  rowKey,
  loading = false,
  skeletonRows = 5,
  empty,
  getRowHref,
  onNavigate,
  onRowClick,
  mobileCard,
  compact,
  elevated = true,
  className,
}: TableProps<T>) {
  // 整行链接模式:类型上 getRowHref 与 onNavigate 成对出现,这里合成一个对象便于收窄
  const link = getRowHref && onNavigate ? { hrefOf: getRowHref, navigate: onNavigate } : null;
  const primaryKey = (columns.find((column) => column.primary) ?? columns[0])?.key;
  // 整行链接时行尾多一列装饰箭头,空态与骨架的跨列数要算上它
  const columnCount = columns.length + (link ? 1 : 0);
  const atLeastMedium = useMediaQuery("(min-width: 48rem)"); // Tailwind md
  const showCards = !compact && !atLeastMedium;

  /** 链接上的点击:普通左键交给路由;修饰键与中键保留浏览器默认行为(新标签页打开) */
  const handleAnchorClick = (event: MouseEvent<HTMLAnchorElement>, href: string) => {
    if (!link || event.defaultPrevented) return;
    if (linkActivation(event) !== "same-tab") return;
    event.preventDefault();
    link.navigate(href);
  };

  const handleRowClick = (event: MouseEvent<HTMLTableRowElement>, row: T, href?: string) => {
    if (!isRowSurface(event)) return;
    const activation = linkActivation(event);
    if (activation === "same-tab") {
      const selection = event.currentTarget.ownerDocument.getSelection();
      if (selection?.containsNode(event.currentTarget, true) && selection.toString().trim()) return;
      if (href !== undefined) link?.navigate(href);
      else onRowClick?.(row);
    } else if (href !== undefined && activation === "new-tab") {
      // 单元格仍可选中文字，只有主列的原生链接负责浏览器默认动作。
      window.open(href, "_blank", "noopener,noreferrer");
    }
  };

  const renderCell = (row: T, column: TableColumn<T>, href: string | undefined): ReactNode => {
    const content = column.render ? column.render(row) : defaultCell(row, column.key);
    if (column.key !== primaryKey) return content;
    if (href !== undefined) {
      return (
        <a href={href} onClick={(event) => handleAnchorClick(event, href)} className="block min-w-0 rounded-sm">
          {content}
        </a>
      );
    }
    if (onRowClick) {
      return (
        <button type="button" onClick={() => onRowClick(row)} className="block min-w-0 rounded-sm text-left hover:underline">
          {content}
        </button>
      );
    }
    return content;
  };

  const renderMobileCard = (row: T, { title, meta, badge, action }: TableMobileCard) => {
    const trailing = badge != null || action != null || (!link && onRowClick) ? (
      <>
        {badge}
        {action ?? (!link && onRowClick ? <Icon icon={ChevronRight} size="sm" className="text-ink-faint" /> : null)}
      </>
    ) : undefined;

    if (link) return <ListRow title={title} meta={meta} trailing={trailing} wrap href={link.hrefOf(row)} onNavigate={link.navigate} />;
    const activate = onRowClick ? { onSelect: () => onRowClick(row) } : {};
    return <ListRow title={title} meta={meta} trailing={trailing} wrap {...activate} />;
  };

  return (
    // 白卡(规范 §6.5.1):不画外框,层次靠底色与落影;elevated=false 时交给外层容器。
    // 容器内独立横向滚动(overflow-x-auto):列过宽时只滚表格,不带动整页;
    // 给了 mobileCard 的表在 <md 改渲行卡,那时不需要横滚。
    <div
      className={cn(
        "relative min-w-0",
        elevated && "rounded-lg bg-surface shadow-xs",
        !showCards && "overflow-x-auto",
        className,
      )}
      aria-busy={loading || undefined}
    >
      {showCards ? (
        <ul>
          {loading
            ? Array.from({ length: skeletonRows }, (_, index) => (
                <li key={`card-skeleton-${index}`} className="border-b border-line px-4 py-3 last:border-b-0">
                  <div className="h-4 w-2/3 rounded-sm skeleton-shimmer" />
                  <div className="mt-2 h-3 w-1/2 rounded-sm skeleton-shimmer" />
                </li>
              ))
            : data.length === 0
              ? <li className="px-4 py-12 text-center text-ink-sub">{empty}</li>
              : mobileCard && data.map((row) => (
                  <li key={rowKey(row)} className="border-b border-line last:border-b-0">
                    {renderMobileCard(row, mobileCard(row))}
                  </li>
                ))}
        </ul>
      ) : (
        <table className="w-full border-collapse">
          <thead>
            <tr className="border-b border-line">
              {columns.map((column) => (
                <th
                  key={column.key}
                  scope="col"
                  style={column.width ? { width: column.width } : undefined}
                  className={cn("px-4 py-3 text-sm font-medium text-ink-sub", ALIGN_CLASS[column.align ?? "left"])}
                >
                  {column.header}
                </th>
              ))}
              {/* 行尾箭头列是纯装饰,表头与各行都对读屏隐藏,列数保持一致 */}
              {link && <td aria-hidden="true" className="w-10" />}
            </tr>
          </thead>
          <tbody>
            {loading ? (
              // 加载态:按 skeletonRows 渲染微光骨架行,预留空间防布局跳动
              Array.from({ length: skeletonRows }, (_, rowIndex) => (
                <tr key={`skeleton-${rowIndex}`} className="border-t border-line">
                  {columns.map((column) => (
                    <td key={column.key} className="px-4 py-3.5">
                      <div className="h-4 w-full rounded-sm skeleton-shimmer" />
                    </td>
                  ))}
                  {link && <td aria-hidden="true" />}
                </tr>
              ))
            ) : data.length === 0 ? (
              // 空态:占满整行居中,内容由 empty 插槽注入(引导文案/行动按钮)
              <tr className="border-t border-line">
                <td colSpan={columnCount} className="px-4 py-12 text-center text-ink-sub">
                  {empty}
                </td>
              </tr>
            ) : (
              data.map((row) => {
                const href = link ? link.hrefOf(row) : undefined;
                return (
                  <tr
                    key={rowKey(row)}
                    onClick={href !== undefined || onRowClick ? (event) => handleRowClick(event, row, href) : undefined}
                    onAuxClick={href === undefined ? undefined : (event) => {
                      if (event.button === 1) handleRowClick(event, row, href);
                    }}
                    onMouseDown={href === undefined ? undefined : (event) => {
                      if (event.button === 1 && isRowSurface(event)) event.preventDefault();
                    }}
                    className={cn(
                      "group border-t border-line transition-colors duration-fast hover:bg-surface-hover",
                      (href !== undefined || onRowClick) && "cursor-pointer",
                    )}
                  >
                    {columns.map((column) => (
                      <td
                        key={column.key}
                        className={cn(
                          "px-4 py-3.5 text-base text-ink",
                          ALIGN_CLASS[column.align ?? "left"],
                          column.mono && "font-mono tabular-nums",
                        )}
                      >
                        {renderCell(row, column, href)}
                      </td>
                    ))}
                    {href !== undefined && (
                      <td aria-hidden="true" className="w-10 pr-3 text-right">
                        {/* 悬停或行内获得焦点时淡入;触屏没有悬停,直接显示 */}
                        <Icon
                          icon={ChevronRight}
                          size="sm"
                          className="inline-block text-ink-faint opacity-0 transition-opacity duration-fast group-hover:opacity-100 group-focus-within:opacity-100 pointer-coarse:opacity-100"
                        />
                      </td>
                    )}
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      )}
    </div>
  );
}
