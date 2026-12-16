// 本人成绩、学期绩点图表、申诉与成绩单；当前范围学分以服务端汇总为准。

import { useCallback, useMemo, useState } from 'react'
import { Download, GraduationCap, MessageSquareWarning } from 'lucide-react'
import {
  TranscriptScope,
  GradeAppealStatus,
  type CourseGrade,
  type GradeAppeal,
  type GradeSummary,
  type Semester,
  type StudentGradePage,
} from '@chaimir/api-client'
import {
  Button,
  Callout,
  ChartContainer,
  CompareBarChart,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  FormField,
  DataPanel,
  Empty,
  FilterBar,
  FilterField,
  PageSection,
  PageHeader,
  PageScaffold,
  Pagination,
  SegmentedControl,
  Select,
  Skeleton,
  StatusIndicator,
  Table,
  Textarea,
  toast,
  type TableColumn,
} from '@chaimir/ui'
import { api } from '../../../../app/api'
import { collectAllPages } from '../../../../utils/allPages'
import { ResourceError } from '../../../../components/ResourceState'
import { useSession } from '../../../../components/RoleGuard'
import { useAsyncResource, usePagedResource, useUrlState } from '../../../../hooks'
import { useFormValidation } from '../../../../hooks/useFormValidation'
import { downloadAttachment } from '../../../../utils/downloadAttachment'
import { formatGpa, formatScore } from '../../../../utils/formatters'
import { gradeAppealStatusLabel, transcriptScopeLabel } from '../../../../utils/labels/grade'
import { userFacingErrorMessage } from '../../../../utils/userFacingError'
import { levelForScore } from '../../gradeLevel'

const GRADES_QUERY = {
  semester: { defaultValue: '' },
} as const

/** 学期筛选里「全部学期」的取值(Select 不接受空串) */
const ALL_SEMESTERS = 'all'

/**
 * StudentGradesPage 呈现绩点、课程成绩明细,并提供申诉与成绩单入口。
 */
export default function StudentGradesPage() {
  const { me } = useSession()
  const studentId = me.account.id
  const [query, setQuery] = useUrlState(GRADES_QUERY)
  const [transcriptOpen, setTranscriptOpen] = useState(false)
  const [appealCourse, setAppealCourse] = useState<CourseGrade>()

  const semesters = useAsyncResource(() => api.grade.listSemesters(), [], () => false)
  const history = useAsyncResource(() => api.grade.studentGPA(studentId), [studentId], () => false)
  const grades = usePagedResource<CourseGrade, StudentGradePage>(
    (params) => api.grade.studentGrades(studentId, { ...params, semester: query.semester || undefined }),
    [query.semester, studentId],
    { urlPageKey: 'page' },
  )
  // 课程名与等级映射:读不到时课程列显示通用名、等级与绩点列显示「—」,不影响分数
  const courses = useAsyncResource(
    () => collectAllPages((params) => api.teaching.getCourses({ role: 'student', ...params })),
    [],
    () => false,
  )
  const levels = useAsyncResource(() => api.grade.listLevelConfigs(), [], () => false)
  // 本人申诉:按课程取最近一条;读不到时成绩照常显示,只是不显示申诉状态
  const appeals = useAsyncResource(() => collectAllPages((params) => api.grade.listAppeals(params)), [], () => false)
  const latestAppeal = useMemo(() => latestAppealByCourse(appeals.data ?? []), [appeals.data])
  const courseName = useMemo(
    () => new Map((courses.data ?? []).map((course) => [course.id, course.name])),
    [courses.data],
  )
  const mapping = useMemo(() => levels.data?.find((config) => config.is_default)?.mapping ?? [], [levels.data])

  const semesterOptions = useMemo(
    () => [
      { value: ALL_SEMESTERS, label: '全部学期' },
      ...(semesters.data ?? []).map((semester) => ({ value: semester.id, label: semester.name })),
    ],
    [semesters.data],
  )

  const columns: TableColumn<CourseGrade>[] = [
    {
      key: 'course_id',
      header: '课程',
      render: (grade) => <span className="font-medium text-ink">{courseName.get(grade.course_id) ?? '已结束的课程'}</span>,
    },
    { key: 'credits', header: '学分', align: 'right', mono: true },
    {
      key: 'final_total',
      header: '总评',
      align: 'right',
      render: (grade) => <span className="font-semibold tabular-nums text-ink">{formatScore(grade.final_total)}</span>,
    },
    {
      key: 'level',
      header: '等级',
      render: (grade) => levelForScore(grade.final_total, mapping)?.grade ?? '—',
    },
    {
      key: 'gpa',
      header: '绩点',
      align: 'right',
      mono: true,
      render: (grade) => {
        const level = levelForScore(grade.final_total, mapping)
        return level ? formatGpa(level.gpa) : '—'
      },
    },
    {
      key: 'appeal',
      header: <span className="sr-only">申诉</span>,
      align: 'right',
      render: (grade) => (
        <AppealCell appeal={latestAppeal.get(grade.course_id)} onAppeal={() => setAppealCourse(grade)} />
      ),
    },
  ]

  const summary = grades.data
  const filtered = query.semester !== ''

  return (
    <PageScaffold>
      <PageHeader
        title="成绩中心"
        actions={
          <Button variant="secondary" leftIcon={Download} onClick={() => setTranscriptOpen(true)}>
            生成并下载成绩单
          </Button>
        }
      />

      <OverviewRow
        summary={summary?.cumulative_gpa}
        totalCredits={summary?.total_credits}
        history={history.data}
        semesters={semesters.data ?? []}
        loading={grades.status === 'loading' && !summary}
      />

      <PageSection
        className="mt-8"
        title="课程成绩"
        description={summary ? `${filtered ? '本学期' : '全部'}绩点 ${formatGpa(summary.gpa)} · ${summary.total_credits} 学分` : undefined}
      >
        <DataPanel
          label="课程成绩列表"
          filter={
            <FilterBar label="课程成绩筛选">
              <FilterField label="学期" htmlFor="course-grades-semester">
                <Select
                  id="course-grades-semester"
                  options={semesterOptions}
                  value={query.semester || ALL_SEMESTERS}
                  onValueChange={(value) => setQuery({ semester: value === ALL_SEMESTERS ? '' : value })}
                  className="w-full sm:w-56"
                />
              </FilterField>
            </FilterBar>
          }
          footer={<Pagination {...grades.pagination} />}
        >
          {grades.status === 'error' ? (
            <ResourceError resource={grades} />
          ) : (summary?.list.length ?? 0) === 0 && grades.status !== 'loading' ? (
            <Empty
              icon={GraduationCap}
              title={filtered ? '这个学期还没有成绩' : '还没有成绩'}
              description="课程结课并由学校审核通过后,成绩会显示在这里。"
            />
          ) : (
            <Table
              columns={columns}
              elevated={false}
              data={summary?.list ?? []}
              rowKey={(grade) => grade.course_id}
              loading={grades.status === 'loading' && !summary}
              mobileCard={(grade) => {
                const level = levelForScore(grade.final_total, mapping)
                return {
                  title: courseName.get(grade.course_id) ?? '已结束的课程',
                  meta: `${grade.credits} 学分 · 总评 ${formatScore(grade.final_total)}${level ? ` · ${level.grade} · 绩点 ${formatGpa(level.gpa)}` : ''}`,
                  action: (
                    <AppealCell appeal={latestAppeal.get(grade.course_id)} onAppeal={() => setAppealCourse(grade)} />
                  ),
                }
              }}
            />
          )}
        </DataPanel>
      </PageSection>

      <TranscriptModal open={transcriptOpen} onOpenChange={setTranscriptOpen} studentId={studentId} semesters={semesters.data ?? []} />
      <AppealDrawer
        grade={appealCourse}
        courseName={appealCourse ? courseName.get(appealCourse.course_id) : undefined}
        onClose={() => setAppealCourse(undefined)}
        onSubmitted={appeals.reload}
      />
    </PageScaffold>
  )
}

/** OverviewRow 展示当前范围汇总，历史聚合仅用于学期图表。 */
function OverviewRow({
  summary,
  totalCredits,
  history,
  semesters,
  loading,
}: {
  summary: number | undefined
  totalCredits: number | undefined
  history: GradeSummary[] | null
  semesters: Semester[]
  loading: boolean
}) {
  const semesterName = useMemo(() => new Map(semesters.map((semester) => [semester.id, semester.name])), [semesters])
  const perSemester = (history ?? []).filter((item) => item.semester_id)
  const rows = perSemester.map((item) => ({
    semester: semesterName.get(item.semester_id ?? '') ?? '未登记学期',
    gpa: Number(item.gpa.toFixed(2)),
  }))
  const best = rows.reduce<(typeof rows)[number] | undefined>((top, row) => (!top || row.gpa > top.gpa ? row : top), undefined)

  if (loading) {
    return (
      <div aria-busy="true" className="grid gap-4 lg:grid-cols-3">
        <Skeleton variant="stat" />
        <Skeleton variant="block" className="lg:col-span-2" />
      </div>
    )
  }

  return (
    <div className="grid gap-4 lg:grid-cols-3">
      <dl className="grid grid-cols-2 gap-4 rounded-lg bg-surface p-5 shadow-xs lg:grid-cols-1">
        <div>
          <dt className="text-sm text-ink-sub">累计平均学分绩点</dt>
          <dd className="mt-1 text-stat font-bold tabular-nums text-ink">{summary !== undefined ? formatGpa(summary) : '—'}</dd>
        </div>
        <div>
          <dt className="text-sm text-ink-sub">本范围学分</dt>
          <dd className="mt-1 text-stat font-bold tabular-nums text-ink">{totalCredits ?? '—'}</dd>
          <p className="mt-1 text-xs text-ink-sub">用于绩点加权，含未通过课程</p>
        </div>
      </dl>
      {rows.length >= 2 ? (
        <div className="lg:col-span-2">
          <ChartContainer
            title="各学期绩点"
            height={200}
            ariaSummary={`共 ${rows.length} 个学期:${rows.map((row) => `${row.semester} 绩点 ${row.gpa}`).join(';')}。${best ? `绩点最高的是 ${best.semester}(${best.gpa})。` : ''}`}
            dataTable={{ columns: ['学期', '绩点'], rows: rows.map((row) => [row.semester, row.gpa]) }}
          >
            <CompareBarChart data={rows} xKey="semester" series={[{ key: 'gpa', name: '平均学分绩点' }]} />
          </ChartContainer>
        </div>
      ) : null}
    </div>
  )
}

/** TranscriptModal 选择成绩单范围(全部 / 某一学期),生成后立即下载 */
function TranscriptModal({
  open,
  onOpenChange,
  studentId,
  semesters,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  studentId: string
  semesters: Semester[]
}) {
  const [scope, setScope] = useState(String(TranscriptScope.FULL))
  const [semesterId, setSemesterId] = useState('')
  const [working, setWorking] = useState(false)
  const [actionError, setActionError] = useState<string>()
  const needsSemester = Number(scope) === TranscriptScope.SEMESTER
  const { errors, validate, validateSubmit, validationRef } = useFormValidation(() => ({
    semesterId: needsSemester && !semesterId ? '请选择要生成的学期' : null,
  }))

  /** generateAndDownload 生成成绩单后立即取件(一次性授权,经统一文件服务) */
  const generateAndDownload = useCallback(async () => {
    if (!validateSubmit()) return
    setWorking(true)
    setActionError(undefined)
    try {
      const transcript = await api.grade.generateTranscript({
        student_id: studentId,
        semester_id: needsSemester ? semesterId : undefined,
      })
      const grant = await api.grade.transcriptDownloadGrant(transcript.id)
      downloadAttachment(await api.storage.consumeGrant(grant.token))
      toast.success('成绩单已生成,正在下载')
      onOpenChange(false)
    } catch (error) {
      setActionError(userFacingErrorMessage(error, '成绩单没有生成成功,请稍后重试。'))
    } finally {
      setWorking(false)
    }
  }, [needsSemester, onOpenChange, semesterId, studentId, validateSubmit])

  return (
    <Dialog open={open} onOpenChange={(next) => (working ? undefined : onOpenChange(next))}>
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle>生成成绩单</DialogTitle>
          <DialogDescription>成绩单带学校电子签章,生成后会自动下载。</DialogDescription>
        </DialogHeader>
        <DialogBody ref={validationRef} className="flex flex-col gap-4">
          <FormField group label="范围" required>
            <SegmentedControl
              aria-label="成绩单范围"
              size="sm"
              options={[
                { value: String(TranscriptScope.FULL), label: transcriptScopeLabel(TranscriptScope.FULL) },
                { value: String(TranscriptScope.SEMESTER), label: transcriptScopeLabel(TranscriptScope.SEMESTER) },
              ]}
              value={scope}
              onValueChange={setScope}
            />
          </FormField>
          {needsSemester ? (
            <FormField label="学期" htmlFor="student-transcript-semester" required error={errors.semesterId}>
              <Select
                id="student-transcript-semester"
                options={semesters.map((semester) => ({ value: semester.id, label: semester.name }))}
                value={semesterId}
                placeholder="选择学期"
                onValueChange={setSemesterId}
                onBlur={() => validate(['semesterId'])}
              />
            </FormField>
          ) : null}
          {actionError ? <Callout tone="danger">{actionError}</Callout> : null}
        </DialogBody>
        <DialogFooter>
          <Button variant="outline" disabled={working} onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button variant="primary" leftIcon={Download} loading={working} onClick={() => void generateAndDownload()}>
            生成并下载
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/**
 * AppealDrawer 对一门课的成绩提出申诉:课程已预先选好,只需填理由。
 * 可申诉范围以本人成绩明细为准(后端同样校验成绩存在与申诉期限);提交后这门课的状态换成「待处理」。
 */
function AppealDrawer({
  grade,
  courseName,
  onClose,
  onSubmitted,
}: {
  grade: CourseGrade | undefined
  courseName: string | undefined
  onClose: () => void
  onSubmitted: () => void
}) {
  const [reason, setReason] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const [submitError, setSubmitError] = useState<string>()
  const { errors, validate, validateSubmit, validationRef } = useFormValidation(() => ({ reason: !reason.trim() ? '请说明申诉理由' : null }))

  const close = () => {
    if (submitting) return
    setReason('')
    setSubmitError(undefined)
    onClose()
  }

  const submit = useCallback(async () => {
    if (!grade || !validateSubmit()) return
    setSubmitting(true)
    setSubmitError(undefined)
    try {
      await api.grade.submitAppeal({ course_id: grade.course_id, reason: reason.trim() })
      toast.success('申诉已提交,处理结果会显示在这门课的成绩旁')
      onSubmitted()
      setReason('')
      onClose()
    } catch (error) {
      setSubmitError(userFacingErrorMessage(error, '申诉没有提交成功,请稍后重试。'))
    } finally {
      setSubmitting(false)
    }
  }, [grade, onClose, onSubmitted, reason, validateSubmit])

  return (
    <Dialog open={grade !== undefined} onOpenChange={(open) => (open ? undefined : close())}>
      <DialogContent variant="right">
        <DialogHeader>
          <DialogTitle>申诉成绩</DialogTitle>
          <DialogDescription>任课老师会核查你的成绩,处理结果会显示在这门课的成绩旁,也会发站内通知。</DialogDescription>
        </DialogHeader>
        <DialogBody ref={validationRef} className="flex flex-col gap-4">
          {grade ? (
            <div className="rounded-md bg-surface-hover p-4">
              <p className="text-base font-semibold text-ink">{courseName ?? '已结束的课程'}</p>
              <p className="mt-1 text-sm text-ink-sub">
                {grade.credits} 学分 · 总评 {formatScore(grade.final_total)}
              </p>
            </div>
          ) : null}
          <FormField
            label="申诉理由"
            htmlFor="appeal-reason"
            required
            error={errors.reason}
            helper="说清楚你认为哪部分成绩有问题、依据是什么"
          >
            <Textarea
              id="appeal-reason"
              value={reason}
              rows={6}
              placeholder="例如:第三次作业已按时提交,成绩里显示为缺交"
              onChange={(event) => setReason(event.target.value)}
              onBlur={() => validate(['reason'])}
            />
          </FormField>
          {submitError ? <Callout tone="danger">{submitError}</Callout> : null}
        </DialogBody>
        <DialogFooter>
          <Button variant="outline" disabled={submitting} onClick={close}>
            取消
          </Button>
          <Button variant="primary" leftIcon={MessageSquareWarning} loading={submitting} onClick={() => void submit()}>
            提交申诉
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** latestAppealByCourse 每门课只留本人最近一次申诉(列表已按提交时间倒序) */
function latestAppealByCourse(appeals: readonly GradeAppeal[]): Map<string, GradeAppeal> {
  const latest = new Map<string, GradeAppeal>()
  for (const appeal of appeals) {
    if (!latest.has(appeal.course_id)) latest.set(appeal.course_id, appeal)
  }
  return latest
}

/** 申诉状态的提示色:处理中为警示,通过或已改分为成功,未通过为中性 */
const APPEAL_TONE: Record<GradeAppealStatus, 'warning' | 'success' | 'neutral'> = {
  [GradeAppealStatus.PENDING]: 'warning',
  [GradeAppealStatus.ACCEPTED]: 'warning',
  [GradeAppealStatus.COMPLETED]: 'success',
  [GradeAppealStatus.REJECTED]: 'neutral',
}

/**
 * AppealCell 成绩行末尾的申诉位:没申诉过或上一次已结束时给「申诉」按钮;
 * 还在处理中只显示状态(不能重复申诉);已结束的同时显示上一次的结果,处理意见悬停可见。
 */
function AppealCell({ appeal, onAppeal }: { appeal: GradeAppeal | undefined; onAppeal: () => void }) {
  const active = appeal?.status === GradeAppealStatus.PENDING || appeal?.status === GradeAppealStatus.ACCEPTED
  return (
    <span className="inline-flex items-center justify-end gap-2">
      {appeal ? (
        <span title={appeal.result_comment || undefined}>
          <StatusIndicator tone={APPEAL_TONE[appeal.status]} label={`申诉${gradeAppealStatusLabel(appeal.status)}`} />
        </span>
      ) : null}
      {active ? null : (
        <Button variant="ghost" size="sm" onClick={onAppeal}>
          {appeal ? '再次申诉' : '申诉'}
        </Button>
      )}
    </span>
  )
}
