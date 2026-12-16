// judge service_judgers_test 文件验证 J2 判题调用使用冻结组合声明的 runtime 实例。
package judge

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/ids"
	pkgcrypto "chaimir/pkg/crypto"
)

func TestTheoryAnswerBoundary(t *testing.T) {
	body := map[string]any{"q_type": "fill_blank", "blank_count": 2, "max_score": 10, "answer": []string{"one", "two"}, "explanation": "private"}
	key, err := contracts.DecodeTheoryKey(body)
	if err != nil {
		t.Fatal(err)
	}
	for _, public := range []any{key.TheoryFace, key} {
		data, err := json.Marshal(public)
		var fields map[string]any
		if err != nil || json.Unmarshal(data, &fields) != nil || len(fields) != 3 || fields["q_type"] != "fill_blank" || fields["blank_count"] != float64(2) || fields["max_score"] != float64(10) {
			t.Fatalf("unexpected public theory fields: %s, %v", data, err)
		}
	}
	frozen, err := snapshotExpectationForJudger(JudgerTypeTheoryQuestion, body)
	if err != nil || len(frozen) != 4 || frozen["explanation"] != nil {
		t.Fatalf("unexpected private snapshot: %v, %v", frozen, err)
	}
	body["answer"].([]string)[0] = "changed"
	for _, tc := range []struct {
		answer  any
		score   int32
		invalid bool
	}{
		{[]string{" one ", "two"}, 10, false}, {[]string{"", "two"}, 0, false}, {[]any{nil, "two"}, 0, true}, {[]string{"two"}, 0, true},
	} {
		result, err := judgeTheoryQuestion(JudgeTask{InputSnapshot: JudgeInputSnapshot{MaxScore: 10, Expectation: frozen, ExtraInput: map[string]any{"student_answer": tc.answer}}})
		if tc.invalid {
			if !errors.Is(err, apperr.ErrJudgeSubmitInvalid) {
				t.Fatalf("malformed answer: %v", err)
			}
			continue
		}
		if err != nil || result.Score != tc.score {
			t.Fatalf("score %d, expected %d: %v", result.Score, tc.score, err)
		}
	}
	body["answer"] = []string{"", "two"}
	if _, err := snapshotExpectationForJudger(JudgerTypeTheoryQuestion, body); !errors.Is(err, apperr.ErrJudgerConfigInvalid) {
		t.Fatalf("incomplete private answer: %v", err)
	}
}

type catalogStartupStore struct {
	Store
	TxStore
	mu      sync.Mutex
	judgers []Judger
	updated []Judger
}

func (s *catalogStartupStore) PlatformTx(ctx context.Context, run func(context.Context, TxStore) error) error {
	return run(ctx, s)
}

func (s *catalogStartupStore) ListJudgers(context.Context) ([]Judger, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Judger(nil), s.judgers...), nil
}

func (s *catalogStartupStore) GetJudgerByID(_ context.Context, id int64) (Judger, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.judgers {
		if item.ID == id {
			return item, nil
		}
	}
	return Judger{}, errors.New("judger not found")
}

func (s *catalogStartupStore) GetJudgeTaskInfo(context.Context, int64, int64) (JudgeTaskInfo, error) {
	return JudgeTaskInfo{}, errors.New("catalog startup must not read tenant tasks")
}

func (s *catalogStartupStore) UpdateJudgerExecutionState(_ context.Context, original Judger, spec JudgerResourceSpec, selftest, status int16) (Judger, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	original.ResourceSpec, original.SelftestStatus, original.Status = spec, selftest, status
	s.updated = append(s.updated, original)
	for i := range s.judgers {
		if s.judgers[i].ID == original.ID {
			s.judgers[i] = original
			break
		}
	}
	return original, nil
}

type catalogStartupAudit struct{}

func (catalogStartupAudit) Write(context.Context, audit.Entry) error { return nil }

type catalogStartupSandbox struct {
	contracts.JudgeSandboxService
	store *catalogStartupStore
	t     *testing.T
}

func (s catalogStartupSandbox) CompilePlatformSandboxComposition(context.Context, contracts.SandboxCompositionSpec, []contracts.SandboxPrivateSidecarSpec) (contracts.SandboxCompositionSnapshot, error) {
	if len(s.store.updated) != 1 || s.store.updated[0].Code != contracts.JudgerCodeTheoryQuestion ||
		s.store.updated[0].SelftestStatus != JudgerSelftestPassed || s.store.updated[0].Status != JudgerStatusAvailable {
		s.t.Fatal("external image preparation began before native theory selftest and writeback")
	}
	return contracts.SandboxCompositionSnapshot{}, errors.New("external image unavailable")
}

func TestCatalogStartupMakesNativeTheoryReadyBeforeExternalImages(t *testing.T) {
	store := &catalogStartupStore{judgers: []Judger{
		{ID: 1, Code: "static-scan", Type: JudgerTypeStaticScan, Status: JudgerStatusAvailable,
			ResourceSpec: JudgerResourceSpec{CompositionSnapshot: contracts.SandboxCompositionSnapshot{
				Spec: contracts.SandboxCompositionSpec{ID: "scan", AccessProfile: contracts.SandboxAccessJudgePrivate}}}},
		{ID: 2, Code: contracts.JudgerCodeTheoryQuestion, Type: JudgerTypeTheoryQuestion,
			SelftestStatus: JudgerSelftestPending, Status: JudgerStatusDisabled},
	}}
	svc := &Service{store: store, audit: catalogStartupAudit{}, sandbox: catalogStartupSandbox{store: store, t: t}}
	if err := svc.ReconcileJudgerCatalogOnce(t.Context()); err == nil {
		t.Fatal("external image preparation failure was lost")
	}
	if len(store.updated) != 2 || store.updated[1].Status != JudgerStatusDisabled {
		t.Fatalf("failed external judger remained available: %v", store.updated)
	}
}

type catalogSerializingSandbox struct {
	contracts.JudgeSandboxService
	started  chan int
	release  chan struct{}
	prepares atomic.Int32
}

func (s *catalogSerializingSandbox) CompilePlatformSandboxComposition(_ context.Context, spec contracts.SandboxCompositionSpec, _ []contracts.SandboxPrivateSidecarSpec) (contracts.SandboxCompositionSnapshot, error) {
	return contracts.SandboxCompositionSnapshot{Spec: spec, Digest: "sha256:serialized"}, nil
}

func (s *catalogSerializingSandbox) PrepareCompositions(context.Context, []string) error {
	attempt := int(s.prepares.Add(1))
	s.started <- attempt
	<-s.release
	return errors.New("temporary image distribution failure")
}

func TestJudgerCatalogSerializesSameItemPeriodicAndRuntimeEventTriggers(t *testing.T) {
	store := &catalogStartupStore{judgers: []Judger{{
		ID: 2, Code: "onchain-assert", Type: JudgerTypeOnchainAssert, RuntimeRequired: true,
		Status: JudgerStatusDisabled,
		ResourceSpec: JudgerResourceSpec{DisabledReason: "等待运行时自检", CompositionSnapshot: contracts.SandboxCompositionSnapshot{
			Spec: contracts.SandboxCompositionSpec{ID: "judge:onchain-assert", AccessProfile: contracts.SandboxAccessJudgePrivate,
				Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "source-chain", Code: "evm-foundry", ImageVersion: "1.0.0"}}},
		}},
	}}}
	sandbox := &catalogSerializingSandbox{started: make(chan int, 2), release: make(chan struct{}, 2)}
	svc := &Service{store: store, audit: catalogStartupAudit{}, sandbox: sandbox}
	first := make(chan error, 1)
	go func() { first <- svc.ReconcileJudgerCatalogOnce(t.Context()) }()
	select {
	case attempt := <-sandbox.started:
		if attempt != 1 {
			t.Fatalf("first preparation attempt = %d, want 1", attempt)
		}
	case <-time.After(time.Second):
		t.Fatal("periodic catalog reconciliation did not begin its runtime-dependent preparation")
	}
	event := make(chan error, 1)
	go func() {
		event <- svc.ReconcileRuntimeDependentJudgers(t.Context(), contracts.SandboxRuntimeSelftestCompletedEvent{RuntimeCode: "evm-foundry"})
	}()
	select {
	case err := <-event:
		t.Fatalf("runtime completion event returned before the periodic pass finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	sandbox.release <- struct{}{}
	select {
	case attempt := <-sandbox.started:
		if attempt != 2 {
			t.Fatalf("event-triggered preparation attempt = %d, want 2", attempt)
		}
	case <-time.After(time.Second):
		t.Fatal("runtime completion event was lost after the periodic catalog pass")
	}
	sandbox.release <- struct{}{}
	if err := <-first; err == nil {
		t.Fatal("the active preparation failure must remain observable")
	}
	if err := <-event; err == nil {
		t.Fatal("the queued runtime event must report its preparation failure")
	}
	if got := sandbox.prepares.Load(); got != 2 {
		t.Fatalf("periodic pass and queued runtime event started %d preparations, want 2", got)
	}
}

type catalogIndependentSandbox struct {
	contracts.JudgeSandboxService
	started chan string
	release map[string]chan struct{}
}

func (s *catalogIndependentSandbox) CompilePlatformSandboxComposition(_ context.Context, spec contracts.SandboxCompositionSpec, _ []contracts.SandboxPrivateSidecarSpec) (contracts.SandboxCompositionSnapshot, error) {
	digest := "sha256:" + "a000000000000000000000000000000000000000000000000000000000000000"
	if spec.ID == "judge:onchain-assert" {
		digest = "sha256:" + "b000000000000000000000000000000000000000000000000000000000000000"
	}
	return contracts.SandboxCompositionSnapshot{Spec: spec, Digest: digest}, nil
}

func (s *catalogIndependentSandbox) PrepareCompositions(ctx context.Context, digests []string) error {
	digest := digests[0]
	s.started <- digest
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.release[digest]:
		return errors.New("temporary image distribution failure")
	}
}

func TestRuntimeEventDoesNotWaitForUnrelatedJudgerImageDistribution(t *testing.T) {
	store := &catalogStartupStore{judgers: []Judger{
		{ID: 1, Code: "static-scan", Type: JudgerTypeStaticScan, Status: JudgerStatusDisabled,
			ResourceSpec: JudgerResourceSpec{DisabledReason: "等待镜像分发", CompositionSnapshot: contracts.SandboxCompositionSnapshot{
				Spec: contracts.SandboxCompositionSpec{ID: "judge:static-scan", AccessProfile: contracts.SandboxAccessJudgePrivate},
			}}},
		{ID: 2, Code: "onchain-assert", Type: JudgerTypeOnchainAssert, RuntimeRequired: true, Status: JudgerStatusDisabled,
			ResourceSpec: JudgerResourceSpec{DisabledReason: "等待运行时自检", CompositionSnapshot: contracts.SandboxCompositionSnapshot{
				Spec: contracts.SandboxCompositionSpec{ID: "judge:onchain-assert", AccessProfile: contracts.SandboxAccessJudgePrivate,
					Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "source-chain", Code: "evm-foundry", ImageVersion: "1.0.0"}}},
			}}},
	}}
	staticDigest := "sha256:" + "a000000000000000000000000000000000000000000000000000000000000000"
	foundryDigest := "sha256:" + "b000000000000000000000000000000000000000000000000000000000000000"
	sandbox := &catalogIndependentSandbox{started: make(chan string, 3), release: map[string]chan struct{}{
		staticDigest: make(chan struct{}), foundryDigest: make(chan struct{}),
	}}
	svc := &Service{store: store, audit: catalogStartupAudit{}, sandbox: sandbox}
	periodicCtx, cancelPeriodic := context.WithCancel(t.Context())
	defer cancelPeriodic()
	periodic := make(chan error, 1)
	go func() { periodic <- svc.ReconcileJudgerCatalogOnce(periodicCtx) }()
	select {
	case got := <-sandbox.started:
		if got != staticDigest {
			t.Fatalf("periodic pass began digest %s, want unrelated static-scan %s", got, staticDigest)
		}
	case <-time.After(time.Second):
		t.Fatal("periodic catalog pass did not begin the unrelated image distribution")
	}
	event := make(chan error, 1)
	go func() {
		event <- svc.ReconcileRuntimeDependentJudgers(t.Context(), contracts.SandboxRuntimeSelftestCompletedEvent{RuntimeCode: "evm-foundry"})
	}()
	select {
	case got := <-sandbox.started:
		if got != foundryDigest {
			t.Fatalf("runtime event began digest %s, want Foundry judge %s", got, foundryDigest)
		}
	case <-time.After(time.Second):
		t.Fatal("Foundry runtime completion waited behind unrelated static-scan image distribution")
	}
	close(sandbox.release[foundryDigest])
	if err := <-event; err == nil {
		t.Fatal("the Foundry judge image preparation failure must remain observable")
	}
	select {
	case err := <-periodic:
		t.Fatalf("periodic pass finished while its static-scan preparation remained blocked: %v", err)
	default:
	}
	cancelPeriodic()
	close(sandbox.release[staticDigest])
	if err := <-periodic; err == nil {
		t.Fatal("the periodic image preparation failure must remain observable")
	}
}

func TestBoundJudgeScopeKeepsContestSubmissionBindingAtomic(t *testing.T) {
	request := contracts.JudgeSubmitRequest{TenantID: 5, SubmitterTenantID: 9, SourceScope: "contest", SourceRef: "contest:2026:submission:" + ids.Format(12345), SandboxMode: contracts.JudgeSandboxModeFresh}
	if !validBoundJudgeScope(request) {
		t.Fatal("cross-school contest submission must bind in the organizer tenant transaction")
	}
	request.SourceRef = "contest:2026:solve:" + ids.Format(12345)
	if validBoundJudgeScope(request) {
		t.Fatal("legacy or malformed solve source must not bypass task binding")
	}
	request.SourceRef = "contest:2026:submission:" + ids.Format(12345)
	request.SourceScope = "teaching"
	if validBoundJudgeScope(request) {
		t.Fatal("contest submission source must not be bound through another business scope")
	}
	request.SourceScope = "contest"
	request.SubmitterTenantID = request.TenantID
	request.SourceRef = "contest:2026:battle:17"
	request.SandboxMode = contracts.JudgeSandboxModeReuse
	if !validBoundJudgeScope(request) {
		t.Fatal("private battle must retain its existing bound task path")
	}
}

func TestContestTasksRequireBoundRejudge(t *testing.T) {
	for _, tc := range []struct {
		name string
		task JudgeTask
		want bool
	}{
		{name: "contest solve", task: JudgeTask{SourceScope: "contest", SourceRef: "contest:2026:submission:12345"}, want: true},
		{name: "private battle", task: privateBattleTask(), want: true},
		{name: "teaching task", task: JudgeTask{SourceScope: "teaching", SourceRef: "teaching:assignment:12345"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := requiresBoundRejudge(tc.task); got != tc.want {
				t.Fatalf("requiresBoundRejudge() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestJudgeRuntimeInstancesUseExecutionEnvironment(t *testing.T) {
	task := JudgeTask{InputSnapshot: JudgeInputSnapshot{CompositionSnapshot: contracts.SandboxCompositionSnapshot{
		Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "first"}, {InstanceCode: "second"}}},
	}}}
	if got := judgeRuntimeInstances(task); !reflect.DeepEqual(got, []string{"first", "second"}) {
		t.Fatalf("wrong frozen instances: %v", got)
	}
	task.SandboxMode = JudgeSandboxModeReuse
	task.runtimeInstances = []string{"actual"}
	if got := judgeRuntimeInstances(task); !reflect.DeepEqual(got, []string{"actual"}) {
		t.Fatalf("reuse borrowed judge instances: %v", got)
	}
}

// TestOnchainAssertionRejectsMissingValue 验证正式判题不把漏填期望值隐式当作 null。
func TestOnchainAssertionRejectsMissingValue(t *testing.T) {
	sandbox := &chainStepSandbox{}
	service := &Service{sandbox: sandbox}
	task := JudgeTask{TenantID: 5, InputSnapshot: JudgeInputSnapshot{
		CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "locked-chain"}}}},
		Expectation:         map[string]any{"assertions": []any{map[string]any{"target": "balance", "op": "ne"}}},
	}}
	if _, err := service.judgeOnchainAssertions(context.Background(), task, 13); !errors.Is(err, apperr.ErrJudgerConfigInvalid) || len(sandbox.queries) != 0 {
		t.Fatalf("missing value accepted or queried: err=%v queries=%d", err, len(sandbox.queries))
	}
}

type chainStepSandbox struct {
	contracts.JudgeSandboxService
	queries  []contracts.SandboxChainQueryRequest
	response map[string]any
	err      error
	writes   int
}

func (s *chainStepSandbox) ChainDeploy(context.Context, contracts.SandboxChainDeployRequest) (map[string]any, error) {
	s.writes++
	return map[string]any{}, nil
}

func (s *chainStepSandbox) ChainSendTx(context.Context, contracts.SandboxChainTxRequest) (map[string]any, error) {
	s.writes++
	return map[string]any{}, nil
}

func (s *chainStepSandbox) ChainReset(context.Context, contracts.SandboxChainResetRequest) error {
	s.writes++
	return nil
}

// TestOnchainReuseCannotExecuteOfficialSteps 验证现场判题在任何副作用前拒绝执行步骤。
func TestOnchainReuseCannotExecuteOfficialSteps(t *testing.T) {
	for _, op := range []string{"deploy", "tx", "reset", "query"} {
		t.Run(op, func(t *testing.T) {
			sandbox := &chainStepSandbox{}
			service := &Service{sandbox: sandbox}
			task := JudgeTask{TenantID: 5, SandboxMode: JudgeSandboxModeReuse, InputSnapshot: JudgeInputSnapshot{
				CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "locked-chain"}}}},
				Expectation: map[string]any{
					"chain_steps": []any{map[string]any{"op": op, "target": "balance", "payload": map[string]any{"method": "attack"}}},
					"assertions":  []any{map[string]any{"target": "balance", "field": "balance", "op": "eq", "value": float64(7)}},
				},
			}}
			if _, err := service.judgeOnchainAssertions(context.Background(), task, 13); !errors.Is(err, apperr.ErrJudgerConfigInvalid) || sandbox.writes != 0 || len(sandbox.queries) != 0 {
				t.Fatalf("reuse executed official steps: err=%v writes=%d queries=%d", err, sandbox.writes, len(sandbox.queries))
			}
		})
	}
}

type studentChainSandbox struct {
	chainStepSandbox
	balance float64
}

type privateBattleSandbox struct {
	chainStepSandbox
	info    contracts.SandboxInfo
	ops     []string
	blockTx bool
}

func (s *privateBattleSandbox) GetSandbox(context.Context, int64, int64) (contracts.SandboxInfo, error) {
	return s.info, nil
}

func (s *privateBattleSandbox) ChainDeploy(_ context.Context, req contracts.SandboxChainDeployRequest) (map[string]any, error) {
	if req.SourceRef != s.info.SourceRef || req.RuntimeInstance != s.info.RuntimeInstances[0] || req.Payload["project_dir"] != "/workspace/battle/defense" {
		return nil, errors.New("battle deployed the wrong entry")
	}
	s.ops = append(s.ops, "deploy")
	return map[string]any{"contract": "defense", "private_key": "secret"}, nil
}

func (s *privateBattleSandbox) ChainSendTx(ctx context.Context, req contracts.SandboxChainTxRequest) (map[string]any, error) {
	if req.SourceRef != s.info.SourceRef || req.RuntimeInstance != s.info.RuntimeInstances[0] || req.Payload["project_dir"] != "/workspace/battle/attack" {
		return nil, errors.New("battle executed the wrong entry")
	}
	s.ops = append(s.ops, "tx")
	if s.blockTx {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return map[string]any{"tx_hash": "public", "private_key": "secret"}, s.err
}

func (s *privateBattleSandbox) ChainQuery(context.Context, contracts.SandboxChainQueryRequest) (map[string]any, error) {
	s.ops = append(s.ops, "query")
	return map[string]any{"balance": float64(0), "private_key": "secret"}, nil
}

func privateBattleTask() JudgeTask {
	return JudgeTask{TenantID: 5, SubmitterTenantID: 5, SubmitterID: 9, SourceOwnerID: 9, SourceScope: "contest", SourceRef: "contest:2026:battle:17", SandboxMode: JudgeSandboxModeReuse, TargetSandboxRef: "13", InputSnapshot: JudgeInputSnapshot{
		JudgerType: JudgerTypeOnchainAssert, MaxScore: 100, SandboxSourceRef: "contest:2026:battle:17", SandboxCompositionDigest: "locked-battle",
		Expectation: map[string]any{
			"chain_steps": []any{
				map[string]any{"op": "deploy", "payload": map[string]any{"project_dir": "/workspace/battle/defense"}},
				map[string]any{"op": "tx", "payload": map[string]any{"project_dir": "/workspace/battle/attack"}},
			},
			"assertions": []any{map[string]any{"target": "vault", "field": "balance", "op": "eq", "value": float64(0)}},
		},
	}}
}

func privateBattleInfo() contracts.SandboxInfo {
	return contracts.SandboxInfo{SandboxID: 13, TenantID: 5, OwnerAccountID: 9, SourceRef: "contest:2026:battle:17", AccessProfile: contracts.SandboxAccessContestBattle, CompositionDigest: "locked-battle", RuntimeInstances: []string{"battle-chain"}, Status: contracts.SandboxStatusRunning, Phase: contracts.SandboxPhaseFullyReady}
}

func TestPrivateBattleExecutesLockedProgramBeforeAssertions(t *testing.T) {
	for _, fail := range []bool{false, true} {
		sandbox := &privateBattleSandbox{info: privateBattleInfo()}
		if fail {
			sandbox.err = errors.New("battle transaction failed")
		}
		service := &Service{sandbox: sandbox, cfg: config.JudgeConfig{ResultDetailsMaxBytes: 4096}}
		result, err := service.executeTask(context.Background(), privateBattleTask())
		if fail {
			if !errors.Is(err, sandbox.err) || !reflect.DeepEqual(sandbox.ops, []string{"deploy", "tx"}) {
				t.Fatalf("failed battle continued to assertions: ops=%v error=%v", sandbox.ops, err)
			}
			continue
		}
		if err != nil || result.Score != 100 || !result.Passed || !reflect.DeepEqual(sandbox.ops, []string{"deploy", "tx", "query"}) {
			t.Fatalf("battle did not execute both entries: result=%+v ops=%v error=%v", result, sandbox.ops, err)
		}
		if len(result.Replay.Actions) != 3 {
			t.Fatalf("battle replay is incomplete: %+v", result.Replay)
		}
		for i, action := range result.Replay.Actions {
			if action.Seq != int32(i+1) || action.Op != sandbox.ops[i] || action.Output["private_key"] != nil {
				t.Fatalf("battle replay changed order or exposed credentials: %+v", action)
			}
		}
	}
}

func TestPrivateBattleRespectsExecutionDeadline(t *testing.T) {
	engine := &privateBattleSandbox{info: privateBattleInfo(), blockTx: true}
	service := &Service{sandbox: engine}
	task := privateBattleTask()
	task.InputSnapshot.TimeoutSec = 1
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	started := time.Now()
	_, err := service.executeTask(ctx, task)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) >= 2*time.Second || !reflect.DeepEqual(engine.ops, []string{"deploy", "tx"}) {
		t.Fatalf("private program exceeded its own deadline: elapsed=%s ops=%v error=%v", time.Since(started), engine.ops, err)
	}
}

func TestPrivateBattleIdentityCheckAcceptsEveryPublishedM2ReadyPhase(t *testing.T) {
	for _, state := range []struct {
		name   string
		phase  int16
		status int16
	}{
		{"ready without initialization", contracts.SandboxPhaseReady, contracts.SandboxStatusReady},
		{"initialized", contracts.SandboxPhaseFullyReady, contracts.SandboxStatusRunning},
		{"idle ready", contracts.SandboxPhaseReady, contracts.SandboxStatusIdle},
	} {
		t.Run(state.name, func(t *testing.T) {
			sandbox, task := &privateBattleSandbox{info: privateBattleInfo()}, privateBattleTask()
			sandbox.info.Phase, sandbox.info.Status = state.phase, state.status
			service := &Service{sandbox: sandbox}
			id, err := service.resolveReuseSandbox(t.Context(), &task)
			if err != nil || id != sandbox.info.SandboxID || task.accessProfile != contracts.SandboxAccessContestBattle ||
				!reflect.DeepEqual(task.runtimeInstances, sandbox.info.RuntimeInstances) {
				t.Fatalf("private battle rejected M2 phase %d/status %d: id=%d task=%+v err=%v", state.phase, state.status, id, task, err)
			}
		})
	}
}

func TestPrivateBattleRejectsUnprovenSandboxBeforeExecution(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*contracts.SandboxInfo, *JudgeTask)
	}{
		{"wrong sandbox", func(info *contracts.SandboxInfo, _ *JudgeTask) { info.SandboxID++ }},
		{"wrong tenant", func(info *contracts.SandboxInfo, _ *JudgeTask) { info.TenantID++ }},
		{"wrong source", func(info *contracts.SandboxInfo, _ *JudgeTask) { info.SourceRef = "contest:2026:battle:18" }},
		{"wrong task source", func(_ *contracts.SandboxInfo, task *JudgeTask) { task.SourceRef = "contest:2026:submission:18" }},
		{"wrong owner", func(info *contracts.SandboxInfo, _ *JudgeTask) { info.OwnerAccountID++ }},
		{"wrong submitter tenant", func(_ *contracts.SandboxInfo, task *JudgeTask) { task.SubmitterTenantID++ }},
		{"wrong source owner", func(_ *contracts.SandboxInfo, task *JudgeTask) { task.SourceOwnerID++ }},
		{"wrong scope", func(_ *contracts.SandboxInfo, task *JudgeTask) { task.SourceScope = "experiment" }},
		{"changed composition", func(info *contracts.SandboxInfo, _ *JudgeTask) { info.CompositionDigest = "changed" }},
		{"missing composition", func(_ *contracts.SandboxInfo, task *JudgeTask) { task.InputSnapshot.SandboxCompositionDigest = "" }},
		{"preparing", func(info *contracts.SandboxInfo, _ *JudgeTask) { info.Status = contracts.SandboxStatusCreating }},
		{"tools not ready", func(info *contracts.SandboxInfo, _ *JudgeTask) { info.Phase = contracts.SandboxPhaseInitializing }},
		{"student environment", func(info *contracts.SandboxInfo, task *JudgeTask) {
			info.AccessProfile = contracts.SandboxAccessContestSolve
			task.InputSnapshot.ExtraInput = map[string]any{"access_profile": "contest-battle"}
		}},
		{"unrelated private environment", func(info *contracts.SandboxInfo, _ *JudgeTask) {
			info.AccessProfile = contracts.SandboxAccessJudgePrivate
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandbox, task := &privateBattleSandbox{info: privateBattleInfo()}, privateBattleTask()
			tc.change(&sandbox.info, &task)
			service := &Service{sandbox: sandbox}
			if _, err := service.executeTask(context.Background(), task); err == nil || len(sandbox.ops) != 0 {
				t.Fatalf("unproven battle executed: ops=%v error=%v", sandbox.ops, err)
			}
		})
	}
}

func (*studentChainSandbox) GetSandbox(context.Context, int64, int64) (contracts.SandboxInfo, error) {
	return contracts.SandboxInfo{SandboxID: 13, TenantID: 5, SourceRef: "contest:2026:environment", AccessProfile: contracts.SandboxAccessContestSolve, RuntimeInstances: []string{"student-chain"}, Status: contracts.SandboxStatusRunning, Phase: contracts.SandboxPhaseFullyReady}, nil
}

func (s *studentChainSandbox) ChainQuery(_ context.Context, req contracts.SandboxChainQueryRequest) (map[string]any, error) {
	s.queries = append(s.queries, req)
	return map[string]any{"balance": s.balance, "private_key": "hidden"}, nil
}

// TestOnchainJudgesStudentStateOnly 走 worker 现场入口，学生操作前后得分改变而平台不执行攻击。
func TestOnchainJudgesStudentStateOnly(t *testing.T) {
	sandbox := &studentChainSandbox{balance: 7}
	service := &Service{sandbox: sandbox, cfg: config.JudgeConfig{ResultDetailsMaxBytes: 4096}}
	task := JudgeTask{TenantID: 5, SourceRef: "contest:2026:submission:9", SandboxMode: JudgeSandboxModeReuse, TargetSandboxRef: "13", InputSnapshot: JudgeInputSnapshot{
		JudgerType: JudgerTypeOnchainAssert, MaxScore: 100, SandboxSourceRef: "contest:2026:environment",
		CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "platform-judge-chain"}}}},
		Expectation:         map[string]any{"assertions": []any{map[string]any{"target": "vault", "field": "balance", "op": "eq", "value": float64(0)}}},
	}}
	for _, completed := range []bool{false, true} {
		if completed {
			sandbox.balance = 0
		}
		result, err := service.executeTask(context.Background(), task)
		wantScore := int32(0)
		if completed {
			wantScore = 100
		}
		if err != nil || result.Passed != completed || result.Score != wantScore || sandbox.writes != 0 {
			t.Fatalf("platform changed the student result: completed=%t result=%+v error=%v writes=%d", completed, result, err, sandbox.writes)
		}
		if len(result.Replay.Actions) != 1 {
			t.Fatalf("student state query missing from replay: %+v", result.Replay)
		}
		action := result.Replay.Actions[0]
		if action.Seq != 1 || action.Op != "query" || action.Payload["target"] != "vault" || action.Output["balance"] != sandbox.balance {
			t.Fatalf("student state replay changed: %+v", action)
		}
		if _, exists := action.Output["private_key"]; exists {
			t.Fatal("student state replay exposed credentials")
		}
	}
	for _, req := range sandbox.queries {
		if req.RuntimeInstance != "student-chain" || req.SourceRef != "contest:2026:environment" || req.SandboxID != 13 || req.TenantID != 5 {
			t.Fatalf("judgement queried the wrong environment: %+v", req)
		}
	}
}

func (s *chainStepSandbox) ChainQuery(_ context.Context, req contracts.SandboxChainQueryRequest) (map[string]any, error) {
	s.queries = append(s.queries, req)
	if req.RuntimeInstance == "" {
		return nil, apperr.ErrSandboxContractRequestInvalid
	}
	if s.response != nil {
		return s.response, s.err
	}
	return map[string]any{"balance": float64(7), "private_key": "hidden", "nested": map[string]any{"owner": "public", "flag": "hidden"}}, s.err
}

// TestOnchainAssertionsRequireActualField 缺失字段记为未通过，显式 null 仍可判分并留下查询回放。
func TestOnchainAssertionsRequireActualField(t *testing.T) {
	for _, tc := range []struct {
		name   string
		actual map[string]any
		op     string
		value  any
		passed bool
	}{
		{name: "missing eq null", actual: map[string]any{}, op: "eq"},
		{name: "missing ne zero", actual: map[string]any{}, op: "ne", value: float64(0)},
		{name: "missing contains nil text", actual: map[string]any{}, op: "contains", value: "<nil>"},
		{name: "missing exists", actual: map[string]any{}, op: "exists"},
		{name: "explicit null eq null", actual: map[string]any{"result": nil}, op: "eq", passed: true},
		{name: "explicit null ne zero", actual: map[string]any{"result": nil}, op: "ne", value: float64(0), passed: true},
		{name: "explicit null exists", actual: map[string]any{"result": nil}, op: "exists", passed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandbox := &chainStepSandbox{response: tc.actual}
			service := &Service{sandbox: sandbox}
			task := JudgeTask{TenantID: 5, InputSnapshot: JudgeInputSnapshot{
				CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "locked-chain"}}}},
				Expectation:         map[string]any{"assertions": []any{map[string]any{"target": "contract", "field": "result", "op": tc.op, "value": tc.value}}},
				MaxScore:            100,
			}}
			result, err := service.judgeOnchainAssertions(context.Background(), task, 13)
			wantScore := int32(0)
			if tc.passed {
				wantScore = 100
			}
			if err != nil || result.Passed != tc.passed || result.Score != wantScore || len(result.Details) != 1 || result.Details[0].Passed != tc.passed || len(result.Replay.Actions) != 1 || len(sandbox.queries) != 1 {
				t.Fatalf("result=%+v error=%v queries=%+v; want passed=%t score=%d", result, err, sandbox.queries, tc.passed, wantScore)
			}
		})
	}
}

func TestQueryChainStepExecutesAndRecordsSanitizedResult(t *testing.T) {
	queryErr := errors.New("chain query unavailable")
	for _, tc := range []struct {
		name  string
		step  map[string]any
		err   error
		want  error
		calls int
	}{
		{name: "query", step: map[string]any{"op": "query", "target": " balance "}, calls: 1},
		{name: "query error", step: map[string]any{"op": "query", "target": "balance"}, err: queryErr, want: queryErr, calls: 1},
		{name: "missing target", step: map[string]any{"op": "query"}, want: apperr.ErrJudgerConfigInvalid},
		{name: "blank target", step: map[string]any{"op": "query", "target": " "}, want: apperr.ErrJudgerConfigInvalid},
		{name: "numeric target", step: map[string]any{"op": "query", "target": 7}, want: apperr.ErrJudgerConfigInvalid},
		{name: "missing operation", step: map[string]any{}, want: apperr.ErrJudgerConfigInvalid},
		{name: "unknown operation", step: map[string]any{"op": "unknown"}, want: apperr.ErrJudgerConfigInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandbox := &chainStepSandbox{err: tc.err}
			service := &Service{sandbox: sandbox}
			task := JudgeTask{TenantID: 5, SourceRef: "submission:9"}
			action, err := service.runChainStep(context.Background(), task, 13, []string{"locked-chain"}, tc.step)
			if !errors.Is(err, tc.want) || len(sandbox.queries) != tc.calls {
				t.Fatalf("query calls=%d, error=%v; want calls=%d, error=%v", len(sandbox.queries), err, tc.calls, tc.want)
			}
			if tc.calls > 0 {
				req := sandbox.queries[0]
				if req.TenantID != 5 || req.SandboxID != 13 || req.SourceRef != "submission:9" || req.RuntimeInstance != "locked-chain" || req.Target != "balance" {
					t.Fatalf("query scope changed: %+v", req)
				}
			}
			if tc.want != nil {
				if action != nil {
					t.Fatalf("failed step recorded success: %+v", action)
				}
				return
			}
			if action == nil || action.Op != "query" || action.Payload["target"] != "balance" || action.Output["balance"] != float64(7) {
				t.Fatalf("query result not recorded: %+v", action)
			}
			if _, ok := action.Output["private_key"]; ok {
				t.Fatal("query replay leaked private key")
			}
			if _, ok := action.Output["nested"].(map[string]any)["flag"]; ok {
				t.Fatal("nested flag leaked")
			}
		})
	}
}

func TestOnchainQueryStepsPreserveOrderAndStopOnFailure(t *testing.T) {
	for _, failed := range []bool{false, true} {
		sandbox := &chainStepSandbox{}
		if failed {
			sandbox.err = errors.New("query failed")
		}
		service := &Service{sandbox: sandbox}
		task := JudgeTask{TenantID: 5, SourceRef: "submission:9", InputSnapshot: JudgeInputSnapshot{
			MaxScore:            100,
			CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "locked-chain"}}}},
			Expectation: map[string]any{
				"chain_steps": []any{map[string]any{"op": "query", "target": "first"}, map[string]any{"op": "query", "target": "second"}},
				"assertions":  []any{map[string]any{"target": "balance", "op": "eq", "value": float64(7)}},
			},
		}}
		result, err := service.judgeOnchainAssertions(context.Background(), task, 13)
		if failed {
			if !errors.Is(err, sandbox.err) || len(sandbox.queries) != 1 || len(result.Replay.Actions) != 0 {
				t.Fatalf("failed query did not stop: %+v %v", result, err)
			}
			continue
		}
		if err != nil || !result.Passed || result.Score != 100 || len(result.Replay.Actions) != 3 || len(sandbox.queries) != 3 {
			t.Fatalf("query strategy incomplete: %+v %v", result, err)
		}
		for i, target := range []string{"first", "second", "balance"} {
			if result.Replay.Actions[i].Seq != int32(i+1) || result.Replay.Actions[i].Payload["target"] != target || sandbox.queries[i].Target != target {
				t.Fatalf("query order changed: %+v", result.Replay.Actions)
			}
		}
	}
}

func TestChainFlagQueryUsesFrozenRuntimeAndScope(t *testing.T) {
	key := []byte("local-test-hmac-key")
	hash, err := pkgcrypto.HMACSHA256Hex(key, "7")
	if err != nil {
		t.Fatal(err)
	}
	queryErr := errors.New("flag query unavailable")
	for _, tc := range []struct {
		name                    string
		instance                string
		reuse, wrong, inputOnly bool
		err, want               error
		calls                   int
	}{
		{name: "fresh query", instance: "locked-chain", calls: 1},
		{name: "reused environment", instance: "locked-chain", reuse: true, calls: 1},
		{name: "incorrect proof", instance: "locked-chain", wrong: true, calls: 1},
		{name: "missing frozen runtime", want: apperr.ErrJudgerConfigInvalid},
		{name: "query failure", instance: "locked-chain", err: queryErr, want: queryErr, calls: 1},
		{name: "submitted hash needs no chain", inputOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandbox := &chainStepSandbox{err: tc.err}
			service := &Service{sandbox: sandbox, hmacKey: key}
			task := JudgeTask{TenantID: 5, SourceRef: "submission:9", InputSnapshot: JudgeInputSnapshot{
				MaxScore: 100, CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: tc.instance}}}},
				Expectation: map[string]any{"flag_hash": hash, "flag_input_key": "proof", "flag_chain_target": "proof-account", "flag_chain_field": "balance"},
				ExtraInput:  map[string]any{"submitted_flag_hash": hash},
			}}
			if tc.reuse {
				task.SandboxMode = JudgeSandboxModeReuse
				task.runtimeInstances = []string{tc.instance}
				task.InputSnapshot.SandboxSourceRef = "contest:2026:environment"
			}
			if tc.wrong {
				wrong, err := pkgcrypto.HMACSHA256Hex(key, "8")
				if err != nil {
					t.Fatal(err)
				}
				task.InputSnapshot.Expectation["flag_hash"] = wrong
			}
			if tc.inputOnly {
				delete(task.InputSnapshot.Expectation, "flag_chain_target")
			}
			result, err := service.judgeFlag(context.Background(), task, 13)
			if !errors.Is(err, tc.want) || len(sandbox.queries) != tc.calls {
				t.Fatalf("calls=%d err=%v; want calls=%d err=%v", len(sandbox.queries), err, tc.calls, tc.want)
			}
			if tc.want != nil {
				return
			}
			if result.Passed == tc.wrong || result.MaxScore != 100 || len(result.Details) != 1 {
				t.Fatalf("incorrect flag outcome: %+v", result)
			}
			if result.Passed && result.Score != 100 || !result.Passed && result.Score != 0 {
				t.Fatalf("incorrect flag score: %+v", result)
			}
			if tc.calls > 0 {
				req := sandbox.queries[0]
				scope := "submission:9"
				if tc.reuse {
					scope = "contest:2026:environment"
				}
				if req.TenantID != 5 || req.SandboxID != 13 || req.SourceRef != scope || req.RuntimeInstance != "locked-chain" || req.Target != "proof-account" {
					t.Fatalf("flag query scope changed: %+v", req)
				}
			}
			if result.Details[0].Actual != "凭证正确" && result.Details[0].Actual != "凭证不正确" {
				t.Fatalf("flag detail leaked raw state: %+v", result.Details)
			}
		})
	}
}

func TestDeterministicExpectationHandlesJSONMarkers(t *testing.T) {
	if !hasDeterministicExpectation(nil) {
		t.Fatal("missing expectation must not introduce nondeterminism")
	}
	for _, marker := range []string{"random", "wall_clock", "external_network"} {
		for _, tc := range []struct {
			name  string
			value any
			want  bool
		}{
			{name: "null", value: nil, want: true},
			{name: "disabled", value: false, want: true},
			{name: "zero", value: float64(0), want: true},
			{name: "empty text", value: "", want: true},
			{name: "enabled", value: true},
			{name: "nonzero", value: float64(1)},
			{name: "false text is not a boolean", value: "false"},
			{name: "empty object", value: map[string]any{}},
			{name: "empty array", value: []any{}},
		} {
			t.Run(marker+"/"+tc.name, func(t *testing.T) {
				defer func() {
					if p := recover(); p != nil {
						t.Fatalf("JSON marker panicked: %v", p)
					}
				}()
				if got := hasDeterministicExpectation(map[string]any{marker: tc.value}); got != tc.want {
					t.Fatalf("hasDeterministicExpectation(%s=%v)=%v, want %v", marker, tc.value, got, tc.want)
				}
			})
		}
	}
}

func TestJudgerExpectationSnapshotPrivacyAndIsolation(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  int16
		in   map[string]any
		want map[string]any
		err  error
	}{
		{name: "nil command expectation keeps object", typ: JudgerTypeTestcase, want: map[string]any{}},
		{name: "command copies public fields", typ: JudgerTypeStaticScan, in: map[string]any{"command_result": "json"}, want: map[string]any{"command_result": "json"}},
		{name: "command rejects private fields", typ: JudgerTypeTestcase, in: map[string]any{"private_key": "hidden"}, err: apperr.ErrJudgerConfigInvalid},
		{name: "command rejects nondeterminism", typ: JudgerTypeStaticScan, in: map[string]any{"external_network": true}, err: apperr.ErrJudgerConfigInvalid},
		{name: "chain snapshot excludes payload and answer", typ: JudgerTypeOnchainAssert,
			in:   map[string]any{"chain_steps": []any{map[string]any{"op": "tx", "payload": map[string]any{"answer": "hidden"}}}, "assertions": []any{map[string]any{"target": "balance", "op": "eq", "value": float64(7)}}},
			want: map[string]any{"assertion_count": 1, "chain_step_count": 1, "expected_labels": []string{"balance"}, "targets": []string{"balance"}, "operators": []string{"eq"}}},
		{name: "chain needs assertions", typ: JudgerTypeOnchainAssert, err: apperr.ErrJudgerConfigInvalid},
		{name: "checkpoint snapshot excludes standard values", typ: JudgerTypeSimCheckpoint, in: map[string]any{"checkpoint": map[string]any{"secret": 7}, "expected_label": "Finished"}, want: map[string]any{"expected_label": "Finished", "checkpoint_kind": "object", "checkpoint_field_count": 1}},
		{name: "explicit null checkpoint", typ: JudgerTypeSimCheckpoint, in: map[string]any{"checkpoint": nil}, want: map[string]any{"checkpoint_kind": "scalar"}},
		{name: "missing checkpoint", typ: JudgerTypeSimCheckpoint, err: apperr.ErrJudgerConfigInvalid},
		{name: "flag keeps only hash and declared keys", typ: JudgerTypeFlag, in: map[string]any{"flag_hash": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "flag_input_key": "proof", "flag": "hidden", "hmac_secret": "hidden"}, want: map[string]any{"flag_hash": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "flag_input_key": "proof"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := snapshotExpectationForJudger(tc.typ, tc.in)
			if !errors.Is(err, tc.err) || !reflect.DeepEqual(out, tc.want) {
				t.Fatalf("snapshot=%+v err=%v, want %+v err=%v", out, err, tc.want, tc.err)
			}
			if tc.err == nil {
				out["probe"] = "changed"
				if _, exists := tc.in["probe"]; exists {
					t.Fatal("snapshot changed source expectation")
				}
			}
		})
	}
}

func TestJudgerExecutionExpectationRestoresWithoutChangingSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  int16
		in   map[string]any
		err  error
	}{
		{name: "chain full execution data", typ: JudgerTypeOnchainAssert, in: map[string]any{"chain_steps": []any{map[string]any{"op": "query", "target": "balance"}}, "assertions": []any{map[string]any{"target": "balance", "op": "eq", "value": float64(7)}}}},
		{name: "checkpoint full execution data", typ: JudgerTypeSimCheckpoint, in: map[string]any{"checkpoint": map[string]any{"done": true}}},
		{name: "null checkpoint is present", typ: JudgerTypeSimCheckpoint, in: map[string]any{"checkpoint": nil}},
		{name: "missing chain data", typ: JudgerTypeOnchainAssert, err: apperr.ErrJudgerConfigInvalid},
		{name: "missing checkpoint", typ: JudgerTypeSimCheckpoint, err: apperr.ErrJudgerConfigInvalid},
		{name: "nondeterministic chain", typ: JudgerTypeOnchainAssert, in: map[string]any{"assertions": []any{map[string]any{"target": "balance"}}, "random": true}, err: apperr.ErrJudgerConfigInvalid},
		{name: "nondeterministic checkpoint", typ: JudgerTypeSimCheckpoint, in: map[string]any{"checkpoint": nil, "wall_clock": true}, err: apperr.ErrJudgerConfigInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := map[string]any{"audit_only": true}
			out, err := executionExpectationForJudger(tc.typ, tc.in, snapshot)
			if !errors.Is(err, tc.err) {
				t.Fatalf("execution err=%v, want %v", err, tc.err)
			}
			if tc.err != nil {
				return
			}
			if !reflect.DeepEqual(out, tc.in) || !reflect.DeepEqual(snapshot, map[string]any{"audit_only": true}) {
				t.Fatalf("execution replaced audit snapshot or lost full data: out=%+v snapshot=%+v", out, snapshot)
			}
			out["probe"] = "changed"
			if _, exists := tc.in["probe"]; exists {
				t.Fatal("execution changed source expectation")
			}
		})
	}
}

func TestOnchainStepArrayCannotBeSilentlySkipped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		value  any
		absent bool
		want   error
		calls  int
	}{
		{name: "absent steps", absent: true, calls: 1},
		{name: "empty array", value: []any{}, calls: 1},
		{name: "query array", value: []any{map[string]any{"op": "query", "target": "before"}}, calls: 2},
		{name: "null", value: nil, want: apperr.ErrJudgerConfigInvalid},
		{name: "object", value: map[string]any{"op": "query", "target": "before"}, want: apperr.ErrJudgerConfigInvalid},
		{name: "text", value: "invalid", want: apperr.ErrJudgerConfigInvalid},
		{name: "number", value: float64(7), want: apperr.ErrJudgerConfigInvalid},
		{name: "boolean", value: false, want: apperr.ErrJudgerConfigInvalid},
		{name: "null item", value: []any{nil}, want: apperr.ErrJudgerConfigInvalid},
		{name: "empty object item", value: []any{map[string]any{}}, want: apperr.ErrJudgerConfigInvalid},
		{name: "numeric item", value: []any{float64(7)}, want: apperr.ErrJudgerConfigInvalid},
		{name: "uppercase operation", value: []any{map[string]any{"op": "QUERY", "target": "before"}}, want: apperr.ErrJudgerConfigInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := &chainStepSandbox{}
			service := &Service{sandbox: engine}
			expectation := map[string]any{"assertions": []any{map[string]any{"target": "balance", "op": "eq", "value": float64(7)}}}
			if !tc.absent {
				expectation["chain_steps"] = tc.value
			}
			out, err := service.judgeOnchainAssertions(context.Background(), JudgeTask{TenantID: 5, SourceRef: "submission:9", InputSnapshot: JudgeInputSnapshot{MaxScore: 100, Expectation: expectation, CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "locked-chain"}}}}}}, 13)
			if !errors.Is(err, tc.want) || len(engine.queries) != tc.calls {
				t.Fatalf("array accepted or dropped: result=%+v err=%v query calls=%d; want err=%v calls=%d", out, err, len(engine.queries), tc.want, tc.calls)
			}
			if tc.want == nil && (!out.Passed || out.Score != 100) {
				t.Fatalf("valid steps changed outcome: %+v", out)
			}
		})
	}
}

func TestOnchainTargetPreflightPreventsPartialExecution(t *testing.T) {
	for _, mode := range []string{"unknown-assertion", "ambiguous-step", "no-chain", "malformed-assertion", "unknown-step", "bad-payload", "bad-query"} {
		t.Run(mode, func(t *testing.T) {
			engine := &privateBattleSandbox{info: privateBattleInfo()}
			task := privateBattleTask()
			task.accessProfile = contracts.SandboxAccessContestBattle
			task.runtimeInstances = []string{"battle-chain"}
			switch mode {
			case "unknown-assertion":
				task.InputSnapshot.Expectation["assertions"].([]any)[0].(map[string]any)["runtime_instance"] = "foreign"
			case "ambiguous-step":
				task.runtimeInstances = append(task.runtimeInstances, "other")
			case "no-chain":
				task.runtimeInstances = nil
			case "malformed-assertion":
				task.InputSnapshot.Expectation["assertions"] = append(task.InputSnapshot.Expectation["assertions"].([]any), map[string]any{"target": "balance", "op": "invalid"})
			case "unknown-step":
				task.InputSnapshot.Expectation["chain_steps"] = append(task.InputSnapshot.Expectation["chain_steps"].([]any), map[string]any{"op": "invalid"})
			case "bad-payload":
				task.InputSnapshot.Expectation["chain_steps"] = append(task.InputSnapshot.Expectation["chain_steps"].([]any), map[string]any{"op": "tx", "payload": "invalid"})
			case "bad-query":
				task.InputSnapshot.Expectation["chain_steps"] = append(task.InputSnapshot.Expectation["chain_steps"].([]any), map[string]any{"op": "query", "target": 17})
			}
			_, err := (&Service{sandbox: engine}).judgeOnchainAssertions(context.Background(), task, 13)
			if !errors.Is(err, apperr.ErrJudgerConfigInvalid) || len(engine.ops) != 0 {
				t.Fatalf("invalid later target caused partial execution: err=%v ops=%v", err, engine.ops)
			}
		})
	}
}

func TestOnchainMultiRuntimeSelectionIgnoresWorkspaceAndOrder(t *testing.T) {
	for _, order := range [][]string{{"a", "b"}, {"b", "a"}} {
		engine := &chainStepSandbox{}
		refs := make([]contracts.CompositionRuntimeRef, 0, len(order))
		for _, instance := range order {
			refs = append(refs, contracts.CompositionRuntimeRef{InstanceCode: instance})
		}
		task := JudgeTask{TenantID: 5, SourceRef: "submission:9", InputSnapshot: JudgeInputSnapshot{MaxScore: 100,
			CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: refs}},
			Expectation: map[string]any{
				"chain_steps": []any{map[string]any{"op": "query", "target": "before", "runtime_instance": "b"}},
				"assertions":  []any{map[string]any{"target": "balance", "op": "eq", "value": float64(7), "runtime_instance": "b"}},
			},
		}}
		result, err := (&Service{sandbox: engine}).judgeOnchainAssertions(context.Background(), task, 13)
		if err != nil || !result.Passed || len(engine.queries) != 2 {
			t.Fatalf("multi-runtime execution failed: result=%+v err=%v queries=%v", result, err, engine.queries)
		}
		for _, req := range engine.queries {
			if req.RuntimeInstance != "b" {
				t.Fatalf("workspace or order selected target: %+v", req)
			}
		}
	}
}

func TestChainFlagSnapshotRetainsExplicitMultiChainTarget(t *testing.T) {
	key := []byte("local-test-hmac-key")
	hash, err := pkgcrypto.HMACSHA256Hex(key, "7")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []any{" second ", nil, "", 7} {
		original := map[string]any{"flag_hash": hash, "flag_input_key": "proof", "flag_chain_target": "proof-account", "flag_chain_field": "balance", "runtime_instance": target, "private_key": "must-not-be-frozen"}
		frozen, err := snapshotExpectationForJudger(JudgerTypeFlag, original)
		if target != " second " {
			if !errors.Is(err, apperr.ErrJudgerConfigInvalid) {
				t.Fatalf("invalid instance accepted: %v %v", target, err)
			}
			continue
		}
		if err != nil || frozen["runtime_instance"] != "second" || frozen["private_key"] != nil || original["runtime_instance"] != " second " {
			t.Fatalf("snapshot lost target or retained secret: %+v %v", frozen, err)
		}
		engine := &chainStepSandbox{}
		task := JudgeTask{TenantID: 5, SourceRef: "submission:9", InputSnapshot: JudgeInputSnapshot{
			MaxScore: 100, Expectation: frozen,
			CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "first"}, {InstanceCode: "second"}}}},
		}}
		result, err := (&Service{sandbox: engine, hmacKey: key}).judgeFlag(context.Background(), task, 13)
		if err != nil || !result.Passed || len(engine.queries) != 1 || engine.queries[0].RuntimeInstance != "second" {
			t.Fatalf("frozen multi-chain target not used: %+v %v %+v", result, err, engine.queries)
		}
	}
}

func TestFreshChainProgramFailsBeforeSandboxCreation(t *testing.T) {
	task := JudgeTask{SandboxMode: JudgeSandboxModeFresh, InputSnapshot: JudgeInputSnapshot{
		JudgerType:          JudgerTypeOnchainAssert,
		CompositionSnapshot: contracts.SandboxCompositionSnapshot{Spec: contracts.SandboxCompositionSpec{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain"}}}},
		Expectation: map[string]any{
			"chain_steps": []any{map[string]any{"op": "deploy"}},
			"assertions":  []any{map[string]any{"target": "balance", "op": "invalid"}},
		},
	}}
	id, fresh, err := (&Service{}).resolveSandbox(context.Background(), &task, "submission:9")
	if !errors.Is(err, apperr.ErrJudgerConfigInvalid) || id != 0 || fresh {
		t.Fatalf("invalid config allocated sandbox: id=%d fresh=%v err=%v", id, fresh, err)
	}
}

func TestJudgeEventStorageSubjectsRejectUnsupportedAndMismatchedPayloads(t *testing.T) {
	for _, subject := range []string{contracts.SubjectJudgeCompleted, contracts.SubjectJudgeFailed} {
		code, err := judgeEventSubjectCode(subject)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := judgeEventSubjectName(code)
		if err != nil || decoded != subject {
			t.Fatalf("subject round trip: %q, %v", decoded, err)
		}
	}
	if _, err := judgeEventSubjectCode("judge.unknown"); err == nil {
		t.Fatal("accepted unsupported subject")
	}
	if _, err := judgeEventSubjectName(3); err == nil {
		t.Fatal("accepted unsupported stored subject")
	}
	completed := contracts.JudgeCompletedEvent{TenantID: 9, TraceID: "judge-event-trace"}
	failed := contracts.JudgeFailedEvent{TenantID: 9, TraceID: "judge-event-trace"}
	cases := []struct {
		name    string
		payload any
		tenant  int64
		subject string
		valid   bool
	}{
		{"completed", completed, 9, contracts.SubjectJudgeCompleted, true},
		{"failed", failed, 9, contracts.SubjectJudgeFailed, true},
		{"wrong subject", completed, 9, contracts.SubjectJudgeFailed, false},
		{"wrong tenant", completed, 10, contracts.SubjectJudgeCompleted, false},
		{"missing trace", contracts.JudgeFailedEvent{TenantID: 9}, 9, contracts.SubjectJudgeFailed, false},
		{"untyped payload", map[string]any{"tenant_id": 9}, 9, contracts.SubjectJudgeCompleted, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateJudgeOutboxPayload(tc.payload, tc.tenant, tc.subject)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
		})
	}
}

func TestJudgerResourceSnapshotJSON(t *testing.T) {
	for _, tc := range []struct {
		id, digest string
		present    bool
	}{
		{"", "", false}, {" ", " ", false}, {"judge:pending", "", true}, {"judge:frozen", "digest", true},
	} {
		spec := JudgerResourceSpec{CompositionSnapshot: contracts.SandboxCompositionSnapshot{
			Spec: contracts.SandboxCompositionSpec{ID: tc.id}, Digest: tc.digest, Workspace: json.RawMessage("{}"),
		}}
		raw, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Snapshot *contracts.SandboxCompositionSnapshot `json:"composition_snapshot"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		if (result.Snapshot != nil) != tc.present || tc.present && (result.Snapshot.Spec.ID != tc.id || result.Snapshot.Digest != tc.digest) {
			t.Errorf("id=%q digest=%q: %s", tc.id, tc.digest, raw)
		}
	}
}

func TestJudgerStoredPolicySeparatesPendingDeclarationAndFrozenFacts(t *testing.T) {
	snapshot := contracts.SandboxCompositionSnapshot{Workspace: json.RawMessage("{}"), Spec: contracts.SandboxCompositionSpec{ID: "judge:stored", AccessProfile: contracts.SandboxAccessJudgePrivate}, PrivateSidecars: []contracts.SandboxPrivateSidecarSpec{{Name: "evaluator", ImageURL: "registry.test/judge@sha256:example", MountDomains: []string{"judge-private"}}}}
	var err error
	snapshot.Digest, err = contracts.CanonicalSnapshotDigest(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	spec := JudgerResourceSpec{MaxRetries: 2, CompositionSnapshot: snapshot, Command: []string{"judge"},
		ExecTarget: "judge/evaluator"}
	raw, err := spec.StorageJSON()
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["composition_snapshot"]; ok {
		t.Fatal("compiled catalog duplicated private snapshot")
	}
	if _, ok := fields["execution_sidecars"]; ok {
		t.Fatal("compiled catalog duplicated private containers")
	}
	if _, ok := fields["pending_composition"]; ok {
		t.Fatal("compiled catalog retained pending declaration")
	}
	restored, err := parseJudgerResourceSpec(raw, JudgerTypeStaticScan, false, snapshot)
	if err != nil || restored.CompositionSnapshot.Digest != snapshot.Digest || restored.MaxRetries != 2 || !reflect.DeepEqual(restored.CompositionSnapshot.PrivateSidecars, snapshot.PrivateSidecars) {
		t.Fatalf("frozen fact reconstruction failed: %v %v", restored, err)
	}
	spec.CompositionSnapshot.Digest = ""
	pending, err := spec.StorageJSON()
	if err != nil {
		t.Fatal(err)
	}
	restored, err = parseJudgerResourceSpec(pending, JudgerTypeStaticScan, false, contracts.SandboxCompositionSnapshot{})
	if err != nil || restored.CompositionSnapshot.Digest != "" || restored.CompositionSnapshot.Spec.ID != snapshot.Spec.ID || !reflect.DeepEqual(restored.CompositionSnapshot.PrivateSidecars, snapshot.PrivateSidecars) {
		t.Fatalf("pending recovery lost declaration: %v %v", restored, err)
	}
	if _, err := parseJudgerResourceSpec(pending, JudgerTypeStaticScan, false, snapshot); err == nil {
		t.Fatal("stored pending and compiled facts were both accepted")
	}
	if _, err := parseJudgerResourceSpec([]byte(`{"composition_snapshot":{}}`), JudgerTypeTheoryQuestion, false, snapshot); err == nil {
		t.Fatal("retired full snapshot storage was accepted")
	}
	if _, err := parseJudgerResourceSpec([]byte(`{"execution_sidecars":[]}`), JudgerTypeStaticScan, false, snapshot); err == nil {
		t.Fatal("retired duplicate sidecar policy was accepted")
	}
	response, err := json.Marshal(restored)
	if err != nil {
		t.Fatal(err)
	}
	var responseFields map[string]json.RawMessage
	if err := json.Unmarshal(response, &responseFields); err != nil {
		t.Fatal(err)
	}
	if _, duplicated := responseFields["execution_sidecars"]; duplicated {
		t.Fatal("management response duplicated sidecars")
	}
	for _, field := range []string{"secret_env", "ports", "probes", "volume_mounts"} {
		raw := []byte(`{"execution_sidecars":[{"name":"evaluator","` + field + `":[]}]}`)
		if _, err := parseJudgerExecutionSpec(raw, JudgerTypeFlag, false); err == nil {
			t.Fatalf("unsupported private container field %s was silently dropped", field)
		}
	}

	input := JudgeInputSnapshot{JudgerType: JudgerTypeTheoryQuestion, CompositionSnapshot: snapshot, MaxScore: 100}
	raw, err = json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	fields = nil
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"composition_snapshot", "execution_sidecars", "judger_version", "code_hash"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("private task retained %s", key)
		}
		fields[key] = json.RawMessage("{}")
		bad, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeSnapshot(bad); err == nil {
			t.Fatalf("retired input %s was accepted", key)
		}
		delete(fields, key)
	}
}

func TestJudgerUsesSinglePositiveTimeoutAndRejectsUnusedComposition(t *testing.T) {
	judger := Judger{Code: contracts.JudgerCodeTheoryQuestion, Type: JudgerTypeTheoryQuestion,
		TimeoutSec: 37, Status: JudgerStatusAvailable, SelftestStatus: JudgerSelftestPassed}
	frozen, err := judger.ExecutionSnapshot()
	if err != nil || frozen.TimeoutSec != 37 {
		t.Fatalf("catalog timeout was not frozen: %v %v", frozen, err)
	}
	request := JudgerRequest{Code: "timeout-check", Name: "Timeout", Type: JudgerTypeFlag,
		TimeoutSec: 37, Status: JudgerStatusAvailable, ResourceSpec: json.RawMessage(`{}`)}
	if _, err := validateJudgerRequest(request); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []int32{0, -1} {
		request.TimeoutSec = invalid
		if _, err := validateJudgerRequest(request); err == nil {
			t.Fatalf("invalid timeout accepted: %d", invalid)
		}
	}
	request.TimeoutSec = 37
	request.ResourceSpec = json.RawMessage(`{"timeout_sec":99}`)
	if _, err := validateJudgerRequest(request); err == nil {
		t.Fatal("retired timeout override accepted")
	}
	if _, err := parseJudgerResourceSpec(request.ResourceSpec, JudgerTypeFlag, false, contracts.SandboxCompositionSnapshot{}); err == nil {
		t.Fatal("stored timeout override accepted")
	}
	for _, typ := range []int16{JudgerTypeFlag, JudgerTypeManual, JudgerTypeTheoryQuestion} {
		if _, err := parseJudgerResourceSpec([]byte("{}"), typ, false, contracts.SandboxCompositionSnapshot{Digest: "sha256:unused"}); err == nil {
			t.Fatalf("native judger %d accepted frozen sandbox facts", typ)
		}
		if _, err := parseJudgerResourceSpec([]byte(`{"pending_composition":{}}`), typ, false, contracts.SandboxCompositionSnapshot{}); err == nil {
			t.Fatalf("native judger %d accepted pending sandbox declaration", typ)
		}
	}
}

type judgeStartupSandbox struct {
	contracts.JudgeSandboxService
	created   contracts.SandboxCreateRequest
	destroyed []contracts.SandboxControlRequest
	wait      func(context.Context, int64, int64, time.Duration) error
}

func (s *judgeStartupSandbox) CreateSandbox(_ context.Context, req contracts.SandboxCreateRequest) (contracts.SandboxInfo, error) {
	s.created = req
	return contracts.SandboxInfo{SandboxID: 17}, nil
}

func (s *judgeStartupSandbox) WaitSandboxReady(ctx context.Context, tenantID, sandboxID int64, interval time.Duration) error {
	return s.wait(ctx, tenantID, sandboxID, interval)
}

func (s *judgeStartupSandbox) DestroySandbox(ctx context.Context, req contracts.SandboxControlRequest) error {
	if _, ok := ctx.Deadline(); ok && ctx.Err() == nil {
		s.destroyed = append(s.destroyed, req)
	}
	return nil
}

func TestFreshJudgeStartupFailureReclaimsOnlyThisAttempt(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cause, want error
	}{
		{"startup deadline", context.DeadlineExceeded, apperr.ErrJudgeTimeout},
		{"worker canceled", context.Canceled, apperr.ErrJudgeWorkerFailed},
		{"sandbox failed", errors.New("initialization failed"), apperr.ErrJudgeWorkerFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				sb := &judgeStartupSandbox{wait: func(waitCtx context.Context, tenantID, sandboxID int64, interval time.Duration) error {
					deadline, ok := waitCtx.Deadline()
					if !ok || time.Until(deadline) != 3*time.Second || interval != 250*time.Millisecond || tenantID != 5 || sandboxID != 17 {
						t.Fatal("incorrect scope or startup budget")
					}
					switch tc.cause {
					case context.Canceled:
						cancel()
					case context.DeadlineExceeded:
						<-waitCtx.Done()
					default:
						return tc.cause
					}
					return waitCtx.Err()
				}}
				service := Service{sandbox: sb, cfg: config.JudgeConfig{SandboxReadyGraceSeconds: 2, SandboxReadyPollIntervalMs: 250, InputTimeoutSeconds: 1}}
				task := JudgeTask{ID: 23, TenantID: 5, SourceRef: "contest:2026:submission:9", LeaseToken: "attempt-a", SandboxMode: JudgeSandboxModeFresh, InputSnapshot: JudgeInputSnapshot{JudgerType: JudgerTypeTestcase, TimeoutSec: 1}}
				_, err := service.executeTask(ctx, task)
				if !errors.Is(err, tc.want) || !errors.Is(err, tc.cause) {
					t.Fatalf("incorrect startup error %v", err)
				}
				if sb.created.ScopeRef != task.SourceRef || sb.created.SourceRef == "" || sb.created.SourceRef == task.SourceRef || len(sb.destroyed) != 1 {
					t.Fatalf("unexpected sandbox creation or cleanup count %d", len(sb.destroyed))
				}
				if got := sb.destroyed[0]; got.TenantID != 5 || got.SandboxID != 17 || got.SourceRef != sb.created.SourceRef {
					t.Fatalf("wrong cleanup scope %+v", got)
				}
			})
		})
	}
}
