import { Link } from 'react-router'
import { Download, ListChecks } from 'lucide-react'
import { TRANSFER_STATUS, type TransferTask } from '@chaimir/api-client'
import {
  Button,
  Empty,
  IconButton,
  ListRow,
  Popover,
  PopoverClose,
  PopoverContent,
  PopoverScrollArea,
  PopoverTrigger,
  Skeleton,
  StatusIndicator,
  buttonVariants,
  cn,
} from '@chaimir/ui'
import { api } from '../../../app/api'
import { ResourceError } from '../../../components/ResourceState'
import { useTaskArtifactDownload, type TaskArtifactDownload } from '../useTaskArtifactDownload'
import { useAsyncResource } from '../../../hooks'
import { formatDateTime, formatRelativeOccurrence } from '../../../utils/formatters'
import { canDownloadTask, taskStatus, taskSubjectLabel } from '../taskPresentation'
import { useShellOverlay } from '../../../hooks/shellNavigation'

const RECENT_SIZE = 5

export function TaskCenterButton({ tasksPath }: { tasksPath: string }) {
  const { open, onOpenChange, onCloseAutoFocus } = useShellOverlay()
  const artifact = useTaskArtifactDownload()

  return (
    <Popover open={open} onOpenChange={onOpenChange}>
      <PopoverTrigger asChild>
        <IconButton
          variant="on-dark"
          icon={ListChecks}
          aria-label="任务与下载"
          className="border-transparent"
        />
      </PopoverTrigger>
      <PopoverContent
        align="end"
        className="w-topbar-popover p-0"
        aria-label="最近任务"
        onCloseAutoFocus={onCloseAutoFocus}
      >
        <RecentTasks artifact={artifact} tasksPath={tasksPath} />
      </PopoverContent>
    </Popover>
  )
}

function RecentTasks({ artifact, tasksPath }: { artifact: TaskArtifactDownload; tasksPath: string }) {
  const { downloadingIds, downloadError, download } = artifact
  const tasks = useAsyncResource(() => api.transfer.listTasks({ page: 1, size: RECENT_SIZE }).then((page) => page.list), [])

  return (
    <>
      <div className="shrink-0 border-b border-line px-4 py-2.5 text-sm font-semibold text-ink">最近任务</div>

      <PopoverScrollArea>
        {tasks.status === 'loading' ? (
          <div className="flex flex-col gap-3 p-4">
            <Skeleton variant="line" lines={3} />
          </div>
        ) : null}

        {tasks.status === 'error' ? (
          <ResourceError resource={tasks} surface="compact" />
        ) : null}

        {tasks.status === 'empty' ? (
          <Empty icon={ListChecks} title="还没有任务" description="发起导入或导出后,进度和可下载的文件会显示在这里。" />
        ) : null}

        {tasks.status === 'success' && tasks.data ? (
          <ul className="divide-y divide-line">
            {tasks.data.map((task) => (
              <li key={task.task_id}>
                <TaskRow
                  task={task}
                  downloading={downloadingIds.has(task.task_id)}
                  onDownload={() => void download(task)}
                />
              </li>
            ))}
          </ul>
        ) : null}

        {downloadError ? (
          <p role="alert" className="border-t border-line px-4 py-2.5 text-sm text-danger">
            {downloadError}
          </p>
        ) : null}
      </PopoverScrollArea>

      <div className="shrink-0 border-t border-line p-2">
        <PopoverClose asChild>
          <Link to={tasksPath} className={cn(buttonVariants({ variant: 'ghost', size: 'sm' }), 'w-full')}>
            查看全部
          </Link>
        </PopoverClose>
      </div>
    </>
  )
}

interface TaskRowProps {
  task: TransferTask
  downloading: boolean
  onDownload: () => void
}

/**
 * TaskRow 一条任务:业务名 + 创建或完成时间,右侧是状态;已完成且有文件的直接给「下载」。
 */
function TaskRow({ task, downloading, onDownload }: TaskRowProps) {
  const occurredAt = task.completed_at || task.created_at
  const { tone, label } = taskStatus[task.status]
  return (
    <ListRow
      title={taskSubjectLabel(task.subject)}
      meta={
        <time dateTime={occurredAt} title={formatDateTime(occurredAt)}>
          {formatRelativeOccurrence(occurredAt)}{task.completed_at ? '完成' : '创建'}
        </time>
      }
      trailing={
        canDownloadTask(task) ? (
          <Button variant="secondary" size="sm" leftIcon={Download} loading={downloading} onClick={onDownload}>
            下载
          </Button>
        ) : (
          <StatusIndicator
            tone={tone}
            label={label}
            loading={task.status === TRANSFER_STATUS.RUNNING}
          />
        )
      }
    />
  )
}
