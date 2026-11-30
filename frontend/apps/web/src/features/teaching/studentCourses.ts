import { CourseStatus, type Course, type PaginatedResponse } from '@chaimir/api-client'

interface StudentCourseQuery {
  role: 'student'
  status?: CourseStatus
  page: number
  size: number
}

export interface StudentCoursePage extends PaginatedResponse<Course> {
  selectedStatus: string
}

/** 默认分段由同一列表的全量 total 决定；空页不代表没有进行中的课程。 */
export async function loadStudentCourses(
  load: (params: StudentCourseQuery) => Promise<PaginatedResponse<Course>>,
  selectedStatus: string | undefined,
  page: { page: number; size: number },
): Promise<StudentCoursePage> {
  const status = selectedStatus || String(CourseStatus.RUNNING)
  const result = await load({
    ...page,
    role: 'student',
    status: status === 'all' ? undefined : (Number(status) as CourseStatus),
  })
  if (!selectedStatus && result.total === 0) {
    return { ...(await load({ ...page, role: 'student' })), selectedStatus: 'all' }
  }
  return { ...result, selectedStatus: status }
}
