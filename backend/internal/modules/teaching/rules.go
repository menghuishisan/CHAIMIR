// teaching rules 文件集中实现 M6 输入校验和状态规则。
package teaching

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/jsonvalue"
)

// validateCourseRequest 校验课程创建和编辑输入。
func validateCourseRequest(req CourseRequest) (CourseRequest, time.Time, time.Time, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.Description = strings.TrimSpace(req.Description)
	req.CoverRef = strings.TrimSpace(req.CoverRef)
	req.StartAt = strings.TrimSpace(req.StartAt)
	req.EndAt = strings.TrimSpace(req.EndAt)
	startAt, startErr := timex.ParseRFC3339(req.StartAt)
	endAt, endErr := timex.ParseRFC3339(req.EndAt)
	if req.Name == "" || req.SemesterID <= 0 || !validCourseType(req.Type) || !validDifficulty(req.Difficulty) || req.Credits == nil || math.IsNaN(*req.Credits) || math.IsInf(*req.Credits, 0) || *req.Credits < 0 || *req.Credits > 99 {
		return CourseRequest{}, time.Time{}, time.Time{}, apperr.ErrTeachingCourseInvalid
	}
	if startErr != nil || endErr != nil || !endAt.After(startAt) {
		return CourseRequest{}, time.Time{}, time.Time{}, apperr.ErrTeachingCourseInvalid
	}
	if req.Schedule == nil {
		req.Schedule = []CourseScheduleSlot{}
	}
	for i := range req.Schedule {
		slot := &req.Schedule[i]
		slot.Period = strings.TrimSpace(slot.Period)
		slot.Room = strings.TrimSpace(slot.Room)
		if slot.Weekday < 1 || slot.Weekday > 7 || slot.Period == "" || utf8.RuneCountInString(slot.Period) > 64 || utf8.RuneCountInString(slot.Room) > 128 {
			return CourseRequest{}, time.Time{}, time.Time{}, apperr.ErrTeachingCourseInvalid
		}
	}
	return req, startAt, endAt, nil
}

func (slot *CourseScheduleSlot) UnmarshalJSON(data []byte) error {
	var fields *struct {
		Weekday *int16          `json:"weekday"`
		Period  *string         `json:"period"`
		Room    json.RawMessage `json:"room"`
	}
	if err := jsonvalue.DecodeKnownFields(data, &fields); err != nil {
		return apperr.ErrTeachingCourseInvalid.WithCause(err)
	}
	if fields == nil || fields.Weekday == nil || fields.Period == nil {
		return apperr.ErrTeachingCourseInvalid
	}
	value := CourseScheduleSlot{Weekday: *fields.Weekday, Period: *fields.Period}
	if len(fields.Room) > 0 {
		var room *string
		if err := jsonvalue.DecodeKnownFields(fields.Room, &room); err != nil {
			return apperr.ErrTeachingCourseInvalid.WithCause(err)
		}
		if room == nil {
			return apperr.ErrTeachingCourseInvalid
		}
		value.Room = *room
	}
	*slot = value
	return nil
}

// validateChapterRequest 校验章节输入。
func validateChapterRequest(req ChapterRequest) (ChapterRequest, error) {
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || req.Sort < 0 {
		return ChapterRequest{}, apperr.ErrTeachingChapterInvalid
	}
	return req, nil
}

// validateLessonRequest 校验课时输入。
//
// 正文不做 HTML 实体转义:全站唯一的消费者是 React 文本节点(前端零
// dangerouslySetInnerHTML,后端不产 HTML),转义反而会把学生看到的 `a < b` 变成
// `a &lt; b` —— 区块链课程的正文与讨论必然出现代码片段与比较符号,这是可见缺陷而非防护。
// XSS 防护由渲染层的文本节点语义 + 前端 CSP 承担(M6 安全设计 §6)。
func validateLessonRequest(req LessonRequest) (LessonRequest, error) {
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || req.Sort < 0 || !validLessonContentType(req.ContentType) {
		return LessonRequest{}, apperr.ErrTeachingLessonInvalid
	}
	req.ContentRef.Markdown = strings.TrimSpace(req.ContentRef.Markdown)
	req.ContentRef.PackageCode = strings.TrimSpace(req.ContentRef.PackageCode)
	req.ContentRef.Version = strings.TrimSpace(req.ContentRef.Version)
	switch req.ContentType {
	case LessonContentVideo, LessonContentAttachment:
		req.ContentRef = LessonContentRefRequest{}
	case LessonContentMarkdown:
		req.ContentRef.ExperimentID = 0
		req.ContentRef.PackageCode = ""
		req.ContentRef.Version = ""
	case LessonContentExperiment:
		req.ContentRef.Markdown = ""
		req.ContentRef.PackageCode = ""
		req.ContentRef.Version = ""
	case LessonContentSimulation:
		req.ContentRef.Markdown = ""
		req.ContentRef.ExperimentID = 0
	}
	return req, nil
}

// lessonContentRefMap 把已校验的公开课时引用转换为内部 JSONB 固定形状。
func lessonContentRefMap(contentType int16, ref LessonContentRefRequest) map[string]any {
	switch contentType {
	case LessonContentMarkdown:
		return map[string]any{"markdown": ref.Markdown}
	case LessonContentExperiment:
		if ref.ExperimentID <= 0 {
			return map[string]any{}
		}
		return map[string]any{"experiment_id": ref.ExperimentID.String()}
	case LessonContentSimulation:
		return map[string]any{"package_code": ref.PackageCode, "version": ref.Version}
	default:
		return map[string]any{}
	}
}

// validateAssignmentRequest 校验作业输入。
func validateAssignmentRequest(req AssignmentRequest) (AssignmentRequest, time.Time, error) {
	req.Title = strings.TrimSpace(req.Title)
	due, err := timex.ParseRFC3339(req.DueAt)
	if err != nil || req.Title == "" || req.MaxAttempts <= 0 || !validLatePolicy(req.LatePolicy) || len(req.Items) == 0 {
		return AssignmentRequest{}, time.Time{}, apperr.ErrTeachingAssignmentInvalid
	}
	if req.LatePolicy == LatePolicyPenalize && !validLatePenaltyRule(req.LatePenalty) {
		return AssignmentRequest{}, time.Time{}, apperr.ErrTeachingAssignmentInvalid
	}
	if req.LatePolicy != LatePolicyPenalize && (req.LatePenalty.Points != nil || req.LatePenalty.Percent != nil) {
		return AssignmentRequest{}, time.Time{}, apperr.ErrTeachingAssignmentInvalid
	}
	var totalScore int64
	for i := range req.Items {
		req.Items[i].ItemCode = strings.TrimSpace(req.Items[i].ItemCode)
		req.Items[i].ItemVersion = strings.TrimSpace(req.Items[i].ItemVersion)
		if req.Items[i].ItemCode == "" || req.Items[i].ItemVersion == "" || req.Items[i].Score <= 0 || req.Items[i].Seq <= 0 {
			return AssignmentRequest{}, time.Time{}, apperr.ErrTeachingAssignmentInvalid
		}
		// 先用宽整数检查总分,避免后续自动分和人工分相加时回绕。
		totalScore += int64(req.Items[i].Score)
		if totalScore > math.MaxInt32 {
			return AssignmentRequest{}, time.Time{}, apperr.ErrTeachingAssignmentInvalid
		}
	}
	return req, due, nil
}

// validateDraftRequest 校验草稿输入。
func validateDraftRequest(req DraftRequest) (DraftRequest, error) {
	if req.Content == nil {
		return DraftRequest{}, apperr.ErrTeachingDraftInvalid
	}
	return req, nil
}

// validateSubmissionRequest 校验正式提交输入。
func validateSubmissionRequest(req SubmitAssignmentRequest) (SubmitAssignmentRequest, error) {
	if req.Answers == nil {
		return SubmitAssignmentRequest{}, apperr.ErrTeachingSubmissionInvalid
	}
	return req, nil
}

// validateTheoryStudentAnswer 使用锁定题面的唯一定义校验作答,保留未填完的空格。
func validateTheoryStudentAnswer(answer any, body map[string]any) bool {
	definition, err := contracts.DecodeTheoryFace(body)
	if err != nil {
		return false
	}
	_, err = definition.StudentAnswer(answer)
	return err == nil
}

// validateGradeRequest 校验教师批改输入。
func validateGradeRequest(req GradeSubmissionRequest) (GradeSubmissionRequest, error) {
	req.Comment = strings.TrimSpace(req.Comment)
	if req.Score == nil || *req.Score < 0 {
		return GradeSubmissionRequest{}, apperr.ErrTeachingSubmissionInvalid
	}
	return req, nil
}

// validateProgressRequest 校验学习进度输入。
func validateProgressRequest(req ProgressRequest) (ProgressRequest, error) {
	if req.Status < ProgressNotStarted || req.Status > ProgressDone || req.VideoPos < 0 || req.DurationSec < 0 {
		return ProgressRequest{}, apperr.ErrTeachingProgressInvalid
	}
	return req, nil
}

// validatePostRequest 校验讨论输入。正文原样存(不做 HTML 转义,理由见 validateLessonRequest)。
func validatePostRequest(req PostRequest) (PostRequest, error) {
	req.Content = strings.TrimSpace(req.Content)
	if req.Content == "" || req.ParentID < 0 {
		return PostRequest{}, apperr.ErrTeachingDiscussionInvalid
	}
	return req, nil
}

// validateAnnouncementRequest 校验公告输入。
func validateAnnouncementRequest(req AnnouncementRequest) (AnnouncementRequest, error) {
	req.Title = strings.TrimSpace(req.Title)
	req.Content = strings.TrimSpace(req.Content)
	if req.Title == "" || req.Content == "" {
		return AnnouncementRequest{}, apperr.ErrTeachingDiscussionInvalid
	}
	return req, nil
}

// validateReviewRequest 校验课程评价输入。
func validateReviewRequest(req ReviewRequest) (ReviewRequest, error) {
	req.Comment = strings.TrimSpace(req.Comment)
	if req.Rating < 1 || req.Rating > 5 {
		return ReviewRequest{}, apperr.ErrTeachingDiscussionInvalid
	}
	return req, nil
}

// validateGradeWeightRequest 校验成绩权重和来源。
func validateGradeWeightRequest(req GradeWeightRequest) (GradeWeightRequest, error) {
	if len(req.Items) == 0 {
		return GradeWeightRequest{}, apperr.ErrTeachingGradeWeightInvalid
	}
	total := int64(0)
	seen := map[string]struct{}{}
	for i := range req.Items {
		req.Items[i].SourceRef = strings.TrimSpace(req.Items[i].SourceRef)
		if !validGradeSource(req.Items[i].SourceType) || req.Items[i].SourceRef == "" || math.IsNaN(req.Items[i].Weight) || math.IsInf(req.Items[i].Weight, 0) || req.Items[i].Weight <= 0 || req.Items[i].Weight > 100 {
			return GradeWeightRequest{}, apperr.ErrTeachingGradeWeightInvalid
		}
		// 三类来源都绑定真实对象，不猜测旧自由名称。
		if _, ok := ids.Parse(req.Items[i].SourceRef); !ok {
			return GradeWeightRequest{}, apperr.ErrTeachingGradeWeightInvalid
		}
		key := gradeSourceKey(req.Items[i].SourceType, req.Items[i].SourceRef)
		if _, ok := seen[key]; ok {
			return GradeWeightRequest{}, apperr.ErrTeachingGradeWeightInvalid
		}
		seen[key] = struct{}{}
		cents := math.Round(req.Items[i].Weight * 100)
		if math.Abs(req.Items[i].Weight*100-cents) > 0.000001 {
			return GradeWeightRequest{}, apperr.ErrTeachingGradeWeightInvalid
		}
		total += int64(cents)
	}
	if total != 10000 {
		return GradeWeightRequest{}, apperr.ErrTeachingGradeWeightInvalid
	}
	return req, nil
}

// validateGradeOverrideRequest 校验手动调分输入。
func validateGradeOverrideRequest(req OverrideGradeRequest) (OverrideGradeRequest, error) {
	if req.Total < 0 || req.Total > 100 {
		return OverrideGradeRequest{}, apperr.ErrTeachingGradeInvalid
	}
	return req, nil
}

// ensureTeacherOwned 校验教师是否为课程负责人。
func ensureTeacherOwned(course Course, accountID int64) error {
	if course.TeacherID != accountID {
		return apperr.ErrTeachingCourseForbidden
	}
	return nil
}

// ensureChapterInCourse 校验路径中的课程与章节属于同一棵课程目录。
func ensureChapterInCourse(chapter Chapter, courseID int64) error {
	if chapter.CourseID != courseID {
		return apperr.ErrTeachingChapterInvalid
	}
	return nil
}

// ensureLessonInChapter 校验路径中的章节与课时属于同一棵课程目录。
func ensureLessonInChapter(lesson Lesson, chapterID int64) error {
	if lesson.ChapterID != chapterID {
		return apperr.ErrTeachingLessonInvalid
	}
	return nil
}

// ensureCourseJoinable 校验课程是否允许学生加入。
func ensureCourseJoinable(course Course) error {
	if course.Status != CourseStatusPublished && course.Status != CourseStatusRunning {
		return apperr.ErrTeachingInviteInvalid
	}
	return nil
}

// ensureCanPublishCourse 校验课程发布前置条件。
func ensureCanPublishCourse(course Course, lessonCount int64) error {
	if course.Status != CourseStatusDraft || lessonCount <= 0 {
		return apperr.ErrTeachingCourseStateInvalid
	}
	return nil
}

func requireCourseExperimentOpen(course Course, now time.Time) error {
	if (course.Status != CourseStatusPublished && course.Status != CourseStatusRunning) ||
		(!course.EndAt.IsZero() && !now.Before(course.EndAt)) {
		return apperr.ErrTeachingCourseStateInvalid
	}
	return nil
}

// ensureCanEndCourse 校验课程结束前置状态。
func ensureCanEndCourse(course Course) error {
	if course.Status != CourseStatusPublished && course.Status != CourseStatusRunning {
		return apperr.ErrTeachingCourseStateInvalid
	}
	return nil
}

// ensureCanArchiveCourse 校验课程归档前置状态。
func ensureCanArchiveCourse(course Course) error {
	if course.Status != CourseStatusEnded {
		return apperr.ErrTeachingCourseStateInvalid
	}
	return nil
}

// ensureCanManageMembers 校验成员管理课程状态。
func ensureCanManageMembers(course Course) error {
	if course.Status != CourseStatusPublished && course.Status != CourseStatusRunning {
		return apperr.ErrTeachingCourseStateInvalid
	}
	return nil
}

// applyLatePolicy 计算迟交状态与初始分。
func applyLatePolicy(assignment Assignment, now time.Time) (bool, error) {
	if now.After(assignment.DueAt) {
		if assignment.LatePolicy == LatePolicyReject {
			return true, apperr.ErrTeachingLateSubmissionRejected
		}
		return true, nil
	}
	return false, nil
}

func validLatePenaltyRule(rule AssignmentLatePenalty) bool {
	if (rule.Points == nil) == (rule.Percent == nil) {
		return false
	}
	value, maximum := rule.Percent, float64(100)
	if rule.Points != nil {
		value, maximum = rule.Points, math.MaxInt32
	}
	return !math.IsNaN(*value) && !math.IsInf(*value, 0) && *value >= 0 && *value <= maximum
}

// validCourseType 校验课程类型。
func validCourseType(value int16) bool {
	return value >= CourseTypeTheory && value <= CourseTypeProject
}

// validDifficulty 校验课程难度。
func validDifficulty(value int16) bool {
	return value >= DifficultyIntro && value <= DifficultyResearch
}

// validLessonContentType 校验课时内容形态。
func validLessonContentType(value int16) bool {
	return value >= LessonContentVideo && value <= LessonContentSimulation
}

// validLatePolicy 校验迟交策略。
func validLatePolicy(value int16) bool {
	return value >= LatePolicyReject && value <= LatePolicyNoPenalty
}

// validGradeSource 校验成绩来源类型。
func validGradeSource(value int16) bool {
	return value >= GradeSourceAssignment && value <= GradeSourceExam
}

func parseSubmissionItemSource(source string) (int64, int32, bool) {
	parts := strings.Split(source, ":")
	if len(parts) != 4 || parts[0] != "teaching" || parts[2] != "submission-item" || len(parts[1]) != 4 {
		return 0, 0, false
	}
	year, err := strconv.Atoi(parts[1])
	if err != nil || year < 1 || strconv.Itoa(year) != parts[1] {
		return 0, 0, false
	}
	pair := strings.Split(parts[3], "-")
	if len(pair) != 2 {
		return 0, 0, false
	}
	sub, ok := ids.Parse(pair[0])
	if !ok {
		return 0, 0, false
	}
	seqValue, err := strconv.ParseInt(pair[1], 10, 32)
	if err != nil || seqValue <= 0 || ids.Format(seqValue) != pair[1] {
		return 0, 0, false
	}
	return sub, int32(seqValue), true
}

func (penalty *AssignmentLatePenalty) UnmarshalJSON(data []byte) error {
	var fields *struct {
		Points  json.RawMessage `json:"points"`
		Percent json.RawMessage `json:"percent"`
	}
	if err := jsonvalue.DecodeKnownFields(data, &fields); err != nil {
		return apperr.ErrTeachingAssignmentInvalid.WithCause(err)
	}
	if fields == nil {
		return apperr.ErrTeachingAssignmentInvalid
	}
	var value AssignmentLatePenalty
	for _, field := range []struct {
		data   json.RawMessage
		target **float64
	}{{fields.Points, &value.Points}, {fields.Percent, &value.Percent}} {
		if len(field.data) == 0 {
			continue
		}
		if err := jsonvalue.DecodeKnownFields(field.data, field.target); err != nil {
			return apperr.ErrTeachingAssignmentInvalid.WithCause(err)
		}
		if *field.target == nil {
			return apperr.ErrTeachingAssignmentInvalid
		}
	}
	*penalty = value
	return nil
}
