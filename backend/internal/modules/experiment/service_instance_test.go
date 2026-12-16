// service_instance_test 验证当前判分、阶段编排与实例结算边界。
package experiment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/upload"
	"chaimir/pkg/logging"
	"chaimir/pkg/snowflake"

	"github.com/jackc/pgx/v5"
)

func TestEventJSONContract(t *testing.T) {
	var event contracts.SandboxRecycledEvent
	for _, raw := range []string{"", "null", `{"tenant_id":7,"tenant_id":8}`, `{"tenant_id":7,"extra":1}`, `{"Tenant_ID":7}`, `{} {}`} {
		if err := eventbus.Decode([]byte(raw), &event, apperr.ErrExperimentEventFailed); !errors.Is(err, apperr.ErrExperimentEventFailed) {
			t.Errorf("invalid event %q: %v", raw, err)
		}
	}
	if err := eventbus.Decode([]byte(`{"tenant_id":9007199254740993,"trace_id":"event"}`), &event, apperr.ErrExperimentEventFailed); err != nil || event.TenantID != 9007199254740993 {
		t.Fatalf("event=%+v err=%v", event, err)
	}
}

func TestEventRegistrationKeepsOrderAndStopsOnFailure(t *testing.T) {
	subjects := []string{
		contracts.SubjectJudgeCompleted,
		contracts.SubjectJudgeFailed,
		contracts.SubjectSandboxRecycled,
		contracts.SubjectSandboxFailed,
		contracts.SubjectTeachingCourseEnded,
	}
	cause := errors.New("registration failed")
	for _, tc := range []struct {
		name   string
		failAt int
		want   []string
	}{
		{"all registered", 0, subjects},
		{"first failure stops registration", 2, subjects[:2]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered []string
			bus := eventRegistrationProbe{subscribe: func(subject, queue string, handler eventbus.Handler) error {
				if queue != "experiment-workers" || handler == nil {
					t.Fatalf("invalid registration: subject=%q queue=%q handler missing=%v", subject, queue, handler == nil)
				}
				registered = append(registered, subject)
				if len(registered) == tc.failAt {
					return cause
				}
				return nil
			}}
			err := SubscribeEvents(bus, &Service{})
			if (tc.failAt == 0 && err != nil) || (tc.failAt != 0 && !errors.Is(err, cause)) {
				t.Fatalf("SubscribeEvents() = %v, injected failure at %d", err, tc.failAt)
			}
			if !reflect.DeepEqual(registered, tc.want) {
				t.Fatalf("registration order = %v, want %v", registered, tc.want)
			}
		})
	}
}

type eventRegistrationProbe struct {
	eventbus.Bus
	subscribe func(string, string, eventbus.Handler) error
}

func (b eventRegistrationProbe) Subscribe(subject, queue string, handler eventbus.Handler) error {
	return b.subscribe(subject, queue, handler)
}

type eventOutboxFailureProbe struct {
	Store
	TxStore
	eventbus.Bus
	publishErr error
	published  int
	markErr    error
	item       ExperimentEventOutbox
	reason     string
}

func (p *eventOutboxFailureProbe) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, p)
}

func (p *eventOutboxFailureProbe) Publish(context.Context, string, any) error {
	p.published++
	return p.publishErr
}

func (p *eventOutboxFailureProbe) MarkExperimentEventOutboxFailed(ctx context.Context, tenantID, id int64, reason, lease string) (ExperimentEventOutbox, error) {
	p.item = ExperimentEventOutbox{TenantID: tenantID, ID: id, LeaseToken: lease, TraceID: logging.TraceFromContext(ctx)}
	p.reason = reason
	return ExperimentEventOutbox{}, p.markErr
}

func TestExperimentOutboxFailureRecordsRedactedReasonWithinColumn(t *testing.T) {
	root := errors.New("broker declined credential=fixture-secret; detail\x00\xff " + strings.Repeat("拒", 300))
	markErr := errors.New("outbox acknowledgement failed")
	probe := &eventOutboxFailureProbe{publishErr: apperr.ErrExperimentEventFailed.WithCause(root), markErr: markErr}
	svc := &Service{store: probe, bus: probe}
	item := ExperimentEventOutbox{
		TenantID: 11, ID: 12, LeaseToken: "outbox-lease", TraceID: "outbox-trace",
		Subject: contracts.SubjectExperimentScored, Payload: []byte(`{}`),
	}
	err := svc.publishExperimentEvent(context.Background(), item)
	if !errors.Is(err, root) || !errors.Is(err, markErr) {
		t.Fatalf("publish failure lost a cause: %v", err)
	}
	if probe.item.TenantID != item.TenantID || probe.item.ID != item.ID || probe.item.LeaseToken != item.LeaseToken || probe.item.TraceID != item.TraceID {
		t.Fatalf("writeback changed outbox ownership: %+v", probe.item)
	}
	if !utf8.ValidString(probe.reason) || utf8.RuneCountInString(probe.reason) != 255 || !strings.Contains(probe.reason, `broker declined credential=***; detail\x00`+"\uFFFD") || strings.ContainsRune(probe.reason, 0) || strings.Contains(probe.reason, "fixture-secret") {
		t.Errorf("writeback reason was not redacted and bounded with the root cause intact: %q", probe.reason)
	}
}

func TestStagePreflightRegistrationUsesStagedInputsAndCurrentMembers(t *testing.T) {
	store, svc, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	store.inst.GroupID = 3
	store.members = []GroupMember{{StudentID: 7}, {StudentID: 8}}
	engine := &instanceControlSandbox{store: store, initial: true}
	svc.sandbox = engine
	envs := []EnvComponent{{ID: "env-a", InitCodeRef: "saved-code", InitScriptRef: "init-script", KeepAlive: true, KeepAliveMinutes: 10}}
	pending, err := svc.prepareStageSandboxes(ctx, store.inst, 2, envs)
	if err != nil || len(pending) != 1 || len(store.sandboxRows) != 0 {
		t.Fatalf("preflight wrote or lost resource: %v / %+v", err, store.sandboxRows)
	}
	store.members[1].StudentID = 9
	err = store.TenantTx(ctx, 5, func(ctx context.Context, tx TxStore) error {
		inst, err := tx.GetInstanceForUpdate(ctx, 5, 21)
		if err != nil {
			return err
		}
		refs, sims, err := svc.bindEngineResources(ctx, tx, inst, pendingEngineResources{sandboxes: pending})
		if err != nil {
			return err
		}
		_, err = tx.UpdateInstanceResources(ctx, 5, 21, inst.GenerationID, refs, sims, InstanceStatusRunning)
		return err
	})
	if err != nil || len(store.sandboxRows) != 1 || len(store.inst.SandboxRefs) != 1 {
		t.Fatalf("registration did not bind the resource: %v / %+v", err, store.inst.SandboxRefs)
	}
	row, ref := store.sandboxRows[0], store.inst.SandboxRefs[0]
	if ref.Stage != 2 || ref.ComponentID != "env-a" || ref.SandboxID != 91 || row.InitCodeRef != "saved-code" || row.InitScriptRef != "init-script" || !row.KeepAlive || row.KeepAliveMinutes != 10 || !slices.Equal(row.AuthorizedAccountIDs, []int64{7, 9}) {
		t.Fatalf("registration changed staged inputs or captured stale authorization: %+v / %+v", row, ref)
	}
}

func TestStageRequiresCurrentCompletedCheckpoint(t *testing.T) {
	for _, status := range []int16{1, 2, 3, 4, 5} {
		for _, minimum := range []float64{0, 20} {
			t.Run(fmt.Sprintf("status_%d/minimum_%.0f", status, minimum), func(t *testing.T) {
				store, service, ctx := newCheckpointLifecycle(t, status)
				store.exp.Components.Stages[0].UnlockCondition.MinScore = minimum
				wantAvailable := status == contracts.JudgeTaskStatusDone && minimum == 0
				view, err := service.GetInstance(ctx, 21)
				if err != nil {
					t.Fatal(err)
				}
				if (view.Stages[0].Status == stageStatusAvailable) != wantAvailable {
					t.Errorf("stage view used an incomplete judgement: %+v", view.Stages)
				}
				_, err = service.ActivateStage(ctx, 21, 2)
				engine := service.sandbox.(*checkpointLifecycleSandbox)
				if wantAvailable {
					if err != nil || engine.created != 1 || store.resourceWrites != 1 {
						t.Fatalf("completed checkpoint did not activate: %v, engine=%+v, writes=%d", err, engine, store.resourceWrites)
					}
				} else if !errors.Is(err, apperr.ErrExperimentInstanceStateInvalid) || engine.created != 0 || store.resourceWrites != 0 {
					t.Fatalf("stale result activated a stage: error=%v, creates=%d, writes=%d", err, engine.created, store.resourceWrites)
				}
				if store.results[0].Score != 40 {
					t.Fatal("stage projection wrote cached judgement")
				}
			})
		}
	}
}

func TestStageStopsWhenCurrentJudgementCannotBeRead(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	want := errors.New("judge read failed")
	service.judge.(*checkpointInputJudge).getErr = want
	_, err := service.ActivateStage(ctx, 21, 2)
	if !errors.Is(err, want) || service.sandbox.(*checkpointLifecycleSandbox).created != 0 || store.resourceWrites != 0 {
		t.Fatalf("judge read failure allowed engine creation: %v", err)
	}
}

func TestPausedStageMustResumeBeforeCreatingResources(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	store.inst.Status = InstanceStatusPaused
	_, err := service.ActivateStage(ctx, 21, 2)
	if !errors.Is(err, apperr.ErrExperimentInstanceStateInvalid) || store.inst.Status != InstanceStatusPaused || service.sandbox.(*checkpointLifecycleSandbox).created != 0 || store.resourceWrites != 0 {
		t.Fatalf("paused activation created resources or resumed the instance: error=%v, instance=%+v", err, store.inst)
	}
}

func TestPausedActiveStageKeepsInstancePaused(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	store.inst.Status = InstanceStatusPaused
	store.inst.SandboxRefs = []SandboxRef{{ComponentID: "next-env", SandboxID: 83, Stage: 2}}
	got, err := service.ActivateStage(ctx, 21, 2)
	if err != nil || got.Status != InstanceStatusPaused || store.inst.Status != InstanceStatusPaused || service.sandbox.(*checkpointLifecycleSandbox).created != 0 || store.resourceWrites != 0 {
		t.Fatalf("reading an active paused stage changed lifecycle: error=%v, response=%+v, stored=%+v", err, got, store.inst)
	}
}

func TestStageRechecksBeforeBindingResources(t *testing.T) {
	for _, change := range []string{"queued", "failed", "cancelled", "new submission", "new run", "paused", "judge read failed", "binding score changed"} {
		t.Run(change, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			engine := service.sandbox.(*checkpointLifecycleSandbox)
			if change == "binding score changed" {
				store.exp.Components.Sims = []SimComponent{{ID: "next-sim"}}
				store.exp.Components.Stages[0].Components.Sims = []string{"next-sim"}
				store.exp.Components.Stages[0].ParamBindings = []ParamBinding{{TargetComponent: "next-sim", TargetParam: "previous_score", SourceType: "checkpoint", SourceRef: "attempted", SourcePath: "score"}}
				service.sim = &checkpointLifecycleSim{store: store}
			}
			wantErr := error(apperr.ErrExperimentInstanceStateInvalid)
			engine.onCreate = func() {
				judge := service.judge.(*checkpointInputJudge)
				task := judge.tasks[31]
				switch change {
				case "queued":
					task.Status = contracts.JudgeTaskStatusQueued
				case "failed":
					task.Status = contracts.JudgeTaskStatusFailed
				case "cancelled":
					task.Status = contracts.JudgeTaskStatusCanceled
				case "new submission":
					store.results[0].SubmissionID, store.results[0].JudgeTaskRef = 102, "32"
					judge.tasks[32] = contracts.JudgeTaskInfo{TaskID: 32, TenantID: 5, Status: contracts.JudgeTaskStatusQueued}
				case "new run":
					store.inst.GenerationID = 202
					store.inst = store.inst.withResourceIdentity()
				case "paused":
					store.inst.Status = InstanceStatusPaused
				case "judge read failed":
					wantErr = errors.New("current judge unavailable")
					judge.getErr = wantErr
				case "binding score changed":
					task.Result.Score = 75
				}
				judge.tasks[31] = task
			}
			_, err := service.ActivateStage(ctx, 21, 2)
			if !errors.Is(err, wantErr) || engine.created != 0 || len(store.sandboxRows) != 0 || store.resourceWrites != 0 {
				t.Fatalf("changed prerequisite attached stale resources: error=%v, engine=%+v, writes=%d", err, engine, store.resourceWrites)
			}
			if sim, ok := service.sim.(*checkpointLifecycleSim); ok && sim.created.TenantID != 0 {
				t.Fatalf("simulation created before locked prerequisite check: %+v", sim)
			}
		})
	}
}

func TestFinishSynchronizesCurrentCheckpointBeforeScoring(t *testing.T) {
	for _, status := range []int16{1, 2, 3, 4, 5} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, status)
			got, err := service.FinishInstance(ctx, 21)
			if status == contracts.JudgeTaskStatusQueued || status == contracts.JudgeTaskStatusRunning {
				if !errors.Is(err, apperr.ErrExperimentJudgePending) || store.scoreReads != 0 || len(store.outbox) != 0 || store.results[0].Score != 40 {
					t.Fatalf("unfinished judgement was settled: error=%v, store=%+v", err, store)
				}
				return
			}
			want := float64(5)
			if status == contracts.JudgeTaskStatusDone {
				want += 10
			}
			if err != nil || got.Score != want || store.scoreReads != 1 || store.inst.Status != InstanceStatusRecycled || len(store.outbox) != 1 {
				t.Fatalf("finish used cached score: error=%v, got=%+v, events=%d", err, got, len(store.outbox))
			}
			var scored contracts.ExperimentScoredEvent
			if err := json.Unmarshal(store.outbox[0].Payload, &scored); err != nil {
				t.Fatal(err)
			}
			if scored.Score != want || store.results[0].SubmissionID != 101 || store.results[0].BindingOutput["height"] != 8 {
				t.Fatalf("settled result lost submission or event score: result=%+v, event=%+v", store.results, scored)
			}
			service.judge.(*checkpointInputJudge).getErr = errors.New("not needed on retry")
			if _, err := service.FinishInstance(ctx, 21); err != nil || store.scoreReads != 1 || len(store.outbox) != 1 {
				t.Fatalf("finish retry recalculated settled score: %v", err)
			}
		})
	}
}

func TestFinishStopsWhenCurrentJudgementCannotBeRead(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	want := errors.New("judge read failed")
	service.judge.(*checkpointInputJudge).getErr = want
	_, err := service.FinishInstance(ctx, 21)
	if !errors.Is(err, want) || store.scoreReads != 0 || len(store.outbox) != 0 || store.inst.Status != InstanceStatusRunning {
		t.Fatalf("finish ignored judge read failure: %v", err)
	}
}

func TestReportGradeUsesCurrentCheckpointResults(t *testing.T) {
	for _, instanceStatus := range []int16{InstanceStatusFinished, InstanceStatusRecycled} {
		for _, judgeStatus := range []int16{1, 2, 3, 4, 5} {
			t.Run(fmt.Sprintf("instance_%d/judge_%d", instanceStatus, judgeStatus), func(t *testing.T) {
				store, service, ctx := newReportGradeLifecycle(t, judgeStatus)
				store.inst.Status = instanceStatus
				score := float64(20)
				got, err := service.GradeReport(ctx, 21, 7, GradeReportRequest{ManualScore: &score, SubmittedAt: store.report.SubmittedAt})
				if judgeStatus == contracts.JudgeTaskStatusQueued || judgeStatus == contracts.JudgeTaskStatusRunning {
					if !errors.Is(err, apperr.ErrExperimentJudgePending) || store.report.Status != ReportStatusSubmitted || store.scoreReads != 0 || len(store.outbox) != 0 {
						t.Fatalf("grade settled pending judgement: error=%v, report=%+v, score=%v, events=%d", err, store.report, store.inst.Score, len(store.outbox))
					}
					return
				}
				want := score
				if judgeStatus == contracts.JudgeTaskStatusDone {
					want += 10
				}
				if err != nil || got.ManualScore == nil || *got.ManualScore != score || store.inst.Score != want || len(store.outbox) != 1 {
					t.Fatalf("grade used cached checkpoint: error=%v, report=%+v, score=%v want=%v, events=%d", err, got, store.inst.Score, want, len(store.outbox))
				}
				var event contracts.ExperimentScoredEvent
				if err := json.Unmarshal(store.outbox[0].Payload, &event); err != nil || event.Score != want {
					t.Fatalf("grade event=%+v, error=%v", event, err)
				}
				if _, err := service.GradeReport(ctx, 21, 7, GradeReportRequest{ManualScore: &score, SubmittedAt: store.report.SubmittedAt}); err != nil || len(store.outbox) != 1 {
					t.Fatalf("unchanged grade emitted duplicate event: %v, events=%d", err, len(store.outbox))
				}
			})
		}
	}
}

func TestReportGradeRollsBackIncompleteSettlement(t *testing.T) {
	for _, failure := range []string{"judge read", "checkpoint read", "checkpoint write", "score read", "event write"} {
		t.Run(failure, func(t *testing.T) {
			store, service, ctx := newReportGradeLifecycle(t, contracts.JudgeTaskStatusDone)
			want := errors.New("injected " + failure)
			store.failureAt, store.failure = failure, want
			if failure == "judge read" {
				service.judge.(*checkpointInputJudge).getErr = want
			}
			score := float64(20)
			_, err := service.GradeReport(ctx, 21, 7, GradeReportRequest{ManualScore: &score, SubmittedAt: store.report.SubmittedAt})
			if !errors.Is(err, want) || store.report.Status != ReportStatusSubmitted || store.results[0].Score != 40 || store.inst.Score != 0 || len(store.outbox) != 0 {
				t.Fatalf("incomplete grade committed: error=%v, report=%+v, checkpoint=%+v, score=%v, events=%d", err, store.report, store.results[0], store.inst.Score, len(store.outbox))
			}
		})
	}
}

func TestUnsettledReportGradePreservesDetailWithoutCourseScore(t *testing.T) {
	for _, status := range []int16{InstanceStatusRunning, InstanceStatusRecycling, InstanceStatusRecycled} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			store, service, ctx := newReportGradeLifecycle(t, contracts.JudgeTaskStatusRunning)
			store.inst.Status, store.inst.FinishedAt = status, time.Time{}
			score := float64(20)
			got, err := service.GradeReport(ctx, 21, 7, GradeReportRequest{ManualScore: &score, SubmittedAt: store.report.SubmittedAt})
			if err != nil || got.Status != ReportStatusGraded || got.ManualScore == nil || *got.ManualScore != score || store.scoreReads != 0 || len(store.outbox) != 0 {
				t.Fatalf("report grade incorrectly settled a recycled or unfinished instance: report=%+v, error=%v", got, err)
			}
		})
	}
}

func TestSettledReportGradePublishesPendingChangeWithSameScore(t *testing.T) {
	store, service, ctx := newReportGradeLifecycle(t, contracts.JudgeTaskStatusDone)
	store.inst.Score = 10
	score := float64(0)
	for range 2 {
		if _, err := service.GradeReport(ctx, 21, 7, GradeReportRequest{ManualScore: &score, SubmittedAt: store.report.SubmittedAt}); err != nil {
			t.Fatal(err)
		}
	}
	if len(store.outbox) != 1 || store.inst.Score != 10 {
		t.Fatalf("pending change lost or duplicated: score=%v events=%d", store.inst.Score, len(store.outbox))
	}
	var event contracts.ExperimentScoredEvent
	if err := json.Unmarshal(store.outbox[0].Payload, &event); err != nil || event.Pending || event.Score != 10 {
		t.Fatalf("grade did not clear pending on unchanged score: event=%+v err=%v", event, err)
	}
}

func TestRecycledCheckpointResultUsesSettlementMarker(t *testing.T) {
	for _, settled := range []bool{false, true} {
		t.Run(fmt.Sprint(settled), func(t *testing.T) {
			store, service, ctx := newReportGradeLifecycle(t, contracts.JudgeTaskStatusDone)
			store.inst.Status = InstanceStatusRecycled
			wantEvents := 1
			if !settled {
				store.inst.FinishedAt = time.Time{}
				wantEvents = 0
			}
			const source = "experiment:2026:judge:21-101-attempted"
			judge := service.judge.(*checkpointInputJudge)
			task := judge.tasks[31]
			task.SourceRef = source
			judge.tasks[31] = task
			for range 2 {
				if err := service.HandleJudgeCompleted(ctx, contracts.JudgeCompletedEvent{TenantID: 5, TaskID: 31, SourceRef: source}); err != nil {
					t.Fatal(err)
				}
			}
			if store.results[0].Score != 10 || len(store.outbox) != wantEvents || store.scoreReads != wantEvents*2 {
				t.Fatalf("checkpoint detail and settlement diverged: result=%+v score reads=%d events=%d", store.results[0], store.scoreReads, len(store.outbox))
			}
		})
	}
}

func TestReportUploadCompensationFollowsRegistrationOutcome(t *testing.T) {
	const prefix = "5/experiment/report/21/7/"
	const previous, candidate = prefix + "previous.txt", prefix + "candidate.txt"
	writeErr := errors.New("could not write report")
	cleanupErr := errors.New("could not discard candidate")
	for _, tc := range []struct {
		name                                     string
		writeErr, commitErr, cleanupErr, wantErr error
		cancelBeforeCommit, committed            bool
		settled                                  bool
		wantDeleted                              string
	}{
		{name: "confirmed", committed: true, wantDeleted: previous},
		{name: "settled unchanged score", settled: true, committed: true, wantDeleted: previous},
		{name: "write failed", writeErr: writeErr, wantErr: writeErr, wantDeleted: candidate},
		{name: "canceled before commit", cancelBeforeCommit: true, wantErr: context.Canceled, wantDeleted: candidate},
		{name: "explicit rollback", commitErr: pgx.ErrTxCommitRollback, wantErr: pgx.ErrTxCommitRollback, wantDeleted: candidate},
		{name: "rollback and failed cleanup", commitErr: pgx.ErrTxCommitRollback, wantErr: pgx.ErrTxCommitRollback, cleanupErr: cleanupErr, wantDeleted: candidate},
		{name: "unknown committed", committed: true, commitErr: storeerr.ErrCommitOutcomeUnknown, wantErr: storeerr.ErrCommitOutcomeUnknown},
		{name: "unknown not committed", commitErr: storeerr.ErrCommitOutcomeUnknown, wantErr: storeerr.ErrCommitOutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, service, ctx := newReportGradeLifecycle(t, contracts.JudgeTaskStatusDone)
			if tc.settled {
				base.inst.Score, base.report.Status = 40, ReportStatusGraded
			} else {
				base.inst.Status, base.inst.FinishedAt = InstanceStatusRunning, time.Time{}
			}
			base.report.ContentRef = "s3://report/" + previous
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			store := &reportUploadStore{reportGradeStore: base, writeErr: tc.writeErr, commitErr: tc.commitErr, committed: tc.committed}
			if tc.cancelBeforeCommit {
				store.beforeCommit = cancel
			}
			objects := &reportUploadObjects{t: t, key: candidate, deleteErr: tc.cleanupErr}
			service.store, service.files, service.storage = store, objects, objects
			service.cleanupTimeout = time.Second
			_, err := service.SubmitReport(ctx, base.inst.ID, upload.File{FileName: "new.txt", Content: []byte("report")})
			if !errors.Is(err, tc.wantErr) || (tc.cleanupErr != nil && !errors.Is(err, tc.cleanupErr)) {
				t.Fatalf("upload error = %v, want %v and %v", err, tc.wantErr, tc.cleanupErr)
			}
			var deleted []string
			if tc.wantDeleted != "" {
				deleted = []string{tc.wantDeleted}
			}
			if !objects.uploaded || !slices.Equal(objects.deleted, deleted) {
				t.Fatalf("uploaded = %v, deleted = %v, want %v", objects.uploaded, objects.deleted, deleted)
			}
			wantRef := "s3://report/" + previous
			if tc.committed {
				wantRef = "s3://report/" + candidate
			}
			if store.report.ContentRef != wantRef {
				t.Fatalf("registered reference = %s, want %s", store.report.ContentRef, wantRef)
			}
			if tc.settled {
				if len(store.outbox) != 1 || store.inst.Score != 40 {
					t.Fatalf("resubmission lost or duplicated the revision: score=%v events=%d", store.inst.Score, len(store.outbox))
				}
				var event contracts.ExperimentScoredEvent
				if err := json.Unmarshal(store.outbox[0].Payload, &event); err != nil || !event.Pending || event.Score != 40 {
					t.Fatalf("resubmission did not restore pending: event=%+v err=%v", event, err)
				}
			}
		})
	}
}

func TestSettledReportUploadEmitsOnlyCourseProjectionChanges(t *testing.T) {
	for _, tc := range []struct {
		name           string
		previousStatus int16
		wantEvents     int
	}{
		{name: "pending upload leaves projection unchanged", previousStatus: ReportStatusSubmitted},
		{name: "graded report returns to pending", previousStatus: ReportStatusGraded, wantEvents: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, service, ctx := newReportGradeLifecycle(t, contracts.JudgeTaskStatusDone)
			base.report.Status = tc.previousStatus
			total, err := base.SumScores(ctx, 5, 21)
			if err != nil {
				t.Fatal(err)
			}
			base.inst.Score = total
			store := &reportUploadStore{reportGradeStore: base, committed: true}
			objects := &reportUploadObjects{t: t, key: "5/experiment/report/21/7/current.txt"}
			service.store, service.files, service.storage = store, objects, objects
			service.cleanupTimeout = time.Second
			if _, err := service.SubmitReport(ctx, 21, upload.File{FileName: "current.txt", Content: []byte("report")}); err != nil {
				t.Fatal(err)
			}
			if len(store.outbox) != tc.wantEvents {
				t.Fatalf("score events=%d, want=%d", len(store.outbox), tc.wantEvents)
			}
			if tc.wantEvents == 1 {
				var event contracts.ExperimentScoredEvent
				if err := json.Unmarshal(store.outbox[0].Payload, &event); err != nil || !event.Pending || event.Score != total {
					t.Fatalf("pending revision lost unchanged score: event=%+v error=%v", event, err)
				}
			}
		})
	}
}

type reportUploadStore struct {
	*reportGradeStore
	writeErr, commitErr error
	beforeCommit        func()
	committed           bool
}

func (s *reportUploadStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	before := s.report
	err := s.checkpointLifecycleStore.TenantTx(ctx, tenantID, func(ctx context.Context, _ TxStore) error {
		if err := fn(ctx, s); err != nil {
			return err
		}
		if !s.locked {
			return nil
		}
		if s.beforeCommit != nil {
			s.beforeCommit()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return s.commitErr
	})
	if err != nil && !s.committed {
		s.report = before
	}
	return err
}

func (s *reportUploadStore) GetReportByInstanceStudent(context.Context, int64, int64, int64) (ExperimentReport, error) {
	return s.report, nil
}

func (s *reportUploadStore) UpsertReport(_ context.Context, report ExperimentReport) (ExperimentReport, error) {
	if !s.inTx || !s.locked {
		s.t.Fatal("report registered outside instance lock")
	}
	if s.writeErr != nil {
		return ExperimentReport{}, s.writeErr
	}
	report.Status = ReportStatusSubmitted
	s.report = report
	return report, nil
}

type reportUploadObjects struct {
	fileService
	objectStorage
	t         *testing.T
	key       string
	deleteErr error
	uploaded  bool
	deleted   []string
}

func (*reportUploadObjects) BucketReport() string { return "report" }

func (s *reportUploadObjects) PlanUpload(_ context.Context, req storage.PlanUploadRequest) (storage.UploadPlan, error) {
	return storage.UploadPlan{Bucket: s.BucketReport(), Key: s.key, ObjectRef: "s3://report/" + s.key, Size: int64(len(req.Content)), ContentType: req.ContentType}, nil
}

func (s *reportUploadObjects) Put(_ context.Context, bucket, key string, _ io.Reader, _ int64, _ string) error {
	if bucket != s.BucketReport() || key != s.key || s.uploaded {
		s.t.Fatalf("unexpected upload: %s/%s", bucket, key)
	}
	s.uploaded = true
	return nil
}

func (s *reportUploadObjects) Delete(ctx context.Context, bucket, key string) error {
	identity, ok := tenant.FromContext(ctx)
	_, timed := ctx.Deadline()
	if bucket != s.BucketReport() || ctx.Err() != nil || !timed || !ok || identity.TenantID != 5 || identity.AccountID != 7 {
		s.t.Fatalf("invalid cleanup authority: bucket=%s identity=%+v error=%v deadline=%v", bucket, identity, ctx.Err(), timed)
	}
	s.deleted = append(s.deleted, key)
	return s.deleteErr
}

type reportGradeStore struct {
	*checkpointLifecycleStore
	report ExperimentReport
}

func newReportGradeLifecycle(t *testing.T, judgeStatus int16) (*reportGradeStore, *Service, context.Context) {
	t.Helper()
	base, service, ctx := newCheckpointLifecycle(t, judgeStatus)
	store := &reportGradeStore{checkpointLifecycleStore: base, report: ExperimentReport{TenantID: 5, InstanceID: 21, StudentID: 7, Status: ReportStatusSubmitted, SubmittedAt: time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)}}
	store.inst.Status, store.exp.AuthorID = InstanceStatusFinished, 7
	store.inst.FinishedAt = store.report.SubmittedAt.Add(time.Minute)
	service.store, service.roles = store, reportGradeIdentity{}
	return store, service, ctx
}

func (s *reportGradeStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	previous := s.report
	err := s.checkpointLifecycleStore.TenantTx(ctx, tenantID, func(ctx context.Context, _ TxStore) error { return fn(ctx, s) })
	if err != nil {
		s.report = previous
	}
	return err
}

func (s *reportGradeStore) GetReportByInstanceStudent(context.Context, int64, int64, int64) (ExperimentReport, error) {
	return s.report, nil
}

func (s *reportGradeStore) GradeReport(_ context.Context, _, _, _ int64, score float64, comment string) (ExperimentReport, error) {
	if !s.inTx || !s.locked {
		s.t.Fatal("report grade outside instance lock")
	}
	s.report.Status, s.report.ManualScore, s.report.Comment = ReportStatusGraded, score, comment
	return s.report, nil
}

func (s *reportGradeStore) SumScores(ctx context.Context, tenantID, instanceID int64) (float64, error) {
	score, err := s.checkpointLifecycleStore.SumScores(ctx, tenantID, instanceID)
	score = score - 5 + s.report.ManualScore
	if err == nil {
		s.inst.Score = score
	}
	return score, err
}

func (s *reportGradeStore) HasPendingInstanceReports(context.Context, int64, int64) (bool, error) {
	return s.report.Status == ReportStatusSubmitted, nil
}

type reportGradeIdentity struct{}

func (reportGradeIdentity) AccountRoles(context.Context, int64) ([]string, error) { return nil, nil }

func (reportGradeIdentity) BatchGetAccounts(context.Context, int64, []int64) ([]contracts.AccountInfo, error) {
	return []contracts.AccountInfo{{AccountID: 7, Name: "学生"}}, nil
}

func TestFinishRollsBackIncompleteSettlement(t *testing.T) {
	for _, failure := range []string{"checkpoint read", "checkpoint write", "score read", "event write", "later pending task", "invalid task status", "missing judge", "invalid task reference"} {
		t.Run(failure, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			wantErr := errors.New("injected " + failure)
			store.failureAt, store.failure = failure, wantErr
			judge := service.judge.(*checkpointInputJudge)
			switch failure {
			case "later pending task":
				store.exp.Components.Checkpoints = append(store.exp.Components.Checkpoints, CheckpointComponent{ID: "later", Score: 10})
				store.results = append(store.results, CheckpointResult{SubmissionID: 102, TenantID: 5, InstanceID: 21, CheckpointID: "later", JudgeTaskRef: "32"})
				judge.tasks[32] = contracts.JudgeTaskInfo{TaskID: 32, TenantID: 5, Status: contracts.JudgeTaskStatusQueued}
				wantErr = apperr.ErrExperimentJudgePending
			case "invalid task status":
				judge.tasks[31] = contracts.JudgeTaskInfo{TaskID: 31, TenantID: 5, Status: 0}
				wantErr = apperr.ErrExperimentCheckpointInvalid
			case "missing judge":
				service.judge = nil
				wantErr = apperr.ErrExperimentJudgeUnavailable
			case "invalid task reference":
				store.results[0].JudgeTaskRef = "invalid"
				wantErr = apperr.ErrExperimentCheckpointInvalid
			}
			_, err := service.FinishInstance(ctx, 21)
			if !errors.Is(err, wantErr) || store.inst.Status != InstanceStatusRunning || store.results[0].Score != 40 || len(store.outbox) != 0 {
				t.Fatalf("incomplete settlement was committed: error=%v, result=%+v, status=%d, events=%d", err, store.results, store.inst.Status, len(store.outbox))
			}
		})
	}
}

func TestSandboxFailureRequiresCurrentResourceOwnership(t *testing.T) {
	for _, change := range []string{"current sandbox", "another stage", "unbound loser", "before binding", "old scope"} {
		t.Run(change, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			store.inst.GenerationID = 101
			store.inst = store.inst.withResourceIdentity()
			store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
			event := contracts.SandboxFailedEvent{TenantID: 5, SandboxID: 81, SourceRef: store.inst.SourceRef, ScopeRef: store.inst.ScopeRef}
			wantRecycles := 0
			switch change {
			case "current sandbox":
				wantRecycles = 1
			case "another stage":
				store.inst.SandboxRefs = append(store.inst.SandboxRefs, SandboxRef{SandboxID: 82, Stage: 2})
				wantRecycles = 1
			case "unbound loser":
				event.SandboxID = 82
			case "before binding":
				store.inst.Status = InstanceStatusCreating
				store.inst.SandboxRefs = nil
			case "old scope":
				event.ScopeRef = store.inst.SourceRef + ":scope:202"
			}
			before := store.inst
			engine := &sandboxFailureLifecycle{store: store, before: before, onRecycle: func() {}}
			service.sandbox = engine
			if err := service.HandleSandboxFailed(ctx, event); err != nil {
				t.Fatal(err)
			}
			want := before
			if wantRecycles != 0 {
				want.Status = InstanceStatusError
			}
			if engine.recycles != wantRecycles || store.statusWrites != wantRecycles || !reflect.DeepEqual(store.inst, want) {
				t.Fatalf("failure ownership: recycles=%d writes=%d instance=%+v; want recycles/writes=%d instance=%+v", engine.recycles, store.statusWrites, store.inst, wantRecycles, want)
			}
		})
	}
}

type releaseProbe struct {
	contracts.ExperimentSandboxService
	store                *checkpointLifecycleStore
	afterRead            func()
	restored             bool
	reads, confirmations int
}

func (p *releaseProbe) GetSandboxLifecycle(_ context.Context, tenantID, sandboxID int64) (contracts.SandboxLifecycle, error) {
	if p.store.inTx || tenantID != 5 || sandboxID != 81 {
		return contracts.SandboxLifecycle{}, errors.New("unexpected lifecycle read or open business transaction")
	}
	p.reads++
	p.afterRead()
	return contracts.SandboxLifecycle{SandboxID: 81, Status: contracts.SandboxStatusDestroyed}, nil
}

func (p *releaseProbe) ConfirmSandboxesDestroyed(_ context.Context, tenantID int64, source, scope string, ids []int64) (bool, error) {
	if !p.store.inTx || !p.store.locked || tenantID != 5 || source != p.store.inst.SourceRef || scope != p.store.inst.ScopeRef || !reflect.DeepEqual(ids, []int64{81}) {
		return false, errors.New("release was not bound to locked generation")
	}
	p.confirmations++
	return !p.restored, nil
}

func TestSandboxReleaseRequiresCurrentDestroyedGeneration(t *testing.T) {
	for _, entry := range []string{"event", "read"} {
		for _, change := range []string{"destroyed", "new run", "new stage", "restored", "finished", "stale event", "missing scope"} {
			if entry == "read" && (change == "stale event" || change == "missing scope") {
				continue
			}
			t.Run(entry+"/"+change, func(t *testing.T) {
				store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
				store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
				event := contracts.SandboxRecycledEvent{TenantID: 5, SandboxID: 81, SourceRef: store.inst.SourceRef, ScopeRef: store.inst.ScopeRef}
				probe := &releaseProbe{store: store, restored: change == "restored"}
				service.sandbox = probe
				want, reads, locks := InstanceStatusRunning, 1, 0
				var wantErr error
				switch change {
				case "stale event":
					event.ScopeRef = store.inst.SourceRef + ":scope:102"
					reads = 0
				case "missing scope":
					event.ScopeRef = ""
					reads = 0
					wantErr = apperr.ErrExperimentSourceRefInvalid
				case "destroyed":
					want, locks = InstanceStatusReleased, 1
				case "restored":
					locks = 1
				case "finished":
					want = InstanceStatusFinished
				}
				probe.afterRead = func() {
					switch change {
					case "new run":
						store.inst.GenerationID++
						store.inst = store.inst.withResourceIdentity()
					case "new stage":
						store.inst.SandboxRefs = append(store.inst.SandboxRefs, SandboxRef{SandboxID: 82})
					case "finished":
						store.inst.Status = InstanceStatusFinished
					}
				}
				var err error
				if entry == "event" {
					err = service.HandleSandboxRecycled(ctx, event)
				} else {
					_, err = service.GetInstance(ctx, store.inst.ID)
				}
				if !errors.Is(err, wantErr) || store.inst.Status != want || probe.reads != reads || probe.confirmations != locks {
					t.Fatalf("status=%d reads=%d confirmations=%d err=%v", store.inst.Status, probe.reads, probe.confirmations, err)
				}
			})
		}
	}
}

func TestSandboxFailureCannotOverwriteNewerInstanceState(t *testing.T) {
	for _, entry := range []string{"read", "event"} {
		for _, change := range []string{"same run", "new stage", "replaced sandbox", "new run", "finished", "recycled", "released", "lock read failed", "status write failed"} {
			t.Run(entry+"/"+change, func(t *testing.T) {
				store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
				store.inst.GenerationID = 101
				store.inst = store.inst.withResourceIdentity()
				store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
				expected := store.inst
				engine := &sandboxFailureLifecycle{store: store, before: expected}
				service.sandbox = engine
				var wantErr error
				beforeClose := func() {
					switch change {
					case "new stage":
						store.inst.SandboxRefs = append(store.inst.SandboxRefs, SandboxRef{SandboxID: 82, Stage: 2})
					case "replaced sandbox":
						store.inst.SandboxRefs = []SandboxRef{{SandboxID: 82}}
					case "new run":
						store.inst.GenerationID = 202
						store.inst = store.inst.withResourceIdentity()
						store.inst.SandboxRefs = []SandboxRef{{SandboxID: 82}}
					case "finished":
						store.inst.Status = InstanceStatusFinished
					case "recycled":
						store.inst.Status = InstanceStatusRecycled
					case "released":
						store.inst.Status = InstanceStatusReleased
					case "lock read failed", "status write failed":
						wantErr = errors.New(change)
						store.failureAt, store.failure = change, wantErr
					}
				}
				if entry == "read" {
					engine.beforeFailure = beforeClose
				} else {
					store.afterSourceLookup = beforeClose
				}
				var err error
				if entry == "read" {
					_, err = service.GetInstance(ctx, 21)
				} else {
					err = service.HandleSandboxFailed(ctx, contracts.SandboxFailedEvent{TenantID: 5, SandboxID: 81, SourceRef: expected.SourceRef, ScopeRef: expected.ScopeRef})
				}
				wantRecycles := 1
				switch change {
				case "replaced sandbox", "new run", "finished", "recycled", "released", "lock read failed", "status write failed":
					wantRecycles = 0
				}
				if !errors.Is(err, wantErr) || engine.recycles != wantRecycles {
					t.Fatalf("failure entry error=%v, expected=%v, recycles=%d", err, wantErr, engine.recycles)
				}
				wantStatus, wantWrites := InstanceStatusRunning, 0
				switch change {
				case "same run", "new stage":
					wantStatus, wantWrites = InstanceStatusError, 1
				case "finished":
					wantStatus = InstanceStatusFinished
				case "recycled":
					wantStatus = InstanceStatusRecycled
				case "released":
					wantStatus = InstanceStatusReleased
				}
				if store.inst.Status != wantStatus || store.statusWrites != wantWrites {
					t.Fatalf("stale failure changed current instance: status=%d, writes=%d; want status=%d, writes=%d", store.inst.Status, store.statusWrites, wantStatus, wantWrites)
				}
				if change == "new run" && (store.inst.ScopeRef != expected.SourceRef+":scope:202" || store.inst.SandboxRefs[0].SandboxID != 82) {
					t.Fatal("failure handling replaced the new environment")
				}
			})
		}
	}
}

func TestSandboxFailureSerializesWithStageRegistration(t *testing.T) {
	for _, first := range []string{"stage before event", "stage after stale read", "failure closure"} {
		t.Run(first, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			store.inst.GenerationID = 101
			store.inst = store.inst.withResourceIdentity()
			store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
			store.exp.Components.Sims = []SimComponent{{ID: "next-sim", PackageCode: "sim", Version: "1.0.0"}}
			store.exp.Components.Stages[0].Components = StageComponents{Sims: []string{"next-sim"}}
			sim := &checkpointLifecycleSim{store: store}
			engine := &sandboxFailureLifecycle{store: store, before: store.inst}
			service.sandbox, service.sim = engine, sim
			var stageErr error
			activate := func() { _, stageErr = service.ActivateStage(ctx, 21, 2) }
			switch first {
			case "stage before event":
				activate()
			case "stage after stale read":
				engine.beforeFailure = activate
			case "failure closure":
				engine.onRecycle = activate
			}
			var err error
			if first == "stage after stale read" {
				_, err = service.GetInstance(ctx, 21)
			} else {
				before := engine.before
				err = service.HandleSandboxFailed(ctx, contracts.SandboxFailedEvent{TenantID: before.TenantID, SandboxID: 81, SourceRef: before.SourceRef, ScopeRef: before.ScopeRef})
			}
			if err != nil {
				t.Fatal(err)
			}
			if store.inst.Status != InstanceStatusError || engine.recycles != 1 {
				t.Fatalf("failure did not close the selected scope: status=%d, sandbox recycles=%d", store.inst.Status, engine.recycles)
			}
			if first != "failure closure" {
				if stageErr != nil || sim.attempts != 1 || sim.recycles != 1 {
					t.Fatalf("committed stage must be included in closure: activation=%v, registrations=%d, recycles=%d", stageErr, sim.attempts, sim.recycles)
				}
			} else if !errors.Is(stageErr, apperr.ErrExperimentInstanceStateInvalid) || sim.attempts != 0 || sim.recycles != 0 {
				t.Fatalf("stage registered after closure started: activation=%v, registrations=%d, recycles=%d", stageErr, sim.attempts, sim.recycles)
			}
		})
	}
}

func TestSandboxFailureRetriesCleanupAfterClosure(t *testing.T) {
	for _, tc := range []struct {
		failure                   string
		firstStatus               int16
		firstRecycles, firstHints int
		finalWrites, finalHints   int
	}{
		{"recycle", InstanceStatusError, 1, 1, 1, 1},
		{"unknown status committed", InstanceStatusError, 0, 0, 1, 0},
		{"unknown status not committed", InstanceStatusRunning, 0, 0, 2, 1},
	} {
		t.Run(tc.failure, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			store.inst.GenerationID = 101
			store.inst = store.inst.withResourceIdentity()
			store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
			engine := &sandboxFailureLifecycle{store: store, before: store.inst}
			service.sandbox = engine
			bus := &errorStateProgressBus{store: store}
			service.bus = bus
			event := contracts.SandboxFailedEvent{TenantID: 5, SandboxID: 81, SourceRef: store.inst.SourceRef, ScopeRef: store.inst.ScopeRef}
			wantErr := storeerr.ErrCommitOutcomeUnknown
			if tc.failure == "recycle" {
				wantErr = errors.New(tc.failure)
				engine.recycleErr = wantErr
			} else {
				store.failureAt, store.failure = tc.failure, wantErr
			}
			if err := service.HandleSandboxFailed(ctx, event); !errors.Is(err, wantErr) || store.inst.Status != tc.firstStatus || engine.recycles != tc.firstRecycles || bus.published != tc.firstHints {
				t.Fatalf("first attempt: err=%v, status=%d, recycles=%d, hints=%d", err, store.inst.Status, engine.recycles, bus.published)
			}
			store.failureAt, engine.recycleErr = "", nil
			if err := service.HandleSandboxFailed(ctx, event); err != nil || store.inst.Status != InstanceStatusError || store.statusWrites != tc.finalWrites || engine.recycles != tc.firstRecycles+1 || bus.published != tc.finalHints {
				t.Fatalf("retry: err=%v, status=%d, writes=%d, recycles=%d, hints=%d", err, store.inst.Status, store.statusWrites, engine.recycles, bus.published)
			}
		})
	}
}

func TestSandboxFailureScanRetriesRemainingSimulationCleanup(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	inst := &store.inst
	inst.GenerationID = 101
	*inst = inst.withResourceIdentity()
	inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
	inst.SimSessionRefs = []SimSessionRef{{SessionID: 91}}
	engine := &sandboxFailureLifecycle{store: store, before: *inst}
	root := errors.New("simulation cleanup failed")
	sim := &checkpointLifecycleSim{store: store, recycleErr: root, created: contracts.SimCreateSessionRequest{
		TenantID: inst.TenantID, SourceRef: inst.SourceRef, ScopeRef: inst.ScopeRef,
	}}
	service.sandbox, service.sim = engine, sim
	service.cfg.RecycleBatchSize = 1
	if _, err := service.GetInstance(ctx, inst.ID); !errors.Is(err, root) || inst.Status != InstanceStatusError || !engine.destroyed || sim.recycles != 1 {
		t.Fatalf("failed read: err=%v status=%d destroyed=%v sim attempts=%d", err, inst.Status, engine.destroyed, sim.recycles)
	}
	sim.recycleErr = nil
	if got, err := service.GetInstance(ctx, inst.ID); err != nil || got.Status != InstanceStatusError || sim.recycles != 1 {
		t.Fatalf("reading closed instance repeated external cleanup: err=%v status=%d sim attempts=%d", err, got.Status, sim.recycles)
	}
	if err := service.RunRecycleOnce(ctx); err != nil || inst.Status != InstanceStatusRecycled || sim.recycles != 2 {
		t.Fatalf("scan did not finish remaining cleanup: err=%v status=%d sim attempts=%d", err, inst.Status, sim.recycles)
	}
}

func TestInstanceControlRechecksAfterEngineAction(t *testing.T) {
	for _, action := range []string{"pause", "resume"} {
		for _, change := range []string{"same run", "new run", "new stage", "new simulation", "finished", "recycled", "released", "error", "lock read failed", "status write failed", "engine failed"} {
			t.Run(action+"/"+change, func(t *testing.T) {
				store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
				if action == "resume" {
					store.inst.Status = InstanceStatusPaused
				}
				store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
				engine := &instanceControlSandbox{store: store}
				service.sandbox = engine
				wantErr := error(apperr.ErrExperimentInstanceStateInvalid)
				engine.onAction = func() {
					switch change {
					case "same run":
						wantErr = nil
					case "new run":
						store.inst.GenerationID = 202
						store.inst = store.inst.withResourceIdentity()
						store.inst.SandboxRefs = []SandboxRef{{SandboxID: 82}}
					case "new stage":
						store.inst.SandboxRefs = append(store.inst.SandboxRefs, SandboxRef{SandboxID: 82})
					case "new simulation":
						store.inst.SimSessionRefs = []SimSessionRef{{SessionID: 83}}
					case "finished":
						store.inst.Status = InstanceStatusFinished
					case "recycled":
						store.inst.Status = InstanceStatusRecycled
					case "released":
						store.inst.Status = InstanceStatusReleased
					case "error":
						store.inst.Status = InstanceStatusError
					default:
						wantErr = errors.New(change)
						if change == "engine failed" {
							engine.failure = wantErr
						} else {
							store.failureAt, store.failure = change, wantErr
						}
					}
					engine.after = store.inst
				}
				var err error
				if action == "pause" {
					_, err = service.PauseInstance(ctx, 21)
				} else {
					_, err = service.ResumeInstance(ctx, 21)
				}
				if !errors.Is(err, wantErr) || engine.actions != 1 {
					t.Fatalf("control error=%v, want=%v, actions=%d", err, wantErr, engine.actions)
				}
				wantWrites := 0
				if change == "same run" {
					wantWrites = 1
					if action == "pause" {
						engine.after.Status = InstanceStatusPaused
					} else {
						engine.after.Status = InstanceStatusRunning
					}
				}
				if store.statusWrites != wantWrites || !reflect.DeepEqual(store.inst, engine.after) {
					t.Fatalf("stale control overwrote current state: instance=%+v, want=%+v, writes=%d", store.inst, engine.after, store.statusWrites)
				}
			})
		}
	}
}

func TestResumeBindsNewResourcesOnce(t *testing.T) {
	for _, original := range []int16{InstanceStatusReleased, InstanceStatusError} {
		for _, change := range []string{"same run", "new run", "finished", "recycled", "lock read failed", "resource write failed"} {
			t.Run(fmt.Sprintf("status_%d/%s", original, change), func(t *testing.T) {
				store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
				store.inst.Status = original
				store.exp.Components.Stages = nil
				engine := &instanceControlSandbox{store: store}
				service.sandbox = engine
				wantErr := error(apperr.ErrExperimentInstanceStateInvalid)
				engine.onAction = func() {
					switch change {
					case "same run":
						wantErr = nil
					case "new run":
						store.inst.GenerationID = 202
						store.inst = store.inst.withResourceIdentity()
						store.inst.Status = InstanceStatusRunning
						store.inst.SandboxRefs = []SandboxRef{{SandboxID: 82}}
					case "finished":
						store.inst.Status = InstanceStatusFinished
					case "recycled":
						store.inst.Status = InstanceStatusRecycled
					default:
						wantErr = errors.New(change)
						store.failureAt, store.failure = change, wantErr
					}
					engine.after = store.inst
				}
				got, err := service.ResumeInstance(ctx, 21)
				if !errors.Is(err, wantErr) || engine.actions != 1 {
					t.Fatalf("resume error=%v, want=%v, actions=%d", err, wantErr, engine.actions)
				}
				if change == "same run" {
					if store.resourceWrites != 1 || store.statusWrites != 0 || engine.recycles != 0 || got.Status != InstanceStatusRunning || store.inst.ScopeRef != engine.created.ScopeRef || len(got.Sandboxes) != 1 || got.Sandboxes[0].SandboxID != 91 {
						t.Fatalf("rebuild was not committed once with current refs: got=%+v, resources=%d, statuses=%d, recycles=%d", got, store.resourceWrites, store.statusWrites, engine.recycles)
					}
				} else if store.resourceWrites != 0 || store.statusWrites != 0 || engine.recycles != 0 || len(store.sandboxRows) != 0 || !reflect.DeepEqual(store.inst, engine.after) {
					t.Fatalf("stale rebuild replaced state or leaked its resources: instance=%+v, resources=%d, statuses=%d, recycles=%d", store.inst, store.resourceWrites, store.statusWrites, engine.recycles)
				}
			})
		}
	}
}

func TestResumeRejectsCreatingInstance(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	store.inst.Status = InstanceStatusCreating
	_, err := service.ResumeInstance(ctx, 21)
	if !errors.Is(err, apperr.ErrExperimentInstanceStateInvalid) || store.statusWrites != 0 || store.resourceWrites != 0 {
		t.Fatalf("resume promoted incomplete creation: %v, instance=%+v", err, store.inst)
	}
}

type creationExpiryStore struct {
	*checkpointLifecycleStore
	expired             []instanceKey
	expireErr, claimErr error
	expires, claims     int
}

func (s *creationExpiryStore) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	previous := s.inst
	s.inTx = true
	err := fn(ctx, s)
	s.inTx = false
	if err != nil {
		s.inst = previous
		return err
	}
	return nil
}

func (s *creationExpiryStore) ExpireUnboundInstanceCreations(ctx context.Context, seconds int64, limit int32) ([]instanceKey, error) {
	s.expires++
	if !s.inTx || seconds != 30 || limit != 1 {
		s.t.Fatal("creation expiry changed its transaction or configured budget")
	}
	if s.expireErr != nil {
		return nil, s.expireErr
	}
	if len(s.expired) > 0 {
		s.inst.Status = InstanceStatusError
	}
	return s.expired, ctx.Err()
}

func (s *creationExpiryStore) ClaimRecyclableInstances(ctx context.Context, _, _ int, _ int32) ([]instanceRecycleCandidate, error) {
	s.claims++
	if !s.inTx || s.expires == 0 {
		s.t.Fatal("resource recycle scan ran before creation expiry")
	}
	return nil, errors.Join(s.claimErr, ctx.Err())
}

type errorStateProgressBus struct {
	eventbus.Bus
	store     *checkpointLifecycleStore
	published int
}

func (b *errorStateProgressBus) Publish(_ context.Context, subject string, payload any) error {
	if b.store.inTx || b.store.inst.Status != InstanceStatusError || subject != contracts.SubjectNotifyPushRequested {
		b.store.t.Fatal("error state published before authoritative commit")
	}
	event, ok := payload.(contracts.NotifyPushRequestedEvent)
	if !ok || event.TenantID != b.store.inst.TenantID || event.Topic != instanceProgressTopic(b.store.inst.TenantID, b.store.inst.ID) {
		b.store.t.Fatal("error-state notification crossed instance ownership")
	}
	b.published++
	return nil
}

func TestCreationExpiryCommitsBeforeNotificationAndRetriesFailure(t *testing.T) {
	for _, mode := range []string{"expired", "fresh or already bound", "expiry failure", "recycle scan failure", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			base, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			base.inst.Status = InstanceStatusCreating
			before := base.inst
			store := &creationExpiryStore{checkpointLifecycleStore: base, expired: []instanceKey{{tenantID: before.TenantID, instanceID: before.ID}}}
			service.store, service.cfg.RecycleBatchSize = store, 1
			bus := &errorStateProgressBus{store: base}
			service.bus = bus
			root := errors.New("expiry transaction failed")
			var wantErr error
			switch mode {
			case "fresh or already bound":
				store.expired = nil
			case "expiry failure":
				store.expireErr, wantErr = root, root
			case "recycle scan failure":
				store.claimErr, wantErr = root, root
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				wantErr = context.Canceled
			}
			err := service.RunRecycleOnce(ctx)
			if !errors.Is(err, wantErr) {
				t.Fatalf("expiry error=%v, want=%v", err, wantErr)
			}
			want := before
			if mode == "expired" {
				want.Status = InstanceStatusError
			}
			wantPublished := 0
			if mode == "expired" {
				wantPublished = 1
			}
			if !reflect.DeepEqual(base.inst, want) || bus.published != wantPublished {
				t.Fatalf("expiry lost ownership, results, or commit boundary: instance=%+v published=%d", base.inst, bus.published)
			}
			if mode == "expiry failure" || mode == "recycle scan failure" {
				store.expireErr, store.claimErr = nil, nil
				if err := service.RunRecycleOnce(ctx); err != nil || base.inst.Status != InstanceStatusError || bus.published != 1 {
					t.Fatalf("failed scan was not retryable: err=%v instance=%+v published=%d", err, base.inst, bus.published)
				}
			}
		})
	}
}

func TestCreationExpiryAndResourceBindingChooseOneOwner(t *testing.T) {
	for _, order := range []string{"binding first", "expiry first", "rebuilt before old binding"} {
		t.Run(order, func(t *testing.T) {
			base, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			base.exp.Status, base.exp.CollabMode, base.exp.Components.Stages = ExperimentStatusPublished, CollabModeSolo, nil
			store := &creationExpiryStore{checkpointLifecycleStore: base}
			service.store, service.cfg.RecycleBatchSize = store, 1
			engine := &instanceControlSandbox{store: base, initial: true}
			service.sandbox = engine
			engine.onAction = func() {
				if order == "binding first" {
					return
				}
				store.expired = []instanceKey{{tenantID: base.inst.TenantID, instanceID: base.inst.ID}}
				if err := service.RunRecycleOnce(ctx); err != nil {
					t.Fatal(err)
				}
				if base.inst.Status != InstanceStatusError || base.resourceWrites != 0 {
					t.Fatal("expiry did not reject future first binding")
				}
				if order == "rebuilt before old binding" {
					oldScope := base.inst.ScopeRef
					service.sandbox = &instanceControlSandbox{store: base, sandboxID: 92, onAction: func() {}}
					rebuilt, err := service.ResumeInstance(ctx, base.inst.ID)
					service.sandbox = engine
					if err != nil {
						t.Fatal(err)
					}
					if base.inst.ScopeRef == oldScope || len(rebuilt.Sandboxes) != 1 || rebuilt.Sandboxes[0].SandboxID != 92 {
						t.Fatal("rebuild did not bind new resources to a new scope")
					}
				}
				engine.after = base.inst
			}
			got, err := service.CreateInstance(ctx, 9, CreateInstanceRequest{})
			if order == "binding first" {
				if err != nil || got.Status != InstanceStatusRunning {
					t.Fatalf("binding failed: %v", err)
				}
				// The authoritative query no longer returns a running instance.
				if err := service.RunRecycleOnce(ctx); err != nil {
					t.Fatal(err)
				}
				if base.inst.Status != InstanceStatusRunning || len(base.sandboxRows) != 1 {
					t.Fatal("scan damaged committed binding")
				}
			} else if !errors.Is(err, apperr.ErrExperimentInstanceStateInvalid) || engine.registrationAttempts != 0 || engine.recycles != 0 || !reflect.DeepEqual(base.inst, engine.after) {
				t.Fatalf("late binding replaced expiry or new run: err=%v instance=%+v registrations=%d", err, base.inst, engine.registrationAttempts)
			}
		})
	}
}

type deadlineCreationSandbox struct {
	contracts.ExperimentSandboxService
	t *testing.T
}

func (s deadlineCreationSandbox) PrepareBoundSandbox(ctx context.Context, req contracts.SandboxCreateRequest) (contracts.PreparedSandboxCreation, error) {
	deadline, ok := ctx.Deadline()
	remaining := time.Until(deadline)
	if !ok || remaining <= 0 || remaining > time.Second || req.SourceRef == "" {
		s.t.Fatal("first creation did not inherit the configured deadline and ownership")
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestFirstCreationTimeoutLeavesRecoverableInstance(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	store.exp.Status, store.exp.CollabMode, store.exp.Components.Stages = ExperimentStatusPublished, CollabModeSolo, nil
	service.cfg.InstanceCreateTimeoutSeconds = 1
	service.sandbox = deadlineCreationSandbox{t: t}
	_, err := service.CreateInstance(ctx, 9, CreateInstanceRequest{})
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil || store.inst.Status != InstanceStatusError || len(store.inst.SandboxRefs) != 0 || len(store.inst.SimSessionRefs) != 0 {
		t.Fatalf("creation timeout lost recoverability: error=%v instance=%+v", err, store.inst)
	}
}

type entryInstanceStore struct {
	*checkpointLifecycleStore
	memberErr error
	lookups   int
}

func (s *entryInstanceStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	return s.checkpointLifecycleStore.TenantTx(ctx, tenantID, func(ctx context.Context, _ TxStore) error {
		return fn(ctx, s)
	})
}

func (s *entryInstanceStore) GetGroupMember(context.Context, int64, int64, int64) (GroupMember, error) {
	return GroupMember{StudentID: s.inst.OwnerAccountID, GroupID: s.inst.GroupID}, s.memberErr
}

func (s *entryInstanceStore) GetEntryInstance(_ context.Context, tenantID, experimentID, ownerID, groupID int64) (ExperimentInstance, error) {
	s.lookups++
	if !s.inTx || tenantID != s.inst.TenantID || experimentID != s.inst.ExperimentID || groupID != s.inst.GroupID || (groupID == 0 && ownerID != s.inst.OwnerAccountID) {
		s.t.Fatal("entry lookup lost its transaction or owner scope")
	}
	return s.inst, nil
}

func TestCreateInstanceReentryPreservesFailedAttempt(t *testing.T) {
	for _, mode := range []string{"solo", "group", "former group owner", "not a group member", "latest finished", "latest recycled"} {
		t.Run(mode, func(t *testing.T) {
			base, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			base.exp.Status, base.exp.CollabMode, base.exp.Components.Stages = ExperimentStatusPublished, CollabModeSolo, nil
			base.inst.Status, base.inst.SandboxRefs, base.inst.SimSessionRefs = InstanceStatusError, nil, nil
			store := &entryInstanceStore{checkpointLifecycleStore: base}
			engine := &instanceControlSandbox{store: base, initial: true, onAction: func() {}}
			service.store, service.sandbox = store, engine
			if mode == "group" || mode == "former group owner" || mode == "not a group member" {
				base.inst.GroupID, base.exp.CollabMode = 13, CollabModeGroup
				base.members = []GroupMember{{StudentID: 7, GroupID: 13}}
			}
			switch mode {
			case "former group owner":
				base.inst.OwnerAccountID = 8
				if _, err := service.ResumeInstance(ctx, base.inst.ID); !errors.Is(err, apperr.ErrExperimentInstanceAccessDenied) || engine.actions != 0 {
					t.Fatalf("former owner's failed instance reached rebuild: %v, actions=%d", err, engine.actions)
				}
				store.lookups = 0
			case "not a group member":
				store.memberErr = apperr.ErrExperimentInstanceAccessDenied
			case "latest finished":
				base.inst.Status = InstanceStatusFinished
			case "latest recycled":
				base.inst.Status = InstanceStatusRecycled
			}
			before := base.inst
			got, err := service.CreateInstance(ctx, before.ExperimentID, CreateInstanceRequest{GroupID: ids.ID(before.GroupID)})
			if store.memberErr != nil {
				if !errors.Is(err, store.memberErr) || store.lookups != 0 || engine.actions != 0 {
					t.Fatalf("nonmember reached instance lookup or provisioning: %v", err)
				}
				return
			}
			if err != nil || store.lookups != 1 {
				t.Fatalf("entry failed: %v, lookups=%d", err, store.lookups)
			}
			if before.Status == InstanceStatusError && mode != "former group owner" {
				if got.ID.Int64() != before.ID || got.Status != InstanceStatusError || engine.actions != 0 || base.inst.ScopeRef != before.ScopeRef {
					t.Fatalf("entry replaced the recoverable instance: %+v, actions=%d", got, engine.actions)
				}
			} else if got.ID.Int64() == before.ID || got.Status != InstanceStatusRunning || engine.actions != 1 || base.inst.OwnerAccountID != 7 {
				t.Fatalf("entry did not create an instance for its current owner: %+v, actions=%d", got, engine.actions)
			}
		})
	}
}

func TestCreateRechecksBeforeBindingResources(t *testing.T) {
	for _, change := range []string{"same run", "new run", "error", "recycled", "lock read failed", "resource write failed"} {
		t.Run(change, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			store.exp.Status, store.exp.CollabMode, store.exp.Components.Stages = ExperimentStatusPublished, CollabModeSolo, nil
			engine := &instanceControlSandbox{store: store, initial: true}
			service.sandbox = engine
			wantErr := error(apperr.ErrExperimentInstanceStateInvalid)
			engine.onAction = func() {
				switch change {
				case "same run":
					wantErr = nil
				case "new run":
					store.inst.GenerationID = 202
					store.inst = store.inst.withResourceIdentity()
					store.inst.SandboxRefs = []SandboxRef{{SandboxID: 82}}
				case "error":
					store.inst.Status = InstanceStatusError
				case "recycled":
					store.inst.Status = InstanceStatusRecycled
				default:
					wantErr = errors.New(change)
					store.failureAt, store.failure = change, wantErr
				}
				engine.after = store.inst
			}
			got, err := service.CreateInstance(ctx, 9, CreateInstanceRequest{})
			if !errors.Is(err, wantErr) || engine.actions != 1 {
				t.Fatalf("create error=%v, want=%v, actions=%d", err, wantErr, engine.actions)
			}
			if change == "same run" {
				if store.resourceWrites != 1 || len(got.Sandboxes) != 1 || got.Sandboxes[0].SandboxID != 91 {
					t.Fatalf("created resources missing: %+v", got)
				}
			} else {
				want, wantStatusWrites, wantRegistrations := engine.after, 0, 0
				if change == "resource write failed" {
					want.Status, wantStatusWrites, wantRegistrations = InstanceStatusError, 1, 1
				}
				if store.resourceWrites != 0 || store.statusWrites != wantStatusWrites || engine.registrationAttempts != wantRegistrations || len(store.sandboxRows) != 0 || !reflect.DeepEqual(store.inst, want) {
					t.Fatalf("creation replaced newer state or persisted a rolled-back sandbox: state=%+v, resources=%d, registrations=%d", store.inst, store.resourceWrites, engine.registrationAttempts)
				}
			}
		})
	}
}

func TestCourseClosurePreventsEngineRegistration(t *testing.T) {
	for _, entry := range []string{"create", "stage", "resume released", "resume paused"} {
		for _, closeDuringPreflight := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/close=%v", entry, closeDuringPreflight), func(t *testing.T) {
				store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
				store.exp.CourseID = 3
				closed := false
				checks := 0
				service.courseAdmission = func(_ context.Context, tenantID, courseID int64) error {
					if !store.inTx || tenantID != 5 || courseID != 3 {
						t.Fatalf("course admission outside its owning tenant transaction: %d/%d", tenantID, courseID)
					}
					checks++
					if closed {
						return apperr.ErrTeachingCourseStateInvalid
					}
					return nil
				}
				var err error
				engine := &instanceControlSandbox{store: store, initial: entry == "create", onAction: func() { closed = closeDuringPreflight }}
				service.sandbox = engine
				if entry != "stage" {
					store.exp.Components.Stages = nil
				}
				switch entry {
				case "create":
					store.exp.Status, store.exp.CollabMode = ExperimentStatusPublished, CollabModeSolo
					_, err = service.CreateInstance(ctx, 9, CreateInstanceRequest{})
				case "stage":
					service.sandbox = &checkpointLifecycleSandbox{store: store, onCreate: engine.onAction}
					_, err = service.ActivateStage(ctx, 21, 2)
				case "resume released":
					store.inst.Status = InstanceStatusReleased
					_, err = service.ResumeInstance(ctx, 21)
				case "resume paused":
					store.inst.Status = InstanceStatusPaused
					store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
					_, err = service.ResumeInstance(ctx, 21)
				}
				if checks == 0 {
					t.Fatal("entry never requested course admission")
				}
				if closeDuringPreflight {
					if !errors.Is(err, apperr.ErrTeachingCourseStateInvalid) || len(store.sandboxRows) != 0 || engine.registrationAttempts != 0 || store.resourceWrites != 0 {
						t.Fatalf("closed course admitted resources: error=%v, attempts=%d, rows=%d", err, engine.registrationAttempts, len(store.sandboxRows))
					}
				} else if err != nil || store.inst.Status != InstanceStatusRunning || len(store.sandboxRows) != 1 {
					t.Fatalf("open course failed to admit resources: error=%v, status=%v, rows=%d", err, store.inst.Status, len(store.sandboxRows))
				}
			})
		}
	}
}

func TestPausedResumeSharesInstanceCommit(t *testing.T) {
	for _, outcome := range []string{"confirmed", "registration failed", "unknown status committed", "unknown status not committed"} {
		t.Run(outcome, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			store.inst.Status = InstanceStatusPaused
			store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
			engine := &instanceControlSandbox{store: store, onAction: func() {}}
			service.sandbox = engine
			var wantErr error
			switch outcome {
			case "registration failed":
				engine.registrationErr = errors.New(outcome)
				wantErr = engine.registrationErr
			case "unknown status committed", "unknown status not committed":
				wantErr = storeerr.ErrCommitOutcomeUnknown
				store.failureAt, store.failure = outcome, wantErr
			}
			_, err := service.ResumeInstance(ctx, 21)
			wantStatus, wantRows := InstanceStatusPaused, 0
			if outcome == "confirmed" || outcome == "unknown status committed" {
				wantStatus, wantRows = InstanceStatusRunning, 1
			}
			if !errors.Is(err, wantErr) || store.inst.Status != wantStatus || len(store.sandboxRows) != wantRows || engine.registrationAttempts != 1 {
				t.Fatalf("resume and instance state did not share the commit outcome: err=%v, status=%d, registrations=%d, rows=%d", err, store.inst.Status, engine.registrationAttempts, len(store.sandboxRows))
			}
		})
	}
}

func TestResourceBindingCommitOutcome(t *testing.T) {
	for _, entry := range []string{"create", "stage", "resume"} {
		for _, outcome := range []string{"confirmed", "second simulation failed", "write failure", "uncertain write error", "rolled back", "unknown committed", "unknown not committed"} {
			t.Run(entry+"/"+outcome, func(t *testing.T) {
				store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
				store.exp.Components.Sims = []SimComponent{{ID: "first-sim", PackageCode: "first", Version: "1.0.0", Seed: 7}, {ID: "second-sim", PackageCode: "second", Version: "2.0.0", Seed: 8}}
				store.exp.Components.Stages[0].Components.Sims = []string{"first-sim", "second-sim"}
				sim := &checkpointLifecycleSim{store: store}
				service.sim = sim
				root := errors.New("binding failed")
				if outcome != "confirmed" {
					store.failureAt, store.failure = outcome, root
				}
				if strings.HasPrefix(outcome, "unknown") || outcome == "uncertain write error" {
					store.failure = errors.Join(storeerr.ErrCommitOutcomeUnknown, root)
				}
				pub := &eventOutboxFailureProbe{}
				service.bus = pub
				engine := &instanceControlSandbox{store: store, initial: entry == "create", onAction: func() {}}
				stage := service.sandbox.(*checkpointLifecycleSandbox)
				var err error
				switch entry {
				case "create":
					store.exp.Status, store.exp.CollabMode, store.exp.Components.Stages = ExperimentStatusPublished, CollabModeSolo, nil
					service.sandbox = engine
					_, err = service.CreateInstance(ctx, 9, CreateInstanceRequest{})
				case "stage":
					store.inst.SandboxRefs = []SandboxRef{{SandboxID: 79, Stage: 1}}
					_, err = service.ActivateStage(ctx, 21, 2)
				case "resume":
					store.inst.Status, store.exp.Components.Stages = InstanceStatusReleased, nil
					service.sandbox = engine
					_, err = service.ResumeInstance(ctx, 21)
				}
				if !errors.Is(err, store.failure) || (err == nil) != (outcome == "confirmed") {
					t.Fatalf("binding error=%v, want=%v", err, store.failure)
				}
				wantPublished, wantStatusWrites := 0, 0
				if entry == "create" && (outcome == "second simulation failed" || outcome == "write failure" || outcome == "uncertain write error" || outcome == "rolled back") {
					wantStatusWrites, wantPublished = 1, 1
					if store.inst.Status != InstanceStatusError {
						t.Fatalf("definite creation failure left instance in status %d", store.inst.Status)
					}
				}
				if outcome == "confirmed" {
					wantPublished = 1
				}
				if engine.registrationAttempts+stage.created != 1 || engine.recycles != 0 || pub.published != wantPublished || store.statusWrites != wantStatusWrites {
					t.Fatalf("registration=%d recycle=%d publish=%d status writes=%d", engine.registrationAttempts+stage.created, engine.recycles, pub.published, store.statusWrites)
				}
				if sim.recycles != 0 {
					t.Fatalf("unbound simulation required compensation: %+v", sim)
				}
				candidate := int64(91)
				if entry == "stage" {
					candidate = 81
					if !slices.ContainsFunc(store.inst.SandboxRefs, func(ref SandboxRef) bool { return ref.SandboxID.Int64() == 79 }) {
						t.Fatal("lost existing stage resource")
					}
				}
				bound := slices.ContainsFunc(store.inst.SandboxRefs, func(ref SandboxRef) bool { return ref.SandboxID.Int64() == candidate })
				if bound != (outcome == "confirmed" || outcome == "unknown committed") {
					t.Fatalf("unexpected binding: %+v", store.inst)
				}
				wantRows, wantSandboxes := 0, 0
				if bound {
					wantRows, wantSandboxes = 2, 1
				}
				if len(store.sandboxRows) != wantSandboxes {
					t.Fatalf("sandbox row and reference did not share the transaction outcome: %+v / %+v", store.sandboxRows, store.inst.SandboxRefs)
				}
				for _, row := range store.sandboxRows {
					if row.SourceRef != store.inst.SourceRef || row.ScopeRef != store.inst.ScopeRef || row.OwnerAccountID != store.inst.OwnerAccountID {
						t.Fatalf("sandbox row lost binding identity: %+v", row)
					}
				}
				if len(store.simRows) != wantRows || len(store.inst.SimSessionRefs) != wantRows || sim.attempts != 2 {
					t.Fatalf("simulation binding differs from sandbox binding: %+v", store.inst)
				}
				wantStage := int32(0)
				if entry == "stage" {
					wantStage = 2
				}
				for i, row := range store.simRows {
					ref, component := store.inst.SimSessionRefs[i], store.exp.Components.Sims[i]
					if ref.Stage != wantStage || ref.ComponentID != component.ID || ref.SessionID.Int64() != int64(82+i) || row.Seed != component.Seed || row.Version != component.Version || row.PackageCode != component.PackageCode || row.SourceRef != store.inst.SourceRef || row.ScopeRef != store.inst.ScopeRef || row.OwnerAccountID != store.inst.OwnerAccountID {
						t.Fatalf("simulation row or reference lost binding identity: %+v, %+v", row, ref)
					}
				}
			})
		}
	}
}

func TestStageDuplicateDoesNotRegisterResources(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	engine := service.sandbox.(*checkpointLifecycleSandbox)
	pub := &eventOutboxFailureProbe{}
	service.bus = pub
	store.exp.Components.Sims = []SimComponent{{ID: "next-sim"}}
	store.exp.Components.Stages[0].Components.Sims = []string{"next-sim"}
	sim := &checkpointLifecycleSim{store: store}
	service.sim = sim
	winner := SandboxRef{SandboxID: 79, Stage: 2}
	engine.onCreate = func() {
		store.inst.SandboxRefs = []SandboxRef{winner}
		store.failureAt, store.failure = "duplicate commit unknown", errors.Join(storeerr.ErrCommitOutcomeUnknown, context.DeadlineExceeded)
	}
	_, err := service.ActivateStage(ctx, 21, 2)
	if !errors.Is(err, context.DeadlineExceeded) || engine.created != 0 || len(store.sandboxRows) != 0 || store.resourceWrites != 0 || pub.published != 0 || sim.attempts != 0 || !reflect.DeepEqual(store.inst.SandboxRefs, []SandboxRef{winner}) {
		t.Fatalf("duplicate candidate or winning binding changed: error=%v, registrations=%d, writes=%d, publishes=%d, refs=%+v", err, engine.created, store.resourceWrites, pub.published, store.inst.SandboxRefs)
	}
}

func TestResumePreflightFailureRegistersNoResources(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	store.inst.Status = InstanceStatusReleased
	store.exp.Components.Envs = append(store.exp.Components.Envs, EnvComponent{ID: "broken", InitCodeRef: "broken"})
	store.exp.Components.Stages = []StageConfig{{Stage: 1, Components: StageComponents{Envs: []string{"next-env"}}}, {Stage: 2, Components: StageComponents{Envs: []string{"broken"}}}}
	engine := &instanceControlSandbox{store: store, createErr: errors.New("component preflight failed")}
	service.sandbox = engine
	before := store.inst
	_, err := service.ResumeInstance(ctx, 21)
	if !errors.Is(err, engine.createErr) || engine.actions != 2 || engine.registrationAttempts != 0 || engine.recycles != 0 || store.resourceWrites != 0 || !reflect.DeepEqual(store.inst, before) {
		t.Fatalf("failed preflight registered new state: %v / %+v", err, store.inst)
	}
}

func TestRemoveGroupMemberEnumeratesHistoricalSources(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	store.exp.AuthorID = 7
	store.inst.GroupID, store.inst.OwnerAccountID, store.inst.Status = 11, 8, InstanceStatusFinished
	store.members = []GroupMember{{StudentID: 8}, {StudentID: 9}}
	removal := &memberRemovalStore{checkpointLifecycleStore: store, sources: []string{store.inst.SourceRef, "experiment:2026:instance:20"}}
	service.store = removal
	service.roles = reportGradeIdentity{}
	service.sandbox = nil
	if _, err := service.RemoveGroupMember(ctx, 11, 8); !errors.Is(err, apperr.ErrExperimentSandboxUnavailable) || !removal.listedSources {
		t.Fatalf("terminal owner removal must still resolve the other instances where they held a sharing grant: %v", err)
	}
	if got := groupMemberAccountIDs(store.members); !slices.Equal(got, []int64{8, 9}) {
		t.Fatalf("failed history revocation committed membership: %v", got)
	}
}

func TestRemoveGroupMemberSynchronizesResourcesAtomically(t *testing.T) {
	for _, failed := range []string{"", "sandbox", "sim"} {
		t.Run("failure="+failed, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			store.exp.AuthorID = 7
			store.inst.GroupID, store.inst.OwnerAccountID = 11, 8
			store.members = []GroupMember{{StudentID: 8}, {StudentID: 9}}
			sources := []string{"experiment:2026:instance:20", store.inst.SourceRef}
			removal := &memberRemovalStore{checkpointLifecycleStore: store, sources: sources}
			probe := &resourceAuthorizationProbe{t: t, store: store, accountID: 9, sources: sources, failed: failed, failure: errors.New("authorization unavailable")}
			service.store = removal
			service.roles = reportGradeIdentity{}
			service.sandbox = &resourceAuthorizationSandbox{probe: probe}
			service.sim = &resourceAuthorizationSim{probe: probe}
			_, err := service.RemoveGroupMember(ctx, 11, 9)
			want := []string{"sandbox", "sim"}
			wantMembers := []int64{8}
			if failed != "" {
				want = want[:slices.Index(want, failed)+1]
				wantMembers = append(wantMembers, 9)
				if !errors.Is(err, probe.failure) {
					t.Fatalf("lost authorization failure: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got := groupMemberAccountIDs(store.members); !removal.listedSources || !slices.Equal(got, wantMembers) || !slices.Equal(probe.calls, want) {
				t.Fatalf("unexpected authorization writes or member state: got %v/%v, want %v/%v", probe.calls, got, want, wantMembers)
			}
		})
	}
}

func TestRemoveGroupMemberPreservesRecoverableOwner(t *testing.T) {
	for _, test := range []struct {
		name        string
		status      int16
		remove      int64
		wantErr     error
		wantMembers []int64
		wantWrites  int
	}{
		{"failed owner", InstanceStatusError, 8, apperr.ErrExperimentGroupOwnerLocked, []int64{8, 9}, 0},
		{"failed peer", InstanceStatusError, 9, nil, []int64{8}, 2},
		{"recycling owner", InstanceStatusRecycling, 8, apperr.ErrExperimentGroupOwnerLocked, []int64{8, 9}, 0},
		{"recycling peer", InstanceStatusRecycling, 9, nil, []int64{8}, 2},
		{"recycled peer", InstanceStatusRecycled, 9, nil, []int64{8}, 2},
		{"finished peer", InstanceStatusFinished, 9, nil, []int64{8}, 2},
		{"finished owner", InstanceStatusFinished, 8, nil, []int64{9}, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			store.exp.AuthorID = 7
			store.inst.GroupID, store.inst.OwnerAccountID, store.inst.Status = 11, 8, test.status
			store.members = []GroupMember{{StudentID: 8}, {StudentID: 9}}
			sources := []string{store.inst.SourceRef}
			probe := &resourceAuthorizationProbe{t: t, store: store, accountID: test.remove, sources: sources}
			service.store = &memberRemovalStore{checkpointLifecycleStore: store, sources: sources}
			service.roles = reportGradeIdentity{}
			service.sandbox = &resourceAuthorizationSandbox{probe: probe}
			service.sim = &resourceAuthorizationSim{probe: probe}
			_, err := service.RemoveGroupMember(ctx, 11, test.remove)
			if got := groupMemberAccountIDs(store.members); !errors.Is(err, test.wantErr) || !slices.Equal(got, test.wantMembers) || len(probe.calls) != test.wantWrites {
				t.Fatalf("removal: err=%v members=%v authorization writes=%v", err, got, probe.calls)
			}
		})
	}
}

type memberRemovalStore struct {
	*checkpointLifecycleStore
	sources       []string
	listedSources bool
}

func (s *memberRemovalStore) ListGroupInstanceSources(_ context.Context, tenantID, groupID int64) ([]string, error) {
	if !s.inTx || !s.locked || tenantID != s.inst.TenantID || groupID != s.inst.GroupID {
		return nil, errors.New("source query escaped group transaction or group ownership")
	}
	s.listedSources = true
	return s.sources, nil
}

func (s *memberRemovalStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	before := slices.Clone(s.members)
	return s.checkpointLifecycleStore.TenantTx(ctx, tenantID, func(ctx context.Context, _ TxStore) error {
		err := fn(ctx, s)
		if err != nil {
			s.members = before
		}
		return err
	})
}

func (s *memberRemovalStore) GetGroupForUpdate(ctx context.Context, tenantID, groupID int64) (ExperimentGroup, error) {
	s.locked = true
	return s.GetGroup(ctx, tenantID, groupID)
}

func (s *memberRemovalStore) GetGroup(_ context.Context, tenantID, groupID int64) (ExperimentGroup, error) {
	return ExperimentGroup{ID: groupID, TenantID: tenantID, ExperimentID: s.exp.ID, Members: slices.Clone(s.members)}, nil
}

func (s *memberRemovalStore) GetEntryInstance(context.Context, int64, int64, int64, int64) (ExperimentInstance, error) {
	return s.inst, nil
}

func (s *memberRemovalStore) DeleteGroupMember(_ context.Context, _, _, studentID int64) error {
	s.members = slices.DeleteFunc(s.members, func(member GroupMember) bool { return member.StudentID == studentID })
	return nil
}

type resourceAuthorizationProbe struct {
	t         *testing.T
	store     *checkpointLifecycleStore
	accountID int64
	sources   []string
	failed    string
	failure   error
	calls     []string
}

func (p *resourceAuthorizationProbe) revoke(kind string, tenantID, accountID int64, sources []string) error {
	p.t.Helper()
	if !p.store.inTx || !p.store.locked || tenantID != p.store.inst.TenantID || accountID != p.accountID || !slices.Equal(sources, p.sources) || slices.Contains(groupMemberAccountIDs(p.store.members), accountID) {
		p.t.Fatalf("revocation escaped transaction or group ownership: tenant=%d sources=%v account=%d", tenantID, sources, accountID)
	}
	p.calls = append(p.calls, kind)
	if kind == p.failed {
		return p.failure
	}
	return nil
}

type resourceAuthorizationSandbox struct {
	contracts.ExperimentSandboxService
	probe *resourceAuthorizationProbe
}

func (s *resourceAuthorizationSandbox) RevokeSandboxSharedAccount(_ context.Context, tenantID, accountID int64, sources []string) error {
	return s.probe.revoke("sandbox", tenantID, accountID, sources)
}

type resourceAuthorizationSim struct {
	contracts.SimService
	probe *resourceAuthorizationProbe
}

func (s *resourceAuthorizationSim) RevokeSessionSharedAccount(_ context.Context, tenantID, accountID int64, sources []string) error {
	return s.probe.revoke("sim", tenantID, accountID, sources)
}

func TestResumeRechecksSharedInstanceAuthorization(t *testing.T) {
	for _, change := range []string{"same members", "removed caller", "removed owner", "added member", "registration failed"} {
		t.Run(change, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			store.inst.Status, store.inst.OwnerAccountID, store.inst.GroupID = InstanceStatusReleased, 8, 11
			store.members = []GroupMember{{StudentID: 7}, {StudentID: 8}}
			store.exp.Components.Stages = nil
			engine := &instanceControlSandbox{store: store}
			service.sandbox = engine
			var wantErr error
			engine.onAction = func() {
				switch change {
				case "removed caller":
					store.members = store.members[1:]
					wantErr = apperr.ErrExperimentInstanceAccessDenied
				case "removed owner":
					store.members = store.members[:1]
					wantErr = apperr.ErrExperimentInstanceAccessDenied
				case "added member":
					store.members = append(store.members, GroupMember{StudentID: 9})
				case "registration failed":
					wantErr = errors.New("registration failed")
					engine.registrationErr = wantErr
				}
			}
			_, err := service.ResumeInstance(ctx, 21)
			if !errors.Is(err, wantErr) {
				t.Fatalf("rebuild used invalid initial authorization: error=%v, accounts=%v", err, engine.created.AuthorizedAccountIDs)
			}
			if wantErr != nil {
				if engine.recycles != 0 || len(store.sandboxRows) != 0 || (change != "registration failed" && engine.registrationAttempts != 0) || store.resourceWrites != 0 || store.inst.Status != InstanceStatusReleased {
					t.Fatalf("unauthorized resources attached: %+v", store.inst)
				}
			} else if store.resourceWrites != 1 || !reflect.DeepEqual(engine.created.AuthorizedAccountIDs, groupMemberAccountIDs(store.members)) {
				t.Fatalf("shared instance retained stale authorization: %v", engine.created.AuthorizedAccountIDs)
			}
		})
	}
}

func TestInstanceRecycleRechecksCurrentResources(t *testing.T) {
	t.Run("closure precedes engine effects", func(t *testing.T) {
		store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
		store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
		engine := &instanceRecycleSandbox{store: store, before: store.inst}
		engine.onRecycle = func() {
			if store.inst.Status == InstanceStatusRunning {
				t.Fatal("engine cleanup ran while the instance still accepted stage registration")
			}
			if _, err := service.ActivateStage(ctx, store.inst.ID, 2); !errors.Is(err, apperr.ErrExperimentInstanceStateInvalid) {
				t.Fatalf("stage activation during cleanup: %v", err)
			}
		}
		service.sandbox = engine
		if err := service.HandleCourseEnded(ctx, contracts.TeachingCourseEndedEvent{TenantID: 5, CourseID: 3}); err != nil {
			t.Fatal(err)
		}
		if engine.recycles != 1 || store.inst.Status != InstanceStatusRecycled {
			t.Fatalf("cleanup was not confirmed: recycles=%d status=%d", engine.recycles, store.inst.Status)
		}
	})
	t.Run("partial cleanup resumes from the worker", func(t *testing.T) {
		store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
		store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
		store.inst.SimSessionRefs = []SimSessionRef{{SessionID: 82}}
		engine := &instanceRecycleSandbox{store: store, before: store.inst, onRecycle: func() {}}
		cleanupErr := errors.New("simulation release incomplete")
		sim := &instanceRecoverySim{old: store.inst, recycleErr: cleanupErr}
		service.sandbox, service.sim = engine, sim
		service.cfg.RecycleBatchSize = 1
		if err := service.HandleCourseEnded(ctx, contracts.TeachingCourseEndedEvent{TenantID: 5, CourseID: 3}); !errors.Is(err, cleanupErr) || store.inst.Status != InstanceStatusRecycling {
			t.Fatalf("partial cleanup lost the closed state: status=%d, err=%v", store.inst.Status, err)
		}
		if err := service.HandleSandboxRecycled(ctx, contracts.SandboxRecycledEvent{TenantID: 5, SandboxID: 81, SourceRef: store.inst.SourceRef, ScopeRef: store.inst.ScopeRef}); err != nil || store.inst.Status != InstanceStatusRecycling {
			t.Fatalf("sandbox event advanced an unconfirmed cleanup: status=%d, err=%v", store.inst.Status, err)
		}
		sim.recycleErr = nil
		if err := service.RunRecycleOnce(ctx); err != nil || store.inst.Status != InstanceStatusRecycled || sim.recycles != 2 || engine.recycles != 2 {
			t.Fatalf("worker did not finish partial cleanup: status=%d, err=%v", store.inst.Status, err)
		}
	})
	for _, entry := range []string{"worker", "course", "finish", "event"} {
		changes := []string{"same run", "new run", "new stage", "activity renewed", "released", "finished", "already recycled", "lock read failed", "status write failed", "engine failed", "unknown closure committed", "unknown closure rolled back", "unknown final committed", "unknown final rolled back"}
		if entry == "finish" || entry == "event" {
			changes = []string{"same run", "score changed", "already recycled", "lock read failed", "status write failed", "engine failed"}
		}
		for _, change := range changes {
			t.Run(entry+"/"+change, func(t *testing.T) {
				store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
				store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
				if entry == "finish" || entry == "event" {
					store.inst.Status = InstanceStatusFinished
				}
				service.cfg.RecycleBatchSize = 1
				engine := &instanceRecycleSandbox{store: store, before: store.inst}
				service.sandbox = engine
				var wantErr error
				wantCalls := 1
				wantStatus := InstanceStatusRecycled
				simCalls := 0
				service.sim = stageCleanupSim{recycle: func(_ context.Context, req contracts.SimRecycleRequest) error {
					simCalls++
					if store.inTx || req.ScopeRef != "experiment:2026:instance:21:scope:21" || store.inst.Status != InstanceStatusRecycling {
						t.Fatal("same-generation stage simulation did not use the committed closure")
					}
					return nil
				}}
				store.afterRecycleScan = func() {
					switch change {
					case "new run":
						store.inst.GenerationID, store.inst.Status = 202, InstanceStatusRunning
						store.inst = store.inst.withResourceIdentity()
						store.inst.SandboxRefs = []SandboxRef{{SandboxID: 82}}
						wantStatus, wantCalls = store.inst.Status, 0
						if entry == "course" {
							wantErr = apperr.ErrExperimentInstanceStateInvalid
						}
					case "new stage":
						store.inst.SandboxRefs = append(store.inst.SandboxRefs, SandboxRef{SandboxID: 82})
						store.inst.SimSessionRefs = []SimSessionRef{{SessionID: 83}}
						fallthrough
					case "activity renewed":
						store.inst.LastActiveAt = store.inst.LastActiveAt.Add(time.Second)
						if entry == "worker" {
							wantStatus, wantCalls = store.inst.Status, 0
						}
					case "released":
						store.inst.Status = InstanceStatusReleased
						if entry == "worker" {
							wantStatus, wantCalls = store.inst.Status, 0
						}
					case "finished":
						store.inst.Status, store.inst.Score = InstanceStatusFinished, 33
						if entry == "worker" {
							wantStatus, wantCalls = store.inst.Status, 0
						}
					case "unknown closure committed", "unknown closure rolled back":
						wantErr, wantCalls, wantStatus = storeerr.ErrCommitOutcomeUnknown, 0, store.inst.Status
						store.failureAt, store.failure = "unknown status not committed", wantErr
						if change == "unknown closure committed" {
							store.failureAt, wantStatus = "unknown status committed", InstanceStatusRecycling
						}
					}
				}
				engine.onRecycle = func() {
					switch change {
					case "score changed":
						store.inst.Score = 33
					case "already recycled":
						store.inst.Status = InstanceStatusRecycled
					case "lock read failed", "status write failed":
						wantErr = errors.New(change)
						store.failureAt, store.failure = change, wantErr
					case "engine failed":
						wantErr = errors.New(change)
						engine.failure = wantErr
					case "unknown final committed", "unknown final rolled back":
						wantErr = storeerr.ErrCommitOutcomeUnknown
						store.failureAt, store.failure = "unknown status not committed", wantErr
						if change == "unknown final committed" {
							store.failureAt = "unknown status committed"
						}
					}
					if wantErr != nil && change != "unknown final committed" {
						wantStatus = store.inst.Status
					}
				}
				var err error
				switch entry {
				case "worker":
					err = service.RunRecycleOnce(ctx)
				case "course":
					err = service.HandleCourseEnded(ctx, contracts.TeachingCourseEndedEvent{TenantID: 5, CourseID: 3})
				case "finish":
					_, err = service.FinishInstance(ctx, 21)
				case "event":
					err = service.HandleSandboxRecycled(ctx, contracts.SandboxRecycledEvent{TenantID: 5, SandboxID: 81, SourceRef: store.inst.SourceRef, ScopeRef: store.inst.ScopeRef})
				}
				if !errors.Is(err, wantErr) || engine.recycles != wantCalls || store.inst.Status != wantStatus {
					t.Fatalf("recycle error=%v (want %v), recycles=%d (want %d), status=%d (want %d)", err, wantErr, engine.recycles, wantCalls, store.inst.Status, wantStatus)
				}
				if change == "new stage" && (len(store.inst.SandboxRefs) != 2 || simCalls != wantCalls) {
					t.Fatal("cleanup omitted or overwrote same-generation stage resources")
				}
				if (change == "score changed" || change == "finished") && store.inst.Score != 33 {
					t.Fatal("cleanup overwrote a settled score")
				}
				if errors.Is(wantErr, storeerr.ErrCommitOutcomeUnknown) {
					store.failureAt, engine.onRecycle = "", func() {}
					beforeRetry := engine.recycles
					if err := service.HandleCourseEnded(ctx, contracts.TeachingCourseEndedEvent{TenantID: 5, CourseID: 3}); err != nil || store.inst.Status != InstanceStatusRecycled {
						t.Fatalf("retry did not reconcile commit uncertainty: status=%d, err=%v", store.inst.Status, err)
					}
					if (engine.recycles == beforeRetry) != (change == "unknown final committed") {
						t.Fatal("retry did not respect the authoritative terminal state")
					}
				}
			})
		}
	}
}

func TestResumeReleasesPreviousSimulationBeforeRebuild(t *testing.T) {
	for _, oldStatus := range []int16{InstanceStatusReleased, InstanceStatusError} {
		for _, failRecycle := range []bool{false, true} {
			t.Run(fmt.Sprintf("status_%d/fail_%t", oldStatus, failRecycle), func(t *testing.T) {
				store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
				store.inst.Status = oldStatus
				store.inst.SimSessionRefs = []SimSessionRef{{SessionID: 81}}
				store.exp.Components = ComponentConfig{Sims: []SimComponent{{ID: "sim"}}}
				sim := &instanceRecoverySim{old: store.inst}
				if failRecycle {
					sim.recycleErr = errors.New("old session could not be archived")
				}
				service.sandbox, service.sim = nil, sim
				got, err := service.ResumeInstance(ctx, 21)
				if !errors.Is(err, sim.recycleErr) || sim.recycles != 1 {
					t.Fatalf("old session cleanup failed: error=%v, recycles=%d", err, sim.recycles)
				}
				if failRecycle {
					if sim.creates != 0 || store.resourceWrites != 0 || !reflect.DeepEqual(store.inst, sim.old) {
						t.Fatalf("failed cleanup allowed new session: %+v", store.inst)
					}
				} else if sim.creates != 1 || got.Status != InstanceStatusRunning || len(got.Sims) != 1 || got.Sims[0].SessionID != 91 {
					t.Fatalf("simulation-only recovery did not bind a new session: %+v", got)
				}
			})
		}
	}
}

func TestFinishAttemptsBothEngineCleanups(t *testing.T) {
	store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
	store.inst.Status = InstanceStatusFinished
	store.inst.SandboxRefs = []SandboxRef{{SandboxID: 81}}
	store.inst.SimSessionRefs = []SimSessionRef{{SessionID: 82}}
	sandbox := &instanceRecycleSandbox{store: store, before: store.inst, onRecycle: func() {}, failure: errors.New("sandbox cleanup failed")}
	sim := &instanceRecoverySim{old: store.inst, recycleErr: errors.New("simulation cleanup failed")}
	service.sandbox, service.sim = sandbox, sim
	_, err := service.FinishInstance(ctx, 21)
	if !errors.Is(err, sandbox.failure) || !errors.Is(err, sim.recycleErr) || sandbox.recycles != 1 || sim.recycles != 1 || store.statusWrites != 0 {
		t.Fatalf("finish lost an engine cleanup: error=%v, sandbox=%d, sim=%d, writes=%d", err, sandbox.recycles, sim.recycles, store.statusWrites)
	}
}

func TestScopeCompensationAttemptsBothEngines(t *testing.T) {
	for _, failedEngine := range []string{"sandbox", "simulation", "both", "missing sandbox", "missing simulation"} {
		t.Run(failedEngine, func(t *testing.T) {
			store, service, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			sandboxErr, simErr := errors.New("sandbox destroy failed"), errors.New("simulation destroy failed")
			engine := &instanceControlSandbox{store: store, created: contracts.SandboxCreateRequest{SourceRef: store.inst.SourceRef, ScopeRef: store.inst.ScopeRef}}
			var sim stageCleanupSim
			simCalls := 0
			sim.recycle = func(context.Context, contracts.SimRecycleRequest) error {
				simCalls++
				if failedEngine == "simulation" || failedEngine == "both" {
					return simErr
				}
				return nil
			}
			if failedEngine == "sandbox" || failedEngine == "both" {
				engine.recycleErr = sandboxErr
			}
			service.sandbox, service.sim = engine, sim
			if failedEngine == "missing sandbox" {
				service.sandbox = nil
				sandboxErr = apperr.ErrExperimentSandboxUnavailable
			}
			if failedEngine == "missing simulation" {
				service.sim = nil
				simErr = apperr.ErrExperimentSimUnavailable
			}
			store.inst.SandboxRefs, store.inst.SimSessionRefs = []SandboxRef{{SandboxID: 91}}, []SimSessionRef{{SessionID: 82}}
			err := service.recycleEngines(ctx, store.inst, "rollback")
			wantSandbox, wantSim := 1, 1
			if failedEngine == "missing sandbox" {
				wantSandbox = 0
			}
			if failedEngine == "missing simulation" {
				wantSim = 0
			}
			if err == nil || engine.recycles != wantSandbox || simCalls != wantSim {
				t.Fatalf("compensation stopped before both engines: error=%v, sandbox=%d, simulation=%d", err, engine.recycles, simCalls)
			}
			if failedEngine == "sandbox" || failedEngine == "both" || failedEngine == "missing sandbox" {
				if !errors.Is(err, sandboxErr) {
					t.Fatalf("sandbox error missing: %v", err)
				}
			}
			if failedEngine == "simulation" || failedEngine == "both" || failedEngine == "missing simulation" {
				if !errors.Is(err, simErr) {
					t.Fatalf("simulation error missing: %v", err)
				}
			}
		})
	}
}

type stageCleanupSandbox struct {
	contracts.ExperimentSandboxService
	recycle func(context.Context, contracts.SandboxRecycleRequest) error
}

func (s stageCleanupSandbox) RecycleByScopeRef(ctx context.Context, req contracts.SandboxRecycleRequest) error {
	return s.recycle(ctx, req)
}

type stageCleanupSim struct {
	contracts.SimService
	recycle func(context.Context, contracts.SimRecycleRequest) error
}

func (s stageCleanupSim) RecycleByScopeRef(ctx context.Context, req contracts.SimRecycleRequest) error {
	return s.recycle(ctx, req)
}

func TestExperimentCleanupSurvivesRequestCancellation(t *testing.T) {
	cleanupErr := errors.New("sandbox cleanup failed")
	for _, tc := range []struct {
		name                     string
		cancelled, expired, wait bool
		failure                  error
	}{
		{name: "active request"},
		{name: "cancelled request", cancelled: true},
		{name: "expired request", expired: true},
		{name: "cancelled request and cleanup failure", cancelled: true, failure: cleanupErr},
		{name: "cleanup deadline", cancelled: true, wait: true, failure: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, svc, ctx := newCheckpointLifecycle(t, contracts.JudgeTaskStatusDone)
			svc.cfg.CleanupTimeoutSeconds = 1
			if tc.expired {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			} else if tc.cancelled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			check := func(cleanupCtx context.Context, tenantID int64, sourceRef string) {
				t.Helper()
				deadline, bounded := cleanupCtx.Deadline()
				if !bounded || time.Until(deadline) > time.Second {
					t.Fatal("cleanup requires its own shared deadline")
				}
				id, ok := tenant.FromContext(cleanupCtx)
				if !ok || id.TenantID != 5 || id.AccountID != 7 || logging.TraceFromContext(cleanupCtx) != "r51-checkpoint" || tenantID != 5 || sourceRef != store.inst.SourceRef || store.inTx {
					t.Fatal("cleanup lost identity, trace or scope, or held a transaction")
				}
			}
			sandboxCalls, simCalls := 0, 0
			var done <-chan struct{}
			sandbox := stageCleanupSandbox{recycle: func(cleanupCtx context.Context, req contracts.SandboxRecycleRequest) error {
				sandboxCalls++
				if cleanupCtx.Err() != nil || req.ScopeRef != store.inst.ScopeRef || req.Reason != "rollback" {
					t.Fatalf("request cancellation prevented cleanup or targeted another sandbox: %v", cleanupCtx.Err())
				}
				check(cleanupCtx, req.TenantID, req.SourceRef)
				done = cleanupCtx.Done()
				if tc.wait {
					<-done
					return cleanupCtx.Err()
				}
				return tc.failure
			}}
			sim := stageCleanupSim{recycle: func(cleanupCtx context.Context, req contracts.SimRecycleRequest) error {
				simCalls++
				check(cleanupCtx, req.TenantID, req.SourceRef)
				if req.ScopeRef != store.inst.ScopeRef || req.Reason != "rollback" || cleanupCtx.Done() != done || (!tc.wait && cleanupCtx.Err() != nil) {
					t.Fatal("simulation cleanup changed deadline, scope or inherited cancellation")
				}
				return cleanupCtx.Err()
			}}
			svc.sandbox, svc.sim = sandbox, sim
			store.inst.SandboxRefs = []SandboxRef{{SandboxID: 91}}
			store.inst.SimSessionRefs = []SimSessionRef{{SessionID: 82}}
			err := svc.recycleEngines(ctx, store.inst, "rollback")
			if !errors.Is(err, tc.failure) || sandboxCalls != 1 || simCalls != 1 {
				t.Fatalf("cleanup lost error or skipped an engine: error=%v sandbox=%d simulation=%d", err, sandboxCalls, simCalls)
			}
			select {
			case <-done:
			default:
				t.Fatal("cleanup deadline was not released on return")
			}
		})
	}
}

type instanceRecoverySim struct {
	contracts.SimService
	old               ExperimentInstance
	recycles, creates int
	recycleErr        error
}

func (s *instanceRecoverySim) RecycleByScopeRef(_ context.Context, req contracts.SimRecycleRequest) error {
	if req.TenantID != s.old.TenantID || req.SourceRef != s.old.SourceRef || req.ScopeRef != s.old.ScopeRef {
		return errors.New("simulation cleanup used wrong scope")
	}
	s.recycles++
	return s.recycleErr
}

func (s *instanceRecoverySim) CreateBoundSession(_ context.Context, req contracts.SimCreateSessionRequest) (contracts.SimSessionInfo, error) {
	if s.recycles != 1 || s.recycleErr != nil || req.TenantID != s.old.TenantID || req.SourceRef != s.old.SourceRef || req.ScopeRef == s.old.ScopeRef {
		return contracts.SimSessionInfo{}, errors.New("new simulation created before old session cleanup or in the wrong scope")
	}
	s.creates++
	return contracts.SimSessionInfo{SessionID: 91, TenantID: req.TenantID, SourceRef: req.SourceRef}, nil
}

type instanceRecycleSandbox struct {
	contracts.ExperimentSandboxService
	store     *checkpointLifecycleStore
	before    ExperimentInstance
	onRecycle func()
	recycles  int
	failure   error
}

func (*instanceRecycleSandbox) GetSandboxLifecycle(_ context.Context, tenantID, sandboxID int64) (contracts.SandboxLifecycle, error) {
	return contracts.SandboxLifecycle{Status: contracts.SandboxStatusDestroyed}, nil
}

func (s *instanceRecycleSandbox) RecycleByScopeRef(_ context.Context, req contracts.SandboxRecycleRequest) error {
	if s.store.inTx || req.TenantID != s.before.TenantID || req.SourceRef != s.before.SourceRef || req.ScopeRef != s.before.ScopeRef {
		return errors.New("recycle used wrong scope or held transaction")
	}
	s.recycles++
	s.onRecycle()
	return s.failure
}

type instanceControlSandbox struct {
	contracts.ExperimentSandboxService
	store                *checkpointLifecycleStore
	onAction             func()
	after                ExperimentInstance
	created              contracts.SandboxCreateRequest
	actions              int
	recycles             int
	failure              error
	recycleErr           error
	createErr            error
	initial              bool
	sandboxID            int64
	registrationAttempts int
	registrationErr      error
}

func (s *instanceControlSandbox) PauseSandbox(_ context.Context, req contracts.SandboxControlRequest) error {
	if s.store.inTx || req.TenantID != 5 || req.SandboxID != 81 || req.SourceRef != s.store.inst.SourceRef {
		return errors.New("control used wrong scope or held transaction")
	}
	s.actions++
	s.onAction()
	return s.failure
}

func (s *instanceControlSandbox) PrepareSandboxResume(ctx context.Context, req contracts.SandboxControlRequest) (contracts.PreparedSandboxResume, error) {
	if err := s.PauseSandbox(ctx, req); err != nil {
		return nil, err
	}
	return func(context.Context) error {
		if !s.store.inTx || !s.store.locked {
			return errors.New("resume registration must join the locked instance transaction")
		}
		s.registrationAttempts++
		if s.registrationErr != nil {
			return s.registrationErr
		}
		s.store.sandboxRows = append(s.store.sandboxRows, contracts.SandboxCreateRequest{TenantID: req.TenantID, SourceRef: req.SourceRef})
		return nil
	}, nil
}

func (s *instanceControlSandbox) PrepareBoundSandbox(_ context.Context, req contracts.SandboxCreateRequest) (contracts.PreparedSandboxCreation, error) {
	if s.store.inTx || req.TenantID != 5 || req.SourceRef == "" || (!s.initial && req.ScopeRef == s.store.inst.ScopeRef) {
		return nil, errors.New("preflight used wrong transaction or scope")
	}
	s.actions++
	if s.onAction != nil {
		s.onAction()
	}
	if req.InitCodeRef == "broken" {
		return nil, s.createErr
	}
	return func(_ context.Context, accounts []int64) (contracts.SandboxInfo, error) {
		s.registrationAttempts++
		if s.registrationErr != nil {
			return contracts.SandboxInfo{}, s.registrationErr
		}
		sandboxID := s.sandboxID
		if sandboxID == 0 {
			sandboxID = 91
		}
		info, err := s.store.registerSandbox(req, accounts, sandboxID)
		if err == nil {
			s.created = s.store.sandboxRows[len(s.store.sandboxRows)-1]
		}
		return info, err
	}, nil
}

func (s *instanceControlSandbox) RecycleByScopeRef(_ context.Context, req contracts.SandboxRecycleRequest) error {
	if s.store.inTx || req.TenantID != 5 || req.SourceRef != s.store.inst.SourceRef || req.ScopeRef != s.store.inst.ScopeRef {
		return errors.New("cleanup targeted another run or held transaction")
	}
	s.recycles++
	return s.recycleErr
}

func (*instanceControlSandbox) GetSandboxLifecycle(_ context.Context, tenantID, sandboxID int64) (contracts.SandboxLifecycle, error) {
	return contracts.SandboxLifecycle{Status: contracts.SandboxStatusReady}, nil
}

type sandboxFailureLifecycle struct {
	contracts.ExperimentSandboxService
	store         *checkpointLifecycleStore
	before        ExperimentInstance
	beforeFailure func()
	onRecycle     func()
	recycleErr    error
	recycles      int
	destroyed     bool
}

func (s *sandboxFailureLifecycle) GetSandboxLifecycle(_ context.Context, tenantID, sandboxID int64) (contracts.SandboxLifecycle, error) {
	if s.beforeFailure != nil {
		before := s.beforeFailure
		s.beforeFailure = nil
		before()
	}
	if tenantID != s.before.TenantID || sandboxID != 81 {
		return contracts.SandboxLifecycle{}, errors.New("failure read changed sandbox scope")
	}
	if s.destroyed {
		return contracts.SandboxLifecycle{Status: contracts.SandboxStatusDestroyed}, nil
	}
	return contracts.SandboxLifecycle{Status: contracts.SandboxStatusFailed}, nil
}

func (s *sandboxFailureLifecycle) RecycleByScopeRef(_ context.Context, req contracts.SandboxRecycleRequest) error {
	if s.store.inTx || req.TenantID != s.before.TenantID || req.SourceRef != s.before.SourceRef || req.ScopeRef != s.before.ScopeRef {
		return errors.New("failure cleanup targeted another run or ran in transaction")
	}
	s.recycles++
	if s.onRecycle != nil {
		s.onRecycle()
	}
	s.destroyed = s.recycleErr == nil
	return s.recycleErr
}

type checkpointLifecycleStore struct {
	checkpointViewStore
	t                 *testing.T
	inst              ExperimentInstance
	exp               Experiment
	inTx              bool
	locked            bool
	resourceWrites    int
	statusWrites      int
	scoreReads        int
	outbox            []ExperimentEventOutbox
	failureAt         string
	failure           error
	afterSourceLookup func()
	afterRecycleScan  func()
	members           []GroupMember
	simRows           []contracts.SimCreateSessionRequest
	sandboxRows       []contracts.SandboxCreateRequest
}

func newCheckpointLifecycle(t *testing.T, status int16) (*checkpointLifecycleStore, *Service, context.Context) {
	t.Helper()
	store := &checkpointLifecycleStore{
		t:    t,
		inst: ExperimentInstance{ID: 21, TenantID: 5, OwnerAccountID: 7, ExperimentID: 9, GenerationID: 21, StartedAt: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC), Status: InstanceStatusRunning}.withResourceIdentity(),
		exp: Experiment{ID: 9, TenantID: 5, Components: ComponentConfig{
			Envs:        []EnvComponent{{ID: "next-env"}},
			Checkpoints: []CheckpointComponent{{ID: "attempted", Score: 40}},
			Stages:      []StageConfig{{Stage: 2, Components: StageComponents{Envs: []string{"next-env"}}, UnlockCondition: &UnlockCondition{Type: "checkpoint", CheckpointID: "attempted"}}},
		}},
	}
	store.results = []CheckpointResult{{SubmissionID: 101, TenantID: 5, InstanceID: 21, CheckpointID: "attempted", JudgeTaskRef: "31", Passed: true, Score: 40, BindingOutput: map[string]any{"height": 8}}}
	generator, err := snowflake.NewNode(1)
	if err != nil {
		t.Fatal(err)
	}
	judge := &checkpointInputJudge{tasks: map[int64]contracts.JudgeTaskInfo{31: {TaskID: 31, TenantID: 5, Status: status, Result: contracts.JudgeTaskResult{Passed: true, Score: 25, MaxScore: 100}}}}
	service := &Service{store: store, judge: judge, sandbox: &checkpointLifecycleSandbox{store: store}, audit: checkpointLifecycleAudit{}, ids: generator, cfg: config.ExperimentConfig{InstanceCreateTimeoutSeconds: 30, CleanupTimeoutSeconds: 1, EventOutboxBatchSize: 1, EventOutboxMaxAttempts: 1}}
	ctx := logging.WithTrace(tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7}), "r51-checkpoint")
	return store, service, ctx
}

func (s *checkpointLifecycleStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if s.inTx || tenantID != 5 {
		s.t.Fatalf("invalid experiment transaction: nested=%v, tenant=%d", s.inTx, tenantID)
	}
	s.inTx, s.locked = true, false
	previous, results, eventCount := s.inst, append([]CheckpointResult(nil), s.results...), len(s.outbox)
	writes, statusWrites, sandboxCount, simCount := s.resourceWrites, s.statusWrites, len(s.sandboxRows), len(s.simRows)
	defer func() { s.inTx, s.locked = false, false }()
	err := fn(ctx, s)
	if err == nil && s.locked && s.failureAt == "duplicate commit unknown" {
		err = s.failure
	}
	if err == nil && s.statusWrites != statusWrites {
		switch s.failureAt {
		case "unknown status committed":
			return s.failure
		case "unknown status not committed":
			err = s.failure
		}
	}
	if err == nil && s.resourceWrites != writes {
		switch s.failureAt {
		case "unknown committed":
			return s.failure
		case "rolled back", "unknown not committed":
			err = s.failure
		}
	}
	if err != nil {
		s.inst, s.results, s.outbox, s.simRows = previous, results, s.outbox[:eventCount], s.simRows[:simCount]
		s.sandboxRows = s.sandboxRows[:sandboxCount]
	}
	return err
}

func (s *checkpointLifecycleStore) GetInstance(context.Context, int64, int64) (ExperimentInstance, error) {
	return s.inst, nil
}

func (s *checkpointLifecycleStore) TouchInstance(context.Context, int64, int64) (ExperimentInstance, error) {
	return s.inst, nil
}

func (*checkpointLifecycleStore) LockInstanceCreation(context.Context, int64) error { return nil }

func (*checkpointLifecycleStore) GetEntryInstance(context.Context, int64, int64, int64, int64) (ExperimentInstance, error) {
	return ExperimentInstance{}, pgx.ErrNoRows
}

func (s *checkpointLifecycleStore) CreateInstance(_ context.Context, inst ExperimentInstance) (ExperimentInstance, error) {
	inst.Status = InstanceStatusCreating
	s.inst = inst
	return inst, nil
}

func (s *checkpointLifecycleStore) GetInstanceForUpdate(context.Context, int64, int64) (ExperimentInstance, error) {
	if s.failureAt == "lock read failed" {
		return ExperimentInstance{}, s.failure
	}
	s.locked = true
	return s.inst, nil
}

func (s *checkpointLifecycleStore) GetInstanceBySourceRef(_ context.Context, tenantID int64, sourceRef string) (ExperimentInstance, error) {
	if tenantID != s.inst.TenantID || sourceRef != s.inst.SourceRef {
		return ExperimentInstance{}, errors.New("failure event changed instance scope")
	}
	observed := s.inst
	if s.afterSourceLookup != nil {
		after := s.afterSourceLookup
		s.afterSourceLookup = nil
		after()
	}
	return observed, nil
}

func (s *checkpointLifecycleStore) ListGroupMembers(context.Context, int64, int64) ([]GroupMember, error) {
	return append([]GroupMember(nil), s.members...), nil
}

func (s *checkpointLifecycleStore) GetGroupForUpdate(context.Context, int64, int64) (ExperimentGroup, error) {
	return ExperimentGroup{ID: s.inst.GroupID, TenantID: s.inst.TenantID, ExperimentID: s.inst.ExperimentID}, nil
}

func (s *checkpointLifecycleStore) GetExperiment(context.Context, int64, int64) (Experiment, error) {
	return s.exp, nil
}

func (s *checkpointLifecycleStore) ListCheckpoints(context.Context, int64, int64) ([]CheckpointResult, error) {
	if s.failureAt == "checkpoint read" {
		return nil, s.failure
	}
	return s.results, nil
}

func (s *checkpointLifecycleStore) UpdateInstanceResources(_ context.Context, _, _, generationID int64, sandboxes []SandboxRef, sims []SimSessionRef, status int16) (ExperimentInstance, error) {
	if s.failureAt == "resource write failed" || s.failureAt == "write failure" || s.failureAt == "uncertain write error" {
		return ExperimentInstance{}, s.failure
	}
	s.resourceWrites++
	s.inst.GenerationID, s.inst.SandboxRefs, s.inst.SimSessionRefs, s.inst.Status = generationID, sandboxes, sims, status
	s.inst = s.inst.withResourceIdentity()
	return s.inst, nil
}

func (s *checkpointLifecycleStore) UpsertCheckpoint(_ context.Context, result CheckpointResult) (CheckpointResult, error) {
	if !s.locked || result.TenantID != 5 || result.InstanceID != 21 {
		s.t.Fatal("checkpoint write outside instance lock or scope")
	}
	if s.failureAt == "checkpoint write" {
		return CheckpointResult{}, s.failure
	}
	for index, previous := range s.results {
		if previous.CheckpointID == result.CheckpointID {
			s.results[index] = result
			return result, nil
		}
	}
	return CheckpointResult{}, errors.New("checkpoint not found")
}

func (s *checkpointLifecycleStore) SumScores(context.Context, int64, int64) (float64, error) {
	s.scoreReads++
	if s.failureAt == "score read" {
		return 0, s.failure
	}
	score := float64(5) // 已批改报告仍由现有汇总契约计入。
	for _, result := range s.results {
		score += result.Score
	}
	if s.inst.isSettled() {
		s.inst.Score = score
	}
	return score, nil
}

func (s *checkpointLifecycleStore) FinishInstance(ctx context.Context, tenantID, instanceID int64) (ExperimentInstance, error) {
	score, err := s.SumScores(ctx, tenantID, instanceID)
	if err != nil {
		return ExperimentInstance{}, err
	}
	s.inst.Status, s.inst.Score = InstanceStatusFinished, score
	s.inst.FinishedAt = time.Now()
	return s.inst, nil
}

func (s *checkpointLifecycleStore) SetInstanceStatus(_ context.Context, _, _ int64, status int16) (ExperimentInstance, error) {
	if s.failureAt == "status write failed" {
		return ExperimentInstance{}, s.failure
	}
	s.statusWrites++
	s.inst.Status = status
	return s.inst, nil
}

func (*checkpointLifecycleStore) HasPendingInstanceReports(context.Context, int64, int64) (bool, error) {
	return false, nil
}

func (s *checkpointLifecycleStore) CreateExperimentEventOutbox(_ context.Context, event ExperimentEventOutbox) (ExperimentEventOutbox, error) {
	if !s.locked {
		s.t.Fatal("score event outside instance lock")
	}
	if s.failureAt == "event write" {
		return ExperimentEventOutbox{}, s.failure
	}
	s.outbox = append(s.outbox, event)
	return event, nil
}

func (s *checkpointLifecycleStore) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s.inTx {
		s.t.Fatal("outbox drain before score commit")
	}
	return fn(ctx, s)
}

func (*checkpointLifecycleStore) ClaimPendingExperimentEventOutbox(context.Context, int32, int32, time.Time, time.Time) ([]ExperimentEventOutbox, error) {
	return nil, nil // 本夹具只验证事务载荷，不模拟消息投递。
}

func (*checkpointLifecycleStore) ExpireUnboundInstanceCreations(context.Context, int64, int32) ([]instanceKey, error) {
	return nil, nil
}

func (s *checkpointLifecycleStore) ClaimRecyclableInstances(context.Context, int, int, int32) ([]instanceRecycleCandidate, error) {
	return s.recycleCandidate(), nil
}

func (s *checkpointLifecycleStore) ListLiveInstancesByCourse(context.Context, int64, int64) ([]instanceRecycleCandidate, error) {
	return s.recycleCandidate(), nil
}

func (s *checkpointLifecycleStore) recycleCandidate() []instanceRecycleCandidate {
	observed := s.inst
	if after := s.afterRecycleScan; after != nil {
		s.afterRecycleScan = nil
		after()
	}
	return []instanceRecycleCandidate{recycleCandidateFromInstance(observed)}
}

type checkpointLifecycleSandbox struct {
	contracts.ExperimentSandboxService
	store    *checkpointLifecycleStore
	created  int
	onCreate func()
}

func (s *checkpointLifecycleSandbox) PrepareBoundSandbox(_ context.Context, req contracts.SandboxCreateRequest) (contracts.PreparedSandboxCreation, error) {
	if s.store.inTx || req.TenantID != 5 || req.SourceRef != s.store.inst.SourceRef || req.ScopeRef != "experiment:2026:instance:21:scope:21" {
		return nil, errors.New("stage preflight used wrong transaction or scope")
	}
	if s.onCreate != nil {
		s.onCreate()
	}
	return func(_ context.Context, accounts []int64) (contracts.SandboxInfo, error) {
		s.created++
		return s.store.registerSandbox(req, accounts, 81)
	}, nil
}

func (s *checkpointLifecycleStore) registerSandbox(req contracts.SandboxCreateRequest, accounts []int64, id int64) (contracts.SandboxInfo, error) {
	if !s.inTx || !s.locked || req.TenantID != s.inst.TenantID || req.SourceRef != s.inst.SourceRef || req.OwnerAccountID != s.inst.OwnerAccountID || len(req.AuthorizedAccountIDs) != 0 {
		return contracts.SandboxInfo{}, errors.New("sandbox registration escaped binding lock or ownership")
	}
	req.AuthorizedAccountIDs = slices.Clone(accounts)
	s.sandboxRows = append(s.sandboxRows, req)
	return contracts.SandboxInfo{SandboxID: id, TenantID: req.TenantID, SourceRef: req.SourceRef, ScopeRef: req.ScopeRef}, nil
}

type checkpointLifecycleAudit struct{}

func (checkpointLifecycleAudit) Write(context.Context, audit.Entry) error { return nil }

type checkpointLifecycleSim struct {
	contracts.SimService
	params     map[string]any
	recycles   int
	store      *checkpointLifecycleStore
	created    contracts.SimCreateSessionRequest
	attempts   int
	recycleErr error
}

func (s *checkpointLifecycleSim) CreateBoundSession(_ context.Context, req contracts.SimCreateSessionRequest) (contracts.SimSessionInfo, error) {
	if s.store == nil || !s.store.inTx || !s.store.locked || req.TenantID != s.store.inst.TenantID {
		return contracts.SimSessionInfo{}, errors.New("simulation creation outside locked binding transaction")
	}
	s.attempts++
	if s.store.failureAt == "second simulation failed" && s.attempts == 2 {
		return contracts.SimSessionInfo{}, s.store.failure
	}
	s.store.simRows = append(s.store.simRows, req)
	s.params = req.InitParams
	s.created = req
	return contracts.SimSessionInfo{SessionID: int64(81 + len(s.store.simRows)), TenantID: req.TenantID, SourceRef: req.SourceRef, ScopeRef: req.ScopeRef}, nil
}

func (s *checkpointLifecycleSim) RecycleByScopeRef(_ context.Context, req contracts.SimRecycleRequest) error {
	if s.store == nil || s.store.inTx || req.TenantID != s.created.TenantID || req.SourceRef != s.created.SourceRef || req.ScopeRef != s.created.ScopeRef {
		return errors.New("simulation compensation changed generation or held transaction")
	}
	s.recycles++
	return s.recycleErr
}

func TestGetInstanceProjectsCurrentJudgeStatus(t *testing.T) {
	for _, status := range []int16{contracts.JudgeTaskStatusQueued, contracts.JudgeTaskStatusRunning, contracts.JudgeTaskStatusDone, contracts.JudgeTaskStatusFailed, contracts.JudgeTaskStatusCanceled} {
		t.Run(map[int16]string{1: "queued", 2: "judging", 3: "done", 4: "failed", 5: "cancelled"}[status], func(t *testing.T) {
			store := &checkpointViewStore{results: []CheckpointResult{{CheckpointID: "attempted", JudgeTaskRef: "31", Passed: true, Score: 40}}}
			judge := &checkpointInputJudge{tasks: map[int64]contracts.JudgeTaskInfo{31: {TaskID: 31, TenantID: 5, Status: status, Result: contracts.JudgeTaskResult{Passed: true, Score: 50, MaxScore: 100}}}}
			ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7})
			got, err := (&Service{store: store, judge: judge}).GetInstance(ctx, 21)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(got.Checkpoints[0])
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("CHECKPOINT_VIEW %d %s", status, encoded)
			var wire map[string]any
			if err := json.Unmarshal(encoded, &wire); err != nil {
				t.Fatal(err)
			}
			wantScore := float64(0)
			if status == contracts.JudgeTaskStatusDone {
				wantScore = 20
			}
			if wire["judge_status"] != float64(status) || got.Checkpoints[0].Score != wantScore || got.Checkpoints[0].Passed != (status == contracts.JudgeTaskStatusDone) {
				t.Fatalf("current task status=%d, view=%s", status, encoded)
			}
			if store.results[0].Score != 40 {
				t.Fatal("read projection mutated stored result")
			}
		})
	}
}

func TestGetInstanceDoesNotInventStatusWhenJudgeReadFails(t *testing.T) {
	want := errors.New("judge status unavailable")
	store := &checkpointViewStore{results: []CheckpointResult{{CheckpointID: "attempted", JudgeTaskRef: "31", Passed: true, Score: 40}}}
	ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7})
	got, err := (&Service{store: store, judge: &checkpointInputJudge{getErr: want}}).GetInstance(ctx, 21)
	if !errors.Is(err, want) || len(got.Checkpoints) != 0 {
		t.Fatalf("read failure=%v, view=%+v", err, got)
	}
}

type checkpointViewStore struct {
	Store
	TxStore
	results []CheckpointResult
}

func (s *checkpointViewStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s)
}

func (s *checkpointViewStore) GetInstance(context.Context, int64, int64) (ExperimentInstance, error) {
	return ExperimentInstance{ID: 21, TenantID: 5, OwnerAccountID: 7, ExperimentID: 9, Status: InstanceStatusRunning, SandboxRefs: []SandboxRef{}, SimSessionRefs: []SimSessionRef{}}, nil
}

func (s *checkpointViewStore) GetExperiment(context.Context, int64, int64) (Experiment, error) {
	return Experiment{ID: 9, Components: ComponentConfig{Checkpoints: []CheckpointComponent{{ID: "unjudged", Score: 60}, {ID: "attempted", Score: 40}}}}, nil
}

func (s *checkpointViewStore) ListCheckpoints(context.Context, int64, int64) ([]CheckpointResult, error) {
	return s.results, nil
}

func (s *checkpointViewStore) TouchInstance(ctx context.Context, tenantID, instanceID int64) (ExperimentInstance, error) {
	return s.GetInstance(ctx, tenantID, instanceID)
}

// GetInstance 只能返回真实判分记录；检查点定义已由实验题面单独提供。
func TestGetInstanceDoesNotInventCheckpointResults(t *testing.T) {
	ctx := tenant.WithContext(context.Background(), tenant.Identity{TenantID: 5, AccountID: 7})
	tests := []struct {
		name    string
		results []CheckpointResult
	}{
		{name: "fresh"},
		{name: "one attempted", results: []CheckpointResult{{CheckpointID: "attempted", JudgeTaskRef: "31", Passed: false, Score: 10, BindingOutput: map[string]any{"height": float64(8)}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &checkpointViewStore{results: tt.results}
			judge := &checkpointInputJudge{tasks: map[int64]contracts.JudgeTaskInfo{31: {TaskID: 31, TenantID: 5, Status: contracts.JudgeTaskStatusDone, Result: contracts.JudgeTaskResult{Score: 25, MaxScore: 100}}}}
			got, err := (&Service{store: store, judge: judge}).GetInstance(ctx, 21)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("WORKBENCH_INSTANCE %s", raw)
			for i := range tt.results {
				tt.results[i].JudgeStatus = contracts.JudgeTaskStatusDone
			}
			want := instanceDTOFromModel(ExperimentInstance{}, tt.results).Checkpoints
			if !reflect.DeepEqual(got.Checkpoints, want) {
				t.Fatalf("checkpoint results = %+v; want actual records %+v", got.Checkpoints, want)
			}
		})
	}
}

// TestShouldReconcileReleasedInstance 只允许活跃和暂停实例参与沙箱回收对账。
func TestShouldReconcileReleasedInstance(t *testing.T) {
	tests := []struct {
		name   string
		status int16
		want   bool
	}{
		{name: "running", status: InstanceStatusRunning, want: true},
		{name: "paused", status: InstanceStatusPaused, want: true},
		{name: "creating", status: InstanceStatusCreating, want: false},
		{name: "released", status: InstanceStatusReleased, want: false},
		{name: "error", status: InstanceStatusError, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldReconcileReleasedInstance(tt.status); got != tt.want {
				t.Fatalf("shouldReconcileReleasedInstance(%d) = %v, want %v", tt.status, got, tt.want)
			}
		})
	}
}

// TestInstanceCanReconcileSandboxFailure 只允许仍可能持有引擎资源的状态进入失败对账。
func TestInstanceCanReconcileSandboxFailure(t *testing.T) {
	tests := []struct {
		name   string
		status int16
		want   bool
	}{
		{name: "creating", status: InstanceStatusCreating, want: true},
		{name: "running", status: InstanceStatusRunning, want: true},
		{name: "paused", status: InstanceStatusPaused, want: true},
		{name: "error", status: InstanceStatusError, want: true},
		{name: "finished", status: InstanceStatusFinished, want: false},
		{name: "recycled", status: InstanceStatusRecycled, want: false},
		{name: "released", status: InstanceStatusReleased, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := instanceCanReconcileSandboxFailure(tt.status); got != tt.want {
				t.Fatalf("instanceCanReconcileSandboxFailure(%d) = %v, want %v", tt.status, got, tt.want)
			}
		})
	}
}

func TestExperimentTemplateRequiresExactVersion(t *testing.T) {
	for _, pair := range [][2]string{{"template", ""}, {"", "1"}} {
		_, err := validateExperimentRequest(ExperimentRequest{Name: "Template", WizardStep: 1, TemplateRef: pair[0], TemplateVersion: pair[1]}, func(string) bool { return true })
		if !errors.Is(err, apperr.ErrExperimentInvalid) {
			t.Fatalf("partial template reference accepted: %v, %v", pair, err)
		}
	}
}

func TestExperimentRejectsOtherAccessProfiles(t *testing.T) {
	for _, profile := range []contracts.SandboxAccessProfile{contracts.SandboxAccessExperiment, contracts.SandboxAccessJudgePrivate, contracts.SandboxAccessContestSolve, contracts.SandboxAccessContestBattle, contracts.SandboxAccessVulnerabilityPrevalidate} {
		cfg := ComponentConfigRequest{Envs: []EnvComponentRequest{{ID: "env", AccessProfile: profile}}}
		err := validateComponentConfig(cfg, CollabModeSolo, GroupConfig{}, isValidJudgeSandboxMode)
		if (err == nil) != (profile == contracts.SandboxAccessExperiment) {
			t.Fatalf("access profile %q: %v", profile, err)
		}
	}
}

func TestExperimentStorageUsesOnlyFrozenReferences(t *testing.T) {
	snapshot := contracts.SandboxCompositionSnapshot{Workspace: []byte("{}"), Spec: contracts.SandboxCompositionSpec{ID: "env", AccessProfile: contracts.SandboxAccessExperiment}}
	var err error
	snapshot.Digest, err = contracts.CanonicalSnapshotDigest(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	components := ComponentConfig{Envs: []EnvComponent{{ID: "env", CompositionSnapshot: snapshot, KeepAlive: true, KeepAliveMinutes: 30, SnapshotEnabled: true, SnapshotRetentionMinutes: 60, InitCodeRef: "s3://code/5/init.tar", InitScriptRef: "s3://code/5/start.sh"}}}
	raw, err := encodeComponentConfig(components)
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]json.RawMessage
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	var envs []map[string]json.RawMessage
	if err := json.Unmarshal(persisted["envs"], &envs); err != nil {
		t.Fatal(err)
	}
	if len(envs) != 1 || envs[0]["composition_snapshot"] != nil || envs[0]["id"] != nil || !strings.Contains(string(envs[0]["composition_digest"]), snapshot.Digest) {
		t.Fatalf("redundant frozen storage: %s", raw)
	}
	if string(envs[0]["keep_alive_minutes"]) != "30" || string(envs[0]["snapshot_retention_minutes"]) != "60" || string(envs[0]["keep_alive"]) != "true" || string(envs[0]["snapshot_enabled"]) != "true" || !strings.Contains(string(envs[0]["init_code_ref"]), "s3://code/5/init.tar") || !strings.Contains(string(envs[0]["init_script_ref"]), "s3://code/5/start.sh") {
		t.Fatalf("compact references lost lifecycle settings: %s", raw)
	}
	components.Envs[0].ID = "other"
	if _, err := encodeComponentConfig(components); err == nil {
		t.Fatal("different environment identity accepted")
	}
	components.Envs[0].ID = "env"
	components.Envs[0].CompositionSnapshot.Spec.ID = "changed"
	if _, err := encodeComponentConfig(components); err == nil {
		t.Fatal("modified frozen composition accepted")
	}
}

func TestInstanceResourceIdentityUsesUTCStartAndGeneration(t *testing.T) {
	start := time.Date(2027, time.January, 1, 0, 30, 0, 0, time.FixedZone("UTC+1", 3600))
	first := (ExperimentInstance{ID: 21, GenerationID: 21, StartedAt: start}).withResourceIdentity()
	if first.SourceRef != "experiment:2026:instance:21" || first.ScopeRef != "experiment:2026:instance:21:scope:21" {
		t.Fatalf("identity crossed the UTC year boundary: %+v", first)
	}
	resumed := first
	resumed.GenerationID = 202
	resumed = resumed.withResourceIdentity()
	if resumed.SourceRef != first.SourceRef || resumed.ScopeRef == first.ScopeRef || resumed.ScopeRef != "experiment:2026:instance:21:scope:202" {
		t.Fatalf("new resource generation changed the source or reused scope: %+v", resumed)
	}
	id, valid := instanceIDFromSourceRef(first.SourceRef)
	if !valid || id != first.ID {
		t.Fatalf("canonical source failed: id=%d valid=%v", id, valid)
	}
	for _, source := range []string{"experiment:2026:instance:021", "experiment:2026:instance:0", "experiment:2026:instance:-21", "experiment:2026:instance:9223372036854775808", "experiment:2026:judge:21", "experiment:2026:instance:21:scope:21", " experiment:2026:instance:21", "experiment:20x6:instance:21"} {
		if _, valid := instanceIDFromSourceRef(source); valid {
			t.Fatalf("invalid instance identity accepted: %q", source)
		}
	}
}
