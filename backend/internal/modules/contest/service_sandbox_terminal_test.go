package contest

import (
	"context"
	"errors"
	"io"
	"net/url"
	"testing"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/tenant"
	"chaimir/pkg/apperr"
	"chaimir/pkg/terminal"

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
	snapshot := contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{
		ID: "battle", AccessProfile: contracts.SandboxAccessContestBattle, WorkspaceRuntimeInstance: "chain",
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
