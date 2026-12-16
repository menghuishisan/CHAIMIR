// 按 M11 发布权威流式读取 M6 成绩，统一分页、GPA 和成绩单口径。
package grade

import (
	"context"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/timex"
)

func publishedCourseSemesters(rows []gradePublication) map[int64]int64 {
	published := make(map[int64]int64, len(rows))
	for _, row := range rows {
		if row.Published {
			published[row.CourseID] = row.SemesterID
		}
	}
	return published
}

// walkPublishedGrades 先筛发布范围再交给调用方，不按 M6 页码切公开页面。
func (s *Service) walkPublishedGrades(ctx context.Context, tenantID, studentID int64, published map[int64]int64, visit func(contracts.TeachingCourseGrade, int64) error) error {
	if len(published) == 0 {
		return nil
	}
	for page := 1; ; page++ {
		rows, _, err := s.teaching.ListStudentGrades(ctx, tenantID, studentID, 0, page, pagex.MaxSize)
		if err != nil {
			return apperr.ErrGradeAggregationFailed.WithCause(err)
		}
		for _, row := range rows {
			semesterID, ok := published[row.CourseID]
			if !ok {
				continue
			}
			if err := visit(row, semesterID); err != nil {
				return err
			}
		}
		if len(rows) < pagex.MaxSize {
			return nil
		}
	}
}

type studentGradeProjection struct {
	summaries    []GradeSummaryDTO
	target       GradeSummaryDTO
	targetGrades []CourseGradeInput
	config       LevelConfigDTO
	mapping      []LevelRule
}

func (s *Service) projectStudentGrades(ctx context.Context, tx TxStore, tenantID, studentID, targetSemesterID int64) (studentGradeProjection, error) {
	projection := studentGradeProjection{
		summaries: make([]GradeSummaryDTO, 0),
		target:    GradeSummaryDTO{StudentID: ids.ID(studentID), SemesterID: ids.ID(targetSemesterID)},
	}
	semesters, err := tx.ListSemesters(ctx)
	if err != nil {
		return studentGradeProjection{}, err
	}
	targetFound := targetSemesterID == 0
	for _, semester := range semesters {
		targetFound = targetFound || semester.ID.Int64() == targetSemesterID
	}
	if !targetFound {
		return studentGradeProjection{}, apperr.ErrGradeConfigInvalid
	}
	publications, err := tx.ListGradePublications(ctx)
	if err != nil {
		return studentGradeProjection{}, apperr.ErrGradeAggregationFailed.WithCause(err)
	}
	published := publishedCourseSemesters(publications)
	semesterTotals := make(map[int64]gpaTotals)
	var cumulative gpaTotals
	err = s.walkPublishedGrades(ctx, tenantID, studentID, published, func(row contracts.TeachingCourseGrade, semesterID int64) error {
		if projection.mapping == nil {
			projection.config, err = tx.GetDefaultLevelConfig(ctx)
			if err != nil {
				return apperr.ErrGradeConfigInvalid.WithCause(err)
			}
			if err := validateGPAMapping(projection.config.Mapping); err != nil {
				return err
			}
			projection.mapping = orderedMapping(projection.config.Mapping)
		}
		input := CourseGradeInput{
			CourseID: ids.ID(row.CourseID), StudentID: ids.ID(studentID),
			FinalTotal: row.FinalTotal, Credits: row.Credits,
		}
		term := semesterTotals[semesterID]
		if err := term.add(input, projection.mapping); err != nil {
			return err
		}
		semesterTotals[semesterID] = term
		if err := cumulative.add(input, projection.mapping); err != nil {
			return err
		}
		if semesterID == targetSemesterID {
			projection.targetGrades = append(projection.targetGrades, input)
		}
		return nil
	})
	if err != nil {
		return studentGradeProjection{}, err
	}
	computedAt := timex.Now()
	cumulativeGPA := cumulative.gpa()
	projection.target.ComputedAt = computedAt
	projection.target.CumulativeGPA = cumulativeGPA
	for _, semester := range semesters {
		semesterID := semester.ID.Int64()
		totals, hasGrades := semesterTotals[semesterID]
		if !hasGrades {
			continue
		}
		summary := GradeSummaryDTO{
			StudentID: ids.ID(studentID), SemesterID: ids.ID(semesterID),
			TotalCredits: totals.credits, GPA: totals.gpa(),
			CumulativeGPA: cumulativeGPA, ComputedAt: computedAt,
		}
		projection.summaries = append(projection.summaries, summary)
		if semesterID == targetSemesterID {
			projection.target = summary
		}
	}
	return projection, nil
}

// readStudentGrades 的 size=0 仅供成绩单完整读取。
func (s *Service) readStudentGrades(ctx context.Context, tenantID, studentID, semesterID int64, page, size int) (StudentGradePageDTO, error) {
	out := StudentGradePageDTO{StudentID: ids.ID(studentID), SemesterID: ids.ID(semesterID), Page: page, Size: size, List: make([]CourseGradeInput, 0)}
	err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		if semesterID > 0 {
			semesters, err := tx.ListSemesters(ctx)
			if err != nil {
				return err
			}
			found := false
			for _, semester := range semesters {
				found = found || semester.ID.Int64() == semesterID
			}
			if !found {
				return apperr.ErrGradeConfigInvalid
			}
		}
		publications, err := tx.ListGradePublications(ctx)
		if err != nil {
			return apperr.ErrGradeAggregationFailed.WithCause(err)
		}
		published := publishedCourseSemesters(publications)
		var mapping []LevelRule
		var current, cumulative gpaTotals
		err = s.walkPublishedGrades(ctx, tenantID, studentID, published, func(row contracts.TeachingCourseGrade, rowSemesterID int64) error {
			inScope := semesterID == 0 || rowSemesterID == semesterID
			if mapping == nil {
				cfg, err := tx.GetDefaultLevelConfig(ctx)
				if err != nil {
					return apperr.ErrGradeConfigInvalid.WithCause(err)
				}
				if err := validateGPAMapping(cfg.Mapping); err != nil {
					return err
				}
				mapping = orderedMapping(cfg.Mapping)
			}
			input := CourseGradeInput{FinalTotal: row.FinalTotal, Credits: row.Credits}
			if err := cumulative.add(input, mapping); err != nil {
				return err
			}
			if inScope {
				if err := current.add(input, mapping); err != nil {
					return err
				}
				index := out.Total
				out.Total++
				if size == 0 || (index >= int64(page-1)*int64(size) && len(out.List) < size) {
					out.List = append(out.List, CourseGradeInput{CourseID: ids.ID(row.CourseID), StudentID: ids.ID(row.StudentID), FinalTotal: row.FinalTotal, Credits: row.Credits})
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		out.GPA, out.TotalCredits, out.CumulativeGPA, out.ComputedAt = current.gpa(), current.credits, cumulative.gpa(), timex.Now()
		return nil
	})
	if err != nil {
		return StudentGradePageDTO{}, apperr.ErrGradeAggregationFailed.WithCause(err)
	}
	return out, nil
}
