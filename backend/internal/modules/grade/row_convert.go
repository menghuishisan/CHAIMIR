// 把 M11 查询结果转换为领域响应。
package grade

import (
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/grade/internal/sqlcgen"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/jsonvalue"

	"github.com/jackc/pgx/v5/pgtype"
)

func levelConfigDTO(row sqlcgen.GradeLevelConfig) (LevelConfigDTO, error) {
	mapping := []LevelRule{}
	if err := jsonvalue.DecodeKnownFields(row.Mapping, &mapping); err != nil {
		return LevelConfigDTO{}, apperr.ErrGradeConfigInvalid.WithCause(err)
	}
	minGPA, err := pgtypex.NumericValue(row.MinGpa)
	if err != nil {
		return LevelConfigDTO{}, apperr.ErrGradeConfigInvalid.WithCause(err)
	}
	return LevelConfigDTO{ID: ids.ID(row.ID), TenantID: ids.ID(row.TenantID), Name: row.Name, Mapping: mapping, WarningRules: WarningRules{FailCount: row.FailCount, MinGPA: minGPA}, IsDefault: row.IsDefault}, nil
}

func semesterDTO(id, tenantID int64, name string, startDate, endDate pgtype.Date, isCurrent bool) SemesterDTO {
	return SemesterDTO{ID: ids.ID(id), TenantID: ids.ID(tenantID), Name: name, StartDate: timex.DateOrEmpty(pgtypex.DateValue(startDate)), EndDate: timex.DateOrEmpty(pgtypex.DateValue(endDate)), IsCurrent: isCurrent}
}

func reviewDTO(row sqlcgen.GradeReview) ReviewDTO {
	return ReviewDTO{ID: ids.ID(row.ID), TenantID: ids.ID(row.TenantID), CourseID: ids.ID(row.CourseID), SemesterID: ids.ID(row.SemesterID), SubmitterID: ids.ID(row.SubmitterID), ReviewerID: ids.ID(pgtypex.Int8Value(row.ReviewerID)), Status: row.Status, IsLocked: row.Status == 2, Comment: pgtypex.TextValue(row.Comment), SubmittedAt: timex.RFC3339OrEmpty(pgtypex.FromTimestamptz(row.SubmittedAt)), ReviewedAt: timex.RFC3339OrEmpty(pgtypex.FromTimestamptz(row.ReviewedAt))}
}

func gradeLockOutbox(row sqlcgen.GradeLockOutbox) GradeLockOutbox {
	return GradeLockOutbox{Revision: row.Revision, ChangedAt: pgtypex.FromTimestamptz(row.CreatedAt), TenantID: row.TenantID, ReviewID: row.ReviewID, CourseID: row.CourseID, Locked: row.Locked, Reason: row.Reason, TraceID: row.TraceID, Status: row.Status, RetryCount: row.RetryCount, LastError: pgtypex.TextValue(row.LastError), LeaseToken: row.LeaseToken}
}

func appealDTO(row sqlcgen.GradeAppeal) AppealDTO {
	return AppealDTO{UnlockRevision: pgtypex.Int8Value(row.UnlockRevision), ID: ids.ID(row.ID), TenantID: ids.ID(row.TenantID), StudentID: ids.ID(row.StudentID), CourseID: ids.ID(row.CourseID), Reason: row.Reason, Status: row.Status, HandlerID: ids.ID(pgtypex.Int8Value(row.HandlerID)), ResultComment: pgtypex.TextValue(row.ResultComment), CreatedAt: timex.RFC3339OrEmpty(pgtypex.FromTimestamptz(row.CreatedAt)), HandledAt: timex.RFC3339OrEmpty(pgtypex.FromTimestamptz(row.HandledAt))}
}

func warningDTO(row sqlcgen.AcademicWarning) (WarningDTO, error) {
	gpa, err := pgtypex.NumericValue(row.Gpa)
	if err != nil {
		return WarningDTO{}, apperr.ErrGradeWarningInvalid.WithCause(err)
	}
	return WarningDTO{TenantID: ids.ID(row.TenantID), StudentID: ids.ID(row.StudentID), SemesterID: ids.ID(row.SemesterID), Type: row.Type, Detail: WarningDetail{FailedCount: pgtypex.Int4PtrValue(row.FailedCount), GPA: gpa}, Status: row.Status, CreatedAt: timex.RFC3339OrEmpty(pgtypex.FromTimestamptz(row.CreatedAt))}, nil
}

func transcriptDTO(row sqlcgen.TranscriptRecord) TranscriptDTO {
	scope := int16(TranscriptScopeSemester)
	if !row.SemesterID.Valid {
		scope = TranscriptScopeFull
	}
	return TranscriptDTO{ID: ids.ID(row.ID), TenantID: ids.ID(row.TenantID), StudentID: ids.ID(row.StudentID), Scope: scope, SemesterID: ids.ID(pgtypex.Int8Value(row.SemesterID)), PDFRef: row.PdfRef, GeneratedAt: timex.RFC3339OrEmpty(pgtypex.FromTimestamptz(row.GeneratedAt))}
}
