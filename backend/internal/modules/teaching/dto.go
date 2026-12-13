// teaching dto 文件定义 M6 HTTP 请求与响应结构。
package teaching

import (
	"chaimir/internal/platform/ids"
)

// CourseCoverUploadRequest 描述 API 层已读取并校验大小后的封面文件。
type CourseCoverUploadRequest struct {
	FileName    string
	ContentType string
	Content     []byte
}

// CourseCoverUploadDTO 是封面上传后的受控对象引用。
type CourseCoverUploadDTO struct {
	ObjectRef string `json:"object_ref"`
	FileName  string `json:"file_name"`
	Size      int64  `json:"size"`
}

// CourseCoverAccessDTO 是封面的短时投放授权响应。
type CourseCoverAccessDTO struct {
	Token     string `json:"token"`
	Mode      string `json:"mode"`
	ExpiresAt string `json:"expires_at"`
}

// LessonMaterialAccessDTO 是课时材料的短时投放授权响应。
type LessonMaterialAccessDTO struct {
	Token       string `json:"token"`
	Mode        string `json:"mode"`
	FileName    string `json:"file_name"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
	ExpiresAt   string `json:"expires_at"`
}

// LessonMaterialUploadRequest 描述 API 层已读取并校验大小后的课时材料。
type LessonMaterialUploadRequest struct {
	FileName    string
	ContentType string
	Content     []byte
}

// DraftSaveDTO 是服务端草稿保存成功后的固定响应。
type DraftSaveDTO struct {
	UpdatedAt string `json:"updated_at"`
}

// CourseScheduleSlot 是随课程整体编辑和克隆的每周上课时段。
type CourseScheduleSlot struct {
	Weekday int16  `json:"weekday"`
	Period  string `json:"period"`
	Room    string `json:"room,omitempty"`
}

type CourseDTO struct {
	ID          ids.ID               `json:"id"`
	TenantID    ids.ID               `json:"tenant_id"`
	TeacherID   ids.ID               `json:"teacher_id"`
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Type        int16                `json:"type"`
	Difficulty  int16                `json:"difficulty"`
	CoverRef    string               `json:"cover_ref,omitempty"`
	SemesterID  ids.ID               `json:"semester_id"`
	Semester    string               `json:"semester"`
	Credits     float64              `json:"credits"`
	Schedule    []CourseScheduleSlot `json:"schedule"`
	StartAt     string               `json:"start_at"`
	EndAt       string               `json:"end_at"`
	InviteCode  string               `json:"invite_code,omitempty"`
	Status      int16                `json:"status"`
	Visibility  int16                `json:"visibility"`
	CreatedAt   string               `json:"created_at"`
	UpdatedAt   string               `json:"updated_at"`
	// TeacherName 授课教师姓名;只在课程列表与课程大纲里给出,账号已注销读不到时为空串
	TeacherName string `json:"teacher_name,omitempty"`
	// MemberCount 选课人数;只在教师课程列表里给出
	MemberCount int64 `json:"member_count,omitempty"`
	// MyProgress 本人学习进度;只在学生课程列表里给出
	MyProgress *CourseProgressDTO `json:"my_progress,omitempty"`
}

// CourseProgressDTO 一门课的本人学习进度:有效课时数与已学完的课时数,与课程大纲同口径。
type CourseProgressDTO struct {
	LessonCount    int64 `json:"lesson_count"`
	CompletedCount int64 `json:"completed_count"`
}

// SharedCourseDTO仅公开跨租户克隆前的课程目录元数据。
type SharedCourseDTO struct {
	ID          ids.ID  `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Type        int16   `json:"type"`
	Difficulty  int16   `json:"difficulty"`
	Semester    string  `json:"semester"`
	Credits     float64 `json:"credits"`
	UpdatedAt   string  `json:"updated_at"`
	// ChapterCount 章节数,供目录预览写「共 n 章」;只给数量,不给章节内容
	ChapterCount int64 `json:"chapter_count"`
}

type CourseRequest struct {
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Type        int16                `json:"type"`
	Difficulty  int16                `json:"difficulty"`
	CoverRef    string               `json:"cover_ref"`
	SemesterID  ids.ID               `json:"semester_id"`
	Credits     *float64             `json:"credits"`
	Schedule    []CourseScheduleSlot `json:"schedule"`
	StartAt     string               `json:"start_at"`
	EndAt       string               `json:"end_at"`
}

type CloneCourseRequest struct {
	Name       string `json:"name"`
	SemesterID ids.ID `json:"semester_id"`
}

type ChapterRequest struct {
	Title string `json:"title"`
	Sort  int32  `json:"sort"`
}

type ChapterDTO struct {
	ID       ids.ID `json:"id"`
	CourseID ids.ID `json:"course_id"`
	Title    string `json:"title"`
	Sort     int32  `json:"sort"`
}

type LessonRequest struct {
	Title       string                  `json:"title"`
	ContentType int16                   `json:"content_type"`
	ContentRef  LessonContentRefRequest `json:"content_ref"`
	Sort        int32                   `json:"sort"`
}

// LessonContentRefRequest 是教师按课时形态提交的公开内容引用。
// 视频和附件的对象引用只能由独立上传接口写入,客户端请求中没有对象存储字段。
type LessonContentRefRequest struct {
	Markdown     string `json:"markdown,omitempty"`
	ExperimentID ids.ID `json:"experiment_id,omitempty"`
	PackageCode  string `json:"package_code,omitempty"`
	Version      string `json:"version,omitempty"`
}

type LessonDTO struct {
	ID          ids.ID              `json:"id"`
	ChapterID   ids.ID              `json:"chapter_id"`
	Title       string              `json:"title"`
	ContentType int16               `json:"content_type"`
	ContentRef  LessonContentRefDTO `json:"content_ref"`
	Sort        int32               `json:"sort"`
}

// LessonContentRefDTO 是课时读取时的固定内容引用结构,不暴露 object_ref。
type LessonContentRefDTO struct {
	FileName     string `json:"file_name,omitempty"`
	Size         int64  `json:"size,omitempty"`
	ContentType  string `json:"content_type,omitempty"`
	Markdown     string `json:"markdown,omitempty"`
	ExperimentID ids.ID `json:"experiment_id,omitempty"`
	PackageCode  string `json:"package_code,omitempty"`
	Version      string `json:"version,omitempty"`
}

type OutlineDTO struct {
	Course   CourseDTO     `json:"course"`
	Chapters []ChapterDTO  `json:"chapters"`
	Lessons  []LessonDTO   `json:"lessons"`
	Progress []ProgressDTO `json:"progress"`
}

type JoinCourseRequest struct {
	InviteCode string `json:"invite_code"`
}

// BatchMembersRequest 是按班级批量添加课程成员的请求。
// 与 M6 需求 C1「教师按班级批量添加」一致:教师手上有的是班级,学生编号是内部标识,
// 由服务端经 M1 契约解析该班在校学生,不让客户端先拉一份账号目录再回传编号数组。
type BatchMembersRequest struct {
	ClassID ids.ID `json:"class_id"`
}

type MemberDTO struct {
	CourseID    ids.ID `json:"course_id"`
	StudentID   ids.ID `json:"student_id"`
	StudentName string `json:"student_name"`
	StudentNo   string `json:"student_no,omitempty"`
	JoinMode    int16  `json:"join_mode"`
	JoinedAt    string `json:"joined_at"`
}

type AssignmentLatePenalty struct {
	Points  *float64 `json:"points,omitempty"`
	Percent *float64 `json:"percent,omitempty"`
}

type AssignmentRequest struct {
	Title       string                `json:"title"`
	ChapterID   ids.ID                `json:"chapter_id"`
	DueAt       string                `json:"due_at"`
	MaxAttempts int32                 `json:"max_attempts"`
	LatePolicy  int16                 `json:"late_policy"`
	LatePenalty AssignmentLatePenalty `json:"late_penalty"`
	Items       []AssignmentItemInput `json:"items"`
}

type AssignmentItemInput struct {
	ItemCode    string `json:"item_code"`
	ItemVersion string `json:"item_version"`
	Score       int32  `json:"score"`
	Seq         int32  `json:"seq"`
}

type AssignmentDTO struct {
	ID          ids.ID                `json:"id"`
	CourseID    ids.ID                `json:"course_id"`
	Title       string                `json:"title"`
	ChapterID   ids.ID                `json:"chapter_id,omitempty"`
	DueAt       string                `json:"due_at"`
	MaxAttempts int32                 `json:"max_attempts"`
	LatePolicy  int16                 `json:"late_policy"`
	LatePenalty AssignmentLatePenalty `json:"late_penalty"`
	Status      int16                 `json:"status"`
	CreatedAt   string                `json:"created_at"`
	// SubmissionStats 全班提交统计;只在授课教师读取作业清单时给出
	SubmissionStats *AssignmentSubmissionStatsDTO `json:"submission_stats,omitempty"`
	// MySubmission 本人提交情况;只在课程成员读取作业清单时给出
	MySubmission *MyAssignmentSubmissionDTO `json:"my_submission,omitempty"`
}

// AssignmentSubmissionStatsDTO 一份作业的全班提交统计,按学生去重:
// SubmittedCount 交过的人数,PendingCount 最近一次提交在等老师评分的人数(与批改中心「待批改」同口径)。
type AssignmentSubmissionStatsDTO struct {
	SubmittedCount int64 `json:"submitted_count"`
	PendingCount   int64 `json:"pending_count"`
}

// MyAssignmentSubmissionDTO 本人在一份作业上的提交情况:已用次数与最近一次提交的状态(还没交为 0)。
type MyAssignmentSubmissionDTO struct {
	Attempts     int64 `json:"attempts"`
	LatestStatus int16 `json:"latest_status"`
}

type AssignmentItemDTO struct {
	ItemCode    string         `json:"item_code"`
	ItemVersion string         `json:"item_version"`
	Score       int32          `json:"score"`
	Seq         int32          `json:"seq"`
	Title       string         `json:"title,omitempty"`
	Type        int16          `json:"type,omitempty"`
	Difficulty  int16          `json:"difficulty,omitempty"`
	Body        map[string]any `json:"body,omitempty"`
}

type AssignmentDetailDTO struct {
	Assignment AssignmentDTO       `json:"assignment"`
	Items      []AssignmentItemDTO `json:"items"`
}

type DraftRequest struct {
	Content map[string]any `json:"content"`
}

type DraftDTO struct {
	AssignmentID ids.ID         `json:"assignment_id"`
	StudentID    ids.ID         `json:"student_id"`
	Content      map[string]any `json:"content"`
	UpdatedAt    string         `json:"updated_at"`
	Exists       bool           `json:"exists"`
}

type SubmitAssignmentRequest struct {
	Answers map[string]any `json:"answers"`
}

type GradeSubmissionRequest struct {
	Score   *int32 `json:"score"`
	Comment string `json:"comment"`
}

type SubmissionDTO struct {
	ID             ids.ID         `json:"id"`
	AssignmentID   ids.ID         `json:"assignment_id"`
	StudentID      ids.ID         `json:"student_id"`
	AttemptNo      int32          `json:"attempt_no"`
	Content        map[string]any `json:"content"`
	ManualMaxScore int32          `json:"manual_max_score"`
	AutoScore      *int32         `json:"auto_score,omitempty"`
	ManualScore    *int32         `json:"manual_score,omitempty"`
	FinalScore     *int32         `json:"final_score,omitempty"`
	Comment        string         `json:"comment,omitempty"`
	IsLate         bool           `json:"is_late"`
	Status         int16          `json:"status"`
	SubmittedAt    string         `json:"submitted_at"`
}

type ProgressRequest struct {
	Status      int16 `json:"status"`
	VideoPos    int32 `json:"video_pos"`
	DurationSec int32 `json:"duration_sec"`
}

type ProgressDTO struct {
	LessonID    ids.ID `json:"lesson_id"`
	StudentID   ids.ID `json:"student_id"`
	Status      int16  `json:"status"`
	VideoPos    int32  `json:"video_pos"`
	DurationSec int32  `json:"duration_sec"`
	UpdatedAt   string `json:"updated_at"`
}

type ProgressStatsDTO struct {
	CourseID            ids.ID `json:"course_id"`
	MemberCount         int64  `json:"member_count"`
	LessonCount         int64  `json:"lesson_count"`
	CompletedCount      int64  `json:"completed_count"`
	LearningDurationSec int64  `json:"learning_duration_sec"`
}

type PostRequest struct {
	ParentID ids.ID `json:"parent_id"`
	Content  string `json:"content"`
}

// PinRequest 对讨论和公告要求显式目标状态,指针保留false与缺失的区别。
type PinRequest struct {
	IsPinned *bool `json:"is_pinned" binding:"required"`
}

type PostDTO struct {
	ID            ids.ID  `json:"id"`
	CourseID      ids.ID  `json:"course_id"`
	ParentID      ids.ID  `json:"parent_id,omitempty"`
	ParentContent *string `json:"parent_content,omitempty"`
	AuthorID      ids.ID  `json:"author_id"`
	Content       string  `json:"content"`
	IsPinned      bool    `json:"is_pinned"`
	LikeCount     int32   `json:"like_count"`
	CreatedAt     string  `json:"created_at"`
}

type AnnouncementRequest struct {
	Title    string `json:"title"`
	Content  string `json:"content"`
	IsPinned bool   `json:"is_pinned"`
}

type AnnouncementDTO struct {
	ID        ids.ID `json:"id"`
	CourseID  ids.ID `json:"course_id"`
	Title     string `json:"title"`
	Content   string `json:"content"`
	IsPinned  bool   `json:"is_pinned"`
	CreatedAt string `json:"created_at"`
}

type ReviewRequest struct {
	Rating  int16  `json:"rating"`
	Comment string `json:"comment"`
}

// MyCourseReviewDTO明确区分尚未评价和评价读取失败。
type MyCourseReviewDTO struct {
	Review *ReviewDTO `json:"review"`
}

type ReviewDTO struct {
	CourseID  ids.ID `json:"course_id"`
	StudentID ids.ID `json:"student_id"`
	Rating    int16  `json:"rating"`
	Comment   string `json:"comment"`
	CreatedAt string `json:"created_at"`
}

type GradeWeightRequest struct {
	Items []GradeWeightInput `json:"items"`
}

type GradeWeightInput struct {
	SourceType int16   `json:"source_type"`
	SourceRef  string  `json:"source_ref"`
	Weight     float64 `json:"weight"`
}

type GradeWeightDTO struct {
	SourceType int16   `json:"source_type"`
	SourceRef  string  `json:"source_ref"`
	Weight     float64 `json:"weight"`
}

type OverrideGradeRequest struct {
	Total float64 `json:"total"`
}

type GradeDTO struct {
	CourseID      ids.ID  `json:"course_id"`
	StudentID     ids.ID  `json:"student_id"`
	AutoTotal     float64 `json:"auto_total"`
	OverrideTotal float64 `json:"override_total,omitempty"`
	FinalTotal    float64 `json:"final_total"`
	IsOverridden  bool    `json:"is_overridden"`
	IsLocked      bool    `json:"is_locked"`
	Credits       float64 `json:"credits"`
	UpdatedAt     string  `json:"updated_at"`
}
