// useRejudgeTask 统一教师侧判题任务重判动作的请求、反馈和进行中状态。

import { useCallback, useState } from 'react'
import { toast } from '@chaimir/ui'
import { api } from '../../app/api'
import type { JudgeTask } from '@chaimir/api-client'
import { userFacingErrorMessage } from '../../utils/userFacingError'

export interface RejudgeTaskState {
  rejudgingId: string | undefined
  actionError: string | undefined
  rejudge: (task: Pick<JudgeTask, 'task_id' | 'source_ref'>) => Promise<void>
}

export function contestSolveSubmissionId(sourceRef: string): string | undefined {
  const parts = sourceRef.split(':')
  if (parts.length !== 4 || parts[0] !== 'contest' || parts[2] !== 'submission' || !/^\d{4}$/.test(parts[1])) {
    return undefined
  }
  return /^[1-9]\d*$/.test(parts[3]) ? parts[3] : undefined
}

export function canRejudgeTask(sourceRef: string): boolean {
  return sourceRef.startsWith('contest:') ? contestSolveSubmissionId(sourceRef) !== undefined : true
}

/**
 * useRejudgeTask 提交一次判题任务重判请求。
 * 刷新由调用页面提供,这样列表仍由各自页面的数据资源负责重新读取。
 */
export function useRejudgeTask(onRejudged?: () => void): RejudgeTaskState {
  const [rejudgingId, setRejudgingId] = useState<string>()
  const [actionError, setActionError] = useState<string>()

  const rejudge = useCallback(
    async (task: Pick<JudgeTask, 'task_id' | 'source_ref'>) => {
      setRejudgingId(task.task_id)
      setActionError(undefined)
      try {
        const submissionId = contestSolveSubmissionId(task.source_ref)
        if (task.source_ref.startsWith('contest:')) {
          if (!submissionId) throw new Error('这类竞赛判题任务不能通过教师重判入口操作。')
          await api.contest.rejudgeSolveSubmission(submissionId)
        } else {
          await api.judge.rejudgeTask(task.task_id)
        }
        toast.success('已重新提交判题')
        onRejudged?.()
      } catch (error) {
        setActionError(userFacingErrorMessage(error, '重判没有成功,请稍后重试。'))
      } finally {
        setRejudgingId(undefined)
      }
    },
    [onRejudged],
  )

  return { rejudgingId, actionError, rejudge }
}
