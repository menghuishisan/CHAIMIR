// CloneCourseModal统一本人课程与跨校课程库的克隆表单、校验和请求互斥。
import { ResourceRetry } from '../../../components/ResourceState'
import { useCallback, useMemo, useRef, useState } from 'react'
import type { Course } from '@chaimir/api-client'
import {
  Button,
  Callout,
  FormField,
  Input,
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  Select,
  toast,
} from '@chaimir/ui'
import { api } from '../../../app/api'
import { useFormValidation } from '../../../hooks/useFormValidation'
import { useAsyncResource } from '../../../hooks/useAsyncResource'
import { userFacingErrorMessage } from '../../../utils/userFacingError'

interface CloneCourseModalProps {
  course: Pick<Course, 'id' | 'name' | 'semester'>
  onClose: () => void
  onCloned: (course: Course) => void
}

/** CloneCourseModal仅复制教学内容，成功后由调用方导航或刷新本人课程列表。 */
export function CloneCourseModal({ course, onClose, onCloned }: CloneCourseModalProps) {
  const [name, setName] = useState(`${course.name}(副本)`)
  const [semesterChoice, setSemesterChoice] = useState<string | undefined>()
  const semesters = useAsyncResource(() => api.grade.listSemesters(), [])
  const sourceSemesterId = semesters.data?.find((semester) => semester.name === course.semester)?.id
  const currentSemesterId = semesters.data?.find((semester) => semester.is_current)?.id
  const semesterId = semesterChoice ?? sourceSemesterId ?? currentSemesterId ?? ''
  const semesterOptions = useMemo(
    () => (semesters.data ?? []).map((semester) => ({ value: semester.id, label: semester.name })),
    [semesters.data],
  )
  const selectedSemester = semesters.data?.find((semester) => semester.id === semesterId)
  const [actionError, setActionError] = useState<string>()
  const [working, setWorking] = useState(false)
  const workingRef = useRef(false)
  const { errors, validate, validateSubmit, validationRef } = useFormValidation(
    () => ({
      name: name.trim() ? null : '请输入新课程名称',
      semester: selectedSemester ? null : '请选择本校已登记的目标学期',
    }),
    course.id
  )

  /** submit校验当前输入并只发起一次克隆；失败保留已填名称。 */
  const submit = useCallback(async () => {
    if (workingRef.current || !validateSubmit()) return
    workingRef.current = true
    setWorking(true)
    setActionError(undefined)
    try {
      const created = await api.teaching.cloneCourse(course.id, {
        name: name.trim(),
        semester_id: selectedSemester?.id ?? '',
      })
      toast.success('已克隆为新课程草稿')
      onCloned(created)
    } catch (error) {
      setActionError(userFacingErrorMessage(error, '克隆没有成功,请稍后重试。'))
    } finally {
      workingRef.current = false
      setWorking(false)
    }
  }, [course.id, name, onCloned, selectedSemester, validateSubmit])

  return (
    <Dialog open onOpenChange={(open) => !open && !workingRef.current && onClose()}>
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle>克隆课程</DialogTitle>
          <DialogDescription>
            会复制章节课时与作业设置,不复制学生、提交与成绩。新课程为草稿状态。
          </DialogDescription>
        </DialogHeader>
        <DialogBody ref={validationRef}>
          {actionError ? <Callout tone="danger">{actionError}</Callout> : null}
          <FormField label="新课程名称" htmlFor="clone-course-name" required error={errors.name}>
            <Input
              id="clone-course-name"
              value={name}
              disabled={working}
              onChange={(event) => setName(event.target.value)}
            />
          </FormField>
          <div className="flex flex-col gap-1.5">
            <FormField
              label="目标学期"
              htmlFor="clone-course-semester"
              required
              error={errors.semester}
              helper={semesters.status === 'error'
                ? '读取学校学期失败，可重试后继续克隆'
                : semesters.status === 'empty'
                  ? '学校尚未登记学期'
                  : '默认匹配来源学期；没有同名学期时默认选择本校当前学期'}
            >
              <Select
                id="clone-course-semester"
                options={semesterOptions}
                value={semesterId}
                placeholder={semesters.status === 'empty' ? '请先登记学期' : '请选择目标学期'}
                disabled={working || semesters.status === 'loading' || semesterOptions.length === 0}
                onValueChange={setSemesterChoice}
                onBlur={() => validate(['semester'])}
              />
            </FormField>
            {semesters.status === 'error' ? (
              <ResourceRetry resource={semesters} variant="ghost" size="sm">重新读取学期</ResourceRetry>
            ) : null}
          </div>
        </DialogBody>
        <DialogFooter>
          <Button variant="outline" disabled={working} onClick={onClose}>
            取消
          </Button>
          <Button variant="primary" loading={working} onClick={() => void submit()}>
            确认克隆
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
