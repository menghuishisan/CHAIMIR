// teaching row_convert 文件负责 sqlc 行到 M6 领域模型的纯转换。
package teaching

import (
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/teaching/internal/sqlcgen"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/pgtypex"
	"chaimir/pkg/jsonvalue"

	"github.com/jackc/pgx/v5/pgtype"
)

// courseFromCreateRow 转换建课返回行为领域模型。
func courseFromCreateRow(row sqlcgen.CreateCourseRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromGetRow 转换按 ID 读取的课程行。
func courseFromGetRow(row sqlcgen.GetCourseByIDRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromBatchRow 转换按编号批量读取的课程行。
func courseFromBatchRow(row sqlcgen.BatchGetCoursesRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromCloneableRow 转换跨租户共享课程读取行。
func courseFromCloneableRow(row sqlcgen.GetCloneableCourseByIDRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromInviteRow 转换按邀请码读取的课程行。
func courseFromInviteRow(row sqlcgen.GetCourseByInviteCodeRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromUpdateRow 转换课程编辑返回行。
func courseFromUpdateRow(row sqlcgen.UpdateCourseRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromStatusRow 转换课程状态流转返回行。
func courseFromStatusRow(row sqlcgen.SetCourseStatusRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromVisibilityRow 转换课程共享状态返回行。
func courseFromVisibilityRow(row sqlcgen.SetCourseVisibilityRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromRefreshRow 转换邀请码刷新返回行。
func courseFromRefreshRow(row sqlcgen.RefreshCourseInviteCodeRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromTeacherRow 转换教师课程列表行。
func courseFromTeacherRow(row sqlcgen.ListTeacherCoursesRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromStudentRow 转换学生课程列表行。
func courseFromStudentRow(row sqlcgen.ListStudentCoursesRow) (Course, error) {
	return courseFromFields(row.ID, row.TenantID, row.TeacherID, row.Name, row.Description, row.Type, row.Difficulty, row.CoverRef, row.SemesterID, row.Semester, row.Credits, row.Schedule, row.StartAt, row.EndAt, row.InviteCode, row.Status, row.Visibility, row.CreatedAt, row.UpdatedAt)
}

// courseFromFields 统一转换 sqlc 为各课程查询生成的同构字段集合。
func courseFromFields(id, tenantID, teacherID int64, name, description string, typ, difficulty int16, cover pgtype.Text, semesterID int64, semester string, credits float64, scheduleRaw []byte, startAt, endAt pgtype.Timestamptz, invite string, status, visibility int16, createdAt, updatedAt pgtype.Timestamptz) (Course, error) {
	schedule := []CourseScheduleSlot{}
	err := jsonvalue.DecodeKnownFields(scheduleRaw, &schedule)
	if err != nil {
		return Course{}, err
	}
	return Course{ID: id, TenantID: tenantID, TeacherID: teacherID, Name: name, Description: description, Type: typ, Difficulty: difficulty, CoverRef: pgtypex.TextValue(cover), SemesterID: semesterID, Semester: semester, Credits: credits, Schedule: schedule, StartAt: pgtypex.FromTimestamptz(startAt), EndAt: pgtypex.FromTimestamptz(endAt), InviteCode: invite, Status: status, Visibility: visibility, CreatedAt: pgtypex.FromTimestamptz(createdAt), UpdatedAt: pgtypex.FromTimestamptz(updatedAt)}, nil
}

// chapterFromRow 转换章节表行。
func chapterFromRow(row sqlcgen.Chapter) Chapter {
	return Chapter{ID: row.ID, TenantID: row.TenantID, CourseID: row.CourseID, Title: row.Title, Sort: row.Sort}
}

// lessonFromRow 转换课时表行并解析内容引用 JSON。
func lessonFromRow(row sqlcgen.Lesson) (Lesson, error) {
	ref, err := decodeMap(row.ContentRef)
	if err != nil {
		return Lesson{}, err
	}
	return Lesson{ID: row.ID, TenantID: row.TenantID, ChapterID: row.ChapterID, Title: row.Title, ContentType: row.ContentType, ContentRef: ref, Sort: row.Sort}, nil
}

// memberFromRow 转换课程成员表行。
func memberFromRow(row sqlcgen.ListCourseMembersRow) CourseMember {
	return CourseMember{CourseID: row.CourseID, StudentID: row.StudentID, JoinedAt: pgtypex.FromTimestamptz(row.JoinedAt), JoinMode: row.JoinMode}
}

// assignmentFromRow 转换作业表行并投影迟交策略。
func assignmentFromRow(row sqlcgen.Assignment) (Assignment, error) {
	penalty, err := assignmentLatePenaltyFromStorage(row.LatePenaltyKind, row.LatePenaltyValue)
	if err != nil {
		return Assignment{}, err
	}
	return Assignment{ID: row.ID, TenantID: row.TenantID, CourseID: row.CourseID, Title: row.Title, ChapterID: pgtypex.Int8Value(row.ChapterID), DueAt: pgtypex.FromTimestamptz(row.DueAt), MaxAttempts: row.MaxAttempts, LatePolicy: row.LatePolicy, LatePenalty: penalty, Status: row.Status, CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt)}, nil
}

// assignmentItemFromRow 转换作业题目引用表行。
func assignmentItemFromRow(row sqlcgen.AssignmentItem) AssignmentItem {
	return AssignmentItem{TenantID: row.TenantID, AssignmentID: row.AssignmentID, ItemID: row.ItemID, Score: row.Score, Seq: row.Seq}
}

// submissionFromValues 转换各提交查询的共同投影并解析提交内容引用 JSON。
func submissionFromValues(id, tenantID, assignmentID, studentID int64, attemptNo int32, contentRef []byte,
	autoScore, manualScore, finalScore pgtype.Int4, comment pgtype.Text, manualMaxScore int32, isLate bool, status int16, submittedAt pgtype.Timestamptz) (Submission, error) {
	ref, err := decodeMap(contentRef)
	if err != nil {
		return Submission{}, err
	}
	return Submission{ID: id, TenantID: tenantID, AssignmentID: assignmentID, StudentID: studentID, AttemptNo: attemptNo, ContentRef: ref, ManualMaxScore: manualMaxScore, AutoScore: pgtypex.Int4PtrValue(autoScore), ManualScore: pgtypex.Int4PtrValue(manualScore), FinalScore: pgtypex.Int4PtrValue(finalScore), Comment: pgtypex.TextValue(comment), IsLate: isLate, Status: status, SubmittedAt: pgtypex.FromTimestamptz(submittedAt)}, nil
}

func outboxFromRow(row sqlcgen.CreateJudgeOutboxRow) (JudgeOutbox, error) {
	return JudgeOutbox{TenantID: row.TenantID, SubmissionID: row.SubmissionID, AssignmentItemSeq: row.AssignmentItemSeq,
		AssignmentID: row.AssignmentID, SourceOwnerID: row.SourceOwnerID, SourceCourseID: row.SourceCourseID,
		StudentID: row.StudentID, ItemID: row.ItemID, SourceRef: row.SourceRef, Status: row.Status, RetryCount: row.RetryCount,
		LastError: pgtypex.TextValue(row.LastError), Score: pgtypex.Int4Value(row.Score), CompletedAt: pgtypex.FromTimestamptz(row.CompletedAt),
		LeaseToken: row.LeaseToken, LeaseUntil: pgtypex.FromTimestamptz(row.LeaseUntil)}, nil
}

// draftFromRow 转换作答草稿行并解析草稿 JSON。
func draftFromRow(row sqlcgen.SubmissionDraft) (SubmissionDraft, error) {
	content, err := decodeMap(row.Content)
	if err != nil {
		return SubmissionDraft{}, err
	}
	return SubmissionDraft{TenantID: row.TenantID, AssignmentID: row.AssignmentID, StudentID: row.StudentID, Content: content, UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)}, nil
}

// progressFromRow 转换学习进度行。
func progressFromRow(row sqlcgen.LessonProgress) LessonProgress {
	return LessonProgress{TenantID: row.TenantID, LessonID: row.LessonID, StudentID: row.StudentID, Status: row.Status, VideoPos: pgtypex.Int4Value(row.VideoPos), DurationSec: row.DurationSec, UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)}
}

// postFromRow 转换讨论帖或回复行。
func postFromRow(row sqlcgen.DiscussionPost) DiscussionPost {
	return DiscussionPost{ID: row.ID, TenantID: row.TenantID, CourseID: row.CourseID, ParentID: pgtypex.Int8Value(row.ParentID), AuthorID: row.AuthorID, Content: row.Content, IsPinned: row.IsPinned, LikeCount: row.LikeCount, CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt)}
}

// announcementFromRow 转换公告表行。
func announcementFromRow(row sqlcgen.Announcement) Announcement {
	return Announcement{ID: row.ID, TenantID: row.TenantID, CourseID: row.CourseID, Title: row.Title, Content: row.Content, IsPinned: row.IsPinned, CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt)}
}

// reviewFromRow 转换课程评价行。
func reviewFromRow(row sqlcgen.GetCourseReviewRow) CourseReview {
	return CourseReview{TenantID: row.TenantID, CourseID: row.CourseID, StudentID: row.StudentID, Rating: row.Rating.Int16, Comment: pgtypex.TextValue(row.Comment), CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt)}
}

// gradeFromListRow 转换课程成绩列表行。
func gradeFromListRow(row sqlcgen.ListCourseGradesRow) CourseGrade {
	return CourseGrade{TenantID: row.TenantID, CourseID: row.CourseID, Semester: row.Semester, StudentID: row.StudentID, AutoTotal: row.AutoTotal, OverrideTotal: row.OverrideTotal, IsOverridden: row.IsOverridden, IsLocked: row.IsLocked, Credits: row.Credits, UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)}
}

// gradeFromGetRow 转换单个课程成绩读取行。
func gradeFromGetRow(row sqlcgen.GetCourseGradeRow) CourseGrade {
	return CourseGrade{TenantID: row.TenantID, CourseID: row.CourseID, StudentID: row.StudentID, AutoTotal: row.AutoTotal, OverrideTotal: row.OverrideTotal, IsOverridden: row.IsOverridden, IsLocked: row.IsLocked, UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)}
}

// gradeFromStudentRow 转换学生成绩列表行。
func gradeFromStudentRow(row sqlcgen.ListStudentGradesRow) CourseGrade {
	return CourseGrade{TenantID: row.TenantID, CourseID: row.CourseID, Semester: row.Semester, StudentID: row.StudentID, AutoTotal: row.AutoTotal, OverrideTotal: row.OverrideTotal, IsOverridden: row.IsOverridden, IsLocked: row.IsLocked, Credits: row.Credits, UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)}
}

// gradeFromOverrideRow 转换手动调分返回行。
func gradeFromOverrideRow(row sqlcgen.OverrideCourseGradeRow) CourseGrade {
	return CourseGrade{TenantID: row.TenantID, CourseID: row.CourseID, StudentID: row.StudentID, AutoTotal: row.AutoTotal, OverrideTotal: row.OverrideTotal, IsOverridden: row.IsOverridden, IsLocked: row.IsLocked, UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)}
}

// gradeFromUpsertRow 转换成绩计算写入返回行。
func gradeFromUpsertRow(row sqlcgen.UpsertCourseGradeRow) CourseGrade {
	return CourseGrade{TenantID: row.TenantID, CourseID: row.CourseID, StudentID: row.StudentID, AutoTotal: row.AutoTotal, OverrideTotal: row.OverrideTotal, IsOverridden: row.IsOverridden, IsLocked: row.IsLocked, UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)}
}

// teachingGradeEventOutbox 转换成绩变更事件 outbox 行。
func teachingGradeEventOutboxFromFields(revision, lockRevision, tenantID, courseID, studentID int64, traceID string, eventUpdatedAt, nextAttemptAt pgtype.Timestamptz, status int16, retryCount int32, lastError pgtype.Text, leaseToken string, leaseUntil pgtype.Timestamptz) TeachingGradeEventOutbox {
	return TeachingGradeEventOutbox{Revision: revision, LockRevision: lockRevision, TenantID: tenantID, CourseID: courseID, StudentID: studentID, TraceID: traceID, EventUpdatedAt: pgtypex.FromTimestamptz(eventUpdatedAt), Status: status, RetryCount: retryCount, NextAttemptAt: pgtypex.FromTimestamptz(nextAttemptAt), LastError: pgtypex.TextValue(lastError), LeaseToken: leaseToken, LeaseUntil: pgtypex.FromTimestamptz(leaseUntil)}
}

// encodeMap 将 JSON 对象编码为 JSONB 参数。
func encodeMap(value map[string]any) ([]byte, error) {
	if value == nil {
		value = map[string]any{}
	}
	return jsonx.ObjectBytes(value, apperr.ErrTeachingLessonInvalid)
}

// decodeMap 将 JSONB 字节解析为 JSON 对象,空值按空对象处理。
func decodeMap(raw []byte) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	return jsonx.ObjectMapStrict(raw)
}
