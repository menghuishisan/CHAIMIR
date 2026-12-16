/**
 * frameStream:把一帧里的「无界元素」抽成按时刻排序的事件流条目(规范 §7.1 状态与事件分流)。
 *
 * 无界元素 = 消息 / 调用 —— 数量随时间增长,永远不会收敛。它们一律进右侧事件流;
 * 有界元素(节点 / 区块 / 单元格 / 阶段步骤)留在主舞台。这条分界线是「主舞台永不滚动」的前提:
 * 一旦把增长型清单和图形塞进同一个滚动容器,消息一多图形就被顶出视口。
 *
 * 取数只看元素种类,不看 layout 声明的职责:泳道消息与图上的边都是消息,
 * 哪怕作者没声明 timeline 也要进流。同一条消息常被同一帧的图与泳道同时引用(编号相同),
 * 故按编号去重 —— 泳道条目优先,它带权威的发生时刻。
 */
import { resolveEmphasis } from "./frameVisual";
import { EDGE_STATUS_TEXT, EDGE_TONE, MESSAGE_STATUS_TEXT, MESSAGE_TONE } from "./patterns/elementStatus";
import type { ElementListItem } from "./patterns/ElementList";
import type { TeachingFrame } from "@chaimir/sim-sdk";

/** 事件流条目 = 元素清单行 + 发生时刻 + 是否属于「攻击与失败」 */
export interface FrameStreamEntry extends ElementListItem {
  /** 发生时刻(推演 tick),用于按时刻分组 */
  at: number;
  /** 攻击或失败:消息丢失 / 调用未送达,供「只看攻击与失败」筛选 */
  adverse: boolean;
}

/**
 * frameStreamEntries:抽取本帧的全部事件流条目,按时刻升序、同刻按出现顺序。
 * 未声明消息模式时不占消息栏；已声明但目前没有消息时返回空列表，保留栏位。
 */
export function frameStreamEntries(frame: TeachingFrame): FrameStreamEntry[] | undefined {
  // 编号 → 条目;泳道后写覆盖图的同编号条目(泳道带准确的 at)
  const byId = new Map<string, FrameStreamEntry>();
  let hasStream = false;

  const remember = (entry: FrameStreamEntry, override: boolean) => {
    if (override || !byId.has(entry.id)) byId.set(entry.id, entry);
  };

  for (const pattern of frame.patterns) {
    if (pattern.mode === "graph") {
      hasStream = true;
      const labels = new Map(pattern.data.nodes.map(({ id, label }) => [id, label]));
      const nodeLabel = (id: string) => labels.get(id) ?? id;
      for (const edge of pattern.data.edges) {
        remember(
          {
            id: edge.id,
            label: `${nodeLabel(edge.from)} → ${nodeLabel(edge.to)}:${edge.label}`,
            tone: EDGE_TONE[edge.status],
            statusText: EDGE_STATUS_TEXT[edge.status],
            detail: edge.detail ?? edge.meta?.explanation,
            emphasis: resolveEmphasis(edge.id, frame.focus, edge.meta),
            progress: edge.process?.progress,
            progressLabel: edge.process?.label,
            lifecycle: edge.meta?.lifecycle.state,
            // 边没有独立的时刻字段:优先取过程起点,其次取生命周期起点
            at: edge.process?.startedAt ?? edge.meta?.lifecycle.fromTick ?? 0,
            adverse: edge.status === "failed",
          },
          false,
        );
      }
      continue;
    }
    if (pattern.mode === "lane") {
      hasStream = true;
      for (const message of pattern.data.messages) {
        remember(
          {
            id: message.id,
            label: `${message.from} → ${message.to}:${message.label}`,
            tone: MESSAGE_TONE[message.status],
            statusText: MESSAGE_STATUS_TEXT[message.status],
            detail: message.detail ?? message.meta?.explanation,
            emphasis: resolveEmphasis(message.id, frame.focus, message.meta),
            progress: message.process?.progress,
            progressLabel: message.process?.label,
            lifecycle: message.meta?.lifecycle.state,
            at: message.at,
            adverse: message.status === "dropped",
          },
          true,
        );
      }
    }
  }

  // Map 遍历与稳定排序保留同一时刻的首次出现顺序。
  return hasStream ? [...byId.values()].sort((left, right) => left.at - right.at) : undefined;
}
