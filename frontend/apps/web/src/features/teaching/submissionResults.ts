import { SubmissionStatus, type PaginatedResponse, type Submission } from '@chaimir/api-client'

type SubmissionPage = Pick<PaginatedResponse<Submission>, 'list' | 'total' | 'page'>

/** Poll until grading finishes and the two independently read result views agree. */
export function submissionResultsNeedRefresh(
  latest: SubmissionPage | null,
  history: SubmissionPage | null,
): boolean {
  const result = latest?.list[0]
  if (result?.status === SubmissionStatus.SUBMITTED) return true
  if (!latest || !history) return false
  if (latest.total !== history.total) return true
  if (history.page === 1 && result?.id !== history.list[0]?.id) return true
  const historical = history.list.find(item => item.id === result?.id)
  return Boolean(result && historical && (
    result.status !== historical.status || result.final_score !== historical.final_score
  ))
}
