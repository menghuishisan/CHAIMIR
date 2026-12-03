// teaching repo 文件定义 M6 持久化接口和数据库事务边界,只操作教学模块自有表。
package teaching

import (
	"context"
	"fmt"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/modules/teaching/internal/sqlcgen"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/pagex"

	"github.com/jackc/pgx/v5"
)

// Store 定义 service 所需的 teaching 持久化事务入口。
type Store interface {
	// FindCourseForUpdateInCallerTx 只使用同库同租户的外层事务，课程锁持有到外层事务结束。
	FindCourseForUpdateInCallerTx(ctx context.Context, tenantID, courseID int64) (Course, bool, error)
	// TenantTx 在注入 RLS 租户变量后访问 M6 租户表。
	TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	// TenantReadTx 只用于只读契约,可复用基础层已校验的同租户应用事务。
	TenantReadTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	// PrivilegedTx 仅在 M6 自有表内读取外校共享来源或执行受控维护。
	PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error
}

// TxStore 定义单个事务内可调用的数据访问能力,不暴露 sqlc 行类型。
type TxStore interface {
	CreateCourse(context.Context, Course) (Course, error)
	GetCourse(context.Context, int64, int64) (Course, error)
	GetCourseForUpdate(context.Context, int64, int64) (Course, error)
	BatchGetCourses(context.Context, int64, []int64) ([]Course, error)
	GetCloneableCourse(context.Context, int64, int64) (Course, error)
	GetCourseByInviteCode(context.Context, string) (Course, error)
	ListTeacherCourses(context.Context, int64, int64, CourseListFilter) ([]Course, int64, error)
	ListTeacherCourseIDs(context.Context, int64, int64) ([]int64, error)
	ListStudentCourses(context.Context, int64, int64, CourseListFilter) ([]Course, int64, error)
	CountCoursesByStatus(context.Context, int64, int64, bool, int16) (pagex.FacetGroup, error)
	CountMembersByCourses(context.Context, int64, []int64) (map[int64]int64, error)
	CountChaptersOfSharedCourses(context.Context, int64, []int64) (map[int64]int64, error)
	CountStudentLessonProgressByCourses(context.Context, int64, int64, []int64) (map[int64]CourseProgressDTO, error)
	ListSharedCourses(context.Context, int64, CourseListFilter) ([]Course, int64, error)
	UpdateCourse(context.Context, Course) (Course, error)
	SetCourseStatus(context.Context, int64, int64, int16) (Course, error)
	SetCourseVisibility(context.Context, int64, int64, int16) (Course, error)
	RefreshCourseInviteCode(context.Context, int64, int64, string) (Course, error)
	CountCourseLessons(context.Context, int64, int64) (int64, error)
	AdvanceCourseStatuses(context.Context, time.Time, int32) error
	ClaimNextCourseEndedEvent(context.Context) (contracts.TeachingCourseEndedEvent, error)
	MarkCourseEndedEventPublished(context.Context, int64, int64) error
	CreateChapter(context.Context, Chapter) (Chapter, error)
	GetChapter(context.Context, int64, int64) (Chapter, error)
	ListChapters(context.Context, int64, int64) ([]Chapter, error)
	UpdateChapter(context.Context, Chapter) (Chapter, error)
	DeleteChapter(context.Context, int64, int64) (Chapter, error)
	CreateLesson(context.Context, Lesson) (Lesson, error)
	GetLesson(context.Context, int64, int64) (Lesson, error)
	GetLessonForUpdate(context.Context, int64, int64) (Lesson, error)
	ListLessonsByChapter(context.Context, int64, int64) ([]Lesson, error)
	ListLessonsByCourse(context.Context, int64, int64) ([]Lesson, error)
	UpdateLesson(context.Context, Lesson) (Lesson, error)
	DeleteLesson(context.Context, int64, int64) (Lesson, error)
	CreateCourseMember(context.Context, CourseMember) (CourseMember, error)
	GetCourseMember(context.Context, int64, int64, int64) (CourseMember, error)
	ListCourseMembers(context.Context, int64, int64, int, int) ([]CourseMember, int64, error)
	DeleteCourseMember(context.Context, int64, int64, int64) error
	CreateAssignment(context.Context, Assignment) (Assignment, error)
	GetAssignment(context.Context, int64, int64) (Assignment, error)
	ListAssignmentItems(context.Context, int64, int64) ([]AssignmentItem, error)
	ListAssignmentsByCourse(context.Context, int64, int64, bool, int, int) ([]Assignment, int64, error)
	UpdateAssignment(context.Context, Assignment) (Assignment, error)
	ReplaceAssignmentItems(context.Context, int64, int64, []AssignmentItem) ([]AssignmentItem, error)
	PublishAssignment(context.Context, int64, int64) (Assignment, error)
	CountAssignmentSubmissions(context.Context, int64, int64) (int64, error)
	CountStudentAttempts(context.Context, int64, int64, int64) (int64, error)
	CountSubmittersByAssignments(context.Context, int64, []int64) (map[int64]AssignmentSubmissionStatsDTO, error)
	SummarizeStudentSubmissionsByAssignments(context.Context, int64, int64, []int64) (map[int64]MyAssignmentSubmissionDTO, error)
	CreateSubmission(context.Context, Submission) (Submission, error)
	GetSubmission(context.Context, int64, int64) (Submission, error)
	ReadSubmission(context.Context, int64, int64) (Submission, error)
	GetSubmissionBySourceRef(context.Context, int64, string) (Submission, error)
	ListJudgeOutboxBySubmission(context.Context, int64, int64) ([]JudgeOutbox, error)
	ListSubmissionsByAssignment(context.Context, SubmissionListQuery) ([]Submission, int64, error)
	CountSubmissionsByStatusAndLate(context.Context, int64, int64, int64) ([]submissionFacetRow, error)
	UpdateSubmissionManualGrade(context.Context, int64, int64, int32, *int32, string) (Submission, error)
	UpdateSubmissionAutoScore(context.Context, int64, int64, int32, *int32) (Submission, error)
	RevokeSubmissionAutoScore(context.Context, int64, int64) (Submission, error)
	CreateJudgeOutbox(context.Context, JudgeOutbox) (JudgeOutbox, error)
	ClaimJudgeOutbox(context.Context, int64, int32, int32, time.Time, string, time.Time) ([]JudgeOutbox, error)
	ClaimJudgeOutboxAcrossTenants(context.Context, int32, int32, time.Time, string, time.Time) ([]JudgeOutbox, error)
	ExhaustExpiredJudgeOutbox(context.Context, int64, int32, time.Time) (int64, error)
	ExhaustExpiredJudgeOutboxAcrossTenants(context.Context, int32, time.Time) (int64, error)
	CompleteJudgeOutbox(context.Context, int64, int64, string) (JudgeOutbox, error)
	RetryJudgeOutbox(context.Context, int64, int64, int32, string, string) (JudgeOutbox, error)
	MarkJudgeOutboxResult(context.Context, int64, string, int32, time.Time) (JudgeOutbox, error)
	MarkJudgeOutboxFailedResult(context.Context, int64, string, string, time.Time) (JudgeOutbox, error)
	UpsertDraft(context.Context, SubmissionDraft) (SubmissionDraft, error)
	GetDraft(context.Context, int64, int64, int64) (SubmissionDraft, error)
	DeleteDraft(context.Context, int64, int64, int64) error
	UpsertProgress(context.Context, LessonProgress) (LessonProgress, error)
	GetProgress(context.Context, int64, int64, int64) (LessonProgress, error)
	ListProgressByCourse(context.Context, int64, int64) ([]LessonProgress, error)
	ListStudentProgressByCourse(context.Context, int64, int64, int64) ([]LessonProgress, error)
	CreatePost(context.Context, DiscussionPost) (DiscussionPost, error)
	GetPost(context.Context, int64, int64) (DiscussionPost, error)
	ListPosts(context.Context, int64, int64, int, int) ([]DiscussionPost, int64, error)
	LikePost(context.Context, int64, int64) (DiscussionPost, error)
	PinPost(context.Context, int64, int64, bool) (DiscussionPost, error)
	DeletePost(context.Context, int64, int64) (DiscussionPost, error)
	CreateAnnouncement(context.Context, Announcement) (Announcement, error)
	ListAnnouncements(context.Context, int64, int64, int, int) ([]Announcement, int64, error)
	PinAnnouncement(context.Context, int64, int64, bool) (Announcement, error)
	UpsertReview(context.Context, CourseReview) (CourseReview, error)
	GetReview(context.Context, int64, int64, int64) (CourseReview, error)
	ReplaceGradeWeights(context.Context, int64, int64, []GradeWeight) ([]GradeWeight, error)
	ListGradeWeights(context.Context, int64, int64) ([]GradeWeight, error)
	ListCourseGradeSources(context.Context, int64, int64) ([]CourseGradeSource, error)
	ListGradeSourceScores(context.Context, int64, int64, int16) ([]GradeSourceScore, error)
	UpsertCourseExperimentSource(context.Context, contracts.ExperimentCourseSourceChangedEvent) error
	UpsertCourseExperimentScore(context.Context, contracts.ExperimentScoredEvent, int64) error
	GetCourseExperimentScoreRevision(context.Context, int64, int64) (int64, error)
	DeleteCourseExperimentScoresBeforeRevision(context.Context, int64, int64, int64) error
	UpsertCourseGrade(context.Context, CourseGrade) (CourseGrade, error)
	GetCourseGrade(context.Context, int64, int64, int64) (CourseGrade, error)
	ListCourseGrades(context.Context, int64, int64, int32, int32) ([]CourseGrade, error)
	CountCourseGrades(context.Context, int64, int64) (int64, error)
	ListStudentGrades(context.Context, int64, int64, string, int, int) ([]CourseGrade, int64, error)
	OverrideCourseGrade(context.Context, int64, int64, int64, float64) (CourseGrade, error)
	EnsureCourseGradesWritable(context.Context, int64, int64) error
	SetCourseGradesLock(context.Context, int64, int64, bool, int64) error
	CreateCourseGradeExportRequest(context.Context, CourseGradeExportRequest) (CourseGradeExportRequest, error)
	ListDueCourseGradeExportRequests(context.Context, time.Time, int32) ([]CourseGradeExportRequest, error)
	SetCourseGradeExportRequestNextCheck(context.Context, int64, int64, time.Time) (CourseGradeExportRequest, error)
	DeleteCourseGradeExportRequest(context.Context, int64, int64) error
	CreateTeachingGradeEventOutbox(context.Context, int64, int64, int64, int64, string, time.Time) (TeachingGradeEventOutbox, error)
	ClaimPendingTeachingGradeEventOutbox(context.Context, int32, time.Time, string, time.Time) ([]TeachingGradeEventOutbox, error)
	MarkTeachingGradeEventOutboxPublished(context.Context, int64, int64, string) (TeachingGradeEventOutbox, error)
	MarkTeachingGradeEventOutboxFailed(context.Context, int64, int64, string, string) (TeachingGradeEventOutbox, error)
	Stats(context.Context, int64) (contractsStats, error)
}

// contractsStats 是 repo 返回给 service 的租户级教学统计投影。
type contractsStats struct {
	CourseCount         int64
	ActiveCourseCount   int64
	LearningDurationSec int64
}

// SubmissionListQuery 描述作业提交列表的过滤与分页字段。
// StudentID 传 0 回全部学生提交(授课教师批改视角),传具体学生只回其本人提交;
// Status 传 0 表示不按批改状态过滤。
type SubmissionListQuery struct {
	TenantID     int64
	AssignmentID int64
	StudentID    int64
	Status       int16
	IsLate       int16
	Page         int
	Size         int
}

type store struct{ database *db.DB }
type txStore struct{ q *sqlcgen.Queries }

// NewStore 创建 teaching 模块持久化入口,仅装配层应调用。
func NewStore(database *db.DB) Store { return &store{database: database} }

// TenantTx 在当前租户事务中执行 M6 自有表读写。
func (s *store) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("teaching store 未初始化")
	}
	return s.database.WithTenantTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

// TenantReadTx 由M6仓储执行自己的只读查询,不暴露底层事务给调用模块。
func (s *store) TenantReadTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("teaching store 未初始化")
	}
	return s.database.WithTenantReadTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

func (s *store) FindCourseForUpdateInCallerTx(ctx context.Context, tenantID, courseID int64) (Course, bool, error) {
	if s == nil || s.database == nil {
		return Course{}, false, fmt.Errorf("teaching store 未初始化")
	}
	var course Course
	joined, err := s.database.WithTenantTxIfPresent(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		course, err = (&txStore{q: sqlcgen.New(tx)}).GetCourseForUpdate(ctx, tenantID, courseID)
		return err
	})
	if db.IsNoRows(err) {
		return Course{}, false, nil
	}
	if err == nil && !joined {
		return Course{}, false, fmt.Errorf("锁定课程需要调用方的同租户事务")
	}
	return course, err == nil, err
}

// PrivilegedTx 不向其他模块提供特权事务；克隆结果另由目标租户事务保存。
func (s *store) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("teaching store 未初始化")
	}
	return s.database.WithPrivilegedModuleTx(ctx, "teaching", func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}
