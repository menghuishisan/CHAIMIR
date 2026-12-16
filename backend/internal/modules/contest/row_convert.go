// contest row_convert 文件负责 sqlc 行到 M8 领域模型的纯映射。
package contest

import (
	"fmt"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/pkg/jsonvalue"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/contest/internal/sqlcgen"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/pgtypex"
	pkgcrypto "chaimir/pkg/crypto"
	"github.com/jackc/pgx/v5/pgtype"
)

// contestFromRow 转换竞赛定义行。
func contestFromRow(row sqlcgen.GetContestRow) Contest {
	return Contest{ID: row.ID, TenantID: row.TenantID, OrganizerID: row.OrganizerID, Name: row.Name, Mode: row.Mode, MatchMode: pgtypex.Int2Value(row.MatchMode), TeamMode: row.TeamMode, SignupStart: pgtypex.FromTimestamptz(row.SignupStart), SignupEnd: pgtypex.FromTimestamptz(row.SignupEnd), StartAt: pgtypex.FromTimestamptz(row.StartAt), EndAt: pgtypex.FromTimestamptz(row.EndAt), FreezeMinutes: row.FreezeMinutes, Status: row.Status, SafetyPaused: row.SafetyPaused, SafetyPauseStartedAt: pgtypex.FromTimestamptz(row.SafetyPauseStartedAt), SafetyPauseEventID: row.SafetyPauseEventID, ArchiveLeaseToken: row.ArchiveLeaseToken, ArchiveLeaseUntil: pgtypex.FromTimestamptz(row.ArchiveLeaseUntil), CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt), UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)}
}

// problemFromRow 转换竞赛题目行。
func problemFromRow(row sqlcgen.ContestProblem, snapshot *contracts.SandboxCompositionSnapshot) (ContestProblem, error) {
	var dynamic *DynamicScoreConfig
	if row.MinScore.Valid {
		dynamic = &DynamicScoreConfig{MinScore: row.MinScore.Int32, DecayPerSolve: row.DecayPerSolve.Int32}
	}
	digest := strings.TrimSpace(pgtypex.TextValue(row.CompositionDigest))
	if (digest == "") != (snapshot == nil) {
		return ContestProblem{}, apperr.ErrContestProblemInvalid
	}
	if snapshot != nil {
		canonical, err := contracts.CanonicalSnapshotDigest(*snapshot)
		if err != nil || canonical != digest {
			return ContestProblem{}, apperr.ErrContestProblemInvalid
		}
	}
	return ContestProblem{TenantID: row.TenantID, ContestID: row.ContestID, ItemID: row.ItemID, Score: row.Score, DynamicScore: dynamic, BattleRule: pgtypex.Int2Value(row.BattleRule), Seq: row.Seq, CompositionDigest: digest, CompositionSnapshot: snapshot}, nil
}

// teamFromRows 组合队伍和成员。
func teamFromRows(row sqlcgen.Team, members []sqlcgen.TeamMember) Team {
	out := Team{ID: row.ID, TenantID: row.TenantID, ContestID: row.ContestID, Name: row.Name, InviteCode: pgtypex.TextValue(row.InviteCode), Status: row.Status}
	out.Members = make([]TeamMember, 0, len(members))
	for _, member := range members {
		out.Members = append(out.Members, teamMemberFromRow(member))
	}
	return out
}

// teamMemberFromRow 转换队员行。
func teamMemberFromRow(row sqlcgen.TeamMember) TeamMember {
	return TeamMember{TenantID: row.TenantID, TeamID: row.TeamID, AccountID: row.AccountID, MemberTenantID: row.MemberTenantID, IsLeader: row.IsLeader}
}

// contestAccessGrantFromRow 转换跨校竞赛授权行。
func contestAccessGrantFromRow(row sqlcgen.ContestAccessGrant) ContestAccessGrant {
	return ContestAccessGrant{ID: row.ID, TenantID: row.TenantID, ContestID: row.ContestID, TeamID: row.TeamID, SandboxID: row.SandboxID, MemberTenantID: row.MemberTenantID, MemberAccountID: row.MemberAccountID, Capabilities: row.Capabilities, SourceRef: row.SourceRef, GrantVersion: row.GrantVersion, Status: row.Status, ExpiresAt: pgtypex.FromTimestamptz(row.ExpiresAt)}
}

// submissionFromRow 转换解题提交行。
func submissionFromRow(row sqlcgen.SolveSubmission) (SolveSubmission, error) {
	content, err := decodeMap(row.ContentRef, apperr.ErrContestSubmissionInvalid)
	if err != nil {
		return SolveSubmission{}, err
	}
	return SolveSubmission{ID: row.ID, TenantID: row.TenantID, ContestID: row.ContestID, ProblemSeq: row.ProblemSeq, TeamID: row.TeamID, SubmitterTenantID: row.SubmitterTenantID, SubmitterID: row.SubmitterID, ContentRef: content, SourceRef: submissionSourceRef(row.ID, pgtypex.FromTimestamptz(row.SubmittedAt)), ScopeRef: submissionSourceRef(row.ID, pgtypex.FromTimestamptz(row.SubmittedAt)), JudgeTaskRef: optionalDatabaseIDRef(row.JudgeTaskID), JudgeStatus: row.JudgeStatus, Passed: row.Passed, Score: row.Score, SandboxRef: optionalDatabaseIDRef(row.SandboxID), SubmittedAt: pgtypex.FromTimestamptz(row.SubmittedAt)}, nil
}

// battleEntryFromFields 转换参战物查询投影。
func battleEntryFromFields(id, tenantID, contestID int64, problemSeq int32, teamID int64, role int16, artifactRef string, rawArtifactHash []byte, versionNo int32, isActive bool, submittedAt pgtype.Timestamptz) (BattleEntry, error) {
	artifactHash, err := pkgcrypto.SHA256HexFromBytes(rawArtifactHash)
	if err != nil {
		return BattleEntry{}, fmt.Errorf("参战物 %d 的 artifact_hash 数据异常: %w", id, err)
	}
	return BattleEntry{ID: id, TenantID: tenantID, ContestID: contestID, ProblemSeq: problemSeq, TeamID: teamID, Role: role, ArtifactRef: artifactRef, ArtifactHash: artifactHash, VersionNo: versionNo, IsActive: isActive, SubmittedAt: pgtypex.FromTimestamptz(submittedAt)}, nil
}

// battleMatchFromRow 转换对局行。
func battleMatchFromRow(row sqlcgen.GetBattleMatchRow) (BattleMatch, error) {
	return battleMatchFromFields(row.ID, row.TenantID, row.ContestID, row.ProblemSeq, row.EntryAID, row.EntryBID, row.TeamAID, row.TeamBID, row.SandboxID, row.JudgeTaskID, row.ReplayRef, row.Result, row.RatingABefore, row.RatingBBefore, row.RatingDelta, row.KFactor, row.Status, row.MatchedAt, row.FinishedAt, row.LeaseUntil, row.LeaseToken, row.AttemptCount)
}

// battleMatchFromFields 由各对局查询共有的列组装对局模型,积分从原生数值列恢复;
// 不同查询生成的行类型各自取列后都走这里,保证同一张表只有一种转换口径。
func battleMatchFromFields(id, tenantID, contestID int64, problemSeq int32, entryAID, entryBID, teamAID, teamBID int64, sandboxID, judgeTaskID pgtype.Int8, replayRef pgtype.Text, result pgtype.Int2, ratingA, ratingB, ratingDelta, kFactor pgtype.Float8, status int16, matchedAt, finishedAt, leaseUntil pgtype.Timestamptz, leaseToken string, attemptCount int32) (BattleMatch, error) {
	var delta *BattleScoreDelta
	if ratingA.Valid {
		if teamAID <= 0 || teamBID <= 0 {
			return BattleMatch{}, apperr.ErrContestBattleMatchFailed
		}
		delta = &BattleScoreDelta{TeamAID: teamAID, TeamBID: teamBID, RatingABefore: ratingA.Float64, RatingBBefore: ratingB.Float64, RatingAAfter: ratingA.Float64 + ratingDelta.Float64, RatingBAfter: ratingB.Float64 - ratingDelta.Float64, DeltaA: ratingDelta.Float64, DeltaB: -ratingDelta.Float64, KFactor: kFactor.Float64, Result: result.Int16}
	}
	sourceRef := battleSourceRef(id, pgtypex.FromTimestamptz(matchedAt))
	return BattleMatch{ID: id, TenantID: tenantID, ContestID: contestID, ProblemSeq: problemSeq, EntryAID: entryAID, EntryBID: entryBID, SourceRef: sourceRef, ScopeRef: sourceRef, SandboxRef: optionalDatabaseIDRef(sandboxID), JudgeTaskRef: optionalDatabaseIDRef(judgeTaskID), Result: pgtypex.Int2Value(result), ScoreDelta: delta, ReplayRef: pgtypex.TextValue(replayRef), Status: status, MatchedAt: pgtypex.FromTimestamptz(matchedAt), FinishedAt: pgtypex.FromTimestamptz(finishedAt), LeaseToken: leaseToken, LeaseUntil: pgtypex.FromTimestamptz(leaseUntil), AttemptCount: attemptCount}, nil
}

// battleMatchFromReplayRow 转换回放时间窗行,与普通对局转换共享同一事实投影。
func battleMatchFromReplayRow(row sqlcgen.ListBattleReplayMatchesForTeamRow) (BattleMatch, error) {
	return battleMatchFromFields(row.ID, row.TenantID, row.ContestID, row.ProblemSeq, row.EntryAID, row.EntryBID, row.TeamAID, row.TeamBID, row.SandboxID, row.JudgeTaskID, row.ReplayRef, row.Result, row.RatingABefore, row.RatingBBefore, row.RatingDelta, row.KFactor, row.Status, row.MatchedAt, row.FinishedAt, pgtype.Timestamptz{}, "", 0)
}

func optionalDatabaseIDRef(value pgtype.Int8) string {
	if !value.Valid || value.Int64 <= 0 {
		return ""
	}
	return ids.Format(value.Int64)
}

// ladderFromRow 转换排行榜行。
func ladderFromRow(row sqlcgen.ContestLadder) LadderRank {
	return LadderRank{TenantID: row.TenantID, ContestID: row.ContestID, TeamID: row.TeamID, Score: row.Score, SolvedCount: row.SolvedCount, LastSolveAt: pgtypex.FromTimestamptz(row.LastSolveAt), Rank: row.Rank}
}

// ladderSnapshotFromRow 转换封榜或归档排行榜快照行。
func ladderSnapshotFromRow(row sqlcgen.GetLadderSnapshotRow) (LadderSnapshot, error) {
	items, err := decodeLadderSnapshotEntries(row.Ranking, apperr.ErrContestInvalid)
	if err != nil {
		return LadderSnapshot{}, err
	}
	return LadderSnapshot{TenantID: row.TenantID, ContestID: row.ContestID, SnapshotStatus: row.SnapshotStatus, Ranking: items, GeneratedAt: pgtypex.FromTimestamptz(row.GeneratedAt)}, nil
}

// ladderSnapshotEntryJSON 是 JSONB 中保存的快照结构,雪花 ID 使用字符串。
type ladderSnapshotEntryJSON struct {
	TeamID      string     `json:"team_id"`
	Score       float64    `json:"score"`
	SolvedCount int32      `json:"solved_count"`
	LastSolveAt *time.Time `json:"last_solve_at,omitempty"`
	Rank        int32      `json:"rank"`
}

// decodeLadderSnapshotEntries 严格解析快照并把公开字符串 ID 转回内部 int64。
func decodeLadderSnapshotEntries(raw []byte, invalid *apperr.Error) ([]LadderSnapshotEntry, error) {
	if len(raw) == 0 {
		return []LadderSnapshotEntry{}, nil
	}
	var encoded []ladderSnapshotEntryJSON
	if err := jsonvalue.DecodeKnownFields(raw, &encoded); err != nil {
		return nil, invalid.WithCause(err)
	}
	out := make([]LadderSnapshotEntry, 0, len(encoded))
	for _, entry := range encoded {
		teamID, ok := ids.Parse(entry.TeamID)
		if !ok {
			return nil, invalid
		}
		out = append(out, LadderSnapshotEntry{TeamID: teamID, Score: entry.Score, SolvedCount: entry.SolvedCount, LastSolveAt: entry.LastSolveAt, Rank: entry.Rank})
	}
	return out, nil
}

// ladderSnapshotEntriesJSON 把内部快照转换为 JSONB 的稳定字符串 ID 结构。
func ladderSnapshotEntriesJSON(entries []LadderSnapshotEntry) []ladderSnapshotEntryJSON {
	out := make([]ladderSnapshotEntryJSON, 0, len(entries))
	for _, entry := range entries {
		out = append(out, ladderSnapshotEntryJSON{TeamID: ids.Format(entry.TeamID), Score: entry.Score, SolvedCount: entry.SolvedCount, LastSolveAt: entry.LastSolveAt, Rank: entry.Rank})
	}
	return out
}

// cheatFromRow 转换违规记录行。
func cheatFromRow(row sqlcgen.CheatRecord) (CheatRecord, error) {
	evidence, err := decodeMap(row.Evidence, apperr.ErrContestCheatInvalid)
	if err != nil {
		return CheatRecord{}, err
	}
	return CheatRecord{ID: row.ID, TenantID: row.TenantID, ContestID: row.ContestID, TeamID: row.TeamID, Type: row.Type, Evidence: evidence, Action: row.Action, OperatorID: pgtypex.Int8Value(row.OperatorID), CreatedAt: pgtypex.FromTimestamptz(row.CreatedAt)}, nil
}

// vulnSourceFromRow 转换漏洞源行。
func vulnSourceFromRow(row sqlcgen.VulnSource) (VulnSource, error) {
	cfg, err := decodeMap(row.Config, apperr.ErrContestVulnSourceInvalid)
	if err != nil {
		return VulnSource{}, err
	}
	return VulnSource{ID: row.ID, TenantID: pgtypex.Int8Value(row.TenantID), Type: row.Type, Name: row.Name, Config: cfg, DefaultLevel: row.DefaultLevel, Enabled: row.Enabled, LastSyncAt: pgtypex.FromTimestamptz(row.LastSyncAt)}, nil
}

// vulnProblemFromRow 转换漏洞题草稿行。
func vulnProblemFromRow(row sqlcgen.VulnProblem, snapshot *contracts.SandboxCompositionSnapshot) (VulnProblem, error) {
	body, err := decodeMap(row.DraftBody, apperr.ErrContestVulnProblemInvalid)
	if err != nil {
		return VulnProblem{}, err
	}
	detail, err := decodeMap(row.PrevalidateDetail, apperr.ErrContestVulnProblemInvalid)
	if err != nil {
		return VulnProblem{}, err
	}
	digest := strings.TrimSpace(pgtypex.TextValue(row.CompositionDigest))
	if (digest == "") != (snapshot == nil) {
		return VulnProblem{}, apperr.ErrContestVulnProblemInvalid
	}
	if snapshot != nil {
		canonical, err := contracts.CanonicalSnapshotDigest(*snapshot)
		if err != nil || canonical != digest {
			return VulnProblem{}, apperr.ErrContestVulnProblemInvalid
		}
	}
	status := VulnProblemStatusDraft
	if row.ContentItemID.Valid {
		status = VulnProblemStatusFinalized
	}
	return VulnProblem{ID: row.ID, TenantID: row.TenantID, SourceID: pgtypex.Int8Value(row.SourceID), ExternalRef: pgtypex.TextValue(row.ExternalRef), Title: row.Title, Level: row.Level, RuntimeMode: row.RuntimeMode, DraftBody: body, PrevalidateStatus: row.PrevalidateStatus, PrevalidateDetail: detail, CompositionDigest: digest, CompositionSnapshot: snapshot, ContentItemID: pgtypex.Int8Value(row.ContentItemID), Status: status, UpdatedAt: pgtypex.FromTimestamptz(row.UpdatedAt)}, nil
}

// recordFromRow 转换个人竞赛记录行。
func recordFromRow(row sqlcgen.ListStudentContestRecordsRow) StudentContestRecord {
	return StudentContestRecord{ContestID: row.ContestID, TeamID: row.TeamID, Score: row.Score, Rank: row.Rank, SolvedCount: row.SolvedCount, LastSolveAt: pgtypex.PtrFromTimestamptz(row.LastSolveAt), ContestName: row.ContestName, ContestStatus: row.ContestStatus}
}

// decodeMap 解析 JSONB 对象,空值按空对象处理。
func decodeMap(raw []byte, invalid *apperr.Error) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	out, err := jsonx.ObjectMapStrict(raw)
	if err != nil {
		return nil, invalid.WithCause(err)
	}
	return out, nil
}
