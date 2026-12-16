import { useCallback, useId, useMemo, useState } from 'react'
import { ResourceRetry } from '../../../components/ResourceState'
import {
  CourseType,
  TeachingDifficulty,
  type Course,
  type CourseRequest,
  type CourseScheduleSlot,
} from '@chaimir/api-client'
import {
  Button,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Callout,
  CoverImage,
  FormField,
  Input,
  Select,
  Textarea,
  toast,
} from '@chaimir/ui'
import { api } from '../../../app/api'
import { useFormValidation } from '../../../hooks/useFormValidation'
import { useAsyncResource } from '../../../hooks/useAsyncResource'
import {
  courseTypeLabel,
  teachingDifficultyLabel,
} from '../../../utils/labels/teaching'
import { userFacingErrorMessage } from '../../../utils/userFacingError'
import { localDateInputRange, toDateInputValue } from '../../../utils/dateInput'
import { ImageUploadField } from '../../../components/ImageUploadField'
import { courseTypeCover } from '../coursePresentation'
import { COURSE_TYPES, TEACHING_DIFFICULTIES } from '../options'
import { useCourseCoverSrc } from '../useCourseCoverSrc'

function readImageDataUrl(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => {
      if (typeof reader.result === 'string') resolve(reader.result)
      else reject(new Error('Image preview is unavailable'))
    }
    reader.onerror = () => reject(reader.error ?? new Error('read failed'))
    reader.onabort = () => reject(new Error('Image preview was canceled'))
    reader.readAsDataURL(file)
  })
}

const WEEKDAYS = [
  { value: '1', label: '周一' },
  { value: '2', label: '周二' },
  { value: '3', label: '周三' },
  { value: '4', label: '周四' },
  { value: '5', label: '周五' },
  { value: '6', label: '周六' },
  { value: '7', label: '周日' },
] as const

export interface CourseFormModalProps {
  /** 传入即为编辑模式;缺省为新建 */
  course?: Course
  onClose: () => void
  /** 保存成功;参数是保存后的课程(新建时调用方据此进入新课程详情) */
  onSaved: (course: Course) => void
}

/**
 * CourseFormModal 承载课程创建与编辑。
 */
export function CourseFormModal({ course, onClose, onSaved }: CourseFormModalProps) {
  const fieldId = useId()
  const editing = course !== undefined

  const [name, setName] = useState(course?.name ?? '')
  const [description, setDescription] = useState(course?.description ?? '')
  const [type, setType] = useState(String(course?.type ?? CourseType.MIXED))
  const [difficulty, setDifficulty] = useState(String(course?.difficulty ?? TeachingDifficulty.INTRO))
  const [semesterChoice, setSemesterChoice] = useState<string | undefined>()
  const semesters = useAsyncResource(() => api.grade.listSemesters(), [])
  const currentSemesterId = semesters.data?.find((semester) => semester.is_current)?.id
  const semesterId = semesterChoice ?? course?.semester_id ?? (editing ? '' : currentSemesterId ?? '')
  const semesterOptions = useMemo(
    () => semesters.data?.map((semester) => ({ value: semester.id, label: semester.name })) ??
      (course ? [{ value: course.semester_id, label: course.semester }] : []),
    [course, semesters.data],
  )
  const semestersReady = semesters.status === 'success' || semesters.status === 'empty'
  const selectedSemester = semesterOptions.find((semester) => semester.value === semesterId)
  const [credits, setCredits] = useState(String(course?.credits ?? '2'))
  const [schedule, setSchedule] = useState<CourseScheduleSlot[]>(() =>
    course?.schedule.map((slot) => ({ ...slot })) ?? [],
  )
  const [startAt, setStartAt] = useState(toDateInputValue(course?.start_at))
  const [endAt, setEndAt] = useState(toDateInputValue(course?.end_at))
  const [coverRef, setCoverRef] = useState(course?.cover_ref ?? '')
  const [coverPreview, setCoverPreview] = useState('')
  // 编辑已有封面时换一次投放授权用于预览;本次刚选的图优先,清空后两者都不显示。
  const savedCoverSrc = useCourseCoverSrc(course?.id, course?.cover_ref)
  const coverSrc = coverPreview !== '' ? coverPreview : coverRef !== '' ? savedCoverSrc : ''

  const [formError, setFormError] = useState<string>()
  const [submitting, setSubmitting] = useState(false)
  const [coverBusy, setCoverBusy] = useState(false)
  const busy = submitting || coverBusy
  const startTime = localDateInputRange(startAt)?.start
  const endTime = localDateInputRange(endAt)?.end

  const { errors, validate, validateSubmit, validationRef } = useFormValidation(useCallback(() => {
    const next: Record<string, string | null> = {
      name: name.trim() === '' ? '请输入课程名称' : null,
      semester: selectedSemester ? null : '请选择学校已登记的学期',
      credits:
        credits.trim() !== '' && Number.isFinite(Number(credits)) && Number(credits) >= 0 && Number(credits) <= 99 ? null : '学分需要是 0 到 99 之间的数字',
      schedule: schedule.some((slot) =>
        !Number.isInteger(slot.weekday) || slot.weekday < 1 || slot.weekday > 7 ||
        slot.period.trim() === '' || Array.from(slot.period.trim()).length > 64 ||
        Array.from(slot.room?.trim() ?? '').length > 128,
      ) ? '请为每个时段填写上课时间，时间说明最多 64 字，地点最多 128 字' : null,
      startAt: !startTime ? '请选择有效的开课日期' : null,
      endAt:
        !endTime
          ? '请选择有效的结课日期'
          : startAt !== '' && endAt < startAt
            ? '结课日期不能早于开课日期'
            : null,
    }
    return next
  }, [credits, endAt, endTime, name, schedule, selectedSemester, startAt, startTime]))

  const submit = useCallback(
    async (event: React.FormEvent<HTMLFormElement>) => {
      event.preventDefault()
      if (busy) return
      if (!validateSubmit() || !selectedSemester || !startTime || !endTime) return

      setSubmitting(true)
      setFormError(undefined)
      const payload: CourseRequest = {
        name: name.trim(),
        description: description.trim(),
        type: Number(type) as CourseType,
        difficulty: Number(difficulty) as TeachingDifficulty,
        semester_id: selectedSemester.value,
        credits: Number(credits),
        schedule: schedule.map((slot) => ({
          weekday: slot.weekday,
          period: slot.period.trim(),
          room: slot.room?.trim() || undefined,
        })),
        start_at: startTime,
        end_at: endTime,
        // 留空即不设封面:传空串会把「没设过」和「设了个空值」混成一种状态
        cover_ref: coverRef === '' ? undefined : coverRef,
      }
      try {
        const saved = editing
          ? await api.teaching.updateCourse(course.id, payload)
          : await api.teaching.createCourse(payload)
        toast.success(editing ? '课程已更新' : '课程已创建为草稿')
        onSaved(saved)
      } catch (error) {
        setFormError(
          userFacingErrorMessage(error, editing ? '课程更新失败,请稍后重试。' : '课程创建失败,请稍后重试。'),
        )
      } finally {
        setSubmitting(false)
      }
    },
    [
      course?.id,
      busy,
      coverRef,
      credits,
      description,
      difficulty,
      editing,
      endTime,
      name,
      onSaved,
      schedule,
      selectedSemester,
      startTime,
      type,
      validateSubmit,
    ],
  )

  const typeOptions = useMemo(
    () => COURSE_TYPES.map((value) => ({ value: String(value), label: courseTypeLabel(value) })),
    [],
  )
  const difficultyOptions = useMemo(
    () =>
      TEACHING_DIFFICULTIES.map((value) => ({
        value: String(value),
        label: teachingDifficultyLabel(value),
      })),
    [],
  )

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !busy) onClose()
      }}
    >
      <DialogContent variant="right" size="wide">
        <DialogHeader>
          <DialogTitle>{editing ? '编辑课程' : '新建课程'}</DialogTitle>
          <DialogDescription>
            {editing
              ? '修改课程基础信息。已发布课程的部分字段可能受后端状态限制。'
              : '新建后为草稿状态,补齐章节课时再发布给学生。'}
          </DialogDescription>
        </DialogHeader>
        <form ref={validationRef} onSubmit={submit} noValidate className="flex min-h-0 flex-1 flex-col">
          <DialogBody className="flex flex-col gap-4">
            <FormField label="课程名称" htmlFor={`${fieldId}-name`} required error={errors.name}>
              <Input
                id={`${fieldId}-name`}
                value={name}
                onChange={(event) => setName(event.target.value)}
                onBlur={() => validate(['name'])}
              />
            </FormField>

            <FormField label="课程简介" htmlFor={`${fieldId}-desc`} helper="向学生说明这门课学什么">
              <Textarea
                id={`${fieldId}-desc`}
                value={description}
                rows={3}
                onChange={(event) => setDescription(event.target.value)}
              />
            </FormField>

            <div className="grid gap-4 sm:grid-cols-2">
              <FormField label="课程形式" htmlFor={`${fieldId}-type`} required>
                <Select id={`${fieldId}-type`} options={typeOptions} value={type} onValueChange={setType} />
              </FormField>
              <FormField label="难度" htmlFor={`${fieldId}-difficulty`} required>
                <Select
                  id={`${fieldId}-difficulty`}
                  options={difficultyOptions}
                  value={difficulty}
                  onValueChange={setDifficulty}
                />
              </FormField>
            </div>

            <div className="grid gap-4 sm:grid-cols-2">
              <div className="flex flex-col gap-1.5">
                <FormField
                  label="学期"
                  htmlFor={`${fieldId}-semester`}
                  required
                  error={errors.semester}
                  helper={semesters.status === 'error'
                    ? '读取学校学期失败，可重新读取后选择其他学期'
                    : semestersReady
                      ? '课程使用学校登记的统一学期，成绩按该学期归档'
                      : '正在读取学校登记的学期'}
                >
                  <Select
                    id={`${fieldId}-semester`}
                    options={semesterOptions}
                    value={semesterId}
                    placeholder={semesters.status === 'empty' ? '请先登记学期' : '请选择学期'}
                    disabled={busy || !semestersReady || semesterOptions.length === 0}
                    onValueChange={setSemesterChoice}
                    onBlur={() => validate(['semester'])}
                  />
                </FormField>
                {semesters.status === 'error' ? (
                  <ResourceRetry resource={semesters} variant="ghost" size="sm">重新读取学期</ResourceRetry>
                ) : null}
              </div>
              <FormField label="学分" htmlFor={`${fieldId}-credits`} required error={errors.credits}>
                <Input
                  id={`${fieldId}-credits`}
                  type="number"
                  min="0"
                  max="99"
                  step="any"
                  value={credits}
                  onChange={(event) => setCredits(event.target.value)}
                />
              </FormField>
            </div>

            <fieldset className="flex flex-col gap-3" aria-describedby={errors.schedule ? `${fieldId}-schedule-error` : undefined}>
              <legend className="mb-2 text-sm font-medium">每周上课安排</legend>
              {schedule.length === 0 ? <p className="text-sm text-muted">暂无固定时段，可按需要添加。</p> : null}
              {schedule.map((slot, index) => (
                <div key={index} className="grid gap-3 sm:grid-cols-2">
                  <FormField label={`时段 ${index + 1} · 上课日`} htmlFor={`${fieldId}-weekday-${index}`}>
                    <Select
                      id={`${fieldId}-weekday-${index}`}
                      options={WEEKDAYS.map((day) => ({ value: day.value, label: day.label }))}
                      value={String(slot.weekday)}
                      disabled={busy}
                      onValueChange={(value) => setSchedule((current) => current.map((item, position) => position === index ? { ...item, weekday: Number(value) } : item))}
                    />
                  </FormField>
                  <FormField label="上课时间" htmlFor={`${fieldId}-period-${index}`} required helper="例如 第 3–4 节 或 14:00–15:40">
                    <Input
                      id={`${fieldId}-period-${index}`}
                      value={slot.period}
                      disabled={busy}
                      onChange={(event) => setSchedule((current) => current.map((item, position) => position === index ? { ...item, period: event.target.value } : item))}
                    />
                  </FormField>
                  <FormField label="上课地点" htmlFor={`${fieldId}-room-${index}`}>
                    <Input
                      id={`${fieldId}-room-${index}`}
                      value={slot.room ?? ''}
                      disabled={busy}
                      onChange={(event) => setSchedule((current) => current.map((item, position) => position === index ? { ...item, room: event.target.value } : item))}
                    />
                  </FormField>
                  <div className="flex items-end">
                    <Button type="button" variant="ghost" disabled={busy} aria-label={`移除上课时段 ${index + 1}`} onClick={() => setSchedule((current) => current.filter((_, position) => position !== index))}>
                      移除此时段
                    </Button>
                  </div>
                </div>
              ))}
              <div><Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => setSchedule((current) => [...current, { weekday: 1, period: '' }])}>添加上课时段</Button></div>
              {errors.schedule ? <p id={`${fieldId}-schedule-error`} role="alert" className="text-sm text-danger">{errors.schedule}</p> : null}
            </fieldset>

            <div className="grid gap-4 sm:grid-cols-2">
              <FormField label="开课日期" htmlFor={`${fieldId}-start`} required error={errors.startAt}>
                <Input
                  id={`${fieldId}-start`}
                  type="date"
                  value={startAt}
                  onChange={(event) => setStartAt(event.target.value)}
                />
              </FormField>
              <FormField label="结课日期" htmlFor={`${fieldId}-end`} required error={errors.endAt}>
                <Input
                  id={`${fieldId}-end`}
                  type="date"
                  value={endAt}
                  onChange={(event) => setEndAt(event.target.value)}
                />
              </FormField>
            </div>

            <FormField
              label="课程封面"
              helper="留空时按课程形式自动配一张。"
            >
              <ImageUploadField
                hasImage={coverRef !== ''}
                failureMessage="封面这次没有更新成功,请稍后重试。"
                disabled={submitting}
                onBusyChange={setCoverBusy}
                preview={
                  <CoverImage
                    id={course?.id ?? ''}
                    coverSrc={coverSrc}
                    name={name || '课程'}
                    glyph={courseTypeCover(Number(type) as CourseType).glyph}
                    accent={courseTypeCover(Number(type) as CourseType).accent}
                    className="w-40 shrink-0"
                  />
                }
                onUpload={async (file, onProgress) => {
                  const preview = await readImageDataUrl(file)
                  const uploaded = await api.teaching.uploadCourseCover(file, onProgress)
                  setCoverRef(uploaded.object_ref)
                  setCoverPreview(preview)
                }}
                onCleared={() => {
                  setCoverRef('')
                  setCoverPreview('')
                }}
              />
            </FormField>

            {formError ? <Callout tone="danger">{formError}</Callout> : null}
          </DialogBody>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={busy}>
              取消
            </Button>
            <Button type="submit" variant="primary" loading={submitting} disabled={coverBusy || (!semestersReady && !selectedSemester)}>
              {editing ? '保存修改' : '创建课程'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
