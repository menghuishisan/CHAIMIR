// 平台与校管共用的审计查询、导出和只读详情。

import { useMemo, useState, type ReactNode } from 'react'
import { Download, FileText } from 'lucide-react'
import type { AuditLogEntry } from '@chaimir/api-client'
import {
  FilterField,
  FilterBar,
  DataPanel,
  Button,
  Callout,
  DescriptionList,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  Input,
  PageHeader,
  PageScaffold,
  Pagination,
  Select,
  Table,
  toast,
  type DescriptionItem,
  type TableColumn,
} from '@chaimir/ui'
import { Link } from 'react-router'
import { api } from '../../../app/api'
import { ResourceState } from '../../../components/ResourceState'
import { usePagedResource, useUrlState } from '../../../hooks'
import { facetGroup } from '../../../utils/facets'
import { formatDateTimeSeconds, formatRelativeOccurrence } from '../../../utils/formatters'
import {
  auditActionLabel,
  auditActorRoleLabel,
  auditTargetTypeLabel,
  alertStatusLabel,
} from '../../../utils/labels/admin'
import { accountStatusLabel, tenantStatusLabel } from '../../../utils/labels/identity'
import { courseStatusLabel } from '../../../utils/labels/teaching'
import { contestStatusLabel } from '../../../utils/labels/contest'
import { userFacingErrorMessage } from '../../../utils/userFacingError'
import { auditDetailRows, auditObjectHint, type AuditDetailLookups } from '../auditDetail'
import { auditActionFilter, auditActorFilter, auditDayRange } from '../auditFilters'
import { TraceIdCell } from './TraceIdCell'

/** 「不限」在下拉框里的取值(Select 不接受空串作选项值) */
export const AUDIT_ALL = 'all'

/** 地址参数:target 对象类型、action 动作、actor 操作人、school 学校(平台端)、from/to 起止日期(YYYY-MM-DD);页码在 page */
const AUDIT_QUERY = {
  target: { defaultValue: AUDIT_ALL },
  action: { defaultValue: AUDIT_ALL },
  actor: { defaultValue: '' },
  school: { defaultValue: '' },
  from: { defaultValue: '' },
  to: { defaultValue: '' },
} as const

// 同一状态数字在不同领域含义不同，必须按被审计对象解释。
const STATUS_LABELS = new Map<string, (value: number) => string | undefined>([
  ['identity.account', accountStatusLabel],
  ['identity.tenant', tenantStatusLabel],
  ['alert_event', alertStatusLabel],
  ['teaching.course', courseStatusLabel],
  ['contest', contestStatusLabel],
])

/** 一个对象类型筛选项:值是 target_type,文字取自标签表 */
export interface AuditTargetOption {
  value: string
  label: string
}

/** 操作人筛选:学校端按人筛,平台端没有跨校的人员名单,不提供 */
export interface AuditActorFilter {
  /** 渲染操作人选择器;value 为空串表示不限 */
  render: (value: string, onChange: (accountId: string) => void) => ReactNode
}

export interface AuditLogPageProps {
  title: string
  /** 页头下的一句范围说明 */
  description: string
  /** 对象类型筛选项(不含「全部」) */
  targetOptions: readonly AuditTargetOption[]
  /** 表格里「操作人」一列的内容 */
  renderActor: (entry: AuditLogEntry) => ReactNode
  /** 详情抽屉里「操作人」一行的文字 */
  actorText: (entry: AuditLogEntry) => string
  /** 详情里需要查表的附加项(如学生姓名);不传则这些项不展示 */
  detailLookups?: AuditDetailLookups
  /** 打开一条记录的详情时调用:页面可借此按需读取详情里要查表的项(如那位学生是谁) */
  onDetailOpen?: (entry: AuditLogEntry) => void
  /** 操作人筛选;不传则工具条上没有这一项 */
  actorFilter?: AuditActorFilter
  /** 学校筛选(只有平台端):渲染学校选择器,value 为空串表示全平台;学校端不传 */
  schoolFilter?: AuditActorFilter
  /** 平台端额外的一列与一行(所属学校);学校端不传 */
  tenantColumn?: {
    header: string
    render: (entry: AuditLogEntry) => ReactNode
    text: (entry: AuditLogEntry) => string
  }
  /** 任务与下载页路径(导出后去那里取文件) */
  taskPath: string
}

/** AuditLogPage 审计查询:筛选全部写进地址,导出按当前筛选生成文件 */
export function AuditLogPage({
  title,
  description,
  targetOptions,
  renderActor,
  actorText,
  detailLookups,
  onDetailOpen,
  actorFilter,
  schoolFilter,
  tenantColumn,
  taskPath,
}: AuditLogPageProps) {
  const [query, setQuery] = useUrlState(AUDIT_QUERY)
  const [detail, setDetail] = useState<AuditLogEntry>()
  /** openDetail 打开一条记录的详情,并告诉页面打开的是哪一条 */
  const openDetail = (entry: AuditLogEntry) => {
    setDetail(entry)
    onDetailOpen?.(entry)
  }
  const [exporting, setExporting] = useState(false)
  const [exportError, setExportError] = useState<string>()

  // 地址是外部输入:认不出的对象类型、动作、操作人和日期都当作不筛选
  const target = targetOptions.some((option) => option.value === query.target)
    ? query.target
    : undefined
  const action = auditActionFilter(query.action)
  const actor = actorFilter ? auditActorFilter(query.actor) : undefined
  // 学校编号与账号编号同为雪花编号,复用同一校验;学校端没有这一项
  const school = schoolFilter ? auditActorFilter(query.school) : undefined
  const range = auditDayRange(query.from, query.to)
  const filters = useMemo(
    () => ({
      target_type: target,
      action,
      tenant_id: school,
      actor_id: actor,
      from: range.params.from,
      to: range.params.to,
    }),
    [action, actor, range.params.from, range.params.to, school, target]
  )
  const filtered = Object.values(filters).some((value) => value !== undefined)

  const logs = usePagedResource<AuditLogEntry>(
    (params) => api.admin.queryAudit({ ...filters, ...params }),
    [filters],
    { urlPageKey: 'page' }
  )

  // 动作下拉:接口按当前筛选返回各动作的全量条数,按条数从多到少排;当前选中但不在分组里的动作也保留
  const actionCounts = facetGroup(
    logs.status === 'success' || logs.status === 'empty' ? logs.data?.facets : undefined,
    'action'
  )
  const actionOptions = useMemo(() => {
    const entries = Object.entries(actionCounts ?? {}).sort(
      (a, b) => b[1] - a[1] || a[0].localeCompare(b[0])
    )
    if (action && !entries.some(([value]) => value === action)) entries.unshift([action, 0])
    return [
      { value: AUDIT_ALL, label: '全部动作' },
      ...entries.map(([value, count]) => ({
        value,
        label: `${auditActionLabel(value)}(${count})`,
      })),
    ]
  }, [action, actionCounts])

  /** exportLogs 按当前筛选创建导出任务;文件在任务与下载页取 */
  const exportLogs = async () => {
    setExporting(true)
    setExportError(undefined)
    try {
      await api.admin.exportAudit(filters)
      toast.success('导出任务已创建,完成后可在「任务与下载」取文件')
    } catch (error) {
      setExportError(userFacingErrorMessage(error, '导出任务没有创建成功,请稍后重试。'))
    } finally {
      setExporting(false)
    }
  }

  const columns: TableColumn<AuditLogEntry>[] = [
    {
      key: 'created_at',
      header: '时间',
      render: (entry) => (
        <span
          className="whitespace-nowrap font-mono text-xs tabular-nums text-ink-sub"
          title={formatRelativeOccurrence(entry.created_at)}
        >
          {formatDateTimeSeconds(entry.created_at)}
        </span>
      ),
    },
    ...(tenantColumn
      ? [{ key: 'tenant_id', header: tenantColumn.header, render: tenantColumn.render }]
      : []),
    { key: 'actor_id', header: '操作人', render: renderActor },
    {
      key: 'action',
      header: '动作',
      primary: true,
      render: (entry) => (
        <span className="font-medium text-ink">{auditActionLabel(entry.action)}</span>
      ),
    },
    {
      key: 'target_type',
      header: '对象',
      render: (entry) => {
        const hint = auditObjectHint(entry.detail)
        return (
          <span className="min-w-0">
            <span className="block text-sm text-ink">
              {auditTargetTypeLabel(entry.target_type)}
            </span>
            {hint ? (
              <span className="block max-w-56 truncate text-xs text-ink-sub">{hint}</span>
            ) : null}
          </span>
        )
      },
    },
    {
      key: 'ip',
      header: '来源地址',
      render: (entry) => (
        <span className="whitespace-nowrap font-mono text-xs text-ink-sub">{entry.ip || '—'}</span>
      ),
    },
    {
      key: 'trace_id',
      header: '追踪编号',
      render: (entry) => <TraceIdCell traceId={entry.trace_id} />,
    },
  ]

  return (
    <PageScaffold>
      <PageHeader
        title={title}
        description={description}
        actions={
          <Button
            variant="outline"
            leftIcon={Download}
            loading={exporting}
            onClick={() => void exportLogs()}
          >
            导出
          </Button>
        }
      />

      {exportError ? (
        <Callout tone="danger" className="mb-4">
          {exportError}
        </Callout>
      ) : null}

      <DataPanel
        label="审计记录"
        filter={
          <FilterBar label="审计记录筛选">
            <FilterField label="对象类型" htmlFor="audit-target">
              <Select
                id="audit-target"
                value={target ?? AUDIT_ALL}
                onValueChange={(value) => setQuery({ target: value })}
                options={[{ value: AUDIT_ALL, label: '全部对象' }, ...targetOptions]}
                className="w-full sm:w-40"
              />
            </FilterField>
            <FilterField label="动作" htmlFor="audit-action">
              <Select
                id="audit-action"
                value={action ?? AUDIT_ALL}
                onValueChange={(value) => setQuery({ action: value })}
                options={actionOptions}
                className="w-full sm:w-56"
              />
            </FilterField>
            {schoolFilter ? (
              <div className="w-full sm:w-56">
                {schoolFilter.render(school ?? '', (tenantId) => setQuery({ school: tenantId }))}
              </div>
            ) : null}
            {actorFilter ? (
              <div className="w-full sm:w-56">
                {actorFilter.render(actor ?? '', (accountId) => setQuery({ actor: accountId }))}
              </div>
            ) : null}
            <FilterField label="开始日期" htmlFor="audit-from">
              <Input
                id="audit-from"
                type="date"
                value={range.from}
                max={range.to || undefined}
                onChange={(event) => setQuery({ from: event.target.value })}
                className="w-40"
              />
            </FilterField>
            <FilterField label="结束日期" htmlFor="audit-to">
              <Input
                id="audit-to"
                type="date"
                value={range.to}
                min={range.from || undefined}
                onChange={(event) => setQuery({ to: event.target.value })}
                className="w-40"
              />
            </FilterField>
            {filtered ? (
              <Button
                variant="ghost"
                size="sm"
                onClick={() =>
                  setQuery({ target: AUDIT_ALL, action: AUDIT_ALL, actor: '', school: '', from: '', to: '' })
                }
              >
                清空筛选
              </Button>
            ) : null}
          </FilterBar>
        }
        footer={
          <div className="flex flex-wrap items-center justify-between gap-3">
            <Pagination {...logs.pagination} />
            <Link to={taskPath} className="text-sm text-ink-sub underline-offset-4 hover:text-ink hover:underline">
              导出的文件在「任务与下载」
            </Link>
          </div>
        }
      >
        <ResourceState
          resource={logs}
          emptyIcon={FileText}
          emptyTitle={filtered ? '没有符合条件的记录' : '还没有审计记录'}
          emptyDescription={
            filtered
              ? '换个条件再试,或清空筛选查看全部记录。'
              : '账号、配置、成绩等敏感操作发生后会记录在这里。'
          }
          skeleton={<Table columns={columns} data={[]} rowKey={() => ''} elevated={false} loading />}
        >
          {(page) => (
            <Table
              columns={columns}
              elevated={false}
              data={page.list}
              rowKey={(entry) => entry.id}
              onRowClick={openDetail}
              // <md 换行卡:动作一行;时间、操作人、对象一行
              mobileCard={(entry) => ({
                title: auditActionLabel(entry.action),
                meta: `${formatDateTimeSeconds(entry.created_at)} · ${actorText(entry)} · ${auditTargetTypeLabel(entry.target_type)}`,
              })}
            />
          )}
        </ResourceState>
      </DataPanel>

      {detail ? (
        <AuditDetailDrawer
          entry={detail}
          actorText={actorText}
          tenantText={tenantColumn?.text}
          detailLookups={detailLookups}
          onClose={() => setDetail(undefined)}
        />
      ) : null}
    </PageScaffold>
  )
}

interface AuditDetailDrawerProps {
  entry: AuditLogEntry
  actorText: (entry: AuditLogEntry) => string
  tenantText?: (entry: AuditLogEntry) => string
  detailLookups?: AuditDetailLookups
  onClose: () => void
}

/** 展示审计元信息与已登记的领域详情，不暴露未知字段。 */
function AuditDetailDrawer({
  entry,
  actorText,
  tenantText,
  detailLookups,
  onClose,
}: AuditDetailDrawerProps) {
  const items: DescriptionItem[] = [
    { term: '时间', description: formatDateTimeSeconds(entry.created_at), mono: true },
    ...(tenantText ? [{ term: '所属', description: tenantText(entry) }] : []),
    { term: '操作人', description: actorText(entry) },
    { term: '操作人身份', description: auditActorRoleLabel(entry.actor_role) },
    { term: '动作', description: auditActionLabel(entry.action) },
    { term: '对象类型', description: auditTargetTypeLabel(entry.target_type) },
    ...auditDetailRows(entry.detail, {
      ...detailLookups,
      status: (value) =>
        typeof value === 'number' ? STATUS_LABELS.get(entry.target_type)?.(value) : undefined,
    }).map((row) => ({
      term: row.term,
      description: row.value,
      mono: row.mono,
    })),
    { term: '来源地址', description: entry.ip || '没有记录', mono: Boolean(entry.ip) },
    { term: '追踪编号', description: <TraceIdCell traceId={entry.trace_id} full /> },
  ]
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent variant="right">
        <DialogHeader>
          <DialogTitle>{auditActionLabel(entry.action)}</DialogTitle>
          <DialogDescription>
            审计记录只能查看,不能修改或删除。报障时请提供追踪编号。
          </DialogDescription>
        </DialogHeader>
        <DialogBody>
          <DescriptionList items={items} />
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}
