/** 图形、图例和提示使用同一套浏览器 CSS 色彩令牌。 */
export type ChartContext = "paper" | "dark";

interface ChartColors {
  /** 系列色序列(§8.1:玉为首,琥珀/蓝/紫为辅),按索引循环分配 */
  series: string[];
  /** 玉:首选系列色/正向指标 */
  jade: string;
  /** 琥珀:第二系列/预警 */
  warning: string;
  /** 蓝:第三系列/中性对比 */
  info: string;
  /** 冷红:仅用于异常/告警语义,不作为普通系列色 */
  danger: string;
  /** 坐标轴刻度与图例文字 */
  axis: string;
  /** 网格线/轴线 */
  grid: string;
  /** Tooltip 底色 */
  surface: string;
  /** Tooltip 正文 */
  ink: string;
}

/** 各语境的令牌名映射:改色只改 theme.css,此处只声明「用哪个令牌」 */
export const chartColors: Record<ChartContext, ChartColors> = {
  paper: {
    series: ["var(--color-jade-500)", "var(--color-warning)", "var(--color-info)", "var(--color-jade-700)"],
    jade: "var(--color-jade-500)",
    warning: "var(--color-warning)",
    info: "var(--color-info)",
    danger: "var(--color-danger)",
    axis: "var(--color-ink-sub)",
    grid: "var(--color-line)",
    surface: "var(--color-surface)",
    ink: "var(--color-ink)",
  },
  dark: {
    series: [
      "var(--color-accent)",
      "var(--color-on-dark-amber)",
      "var(--color-on-dark-blue)",
      "var(--color-on-dark-violet)",
    ],
    jade: "var(--color-accent)",
    warning: "var(--color-on-dark-amber)",
    info: "var(--color-on-dark-blue)",
    danger: "var(--color-on-dark-danger)",
    axis: "var(--color-on-dark-sub)",
    grid: "var(--color-dark-line)",
    surface: "var(--color-dark-elevated)",
    ink: "var(--color-on-dark)",
  },
};
