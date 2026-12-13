import { Download, FileDown, ListChecks, LoaderCircle } from 'lucide-react'
import { TRANSFER_STATUS, type TransferTask } from '@chaimir/api-client'
import {
  Button,
  Callout,
  Icon,
  PageHeader,
  PageScaffold,
  Pagination,
  Skeleton,
  StatusIndicator,
} from '@chaimir/ui'
import { api } from '../../../app/api'
import { ResourceError } from '../../../components/ResourceState'
import { usePagedResource, usePageLocation, useVisiblePolling } from '../../../hooks'
import { formatDateTime, formatFileSize, formatRelativeOccurrence } from '../../../utils/formatters'
import { transferTaskStatusLabel, transferTaskSubjectLabel } from '../../../utils/labels/transfer'
import { TRANSFER_ACTIVE_STATUSES, transferTaskStatusTone } from '../../../utils/transfer'
import { useTaskArtifactDownload } from '../useTaskArtifactDownload'

/** 有进行中的任务时的自动读取间隔 */
const ACTIVE_POLL_MS = 5_000

/**
 * TransferTasksPage 列出导出任务并提供产物下载。
 */
export default function TransferTasksPage() {
  usePageLocation([{ label: '任务与下载' }])
  const { downloadingId, downloadError, download } = useTaskArtifactDownload()

  const tasks = usePagedResource<TransferTask>((params) => api.transfer.listTasks(params), [], {
    urlPageKey: 'page',
  })
  const list = tasks.data?.list ?? []
  const hasActive = list.some((task) => TRANSFER_ACTIVE_STATUSES.has(task.status))
  // 有进行中的任务且页面可见时每 5 秒重读当前页;全部结束即停
  useVisiblePolling(hasActive, tasks.refreshInBackground, ACTIVE_POLL_MS)

  return (
    <PageScaffold>
      <div className="max-w-4xl">
        <PageHeader title="任务与下载" description="查看你发起的导出，处理完成后下载文件。" />

        {downloadError ? (
          <Callout tone="danger" className="mb-4">
            {downloadError}
          </Callout>
        ) : null}

        {tasks.status === 'error' ? (
          <ResourceError resource={tasks} />
        ) : tasks.status === 'loading' && !tasks.data ? (
          <div aria-busy="true" className="rounded-lg bg-surface p-4 shadow-xs">
            <Skeleton variant="line" lines={5} />
          </div>
        ) : list.length === 0 ? (
          <div className="flex flex-col items-center rounded-lg bg-surface px-6 py-14 text-center shadow-xs">
            <Icon icon={ListChecks} size="lg" className="text-ink-faint" />
            <p className="mt-3 text-md font-semibold text-ink">还没有任务</p>
            <p className="mt-1.5 text-sm text-ink-sub">
              发起审计记录或课程成绩导出后，可在这里查看进度并下载文件。
            </p>
          </div>
        ) : (
          <>
            <ul
              className="divide-y divide-line overflow-hidden rounded-lg bg-surface shadow-xs"
              aria-live="polite"
            >
              {list.map((task) => (
                <li key={task.task_id}>
                  <TaskRow
                    task={task}
                    downloading={downloadingId === task.task_id}
                    onDownload={() => void download(task)}
                  />
                </li>
              ))}
            </ul>
            <div className="mt-4">
              <Pagination
                page={tasks.page}
                pageSize={tasks.pageSize}
                total={tasks.total}
                onPageChange={tasks.setPage}
              />
            </div>
            {hasActive ? (
              <p className="mt-3 text-sm text-ink-sub">有任务在处理,页面会每 5 秒更新一次状态。</p>
            ) : null}
          </>
        )}
      </div>
    </PageScaffold>
  )
}

/** TaskRow 一条任务:类型图标、任务名与文件名、发起时间、状态;完成给下载,失败写原因 */
function TaskRow({
  task,
  downloading,
  onDownload,
}: {
  task: TransferTask
  downloading: boolean
  onDownload: () => void
}) {
  const active = TRANSFER_ACTIVE_STATUSES.has(task.status)
  const failed = task.status === TRANSFER_STATUS.FAILED
  const done = task.status === TRANSFER_STATUS.SUCCEEDED
  return (
    <div className="flex flex-wrap items-center gap-3 px-4 py-3.5 sm:flex-nowrap">
      <span className="grid size-10 shrink-0 place-items-center rounded-md bg-surface-hover text-ink-sub">
        <Icon icon={FileDown} size="md" />
      </span>
      <div className="min-w-0 flex-1">
        <p className="truncate text-base font-medium text-ink">
          {transferTaskSubjectLabel(task.subject)}
        </p>
        <p className="truncate text-sm text-ink-sub">
          <span title={task.file_name}>{task.file_name}</span>
          {' · '}
          <time dateTime={task.created_at} title={formatDateTime(task.created_at)}>
            {formatRelativeOccurrence(task.created_at)}
          </time>
          发起
          {done && task.artifact_size ? ` · ${formatFileSize(task.artifact_size)}` : ''}
        </p>
        {failed ? (
          <p className="mt-1 text-sm text-danger">
            尝试 {task.attempt_count} 次后仍未完成,请检查文件后重新发起;仍不行请联系管理员。
          </p>
        ) : null}
        {task.status === TRANSFER_STATUS.RETRYING ? (
          <p className="mt-1 text-sm text-ink-sub">
            第 {task.attempt_count} / {task.max_attempts} 次尝试,稍后自动重试
          </p>
        ) : null}
      </div>
      <div className="flex shrink-0 items-center gap-3">
        {active ? (
          <span className="flex items-center gap-1.5 text-sm text-ink-sub">
            <Icon icon={LoaderCircle} size="sm" className="animate-spin text-primary" />
            {transferTaskStatusLabel(task.status)}
          </span>
        ) : (
          <StatusIndicator
            tone={transferTaskStatusTone(task.status)}
            label={transferTaskStatusLabel(task.status)}
          />
        )}
        {done && task.artifact_file_name ? (
          <Button
            variant="secondary"
            size="sm"
            leftIcon={Download}
            loading={downloading}
            onClick={onDownload}
          >
            下载
          </Button>
        ) : null}
      </div>
    </div>
  )
}
