package admin

// statisticsMetrics is the fixed integer catalog exposed by the trend charts.
// TenantCount exists only on the platform-wide snapshot.
type statisticsMetrics struct {
	tenantCount         *int64
	accountCount        int64
	activeAccountCount  int64
	courseCount         int64
	activeCourseCount   int64
	experimentCount     int64
	activeInstanceCount int64
	contestCount        int64
	activeContestCount  int64
	activeSandboxCount  int64
	learningDurationSec int64
}

func (m statisticsMetrics) responseMap() map[string]int64 {
	out := map[string]int64{
		"account_count":         m.accountCount,
		"active_account_count":  m.activeAccountCount,
		"course_count":          m.courseCount,
		"active_course_count":   m.activeCourseCount,
		"experiment_count":      m.experimentCount,
		"active_instance_count": m.activeInstanceCount,
		"contest_count":         m.contestCount,
		"active_contest_count":  m.activeContestCount,
		"active_sandbox_count":  m.activeSandboxCount,
		"learning_duration_sec": m.learningDurationSec,
	}
	if m.tenantCount != nil {
		out["tenant_count"] = *m.tenantCount
	}
	return out
}
