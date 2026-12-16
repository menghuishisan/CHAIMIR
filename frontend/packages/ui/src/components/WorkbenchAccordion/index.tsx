// 阅读区只控制展开与滚动，段内内容和状态由调用方提供。
import { useState, type ReactNode } from "react";
import { ChevronRight } from "lucide-react";
import { Accordion } from "radix-ui";
import { Icon } from "../../lib/icon";

export interface WorkbenchAccordionSection {
  /** 段编号，用于保持展开状态。 */
  id: string;
  /** 段标题(常驻可见) */
  title: string;
  /** 标题右侧的极简状态字(如「3/5 已达成」);颜色不承载信息 */
  hint?: string;
  content: ReactNode;
}

export function WorkbenchAccordion({ sections }: { sections: readonly WorkbenchAccordionSection[] }) {
  // null 表示用户主动折起全部段；undefined 保留首次展示时选中首段的行为。
  const [openId, setOpenId] = useState<string | null>();
  const activeId = openId === null
    ? ""
    : sections.find((section) => section.id === openId)?.id ?? sections[0]?.id ?? "";

  return (
    <Accordion.Root
      type="single"
      collapsible
      value={activeId}
      onValueChange={(id) => setOpenId(id || null)}
      className="flex min-h-0 flex-1 flex-col"
    >
      {sections.map(({ id, title, hint, content }) => (
        <Accordion.Item
          key={id}
          value={id}
          className="flex flex-col border-b border-dark-line data-[state=closed]:shrink-0 data-[state=open]:min-h-0 data-[state=open]:flex-1"
        >
          <Accordion.Header asChild>
            <h2 className="shrink-0">
              <Accordion.Trigger className="group pressable flex w-full items-center gap-1.5 px-3 py-2 text-left text-on-dark-sub hover:bg-dark-surface focus-visible:-outline-offset-2 data-[state=open]:font-medium data-[state=open]:text-on-dark">
                <Icon icon={ChevronRight} size="xs" className="shrink-0 text-on-dark-sub transition-transform duration-fast group-data-[state=open]:rotate-90" />
                <span className="min-w-0 flex-1 truncate text-sm">{title}</span>
                {hint ? <span className="shrink-0 text-xs font-normal text-on-dark-sub">{hint}</span> : null}
              </Accordion.Trigger>
            </h2>
          </Accordion.Header>
          <Accordion.Content forceMount className="min-h-0 flex-1 overflow-y-auto data-[state=closed]:hidden">
            {content}
          </Accordion.Content>
        </Accordion.Item>
      ))}
    </Accordion.Root>
  );
}
