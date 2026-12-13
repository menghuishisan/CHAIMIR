// contracts 定义跨模块反向通信统一使用的事件主题常量与载荷 DTO。
package contracts

import (
	"encoding/json"
	"time"
)

const (
	// SubjectJudgeCompleted 表示判题完成事件,由 M3 发布供业务模块订阅。
	SubjectJudgeCompleted = "judge.completed"
	// SubjectJudgeFailed 表示判题失败终态事件,由 M3 发布供业务模块订阅。
	SubjectJudgeFailed = "judge.failed"
	// SubjectSandboxRecycled 表示沙箱回收完成事件,由 M2 发布供来源模块订阅。
	SubjectSandboxRecycled = "sandbox.recycled"
	// SubjectSandboxImageRevoked 表示 M2 已原子确认镜像撤销,供来源模块在资源清理前处置安全影响。
	SubjectSandboxImageRevoked = "sandbox.image_revoked"
	// SubjectSandboxFailed 表示沙箱启动或个性化初始化失败事件,由 M2 发布供来源模块完成实例对账。
	SubjectSandboxFailed = "sandbox.failed"
	// SubjectSandboxRuntimeSelftestCompleted 表示平台运行时自检状态已落库,由 M3 刷新依赖判题器目录。
	SubjectSandboxRuntimeSelftestCompleted = "sandbox.runtime.selftest.completed"
	// SubjectExperimentScored 表示实验得分落定事件,由 M7 发布供上层流程消费。
	SubjectExperimentScored = "experiment.scored"
	// SubjectExperimentCourseSourceChanged 表示实验课程归属或可选状态已持久化。
	SubjectExperimentCourseSourceChanged = "experiment.course-source.changed"
	// SubjectTeachingCourseEnded 表示课程已结束或归档,由 M6 发布供 M7 级联回收课内实验实例。
	SubjectTeachingCourseEnded = "teaching.course.ended"
	// SubjectTeachingGradeUpdated 表示单课程成绩更新事件,由 M6 发布供 M11 重算。
	SubjectTeachingGradeUpdated = "teaching.grade.updated"
	// SubjectGradeReviewLockChanged 表示 M11 审核流程锁定态变化,由 M11 发布供 M6 同步写保护投影。
	SubjectGradeReviewLockChanged = "grade.review.lock_changed"
	// SubjectContestSandboxSessionsRevoked 表示竞赛授权被撤销,供所有在线后端副本关闭本地会话。
	SubjectContestSandboxSessionsRevoked = "contest.sandbox.sessions.revoked"
	// SubjectSandboxSessionsRevoked 表示沙箱成员授权被撤销,供所有在线后端副本关闭本地会话。
	SubjectSandboxSessionsRevoked = "sandbox.sessions.revoked"
	// SubjectSimSessionChanged 通知在线副本按当前授权和状态清理仿真流。
	SubjectSimSessionChanged = "sim.sessions.changed"
	// SubjectTenantProvisioned 表示 M1 已完成新租户事务,供各下游模块初始化自有租户资源。
	SubjectTenantProvisioned = "identity.tenant.provisioned"
	// SubjectNotifySendRequested 表示异步站内信投递请求,由业务模块发布并由 M10 消费。
	SubjectNotifySendRequested = "notify.send.requested"
	// SubjectNotifyPushRequested delivers online hints to each M10 replica.
	SubjectNotifyPushRequested = "notify.push.requested"
)

const (
	// SandboxRuntimeStatusAvailable 是运行时通过平台自检后可供组合编译使用的事件状态值。
	SandboxRuntimeStatusAvailable int16 = 1
	// SandboxRuntimeSelftestPassed 是运行时平台自检通过的事件状态值。
	SandboxRuntimeSelftestPassed int16 = 2
)

// JudgeCompletedEvent 是判题完成事件载荷。
type JudgeCompletedEvent struct {
	TenantID   int64     `json:"tenant_id"`
	TraceID    string    `json:"trace_id"`
	TaskID     int64     `json:"task_id"`
	SourceRef  string    `json:"source_ref"`
	Status     int16     `json:"status"`
	Score      int32     `json:"score"`
	Passed     bool      `json:"passed"`
	FinishedAt time.Time `json:"finished_at"`
}

// JudgeFailedEvent 是判题失败终态事件载荷。
type JudgeFailedEvent struct {
	TenantID  int64     `json:"tenant_id"`
	TraceID   string    `json:"trace_id"`
	TaskID    int64     `json:"task_id"`
	SourceRef string    `json:"source_ref"`
	Reason    string    `json:"reason"`
	FailedAt  time.Time `json:"failed_at"`
}

// SandboxRecycledEvent 是沙箱完成回收后的事件载荷。
type SandboxRecycledEvent struct {
	EventID    string    `json:"event_id"`
	TenantID   int64     `json:"tenant_id"`
	TraceID    string    `json:"trace_id"`
	SandboxID  int64     `json:"sandbox_id"`
	SourceRef  string    `json:"source_ref"`
	ScopeRef   string    `json:"scope_ref"`
	Reason     string    `json:"reason"`
	RecycledAt time.Time `json:"recycled_at"`
}

// SandboxImageRevokedEvent 是 M2 原子标记安全撤销后的事件载荷,不表示资源已回收。
type SandboxImageRevokedEvent struct {
	EventID   string    `json:"event_id"`
	TenantID  int64     `json:"tenant_id"`
	TraceID   string    `json:"trace_id"`
	SandboxID int64     `json:"sandbox_id"`
	SourceRef string    `json:"source_ref"`
	ScopeRef  string    `json:"scope_ref"`
	Reason    string    `json:"reason"`
	RevokedAt time.Time `json:"revoked_at"`
}

// SandboxFailedEvent 是沙箱启动或个性化初始化失败事件载荷。
//
// 来源模块据此把仍处于创建或运行态的业务实例推进到错误态并补偿回收;
// 失败原因只进入 M2 结构化日志,不跨模块传播内部细节。
type SandboxFailedEvent struct {
	TenantID  int64     `json:"tenant_id"`
	TraceID   string    `json:"trace_id"`
	SandboxID int64     `json:"sandbox_id"`
	SourceRef string    `json:"source_ref"`
	ScopeRef  string    `json:"scope_ref"`
	FailedAt  time.Time `json:"failed_at"`
}

// SandboxRuntimeSelftestCompletedEvent 是运行时自检完成后的平台目录刷新事件。
type SandboxRuntimeSelftestCompletedEvent struct {
	TenantID        int64     `json:"tenant_id"`
	TraceID         string    `json:"trace_id"`
	RuntimeID       int64     `json:"runtime_id"`
	ImageID         int64     `json:"image_id"`
	ExecutionDigest string    `json:"execution_digest"`
	RuntimeCode     string    `json:"runtime_code"`
	SelftestStatus  int16     `json:"selftest_status"`
	RuntimeStatus   int16     `json:"runtime_status"`
	FinishedAt      time.Time `json:"finished_at"`
}

// ExperimentScoredEvent 是实验实例得分落定后的事件载荷,修订号来自同一持久化 outbox。
type ExperimentScoredEvent struct {
	EventID        string    `json:"event_id"`
	TenantID       int64     `json:"tenant_id"`
	TraceID        string    `json:"trace_id"`
	ExperimentID   int64     `json:"experiment_id"`
	ExperimentName string    `json:"experiment_name"`
	InstanceID     int64     `json:"instance_id"`
	StudentID      int64     `json:"student_id"`
	Score          float64   `json:"score"`
	ScoreRevision  int64     `json:"score_revision"`
	ScoredAt       time.Time `json:"scored_at"`
	CourseID       int64     `json:"course_id"`
	SourceRevision int64     `json:"source_revision"`
	Available      bool      `json:"available"`
	SourceMaxScore float64   `json:"source_max_score"`
	MaxScore       float64   `json:"max_score"`
	StudentIDs     []int64   `json:"student_ids"`
	Pending        bool      `json:"pending"`
}

// ExperimentCourseSourceChangedEvent 是M7权威定义在M6中的最小课程成绩来源投影。
type ExperimentCourseSourceChangedEvent struct {
	EventID        string  `json:"event_id"`
	TenantID       int64   `json:"tenant_id"`
	TraceID        string  `json:"trace_id"`
	ExperimentID   int64   `json:"experiment_id"`
	ExperimentName string  `json:"experiment_name"`
	CourseID       int64   `json:"course_id"`
	SourceRevision int64   `json:"source_revision"`
	Available      bool    `json:"available"`
	MaxScore       float64 `json:"max_score"`
}

// TeachingCourseEndedEvent 是课程结束或归档后的事件载荷。
//
// M7 据此级联回收该课程下仍占用引擎资源的实验实例(M7 需求 D3「课程结束级联」)。
// 走事件而不是同步调用:M6 在第 2 层、M7 也在第 2 层,同层不得互相依赖(架构铁律 2)。
type TeachingCourseEndedEvent struct {
	TenantID int64     `json:"tenant_id"`
	TraceID  string    `json:"trace_id"`
	CourseID int64     `json:"course_id"`
	Status   int16     `json:"status"`
	EndedAt  time.Time `json:"ended_at"`
}

// TeachingGradeUpdatedEvent 是单课程成绩调整后的事件载荷。
type TeachingGradeUpdatedEvent struct {
	Revision     int64     `json:"revision"`
	LockRevision int64     `json:"lock_revision"`
	TenantID     int64     `json:"tenant_id"`
	TraceID      string    `json:"trace_id"`
	CourseID     int64     `json:"course_id"`
	StudentID    int64     `json:"student_id"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// GradeReviewLockChangedEvent 是 M11 驱动 M6 同步单课程写保护投影时使用的事件载荷。
type GradeReviewLockChangedEvent struct {
	TenantID  int64     `json:"tenant_id"`
	TraceID   string    `json:"trace_id"`
	ReviewID  int64     `json:"review_id"`
	CourseID  int64     `json:"course_id"`
	Locked    bool      `json:"locked"`
	Revision  int64     `json:"revision"`
	Reason    string    `json:"reason"`
	ChangedAt time.Time `json:"changed_at"`
}

// ContestSandboxSessionsRevokedEvent 描述竞赛授权变更后需要关闭的本地会话。
type ContestSandboxSessionsRevokedEvent struct {
	TenantID int64                      `json:"tenant_id"`
	TraceID  string                     `json:"trace_id"`
	Sessions []ContestSandboxSessionRef `json:"sessions"`
}

// ContestSandboxSessionRef 标识一组绑定到授权的终端和进度连接。
type ContestSandboxSessionRef struct {
	GrantID         int64 `json:"grant_id"`
	SandboxID       int64 `json:"sandbox_id"`
	MemberTenantID  int64 `json:"member_tenant_id"`
	MemberAccountID int64 `json:"member_account_id"`
}

// SandboxSessionsRevokedEvent 描述共享成员授权变更后需要关闭的沙箱会话。
type SandboxSessionsRevokedEvent struct {
	TenantID int64               `json:"tenant_id"`
	TraceID  string              `json:"trace_id"`
	Sessions []SandboxSessionRef `json:"sessions"`
}

// SandboxSessionRef 标识沙箱共享成员的终端和进度连接。
type SandboxSessionRef struct {
	SandboxID int64 `json:"sandbox_id"`
	AccountID int64 `json:"account_id"`
}

// SimSessionChangedEvent 只定位需复核的会话，授权以接收时的数据库状态为准。
type SimSessionChangedEvent struct {
	TenantID  int64  `json:"tenant_id"`
	SessionID int64  `json:"session_id"`
	TraceID   string `json:"trace_id"`
}

// TenantProvisionedEvent 是新租户创建完成后发布的跨模块初始化事件。
type TenantProvisionedEvent struct {
	EventID       string    `json:"event_id"`
	TenantID      int64     `json:"tenant_id"`
	TraceID       string    `json:"trace_id"`
	DeployMode    int16     `json:"deploy_mode"`
	ProvisionedAt time.Time `json:"provisioned_at"`
}

// NotifySendRequestedEvent 是业务模块经事件总线异步请求 M10 写站内信的唯一载荷。
type NotifySendRequestedEvent struct {
	RequestID string            `json:"request_id"`
	TenantID  int64             `json:"tenant_id"`
	TraceID   string            `json:"trace_id"`
	Type      string            `json:"type"`
	Receivers []int64           `json:"receivers"`
	Params    map[string]string `json:"params"`
	Link      string            `json:"link"`
}

// NotifyPushRequestedEvent 是业务模块经事件总线异步请求 M10 推送实时消息的唯一载荷。
type NotifyPushRequestedEvent struct {
	TenantID int64  `json:"tenant_id"`
	TraceID  string `json:"trace_id"`
	// Topic 必须使用 M10 统一租户前缀规范,不得发布无租户前缀或旧格式主题。
	Topic   string          `json:"topic"`
	Payload json.RawMessage `json:"payload"`
}
