// 查询已发布学业记录，并在租户事务内重算 GPA 与预警。
package grade

import (
	"context"
	"slices"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/pagex"
)

// StudentGradePage 只向本人学生和校管返回已发布课程的当前页与学期/累计汇总。
func (s *Service) StudentGradePage(ctx context.Context, studentID, semesterID int64, page, size int) (StudentGradePageDTO, error) {
	id, studentID, err := s.normalizeReadableStudent(ctx, studentID)
	if err != nil {
		return StudentGradePageDTO{}, err
	}
	page, size = pagex.Normalize(page, size)
	return s.readStudentGrades(ctx, id.TenantID, studentID, semesterID, page, size)
}

// StudentGPA 按当前已发布成绩和等级映射计算学生学期与累计 GPA。
func (s *Service) StudentGPA(ctx context.Context, studentID int64) ([]GradeSummaryDTO, error) {
	id, studentID, err := s.normalizeReadableStudent(ctx, studentID)
	if err != nil {
		return nil, err
	}
	var out []GradeSummaryDTO
	err = s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		projection, err := s.projectStudentGrades(ctx, tx, id.TenantID, studentID, 0)
		if err != nil {
			return err
		}
		out = projection.summaries
		return nil
	})
	if err != nil {
		return nil, apperr.ErrGradeAggregationFailed.WithCause(err)
	}
	return out, nil
}

// RecomputeStudentGrade 按当前源数据计算指定学生学期 GPA 并复核该学期预警。
func (s *Service) RecomputeStudentGrade(ctx context.Context, studentID int64, req RecomputeRequest) (GradeSummaryDTO, error) {
	id, err := s.requireSchoolAdmin(ctx)
	if err != nil {
		return GradeSummaryDTO{}, err
	}
	if studentID <= 0 || req.SemesterID <= 0 {
		return GradeSummaryDTO{}, apperr.ErrGradeAggregationFailed
	}
	var out GradeSummaryDTO
	err = s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		if err := tx.LockGradeStudentScope(ctx, id.TenantID, studentID); err != nil {
			return err
		}
		_, summary, err := s.recomputeStudentWarningsTx(ctx, tx, id.TenantID, studentID, req.SemesterID.Int64())
		out = summary
		return err
	})
	if err != nil {
		return GradeSummaryDTO{}, apperr.ErrGradeAggregationFailed.WithCause(err)
	}
	s.drainLockOutboxBestEffort(ctx)
	return out, nil
}

// recomputeCourseTx 在课程状态事务内按学生编号取得锁，再重算全部受影响学生。
func (s *Service) recomputeCourseTx(ctx context.Context, tx TxStore, tenantID, courseID, semesterID int64) error {
	grades, err := s.teaching.ListCourseGrades(ctx, tenantID, courseID)
	if err != nil {
		return apperr.ErrGradeAggregationFailed.WithCause(err)
	}
	students := make(map[int64]struct{}, len(grades))
	for _, row := range grades {
		students[row.StudentID] = struct{}{}
	}
	ordered := make([]int64, 0, len(students))
	for studentID := range students {
		ordered = append(ordered, studentID)
	}
	slices.Sort(ordered)
	for _, studentID := range ordered {
		if err := tx.LockGradeStudentScope(ctx, tenantID, studentID); err != nil {
			return err
		}
		if _, _, err := s.recomputeStudentWarningsTx(ctx, tx, tenantID, studentID, semesterID); err != nil {
			return err
		}
	}
	return nil
}

// recomputeStudentWarnings 重算学生 GPA 并返回本次新建的预警数量。
func (s *Service) recomputeStudentWarnings(ctx context.Context, tenantID, studentID, semesterID int64) (int, error) {
	var created int
	err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		if err := tx.LockGradeStudentScope(ctx, tenantID, studentID); err != nil {
			return err
		}
		var err error
		created, _, err = s.recomputeStudentWarningsTx(ctx, tx, tenantID, studentID, semesterID)
		return err
	})
	if err != nil {
		return 0, err
	}
	s.drainLockOutboxBestEffort(ctx)
	return created, nil
}

// recomputeStudentWarningsTx 在学生锁内读取同一成绩投影并更新目标学期预警事实。
func (s *Service) recomputeStudentWarningsTx(ctx context.Context, tx TxStore, tenantID, studentID, semesterID int64) (int, GradeSummaryDTO, error) {
	projection, err := s.projectStudentGrades(ctx, tx, tenantID, studentID, semesterID)
	if err != nil {
		return 0, GradeSummaryDTO{}, err
	}
	if len(projection.targetGrades) == 0 {
		return 0, projection.target, nil
	}
	created, err := s.createWarnings(ctx, tx, tenantID, studentID, semesterID,
		projection.targetGrades, projection.target.GPA, projection.config.WarningRules, projection.mapping)
	if err != nil {
		return 0, GradeSummaryDTO{}, err
	}
	return created, projection.target, nil
}
