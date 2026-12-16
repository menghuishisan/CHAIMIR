// teaching repo_assignment 文件封装作业、提交、草稿和判题 outbox 数据访问。
package teaching

import (
	"chaimir/internal/contracts"
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/teaching/internal/sqlcgen"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/pgtypex"
)

func (penalty AssignmentLatePenalty) storage() (pgtype.Int2, pgtype.Numeric, error) {
	if penalty.Points == nil && penalty.Percent == nil {
		return pgtype.Int2{}, pgtype.Numeric{}, nil
	}
	if !validLatePenaltyRule(penalty) {
		return pgtype.Int2{}, pgtype.Numeric{}, apperr.ErrTeachingAssignmentInvalid
	}
	kind, value := int16(2), penalty.Percent
	if penalty.Points != nil {
		kind, value = 1, penalty.Points
	}
	number, err := pgtypex.NumericFloat64(*value)
	return pgtype.Int2{Int16: kind, Valid: true}, number, err
}

func assignmentLatePenaltyFromStorage(kind pgtype.Int2, number pgtype.Numeric) (AssignmentLatePenalty, error) {
	if !kind.Valid && !number.Valid {
		return AssignmentLatePenalty{}, nil
	}
	if !kind.Valid || !number.Valid {
		return AssignmentLatePenalty{}, apperr.ErrTeachingAssignmentInvalid
	}
	value, err := pgtypex.NumericValue(number)
	if err != nil {
		return AssignmentLatePenalty{}, apperr.ErrTeachingAssignmentInvalid.WithCause(err)
	}
	switch kind.Int16 {
	case 1:
		return AssignmentLatePenalty{Points: &value}, nil
	case 2:
		return AssignmentLatePenalty{Percent: &value}, nil
	default:
		return AssignmentLatePenalty{}, apperr.ErrTeachingAssignmentInvalid
	}
}

// CreateAssignment 创建作业草稿。
func (s *txStore) CreateAssignment(ctx context.Context, assignment Assignment) (Assignment, error) {
	penaltyKind, penaltyValue, err := assignment.LatePenalty.storage()
	if err != nil {
		return Assignment{}, err
	}
	row, err := s.q.CreateAssignment(ctx, sqlcgen.CreateAssignmentParams{ID: assignment.ID, TenantID: assignment.TenantID, CourseID: assignment.CourseID, Title: assignment.Title, ChapterID: pgtypex.Int8(assignment.ChapterID), DueAt: pgtypex.Timestamptz(assignment.DueAt), MaxAttempts: assignment.MaxAttempts, LatePolicy: assignment.LatePolicy, LatePenaltyKind: penaltyKind, LatePenaltyValue: penaltyValue, Status: assignment.Status})
	if err != nil {
		return Assignment{}, err
	}
	return assignmentFromRow(row)
}

// GetAssignment 读取作业。
func (s *txStore) GetAssignment(ctx context.Context, tenantID, id int64) (Assignment, error) {
	row, err := s.q.GetAssignment(ctx, sqlcgen.GetAssignmentParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Assignment{}, err
	}
	return assignmentFromRow(row)
}

// ListAssignmentsByCourse 查询课程作业外壳。
// publishedOnly 为 true 只回已发布作业(学生视角),false 回全部含草稿(授课教师与课程克隆)。
func (s *txStore) ListAssignmentsByCourse(ctx context.Context, tenantID, courseID int64, publishedOnly bool, page, size int) ([]Assignment, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := s.q.ListAssignmentsByCourse(ctx, sqlcgen.ListAssignmentsByCourseParams{TenantID: tenantID, CourseID: courseID, PublishedOnly: publishedOnly, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountAssignmentsByCourse(ctx, sqlcgen.CountAssignmentsByCourseParams{TenantID: tenantID, CourseID: courseID, PublishedOnly: publishedOnly})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Assignment, 0, len(rows))
	for _, row := range rows {
		item, err := assignmentFromRow(row)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	return out, total, nil
}

// UpdateAssignment 更新草稿作业。
func (s *txStore) UpdateAssignment(ctx context.Context, assignment Assignment) (Assignment, error) {
	penaltyKind, penaltyValue, err := assignment.LatePenalty.storage()
	if err != nil {
		return Assignment{}, err
	}
	row, err := s.q.UpdateAssignment(ctx, sqlcgen.UpdateAssignmentParams{TenantID: assignment.TenantID, ID: assignment.ID, Title: assignment.Title, ChapterID: pgtypex.Int8(assignment.ChapterID), DueAt: pgtypex.Timestamptz(assignment.DueAt), MaxAttempts: assignment.MaxAttempts, LatePolicy: assignment.LatePolicy, LatePenaltyKind: penaltyKind, LatePenaltyValue: penaltyValue})
	if err != nil {
		return Assignment{}, err
	}
	return assignmentFromRow(row)
}

// PublishAssignment 发布作业。
func (s *txStore) PublishAssignment(ctx context.Context, tenantID, id int64) (Assignment, error) {
	row, err := s.q.PublishAssignment(ctx, sqlcgen.PublishAssignmentParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Assignment{}, err
	}
	return assignmentFromRow(row)
}

// ReplaceAssignmentItems 覆盖作业题目引用。
func (s *txStore) ReplaceAssignmentItems(ctx context.Context, tenantID, assignmentID int64, items []AssignmentItem) ([]AssignmentItem, error) {
	refs := make([]contracts.ContentItemRef, 0, len(items))
	for _, item := range items {
		refs = append(refs, contracts.ContentItemRef{ItemCode: item.ItemCode, ItemVersion: item.ItemVersion})
	}
	ids, err := s.references.ResolveContentReferences(ctx, tenantID, refs)
	if err != nil {
		return nil, err
	}

	if err := s.q.DeleteAssignmentItems(ctx, sqlcgen.DeleteAssignmentItemsParams{TenantID: tenantID, AssignmentID: assignmentID}); err != nil {
		return nil, err
	}
	out := make([]AssignmentItem, 0, len(items))
	for _, item := range items {
		row, err := s.q.CreateAssignmentItem(ctx, sqlcgen.CreateAssignmentItemParams{TenantID: tenantID, AssignmentID: assignmentID, ItemID: ids[contracts.ContentItemRef{ItemCode: item.ItemCode, ItemVersion: item.ItemVersion}], Score: item.Score, Seq: item.Seq})
		if err != nil {
			return nil, err
		}
		loaded := assignmentItemFromRow(row)
		loaded.ItemCode, loaded.ItemVersion = item.ItemCode, item.ItemVersion
		out = append(out, loaded)
	}
	return out, nil
}

// ListAssignmentItems 查询作业题目引用。
func (s *txStore) ListAssignmentItems(ctx context.Context, tenantID, assignmentID int64) ([]AssignmentItem, error) {
	rows, err := s.q.ListAssignmentItems(ctx, sqlcgen.ListAssignmentItemsParams{TenantID: tenantID, AssignmentID: assignmentID})
	if err != nil {
		return nil, err
	}
	out := make([]AssignmentItem, 0, len(rows))
	for _, row := range rows {
		out = append(out, assignmentItemFromRow(row))
	}

	ids := make([]int64, 0, len(out))
	for _, item := range out {
		ids = append(ids, item.ItemID)
	}
	refs, err := s.references.ReadContentReferences(ctx, tenantID, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		ref := refs[out[i].ItemID]
		out[i].ItemCode, out[i].ItemVersion = ref.ItemCode, ref.ItemVersion
	}
	return out, nil
}

// CountStudentAttempts 统计学生作业提交次数。
func (s *txStore) CountStudentAttempts(ctx context.Context, tenantID, assignmentID, studentID int64) (int64, error) {
	return s.q.CountStudentAttempts(ctx, sqlcgen.CountStudentAttemptsParams{TenantID: tenantID, AssignmentID: assignmentID, StudentID: studentID})
}

// CountSubmittersByAssignments 按作业编号一次聚合已交人数与待批改人数(按学生去重,看最近一次提交)。
func (s *txStore) CountSubmittersByAssignments(ctx context.Context, tenantID int64, assignmentIDs []int64) (map[int64]AssignmentSubmissionStatsDTO, error) {
	rows, err := s.q.CountSubmittersByAssignments(ctx, sqlcgen.CountSubmittersByAssignmentsParams{TenantID: tenantID, AssignmentIds: assignmentIDs})
	if err != nil {
		return nil, err
	}
	out := make(map[int64]AssignmentSubmissionStatsDTO, len(rows))
	for _, row := range rows {
		out[row.AssignmentID] = AssignmentSubmissionStatsDTO{SubmittedCount: row.SubmittedCount, PendingCount: row.PendingCount}
	}
	return out, nil
}

// SummarizeStudentSubmissionsByAssignments 按作业编号一次聚合本人已用次数与最近一次提交的状态;没交过的作业不出现在结果里。
func (s *txStore) SummarizeStudentSubmissionsByAssignments(ctx context.Context, tenantID, studentID int64, assignmentIDs []int64) (map[int64]MyAssignmentSubmissionDTO, error) {
	rows, err := s.q.SummarizeStudentSubmissionsByAssignments(ctx, sqlcgen.SummarizeStudentSubmissionsByAssignmentsParams{TenantID: tenantID, StudentID: studentID, AssignmentIds: assignmentIDs})
	if err != nil {
		return nil, err
	}
	out := make(map[int64]MyAssignmentSubmissionDTO, len(rows))
	for _, row := range rows {
		out[row.AssignmentID] = MyAssignmentSubmissionDTO{Attempts: row.Attempts, LatestStatus: row.LatestStatus}
	}
	return out, nil
}

// CreateSubmission 创建正式提交。
func (s *txStore) CreateSubmission(ctx context.Context, sub Submission) (Submission, error) {
	content, err := encodeMap(sub.ContentRef)
	if err != nil {
		return Submission{}, err
	}
	row, err := s.q.CreateSubmission(ctx, sqlcgen.CreateSubmissionParams{ID: sub.ID, TenantID: sub.TenantID, AssignmentID: sub.AssignmentID, StudentID: sub.StudentID, AttemptNo: sub.AttemptNo, ContentRef: content, SubmittedAt: pgtypex.RequiredTimestamptz(sub.SubmittedAt)})
	if err != nil {
		return Submission{}, err
	}
	return s.ReadSubmission(ctx, sub.TenantID, row)
}

// GetSubmission 锁定并读取待批改提交。
func (s *txStore) GetSubmission(ctx context.Context, tenantID, id int64) (Submission, error) {
	row, err := s.q.GetSubmission(ctx, sqlcgen.GetSubmissionParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Submission{}, err
	}
	return s.ReadSubmission(ctx, tenantID, row)
}

func (s *txStore) ReadSubmission(ctx context.Context, tenantID, id int64) (Submission, error) {
	row, err := s.q.ReadSubmission(ctx, sqlcgen.ReadSubmissionParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Submission{}, err
	}
	return submissionFromValues(row.ID, row.TenantID, row.AssignmentID, row.StudentID, row.AttemptNo,
		row.ContentRef, row.AutoScore, row.ManualScore, row.FinalScore, row.Comment, row.ManualMaxScore, row.IsLate, row.Status, row.SubmittedAt)
}

// GetSubmissionBySourceRef 按判题来源锁定并读取提交。
func (s *txStore) GetSubmissionBySourceRef(ctx context.Context, tenantID int64, sourceRef string) (Submission, error) {
	submissionID, itemSeq, ok := parseSubmissionItemSource(sourceRef)
	if !ok {
		return Submission{}, pgx.ErrNoRows
	}
	row, err := s.q.GetSubmissionBySourceRef(ctx, sqlcgen.GetSubmissionBySourceRefParams{TenantID: tenantID, SourceRef: sourceRef, SubmissionID: submissionID, AssignmentItemSeq: itemSeq})
	if err != nil {
		return Submission{}, err
	}
	return s.ReadSubmission(ctx, tenantID, row)
}

// ListSubmissionsByAssignment 查询作业提交分页。
// 过滤条件与总数同口径:总数必须按同一 where 条件计,否则分页会走到不存在的页。
func (s *txStore) ListSubmissionsByAssignment(ctx context.Context, query SubmissionListQuery) ([]Submission, int64, error) {
	limit, offset := pagex.LimitOffset(query.Page, query.Size)
	rows, err := s.q.ListSubmissionsByAssignment(ctx, sqlcgen.ListSubmissionsByAssignmentParams{TenantID: query.TenantID, AssignmentID: query.AssignmentID, StudentID: query.StudentID, Status: query.Status, IsLate: query.IsLate, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountSubmissionsByAssignment(ctx, sqlcgen.CountSubmissionsByAssignmentParams{TenantID: query.TenantID, AssignmentID: query.AssignmentID, StudentID: query.StudentID, Status: query.Status, IsLate: query.IsLate})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Submission, 0, len(rows))
	for _, row := range rows {
		item, err := submissionFromValues(row.ID, row.TenantID, row.AssignmentID, row.StudentID, row.AttemptNo,
			row.ContentRef, row.AutoScore, row.ManualScore, row.FinalScore, row.Comment, row.ManualMaxScore, row.IsLate, row.Status, row.SubmittedAt)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	return out, total, nil
}

// CountSubmissionsByStatusAndLate 按状态与是否迟交聚合一份作业的提交;studentID 非 0 时只数本人。
func (s *txStore) CountSubmissionsByStatusAndLate(ctx context.Context, tenantID, assignmentID, studentID int64) ([]submissionFacetRow, error) {
	rows, err := s.q.CountSubmissionsByStatusAndLate(ctx, sqlcgen.CountSubmissionsByStatusAndLateParams{TenantID: tenantID, AssignmentID: assignmentID, StudentID: studentID})
	if err != nil {
		return nil, err
	}
	out := make([]submissionFacetRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, submissionFacetRow{Status: row.Status, IsLate: row.IsLate, Count: row.Count})
	}
	return out, nil
}

// UpdateSubmissionManualGrade 更新教师批改分。
func (s *txStore) UpdateSubmissionManualGrade(ctx context.Context, tenantID, id int64, manual int32, comment string) (Submission, error) {
	row, err := s.q.UpdateSubmissionManualGrade(ctx, sqlcgen.UpdateSubmissionManualGradeParams{TenantID: tenantID, SubmissionID: id, ManualScore: manual, Comment: comment})
	if err != nil {
		return Submission{}, err
	}
	return s.ReadSubmission(ctx, tenantID, row)
}

// CreateJudgeOutbox 创建自动判题 outbox。
func (s *txStore) CreateJudgeOutbox(ctx context.Context, outbox JudgeOutbox) (JudgeOutbox, error) {
	row, err := s.q.CreateJudgeOutbox(ctx, sqlcgen.CreateJudgeOutboxParams{TenantID: outbox.TenantID, SubmissionID: outbox.SubmissionID, AssignmentItemSeq: outbox.AssignmentItemSeq, AssignmentID: outbox.AssignmentID})
	if err != nil {
		return JudgeOutbox{}, err
	}
	return s.loadJudgeOutbox(ctx, sqlcgen.CreateJudgeOutboxRow(row))
}

// ClaimJudgeOutbox 声明待派发判题任务。
func (s *txStore) ClaimJudgeOutbox(ctx context.Context, tenantID int64, limit, maxAttempts int32, staleBefore time.Time, leaseToken string, leaseUntil time.Time) ([]JudgeOutbox, error) {
	rows, err := s.q.ClaimJudgeOutbox(ctx, sqlcgen.ClaimJudgeOutboxParams{TenantID: tenantID, Limit: limit, MaxAttempts: maxAttempts, LeaseToken: leaseToken, LeaseUntil: pgtypex.RequiredTimestamptz(leaseUntil), StaleBefore: pgtypex.RequiredTimestamptz(staleBefore)})
	if err != nil {
		return nil, err
	}
	out := make([]JudgeOutbox, 0, len(rows))
	for _, row := range rows {
		item, err := outboxFromRow(sqlcgen.CreateJudgeOutboxRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return s.loadJudgeOutboxReferences(ctx, out)
}

// ClaimJudgeOutboxAcrossTenants 声明所有租户待派发判题任务,仅供模块后台任务使用。
func (s *txStore) ClaimJudgeOutboxAcrossTenants(ctx context.Context, limit, maxAttempts int32, staleBefore time.Time, leaseToken string, leaseUntil time.Time) ([]JudgeOutbox, error) {
	rows, err := s.q.ClaimJudgeOutboxAcrossTenants(ctx, sqlcgen.ClaimJudgeOutboxAcrossTenantsParams{Limit: limit, MaxAttempts: maxAttempts, LeaseToken: leaseToken, LeaseUntil: pgtypex.RequiredTimestamptz(leaseUntil), StaleBefore: pgtypex.RequiredTimestamptz(staleBefore)})
	if err != nil {
		return nil, err
	}
	out := make([]JudgeOutbox, 0, len(rows))
	for _, row := range rows {
		item, err := outboxFromRow(sqlcgen.CreateJudgeOutboxRow(row))
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return s.loadJudgeOutboxReferences(ctx, out)
}

// ExhaustExpiredJudgeOutbox 终止已耗尽派发次数的过期租约。
func (s *txStore) ExhaustExpiredJudgeOutbox(ctx context.Context, tenantID int64, maxAttempts int32, staleBefore time.Time) (int64, error) {
	return s.q.ExhaustExpiredJudgeOutbox(ctx, sqlcgen.ExhaustExpiredJudgeOutboxParams{TenantID: tenantID, MaxAttempts: maxAttempts, StaleBefore: pgtypex.RequiredTimestamptz(staleBefore)})
}

// ExhaustExpiredJudgeOutboxAcrossTenants 终止所有租户中已耗尽派发次数的过期租约。
func (s *txStore) ExhaustExpiredJudgeOutboxAcrossTenants(ctx context.Context, maxAttempts int32, staleBefore time.Time) (int64, error) {
	return s.q.ExhaustExpiredJudgeOutboxAcrossTenants(ctx, sqlcgen.ExhaustExpiredJudgeOutboxAcrossTenantsParams{MaxAttempts: maxAttempts, StaleBefore: pgtypex.RequiredTimestamptz(staleBefore)})
}

// CompleteJudgeOutbox 标记判题派发完成。
func (s *txStore) CompleteJudgeOutbox(ctx context.Context, tenantID int64, sourceRef, leaseToken string) (JudgeOutbox, error) {
	submissionID, itemSeq, ok := parseSubmissionItemSource(sourceRef)
	if !ok {
		return JudgeOutbox{}, pgx.ErrNoRows
	}
	row, err := s.q.CompleteJudgeOutbox(ctx, sqlcgen.CompleteJudgeOutboxParams{TenantID: tenantID, SourceRef: sourceRef, SubmissionID: submissionID, AssignmentItemSeq: itemSeq, LeaseToken: leaseToken})
	if err != nil {
		return JudgeOutbox{}, err
	}
	return s.loadJudgeOutbox(ctx, sqlcgen.CreateJudgeOutboxRow(row))
}

// RetryJudgeOutbox 在本次派发失败后回退 outbox;尝试次数已在认领时递增。
func (s *txStore) RetryJudgeOutbox(ctx context.Context, tenantID int64, sourceRef string, maxAttempts int32, lastError, leaseToken string) (JudgeOutbox, error) {
	submissionID, itemSeq, ok := parseSubmissionItemSource(sourceRef)
	if !ok {
		return JudgeOutbox{}, pgx.ErrNoRows
	}
	row, err := s.q.RetryJudgeOutbox(ctx, sqlcgen.RetryJudgeOutboxParams{TenantID: tenantID, SourceRef: sourceRef, SubmissionID: submissionID, AssignmentItemSeq: itemSeq, MaxAttempts: maxAttempts, LastError: lastError, LeaseToken: leaseToken})
	if err != nil {
		return JudgeOutbox{}, err
	}
	return s.loadJudgeOutbox(ctx, sqlcgen.CreateJudgeOutboxRow(row))
}

// MarkJudgeOutboxResult 回写单题判题结果。
func (s *txStore) MarkJudgeOutboxResult(ctx context.Context, tenantID int64, sourceRef string, score int32, completedAt time.Time) (JudgeOutbox, error) {
	submissionID, itemSeq, ok := parseSubmissionItemSource(sourceRef)
	if !ok {
		return JudgeOutbox{}, pgx.ErrNoRows
	}
	row, err := s.q.MarkJudgeOutboxResult(ctx, sqlcgen.MarkJudgeOutboxResultParams{TenantID: tenantID, SourceRef: sourceRef, SubmissionID: submissionID, AssignmentItemSeq: itemSeq, Score: score, CompletedAt: pgtypex.RequiredTimestamptz(completedAt)})
	if err != nil {
		return JudgeOutbox{}, err
	}
	return s.loadJudgeOutbox(ctx, sqlcgen.CreateJudgeOutboxRow(row))
}

// MarkJudgeOutboxFailedResult 记录 M3 判题终态失败原因。
func (s *txStore) MarkJudgeOutboxFailedResult(ctx context.Context, tenantID int64, sourceRef, reason string, failedAt time.Time) (JudgeOutbox, error) {
	submissionID, itemSeq, ok := parseSubmissionItemSource(sourceRef)
	if !ok {
		return JudgeOutbox{}, pgx.ErrNoRows
	}
	row, err := s.q.MarkJudgeOutboxFailedResult(ctx, sqlcgen.MarkJudgeOutboxFailedResultParams{TenantID: tenantID, SourceRef: sourceRef, SubmissionID: submissionID, AssignmentItemSeq: itemSeq, LastError: reason, CompletedAt: pgtypex.RequiredTimestamptz(failedAt)})
	if err != nil {
		return JudgeOutbox{}, err
	}
	return s.loadJudgeOutbox(ctx, sqlcgen.CreateJudgeOutboxRow(row))
}

// UpsertDraft 保存作答草稿。
func (s *txStore) UpsertDraft(ctx context.Context, draft SubmissionDraft) (SubmissionDraft, error) {
	content, err := encodeMap(draft.Content)
	if err != nil {
		return SubmissionDraft{}, err
	}
	row, err := s.q.UpsertSubmissionDraft(ctx, sqlcgen.UpsertSubmissionDraftParams{TenantID: draft.TenantID, AssignmentID: draft.AssignmentID, StudentID: draft.StudentID, Content: content})
	if err != nil {
		return SubmissionDraft{}, err
	}
	return draftFromRow(row)
}

// GetDraft 读取作答草稿。
func (s *txStore) GetDraft(ctx context.Context, tenantID, assignmentID, studentID int64) (SubmissionDraft, error) {
	row, err := s.q.GetSubmissionDraft(ctx, sqlcgen.GetSubmissionDraftParams{TenantID: tenantID, AssignmentID: assignmentID, StudentID: studentID})
	if err != nil {
		return SubmissionDraft{}, err
	}
	return draftFromRow(row)
}

// DeleteDraft 删除作答草稿。
func (s *txStore) DeleteDraft(ctx context.Context, tenantID, assignmentID, studentID int64) error {
	return s.q.DeleteSubmissionDraft(ctx, sqlcgen.DeleteSubmissionDraftParams{TenantID: tenantID, AssignmentID: assignmentID, StudentID: studentID})
}
