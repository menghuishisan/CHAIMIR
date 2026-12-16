package teaching

import (
	"context"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/timex"
)

// NewCourseExperimentAdmission supplies the M6 admission rule independently of teaching's other services.
func NewCourseExperimentAdmission(store Store) contracts.CourseExperimentAdmission {
	return func(ctx context.Context, tenantID, courseID int64) error {
		course, found, err := store.FindCourseForUpdateInCallerTx(ctx, tenantID, courseID)
		if err != nil {
			return err
		}
		if !found {
			return apperr.ErrTeachingCourseStateInvalid
		}
		return requireCourseExperimentOpen(course, timex.Now())
	}
}
