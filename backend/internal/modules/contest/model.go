// contest model 文件定义 M8 领域模型和内部快照。
package contest

import (
	"time"

	"chaimir/internal/contracts"
)

// Contest 是竞赛定义领域模型。
type Contest struct {
	ID                   int64
	TenantID             int64
	OrganizerID          int64
	Name                 string
	Mode                 int16
	MatchMode            int16
	TeamMode             int16
	SignupStart          time.Time
	SignupEnd            time.Time
	StartAt              time.Time
	EndAt                time.Time
	FreezeMinutes        int32
	Status               int16
	SafetyPaused         bool
	SafetyPauseStartedAt time.Time
	SafetyPauseEventID   string
	ArchiveLeaseToken    string
	ArchiveLeaseUntil    time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

type ContestSafetyIncident struct {
	TenantID   int64
	EventID    string
	ContestID  int64
	SandboxID  int64
	SourceRef  string
	ScopeRef   string
	OccurredAt time.Time
}

type ContestParticipant struct {
	TenantID  int64 `json:"tenant_id"`
	AccountID int64 `json:"account_id"`
}

// ContestSafetyNotification freezes one recipient school's M10 request with the safety transition.
type ContestSafetyNotification struct {
	TenantID, ContestID  int64
	EventID              string
	NoticeKind, Audience int16
	RecipientTenantID    int64
	Payload              contracts.NotifySendRequestedEvent
}

// ContestSafetyNotificationRef locates a pending request without transferring its write authority.
type ContestSafetyNotificationRef struct {
	ID, TenantID int64
}

// DynamicScoreConfig 定义按已解出队伍数衰减的计分参数。
type DynamicScoreConfig struct {
	MinScore      int32 `json:"min_score"`
	DecayPerSolve int32 `json:"decay_per_solve"`
}

// ContestProblem 是竞赛内题目引用和赛内配置。
type ContestProblem struct {
	TenantID            int64
	ContestID           int64
	ItemID              int64
	ItemCode            string
	ItemVersion         string
	Score               int32
	DynamicScore        *DynamicScoreConfig
	BattleRule          int16
	Seq                 int32
	CompositionDigest   string
	CompositionSnapshot *contracts.SandboxCompositionSnapshot
}

// Team 是参赛队伍,个人赛也以单人队建模。
type Team struct {
	ID         int64
	TenantID   int64
	ContestID  int64
	Name       string
	InviteCode string
	Status     int16
	Members    []TeamMember
}

// TeamMember 是队伍成员及跨校归属。
type TeamMember struct {
	TenantID       int64
	TeamID         int64
	AccountID      int64
	MemberTenantID int64
	IsLeader       bool
}

// ContestAccessGrant 是 M8 为跨校竞赛队员签发的沙箱范围授权。
type ContestAccessGrant struct {
	ID              int64
	TenantID        int64
	ContestID       int64
	TeamID          int64
	SandboxID       int64
	MemberTenantID  int64
	MemberAccountID int64
	Capabilities    []string
	SourceRef       string
	GrantVersion    int64
	Status          int16
	ExpiresAt       time.Time
}

const (
	contestAccessGrantActive  int16 = 1
	contestAccessGrantRevoked int16 = 2
)

// SolveSubmission 是一次解题赛提交。
type SolveSubmission struct {
	ID                int64
	TenantID          int64
	ContestID         int64
	ProblemSeq        int32
	TeamID            int64
	SubmitterTenantID int64
	SubmitterID       int64
	ContentRef        map[string]any
	SourceRef         string
	ScopeRef          string
	JudgeTaskRef      string
	JudgeStatus       int16
	Passed            bool
	Score             int32
	SandboxRef        string
	SubmittedAt       time.Time
}

// BattleEntry 是对抗赛参战物。
type BattleEntry struct {
	ID           int64
	TenantID     int64
	ContestID    int64
	ProblemSeq   int32
	TeamID       int64
	Role         int16
	ArtifactRef  string
	ArtifactHash string
	VersionNo    int32
	IsActive     bool
	SubmittedAt  time.Time
}

// BattleMatch 是异步撮合产生的一场对局。
type BattleMatch struct {
	ID           int64
	TenantID     int64
	ContestID    int64
	ProblemSeq   int32
	EntryAID     int64
	EntryBID     int64
	SourceRef    string
	ScopeRef     string
	SandboxRef   string
	JudgeTaskRef string
	Result       int16
	ScoreDelta   *BattleScoreDelta
	ReplayRef    string
	Status       int16
	MatchedAt    time.Time
	FinishedAt   time.Time
	LeaseToken   string
	LeaseUntil   time.Time
	AttemptCount int32
}

// ContestArchiveClaim 是归档 worker 独占收尾阶段的内部租约,不属于公开赛事 DTO。
type ContestArchiveClaim struct {
	ID                int64
	TenantID          int64
	CreatedAt         time.Time
	ArchiveLeaseToken string
	ArchiveLeaseUntil time.Time
}

// BattleScoreDelta 是对局结算领域模型,数据库 JSONB 编解码由 row_convert 统一处理。
type BattleScoreDelta struct {
	TeamAID       int64
	TeamBID       int64
	RatingABefore float64
	RatingBBefore float64
	RatingAAfter  float64
	RatingBAfter  float64
	DeltaA        float64
	DeltaB        float64
	KFactor       float64
	Result        int16
}

// BattleRating 是对抗赛按结算顺序递推的当前积分。
type BattleRating struct {
	TenantID  int64
	ContestID int64
	TeamID    int64
	Score     float64
}

// LadderRank 是排行榜积分投影。
type LadderRank struct {
	TenantID    int64
	ContestID   int64
	TeamID      int64
	Score       float64
	SolvedCount int32
	LastSolveAt time.Time
	Rank        int32
}

// LadderSnapshot 是封榜或归档时固化的排行榜快照。
type LadderSnapshot struct {
	TenantID       int64
	ContestID      int64
	SnapshotStatus int16
	Ranking        []LadderSnapshotEntry
	GeneratedAt    time.Time
}

// LadderSnapshotEntry 是排行榜快照中固定字段的内部结构。
type LadderSnapshotEntry struct {
	TeamID      int64      `json:"team_id"`
	Score       float64    `json:"score"`
	SolvedCount int32      `json:"solved_count"`
	LastSolveAt *time.Time `json:"last_solve_at,omitempty"`
	Rank        int32      `json:"rank"`
}

// CheatRecord 是教师或管理员确认后的违规处理记录。
type CheatRecord struct {
	ID         int64
	TenantID   int64
	ContestID  int64
	TeamID     int64
	Type       int16
	Evidence   map[string]any
	Action     int16
	OperatorID int64
	CreatedAt  time.Time
}

// VulnSource 是真实漏洞外部源配置。
type VulnSource struct {
	ID           int64
	TenantID     int64
	Type         int16
	Name         string
	Config       map[string]any
	DefaultLevel int16
	Enabled      bool
	LastSyncAt   time.Time
}

// vulnSourceHTTPConfig 是来源保存与同步共用的已校验请求配置。
type vulnSourceHTTPConfig struct {
	endpoint, method, casesPath string
	timeoutSeconds              int
	headers, mapping            map[string]string
}

// VulnProblem 是漏洞题转化草稿和预验证记录。
type VulnProblem struct {
	ID                  int64
	TenantID            int64
	SourceID            int64
	ExternalRef         string
	Title               string
	Level               int16
	RuntimeMode         int16
	DraftBody           map[string]any
	PrevalidateStatus   int16
	PrevalidateDetail   map[string]any
	CompositionDigest   string
	CompositionSnapshot *contracts.SandboxCompositionSnapshot
	ContentItemID       int64
	ContentItemCode     string
	ContentItemVersion  string
	Status              int16
	UpdatedAt           time.Time
}

// ContestStatsSnapshot 是 M8 输出给聚合层的统计投影。
type ContestStatsSnapshot struct {
	ContestCount       int64
	ActiveContestCount int64
	ParticipantCount   int64
}

// StudentContestRecord 是学生个人竞赛战绩派生投影。
type StudentContestRecord struct {
	ContestID     int64
	TeamID        int64
	Score         float64
	Rank          int32
	SolvedCount   int32
	LastSolveAt   *time.Time
	ContestName   string
	ContestStatus int16
}

func (record *StudentContestRecord) applyFrozenRanking(ranking []LadderSnapshotEntry) {
	// 封榜后才首次提交的队伍尚无公开名次。
	var frozen LadderSnapshotEntry
	for _, row := range ranking {
		if row.TeamID == record.TeamID {
			frozen = row
			break
		}
	}
	record.Score, record.Rank = frozen.Score, frozen.Rank
	record.SolvedCount, record.LastSolveAt = frozen.SolvedCount, frozen.LastSolveAt
}
