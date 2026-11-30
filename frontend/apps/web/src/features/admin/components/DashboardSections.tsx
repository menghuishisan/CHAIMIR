// 两级管理看板共用的关键数字、构成比例和待办入口。

import type { ReactNode } from 'react'
import { Link } from 'react-router'
import { ChevronRight } from 'lucide-react'
import type { Dashboard } from '@chaimir/api-client'
import { cn, Icon, Skeleton } from '@chaimir/ui'
import { ResourceError } from '../../../components/ResourceState'
import type { AsyncResourceState } from '../../../hooks/useAsyncResource'
import { formatDateTime, formatRelativeOccurrence } from '../../../utils/formatters'

interface KeyFigureProps {
  label: string
  value: number
  /** 一句口径(这个数字数的是什么) */
  hint: string
  /** 次要数字,如「活跃 312」 */
  secondary?: string
  /** 可选的比例条(师生构成、配额使用) */
  children?: ReactNode
}

/** KeyFigure 一张关键数字小卡:名称、大数字、次要数字、口径,可带比例条 */
function KeyFigure({ label, value, hint, secondary, children }: KeyFigureProps) {
  return (
    <div className="flex flex-col gap-1 rounded-lg bg-surface p-4 shadow-xs">
      <p className="text-sm text-ink-sub">{label}</p>
      <p className="flex flex-wrap items-baseline gap-x-2">
        <span className="text-stat font-bold tabular-nums text-ink">{value.toLocaleString('zh-CN')}</span>
        {secondary ? <span className="text-sm tabular-nums text-ink-sub">{secondary}</span> : null}
      </p>
      {children}
      <p className="text-xs text-ink-sub">{hint}</p>
    </div>
  )
}

/** 两类人数的比例条，文字同时表达人数，不只依赖颜色。 */
function RatioBar({ left, right }: { left: { label: string; value: number }; right: { label: string; value: number } }) {
  const total = left.value + right.value
  const leftShare = total > 0 ? Math.round((left.value / total) * 100) : 0
  return (
    <div className="mt-1 flex flex-col gap-1">
      <div
        role="img"
        aria-label={`${left.label} ${left.value} 人,${right.label} ${right.value} 人`}
        className="flex h-2 overflow-hidden rounded-full bg-surface-sunken"
      >
        {total > 0 ? (
          <>
            {/* 动态宽度:占比来自接口数据,属于运行时计算值 */}
            <span className="h-full bg-primary" style={{ width: `${leftShare}%` }} />
            <span className="h-full flex-1 bg-primary-soft" />
          </>
        ) : null}
      </div>
      <p className="flex justify-between text-xs tabular-nums text-ink-sub">
        <span>
          {left.label} {left.value}
        </span>
        <span>
          {right.label} {right.value}
        </span>
      </p>
    </div>
  )
}

/** UsageBar 配额使用比例条:超过 85% 用警示色 */
function UsageBar({ used, limit }: { used: number; limit: number }) {
  const share = limit > 0 ? Math.min(100, Math.round((used / limit) * 100)) : 0
  return (
    <div className="mt-1 flex flex-col gap-1">
      <div
        role="progressbar"
        aria-label="实验环境并发使用比例"
        aria-valuenow={share}
        aria-valuemin={0}
        aria-valuemax={100}
        className="h-2 overflow-hidden rounded-full bg-surface-sunken"
      >
        {/* 动态宽度:使用比例来自接口数据,属于运行时计算值 */}
        <span className={cn('block h-full', share >= 85 ? 'bg-warning' : 'bg-primary')} style={{ width: `${share}%` }} />
      </div>
      <p className="text-xs tabular-nums text-ink-sub">
        并发上限 {limit},已用 {share}%
      </p>
    </div>
  )
}

/** 按看板契约展示关键数字、组成和环境配额。 */
export function DashboardKeyFigures({ dashboard }: { dashboard: Dashboard }) {
  const quota = dashboard.resource_quota_snapshot
  return (
    <section aria-label="关键数字" className="metric-band mb-6 gap-4">
      {dashboard.tenant_count !== undefined ? <KeyFigure label="学校" value={dashboard.tenant_count} hint="已开通的学校" /> : null}
      <KeyFigure
        label="账号"
        value={dashboard.account_count}
        secondary={`活跃 ${dashboard.active_account_count}`}
        hint="含管理员;活跃指近期有登录"
      />
      <KeyFigure label="师生" value={dashboard.teacher_count + dashboard.student_count} hint="教师与学生合计,不含管理员">
        <RatioBar left={{ label: '教师', value: dashboard.teacher_count }} right={{ label: '学生', value: dashboard.student_count }} />
      </KeyFigure>
      <KeyFigure label="课程" value={dashboard.course_count} secondary={`进行中 ${dashboard.active_course_count}`} hint="全部课程" />
      <KeyFigure
        label="实验"
        value={dashboard.experiment_count}
        secondary={`运行中实例 ${dashboard.active_instance_count}`}
        hint="已编排的实验"
      />
      <KeyFigure label="竞赛" value={dashboard.contest_count} secondary={`进行中 ${dashboard.active_contest_count}`} hint="全部赛事" />
      <KeyFigure label="实验环境" value={dashboard.active_sandbox_count} hint="正在占用运行资源的环境">
        {quota && quota.max_concurrent_sandbox > 0 ? <UsageBar used={dashboard.active_sandbox_count} limit={quota.max_concurrent_sandbox} /> : null}
      </KeyFigure>
    </section>
  )
}

interface AttentionItem {
  key: string
  label: string
  resource: Pick<AsyncResourceState<number>, 'status' | 'data' | 'error' | 'reload'>
  to: string
}

/**
 * 「需要处理」的业务链接始终可用；失败重试与链接分开。
 */
export function DashboardAttention({ items }: { items: AttentionItem[] }) {
  return (
    <section aria-labelledby="dashboard-attention-title" className="mb-8">
      <h2 id="dashboard-attention-title" className="mb-3 text-md font-semibold text-ink">
        需要处理
      </h2>
      <ul className="card-grid gap-4">
        {items.map(({ key, label, to, resource }) => {
          const loading = resource.status === 'loading'
          const failed = resource.status === 'error'
          const count = loading || failed ? null : resource.data
          return (
            <li key={key} className="rounded-lg bg-surface shadow-xs transition-shadow duration-fast hover:shadow-sm">
              <Link
                to={to}
                className={cn('group flex items-center justify-between gap-3 rounded-lg p-4 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent', !failed && 'h-full')}
              >
                <div className="min-w-0" aria-busy={loading || undefined}>
                  <span className="block text-sm text-ink-sub">{label}</span>
                  {loading ? <Skeleton variant="line" width="half" className="mt-2" /> : null}
                  {count !== null ? (
                    <span className={cn('mt-1 block text-stat font-bold tabular-nums', count > 0 ? 'text-warning' : 'text-ink')}>
                      {count}
                    </span>
                  ) : null}
                  {count === 0 ? <span className="block text-xs text-ink-sub">没有待处理</span> : null}
                </div>
                <Icon icon={ChevronRight} size="sm" className="shrink-0 text-ink-faint group-hover:text-primary" />
              </Link>
              {failed ? <ResourceError resource={resource} surface="compact" /> : null}
            </li>
          )
        })}
      </ul>
    </section>
  )
}

/** DashboardGeneratedNote 概览的快照时间:概览按周期聚合,不是实时值 */
export function DashboardGeneratedNote({ generatedAt }: { generatedAt: string }) {
  return (
    <span className="text-sm text-ink-sub" title={formatDateTime(generatedAt)}>
      概览生成于 {formatRelativeOccurrence(generatedAt)},不是实时值
    </span>
  )
}
