package contest

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/tenant"
	"chaimir/pkg/apperr"
	"chaimir/pkg/snowflake"
	"chaimir/pkg/terminal"
	"crypto/sha256"

	"github.com/jackc/pgx/v5"
)

type battleBindingStore struct {
	Store
	TxStore
	problem    ContestProblem
	binding    bool
	stagedTask string
	leaseLost  bool
	writeErr   error
	failed     bool
}

func (s *battleBindingStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	if s.binding {
		return errors.New("started a separate transaction inside M3 binding")
	}
	return fn(ctx, s)
}

func (s *battleBindingStore) JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if !s.binding || tenantID != 5 {
		return errors.New("did not borrow the M3 tenant transaction")
	}
	return fn(ctx, s)
}

func (*battleBindingStore) GetContest(context.Context, int64, int64) (Contest, error) {
	return Contest{OrganizerID: 7}, nil
}

func (s *battleBindingStore) GetContestProblem(context.Context, int64, int64) (ContestProblem, error) {
	return s.problem, nil
}

func (*battleBindingStore) GetBattleEntry(context.Context, int64, int64) (BattleEntry, error) {
	return BattleEntry{Role: BattleRoleStrategy}, nil
}

func (s *battleBindingStore) StartBattleMatch(_ context.Context, tenantID, id int64, sandbox, task, token string) (BattleMatch, bool, error) {
	if !s.binding || tenantID != 5 || id != 17 || sandbox != "31" || task != "41" || token != "worker" {
		return BattleMatch{}, false, errors.New("binding lost execution identity or escaped M3 transaction")
	}
	if s.leaseLost || s.writeErr != nil {
		return BattleMatch{}, false, s.writeErr
	}
	s.stagedTask = task
	return BattleMatch{JudgeTaskRef: task}, true, nil
}

func (s *battleBindingStore) FailBattleMatchStart(context.Context, int64, int64, string) (BattleMatch, bool, error) {
	s.failed = true
	return BattleMatch{}, true, nil
}

type battleBindingSandbox struct {
	contracts.SandboxService
	restores int
	recycled bool
}

func (*battleBindingSandbox) CreateSandbox(context.Context, contracts.SandboxCreateRequest) (contracts.SandboxInfo, error) {
	return contracts.SandboxInfo{SandboxID: 31}, nil
}

func (*battleBindingSandbox) GetSandbox(context.Context, int64, int64) (contracts.SandboxInfo, error) {
	return contracts.SandboxInfo{Status: contracts.SandboxStatusReady, Phase: contracts.SandboxPhaseFullyReady}, nil
}

func (s *battleBindingSandbox) RestoreSandboxArchive(context.Context, contracts.SandboxArchiveRestoreRequest) error {
	s.restores++
	return nil
}

func (s *battleBindingSandbox) RecycleByScopeRef(context.Context, contracts.SandboxRecycleRequest) error {
	s.recycled = true
	return nil
}

type battleBindingJudge struct {
	contracts.JudgeService
	submit func(context.Context, contracts.JudgeSubmitRequest, func(context.Context, contracts.JudgeTaskInfo) error) (contracts.JudgeTaskInfo, error)
}

func (j battleBindingJudge) SubmitBoundJudgeTask(ctx context.Context, req contracts.JudgeSubmitRequest, bind func(context.Context, contracts.JudgeTaskInfo) error) (contracts.JudgeTaskInfo, error) {
	return j.submit(ctx, req, bind)
}

func TestBattleJudgeBindingOwnsCompensationDecision(t *testing.T) {
	snapshot := contracts.SandboxCompositionSnapshot{Workspace: []byte(`{"directory":"/workspace"}`), Spec: contracts.SandboxCompositionSpec{
		ID: "battle", AccessProfile: contracts.SandboxAccessContestBattle,
		Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: "evm", ImageVersion: "1"}},
	}, Runtimes: []contracts.CompiledRuntimeSnapshot{{InstanceCode: "chain", RuntimeID: 1, ImageID: 2, Code: "evm", ImageVersion: "1", AdapterSpec: []byte(`{"pods":[]}`)}}}
	digest, err := contracts.CanonicalSnapshotDigest(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Digest = digest
	match := BattleMatch{ID: 17, TenantID: 5, SourceRef: "contest:2026:battle:17", ScopeRef: "contest:2026:battle:17", LeaseToken: "worker"}
	submitErr, writeErr := errors.New("opening judge transaction failed"), errors.New("binding write failed")
	rollbackErr := errors.New("binding rollback failed")
	for _, tc := range []struct {
		name      string
		submitErr error
		leaseLost bool
		writeErr  error
		rollback  error
		commitErr error
		committed bool
		wantErr   error
	}{
		{name: "confirmed", committed: true},
		{name: "pre-binding rejection", submitErr: apperr.ErrJudgeSubmitInvalid, wantErr: apperr.ErrJudgeSubmitInvalid},
		{name: "pre-binding transaction failed", submitErr: submitErr, wantErr: submitErr},
		{name: "lost lease", leaseLost: true},
		{name: "lost lease with rollback error", leaseLost: true, rollback: rollbackErr, wantErr: rollbackErr},
		{name: "binding write failed", writeErr: writeErr, wantErr: writeErr},
		{name: "commit explicitly rolled back", commitErr: pgx.ErrTxCommitRollback, wantErr: pgx.ErrTxCommitRollback},
		{name: "confirmation lost after commit", committed: true, commitErr: db.ErrCommitOutcomeUnknown, wantErr: db.ErrCommitOutcomeUnknown},
		{name: "confirmation lost without commit", commitErr: db.ErrCommitOutcomeUnknown, wantErr: db.ErrCommitOutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &battleBindingStore{problem: ContestProblem{ItemCode: "battle", ItemVersion: "1", CompositionDigest: digest, CompositionSnapshot: &snapshot}, leaseLost: tc.leaseLost, writeErr: tc.writeErr}
			sandbox := &battleBindingSandbox{}
			var committedTask string
			judge := battleBindingJudge{submit: func(ctx context.Context, req contracts.JudgeSubmitRequest, bind func(context.Context, contracts.JudgeTaskInfo) error) (contracts.JudgeTaskInfo, error) {
				if sandbox.restores != 2 || req.SourceRef != match.SourceRef || req.TargetSandboxRef != "31" || req.SubmitterTenantID != match.TenantID || req.SubmitterID != 7 || req.SandboxCompositionDigest != digest {
					t.Fatalf("submitted before preparation or lost ownership: %+v", req)
				}
				if tc.submitErr != nil {
					return contracts.JudgeTaskInfo{}, tc.submitErr
				}
				task := contracts.JudgeTaskInfo{TaskID: 41}
				store.binding = true
				err := bind(ctx, task)
				store.binding = false
				if err != nil {
					if tc.rollback != nil {
						err = errors.Join(err, tc.rollback)
					}
					return contracts.JudgeTaskInfo{}, err
				}
				if tc.committed {
					committedTask = store.stagedTask
				}
				if tc.commitErr != nil {
					return contracts.JudgeTaskInfo{}, tc.commitErr
				}
				return task, nil
			}}
			svc := &Service{store: store, sandbox: sandbox, judge: judge, cfg: config.ContestConfig{BattleSandboxReadyTimeoutSeconds: 1, BattleSandboxReadyPollIntervalMs: 1}}
			err := svc.executeBattleMatchWithLease(context.Background(), match)
			if !errors.Is(err, tc.wantErr) || store.failed || sandbox.recycled || (committedTask == "41") != tc.committed {
				t.Fatalf("err=%v, failed=%t, recycled=%t, committed binding=%q", err, store.failed, sandbox.recycled, committedTask)
			}
		})
	}
}

type terminalGrantTx struct {
	TxStore
	grant ContestAccessGrant
}

func (tx terminalGrantTx) FindContestAccessGrantForSubject(context.Context, int64, int64, int64) (ContestAccessGrant, error) {
	return tx.grant, nil
}

type terminalGrantStore struct {
	Store
	tx terminalGrantTx
}

func (s terminalGrantStore) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s.tx)
}

type terminalGrantSandbox struct {
	contracts.SandboxService
	calls               int
	access              contracts.SandboxPrincipalRequest
	toolCode, proxyPath string
}

func (s *terminalGrantSandbox) AttachSandboxTerminal(_ context.Context, access contracts.SandboxPrincipalRequest, _ contracts.SandboxTerminalTarget, _ io.Reader, _ io.Writer, _ terminal.SizeQueue) error {
	s.calls++
	s.access = access
	return nil
}

func (s *terminalGrantSandbox) ToolProxyTargetForPrincipal(_ context.Context, access contracts.SandboxPrincipalRequest, toolCode, proxyPath string) (*url.URL, error) {
	s.calls++
	s.access, s.toolCode, s.proxyPath = access, toolCode, proxyPath
	return &url.URL{Scheme: "http", Host: "service-api.sandbox-4.svc.cluster.local:8000"}, nil
}

func TestContestToolProxyPassesPathAfterGrantChecks(t *testing.T) {
	grant := ContestAccessGrant{ID: 3, GrantVersion: 7, TenantID: 9, SandboxID: 4, SourceRef: "contest:2026:problem:2:team:5:0123456789abcdef", MemberTenantID: 5, MemberAccountID: 6, Status: contestAccessGrantActive, ExpiresAt: time.Now().Add(time.Hour), Capabilities: []string{contestSandboxCapabilityWebTools}}
	for _, mode := range []string{"active", "revoked", "expired", "missing-capability"} {
		t.Run(mode, func(t *testing.T) {
			current := grant
			switch mode {
			case "revoked":
				current.Status = contestAccessGrantRevoked
			case "expired":
				current.ExpiresAt = time.Now().Add(-time.Hour)
			case "missing-capability":
				current.Capabilities = nil
			}
			sandbox := &terminalGrantSandbox{}
			svc := &Service{store: terminalGrantStore{tx: terminalGrantTx{grant: current}}, sandbox: sandbox}
			ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: grant.MemberTenantID, AccountID: grant.MemberAccountID})
			access, target, err := svc.ContestSandboxToolProxyTarget(ctx, 4, "browser", "/api/v2/blocks")
			if mode != "active" {
				if err == nil || sandbox.calls != 0 {
					t.Fatalf("invalid grant reached M2: err=%v calls=%d", err, sandbox.calls)
				}
				return
			}
			if err != nil || target == nil || sandbox.calls != 1 || sandbox.toolCode != "browser" || sandbox.proxyPath != "/api/v2/blocks" || sandbox.access != access {
				t.Fatalf("proxy request lost its path or access: target=%v err=%v sandbox=%+v", target, err, sandbox)
			}
		})
	}
}

func TestContestTerminalRechecksGrantAfterSessionBinding(t *testing.T) {
	grant := ContestAccessGrant{ID: 3, GrantVersion: 7, TenantID: 9, SandboxID: 4, SourceRef: "contest:2026:problem:2:team:5:0123456789abcdef", MemberTenantID: 5, MemberAccountID: 6, Status: contestAccessGrantActive, ExpiresAt: time.Now().Add(time.Hour), Capabilities: []string{contestSandboxCapabilityTerminal}}
	access := contracts.SandboxPrincipalRequest{TenantID: grant.TenantID, SandboxID: grant.SandboxID, SourceRef: grant.SourceRef, Principal: contracts.SandboxAccessPrincipal{AuthorizationID: grant.ID, AuthorizationRevision: grant.GrantVersion, SubjectTenantID: grant.MemberTenantID, SubjectAccountID: grant.MemberAccountID, SourceRef: grant.SourceRef}}
	for _, scenario := range []struct {
		name       string
		current    ContestAccessGrant
		wantAttach bool
	}{
		{name: "same grant", current: grant, wantAttach: true},
		{name: "revoked", current: func() ContestAccessGrant { value := grant; value.Status = contestAccessGrantRevoked; return value }()},
		{name: "new grant version", current: func() ContestAccessGrant { value := grant; value.GrantVersion++; return value }()},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			sandbox := &terminalGrantSandbox{}
			svc := &Service{store: terminalGrantStore{tx: terminalGrantTx{grant: scenario.current}}, sandbox: sandbox}
			ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: grant.MemberTenantID, AccountID: grant.MemberAccountID})
			err := svc.AttachContestSandboxTerminal(ctx, access, contracts.SandboxTerminalTarget{}, nil, io.Discard, nil)
			if scenario.wantAttach {
				if err != nil || sandbox.calls != 1 || sandbox.access != access {
					t.Fatalf("valid grant did not attach: err=%v calls=%d", err, sandbox.calls)
				}
			} else if err == nil || sandbox.calls != 0 {
				t.Fatalf("stale grant reached M2: err=%v calls=%d", err, sandbox.calls)
			}
		})
	}
}

type replaySettlementStore struct {
	Store
	TxStore
	current, staged                 BattleMatch
	txs, rankWrites                 int
	settleErr, rankErr, deliveryErr error
	commit, concurrentWinner        bool
	cancel                          context.CancelFunc
}

func (s *replaySettlementStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if tenantID != s.current.TenantID {
		return errors.New("wrong organizer tenant")
	}
	s.txs++
	if s.txs == 2 && s.concurrentWinner {
		s.current.Status = BattleMatchStatusDone
		s.current.ReplayRef = "s3://replays/winner.json"
	}
	if err := fn(ctx, s); err != nil || s.txs != 2 {
		return err
	}
	if s.cancel != nil {
		s.cancel()
		return ctx.Err()
	}
	if s.commit {
		s.current = s.staged
	}
	return s.settleErr
}
func (s *replaySettlementStore) LockBattleMatchByJudgeTask(_ context.Context, tenantID int64, task string) (BattleMatch, error) {
	if tenantID != s.current.TenantID || task != s.current.JudgeTaskRef {
		return BattleMatch{}, errors.New("wrong task identity")
	}
	return s.current, nil
}
func (*replaySettlementStore) GetContestProblem(context.Context, int64, int64) (ContestProblem, error) {
	return ContestProblem{BattleRule: BattleRuleAttackDefense}, nil
}
func (*replaySettlementStore) GetBattleEntry(_ context.Context, _ int64, id int64) (BattleEntry, error) {
	role := BattleRoleAttack
	if id == 22 {
		role = BattleRoleDefense
	}
	return BattleEntry{TeamID: id, Role: role}, nil
}
func (*replaySettlementStore) GetLadderByTeam(context.Context, int64, int64, int64) (LadderRank, error) {
	return LadderRank{Score: 1000}, nil
}
func (s *replaySettlementStore) FinishBattleMatch(_ context.Context, match BattleMatch) (BattleMatch, error) {
	match.Status = BattleMatchStatusDone
	s.staged = match
	return match, nil
}
func (s *replaySettlementStore) UpsertLadder(_ context.Context, rank LadderRank) (LadderRank, error) {
	s.rankWrites++
	return rank, s.rankErr
}
func (*replaySettlementStore) RefreshContestRanks(context.Context, int64, int64) error { return nil }
func (s *replaySettlementStore) ClaimBattleMatchFinalization(context.Context, int64, int64, string, time.Time) (bool, error) {
	return false, s.deliveryErr
}

type replaySettlementJudge struct {
	contracts.JudgeService
	task contracts.JudgeTaskInfo
}

func (j replaySettlementJudge) GetJudgeTask(context.Context, int64, int64) (contracts.JudgeTaskInfo, error) {
	return j.task, nil
}

type replayTraceKey struct{}
type replaySettlementObjects struct {
	uploaded, deleted []string
	putErr, deleteErr error
	cleanupContextOK  bool
}

func (s *replaySettlementObjects) Put(_ context.Context, bucket, key string, body io.Reader, size int64, _ string) error {
	raw, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if int64(len(raw)) != size {
		return errors.New("incorrect archive size")
	}
	ref, err := storage.ObjectRefString(bucket, key)
	if err != nil {
		return err
	}
	s.uploaded = append(s.uploaded, ref)
	return s.putErr
}
func (s *replaySettlementObjects) Delete(ctx context.Context, bucket, key string) error {
	ref, err := storage.ObjectRefString(bucket, key)
	if err != nil {
		return err
	}
	_, bounded := ctx.Deadline()
	s.cleanupContextOK = bounded && ctx.Err() == nil && ctx.Value(replayTraceKey{}) == "trace"
	s.deleted = append(s.deleted, ref)
	return s.deleteErr
}
func TestBattleReplaySettlementOwnsCandidate(t *testing.T) {
	rollback, upload, cleanup, delivery := errors.New("rollback"), errors.New("upload interrupted"), errors.New("delete failed"), errors.New("delivery failed")
	for _, tc := range []struct {
		name                                                          string
		settleErr, rankErr, uploadErr, cleanupErr, deliveryErr        error
		commit, concurrentWinner, alreadyFinished, cancel, wantDelete bool
	}{
		{name: "confirmed adoption", commit: true},
		{name: "explicit rollback", settleErr: pgx.ErrTxCommitRollback, wantDelete: true},
		{name: "cancel before commit", cancel: true, wantDelete: true},
		{name: "unknown committed", settleErr: db.ErrCommitOutcomeUnknown, commit: true},
		{name: "unknown uncommitted", settleErr: db.ErrCommitOutcomeUnknown},
		{name: "winner adopted other candidate", concurrentWinner: true, wantDelete: true},
		{name: "winner with unrelated unknown commit", concurrentWinner: true, settleErr: db.ErrCommitOutcomeUnknown, wantDelete: true},
		{name: "already registered", alreadyFinished: true},
		{name: "already registered recheck failed", alreadyFinished: true, settleErr: rollback},
		{name: "rank failure rolls back replay", rankErr: rollback, wantDelete: true},
		{name: "compensation failure keeps both errors", settleErr: rollback, cleanupErr: cleanup, wantDelete: true},
		{name: "delivery failure preserves committed replay", commit: true, deliveryErr: delivery},
		{name: "upload failure", uploadErr: upload, wantDelete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), replayTraceKey{}, "trace"))
			defer cancel()
			const sourceRef = "contest:2026:battle:17"
			match := BattleMatch{ID: 17, TenantID: 5, ContestID: 2026, ProblemID: 3, EntryAID: 21, EntryBID: 22, SourceRef: sourceRef, JudgeTaskRef: "41", ScopeRef: sourceRef, Status: BattleMatchStatusRunning}
			if tc.alreadyFinished {
				match.Status, match.ReplayRef = BattleMatchStatusDone, "s3://replays/registered.json"
			}
			store := &replaySettlementStore{current: match, settleErr: tc.settleErr, rankErr: tc.rankErr, commit: tc.commit, concurrentWinner: tc.concurrentWinner, deliveryErr: tc.deliveryErr}
			if tc.cancel {
				store.cancel = cancel
			}
			objects := &replaySettlementObjects{putErr: tc.uploadErr, deleteErr: tc.cleanupErr}
			generator, err := snowflake.NewNode(1)
			if err != nil {
				t.Fatal(err)
			}
			judge := replaySettlementJudge{task: contracts.JudgeTaskInfo{SourceRef: sourceRef, Status: contracts.JudgeTaskStatusDone, Result: contracts.JudgeTaskResult{Passed: true, Replay: contracts.JudgeReplayTrace{Actions: []contracts.JudgeReplayAction{{Seq: 1, Op: "send"}}}}}}
			svc := &Service{store: store, ids: generator, judge: judge, replayStore: objects, replayBucket: "replays", cleanupTimeout: time.Second, cfg: config.ContestConfig{BattleELOKFactor: 32, BattleELOInitialScore: 1000, MatchmakerLeaseDurationMs: 1000}}
			err = svc.HandleBattleJudgeCompleted(ctx, contracts.JudgeCompletedEvent{TenantID: 5, TaskID: 41, SourceRef: sourceRef})
			causes := []error{tc.settleErr, tc.rankErr, tc.uploadErr, tc.cleanupErr, tc.deliveryErr}
			if tc.cancel {
				causes = append(causes, context.Canceled)
			}
			if wantErr := errors.Join(causes...); (err != nil) != (wantErr != nil) {
				t.Fatalf("err=%v, want %v", err, wantErr)
			}
			for _, cause := range causes {
				if cause != nil && !errors.Is(err, cause) {
					t.Errorf("lost cause %v in %v", cause, err)
				}
			}
			if tc.alreadyFinished && len(objects.uploaded) != 0 || !tc.alreadyFinished && len(objects.uploaded) != 1 {
				t.Fatalf("unexpected uploads: %v", objects.uploaded)
			}
			if tc.wantDelete {
				if !slices.Equal(objects.deleted, objects.uploaded) || !objects.cleanupContextOK {
					t.Fatalf("cleanup must delete only the candidate with live bounded context: %+v", objects)
				}
			} else if len(objects.deleted) != 0 {
				t.Fatalf("unexpected deletes: %v", objects.deleted)
			}
			if tc.commit && (store.current.Status != BattleMatchStatusDone || store.current.ReplayRef != objects.uploaded[0] || store.rankWrites != 2) {
				t.Fatalf("committed replay or standings lost: %+v", store)
			}
			if (tc.concurrentWinner || tc.alreadyFinished) && store.rankWrites != 0 {
				t.Fatal("duplicate settlement changed standings")
			}
		})
	}
}

func TestChainTargetSelectionUsesEnvironmentInstances(t *testing.T) {
	for _, tc := range []struct {
		name      string
		instances []string
		raw       map[string]any
		want      string
	}{
		{name: "unique-chain", instances: []string{"only"}, want: "only"},
		{name: "multi-chain", instances: []string{"a", "b"}, raw: map[string]any{"runtime_instance": "b"}, want: "b"},
		{name: "reordered", instances: []string{"b", "a"}, raw: map[string]any{"runtime_instance": "b"}, want: "b"},
		{name: "no-chain"},
		{name: "ambiguous", instances: []string{"a", "b"}},
		{name: "unknown", instances: []string{"only"}, raw: map[string]any{"runtime_instance": "other"}},
		{name: "null", instances: []string{"only"}, raw: map[string]any{"runtime_instance": nil}},
		{name: "blank", instances: []string{"only"}, raw: map[string]any{"runtime_instance": " "}},
		{name: "number", instances: []string{"only"}, raw: map[string]any{"runtime_instance": 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := contracts.ChainRuntimeInstance(tc.raw, tc.instances)
			if tc.want != "" {
				if err != nil || got != tc.want {
					t.Fatalf("got=%q err=%v want=%q", got, err, tc.want)
				}
			} else if err == nil {
				t.Fatalf("invalid target accepted: %q", got)
			}
		})
	}
	spec := contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "actual"}}}
	if got, err := contracts.ChainRuntimeInstance(nil, spec.RuntimeInstances()); err != nil || got != "actual" {
		t.Fatalf("workspace still selects chain: %q %v", got, err)
	}
}

type explicitChainSandbox struct {
	contracts.SandboxService
	queries []contracts.SandboxChainQueryRequest
}

func (s *explicitChainSandbox) ChainQuery(_ context.Context, req contracts.SandboxChainQueryRequest) (map[string]any, error) {
	s.queries = append(s.queries, req)
	return map[string]any{"balance": 7}, nil
}

func TestVulnChainExecutionUsesDeclaredTarget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		instances []string
		target    any
		explicit  bool
		want      string
	}{
		{name: "unique", instances: []string{"a"}, want: "a"},
		{name: "explicit-multi", instances: []string{"a", "b"}, target: "b", explicit: true, want: "b"},
		{name: "multi-missing", instances: []string{"a", "b"}},
		{name: "foreign-target", instances: []string{"a"}, target: "foreign", explicit: true},
		{name: "zero-chain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := &explicitChainSandbox{}
			service := &Service{sandbox: engine}
			step := map[string]any{"op": "query", "target": "balance"}
			if tc.explicit {
				step["runtime_instance"] = tc.target
			}
			err := service.runVulnChainStep(context.Background(), 5, 13, "validation:9", tc.instances, step)
			if tc.want == "" {
				if !errors.Is(err, apperr.ErrContestVulnProblemInvalid) || len(engine.queries) != 0 {
					t.Fatalf("invalid target executed: err=%v queries=%v", err, engine.queries)
				}
				return
			}
			if err != nil || len(engine.queries) != 1 || engine.queries[0].RuntimeInstance != tc.want || engine.queries[0].SourceRef != "validation:9" {
				t.Fatalf("wrong execution target or scope: err=%v queries=%v", err, engine.queries)
			}
		})
	}
}

func TestVulnValidationRejectsLaterInvalidTargetBeforeCreatingEnvironment(t *testing.T) {
	for _, bad := range []string{"positive_steps", "assertions"} {
		t.Run(bad, func(t *testing.T) {
			body := map[string]any{
				"positive_steps": []any{map[string]any{"op": "query", "target": "balance"}},
				"assertions":     []any{map[string]any{"target": "balance", "op": "eq", "value": 7}},
			}
			body[bad] = append(body[bad].([]any), map[string]any{"runtime_instance": "foreign", "target": "balance", "op": "eq", "value": 7})
			snapshot := contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "actual"}}}}
			// No ID generator or engine is installed: even creating a cleanup scope is forbidden on invalid input.
			_, err := (&Service{}).runVulnValidationCase(context.Background(), 5, 7, VulnProblem{ID: 9, DraftBody: body}, snapshot, "positive", true)
			if !errors.Is(err, apperr.ErrContestVulnProblemInvalid) {
				t.Fatalf("invalid later target accepted: %v", err)
			}
		})
	}
}

func TestVulnValidationRejectsMalformedProgramBeforeResources(t *testing.T) {
	for _, tc := range []struct {
		name, group string
		item        map[string]any
	}{
		{"unknown-step", "positive_steps", map[string]any{"op": "transfer"}},
		{"missing-query-target", "positive_steps", map[string]any{"op": "query"}},
		{"numeric-query-target", "positive_steps", map[string]any{"op": "query", "target": 7}},
		{"malformed-payload", "positive_steps", map[string]any{"op": "tx", "payload": "discarded"}},
		{"null-payload", "positive_steps", map[string]any{"op": "deploy", "payload": nil}},
		{"unknown-assertion", "assertions", map[string]any{"target": "balance", "op": "approximately", "value": 7}},
		{"missing-value", "assertions", map[string]any{"target": "balance", "op": "eq"}},
		{"numeric-label", "assertions", map[string]any{"target": "balance", "op": "exists", "label": 7}},
	} {
		for _, positive := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/positive=%t", tc.name, positive), func(t *testing.T) {
				body := map[string]any{
					"positive_steps": []any{map[string]any{"op": "deploy", "payload": map[string]any{}}},
					"assertions":     []any{map[string]any{"target": "balance", "op": "eq", "value": 7}},
				}
				body[tc.group] = append(body[tc.group].([]any), tc.item)
				snapshot := contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "actual"}}}}
				_, err := (&Service{}).runVulnValidationCase(context.Background(), 5, 7, VulnProblem{ID: 9, DraftBody: body}, snapshot, "validation", positive)
				if !errors.Is(err, apperr.ErrContestVulnProblemInvalid) {
					t.Fatalf("malformed program reached resources: %v", err)
				}
				body["judge_config"] = map[string]any{"judger_code": "chain", "max_score": 100}
				body["composition"] = map[string]any{"id": "validation", "runtimes": []any{map[string]any{"instance_code": "actual", "runtime_code": "evm", "image_version": "1"}}}
				if _, err := vulnPrevalidateSpec(body); !errors.Is(err, apperr.ErrContestVulnProblemInvalid) {
					t.Fatalf("malformed program reached compilation: %v", err)
				}
			})
		}
	}
}

func TestForkIdentityUsesDeclaredLinkSource(t *testing.T) {
	for _, workspace := range []string{"unrelated", "history", ""} {
		t.Run(workspace, func(t *testing.T) {
			fork := contracts.CompositionRuntimeRef{InstanceCode: "fork"}
			history := contracts.CompositionRuntimeRef{InstanceCode: "history", Params: map[string]any{
				"history_block_number": "12", "history_block_hash": "0x" + strings.Repeat("a", 64), "history_state_root": "0x" + strings.Repeat("b", 64), "history_chain_id": "1",
			}}
			link := contracts.CompositionLink{SourceComponent: "fork", SourceEndpoint: "rpc", TargetComponent: "history", TargetEndpoint: "rpc", Protocol: "http", RequiredAtStart: true, AccessScope: "sandbox", ConfigBinding: "env:CHAIMIR_EVM_FORK_RPC_URL"}
			spec := contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{history, fork}, Links: []contracts.CompositionLink{link}}
			if err := bindVulnForkIdentity(&spec, map[string]any{"fork_block": 12}); err != nil {
				t.Fatal(err)
			}
			if spec.Runtimes[1].Params["fork_chain_id"] != "1" || spec.Runtimes[0].Params["fork_chain_id"] != nil {
				t.Fatalf("wrong identity owner: %+v", spec.Runtimes)
			}
			for _, mode := range []string{"duplicate", "foreign", "self", "conflicting"} {
				candidate := spec
				candidate.Links = append([]contracts.CompositionLink(nil), spec.Links...)
				candidate.Runtimes = append([]contracts.CompositionRuntimeRef(nil), spec.Runtimes...)
				candidate.Runtimes[1].Params = map[string]any{"preserved": true}
				switch mode {
				case "duplicate":
					candidate.Links = append(candidate.Links, link)
				case "foreign":
					candidate.Links[0].SourceComponent = "foreign"
				case "self":
					candidate.Links[0].TargetComponent = "fork"
				case "conflicting":
					candidate.Runtimes[1].Params["fork_chain_id"] = "2"
				}
				if err := bindVulnForkIdentity(&candidate, map[string]any{"fork_block": 12}); !errors.Is(err, errVulnForkInvalid) {
					t.Fatalf("%s accepted: %v", mode, err)
				}
				if len(candidate.Runtimes[1].Params) != 1 && mode != "conflicting" || mode == "conflicting" && len(candidate.Runtimes[1].Params) != 2 {
					t.Fatalf("failed binding partially wrote identity: %s %+v", mode, candidate.Runtimes[1].Params)
				}
			}
		})
	}
}

type draftMaterialObjects map[string]string

func (draftMaterialObjects) BucketAttach() string { return "attach" }
func (m draftMaterialObjects) Get(_ context.Context, bucket, key string) (io.ReadCloser, error) {
	value, ok := m[bucket+"/"+key]
	if !ok {
		return nil, errors.New("missing material")
	}
	return io.NopCloser(strings.NewReader(value)), nil
}
func (m draftMaterialObjects) Put(_ context.Context, bucket, key string, r io.Reader, _ int64, _ string) error {
	b, err := io.ReadAll(r)
	if err == nil {
		m[bucket+"/"+key] = string(b)
	}
	return err
}

type materialDraftRepo struct {
	Store
	TxStore
	saved  VulnProblem
	saves  int
	source VulnSource
	synced bool
}

func (r *materialDraftRepo) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	return fn(ctx, r)
}
func (r *materialDraftRepo) CreateVulnProblem(_ context.Context, p VulnProblem) (VulnProblem, error) {
	r.saves++
	r.saved = p
	return p, nil
}
func (r *materialDraftRepo) UpdateVulnProblem(ctx context.Context, p VulnProblem) (VulnProblem, error) {
	return r.CreateVulnProblem(ctx, p)
}
func (*materialDraftRepo) Write(context.Context, audit.Entry) error { return nil }
func TestContestDraftKeepsMaterialAfterUploadExpiry(t *testing.T) {
	ctx := tenant.WithContext(t.Context(), tenant.Identity{TenantID: 5, AccountID: 7})
	repo := &materialDraftRepo{}
	node, err := snowflake.NewNode(1)
	if err != nil {
		t.Fatal(err)
	}
	content := "course archive"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	staged := "attach/5/sandbox/public-material-upload/" + digest + "/archive.tar"
	saved := strings.Replace(staged, "public-material-upload", "public-material", 1)
	objects := draftMaterialObjects{staged: content}
	svc := Service{ids: node, store: repo, audit: repo, draftStore: objects, codeBucket: "code", initArchiveMaxBytes: 128}
	asset := map[string]any{"source_ref": "s3://" + staged, "expected_sha256": digest}
	req := VulnProblemRequest{Title: "material", Level: VulnLevelA, RuntimeMode: VulnRuntimeIsolated, DraftBody: map[string]any{"composition": map[string]any{"init_assets": []any{asset}}}}
	created, err := svc.CreateVulnProblem(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	getRef := func(body map[string]any) any {
		return body["composition"].(map[string]any)["init_assets"].([]any)[0].(map[string]any)["source_ref"]
	}
	if getRef(repo.saved.DraftBody) != "s3://"+saved || objects[saved] != content || getRef(req.DraftBody) != "s3://"+staged {
		t.Fatal("saved body lost material identity or mutated caller")
	}
	delete(objects, staged)
	req.DraftBody = created.DraftBody
	update := UpdateVulnProblemRequest{VulnProblemRequest: req, ExpectedUpdatedAt: time.Now()}
	if _, err := svc.UpdateVulnProblem(ctx, created.ID.Int64(), update); err != nil {
		t.Fatal(err)
	}
	objects[saved] = "corrupt"
	if _, err := svc.UpdateVulnProblem(ctx, created.ID.Int64(), update); !errors.Is(err, apperr.ErrContestVulnProblemInvalid) || repo.saves != 2 {
		t.Fatalf("corrupt material saved: %d %v", repo.saves, err)
	}
}

func (r *materialDraftRepo) GetVulnSource(context.Context, int64, int64) (VulnSource, error) {
	return r.source, nil
}
func (r *materialDraftRepo) MarkVulnSourceSynced(context.Context, int64, int64) (VulnSource, error) {
	r.synced = true
	return r.source, nil
}
func (r *materialDraftRepo) UpsertVulnProblem(ctx context.Context, p VulnProblem) (VulnProblem, error) {
	return r.CreateVulnProblem(ctx, p)
}

func stubVulnSource(t *testing.T, body string, inspect ...func(*http.Request)) {
	t.Helper()
	base := http.DefaultTransport
	transport := base.(*http.Transport).Clone()
	// netx 克隆 transport；以内存连接返回 HTTP 响应，不监听端口或访问外部源。
	transport.DialTLSContext = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer func() {
				if err := server.Close(); err != nil {
					t.Error(err)
				}
			}()
			req, err := http.ReadRequest(bufio.NewReader(server))
			if err != nil {
				t.Error(err)
				return
			}
			for _, check := range inspect {
				check(req)
			}
			response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Close: true, Request: req}
			if err := response.Write(server); err != nil {
				t.Error(err)
			}
		}()
		return client, nil
	}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = base })
}

func TestSourceSyncPersistsPublicMaterial(t *testing.T) {
	const content = "course archive"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	staged := "attach/5/sandbox/public-material-upload/" + digest + "/archive.tar"
	formal := strings.Replace(staged, "public-material-upload", "public-material", 1)
	stubVulnSource(t, fmt.Sprintf(`[{"id":"sample","title":"material","body":{"composition":{"init_assets":[{"name":"lesson.tar","target_domain":"public-assets","source_ref":"s3://%s","expected_sha256":"%s"}]}}}]`, staged, digest))
	node, err := snowflake.NewNode(1)
	if err != nil {
		t.Fatal(err)
	}
	store := &materialDraftRepo{source: VulnSource{ID: 13, TenantID: 5, Enabled: true, DefaultLevel: VulnLevelA, Config: map[string]any{
		"endpoint": "https://vuln.example.edu/cases", "mapping": map[string]any{"external_ref": "id", "title": "title", "draft_body": "body"},
	}}}
	objects := draftMaterialObjects{staged: "corrupt"}
	svc := Service{store: store, audit: store, ids: node, draftStore: objects, codeBucket: "code", initArchiveMaxBytes: 128, cfg: config.ContestConfig{VulnSourceTimeoutSeconds: 2, VulnSourceMaxResponseBytes: 4096}}
	ctx := tenant.WithContext(t.Context(), tenant.Identity{TenantID: 5, AccountID: 7})
	if _, err := svc.SyncVulnSource(ctx, 13); !errors.Is(err, apperr.ErrContestVulnProblemInvalid) || store.synced || store.saves != 0 {
		t.Fatalf("corrupt source material was accepted: %v", err)
	}
	objects[staged] = content
	items, err := svc.SyncVulnSource(ctx, 13)
	if err != nil || len(items) != 1 || !store.synced || objects[formal] != content {
		t.Fatalf("source did not persist material: %v", err)
	}
	asset := items[0].DraftBody["composition"].(map[string]any)["init_assets"].([]any)[0].(map[string]any)
	if asset["source_ref"] != "s3://"+formal {
		t.Fatalf("source retained staging reference: %v", asset)
	}
}
