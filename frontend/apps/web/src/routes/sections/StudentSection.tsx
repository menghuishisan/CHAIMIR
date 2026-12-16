import { lazy } from 'react'
import { Navigate, Route, Routes, useLocation } from 'react-router'
import { RoleLayout } from '../RoleLayout'
import { ImmersiveLayout } from '../../layouts/immersive/ImmersiveLayout'
import { RoleNotFoundPage } from '../../components/StatusPages'
import { studentNavigation } from './studentNavigation'
import { TenantModuleGuard } from '../../components/RoleGuard/TenantModuleGuard'

/* 日常页:按侧栏入口与其深页组织,路径只存在于本打包块 */
const StudentCoursesPage = lazy(() => import('../../features/teaching/pages/student/courses'))
const StudentCourseDetailPage = lazy(
  () => import('../../features/teaching/pages/student/course-detail')
)
const StudentLessonPage = lazy(() => import('../../features/teaching/pages/student/lesson'))
const StudentAssignmentPage = lazy(() => import('../../features/teaching/pages/student/assignment'))
const StudentSubmissionsPage = lazy(
  () => import('../../features/teaching/pages/student/submissions')
)
const StudentExperimentsPage = lazy(
  () => import('../../features/experiment/pages/student/experiments')
)
const StudentExperimentDetailPage = lazy(
  () => import('../../features/experiment/pages/student/experiment-detail')
)
const StudentSimulationsPage = lazy(() => import('../../features/sim/pages/student/simulations'))
const StudentContestsPage = lazy(() => import('../../features/contest/pages/student/contests'))
const StudentContestDetailPage = lazy(
  () => import('../../features/contest/pages/student/contest-detail')
)
const StudentContestJoinPage = lazy(
  () => import('../../features/contest/pages/student/contest-join')
)
const StudentRecordsPage = lazy(() => import('../../features/contest/pages/student/records'))
const StudentGradesPage = lazy(() => import('../../features/grade/pages/student/grades'))
const StudentAlertsPage = lazy(() => import('../../features/grade/pages/student/alerts'))

/* 共享入口:三端共用同一实现,各区只负责注册路由 */
const NotificationInboxPage = lazy(() => import('../../features/notify/pages/inbox'))
const ProfilePage = lazy(() => import('../../features/identity/pages/profile/profile'))

/* 沉浸态路由各自分块，编辑器和终端由工作台按需装配。 */
const StudentExperimentWorkspacePage = lazy(
  () => import('../../features/experiment/pages/student/workspace')
)
const StudentSimWorkspacePage = lazy(() => import('../../features/sim/pages/student/workspace'))
const StudentContestWorkspacePage = lazy(
  () => import('../../features/contest/pages/student/workspace')
)
const StudentContestReplayPage = lazy(() => import('../../features/contest/pages/student/replay'))

/**
 * StudentSection 装配学台区内部路由。
 * 区内路径写在后代 Routes 里(父级以 /student/* 挂载),
 * 因此这些路径只存在于本块,不会进入入口包。
 */
function StudentSimulationRoute() {
  const search = new URLSearchParams(useLocation().search)
  const experiment = search.get('return_experiment') ?? ''
  const instance = search.get('return_instance') ?? ''
  const fromExperiment = /^[1-9][0-9]*$/.test(experiment) && /^[1-9][0-9]*$/.test(instance)
  return (
    <ImmersiveLayout
      title="仿真推演"
      exitTo={fromExperiment ? `/student/experiments/${experiment}/workspace?instance=${instance}` : '/student/simulations'}
      exitLabel={fromExperiment ? '返回实验' : '返回仿真实验室'}
    >
      <StudentSimWorkspacePage />
    </ImmersiveLayout>
  )
}

export default function StudentSection() {
  return (
    <TenantModuleGuard config={studentNavigation}>
      {(navigation) => (
        <Routes>
          <Route element={<RoleLayout config={navigation} />}>
            {/* 区根落到侧栏第一个功能页(FE-5:无仪表盘落地页) */}
            <Route index element={<Navigate to={navigation.homePath} replace />} />

            <Route path="courses" element={<StudentCoursesPage />} />
            <Route path="courses/:courseId" element={<StudentCourseDetailPage />} />
            <Route path="courses/:courseId/lessons/:lessonId" element={<StudentLessonPage />} />
            <Route
              path="courses/:courseId/assignments/:assignmentId"
              element={<StudentAssignmentPage />}
            />
            <Route
              path="courses/:courseId/assignments/:assignmentId/submissions"
              element={<StudentSubmissionsPage />}
            />

            <Route path="experiments" element={<StudentExperimentsPage />} />
            <Route path="experiments/:experimentId" element={<StudentExperimentDetailPage />} />

            <Route path="simulations" element={<StudentSimulationsPage />} />

            <Route path="contests" element={<StudentContestsPage />} />
            <Route path="contests/:contestId" element={<StudentContestDetailPage />} />
            <Route path="contests/:contestId/join" element={<StudentContestJoinPage />} />
            <Route path="records" element={<StudentRecordsPage />} />

            <Route path="grades" element={<StudentGradesPage />} />
            <Route path="alerts" element={<StudentAlertsPage />} />

            {/* 顶栏入口 */}
            <Route path="notifications" element={<NotificationInboxPage />} />
            <Route path="profile" element={<ProfilePage canChangePhone />} />

            <Route path="*" element={<RoleNotFoundPage homePath={navigation.homePath} />} />
          </Route>

          {/* 沉浸工作台独占视口，与日常壳并列。 */}
          <Route
            path="experiments/:experimentId/workspace"
            element={<ImmersiveLayout title="实验工作台" exitTo=".." exitLabel="返回实验详情"><StudentExperimentWorkspacePage /></ImmersiveLayout>}
          />
          <Route
            path="simulations/:packageCode/workspace"
            element={<StudentSimulationRoute />}
          />
          <Route
            path="contests/:contestId/workspace"
            element={<ImmersiveLayout title="竞赛对抗" exitTo=".." exitLabel="返回竞赛详情"><StudentContestWorkspacePage /></ImmersiveLayout>}
          />
          <Route
            path="contests/:contestId/replay"
            element={<ImmersiveLayout title="对局回放" exitTo=".." exitLabel="返回竞赛详情"><StudentContestReplayPage /></ImmersiveLayout>}
          />
        </Routes>
      )}
    </TenantModuleGuard>
  )
}
