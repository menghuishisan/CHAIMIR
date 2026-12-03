package contracts

import "context"

// CourseExperimentAdmission locks a course in the caller's tenant transaction and checks whether it admits experiment resources.
type CourseExperimentAdmission func(ctx context.Context, tenantID, courseID int64) error
