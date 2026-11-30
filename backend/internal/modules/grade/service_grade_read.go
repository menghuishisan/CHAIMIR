// 按 M11 发布权威流式读取 M6 成绩，统一分页、GPA 和成绩单口径。
package grade

import (
	"context"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/apperr"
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
		rows, _, err := s.teaching.ListStudentGrades(ctx, tenantID, studentID, "", page, pagex.MaximumSize())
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
		if len(rows) < pagex.MaximumSize() {
			return nil
		}
	}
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
