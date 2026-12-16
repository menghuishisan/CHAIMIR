package contest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/tenant"
	"chaimir/pkg/logging"
	"chaimir/pkg/snowflake"
	"chaimir/pkg/terminal"
	"crypto/sha256"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestContestIdentityAndSettlementProjectAuthoritativeFacts(t *testing.T) {
	started := time.Date(2027, time.January, 1, 0, 30, 0, 0, time.FixedZone("UCT+1", 3600))
	if got := submissionSourceRef(21, started); got != "contest:2026:submission:21" {
		t.Fatalf("submission crossed UTC year: %s", got)
	}
	if got := battleSourceRef(22, started); got != "contest:2026:battle:22" {
		t.Fatalf("battle crossed UTC year: %s", got)
	}
	refs := []string{"contest:2026:battle:22", "contest:2026:battle:22", "contest:2026:submission:21", "contest:2026:battle:022", "contest:2026:battle:0", "contest:20x6:battle:22", "contest:2026:battle:9223372036854775808", " contest:2026:battle:22"}
	if got := contestSourceIDs("battle", refs...); !slices.Equal(got, []int64{22}) {
		t.Fatalf("noncanonical or duplicated source identities: %v", got)
	}
	before, otherBefore, awarded := 1000.123456789012, 1200.5, 13.123456789012
	read := func(teamAID int64) (BattleMatch, error) {
		return battleMatchFromFields(22, 5, 17, 18, 19, 20, teamAID, 32, pgtype.Int8{}, pgtype.Int8{}, pgtype.Text{}, pgtype.Int2{Int16: BattleResultAWin, Valid: true}, pgtype.Float8{Float64: before, Valid: true}, pgtype.Float8{Float64: otherBefore, Valid: true}, pgtype.Float8{Float64: awarded, Valid: true}, pgtype.Float8{Float64: 32, Valid: true}, BattleMatchStatusDone, pgtype.Timestamptz{Time: started, Valid: true}, pgtype.Timestamptz{}, pgtype.Timestamptz{}, "", 0)
	}
	match, err := read(31)
	if err != nil || match.SourceRef != "contest:2026:battle:22" || match.ScopeRef != match.SourceRef || match.ScoreDelta == nil {
		t.Fatalf("native settlement lost its identity: %+v, %v", match, err)
	}
	delta := match.ScoreDelta
	if delta.TeamAID != 31 || delta.TeamBID != 32 || delta.Result != BattleResultAWin || delta.DeltaB != -delta.DeltaA || delta.RatingAAfter != before+awarded || delta.RatingBAfter != otherBefore-awarded {
		t.Fatalf("historical settlement changed while projecting: %+v", delta)
	}
	if _, err := read(0); err == nil {
		t.Fatal("settled match accepted an unresolved entry team")
	}
}

func TestSubmissionScoresWaitForSettlement(t *testing.T) {
	for _, passed := range []bool{true, false} {
		task := contracts.JudgeTaskInfo{Status: contracts.JudgeTaskStatusDone, Result: contracts.JudgeTaskResult{Passed: passed, Score: 100, MaxScore: 100}}
		sub := SolveSubmission{JudgeStatus: SolveSubmissionJudgeStatusPending}
		if dto := submissionDTOFromModel(sub, task); dto.Score != nil || dto.Passed != passed {
			t.Fatalf("pending judgement exposed a score: %+v", dto)
		}
		sub.JudgeStatus, sub.Passed = SolveSubmissionJudgeStatusDone, passed
		if passed {
			sub.Score = 90
		}
		if dto := submissionDTOFromModel(sub, task); dto.Score == nil || *dto.Score != sub.Score {
			t.Fatalf("settled score replaced by judge output: %+v", dto)
		}
		task.Status = contracts.JudgeTaskStatusQueued
		if dto := submissionDTOFromModel(sub, task); dto.Score != nil || dto.Passed {
			t.Fatalf("rejudge exposed the old result: %+v", dto)
		}
	}
}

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

func (s *battleBindingStore) GetContestProblem(context.Context, int64, int64, int32) (ContestProblem, error) {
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
	contracts.ContestSandboxService
	restores int
	recycled bool
}

type contestRecoverySandbox struct {
	contracts.ContestSandboxService
	err error
}

func (s contestRecoverySandbox) GetActiveSandboxLifecycle(_ context.Context, tenantID int64, sourceRef string) (contracts.SandboxLifecycle, error) {
	if tenantID != 5 || sourceRef != "contest:2026:solve-env:21-1-9-example" {
		return contracts.SandboxLifecycle{}, errors.New("unexpected recovery scope")
	}
	return contracts.SandboxLifecycle{SandboxID: 17, Status: contracts.SandboxStatusReady}, s.err
}

func TestContestRetryRequiresSuccessfulLookupOrConfirmedAbsence(t *testing.T) {
	env := contestEnvContext{OrganizerTenantID: 5, SourceRef: "contest:2026:solve-env:21-1-9-example"}
	for _, failure := range []error{nil, apperr.ErrSandboxNotFound, context.DeadlineExceeded, apperr.ErrConflict} {
		service := Service{sandbox: contestRecoverySandbox{err: failure}}
		err := service.recycleFailedContestEnv(t.Context(), env)
		if failure == nil || errors.Is(failure, apperr.ErrSandboxNotFound) {
			if err != nil {
				t.Fatalf("unexpected rejection %v", err)
			}
		} else if !errors.Is(err, apperr.ErrContestSandboxUnavailable) || !errors.Is(err, failure) {
			t.Fatalf("lookup failure %v allowed another create or lost its cause: %v", failure, err)
		}
	}
}

type contestReadySandbox struct {
	contracts.ContestSandboxService
	wait func(context.Context, int64, int64, time.Duration) error
}

func (s contestReadySandbox) WaitSandboxReady(ctx context.Context, tenantID, sandboxID int64, interval time.Duration) error {
	return s.wait(ctx, tenantID, sandboxID, interval)
}

func TestContestWaitUsesBoundedSandboxReadiness(t *testing.T) {
	for _, failure := range []error{nil, context.DeadlineExceeded, context.Canceled} {
		called := false
		sandbox := contestReadySandbox{wait: func(ctx context.Context, tenantID, sandboxID int64, interval time.Duration) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > time.Second || interval != 25*time.Millisecond || tenantID != 5 || sandboxID != 17 {
				t.Fatal("readiness did not preserve scope or wait budget")
			}
			called = true
			return failure
		}}
		service := &Service{sandbox: sandbox, cfg: config.ContestConfig{BattleSandboxReadyTimeoutSeconds: 1, BattleSandboxReadyPollIntervalMs: 25}}
		err := service.waitSandboxReady(t.Context(), 5, 17)
		if !called || !errors.Is(err, failure) || (failure != nil && !errors.Is(err, apperr.ErrContestSandboxUnavailable)) {
			t.Fatalf("wait returned %v for %v", err, failure)
		}
	}
}

func TestSandboxDetailWithoutToolsReturnsAnEmptyToolList(t *testing.T) {
	data, err := json.Marshal(contestSandboxResponseFromInfo(contracts.SandboxInfo{SandboxID: 21, OwnerAccountID: 7}))
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		ToolAccess json.RawMessage `json:"tool_access"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		t.Fatal(err)
	}
	if string(response.ToolAccess) != "[]" {
		t.Fatalf("tool_access = %s, want []", response.ToolAccess)
	}
}

func TestSandboxExecutionReadinessMatchesPublishedLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase int16
		state int16
		ready bool
	}{
		{"ready phase", contracts.SandboxPhaseReady, contracts.SandboxStatusReady, true},
		{"fully initialized phase", contracts.SandboxPhaseFullyReady, contracts.SandboxStatusRunning, true},
		{"idle usable phase", contracts.SandboxPhaseReady, contracts.SandboxStatusIdle, true},
		{"initializing", contracts.SandboxPhaseInitializing, contracts.SandboxStatusRunning, false},
		{"paused", contracts.SandboxPhaseFullyReady, contracts.SandboxStatusPaused, false},
		{"creating", contracts.SandboxPhaseReady, contracts.SandboxStatusCreating, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := contracts.SandboxExecutionReady(tc.phase, tc.state); got != tc.ready {
				t.Fatalf("SandboxExecutionReady(%d,%d)=%t, want %t", tc.phase, tc.state, got, tc.ready)
			}
		})
	}
}

func (*battleBindingSandbox) CreateSandbox(context.Context, contracts.SandboxCreateRequest) (contracts.SandboxInfo, error) {
	return contracts.SandboxInfo{SandboxID: 31}, nil
}

func (*battleBindingSandbox) WaitSandboxReady(context.Context, int64, int64, time.Duration) error {
	return nil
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
	contracts.ContestJudgeService
	submit func(context.Context, contracts.JudgeSubmitRequest, func(context.Context, contracts.JudgeTaskInfo) error) (contracts.JudgeTaskInfo, error)
}

func (j battleBindingJudge) SubmitBoundJudgeTask(ctx context.Context, req contracts.JudgeSubmitRequest, bind func(context.Context, contracts.JudgeTaskInfo) error) (contracts.JudgeTaskInfo, error) {
	return j.submit(ctx, req, bind)
}

func TestBattleJudgeBindingOwnsCompensationDecision(t *testing.T) {
	snapshot := contracts.SandboxCompositionSnapshot{Workspace: []byte(`{"directory":"/workspace"}`), Spec: contracts.SandboxCompositionSpec{
		ID: "battle", AccessProfile: contracts.SandboxAccessContestBattle,
		Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: "evm", ImageVersion: "1"}},
	}, Runtimes: []contracts.CompiledRuntimeSnapshot{{InstanceCode: "chain", RuntimeID: 1, ImageID: 2, Code: "evm", ImageVersion: "1", ExecutionDigest: strings.Repeat("a", 64), AdapterSpec: []byte(`{"pods":[]}`)}}}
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
		{name: "confirmation lost after commit", committed: true, commitErr: storeerr.ErrCommitOutcomeUnknown, wantErr: storeerr.ErrCommitOutcomeUnknown},
		{name: "confirmation lost without commit", commitErr: storeerr.ErrCommitOutcomeUnknown, wantErr: storeerr.ErrCommitOutcomeUnknown},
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
	proxy contracts.SandboxToolProxy
	contracts.ContestSandboxService
	calls               int
	access              contracts.SandboxPrincipalRequest
	toolCode, proxyPath string
}

func (s *terminalGrantSandbox) AttachSandboxTerminal(_ context.Context, access contracts.SandboxPrincipalRequest, _ contracts.SandboxTerminalTarget, _ io.Reader, _ io.Writer, _ terminal.SizeQueue) error {
	s.calls++
	s.access = access
	return nil
}

func (s *terminalGrantSandbox) ToolProxyTargetForPrincipal(_ context.Context, access contracts.SandboxPrincipalRequest, toolCode, proxyPath string) (contracts.SandboxToolProxy, error) {
	s.calls++
	s.access, s.toolCode, s.proxyPath = access, toolCode, proxyPath
	return s.proxy, nil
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
			sandbox := &terminalGrantSandbox{proxy: contracts.SandboxToolProxy{Target: &url.URL{Scheme: "http", Host: "service-api.sandbox-4.svc.cluster.local:8000"}}}
			svc := &Service{store: terminalGrantStore{tx: terminalGrantTx{grant: current}}, sandbox: sandbox}
			ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: grant.MemberTenantID, AccountID: grant.MemberAccountID})
			target, err := svc.ContestSandboxToolProxyTarget(ctx, 4, "browser", "/api/v2/blocks")
			if mode != "active" {
				if err == nil || sandbox.calls != 0 {
					t.Fatalf("invalid grant reached M2: err=%v calls=%d", err, sandbox.calls)
				}
				return
			}
			if err != nil || target.Target == nil || sandbox.calls != 1 || sandbox.toolCode != "browser" || sandbox.proxyPath != "/api/v2/blocks" || sandbox.access.Principal.AuthorizationID != grant.ID || sandbox.access.Principal.AuthorizationRevision != grant.GrantVersion || sandbox.access.TenantID != grant.TenantID || sandbox.access.SandboxID != grant.SandboxID {
				t.Fatalf("proxy request lost its path or access: target=%v err=%v sandbox=%+v", target, err, sandbox)
			}
		})
	}
}

func TestSuspectQueryRejectsInvalidParametersBeforeLookup(t *testing.T) {
	router := gin.New()
	router.GET("/contests/:id/cheat-suspects", contestAPI{}.listCheatSuspects)
	for _, query := range []string{"", "problem_seq=0", "problem_seq=2147483648", "problem_seq=1&threshold=NaN", "problem_seq=1&threshold=Inf", "problem_seq=1&threshold=0", "problem_seq=1&threshold=1"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/contests/4/cheat-suspects?"+query, nil))
		var envelope struct{ Code string }
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil || envelope.Code != apperr.ErrQueryParamInvalid.UserCode() {
			t.Fatalf("query %q: %s", query, recorder.Body.String())
		}
	}
}

type proxySession struct{}

func (proxySession) ValidateAccessSession(_ context.Context, id auth.SessionIdentity) error {
	if id.TenantID != 5 || id.AccountID != 6 || id.SessionID != 7 {
		return apperr.ErrUnauthorized
	}
	return nil
}

func TestContestToolProxyTicketAndSave(t *testing.T) {
	const prefix = "/api/v1/contest/sandboxes/4/tools/browser"
	const path = prefix + "/api/blocks?q=a%2Fb"
	manager := auth.NewManager(config.AuthConfig{JWTSigningKey: strings.Repeat("k", 32), JWTIssuer: "test", AccessTTLMin: 5, PathTicketTTLSeconds: 60})
	manager.SetSessionValidator(proxySession{})
	ticket, _, err := manager.IssueBrowserAccessTicket(auth.SessionIdentity{TenantID: 5, AccountID: 6, SessionID: 7, Path: prefix})
	if err != nil {
		t.Fatal(err)
	}
	grant := ContestAccessGrant{ID: 3, GrantVersion: 7, TenantID: 9, SandboxID: 4, SourceRef: "contest:2026:problem:2:team:5:0123456789abcdef", MemberTenantID: 5, MemberAccountID: 6, Status: contestAccessGrantActive, ExpiresAt: time.Now().Add(time.Hour), Capabilities: []string{contestSandboxCapabilityWebTools}}
	var saves atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if saves.Load() != 1 || r.URL.RequestURI() != "/api/blocks?q=a%2Fb" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-Prefix") != prefix {
			t.Error("unexpected proxy path, headers or initial save")
		}
		w.Header().Set("Location", "/next")
		w.Header().Set("Set-Cookie", "local=one; Path=/; HttpOnly")
		w.WriteHeader(http.StatusFound)
	}))
	defer upstream.Close()
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	sandbox := &terminalGrantSandbox{proxy: contracts.SandboxToolProxy{Target: target, ScheduleSave: func(context.Context) { saves.Add(1) }}}
	svc := &Service{store: terminalGrantStore{tx: terminalGrantTx{grant: grant}}, sandbox: sandbox}
	router := gin.New()
	router.GET("/api/v1/contest/sandboxes/:id/tools/:tool_code/*proxy_path", manager.BrowserAccessMiddleware(contracts.TenantModuleContest), (contestAPI{svc: svc, authn: manager}).contestSandboxToolProxy)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path+"&ticket="+ticket, nil))
	cookies := recorder.Result().Cookies()
	if recorder.Code != http.StatusFound || recorder.Header().Get("Location") != path || len(cookies) != 1 || cookies[0].Path != prefix || !cookies[0].HttpOnly || saves.Load() != 0 {
		t.Fatal("ticket exchange forwarded a request, scheduled a save, or lost its cookie scope")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	req.AddCookie(cookies[0])
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusFound || recorder.Header().Get("Location") != prefix+"/next" || saves.Load() != 2 || sandbox.calls != 2 {
		t.Fatalf("status=%d saves=%d target resolutions=%d", recorder.Code, saves.Load(), sandbox.calls)
	}
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == "local" && cookie.Path == prefix && cookie.HttpOnly {
			return
		}
	}
	t.Fatal("missing scoped upstream cookie")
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
	if s.txs == 3 && s.concurrentWinner {
		s.current.Status = BattleMatchStatusDone
		s.current.ReplayRef = "s3://replays/winner.json"
	}
	if err := fn(ctx, s); err != nil || s.txs != 3 {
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
func (*replaySettlementStore) GetContest(context.Context, int64, int64) (Contest, error) {
	return Contest{}, nil
}
func (*replaySettlementStore) GetContestProblem(context.Context, int64, int64, int32) (ContestProblem, error) {
	return ContestProblem{BattleRule: BattleRuleAttackDefense}, nil
}
func (*replaySettlementStore) GetBattleEntry(_ context.Context, _ int64, id int64) (BattleEntry, error) {
	role := BattleRoleAttack
	if id == 22 {
		role = BattleRoleDefense
	}
	return BattleEntry{TeamID: id, Role: role}, nil
}
func (*replaySettlementStore) GetBattleRating(_ context.Context, _, _, teamID int64) (float64, error) {
	if teamID == 21 {
		return 1000.123456789012, nil
	}
	return 1010.987654321, nil
}
func (s *replaySettlementStore) FinishBattleMatch(_ context.Context, match BattleMatch) (BattleMatch, error) {
	match.Status = BattleMatchStatusDone
	s.staged = match
	return match, nil
}
func (s *replaySettlementStore) SetBattleRating(_ context.Context, rating BattleRating) error {
	delta := s.staged.ScoreDelta
	if delta == nil || rating.TenantID != s.staged.TenantID || rating.ContestID != s.staged.ContestID {
		return errors.New("rating was not written with its match settlement")
	}
	want := delta.RatingAAfter
	if rating.TeamID == delta.TeamBID {
		want = delta.RatingBAfter
	} else if rating.TeamID != delta.TeamAID {
		return errors.New("rating belongs to another team")
	}
	if rating.Score != want {
		return errors.New("current ELO lost settlement precision")
	}
	s.rankWrites++
	return s.rankErr
}
func (*replaySettlementStore) MarkLeaderboardPending(context.Context, int64, int64) error { return nil }
func (s *replaySettlementStore) ClaimBattleMatchFinalization(context.Context, int64, int64, string, time.Time) (bool, error) {
	return false, s.deliveryErr
}

type replaySettlementJudge struct {
	contracts.ContestJudgeService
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
		{name: "unknown committed", settleErr: storeerr.ErrCommitOutcomeUnknown, commit: true},
		{name: "unknown uncommitted", settleErr: storeerr.ErrCommitOutcomeUnknown},
		{name: "winner adopted other candidate", concurrentWinner: true, wantDelete: true},
		{name: "winner with unrelated unknown commit", concurrentWinner: true, settleErr: storeerr.ErrCommitOutcomeUnknown, wantDelete: true},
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
			match := BattleMatch{ID: 17, TenantID: 5, ContestID: 2026, ProblemSeq: 3, EntryAID: 21, EntryBID: 22, SourceRef: sourceRef, JudgeTaskRef: "41", ScopeRef: sourceRef, Status: BattleMatchStatusRunning}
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
	contracts.ContestSandboxService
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
				if err := bindVulnForkIdentity(&candidate, map[string]any{"fork_block": 12}); !errors.Is(err, apperr.ErrContestVulnForkInvalid) {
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

type draftSandboxMaterials struct {
	objects draftMaterialObjects
}

func (m draftSandboxMaterials) PrepareSandboxPublicMaterials(_ context.Context, sourceTenantID, targetTenantID int64, refs []string) (map[string]string, error) {
	out := make(map[string]string)
	for _, source := range refs {
		if _, ok := out[source]; ok {
			continue
		}
		ref, err := storage.ParseObjectRef(source)
		if err != nil {
			return nil, err
		}
		if !strings.Contains(ref.Key, "/sandbox/public-material") {
			continue
		}
		data, ok := m.objects[ref.Bucket+"/"+ref.Key]
		if !ok {
			return nil, errors.New("missing material")
		}
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
		parts := strings.Split(ref.Key, "/")
		if len(parts) < 5 || parts[0] != fmt.Sprint(sourceTenantID) || parts[3] != digest {
			return nil, errors.New("invalid material digest")
		}
		target := fmt.Sprintf("%d/sandbox/public-material/%s/%s", targetTenantID, digest, parts[4])
		m.objects[ref.Bucket+"/"+target] = data
		out[source] = "s3://" + ref.Bucket + "/" + target
	}
	return out, nil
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
	svc := Service{ids: node, store: repo, audit: repo, sandboxMaterials: draftSandboxMaterials{objects: objects}, codeBucket: "code", attachBucket: "attach"}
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
	svc := Service{store: store, audit: store, ids: node, sandboxMaterials: draftSandboxMaterials{objects: objects}, codeBucket: "code", attachBucket: "attach", cfg: config.ContestConfig{VulnSourceTimeoutSeconds: 2, VulnSourceMaxResponseBytes: 4096}}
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

type contestSafetyState struct {
	contest   Contest
	incidents []ContestSafetyIncident
	notices   []ContestSafetyNotification
	audits    []audit.Entry
	matches   []BattleMatch
	snapshots []LadderSnapshot
	retried   bool
}

type contestSafetyStore struct {
	Store
	state                              contestSafetyState
	auditErr, enqueueErr, supersedeErr error
	replayErr                          error
	snapshotErr                        error
	compensatedStatus                  int16
	afterCommit                        func()
}

type contestSafetyTx struct {
	TxStore
	state *contestSafetyState
	store *contestSafetyStore
}

type contestSafetyTxKey struct{}

func (s *contestSafetyStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if tenantID != 5 {
		return errors.New("safety writes escaped the organizer tenant")
	}
	staged := s.state
	staged.incidents, staged.notices, staged.audits = slices.Clone(staged.incidents), slices.Clone(staged.notices), slices.Clone(staged.audits)
	staged.matches = slices.Clone(staged.matches)
	staged.snapshots = slices.Clone(staged.snapshots)
	tx := &contestSafetyTx{state: &staged, store: s}
	if err := fn(context.WithValue(ctx, contestSafetyTxKey{}, tx), tx); err != nil {
		return err
	}
	s.state = staged
	if s.afterCommit != nil {
		s.afterCommit()
	}
	return nil
}

func (s *contestSafetyStore) Write(ctx context.Context, entry audit.Entry) error {
	tx, ok := ctx.Value(contestSafetyTxKey{}).(*contestSafetyTx)
	if !ok || tx.store != s {
		return errors.New("audit escaped the safety transaction")
	}
	tx.state.audits = append(tx.state.audits, entry)
	return s.auditErr
}

func (tx *contestSafetyTx) FindContestForSandboxSecurityRevoke(context.Context, int64, string, string) (Contest, error) {
	return tx.state.contest, nil
}
func (tx *contestSafetyTx) GetContestForUpdate(context.Context, int64, int64) (Contest, error) {
	return tx.state.contest, nil
}
func (tx *contestSafetyTx) RecordContestSafetyIncident(_ context.Context, incident ContestSafetyIncident) (bool, error) {
	for _, existing := range tx.state.incidents {
		if existing.EventID == incident.EventID {
			return false, nil
		}
	}
	tx.state.incidents = append(tx.state.incidents, incident)
	return true, nil
}
func (tx *contestSafetyTx) PauseContestForSandboxSecurityRevoke(_ context.Context, _, _ int64, at time.Time, eventID string) (Contest, error) {
	tx.state.contest.SafetyPaused, tx.state.contest.SafetyPauseStartedAt, tx.state.contest.SafetyPauseEventID = true, at, eventID
	return tx.state.contest, nil
}
func (*contestSafetyTx) ListContestParticipantAccounts(context.Context, int64, int64) ([]ContestParticipant, error) {
	return []ContestParticipant{{5, 9}, {5, 7}, {6, 11}, {5, 9}, {5, 10}}, nil
}
func (tx *contestSafetyTx) CreateContestSafetyNotification(_ context.Context, item ContestSafetyNotification) error {
	tx.state.notices = append(tx.state.notices, item)
	return tx.store.enqueueErr
}
func (*contestSafetyTx) ListContestProblems(context.Context, int64, int64) ([]ContestProblem, error) {
	return []ContestProblem{{CompositionDigest: "frozen-composition"}}, nil
}
func (tx *contestSafetyTx) ListOpenContestSafetyIncidents(context.Context, int64, int64) ([]ContestSafetyIncident, error) {
	return tx.state.incidents, nil
}
func (*contestSafetyTx) ResolveOpenContestSafetyIncidents(context.Context, int64, int64, time.Time, int16, int64, float64, int64) error {
	return nil
}
func (tx *contestSafetyTx) ResumeContestAfterSafetyPause(_ context.Context, _, _ int64, seconds float64, _ time.Time) (Contest, error) {
	tx.state.contest.SafetyPaused = false
	tx.state.contest.EndAt = tx.state.contest.EndAt.Add(time.Duration(seconds * float64(time.Second)))
	if tx.store.compensatedStatus != 0 {
		tx.state.contest.Status = tx.store.compensatedStatus
	}
	return tx.state.contest, nil
}
func (*contestSafetyTx) ListLadder(context.Context, int64, int64, int, int) ([]LadderRank, int64, error) {
	return []LadderRank{{TeamID: 71, Rank: 1, Score: 100}}, 1, nil
}
func (tx *contestSafetyTx) UpsertLadderSnapshot(_ context.Context, snapshot LadderSnapshot) (LadderSnapshot, error) {
	tx.state.snapshots = append(tx.state.snapshots, snapshot)
	return snapshot, tx.store.snapshotErr
}
func (tx *contestSafetyTx) ListUnfinishedBattleMatchesForReplay(context.Context, int64, int64) ([]BattleMatch, error) {
	var matches []BattleMatch
	for _, match := range tx.state.matches {
		if match.Status == BattleMatchStatusPending || match.Status == BattleMatchStatusRunning {
			matches = append(matches, match)
		}
	}
	return matches, nil
}
func (tx *contestSafetyTx) SupersedeBattleMatchForReplay(_ context.Context, _, id int64) error {
	for i := range tx.state.matches {
		match := &tx.state.matches[i]
		if match.ID == id {
			match.Status, match.FinishedAt = BattleMatchStatusReplayed, time.Now()
			match.LeaseToken, match.LeaseUntil = "", time.Time{}
			return tx.store.supersedeErr
		}
	}
	return pgx.ErrNoRows
}
func (tx *contestSafetyTx) CreateReplayedBattleMatch(_ context.Context, match BattleMatch) (BattleMatch, error) {
	match.Status = BattleMatchStatusPending
	tx.state.matches = append(tx.state.matches, match)
	return match, tx.store.replayErr
}
func (tx *contestSafetyTx) RetryFailedContestSafetyNotifications(context.Context, int64, int64, int32) (int64, error) {
	tx.state.retried = true
	return 3, nil
}

type contestSafetyRoles struct {
	contracts.TenantModuleChecker
	admin bool
}

func (r contestSafetyRoles) AccountRoles(context.Context, int64) ([]string, error) {
	if r.admin {
		return []string{contracts.RoleSchoolAdmin}, nil
	}
	return nil, nil
}

type contestSafetySandbox struct {
	contracts.ContestSandboxService
	prepareErr, validateErr error
}

func (s contestSafetySandbox) PrepareCompositions(context.Context, []string) error {
	return s.prepareErr
}
func (s contestSafetySandbox) ValidateCompositionPublication(context.Context, int64, []string) error {
	return s.validateErr
}

func TestExperimentImageRevocationIsAcknowledgedWithoutContestMutation(t *testing.T) {
	store := &contestSafetyStore{state: contestSafetyState{contest: Contest{ID: 17, TenantID: 5, Status: ContestStatusRunning}}}
	handle := handleSandboxImageRevokedEvent(&Service{store: store, audit: store})
	event := contracts.SandboxImageRevokedEvent{TenantID: 5, SandboxID: 31, EventID: "41", Reason: "image_security_revoked",
		SourceRef: "experiment:2026:instance:17", ScopeRef: "experiment:2026:instance:17:scope:32", RevokedAt: time.Now()}
	deliver := func() error {
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		return handle(t.Context(), data)
	}
	if err := deliver(); err != nil || store.state.contest.SafetyPaused || len(store.state.incidents) != 0 {
		t.Fatalf("experiment revocation reached contest handling: %v %+v", err, store.state)
	}
	event.ScopeRef += ":"
	if err := deliver(); !errors.Is(err, apperr.ErrContestEventPayloadInvalid) {
		t.Fatalf("invalid scope was acknowledged: %v", err)
	}
}

func TestContestSafetyPauseFreezesNoticesAtomically(t *testing.T) {
	failure := errors.New("storage failure")
	for _, scenario := range []string{"commit", "audit rollback", "queue rollback", "cancel after commit"} {
		t.Run(scenario, func(t *testing.T) {
			store := &contestSafetyStore{state: contestSafetyState{contest: Contest{ID: 17, TenantID: 5, OrganizerID: 7, Name: "final", Status: ContestStatusRunning}}}
			ctx, cancel := context.WithCancel(logging.WithTrace(t.Context(), "safety-trace"))
			defer cancel()
			if scenario == "audit rollback" {
				store.auditErr = failure
			}
			if scenario == "queue rollback" {
				store.enqueueErr = failure
			}
			if scenario == "cancel after commit" {
				store.afterCommit = cancel
			}
			svc := Service{store: store, audit: store}
			event := contracts.SandboxImageRevokedEvent{TenantID: 5, SandboxID: 31, EventID: "41", Reason: "image_security_revoked", SourceRef: "contest:2026:problem:3", ScopeRef: "contest:2026:contest:17", RevokedAt: time.Now()}
			err := svc.HandleSandboxImageRevoked(ctx, event)
			if store.auditErr != nil || store.enqueueErr != nil {
				if !errors.Is(err, failure) || store.state.contest.SafetyPaused || len(store.state.incidents)+len(store.state.notices)+len(store.state.audits) != 0 {
					t.Fatalf("failed transaction leaked a partial pause: err=%v state=%+v", err, store.state)
				}
				return
			}
			if err != nil || !store.state.contest.SafetyPaused || len(store.state.incidents) != 1 || len(store.state.notices) != 3 || len(store.state.audits) != 1 {
				t.Fatalf("pause lost its durable notification: err=%v state=%+v", err, store.state)
			}
			for i, notice := range store.state.notices {
				wantTenant := []int64{5, 5, 6}[i]
				wantReceivers := [][]int64{{7}, {9, 10}, {11}}[i]
				wantRole := "student"
				if i == 0 {
					wantRole = "teacher"
				}
				if notice.TenantID != 5 || notice.RecipientTenantID != wantTenant || notice.Payload.TenantID != wantTenant || !slices.Equal(notice.Payload.Receivers, wantReceivers) || notice.Payload.TraceID != "safety-trace" || notice.Payload.Link != "/"+wantRole+"/contests/17" || notice.NoticeKind != safetyNoticePaused {
					t.Fatalf("notification lost its audience or owner: %+v", notice)
				}
			}
			// A delayed duplicate after resolution must not pause the contest again.
			store.state.contest.SafetyPaused = false
			if err := svc.HandleSandboxImageRevoked(t.Context(), event); err != nil || store.state.contest.SafetyPaused || len(store.state.notices) != 3 {
				t.Fatalf("duplicate event resurrected the pause or request: %v", err)
			}
		})
	}
}

func TestContestSafetyResolutionKeepsNoticeWithDecision(t *testing.T) {
	failure := errors.New("unavailable")
	for _, scenario := range []string{"commit", "prepare rejected", "publication revoked", "audit rollback", "queue rollback"} {
		t.Run(scenario, func(t *testing.T) {
			pausedAt := time.Now().Add(-time.Minute)
			store := &contestSafetyStore{state: contestSafetyState{contest: Contest{ID: 17, TenantID: 5, OrganizerID: 7, Status: ContestStatusRunning, SafetyPaused: true, SafetyPauseStartedAt: pausedAt, SafetyPauseEventID: "41", EndAt: time.Now().Add(time.Hour)}, incidents: []ContestSafetyIncident{{EventID: "41"}}}}
			sandbox := contestSafetySandbox{}
			switch scenario {
			case "prepare rejected":
				sandbox.prepareErr = failure
			case "publication revoked":
				sandbox.validateErr = failure
			case "audit rollback":
				store.auditErr = failure
			case "queue rollback":
				store.enqueueErr = failure
			}
			svc := Service{store: store, audit: store, roles: contestSafetyRoles{}, sandbox: sandbox}
			ctx := tenant.WithContext(t.Context(), tenant.Identity{TenantID: 5, AccountID: 7})
			_, err := svc.ResolveContestSafety(ctx, 17, ContestSafetyResolutionCompensate)
			if scenario != "commit" {
				if !errors.Is(err, failure) || !store.state.contest.SafetyPaused || len(store.state.notices)+len(store.state.audits) != 0 {
					t.Fatalf("failed resolution leaked its decision: err=%v state=%+v", err, store.state)
				}
				return
			}
			if err != nil || store.state.contest.SafetyPaused || len(store.state.notices) != 3 || len(store.state.audits) != 1 {
				t.Fatalf("resolution lost its durable notification: err=%v state=%+v", err, store.state)
			}
			for _, notice := range store.state.notices {
				if notice.NoticeKind != safetyNoticeResumed || notice.EventID != "41" || notice.Payload.Type != "contest.safety_resumed" {
					t.Fatalf("resolution lost its event identity: %+v", notice)
				}
			}
		})
	}
}

func TestContestSafetyResolutionPreservesFrozenLeaderboard(t *testing.T) {
	failure := errors.New("snapshot unavailable")
	for _, tc := range []struct {
		name        string
		mode        string
		from, to    int16
		wantCount   int
		snapshotErr error
	}{
		{name: "running enters freeze", from: ContestStatusRunning, to: ContestStatusFrozen, wantCount: 1},
		{name: "ended reopens frozen", from: ContestStatusEnded, to: ContestStatusFrozen, wantCount: 1},
		{name: "existing freeze retained", from: ContestStatusFrozen, to: ContestStatusFrozen},
		{name: "reopens live standings", from: ContestStatusFrozen, to: ContestStatusRunning},
		{name: "snapshot rollback", from: ContestStatusRunning, to: ContestStatusFrozen, snapshotErr: failure},
		{name: "replay enters freeze", mode: ContestSafetyResolutionReplay, from: ContestStatusRunning, to: ContestStatusFrozen, wantCount: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &contestSafetyStore{snapshotErr: tc.snapshotErr, compensatedStatus: tc.to, state: contestSafetyState{contest: Contest{ID: 17, TenantID: 5, OrganizerID: 7, Mode: ContestModeSolve, Status: tc.from, SafetyPaused: true, SafetyPauseStartedAt: time.Now().Add(-time.Minute), SafetyPauseEventID: "41"}, incidents: []ContestSafetyIncident{{EventID: "41"}}}}
			generator, err := snowflake.NewNode(1)
			if err != nil {
				t.Fatal(err)
			}
			mode := tc.mode
			if mode == "" {
				mode = ContestSafetyResolutionCompensate
			} else {
				store.state.contest.Mode = ContestModeBattle
			}
			svc := Service{store: store, ids: generator, audit: store, roles: contestSafetyRoles{}, sandbox: contestSafetySandbox{}, cfg: config.ContestConfig{MatchmakerBatchSize: 20}}
			ctx := tenant.WithContext(t.Context(), tenant.Identity{TenantID: 5, AccountID: 7})
			_, err = svc.ResolveContestSafety(ctx, 17, mode)
			if tc.snapshotErr != nil {
				if !errors.Is(err, failure) || !store.state.contest.SafetyPaused || store.state.contest.Status != tc.from || len(store.state.snapshots)+len(store.state.notices)+len(store.state.audits) != 0 {
					t.Fatalf("snapshot failure leaked recovery: err=%v state=%+v", err, store.state)
				}
				return
			}
			if err != nil || store.state.contest.SafetyPaused || len(store.state.snapshots) != tc.wantCount {
				t.Fatalf("frozen state lost its matching snapshot: err=%v state=%+v", err, store.state)
			}
			if tc.wantCount == 1 {
				snapshot := store.state.snapshots[0]
				if snapshot.TenantID != 5 || snapshot.ContestID != 17 || snapshot.SnapshotStatus != ContestStatusFrozen || len(snapshot.Ranking) != 1 || snapshot.Ranking[0].TeamID != 71 {
					t.Fatalf("recovery created an unrelated snapshot: %+v", snapshot)
				}
			}
		})
	}
}

func TestContestSafetyResolutionReplacesUnfinishedBattlesAtomically(t *testing.T) {
	failure := errors.New("resolution write failed")
	for _, mode := range []string{ContestSafetyResolutionCompensate, ContestSafetyResolutionReplay} {
		for _, scenario := range []string{"commit", "supersede rollback", "replacement rollback", "queue rollback", "audit rollback"} {
			t.Run(mode+"/"+scenario, func(t *testing.T) {
				endAt := time.Now().Add(time.Hour)
				old := []BattleMatch{
					{ID: 21, TenantID: 5, ContestID: 17, ProblemSeq: 3, EntryAID: 71, EntryBID: 72, SourceRef: "contest:2026:battle:21", ScopeRef: "contest:2026:battle:21", Status: BattleMatchStatusPending},
					{ID: 22, TenantID: 5, ContestID: 17, ProblemSeq: 3, EntryAID: 72, EntryBID: 73, SourceRef: "contest:2026:battle:22", ScopeRef: "contest:2026:battle:22", Status: BattleMatchStatusRunning, SandboxRef: "31", JudgeTaskRef: "41", LeaseToken: "old-lease", AttemptCount: 3},
					{ID: 23, Status: BattleMatchStatusDone, Result: BattleResultAWin, ReplayRef: "s3://replays/completed.json"},
					{ID: 24, Status: BattleMatchStatusFailed},
				}
				store := &contestSafetyStore{state: contestSafetyState{contest: Contest{ID: 17, TenantID: 5, OrganizerID: 7, Mode: ContestModeBattle, Status: ContestStatusRunning, SafetyPaused: true, SafetyPauseStartedAt: time.Now().Add(-time.Minute), SafetyPauseEventID: "41", EndAt: endAt}, incidents: []ContestSafetyIncident{{EventID: "41"}}, matches: old}}
				switch scenario {
				case "supersede rollback":
					store.supersedeErr = failure
				case "replacement rollback":
					store.replayErr = failure
				case "queue rollback":
					store.enqueueErr = failure
				case "audit rollback":
					store.auditErr = failure
				}
				generator, err := snowflake.NewNode(1)
				if err != nil {
					t.Fatal(err)
				}
				svc := Service{store: store, ids: generator, audit: store, roles: contestSafetyRoles{}, sandbox: contestSafetySandbox{}}
				ctx := tenant.WithContext(t.Context(), tenant.Identity{TenantID: 5, AccountID: 7})
				_, err = svc.ResolveContestSafety(ctx, 17, mode)
				if scenario != "commit" {
					if !errors.Is(err, failure) || !store.state.contest.SafetyPaused || !store.state.contest.EndAt.Equal(endAt) || !reflect.DeepEqual(store.state.matches, old) || len(store.state.notices)+len(store.state.audits) != 0 {
						t.Fatalf("partial recovery escaped rollback: err=%v state=%+v", err, store.state)
					}
					return
				}
				if err != nil || store.state.contest.SafetyPaused || len(store.state.matches) != 6 || len(store.state.audits) != 1 {
					t.Fatalf("recovery failed: err=%v state=%+v", err, store.state)
				}
				if (mode == ContestSafetyResolutionCompensate) != store.state.contest.EndAt.After(endAt) {
					t.Fatal("resolution did not preserve its chosen time policy")
				}
				for i := range 2 {
					previous, replacement := store.state.matches[i], store.state.matches[i+4]
					if previous.Status != BattleMatchStatusReplayed || previous.JudgeTaskRef != old[i].JudgeTaskRef || previous.SandboxRef != old[i].SandboxRef || previous.LeaseToken != "" {
						t.Fatalf("old evidence or cleanup state lost: %+v", previous)
					}
					if replacement.ID <= 24 || replacement.SourceRef == previous.SourceRef || replacement.ScopeRef != replacement.SourceRef || replacement.EntryAID != previous.EntryAID || replacement.EntryBID != previous.EntryBID || replacement.ProblemSeq != previous.ProblemSeq || replacement.TenantID != 5 || replacement.ContestID != 17 || replacement.Status != BattleMatchStatusPending || replacement.JudgeTaskRef != "" || replacement.SandboxRef != "" || replacement.AttemptCount != 0 {
						t.Fatalf("replacement inherited revoked execution or changed frozen entries: %+v", replacement)
					}
				}
				if !reflect.DeepEqual(store.state.matches[2:4], old[2:]) {
					t.Fatal("recovery changed a settled match")
				}
				var detail struct {
					ReplayedMatchCount int `json:"replayed_match_count"`
				}
				if err := json.Unmarshal([]byte(store.state.audits[0].Detail), &detail); err != nil || detail.ReplayedMatchCount != 2 || store.state.audits[0].Action != "contest.safety."+mode {
					t.Fatal("resolution audit lost its recovery scope")
				}
				if _, err := svc.ResolveContestSafety(ctx, 17, mode); err == nil || len(store.state.matches) != 6 {
					t.Fatal("repeated recovery created another set of matches")
				}
			})
		}
	}
}

func TestReplayedBattleIgnoresLateJudgeEvents(t *testing.T) {
	match := BattleMatch{ID: 17, TenantID: 5, ContestID: 19, SourceRef: "contest:2026:battle:17", JudgeTaskRef: "41", Status: BattleMatchStatusReplayed}
	store := &replaySettlementStore{current: match}
	judge := replaySettlementJudge{task: contracts.JudgeTaskInfo{SourceRef: match.SourceRef, Status: contracts.JudgeTaskStatusDone}}
	svc := Service{store: store, judge: judge}
	if err := svc.HandleBattleJudgeCompleted(t.Context(), contracts.JudgeCompletedEvent{TenantID: 5, TaskID: 41, SourceRef: match.SourceRef}); err != nil {
		t.Fatal(err)
	}
	if err := svc.HandleBattleJudgeFailed(t.Context(), contracts.JudgeFailedEvent{TenantID: 5, TaskID: 41, SourceRef: match.SourceRef}); err != nil {
		t.Fatal(err)
	}
	if store.rankWrites != 0 || !reflect.DeepEqual(store.current, match) {
		t.Fatal("late event changed the superseded match or standings")
	}
}

type replayCleanupStore struct {
	Store
	TxStore
	completed bool
	token     string
}

func (s *replayCleanupStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if tenantID != 5 {
		return errors.New("cleanup escaped the organizer tenant")
	}
	return fn(ctx, s)
}
func (s *replayCleanupStore) ClaimBattleMatchFinalization(_ context.Context, tenantID, id int64, token string, _ time.Time) (bool, error) {
	if tenantID != 5 || id != 17 {
		return false, errors.New("cleanup changed match identity")
	}
	s.token = token
	return !s.completed, nil
}
func (s *replayCleanupStore) CompleteBattleMatchFinalization(_ context.Context, tenantID, id int64, token string) (bool, error) {
	if tenantID != 5 || id != 17 || token != s.token {
		return false, errors.New("cleanup completed another owner lease")
	}
	s.completed = true
	return true, nil
}

type replayCleanupSandbox struct {
	contracts.ContestSandboxService
	recycle func(context.Context, contracts.SandboxRecycleRequest) error
}

func (s replayCleanupSandbox) RecycleByScopeRef(ctx context.Context, req contracts.SandboxRecycleRequest) error {
	return s.recycle(ctx, req)
}

func TestReplayedBattleCleanupRetriesWithoutJudgeOrScoreSideEffects(t *testing.T) {
	store := &replayCleanupStore{}
	match := BattleMatch{ID: 17, TenantID: 5, ContestID: 19, SourceRef: "contest:2026:battle:17", ScopeRef: "contest:2026:battle:17", Status: BattleMatchStatusReplayed}
	failure := errors.New("sandbox cleanup unavailable")
	calls := 0
	sandbox := replayCleanupSandbox{recycle: func(ctx context.Context, req contracts.SandboxRecycleRequest) error {
		calls++
		_, bounded := ctx.Deadline()
		if !bounded || req.TenantID != 5 || req.SourceRef != match.SourceRef || req.ScopeRef != match.ScopeRef || req.Reason != "battle_replayed" {
			t.Fatalf("cleanup escaped the superseded execution or lost its deadline: %+v", req)
		}
		if calls == 1 {
			return failure
		}
		return nil
	}}
	svc := Service{store: store, sandbox: sandbox, cfg: config.ContestConfig{MatchmakerLeaseDurationMs: 1000}}
	if err := svc.reconcileBattleMatch(t.Context(), match); !errors.Is(err, failure) || store.completed {
		t.Fatalf("cleanup failure was acknowledged: %v", err)
	}
	if err := svc.reconcileBattleMatch(t.Context(), match); err != nil || !store.completed {
		t.Fatalf("cleanup did not recover: %v", err)
	}
	if err := svc.reconcileBattleMatch(t.Context(), match); err != nil || calls != 2 {
		t.Fatalf("completed cleanup was executed again: %v", err)
	}
}

type failedBattleStartExecutionStore struct {
	replayCleanupStore
	current                    BattleMatch
	problem                    ContestProblem
	delayTerminalCAS           time.Duration
	requireBoundedFailureWrite bool
	mu                         sync.Mutex
}

func (s *failedBattleStartExecutionStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if tenantID != s.current.TenantID {
		return errors.New("battle start escaped the organizer tenant")
	}
	return fn(ctx, s)
}

func (s *failedBattleStartExecutionStore) RenewBattleMatchStartLease(_ context.Context, tenantID, id int64, token string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tenantID != s.current.TenantID || id != s.current.ID || token != s.current.LeaseToken {
		return false, errors.New("battle start renewed another worker lease")
	}
	return s.current.Status != BattleMatchStatusFailed, nil
}

func (s *failedBattleStartExecutionStore) GetContest(_ context.Context, tenantID, id int64) (Contest, error) {
	return Contest{ID: id, TenantID: tenantID, OrganizerID: 7}, nil
}

func (s *failedBattleStartExecutionStore) GetContestProblem(_ context.Context, tenantID, contestID int64, problemSeq int32) (ContestProblem, error) {
	if tenantID != s.problem.TenantID || contestID != s.current.ContestID || problemSeq != s.problem.Seq {
		return ContestProblem{}, errors.New("battle start loaded another problem")
	}
	return s.problem, nil
}

func (s *failedBattleStartExecutionStore) GetBattleEntry(_ context.Context, tenantID, id int64) (BattleEntry, error) {
	if tenantID != s.current.TenantID || (id != s.current.EntryAID && id != s.current.EntryBID) {
		return BattleEntry{}, errors.New("battle start loaded another entry")
	}
	return BattleEntry{Role: BattleRoleStrategy}, nil
}

func (s *failedBattleStartExecutionStore) FailBattleMatchStart(ctx context.Context, tenantID, id int64, token string) (BattleMatch, bool, error) {
	if err := ctx.Err(); err != nil {
		return BattleMatch{}, false, err
	}
	if s.requireBoundedFailureWrite {
		if _, ok := ctx.Deadline(); !ok {
			return BattleMatch{}, false, errors.New("failed battle write has no cleanup deadline")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if tenantID != s.current.TenantID || id != s.current.ID || token != s.current.LeaseToken {
		return BattleMatch{}, false, errors.New("battle start failed outside its lease")
	}
	s.current.Status = BattleMatchStatusFailed
	if s.delayTerminalCAS > 0 {
		time.Sleep(s.delayTerminalCAS)
	}
	return s.current, true, nil
}

func (s *failedBattleStartExecutionStore) GetBattleMatch(_ context.Context, tenantID, id int64) (BattleMatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tenantID != s.current.TenantID || id != s.current.ID {
		return BattleMatch{}, errors.New("terminal cleanup loaded another battle match")
	}
	return s.current, nil
}

type failedBattleStartExecutionSandbox struct {
	replayCleanupSandbox
	store           *failedBattleStartExecutionStore
	createErr       error
	cancelReadiness context.CancelFunc
}

func (s *failedBattleStartExecutionSandbox) CreateSandbox(context.Context, contracts.SandboxCreateRequest) (contracts.SandboxInfo, error) {
	if s.createErr != nil {
		return contracts.SandboxInfo{}, s.createErr
	}
	return contracts.SandboxInfo{SandboxID: 31}, nil
}

func (s *failedBattleStartExecutionSandbox) WaitSandboxReady(context.Context, int64, int64, time.Duration) error {
	if s.cancelReadiness != nil {
		s.cancelReadiness()
		s.cancelReadiness = nil
	}
	return errors.New("sandbox failed")
}

func (*failedBattleStartExecutionSandbox) RestoreSandboxArchive(context.Context, contracts.SandboxArchiveRestoreRequest) error {
	return nil
}

func TestBattleStartFailuresFinalizeAfterReleasingStartLease(t *testing.T) {
	snapshot := contracts.SandboxCompositionSnapshot{Workspace: []byte(`{"directory":"/workspace"}`), Spec: contracts.SandboxCompositionSpec{
		ID: "battle", AccessProfile: contracts.SandboxAccessContestBattle,
		Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: "evm", ImageVersion: "1"}},
	}, Runtimes: []contracts.CompiledRuntimeSnapshot{{InstanceCode: "chain", RuntimeID: 1, ImageID: 2, Code: "evm", ImageVersion: "1", ExecutionDigest: strings.Repeat("a", 64), AdapterSpec: []byte(`{"pods":[]}`)}}}
	digest, err := contracts.CanonicalSnapshotDigest(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Digest = digest
	for _, tc := range []struct {
		name                  string
		invalidConfig         bool
		createErr             error
		delayTerminal         time.Duration
		cancelDuringReadiness bool
		wantErr               error
	}{
		{name: "invalid locked composition", invalidConfig: true, wantErr: apperr.ErrContestProblemInvalid},
		{name: "sandbox creation", createErr: errors.New("sandbox API unavailable"), wantErr: apperr.ErrContestSandboxUnavailable},
		{name: "sandbox preparation after terminal CAS races lease renewal", delayTerminal: 1200 * time.Millisecond, wantErr: apperr.ErrContestSandboxUnavailable},
		{name: "parent cancellation during sandbox readiness", cancelDuringReadiness: true, wantErr: apperr.ErrContestSandboxUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			match := BattleMatch{ID: 17, TenantID: 5, ContestID: 19, ProblemSeq: 23, EntryAID: 29, EntryBID: 31, SourceRef: "contest:2026:battle:17", ScopeRef: "contest:2026:battle:17", LeaseToken: "start-worker"}
			problem := ContestProblem{TenantID: match.TenantID, ContestID: match.ContestID, Seq: match.ProblemSeq, CompositionDigest: digest, CompositionSnapshot: &snapshot}
			if tc.invalidConfig {
				problem.CompositionSnapshot = nil
			}
			store := &failedBattleStartExecutionStore{current: match, problem: problem, delayTerminalCAS: tc.delayTerminal, requireBoundedFailureWrite: tc.cancelDuringReadiness}
			sandbox := &failedBattleStartExecutionSandbox{store: store, createErr: tc.createErr}
			ctx := t.Context()
			var cancel context.CancelFunc
			if tc.cancelDuringReadiness {
				ctx, cancel = context.WithCancel(ctx)
				sandbox.cancelReadiness = cancel
				defer cancel()
			}
			calls := 0
			sandbox.replayCleanupSandbox.recycle = func(_ context.Context, req contracts.SandboxRecycleRequest) error {
				calls++
				if store.token == "" || req.TenantID != match.TenantID || req.ScopeRef != match.ScopeRef || req.SourceRef != match.SourceRef || req.Reason != "battle_failed" {
					return errors.New("sandbox was recycled without the terminal delivery lease")
				}
				return nil
			}
			svc := Service{store: store, sandbox: sandbox, cfg: config.ContestConfig{
				MatchmakerLeaseDurationMs: 3000, BattleSandboxReadyTimeoutSeconds: 1, BattleSandboxReadyPollIntervalMs: 1,
			}}
			err := svc.executeBattleMatch(ctx, match)
			if !errors.Is(err, tc.wantErr) || errors.Is(err, errBattleStartTerminalCleanupNeeded) {
				t.Fatalf("battle start did not preserve its error boundary: %v", err)
			}
			if store.current.Status != BattleMatchStatusFailed || !store.completed || calls != 1 {
				t.Fatalf("failed match cleanup did not complete through the delivery lease: status=%d completed=%t calls=%d", store.current.Status, store.completed, calls)
			}
		})
	}
}

type safetyNotificationBus struct {
	eventbus.Bus
	publish func(context.Context, string, any) error
}

func (b safetyNotificationBus) Publish(ctx context.Context, subject string, payload any) error {
	return b.publish(ctx, subject, payload)
}

type safetyDeliveryStore struct {
	Store
	TxStore
	payload                 []byte
	completeErr, commitErr  error
	skipped, published      bool
	attempts, commits       int
	reason                  string
	nextAttempt             time.Time
	privileged, tenantWrite bool
}

func (s *safetyDeliveryStore) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	s.privileged = true
	defer func() { s.privileged = false }()
	return fn(ctx, s)
}
func (s *safetyDeliveryStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if s.privileged || tenantID != 5 {
		return errors.New("delivery write used discovery privileges")
	}
	s.tenantWrite = true
	defer func() { s.tenantWrite = false }()
	if err := fn(ctx, s); err != nil {
		return err
	}
	if s.commitErr == nil {
		s.commits++
	}
	return s.commitErr
}
func (s *safetyDeliveryStore) ListPendingContestSafetyNotifications(_ context.Context, limit, max int32, _ time.Time) ([]ContestSafetyNotificationRef, error) {
	if !s.privileged || limit != 2 || max != 3 {
		return nil, errors.New("unbounded or unprivileged discovery")
	}
	return []ContestSafetyNotificationRef{{ID: 51, TenantID: 5}, {ID: 52, TenantID: 5}}, nil
}
func (s *safetyDeliveryStore) LockPendingContestSafetyNotification(_ context.Context, _, _ int64, _ int32, _ time.Time) ([]byte, error) {
	if !s.tenantWrite {
		return nil, errors.New("missing delivery transaction")
	}
	if s.skipped {
		return nil, pgx.ErrNoRows
	}
	return s.payload, nil
}
func (s *safetyDeliveryStore) CompleteContestSafetyNotificationAttempt(_ context.Context, _, _ int64, published bool, reason string, next time.Time) error {
	s.attempts++
	s.published, s.reason, s.nextAttempt = published, reason, next
	return s.completeErr
}

func TestContestSafetyDeliveryRetainsFrozenRequestAcrossFailures(t *testing.T) {
	want := contracts.NotifySendRequestedEvent{RequestID: "contest:2026:safety:41_2", TenantID: 6, TraceID: "original-trace", Type: "contest.safety_paused", Receivers: []int64{11}, Params: map[string]string{"contest": "final"}, Link: "/student/contests/17"}
	payload, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("broker unavailable")
	for _, scenario := range []string{"broker failure", "ack then write failure", "ack then uncertain commit", "locked elsewhere", "invalid payload", "canceled"} {
		t.Run(scenario, func(t *testing.T) {
			store := &safetyDeliveryStore{payload: payload}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var brokerErr error
			var wantErr error
			switch scenario {
			case "broker failure":
				brokerErr, wantErr = failure, failure
			case "ack then write failure":
				store.completeErr, wantErr = failure, failure
			case "ack then uncertain commit":
				store.commitErr, wantErr = storeerr.ErrCommitOutcomeUnknown, storeerr.ErrCommitOutcomeUnknown
			case "locked elsewhere":
				store.skipped = true
			case "invalid payload":
				store.payload, wantErr = []byte(`{`), apperr.ErrContestNotifyFailed
			case "canceled":
				cancel()
				wantErr = context.Canceled
			}
			calls := 0
			bus := safetyNotificationBus{publish: func(ctx context.Context, subject string, payload any) error {
				calls++
				if !store.tenantWrite || subject != contracts.SubjectNotifySendRequested || logging.TraceFromContext(ctx) != want.TraceID || !reflect.DeepEqual(payload, want) {
					t.Fatalf("delivery changed the committed request or escaped its lock: %+v", payload)
				}
				return brokerErr
			}}
			svc := Service{store: store, bus: bus, cfg: config.ContestConfig{MatchmakerBatchSize: 2, AsyncMaxAttempts: 3, MatchmakerPollIntervalSeconds: 1}}
			before := time.Now()
			err := svc.RunSafetyNotificationsOnce(ctx)
			if !errors.Is(err, wantErr) {
				t.Fatalf("lost failure: got %v want %v", err, wantErr)
			}
			if scenario == "locked elsewhere" || scenario == "canceled" {
				if calls != 0 || store.attempts != 0 {
					t.Fatal("unowned request reached the broker")
				}
				return
			}
			if store.attempts != 2 || (scenario != "invalid payload" && calls != 2) {
				t.Fatal("one failed request blocked the rest of the batch")
			}
			if scenario == "broker failure" || scenario == "invalid payload" {
				if store.commits != 2 || store.published || store.reason == "" || store.nextAttempt.Before(before.Add(time.Second)) {
					t.Fatalf("delivery failure did not commit a delayed retry: %+v", store)
				}
			}
			store.completeErr, store.commitErr, brokerErr, store.payload = nil, nil, nil, payload
			if err := svc.RunSafetyNotificationsOnce(ctx); err != nil || !store.published || store.reason != "" {
				t.Fatalf("same frozen request did not recover: %v", err)
			}
		})
	}
}

func TestContestSafetyNotificationRetryRequiresManagementAndAudit(t *testing.T) {
	failure := errors.New("audit unavailable")
	for _, scenario := range []string{"organizer", "school admin", "other teacher", "audit rollback"} {
		t.Run(scenario, func(t *testing.T) {
			store := &contestSafetyStore{state: contestSafetyState{contest: Contest{ID: 17, TenantID: 5, OrganizerID: 7, SafetyPaused: true}}}
			accountID := int64(7)
			if scenario == "other teacher" || scenario == "school admin" {
				accountID = 8
			}
			if scenario == "audit rollback" {
				store.auditErr = failure
			}
			svc := Service{store: store, audit: store, roles: contestSafetyRoles{admin: scenario == "school admin"}, cfg: config.ContestConfig{AsyncMaxAttempts: 3}}
			ctx := tenant.WithContext(t.Context(), tenant.Identity{TenantID: 5, AccountID: accountID})
			result, err := svc.RetryContestSafetyNotifications(ctx, 17)
			if scenario == "other teacher" || scenario == "audit rollback" {
				if err == nil || store.state.retried || len(store.state.audits) != 0 {
					t.Fatalf("unauthorized or unaudited retry committed: %v", err)
				}
				return
			}
			wantRole := contracts.RoleNumTeacher
			if scenario == "school admin" {
				wantRole = contracts.RoleNumSchoolAdmin
			}
			if err != nil || result.RetriedCount != 3 || !store.state.retried || !store.state.contest.SafetyPaused || len(store.state.audits) != 1 || store.state.audits[0].ActorRole != wantRole {
				t.Fatalf("retry changed safety state or lost the actor: result=%+v err=%v", result, err)
			}
		})
	}
}
