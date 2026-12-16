// service_checkpoint_test 验证检查点绑定环境与实例沙箱引用的唯一映射。
package experiment

import (
	"context"
	"errors"
	"strings"
	"testing"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/tenant"
	"chaimir/pkg/snowflake"

	"github.com/jackc/pgx/v5"
)

type checkpointJudgeStore struct {
	checkpointViewStore
	inst           ExperimentInstance
	cp             CheckpointComponent
	result         CheckpointResult
	locked         bool
	inTx           bool
	upserts        int
	upsertErr      error
	touchErr       error
	lookupErr      error
	members        []GroupMember
	memberReadErr  error
	groupLockErr   error
	operations     []string
	onInstanceLock func()
}

func (s *checkpointJudgeStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.inTx {
		return errors.New("nested experiment transaction")
	}
	s.inTx = true
	defer func() { s.inTx = false }()
	s.locked = false
	return fn(ctx, s)
}

func (s *checkpointJudgeStore) GetInstanceForUpdate(context.Context, int64, int64) (ExperimentInstance, error) {
	s.operations = append(s.operations, "instance")
	s.locked = true
	if s.onInstanceLock != nil {
		s.onInstanceLock()
	}
	return s.inst, nil
}

func (s *checkpointJudgeStore) GetGroupForUpdate(context.Context, int64, int64) (ExperimentGroup, error) {
	s.operations = append(s.operations, "group")
	return ExperimentGroup{ID: s.inst.GroupID, ExperimentID: s.inst.ExperimentID}, s.groupLockErr
}

func (s *checkpointJudgeStore) ListGroupMembers(context.Context, int64, int64) ([]GroupMember, error) {
	s.operations = append(s.operations, "members")
	return s.members, s.memberReadErr
}

func (s *checkpointJudgeStore) GetInstance(context.Context, int64, int64) (ExperimentInstance, error) {
	return s.inst, nil
}

func (s *checkpointJudgeStore) ListCheckpoints(context.Context, int64, int64) ([]CheckpointResult, error) {
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	if !s.locked {
		return nil, errors.New("checkpoint binding read before instance lock")
	}
	if s.result.SubmissionID == 0 {
		return nil, nil
	}
	return []CheckpointResult{s.result}, nil
}

func (s *checkpointJudgeStore) GetExperiment(context.Context, int64, int64) (Experiment, error) {
	return Experiment{ID: 9, CourseID: 13, Components: ComponentConfig{Checkpoints: []CheckpointComponent{s.cp}}}, nil
}

func (s *checkpointJudgeStore) UpsertCheckpoint(_ context.Context, result CheckpointResult) (CheckpointResult, error) {
	if s.upsertErr != nil {
		return CheckpointResult{}, s.upsertErr
	}
	if result.CheckpointID == s.result.CheckpointID && result.SubmissionID < s.result.SubmissionID {
		return CheckpointResult{}, pgx.ErrNoRows
	}
	s.upserts++
	s.result = result
	return result, nil
}

type checkpointBindingTx struct{}

func (s *checkpointJudgeStore) JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if ctx.Value(checkpointBindingTx{}) != tenantID {
		return errors.New("missing same-tenant judge transaction")
	}
	return fn(ctx, s)
}

func (s *checkpointJudgeStore) TouchInstance(ctx context.Context, tenantID, instanceID int64) (ExperimentInstance, error) {
	return s.inst, s.touchErr
}

type checkpointInputJudge struct {
	contracts.ExperimentJudgeService
	store        *checkpointJudgeStore
	requiresCode bool
	requireErr   error
	submissions  []contracts.JudgeSubmitRequest
	tasks        map[int64]contracts.JudgeTaskInfo
	getErr       error
	submitErr    error
	commitErr    error
	onSubmit     func()
	beforeCommit func(contracts.JudgeTaskInfo)
	nextTaskID   int64
}

func (j *checkpointInputJudge) GetJudgeInputRequirements(context.Context, int64, string, string, contracts.JudgeInputContext) (contracts.JudgeInputRequirements, error) {
	return contracts.JudgeInputRequirements{RequiresCode: j.requiresCode}, j.requireErr
}

func (j *checkpointInputJudge) SubmitBoundJudgeTask(ctx context.Context, req contracts.JudgeSubmitRequest, bind func(context.Context, contracts.JudgeTaskInfo) error) (contracts.JudgeTaskInfo, error) {
	j.submissions = append(j.submissions, req)
	if j.submitErr != nil {
		return contracts.JudgeTaskInfo{}, j.submitErr
	}
	if j.requiresCode != (req.CodeStorageKey != "" && req.CodeHash != "") {
		return contracts.JudgeTaskInfo{}, errors.New("judge input violates code requirement")
	}
	if j.nextTaskID == 0 {
		j.nextTaskID = 31
	}
	task := contracts.JudgeTaskInfo{TaskID: j.nextTaskID, SourceRef: req.SourceRef, Status: contracts.JudgeTaskStatusQueued}
	j.nextTaskID++
	if j.onSubmit != nil {
		j.onSubmit()
	}
	if err := ctx.Err(); err != nil {
		return contracts.JudgeTaskInfo{}, err
	}
	if j.store == nil || j.store.inTx || req.TenantID != req.SubmitterTenantID || req.SourceScope != contracts.JudgeSourceScopeExperiment {
		return contracts.JudgeTaskInfo{}, errors.New("invalid experiment submission")
	}
	result, upserts := j.store.result, j.store.upserts
	if err := bind(context.WithValue(ctx, checkpointBindingTx{}, req.TenantID), task); err != nil {
		j.store.result, j.store.upserts = result, upserts
		return contracts.JudgeTaskInfo{}, err
	}
	if j.beforeCommit != nil {
		j.beforeCommit(task)
	}
	if j.tasks == nil {
		j.tasks = map[int64]contracts.JudgeTaskInfo{}
	}
	j.tasks[task.TaskID] = task
	if j.commitErr != nil {
		return contracts.JudgeTaskInfo{}, j.commitErr
	}
	return task, nil
}

func (j *checkpointInputJudge) GetJudgeTask(_ context.Context, _ int64, taskID int64) (contracts.JudgeTaskInfo, error) {
	return j.tasks[taskID], j.getErr
}

func TestJudgeCheckpointBindingFailureRollsBackTask(t *testing.T) {
	writeErr := errors.New("checkpoint write failed")
	for _, tc := range []string{"cancelled", "binding", "touch", "limited"} {
		t.Run(tc, func(t *testing.T) {
			store := &checkpointJudgeStore{inst: ExperimentInstance{ID: 21, TenantID: 5, OwnerAccountID: 7, ExperimentID: 9, SourceRef: "experiment:2026:instance:21", Status: InstanceStatusRunning}, cp: CheckpointComponent{ID: "cp", ItemCode: "item", ItemVersion: "1"}}
			generator, err := snowflake.NewNode(0)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7}))
			defer cancel()
			wantErr := writeErr
			judge := &checkpointInputJudge{store: store, onSubmit: func() {
				switch tc {
				case "cancelled":
					cancel()
					wantErr = context.Canceled
				case "binding":
					store.upsertErr = writeErr
				case "touch":
					store.touchErr = writeErr
				}
			}}
			if tc == "limited" {
				wantErr = apperr.ErrJudgeSubmitRateLimited
				judge.submitErr = wantErr
			}
			_, err = (&Service{store: store, judge: judge, ids: generator}).JudgeCheckpoint(ctx, 21, "cp", JudgeCheckpointRequest{})
			if tc == "limited" && apperr.AsAppError(err).UserCode() != apperr.CodeJudgeSubmitRateLimited {
				t.Fatalf("limit reported as engine failure: %v", err)
			}
			if !errors.Is(err, wantErr) || len(judge.tasks) != 0 || store.result.SubmissionID != 0 {
				t.Fatalf("err=%v, tasks=%v, binding=%+v", err, judge.tasks, store.result)
			}
		})
	}
}

// 重新判分和相同题目的不同检查点都必须拥有独立任务；实例资源归属保持稳定。
func TestJudgeCheckpointCreatesFreshSubmissions(t *testing.T) {
	for _, anotherCheckpoint := range []bool{false, true} {
		t.Run(map[bool]string{false: "same checkpoint", true: "same item in another checkpoint"}[anotherCheckpoint], func(t *testing.T) {
			store := &checkpointJudgeStore{inst: ExperimentInstance{ID: 21, TenantID: 5, OwnerAccountID: 7, ExperimentID: 9, SourceRef: "experiment:2026:instance:21", Status: InstanceStatusRunning}, cp: CheckpointComponent{ID: "cp", ItemCode: "item", ItemVersion: "1", Mode: contracts.JudgeSandboxModeFresh, Score: 100}}
			generator, err := snowflake.NewNode(0)
			if err != nil {
				t.Fatal(err)
			}
			judge := &checkpointInputJudge{store: store, requiresCode: true}
			judge.onSubmit = func() {
				if store.inTx {
					t.Error("M3 submission holds an M7 connection")
				}
			}
			svc := &Service{store: store, judge: judge, ids: generator}
			ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7})
			for i, key := range []string{"archive/before.tar", "archive/edited.tar"} {
				if i == 1 && anotherCheckpoint {
					store.cp.ID = "another"
				}
				_, err = svc.JudgeCheckpoint(ctx, 21, store.cp.ID, JudgeCheckpointRequest{CodeStorageKey: key, CodeHash: key})
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(judge.tasks) != 2 {
				t.Fatalf("tasks=%d, want 2 for different submissions", len(judge.tasks))
			}
			for _, req := range judge.submissions {
				if req.SourceRef == store.inst.SourceRef || !auth.ValidSourceRef(req.SourceRef) {
					t.Fatalf("submission source=%q", req.SourceRef)
				}
			}
			if judge.submissions[1].CodeStorageKey != "archive/edited.tar" {
				t.Fatal("latest code was not submitted")
			}
		})
	}
}

// 回调在实例锁内读取当前任务绑定，已被新任务替代的终态不再回写。
func TestCheckpointTerminalEventsUseCurrentSubmission(t *testing.T) {
	for _, kind := range []string{"completed", "failed"} {
		for _, stale := range []bool{false, true} {
			t.Run(kind+map[bool]string{false: " current", true: " stale"}[stale], func(t *testing.T) {
				source := "experiment:2026:judge:21-101-cp"
				store := &checkpointJudgeStore{inst: ExperimentInstance{ID: 21, TenantID: 5, ExperimentID: 9, SourceRef: "experiment:2026:instance:21", Status: InstanceStatusRunning}, cp: CheckpointComponent{ID: "cp", Score: 40}, result: CheckpointResult{SubmissionID: 101, TenantID: 5, InstanceID: 21, CheckpointID: "cp", JudgeTaskRef: "31", Score: 7, BindingOutput: map[string]any{"height": 8}}}
				if stale {
					store.result.SubmissionID = 102
					store.result.JudgeTaskRef = "32"
				}
				status := contracts.JudgeTaskStatusDone
				if kind == "failed" {
					status = contracts.JudgeTaskStatusFailed
				}
				judge := &checkpointInputJudge{tasks: map[int64]contracts.JudgeTaskInfo{31: {TaskID: 31, TenantID: 5, SourceRef: source, Status: status, Result: contracts.JudgeTaskResult{Passed: true, Score: 50, MaxScore: 100}}}}
				svc := &Service{store: store, judge: judge}
				var err error
				if kind == "completed" {
					err = svc.HandleJudgeCompleted(context.Background(), contracts.JudgeCompletedEvent{TenantID: 5, TaskID: 31, SourceRef: source})
				} else {
					err = svc.HandleJudgeFailed(context.Background(), contracts.JudgeFailedEvent{TenantID: 5, TaskID: 31, SourceRef: source})
				}
				if err != nil {
					t.Fatal(err)
				}
				if stale {
					if store.upserts != 0 || store.result.Score != 7 {
						t.Fatalf("stale event wrote %+v", store.result)
					}
					return
				}
				want := float64(20)
				if kind == "failed" {
					want = 0
				}
				if store.result.Score != want || store.result.BindingOutput["height"] != 8 {
					t.Fatalf("current result=%+v", store.result)
				}
			})
		}
	}
}

func TestDelayedFailureDoesNotOverwriteRejudgedSuccess(t *testing.T) {
	const source = "experiment:2026:judge:21-101-cp"
	store := &checkpointJudgeStore{
		inst:   ExperimentInstance{ID: 21, TenantID: 5, ExperimentID: 9, SourceRef: "experiment:2026:instance:21", Status: InstanceStatusRunning},
		cp:     CheckpointComponent{ID: "cp", Score: 40},
		result: CheckpointResult{SubmissionID: 101, TenantID: 5, InstanceID: 21, CheckpointID: "cp", JudgeTaskRef: "31"},
	}
	judge := &checkpointInputJudge{tasks: map[int64]contracts.JudgeTaskInfo{31: {
		TaskID: 31, TenantID: 5, SourceRef: source, Status: contracts.JudgeTaskStatusFailed,
	}}}
	store.onInstanceLock = func() {
		// Model a successful rejudge committed before this handler acquires the lock.
		task := judge.tasks[31]
		task.Status = contracts.JudgeTaskStatusDone
		task.Result = contracts.JudgeTaskResult{Passed: true, Score: 50, MaxScore: 100}
		judge.tasks[31] = task
		store.result.Passed, store.result.Score = true, 20
	}
	svc := &Service{store: store, judge: judge}
	if err := svc.HandleJudgeFailed(context.Background(), contracts.JudgeFailedEvent{TenantID: 5, TaskID: 31, SourceRef: source}); err != nil {
		t.Fatal(err)
	}
	if store.upserts != 0 || !store.result.Passed || store.result.Score != 20 {
		t.Fatalf("old failure overwrote a successful rejudge: %+v", store.result)
	}
}

func TestCheckpointTaskCannotFinishBeforeBindingCommit(t *testing.T) {
	for _, loseConfirmation := range []bool{false, true} {
		store := &checkpointJudgeStore{inst: ExperimentInstance{ID: 21, TenantID: 5, OwnerAccountID: 7, ExperimentID: 9, SourceRef: "experiment:2026:instance:21", Status: InstanceStatusRunning}, cp: CheckpointComponent{ID: "cp", ItemCode: "item", ItemVersion: "1", Score: 40}}
		generator, err := snowflake.NewNode(0)
		if err != nil {
			t.Fatal(err)
		}
		judge := &checkpointInputJudge{store: store, beforeCommit: func(info contracts.JudgeTaskInfo) {
			if len(store.operations) == 0 || store.result.JudgeTaskRef != ids.Format(info.TaskID) || store.result.SubmissionID <= 0 {
				t.Fatalf("task committed without binding: %+v", store.result)
			}
		}}
		if loseConfirmation {
			judge.commitErr = errors.New("commit acknowledgement lost")
		}
		svc := &Service{store: store, judge: judge, ids: generator}
		ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7})
		if _, err := svc.JudgeCheckpoint(ctx, 21, "cp", JudgeCheckpointRequest{}); !errors.Is(err, judge.commitErr) {
			t.Fatal(err)
		}
		task := judge.tasks[31]
		task.Status = contracts.JudgeTaskStatusDone
		task.Result = contracts.JudgeTaskResult{Passed: true, Score: 75, MaxScore: 100}
		judge.tasks[31] = task
		event := contracts.JudgeCompletedEvent{TenantID: 5, TaskID: 31, SourceRef: task.SourceRef}
		if err := svc.HandleJudgeCompleted(ctx, event); err != nil {
			t.Fatal(err)
		}
		if !store.result.Passed || store.result.Score != 30 || store.result.JudgeTaskRef != "31" {
			t.Fatalf("terminal result=%+v", store.result)
		}
		store.result = CheckpointResult{}
		if err := svc.HandleJudgeCompleted(ctx, event); !errors.Is(err, apperr.ErrExperimentCheckpointInvalid) {
			t.Fatalf("missing binding err=%v", err)
		}
	}
}

func TestJudgeCheckpointRejectsBindingAfterInstanceChanges(t *testing.T) {
	bindErr := errors.New("binding failed")
	for _, failure := range []string{"binding", "finished", "resumed"} {
		t.Run(failure, func(t *testing.T) {
			store := &checkpointJudgeStore{inst: ExperimentInstance{ID: 21, TenantID: 5, OwnerAccountID: 7, ExperimentID: 9, SourceRef: "experiment:2026:instance:21", ScopeRef: "run-one", Status: InstanceStatusRunning}, cp: CheckpointComponent{ID: "cp", ItemCode: "item", ItemVersion: "1"}}
			generator, err := snowflake.NewNode(0)
			if err != nil {
				t.Fatal(err)
			}
			judge := &checkpointInputJudge{store: store}
			judge.onSubmit = func() {
				switch failure {
				case "finished":
					store.inst.Status = InstanceStatusFinished
				case "resumed":
					store.inst.ScopeRef = "run-two"
				default:
					store.upsertErr = bindErr
				}
			}
			ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7})
			_, err = (&Service{store: store, judge: judge, ids: generator}).JudgeCheckpoint(ctx, 21, "cp", JudgeCheckpointRequest{})
			wantErr := error(apperr.ErrExperimentInstanceStateInvalid)
			if strings.HasPrefix(failure, "binding") {
				wantErr = bindErr
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("error=%v", err)
			}
			if len(judge.tasks) != 0 || store.upserts != 0 {
				t.Fatalf("tasks=%v, writes=%d", judge.tasks, store.upserts)
			}
		})
	}
}

func TestJudgeCheckpointRechecksGroupAtBinding(t *testing.T) {
	readErr, lockErr := errors.New("membership read failed"), errors.New("group lock failed")
	for _, change := range []string{"removed", "member read failure", "group lock failure", "still member"} {
		t.Run(change, func(t *testing.T) {
			store := &checkpointJudgeStore{inst: ExperimentInstance{ID: 21, TenantID: 5, OwnerAccountID: 11, GroupID: 17, ExperimentID: 9, SourceRef: "experiment:2026:instance:21", Status: InstanceStatusRunning}, cp: CheckpointComponent{ID: "cp", ItemCode: "item", ItemVersion: "1"}, members: []GroupMember{{StudentID: 7}}}
			generator, err := snowflake.NewNode(0)
			if err != nil {
				t.Fatal(err)
			}
			judge := &checkpointInputJudge{store: store}
			judge.onSubmit = func() {
				store.operations = nil
				switch change {
				case "removed":
					store.members = nil
				case "member read failure":
					store.memberReadErr = readErr
				case "group lock failure":
					store.groupLockErr = lockErr
				}
			}
			ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7})
			_, err = (&Service{store: store, judge: judge, ids: generator}).JudgeCheckpoint(ctx, 21, "cp", JudgeCheckpointRequest{})
			wantErr := map[string]error{"removed": apperr.ErrExperimentInstanceAccessDenied, "member read failure": readErr, "group lock failure": lockErr}[change]
			if !errors.Is(err, wantErr) {
				t.Fatalf("member change=%s error=%v, expected=%v; checkpoint writes=%d", change, err, wantErr, store.upserts)
			}
			if change == "still member" {
				if store.upserts != 1 || len(judge.tasks) != 1 {
					t.Fatalf("allowed member: writes=%d tasks=%v", store.upserts, judge.tasks)
				}
			} else if store.upserts != 0 || len(judge.tasks) != 0 {
				t.Fatalf("rejected binding: writes=%d tasks=%v", store.upserts, judge.tasks)
			}
			wantOrder := "group,instance,members"
			if change == "group lock failure" {
				wantOrder = "group"
			}
			if strings.Join(store.operations, ",") != wantOrder {
				t.Fatalf("lock/read order=%v, expected=%s", store.operations, wantOrder)
			}
		})
	}
}

func TestJudgeCheckpointRetainsNewestConcurrentSubmission(t *testing.T) {
	store := &checkpointJudgeStore{inst: ExperimentInstance{ID: 21, TenantID: 5, OwnerAccountID: 7, ExperimentID: 9, SourceRef: "experiment:2026:instance:21", Status: InstanceStatusRunning}, cp: CheckpointComponent{ID: "cp", ItemCode: "item", ItemVersion: "1"}}
	generator, err := snowflake.NewNode(0)
	if err != nil {
		t.Fatal(err)
	}
	judge := &checkpointInputJudge{store: store, requiresCode: true}
	svc := &Service{store: store, judge: judge, ids: generator}
	ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7})
	judge.onSubmit = func() {
		judge.onSubmit = nil
		if _, err := svc.JudgeCheckpoint(ctx, 21, "cp", JudgeCheckpointRequest{CodeStorageKey: "new.tar", CodeHash: "new"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.JudgeCheckpoint(ctx, 21, "cp", JudgeCheckpointRequest{CodeStorageKey: "old.tar", CodeHash: "old"}); err == nil {
		t.Fatal("older submission overwrote the newer binding")
	}
	if store.result.JudgeTaskRef != "32" || len(judge.tasks) != 1 || judge.tasks[32].TaskID != 32 {
		t.Fatalf("binding=%+v, tasks=%v", store.result, judge.tasks)
	}
}

func TestCheckpointSubmissionSourceIsBoundedAndUnambiguous(t *testing.T) {
	valid := "experiment:2026:judge:9223372036854775807-9223372036854775807-" + strings.Repeat("a", 64)
	if len(valid) > 128 || !auth.ValidSourceRef(valid) {
		t.Fatalf("source length=%d", len(valid))
	}
	got, err := parseCheckpointSubmission(valid)
	if err != nil || got.checkpointID != strings.Repeat("a", 64) || got.instanceSource != "experiment:2026:instance:9223372036854775807" {
		t.Fatalf("parsed=%+v, error=%v", got, err)
	}
	for _, source := range []string{"experiment:2026:instance:21", "experiment:2026:judge:21-101", "experiment:2026:judge:021-101-cp", "experiment:2026:judge:21-0-cp", "experiment:2026:judge:21-101--cp"} {
		if _, err := parseCheckpointSubmission(source); err == nil {
			t.Errorf("accepted source %q", source)
		}
	}
}

type checkpointInputSandbox struct {
	contracts.ExperimentSandboxService
	saves int
}

func (s *checkpointInputSandbox) SaveSandboxFiles(context.Context, contracts.SandboxSaveRequest) (contracts.SandboxWorkspaceSave, error) {
	s.saves++
	return contracts.SandboxWorkspaceSave{CodeStorageKey: "archive/current.tar", CodeHash: "current-hash"}, nil
}

// 非代码判题不应依赖文件归档；M3 负责按锁定题目和模式决定输入要求。
func TestJudgeCheckpointUsesRequiredInput(t *testing.T) {
	lookupErr := errors.New("judge requirements unavailable")
	tests := []struct {
		name         string
		mode         string
		withSandbox  bool
		requiresCode bool
		requireErr   error
		wantSaves    int
	}{
		{name: "reuse chain assertion", mode: contracts.JudgeSandboxModeReuse, withSandbox: true},
		{name: "flag with workspace", mode: contracts.JudgeSandboxModeFresh, withSandbox: true},
		{name: "simulation without workspace", mode: contracts.JudgeSandboxModeFresh},
		{name: "manual without workspace", mode: contracts.JudgeSandboxModeFresh},
		{name: "fresh code from workspace", mode: contracts.JudgeSandboxModeFresh, withSandbox: true, requiresCode: true, wantSaves: 1},
		{name: "fresh code from explicit reference", mode: contracts.JudgeSandboxModeFresh, requiresCode: true},
		{name: "requirements failure", mode: contracts.JudgeSandboxModeFresh, withSandbox: true, requireErr: lookupErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &checkpointJudgeStore{
				inst: ExperimentInstance{ID: 21, TenantID: 5, OwnerAccountID: 7, ExperimentID: 9, SourceRef: "experiment:2026:instance:21", Status: InstanceStatusRunning},
				cp:   CheckpointComponent{ID: "cp", ItemCode: "item", ItemVersion: "1", Mode: tt.mode, Score: 100},
			}
			if tt.withSandbox {
				store.inst.SandboxRefs = []SandboxRef{{ComponentID: "env", SandboxID: 101}}
				store.cp.EnvID = "env"
			}
			judge := &checkpointInputJudge{store: store, requiresCode: tt.requiresCode, requireErr: tt.requireErr}
			sandbox := &checkpointInputSandbox{}
			generator, err := snowflake.NewNode(0)
			if err != nil {
				t.Fatal(err)
			}
			svc := &Service{store: store, judge: judge, sandbox: sandbox, ids: generator}
			req := JudgeCheckpointRequest{}
			if tt.requiresCode && !tt.withSandbox {
				req.CodeStorageKey, req.CodeHash = "archive/direct.tar", "direct-hash"
			}
			ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7})
			_, err = svc.JudgeCheckpoint(ctx, 21, "cp", req)
			if tt.requireErr != nil {
				if !errors.Is(err, tt.requireErr) || len(judge.submissions) != 0 {
					t.Fatalf("lookup failure = %v, submissions = %d", err, len(judge.submissions))
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if len(judge.submissions) != 1 {
					t.Fatalf("submissions = %d", len(judge.submissions))
				}
				got := judge.submissions[0]
				if tt.requiresCode && tt.withSandbox && got.CodeStorageKey != "archive/current.tar" {
					t.Fatalf("code reference = %q", got.CodeStorageKey)
				}
				if tt.requiresCode && !tt.withSandbox && got.CodeStorageKey != "archive/direct.tar" {
					t.Fatalf("code reference = %q", got.CodeStorageKey)
				}
				if tt.mode == contracts.JudgeSandboxModeReuse && got.TargetSandboxRef != "101" {
					t.Fatalf("reuse sandbox = %q", got.TargetSandboxRef)
				}
				if tt.mode == contracts.JudgeSandboxModeReuse && got.SandboxSourceRef != store.inst.SourceRef {
					t.Fatalf("reuse source = %q, want instance %q", got.SandboxSourceRef, store.inst.SourceRef)
				}
			}
			if sandbox.saves != tt.wantSaves {
				t.Fatalf("workspace archives = %d, want %d", sandbox.saves, tt.wantSaves)
			}
		})
	}
}

// TestSandboxRefForCheckpointUsesBoundEnvironment prevents judging against a different stage environment.
func TestSandboxRefForCheckpointUsesBoundEnvironment(t *testing.T) {
	instance := ExperimentInstance{SandboxRefs: []SandboxRef{
		{ComponentID: "env-first", Stage: 1, SandboxID: ids.ID(101)},
		{ComponentID: "env-second", Stage: 2, SandboxID: ids.ID(202)},
	}}

	tests := []struct {
		name       string
		checkpoint CheckpointComponent
		wantID     ids.ID
		wantFound  bool
	}{
		{name: "uses explicitly bound environment", checkpoint: CheckpointComponent{EnvID: "env-second"}, wantID: ids.ID(202), wantFound: true},
		{name: "does not fall through when bound environment is inactive", checkpoint: CheckpointComponent{EnvID: "env-later"}},
		{name: "unbound checkpoint uses overall environment", checkpoint: CheckpointComponent{}, wantID: ids.ID(101), wantFound: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref, found := sandboxRefForCheckpoint(tt.checkpoint, instance)
			if found != tt.wantFound {
				t.Fatalf("sandboxRefForCheckpoint() found = %v, want %v", found, tt.wantFound)
			}
			if found && ref.SandboxID != tt.wantID {
				t.Fatalf("sandboxRefForCheckpoint() sandbox_id = %d, want %d", ref.SandboxID, tt.wantID)
			}
		})
	}
}
