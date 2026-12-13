// teaching repo_activity_grade 文件封装进度、互动、评价和成绩数据访问。
package teaching

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"chaimir/internal/platform/jsonx"
	"chaimir/pkg/jsonvalue"
	"time"

	"chaimir/internal/modules/teaching/internal/sqlcgen"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/apperr"

	"github.com/jackc/pgx/v5/pgtype"
)

// UpsertProgress 写入或累计学习进度。
func (s *txStore) UpsertProgress(ctx context.Context, progress LessonProgress) (LessonProgress, error) {
	row, err := s.q.UpsertLessonProgress(ctx, sqlcgen.UpsertLessonProgressParams{TenantID: progress.TenantID, LessonID: progress.LessonID, StudentID: progress.StudentID, Status: progress.Status, VideoPos: pgtypex.Int4(progress.VideoPos), DurationSec: progress.DurationSec})
	if err != nil {
		return LessonProgress{}, err
	}
	return progressFromRow(row), nil
}

// ListProgressByCourse 查询课程全部进度。
func (s *txStore) ListProgressByCourse(ctx context.Context, tenantID, courseID int64) ([]LessonProgress, error) {
	rows, err := s.q.ListProgressByCourse(ctx, sqlcgen.ListProgressByCourseParams{TenantID: tenantID, CourseID: courseID})
	if err != nil {
		return nil, err
	}
	out := make([]LessonProgress, 0, len(rows))
	for _, row := range rows {
		out = append(out, progressFromRow(row))
	}
	return out, nil
}

// ListStudentProgressByCourse 查询学生课程进度。
func (s *txStore) ListStudentProgressByCourse(ctx context.Context, tenantID, courseID, studentID int64) ([]LessonProgress, error) {
	rows, err := s.q.ListStudentProgressByCourse(ctx, sqlcgen.ListStudentProgressByCourseParams{TenantID: tenantID, CourseID: courseID, StudentID: studentID})
	if err != nil {
		return nil, err
	}
	out := make([]LessonProgress, 0, len(rows))
	for _, row := range rows {
		out = append(out, progressFromRow(row))
	}
	return out, nil
}

// CreatePost 创建讨论帖或回复。
func (s *txStore) CreatePost(ctx context.Context, post DiscussionPost) (DiscussionPost, error) {
	row, err := s.q.CreateDiscussionPost(ctx, sqlcgen.CreateDiscussionPostParams{ID: post.ID, TenantID: post.TenantID, CourseID: post.CourseID, ParentID: pgtypex.Int8(post.ParentID), AuthorID: post.AuthorID, Content: post.Content})
	if err != nil {
		return DiscussionPost{}, err
	}
	return postFromRow(row), nil
}

// GetPost 读取单条讨论帖或回复。
func (s *txStore) GetPost(ctx context.Context, tenantID, id int64) (DiscussionPost, error) {
	row, err := s.q.GetDiscussionPost(ctx, sqlcgen.GetDiscussionPostParams{TenantID: tenantID, ID: id})
	if err != nil {
		return DiscussionPost{}, err
	}
	return postFromRow(row), nil
}

// ListPosts 查询课程讨论和总数。
func (s *txStore) ListPosts(ctx context.Context, tenantID, courseID int64, page, size int) ([]DiscussionPost, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := s.q.ListDiscussionPosts(ctx, sqlcgen.ListDiscussionPostsParams{TenantID: tenantID, CourseID: courseID, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, err
	}
	out := make([]DiscussionPost, 0, len(rows))
	for _, row := range rows {
		post := postFromRow(sqlcgen.DiscussionPost{
			ID: row.ID, TenantID: row.TenantID, CourseID: row.CourseID,
			ParentID: row.ParentID, AuthorID: row.AuthorID, Content: row.Content,
			IsPinned: row.IsPinned, LikeCount: row.LikeCount,
			CreatedAt: row.CreatedAt, IsDeleted: row.IsDeleted,
		})
		if row.ParentContent.Valid {
			post.ParentContent = &row.ParentContent.String
		}
		out = append(out, post)
	}
	total, err := s.q.CountDiscussionPosts(ctx, sqlcgen.CountDiscussionPostsParams{TenantID: tenantID, CourseID: courseID})
	if err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// LikePost 增加讨论点赞数。
func (s *txStore) LikePost(ctx context.Context, tenantID, id int64) (DiscussionPost, error) {
	row, err := s.q.LikeDiscussionPost(ctx, sqlcgen.LikeDiscussionPostParams{TenantID: tenantID, ID: id})
	if err != nil {
		return DiscussionPost{}, err
	}
	return postFromRow(row), nil
}

// PinPost 设置讨论置顶。
func (s *txStore) PinPost(ctx context.Context, tenantID, id int64, pinned bool) (DiscussionPost, error) {
	row, err := s.q.PinDiscussionPost(ctx, sqlcgen.PinDiscussionPostParams{TenantID: tenantID, ID: id, IsPinned: pinned})
	if err != nil {
		return DiscussionPost{}, err
	}
	return postFromRow(row), nil
}

// DeletePost 软删讨论。
func (s *txStore) DeletePost(ctx context.Context, tenantID, id int64) (DiscussionPost, error) {
	row, err := s.q.SoftDeleteDiscussionPost(ctx, sqlcgen.SoftDeleteDiscussionPostParams{TenantID: tenantID, ID: id})
	if err != nil {
		return DiscussionPost{}, err
	}
	return postFromRow(row), nil
}

// CreateAnnouncement 创建课程公告。
func (s *txStore) CreateAnnouncement(ctx context.Context, item Announcement) (Announcement, error) {
	row, err := s.q.CreateAnnouncement(ctx, sqlcgen.CreateAnnouncementParams{ID: item.ID, TenantID: item.TenantID, CourseID: item.CourseID, Title: item.Title, Content: item.Content, IsPinned: item.IsPinned})
	if err != nil {
		return Announcement{}, err
	}
	return announcementFromRow(row), nil
}

// ListAnnouncements 查询课程公告。
func (s *txStore) ListAnnouncements(ctx context.Context, tenantID, courseID int64, page, size int) ([]Announcement, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := s.q.ListAnnouncements(ctx, sqlcgen.ListAnnouncementsParams{TenantID: tenantID, CourseID: courseID, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountCourseAnnouncements(ctx, sqlcgen.CountCourseAnnouncementsParams{TenantID: tenantID, CourseID: courseID})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Announcement, 0, len(rows))
	for _, row := range rows {
		out = append(out, announcementFromRow(row))
	}
	return out, total, nil
}

// PinAnnouncement 设置公告置顶。
func (s *txStore) PinAnnouncement(ctx context.Context, tenantID, id int64, pinned bool) (Announcement, error) {
	row, err := s.q.PinAnnouncement(ctx, sqlcgen.PinAnnouncementParams{TenantID: tenantID, ID: id, IsPinned: pinned})
	if err != nil {
		return Announcement{}, err
	}
	return announcementFromRow(row), nil
}

// GetReview按租户、课程和学生读取本人的唯一评价。
func (s *txStore) GetReview(ctx context.Context, tenantID, courseID, studentID int64) (CourseReview, error) {
	row, err := s.q.GetCourseReview(ctx, sqlcgen.GetCourseReviewParams{TenantID: tenantID, CourseID: courseID, StudentID: studentID})
	if err != nil {
		return CourseReview{}, err
	}
	return reviewFromRow(sqlcgen.GetCourseReviewRow(row)), nil
}

// UpsertReview 创建或更新课程评价。
func (s *txStore) UpsertReview(ctx context.Context, review CourseReview) (CourseReview, error) {
	row, err := s.q.UpsertCourseReview(ctx, sqlcgen.UpsertCourseReviewParams{TenantID: review.TenantID, CourseID: review.CourseID, StudentID: review.StudentID, ReviewRating: pgtype.Int2{Int16: review.Rating, Valid: true}, ReviewComment: pgtypex.Text(review.Comment)})
	if err != nil {
		return CourseReview{}, err
	}
	return reviewFromRow(sqlcgen.GetCourseReviewRow(row)), nil
}

// ReplaceGradeWeights 原子替换整份课程配置，数据库约束负责值与锁状态。
func (s *txStore) ReplaceGradeWeights(ctx context.Context, tenantID, courseID int64, weights []GradeWeight) ([]GradeWeight, error) {
	raw, err := jsonx.AnyBytes(weights, apperr.ErrTeachingGradeWeightInvalid)
	if err != nil {
		return nil, err
	}
	stored, err := s.q.ReplaceGradeWeights(ctx, sqlcgen.ReplaceGradeWeightsParams{TenantID: tenantID, CourseID: courseID, GradeWeights: raw})
	if err != nil {
		return nil, err
	}
	return decodeGradeWeights(stored)
}

func (s *txStore) ListGradeWeights(ctx context.Context, tenantID, courseID int64) ([]GradeWeight, error) {
	raw, err := s.q.GetGradeWeights(ctx, sqlcgen.GetGradeWeightsParams{TenantID: tenantID, ID: courseID})
	if err != nil {
		return nil, err
	}
	return decodeGradeWeights(raw)
}

func decodeGradeWeights(raw []byte) ([]GradeWeight, error) {
	weights := make([]GradeWeight, 0)
	if err := jsonvalue.DecodeKnownFields(raw, &weights); err != nil {
		return nil, err
	}
	slices.SortFunc(weights, func(a, b GradeWeight) int {
		if a.SourceType != b.SourceType {
			return cmp.Compare(a.SourceType, b.SourceType)
		}
		return strings.Compare(a.SourceRef, b.SourceRef)
	})
	return weights, nil
}

// UpsertCourseGrade 写入或更新自动成绩。
func (s *txStore) UpsertCourseGrade(ctx context.Context, grade CourseGrade) (CourseGrade, error) {
	row, err := s.q.UpsertCourseGrade(ctx, sqlcgen.UpsertCourseGradeParams{TenantID: grade.TenantID, CourseID: grade.CourseID, StudentID: grade.StudentID, Column4: formatNumber(grade.AutoTotal)})
	if err != nil {
		return CourseGrade{}, err
	}
	return gradeFromUpsertRow(row), nil
}

// GetCourseGrade 读取单个学生课程成绩。
func (s *txStore) GetCourseGrade(ctx context.Context, tenantID, courseID, studentID int64) (CourseGrade, error) {
	row, err := s.q.GetCourseGrade(ctx, sqlcgen.GetCourseGradeParams{TenantID: tenantID, CourseID: courseID, StudentID: studentID})
	if err != nil {
		return CourseGrade{}, err
	}
	return gradeFromGetRow(row), nil
}

// ListCourseGrades 查询单课程成绩。
func (s *txStore) ListCourseGrades(ctx context.Context, tenantID, courseID int64, limit, offset int32) ([]CourseGrade, error) {
	rows, err := s.q.ListCourseGrades(ctx, sqlcgen.ListCourseGradesParams{TenantID: tenantID, CourseID: courseID, Limit: limit, Offset: offset})
	if err != nil {
		return nil, err
	}
	out := make([]CourseGrade, 0, len(rows))
	for _, row := range rows {
		out = append(out, gradeFromListRow(row))
	}
	return out, nil
}

// CountCourseGrades 返回课程成绩总数,与分页查询使用同一租户和课程过滤条件。
func (s *txStore) CountCourseGrades(ctx context.Context, tenantID, courseID int64) (int64, error) {
	return s.q.CountCourseGrades(ctx, sqlcgen.CountCourseGradesParams{TenantID: tenantID, CourseID: courseID})
}

// ListStudentGrades 查询学生所有课程成绩。
func (s *txStore) ListStudentGrades(ctx context.Context, tenantID, studentID, semesterID int64, page, size int) ([]CourseGrade, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := s.q.ListStudentGrades(ctx, sqlcgen.ListStudentGradesParams{TenantID: tenantID, StudentID: studentID, SemesterID: semesterID, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountStudentGrades(ctx, sqlcgen.CountStudentGradesParams{TenantID: tenantID, StudentID: studentID, SemesterID: semesterID})
	if err != nil {
		return nil, 0, err
	}
	out := make([]CourseGrade, 0, len(rows))
	for _, row := range rows {
		out = append(out, gradeFromStudentRow(row))
	}
	return out, total, nil
}

// ListCourseGradeStudents 从课程成绩事实中读取去重后的学生编号。
func (s *txStore) ListCourseGradeStudents(ctx context.Context, tenantID int64, courseIDs []int64, studentID int64) ([]int64, error) {
	if len(courseIDs) == 0 {
		return []int64{}, nil
	}
	return s.q.ListCourseGradeStudents(ctx, sqlcgen.ListCourseGradeStudentsParams{
		TenantID: tenantID, CourseIds: courseIDs, StudentID: studentID,
	})
}

// OverrideCourseGrade 手动覆盖单课程成绩。
func (s *txStore) OverrideCourseGrade(ctx context.Context, tenantID, courseID, studentID int64, total float64) (CourseGrade, error) {
	row, err := s.q.OverrideCourseGrade(ctx, sqlcgen.OverrideCourseGradeParams{TenantID: tenantID, CourseID: courseID, StudentID: studentID, Column4: formatNumber(total)})
	if err != nil {
		return CourseGrade{}, err
	}
	return gradeFromOverrideRow(row), nil
}

// EnsureCourseGradesWritable 锁住唯一课程行,在整个写入事务中拒绝锁定课程。
func (s *txStore) EnsureCourseGradesWritable(ctx context.Context, tenantID, courseID int64) error {
	locked, err := s.q.LockCourseGradeWrites(ctx, sqlcgen.LockCourseGradeWritesParams{TenantID: tenantID, ID: courseID})
	if err != nil {
		return err
	}
	if locked {
		return apperr.ErrTeachingGradeLocked
	}
	return nil
}

// SetCourseGradesLock 只应用更大权威修订,重复和迟到事件保留现有课程投影。
func (s *txStore) SetCourseGradesLock(ctx context.Context, tenantID, courseID int64, locked bool, revision int64) error {
	count, err := s.q.SetCourseGradesLock(ctx, sqlcgen.SetCourseGradesLockParams{TenantID: tenantID, ID: courseID, GradesLocked: locked, GradeLockRevision: revision})
	if err != nil {
		return err
	}
	if count == 0 {
		_, err = s.GetCourse(ctx, tenantID, courseID)
	}
	return err
}

// CreateTeachingGradeEventOutbox 在成绩写入事务内保存成绩变更事件。
func (s *txStore) CreateTeachingGradeEventOutbox(ctx context.Context, tenantID, courseID, studentID int64, traceID string, updatedAt time.Time) (TeachingGradeEventOutbox, error) {
	row, err := s.q.CreateTeachingGradeEventOutbox(ctx, sqlcgen.CreateTeachingGradeEventOutboxParams{TenantID: tenantID, CourseID: courseID, StudentID: studentID, TraceID: traceID, EventUpdatedAt: timex.RequiredTimestamptz(updatedAt)})
	if err != nil {
		return TeachingGradeEventOutbox{}, err
	}
	return teachingGradeEventOutboxFromFields(row.Revision, row.LockRevision, row.TenantID, row.CourseID, row.StudentID, row.TraceID, row.EventUpdatedAt, row.NextAttemptAt, row.Status, row.RetryCount, row.LastError, row.LeaseToken, row.LeaseUntil), nil
}

// ClaimPendingTeachingGradeEventOutbox 跨租户领取待发布或失败待重试的成绩事件。
func (s *txStore) ClaimPendingTeachingGradeEventOutbox(ctx context.Context, limit int32, staleBefore time.Time, leaseToken string, leaseUntil time.Time) ([]TeachingGradeEventOutbox, error) {
	rows, err := s.q.ClaimPendingTeachingGradeEventOutbox(ctx, sqlcgen.ClaimPendingTeachingGradeEventOutboxParams{LeaseToken: leaseToken, LeaseUntil: timex.RequiredTimestamptz(leaseUntil), StaleBefore: timex.RequiredTimestamptz(staleBefore), PageLimit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]TeachingGradeEventOutbox, 0, len(rows))
	for _, row := range rows {
		out = append(out, teachingGradeEventOutboxFromFields(row.Revision, row.LockRevision, row.TenantID, row.CourseID, row.StudentID, row.TraceID, row.EventUpdatedAt, row.NextAttemptAt, row.Status, row.RetryCount, row.LastError, row.LeaseToken, row.LeaseUntil))
	}
	return out, nil
}

// MarkTeachingGradeEventOutboxPublished 标记成绩事件发布成功。
func (s *txStore) MarkTeachingGradeEventOutboxPublished(ctx context.Context, tenantID, revision int64, leaseToken string) (TeachingGradeEventOutbox, error) {
	row, err := s.q.MarkTeachingGradeEventOutboxPublished(ctx, sqlcgen.MarkTeachingGradeEventOutboxPublishedParams{TenantID: tenantID, Revision: revision, LeaseToken: leaseToken})
	if err != nil {
		return TeachingGradeEventOutbox{}, err
	}
	return teachingGradeEventOutboxFromFields(row.Revision, row.LockRevision, row.TenantID, row.CourseID, row.StudentID, row.TraceID, row.EventUpdatedAt, row.NextAttemptAt, row.Status, row.RetryCount, row.LastError, row.LeaseToken, row.LeaseUntil), nil
}

// MarkTeachingGradeEventOutboxFailed 标记成绩事件发布失败并保留脱敏原因。
func (s *txStore) MarkTeachingGradeEventOutboxFailed(ctx context.Context, tenantID, revision int64, reason, leaseToken string) (TeachingGradeEventOutbox, error) {
	row, err := s.q.MarkTeachingGradeEventOutboxFailed(ctx, sqlcgen.MarkTeachingGradeEventOutboxFailedParams{TenantID: tenantID, Revision: revision, LastError: pgtypex.Text(reason), LeaseToken: leaseToken})
	if err != nil {
		return TeachingGradeEventOutbox{}, err
	}
	return teachingGradeEventOutboxFromFields(row.Revision, row.LockRevision, row.TenantID, row.CourseID, row.StudentID, row.TraceID, row.EventUpdatedAt, row.NextAttemptAt, row.Status, row.RetryCount, row.LastError, row.LeaseToken, row.LeaseUntil), nil
}

// Stats 查询教学统计摘要。
func (s *txStore) Stats(ctx context.Context, tenantID int64) (contractsStats, error) {
	row, err := s.q.TeachingStats(ctx, tenantID)
	if err != nil {
		return contractsStats{}, err
	}
	return contractsStats{CourseCount: row.CourseCount, ActiveCourseCount: row.ActiveCourseCount, LearningDurationSec: row.LearningDurationSec}, nil
}
