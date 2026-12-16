import { TRANSFER_STATUS, type TransferStatus, type TransferTask } from '@chaimir/api-client'
import type { StatusTone } from '@chaimir/ui'

export const taskStatus: Record<TransferStatus, { label: string; tone: StatusTone; active?: boolean }> = {
  [TRANSFER_STATUS.PENDING]: { label: '等待处理', tone: 'neutral', active: true },
  [TRANSFER_STATUS.RUNNING]: { label: '处理中', tone: 'info', active: true },
  [TRANSFER_STATUS.RETRYING]: { label: '准备重试', tone: 'warning', active: true },
  [TRANSFER_STATUS.SUCCEEDED]: { label: '已完成', tone: 'success' },
  [TRANSFER_STATUS.FAILED]: { label: '处理失败', tone: 'danger' },
}

const subjectLabels = new Map([
  ['admin.audit_export', '审计记录导出'],
  ['teaching.course_grade_export', '课程成绩导出'],
])

export function taskSubjectLabel(subject: string): string {
  return subjectLabels.get(subject) ?? '数据处理任务'
}

export function canDownloadTask(task: TransferTask): boolean {
  return task.status === TRANSFER_STATUS.SUCCEEDED && Boolean(task.artifact_file_name)
}
