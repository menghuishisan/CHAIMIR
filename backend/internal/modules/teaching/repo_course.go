// teaching repo_course 文件封装课程、章节、课时和成员数据访问。
package teaching

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/teaching/internal/sqlcgen"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/storeerr"
	"fmt"
)

// formatNumber 把浮点配置写入 numeric 字段时转为十进制字符串,避免二进制浮点格式污染 SQL。
func formatNumber(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// CreateCourse 创建课程草稿。
func (s *txStore) CreateCourse(ctx context.Context, course Course) (Course, error) {
	schedule, err := json.Marshal(course.Schedule)
	if err != nil {
		return Course{}, err
	}
	row, err := s.q.CreateCourse(ctx, sqlcgen.CreateCourseParams{ID: course.ID, TenantID: course.TenantID, TeacherID: course.TeacherID, Name: course.Name, Description: course.Description, Type: course.Type, Difficulty: course.Difficulty, CoverRef: pgtypex.Text(course.CoverRef), SemesterID: course.SemesterID, Column10: formatNumber(course.Credits), Schedule: schedule, StartAt: pgtypex.Timestamptz(course.StartAt), EndAt: pgtypex.Timestamptz(course.EndAt), InviteCode: course.InviteCode, Status: course.Status, Visibility: course.Visibility})
	if err != nil {
		return Course{}, err
	}
	return courseFromCreateRow(row)
}

// GetCourse 按 ID 读取课程。
func (s *txStore) GetCourse(ctx context.Context, tenantID, id int64) (Course, error) {
	row, err := s.q.GetCourseByID(ctx, sqlcgen.GetCourseByIDParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Course{}, err
	}
	return courseFromGetRow(row)
}

// GetCourseForUpdate 锁定课程行，串行提交基础信息和封面替换。
func (s *txStore) GetCourseForUpdate(ctx context.Context, tenantID, id int64) (Course, error) {
	row, err := s.q.GetCourseForUpdate(ctx, sqlcgen.GetCourseForUpdateParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Course{}, err
	}
	return courseFromGetRow(sqlcgen.GetCourseByIDRow(row))
}

// GetCourseStatusForShare 允许并发评价，并阻止状态切换或成员变更越过已验证的课程状态。
func (s *txStore) GetCourseStatusForShare(ctx context.Context, tenantID, id int64) (int16, error) {
	return s.q.GetCourseStatusForShare(ctx, sqlcgen.GetCourseStatusForShareParams{TenantID: tenantID, ID: id})
}

// BatchGetCourses 按编号一次读取本租户未删除课程;不存在或已删除的不在结果里。
func (s *txStore) BatchGetCourses(ctx context.Context, tenantID int64, ids []int64) ([]Course, error) {
	rows, err := s.q.BatchGetCourses(ctx, sqlcgen.BatchGetCoursesParams{TenantID: tenantID, CourseIds: ids})
	if err != nil {
		return nil, err
	}
	out := make([]Course, 0, len(rows))
	for _, row := range rows {
		course, err := courseFromBatchRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, course)
	}
	return out, nil
}

// GetCloneableCourse 按 ID 读取本租户课程或共享课程库课程。
func (s *txStore) GetCloneableCourse(ctx context.Context, id, targetTenantID int64) (Course, error) {
	row, err := s.q.GetCloneableCourseByID(ctx, sqlcgen.GetCloneableCourseByIDParams{ID: id, TenantID: targetTenantID})
	if err != nil {
		return Course{}, err
	}
	return courseFromCloneableRow(row)
}

// GetCourseByInviteCode 按邀请码读取课程。
func (s *txStore) GetCourseByInviteCode(ctx context.Context, code string) (Course, error) {
	row, err := s.q.GetCourseByInviteCode(ctx, code)
	if err != nil {
		return Course{}, err
	}
	return courseFromInviteRow(row)
}

// GetSemesterByID validates that a course semester belongs to its tenant.
func (s *txStore) GetSemesterByID(ctx context.Context, tenantID, semesterID int64) (string, error) {
	row, err := s.q.GetSemesterByID(ctx, sqlcgen.GetSemesterByIDParams{TenantID: tenantID, ID: semesterID})
	if err != nil {
		if storeerr.IsMissing(err) {
			return "", apperr.ErrTeachingCourseInvalid
		}
		return "", err
	}
	return row.Name, nil
}

// ListTeacherCourseIDs 只读取教师全部未删除课程编号,不截断聚合层权限范围。
func (s *txStore) ListTeacherCourseIDs(ctx context.Context, tenantID, teacherID int64) ([]int64, error) {
	return s.q.ListTeacherCourseIDs(ctx, sqlcgen.ListTeacherCourseIDsParams{TenantID: tenantID, TeacherID: teacherID})
}

// ListTeacherCourses 查询教师课程分页。
func (s *txStore) ListTeacherCourses(ctx context.Context, tenantID, teacherID int64, filter CourseListFilter) ([]Course, int64, error) {
	limit, offset := pagex.LimitOffset(filter.Page, filter.Size)
	rows, err := s.q.ListTeacherCourses(ctx, sqlcgen.ListTeacherCoursesParams{TenantID: tenantID, TeacherID: teacherID, Status: filter.Status, IsShared: filter.IsShared, PageOffset: offset, PageLimit: limit})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountTeacherCourses(ctx, sqlcgen.CountTeacherCoursesParams{TenantID: tenantID, TeacherID: teacherID, Status: filter.Status, IsShared: filter.IsShared})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Course, 0, len(rows))
	for _, row := range rows {
		course, err := courseFromTeacherRow(row)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, course)
	}
	return out, total, nil
}

// ListStudentCourses 查询学生课程分页。
func (s *txStore) ListStudentCourses(ctx context.Context, tenantID, studentID int64, filter CourseListFilter) ([]Course, int64, error) {
	limit, offset := pagex.LimitOffset(filter.Page, filter.Size)
	rows, err := s.q.ListStudentCourses(ctx, sqlcgen.ListStudentCoursesParams{TenantID: tenantID, StudentID: studentID, Status: filter.Status, IsShared: filter.IsShared, PageOffset: offset, PageLimit: limit})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountStudentCourses(ctx, sqlcgen.CountStudentCoursesParams{TenantID: tenantID, StudentID: studentID, Status: filter.Status, IsShared: filter.IsShared})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Course, 0, len(rows))
	for _, row := range rows {
		course, err := courseFromStudentRow(row)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, course)
	}
	return out, total, nil
}

// CountChaptersOfSharedCourses 在特权事务里数共享课程的章节;查询自身限定课程仍共享且不属于本校,只返回数量。
func (s *txStore) CountChaptersOfSharedCourses(ctx context.Context, tenantID int64, courseIDs []int64) (map[int64]int64, error) {
	rows, err := s.q.CountChaptersOfSharedCourses(ctx, sqlcgen.CountChaptersOfSharedCoursesParams{ExcludeTenantID: tenantID, CourseIds: courseIDs})
	if err != nil {
		return nil, err
	}
	out := make(map[int64]int64, len(rows))
	for _, row := range rows {
		out[row.CourseID] = row.ChapterCount
	}
	return out, nil
}

// CountMembersByCourses 按课程编号一次聚合选课人数;没有成员的课程不出现在结果里。
func (s *txStore) CountMembersByCourses(ctx context.Context, tenantID int64, courseIDs []int64) (map[int64]int64, error) {
	rows, err := s.q.CountMembersByCourses(ctx, sqlcgen.CountMembersByCoursesParams{TenantID: tenantID, CourseIds: courseIDs})
	if err != nil {
		return nil, err
	}
	out := make(map[int64]int64, len(rows))
	for _, row := range rows {
		out[row.CourseID] = row.MemberCount
	}
	return out, nil
}

// CountStudentLessonProgressByCourses 按课程编号一次聚合有效课时数与本人学完的课时数;没有课时的课程不出现在结果里。
func (s *txStore) CountStudentLessonProgressByCourses(ctx context.Context, tenantID, studentID int64, courseIDs []int64) (map[int64]CourseProgressDTO, error) {
	rows, err := s.q.CountStudentLessonProgressByCourses(ctx, sqlcgen.CountStudentLessonProgressByCoursesParams{TenantID: tenantID, StudentID: studentID, CourseIds: courseIDs})
	if err != nil {
		return nil, err
	}
	out := make(map[int64]CourseProgressDTO, len(rows))
	for _, row := range rows {
		out[row.CourseID] = CourseProgressDTO{LessonCount: row.LessonCount, CompletedCount: row.CompletedCount}
	}
	return out, nil
}

// CountCoursesByStatus 按状态聚合本人的课程(教师按授课,学生按选课),套用共享筛选、不套用状态筛选。
func (s *txStore) CountCoursesByStatus(ctx context.Context, tenantID, accountID int64, teacher bool, isShared int16) (pagex.FacetGroup, error) {
	group := pagex.FacetGroup{}
	if teacher {
		rows, err := s.q.CountTeacherCoursesByStatus(ctx, sqlcgen.CountTeacherCoursesByStatusParams{TenantID: tenantID, TeacherID: accountID, IsShared: isShared})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			group.Add(row.Status, row.Count)
		}
		return group, nil
	}
	rows, err := s.q.CountStudentCoursesByStatus(ctx, sqlcgen.CountStudentCoursesByStatusParams{TenantID: tenantID, StudentID: accountID, IsShared: isShared})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		group.Add(row.Status, row.Count)
	}
	return group, nil
}

// ListSharedCourses仅查询共享课程目录列，计数与分页采用相同可见性和字面关键词条件。
func (s *txStore) ListSharedCourses(ctx context.Context, tenantID int64, filter CourseListFilter) ([]Course, int64, error) {
	limit, offset := pagex.LimitOffset(filter.Page, filter.Size)
	rows, err := s.q.ListSharedCourses(ctx, sqlcgen.ListSharedCoursesParams{ExcludeTenantID: tenantID, Keyword: filter.Keyword, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountSharedCourses(ctx, sqlcgen.CountSharedCoursesParams{ExcludeTenantID: tenantID, Keyword: filter.Keyword})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Course, 0, len(rows))
	for _, row := range rows {
		out = append(out, Course{ID: row.ID, Name: row.Name, Description: row.Description, Type: row.Type, Difficulty: row.Difficulty, SemesterID: row.SemesterID, Semester: row.Semester, Credits: row.Credits, UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)})
	}
	return out, total, nil
}

// UpdateCourse 更新课程基础信息。
func (s *txStore) UpdateCourse(ctx context.Context, course Course) (Course, error) {
	schedule, err := json.Marshal(course.Schedule)
	if err != nil {
		return Course{}, err
	}
	row, err := s.q.UpdateCourse(ctx, sqlcgen.UpdateCourseParams{TenantID: course.TenantID, ID: course.ID, Name: course.Name, Description: course.Description, Type: course.Type, Difficulty: course.Difficulty, CoverRef: pgtypex.Text(course.CoverRef), SemesterID: course.SemesterID, Column9: formatNumber(course.Credits), Schedule: schedule, StartAt: pgtypex.Timestamptz(course.StartAt), EndAt: pgtypex.Timestamptz(course.EndAt)})
	if err != nil {
		return Course{}, err
	}
	return courseFromUpdateRow(row)
}

// SetCourseStatus 更新课程状态。
func (s *txStore) SetCourseStatus(ctx context.Context, tenantID, id int64, status int16) (Course, error) {
	row, err := s.q.SetCourseStatus(ctx, sqlcgen.SetCourseStatusParams{TenantID: tenantID, ID: id, Status: status})
	if err != nil {
		return Course{}, err
	}
	return courseFromStatusRow(row)
}

// SetCourseVisibility 更新课程共享状态。
func (s *txStore) SetCourseVisibility(ctx context.Context, tenantID, id int64, visibility int16) (Course, error) {
	row, err := s.q.SetCourseVisibility(ctx, sqlcgen.SetCourseVisibilityParams{TenantID: tenantID, ID: id, Visibility: visibility})
	if err != nil {
		return Course{}, err
	}
	return courseFromVisibilityRow(row)
}

// RefreshCourseInviteCode 刷新课程邀请码。
func (s *txStore) RefreshCourseInviteCode(ctx context.Context, tenantID, id int64, code string) (Course, error) {
	row, err := s.q.RefreshCourseInviteCode(ctx, sqlcgen.RefreshCourseInviteCodeParams{TenantID: tenantID, ID: id, InviteCode: code})
	if err != nil {
		return Course{}, err
	}
	return courseFromRefreshRow(row)
}

// CountCourseLessons 统计课程课时数量。
func (s *txStore) CountCourseLessons(ctx context.Context, tenantID, courseID int64) (int64, error) {
	return s.q.CountCourseLessons(ctx, sqlcgen.CountCourseLessonsParams{TenantID: tenantID, CourseID: courseID})
}

// AdvanceCourseStatuses 在有界锁定批次中推进到期状态并保留结课回收意图。
func (s *txStore) AdvanceCourseStatuses(ctx context.Context, now time.Time, limit int32) error {
	return s.q.AdvanceCourseStatuses(ctx, sqlcgen.AdvanceCourseStatusesParams{ObservedAt: pgtypex.RequiredTimestamptz(now), BatchSize: limit})
}

// ClaimNextCourseEndedEvent 持有课程行锁直至发布确认和待发位清除一并提交。
func (s *txStore) ClaimNextCourseEndedEvent(ctx context.Context) (contracts.TeachingCourseEndedEvent, error) {
	row, err := s.q.ClaimNextCourseEndedEvent(ctx)
	if err != nil {
		return contracts.TeachingCourseEndedEvent{}, err
	}
	return contracts.TeachingCourseEndedEvent{TenantID: row.TenantID, CourseID: row.CourseID, Status: row.Status, EndedAt: pgtypex.FromTimestamptz(row.EndedEventPendingAt)}, nil
}

// MarkCourseEndedEventPublished 清除当前锁定课程的待发位，保留课程编辑时间。
func (s *txStore) MarkCourseEndedEventPublished(ctx context.Context, tenantID, courseID int64) error {
	rows, err := s.q.MarkCourseEndedEventPublished(ctx, sqlcgen.MarkCourseEndedEventPublishedParams{TenantID: tenantID, ID: courseID})
	if err != nil {
		return err
	}
	if rows != 1 {
		return fmt.Errorf("课程回收事件待发位已变化: tenant_id=%d course_id=%d", tenantID, courseID)
	}
	return nil
}

// CreateChapter 创建章节。
func (s *txStore) CreateChapter(ctx context.Context, chapter Chapter) (Chapter, error) {
	row, err := s.q.CreateChapter(ctx, sqlcgen.CreateChapterParams{ID: chapter.ID, TenantID: chapter.TenantID, CourseID: chapter.CourseID, Title: chapter.Title, Sort: chapter.Sort})
	if err != nil {
		return Chapter{}, err
	}
	return chapterFromRow(row), nil
}

// GetChapter 读取章节。
func (s *txStore) GetChapter(ctx context.Context, tenantID, id int64) (Chapter, error) {
	row, err := s.q.GetChapter(ctx, sqlcgen.GetChapterParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Chapter{}, err
	}
	return chapterFromRow(row), nil
}

// ListChapters 查询课程章节。
func (s *txStore) ListChapters(ctx context.Context, tenantID, courseID int64) ([]Chapter, error) {
	rows, err := s.q.ListChapters(ctx, sqlcgen.ListChaptersParams{TenantID: tenantID, CourseID: courseID})
	if err != nil {
		return nil, err
	}
	out := make([]Chapter, 0, len(rows))
	for _, row := range rows {
		out = append(out, chapterFromRow(row))
	}
	return out, nil
}

// UpdateChapter 更新章节。
func (s *txStore) UpdateChapter(ctx context.Context, chapter Chapter) (Chapter, error) {
	row, err := s.q.UpdateChapter(ctx, sqlcgen.UpdateChapterParams{TenantID: chapter.TenantID, ID: chapter.ID, Title: chapter.Title, Sort: chapter.Sort})
	if err != nil {
		return Chapter{}, err
	}
	return chapterFromRow(row), nil
}

// DeleteChapter 软删章节。
func (s *txStore) DeleteChapter(ctx context.Context, tenantID, id int64) (Chapter, error) {
	row, err := s.q.SoftDeleteChapter(ctx, sqlcgen.SoftDeleteChapterParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Chapter{}, err
	}
	return chapterFromRow(row), nil
}

// CreateLesson 创建课时。
func (s *txStore) CreateLesson(ctx context.Context, lesson Lesson) (Lesson, error) {
	ref, err := encodeMap(lesson.ContentRef)
	if err != nil {
		return Lesson{}, err
	}
	row, err := s.q.CreateLesson(ctx, sqlcgen.CreateLessonParams{ID: lesson.ID, TenantID: lesson.TenantID, ChapterID: lesson.ChapterID, Title: lesson.Title, ContentType: lesson.ContentType, ContentRef: ref, Sort: lesson.Sort})
	if err != nil {
		return Lesson{}, err
	}
	return lessonFromRow(row)
}

// GetLesson 读取课时。
func (s *txStore) GetLesson(ctx context.Context, tenantID, id int64) (Lesson, error) {
	row, err := s.q.GetLesson(ctx, sqlcgen.GetLessonParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Lesson{}, err
	}
	return lessonFromRow(row)
}

func (s *txStore) GetLessonForUpdate(ctx context.Context, tenantID, id int64) (Lesson, error) {
	row, err := s.q.GetLessonForUpdate(ctx, sqlcgen.GetLessonForUpdateParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Lesson{}, err
	}
	return lessonFromRow(row)
}

// ListLessonsByChapter 查询章节课时。
func (s *txStore) ListLessonsByChapter(ctx context.Context, tenantID, chapterID int64) ([]Lesson, error) {
	rows, err := s.q.ListLessonsByChapter(ctx, sqlcgen.ListLessonsByChapterParams{TenantID: tenantID, ChapterID: chapterID})
	if err != nil {
		return nil, err
	}
	out := make([]Lesson, 0, len(rows))
	for _, row := range rows {
		lesson, err := lessonFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, lesson)
	}
	return out, nil
}

// ListLessonsByCourse 查询课程全部课时。
func (s *txStore) ListLessonsByCourse(ctx context.Context, tenantID, courseID int64) ([]Lesson, error) {
	rows, err := s.q.ListLessonsByCourse(ctx, sqlcgen.ListLessonsByCourseParams{TenantID: tenantID, CourseID: courseID})
	if err != nil {
		return nil, err
	}
	out := make([]Lesson, 0, len(rows))
	for _, row := range rows {
		lesson, err := lessonFromRow(sqlcgen.Lesson{ID: row.ID, TenantID: row.TenantID, ChapterID: row.ChapterID, Title: row.Title, ContentType: row.ContentType, ContentRef: row.ContentRef, Sort: row.Sort, IsDeleted: row.IsDeleted})
		if err != nil {
			return nil, err
		}
		out = append(out, lesson)
	}
	return out, nil
}

// UpdateLesson 更新课时。
func (s *txStore) UpdateLesson(ctx context.Context, lesson Lesson) (Lesson, error) {
	ref, err := encodeMap(lesson.ContentRef)
	if err != nil {
		return Lesson{}, err
	}
	row, err := s.q.UpdateLesson(ctx, sqlcgen.UpdateLessonParams{TenantID: lesson.TenantID, ID: lesson.ID, Title: lesson.Title, ContentType: lesson.ContentType, ContentRef: ref, Sort: lesson.Sort})
	if err != nil {
		return Lesson{}, err
	}
	return lessonFromRow(row)
}

// DeleteLesson 软删课时。
func (s *txStore) DeleteLesson(ctx context.Context, tenantID, id int64) (Lesson, error) {
	row, err := s.q.SoftDeleteLesson(ctx, sqlcgen.SoftDeleteLessonParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Lesson{}, err
	}
	return lessonFromRow(row)
}

func (s *txStore) EnrollCourseMembers(ctx context.Context, tenantID, courseID int64, studentIDs []int64, joinMode int16) (map[int64]CourseMember, error) {
	rows, err := s.q.EnrollCourseMembers(ctx, sqlcgen.EnrollCourseMembersParams{
		TenantID: tenantID, CourseID: courseID, StudentIds: studentIDs, JoinMode: joinMode,
	})
	if err != nil {
		return nil, err
	}
	members := make(map[int64]CourseMember, len(rows))
	for _, row := range rows {
		members[row.StudentID] = memberFromRow(sqlcgen.ListCourseMembersRow(row))
	}
	if len(members) != len(studentIDs) {
		return nil, fmt.Errorf("入课成员数与请求不一致: %d/%d", len(members), len(studentIDs))
	}
	return members, nil
}

func (s *txStore) IsCourseMember(ctx context.Context, tenantID, courseID, studentID int64) (bool, error) {
	return s.q.IsCourseMember(ctx, sqlcgen.IsCourseMemberParams{TenantID: tenantID, CourseID: courseID, StudentID: studentID})
}

// ListCourseMembers 查询课程成员分页。
func (s *txStore) ListCourseMembers(ctx context.Context, tenantID, courseID int64, page, size int) ([]CourseMember, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := s.q.ListCourseMembers(ctx, sqlcgen.ListCourseMembersParams{TenantID: tenantID, CourseID: courseID, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountCourseMembers(ctx, sqlcgen.CountCourseMembersParams{TenantID: tenantID, CourseID: courseID})
	if err != nil {
		return nil, 0, err
	}
	out := make([]CourseMember, 0, len(rows))
	for _, row := range rows {
		out = append(out, memberFromRow(row))
	}
	return out, total, nil
}

// DeleteCourseMember 删除课程成员关系。
func (s *txStore) DeleteCourseMember(ctx context.Context, tenantID, courseID, studentID int64) error {
	return s.q.DeleteCourseMember(ctx, sqlcgen.DeleteCourseMemberParams{TenantID: tenantID, CourseID: courseID, StudentID: studentID})
}
