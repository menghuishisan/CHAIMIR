package sandbox

import (
	"chaimir/pkg/logging"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/background"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/eventbus"
	platformk8s "chaimir/internal/platform/k8s"
	"chaimir/internal/platform/workload"
	"chaimir/pkg/apperr"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

type retainedResumeTx struct {
	*terminalRecheckTx
	quota          TenantQuota
	count          int64
	quotaErr       error
	countErr       error
	quotaLocked    bool
	startRequested bool
}

func TestStartupOrderOnlyIncludesRequiredComponents(t *testing.T) {
	for _, mode := range []string{"required", "optional", "duplicate", "cycle", "unknown-source", "unknown-target"} {
		t.Run(mode, func(t *testing.T) {
			spec := contracts.SandboxCompositionSpec{
				Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain"}, {InstanceCode: "independent-chain"}},
				Links:    []contracts.CompositionLink{{SourceComponent: "chain", TargetComponent: "database", RequiredAtStart: true}},
			}
			refs := []contracts.CompositionComponentRef{{Code: "database"}, {Code: "editor"}}
			switch mode {
			case "optional":
				spec.Links[0].RequiredAtStart = false
			case "duplicate":
				spec.Links = append(spec.Links, spec.Links[0])
			case "cycle":
				spec.Links = append(spec.Links, contracts.CompositionLink{SourceComponent: "database", TargetComponent: "chain", RequiredAtStart: true})
			case "unknown-source":
				spec.Links[0].SourceComponent = "missing"
			case "unknown-target":
				spec.Links[0].TargetComponent = "missing"
			}
			order, err := compileStartupOrder(spec, refs)
			if mode == "cycle" || strings.HasPrefix(mode, "unknown-") {
				if err == nil {
					t.Fatal("invalid dependency graph was accepted")
				}
				return
			}
			want := []string{"database", "chain"}
			if mode == "optional" {
				want = nil
			}
			if err != nil || !slices.Equal(order, want) {
				t.Fatalf("startup order=%v want=%v err=%v", order, want, err)
			}
		})
	}
}

func TestStartupCreatesWholeComponentBeforeWaiting(t *testing.T) {
	for _, mode := range []string{"complete", "provider-failure", "create-failure", "no-dependencies", "reset-subset"} {
		t.Run(mode, func(t *testing.T) {
			plan := volumePodPlan(t)
			plan.StartupOrder = []string{"chain", "editor"}
			plan.Tools[0].ResourceSpec.Components = append(plan.Tools[0].ResourceSpec.Components, workload.ComponentSpec{Name: "backend"})
			plan.Tools = append(plan.Tools, Tool{Code: "analyzer", Category: "tool", Kind: SandboxToolKindCommand, ResourceSpec: ToolResourceSpec{
				Components: []workload.ComponentSpec{{Name: "analyzer"}},
			}})
			if mode == "no-dependencies" {
				plan.StartupOrder = nil
			}
			o := &K8sOrchestrator{cfg: config.SandboxConfig{DefaultReqCPU: "100m", DefaultReqMemory: "64Mi", DefaultCPU: "1", DefaultMemory: "1Gi"}}
			pods, err := o.podsForPlan(plan)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "reset-subset" {
				pods = slices.DeleteFunc(pods, func(pod *corev1.Pod) bool { return pod.Name != "chain-node" })
			}
			created, ready := map[string]bool{}, map[string]bool{}
			failure := errors.New("dependency failed")
			_, err = createPodsInStartupOrder(plan, pods, func(pod *corev1.Pod) (*corev1.Pod, error) {
				if mode == "create-failure" && pod.Name == "chain-worker" {
					return nil, failure
				}
				if mode != "no-dependencies" && strings.HasPrefix(pod.Name, "tool-editor-") {
					for _, name := range []string{"chain-node", "chain-worker", "chain-workspace"} {
						if !ready[name] {
							return nil, fmt.Errorf("consumer started before provider %s was ready", name)
						}
					}
				}
				created[pod.Name] = true
				return pod, nil
			}, func(waiting []*corev1.Pod) error {
				if mode == "no-dependencies" {
					return errors.New("independent component was forced to wait")
				}
				if mode == "provider-failure" {
					return failure
				}
				for _, pod := range waiting {
					name := pod.Name
					if strings.Contains(name, "analyzer") {
						return errors.New("unrelated command tool blocks startup")
					}
					if mode != "reset-subset" {
						for _, peer := range pods {
							if strings.HasPrefix(peer.Name, "chain-") == strings.HasPrefix(name, "chain-") && !strings.Contains(peer.Name, "analyzer") && !created[peer.Name] {
								return fmt.Errorf("waited for %s before creating peer %s", name, peer.Name)
							}
						}
					}
					ready[name] = true
				}
				return nil
			})
			if mode == "provider-failure" || mode == "create-failure" {
				if !errors.Is(err, failure) || created[toolComponentPodName("editor", "editor")] {
					t.Fatalf("failure did not stop consumers: err=%v created=%v", err, created)
				}
				return
			}
			if err != nil || len(created) != len(pods) {
				t.Fatalf("startup failed: err=%v created=%v", err, created)
			}
		})
	}
}

func TestToolWorkloadsReceiveDeclaredNetworkLinks(t *testing.T) {
	for _, kind := range []int16{SandboxToolKindCommand, SandboxToolKindWebEmbed, SandboxToolKindInfra} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			plan := volumePodPlan(t)
			tool := &plan.Tools[0]
			tool.Kind = kind
			if kind == SandboxToolKindInfra {
				tool.Category = "infra"
			}
			tool.ResourceSpec.NetworkRules = []workload.NetworkRuleSpec{{Name: "read-chain", From: "editor", To: "chain-node",
				Ports: []workload.NetworkPortRef{{Port: 8545}}}}
			policies := (&K8sOrchestrator{}).allowToolPodLinkPolicies(plan)
			if len(policies) != 2 {
				t.Fatalf("declared link needs ingress and egress: got=%d", len(policies))
			}
			from := toolComponentPodName("editor", "editor")
			for _, policy := range policies {
				if len(policy.Spec.Ingress) > 0 {
					if policy.Spec.PodSelector.MatchLabels["chaimir.io/pod-role"] != "chain-node" ||
						policy.Spec.Ingress[0].From[0].PodSelector.MatchLabels["chaimir.io/pod-role"] != from ||
						policy.Spec.Ingress[0].Ports[0].Port.IntVal != 8545 {
						t.Fatal("ingress does not match declared target, source or port")
					}
				} else if policy.Spec.PodSelector.MatchLabels["chaimir.io/pod-role"] != from ||
					policy.Spec.Egress[0].To[0].PodSelector.MatchLabels["chaimir.io/pod-role"] != "chain-node" ||
					policy.Spec.Egress[0].Ports[0].Port.IntVal != 8545 {
					t.Fatal("egress does not match declared source, target or port")
				}
			}
		})
	}
}

func (tx *retainedResumeTx) CompositionPrepullReady(context.Context, string, string) (bool, error) {
	return true, nil
}

func (tx *retainedResumeTx) GetTenantQuotaForUpdate(context.Context, int64) (TenantQuota, error) {
	tx.quotaLocked = true
	return tx.quota, tx.quotaErr
}

func (tx *retainedResumeTx) GetSandboxForUpdate(context.Context, int64, int64) (Sandbox, error) {
	if !tx.quotaLocked {
		return Sandbox{}, errors.New("sandbox locked before tenant quota")
	}
	return tx.sandbox, nil
}

func (tx *retainedResumeTx) CountActiveSandboxes(context.Context, int64) (int64, error) {
	if !tx.quotaLocked {
		return 0, errors.New("capacity read without tenant quota lock")
	}
	return tx.count, tx.countErr
}

func (tx *retainedResumeTx) StartRetainedSandbox(context.Context, int64, int64) (bool, error) {
	tx.startRequested = true
	// 停在条件更新处；本组只验证资源启动前的准入和事务顺序。
	return false, nil
}

type retainedResumeStore struct {
	Store
	tx *retainedResumeTx
}

func (s retainedResumeStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s.tx)
}

func (s retainedResumeStore) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s.tx)
}

func (s retainedResumeStore) BindCreationTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error, _ func(context.Context) error) error {
	return fn(ctx, s.tx)
}

func TestRetainedResumeChecksCapacityBeforeStateChange(t *testing.T) {
	readFailure := errors.New("quota storage unavailable")
	for _, tt := range []struct {
		name      string
		status    int16
		count     int64
		cpu       int32
		memory    int32
		quotaErr  error
		countErr  error
		wantError error
		wantStart bool
	}{
		{name: "concurrency-full", status: SandboxStatusDestroyed, count: 2, cpu: 3, memory: 3072, wantError: apperr.ErrSandboxQuotaExceeded},
		{name: "cpu-full", status: SandboxStatusDestroyed, count: 1, cpu: 1, memory: 3072, wantError: apperr.ErrSandboxResourceQuotaExceeded},
		{name: "memory-full", status: SandboxStatusDestroyed, count: 1, cpu: 3, memory: 1024, wantError: apperr.ErrSandboxResourceQuotaExceeded},
		{name: "paused-already-counted", status: SandboxStatusPaused, count: 2, cpu: 2, memory: 2048, wantError: apperr.ErrSandboxStateInvalid, wantStart: true},
		{name: "snapshot-capacity-available", status: SandboxStatusDestroyed, count: 1, cpu: 2, memory: 2048, wantError: apperr.ErrSandboxStateInvalid, wantStart: true},
		{name: "status-changed", status: SandboxStatusRunning, count: 1, cpu: 2, memory: 2048, wantError: apperr.ErrSandboxStateInvalid},
		{name: "quota-read-failure", status: SandboxStatusDestroyed, quotaErr: readFailure, wantError: readFailure},
		{name: "capacity-read-failure", status: SandboxStatusDestroyed, countErr: readFailure, wantError: readFailure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, base, _ := terminalRecheckFixture(t)
			var snapshot contracts.SandboxCompositionSnapshot
			if err := json.Unmarshal(base.sandbox.CompositionSnapshot, &snapshot); err != nil {
				t.Fatal(err)
			}
			snapshot.Components = nil
			digest := "sha256:" + strings.Repeat("a", 64)
			image := "registry.example/runtime@" + digest
			snapshot.Runtimes[0].ImageURL = image
			var err error
			snapshot.Digest, err = contracts.CanonicalSnapshotDigest(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			base.sandbox.CompositionSnapshot, err = json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			base.sandbox.CompositionDigest = snapshot.Digest
			base.sandbox.Status = tt.status
			if tt.status == SandboxStatusDestroyed {
				base.sandbox.SnapshotRef = "retained-workspace"
			}
			base.image.ImageURL = image
			tx := &retainedResumeTx{terminalRecheckTx: base, count: tt.count, quotaErr: tt.quotaErr, countErr: tt.countErr,
				quota: TenantQuota{MaxConcurrentSandbox: 2, MaxCPU: tt.cpu, MaxMemoryMB: tt.memory}}
			svc.store = retainedResumeStore{tx: tx}
			svc.cfg = config.SandboxConfig{MaxCPU: "1", MaxMemory: "1Gi", MaxPods: "5", DefaultReqCPU: "100m", DefaultReqMemory: "64Mi", DefaultCPU: "100m", DefaultMemory: "64Mi", ImageRegistry: "registry.example", PlatformImageAttestations: []config.PlatformImageAttestation{
				{ImageURL: image, Digest: digest, CosignVerified: true, TrivyStatus: "passed"},
			}}
			svc.cfg.PlatformImageAttestations = append(svc.cfg.PlatformImageAttestations, testEnvironmentConfig().PlatformImageAttestations...)
			expected := base.sandbox
			if tt.name == "status-changed" {
				expected.Status = SandboxStatusPaused
			}
			resume, err := svc.prepareSandboxResume(context.Background(), expected)
			if err == nil {
				err = resume(context.Background())
			}
			if !errors.Is(err, tt.wantError) {
				t.Fatalf("resume error=%v want=%v", err, tt.wantError)
			}
			if tx.startRequested != tt.wantStart || base.sandbox.Status != tt.status {
				t.Fatalf("capacity gate changed lifecycle: start=%v status=%d", tx.startRequested, base.sandbox.Status)
			}
		})
	}
}

type recycleIdentityBus struct {
	eventbus.Bus
	wire       []byte
	publishErr error
}

func (bus *recycleIdentityBus) Publish(_ context.Context, subject string, payload any) error {
	if subject != contracts.SubjectSandboxRecycled {
		return errors.New("unexpected recycle event subject")
	}
	var err error
	bus.wire, err = json.Marshal(payload)
	return errors.Join(err, bus.publishErr)
}

type recycleOutboxDeliveryTx struct {
	TxStore
	published int
	failed    int
}

func (tx *recycleOutboxDeliveryTx) MarkSandboxRecycleOutboxPublished(context.Context, int64, int64, string) (SandboxRecycleOutbox, error) {
	tx.published++
	return SandboxRecycleOutbox{}, nil
}

func (tx *recycleOutboxDeliveryTx) MarkSandboxRecycleOutboxFailed(context.Context, int64, int64, string, string) (SandboxRecycleOutbox, error) {
	tx.failed++
	return SandboxRecycleOutbox{}, nil
}

type recycleOutboxDeliveryStore struct {
	Store
	tx *recycleOutboxDeliveryTx
}

func (store recycleOutboxDeliveryStore) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, store.tx)
}

func TestRecycleOutboxWireRetainsLifecycleScope(t *testing.T) {
	for _, publishFailure := range []bool{false, true} {
		t.Run(fmt.Sprint(publishFailure), func(t *testing.T) {
			scope := "experiment:course:instance:3:run:4"
			item := SandboxRecycleOutbox{ID: 5, TenantID: 1, SandboxID: 2,
				SourceRef: "experiment:course:instance:3", ScopeRef: scope}
			tx := &recycleOutboxDeliveryTx{}
			bus := &recycleIdentityBus{}
			if publishFailure {
				bus.publishErr = errors.New("broker unavailable")
			}
			svc := &Service{store: recycleOutboxDeliveryStore{tx: tx}, bus: bus}
			err := svc.publishSandboxRecycleOutboxItem(context.Background(), item)
			if (err != nil) != publishFailure {
				t.Fatalf("delivery error=%v wantFailure=%v", err, publishFailure)
			}
			var wire map[string]any
			if err := json.Unmarshal(bus.wire, &wire); err != nil {
				t.Fatal(err)
			}
			if wire["scope_ref"] != scope || wire["source_ref"] != item.SourceRef || wire["sandbox_id"] != float64(item.SandboxID) {
				t.Fatalf("recycle identity changed before publication: %s", bus.wire)
			}
			if publishFailure && (tx.published != 0 || tx.failed != 1) || !publishFailure && (tx.published != 1 || tx.failed != 0) {
				t.Fatalf("incorrect delivery state: published=%d failed=%d", tx.published, tx.failed)
			}
		})
	}
}

type outboxErrorBatch struct {
	Store
	TxStore
	t                       *testing.T
	items                   []SandboxRecycleOutbox
	claimErr                error
	publishErr              map[int64]error
	markErr                 map[int64]error
	published, failed, sent []int64
}

func (b *outboxErrorBatch) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, b)
}

func (b *outboxErrorBatch) ClaimPendingSandboxRecycleOutbox(_ context.Context, _ int32, _ int32, _, _ time.Time) ([]SandboxRecycleOutbox, error) {
	return b.items, b.claimErr
}

func (b *outboxErrorBatch) checkLease(tenantID, id int64, token string) {
	b.t.Helper()
	item := b.items[id-1]
	if tenantID != item.TenantID || token != item.LeaseToken {
		b.t.Fatalf("outbox identity changed: tenant=%d id=%d lease=%q", tenantID, id, token)
	}
}

func (b *outboxErrorBatch) MarkSandboxRecycleOutboxPublished(_ context.Context, tenantID, id int64, token string) (SandboxRecycleOutbox, error) {
	b.checkLease(tenantID, id, token)
	b.published = append(b.published, id)
	return SandboxRecycleOutbox{}, b.markErr[id]
}

func (b *outboxErrorBatch) MarkSandboxRecycleOutboxFailed(_ context.Context, tenantID, id int64, reason, token string) (SandboxRecycleOutbox, error) {
	b.checkLease(tenantID, id, token)
	if cause := b.publishErr[id]; cause == nil || reason != cause.Error() {
		b.t.Fatalf("wrong persisted failure for id %d: %q", id, reason)
	}
	b.failed = append(b.failed, id)
	return SandboxRecycleOutbox{}, b.markErr[id]
}

type outboxErrorBus struct {
	eventbus.Bus
	batch *outboxErrorBatch
}

func (bus outboxErrorBus) Publish(ctx context.Context, subject string, payload any) error {
	b := bus.batch
	event, ok := payload.(contracts.SandboxRecycledEvent)
	if !ok || subject != contracts.SubjectSandboxRecycled {
		b.t.Fatalf("unexpected event subject=%s payload=%T", subject, payload)
	}
	item := b.items[len(b.sent)]
	expected := contracts.SandboxRecycledEvent{TenantID: item.TenantID, TraceID: item.TraceID, SandboxID: item.SandboxID, SourceRef: item.SourceRef, ScopeRef: item.ScopeRef, Reason: item.Reason, RecycledAt: item.RecycledAt}
	if event != expected || logging.TraceFromContext(ctx) != item.TraceID {
		b.t.Fatalf("outbox payload or trace changed: got=%+v want=%+v", event, expected)
	}
	b.sent = append(b.sent, item.ID)
	return b.publishErr[item.ID]
}

func TestOutboxBatchPreservesEveryFailure(t *testing.T) {
	for _, mode := range []string{"empty", "success", "publish", "published-mark", "failure-mark", "claim"} {
		t.Run(mode, func(t *testing.T) {
			first, second := errors.New("publish first"), errors.New("publish second")
			markFirst, markSecond := errors.New("mark first"), errors.New("mark second")
			b := &outboxErrorBatch{t: t, publishErr: map[int64]error{}, markErr: map[int64]error{}}
			at := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
			for id := int64(1); id <= 3; id++ {
				b.items = append(b.items, SandboxRecycleOutbox{ID: id, TenantID: id + 10, TraceID: fmt.Sprint("outbox-", id), LeaseToken: fmt.Sprint("lease-", id), SandboxID: id + 20, SourceRef: fmt.Sprint("source:", id), ScopeRef: fmt.Sprint("scope:", id), Reason: "expired", RecycledAt: at})
			}
			var expected []error
			switch mode {
			case "empty":
				b.items = nil
			case "publish", "failure-mark":
				b.publishErr[1], b.publishErr[2] = first, second
				expected = append(expected, first, second)
				if mode == "failure-mark" {
					b.markErr[1], b.markErr[2] = markFirst, markSecond
					expected = append(expected, markFirst, markSecond)
				}
			case "published-mark":
				b.markErr[1], b.markErr[2] = markFirst, markSecond
				expected = append(expected, markFirst, markSecond)
			case "claim":
				b.claimErr = first
				expected = append(expected, first)
			}

			svc := &Service{store: b, bus: outboxErrorBus{batch: b}, cfg: config.SandboxConfig{RecycleOutboxBatchSize: 3, RecycleOutboxStaleMs: 1000, RecycleOutboxMaxAttempts: 5}}
			err := svc.RunSandboxRecycleOutboxOnce(context.Background())
			for _, cause := range expected {
				if !errors.Is(err, cause) {
					t.Errorf("lost outbox cause %q: %v", cause, err)
				}
			}
			if len(expected) == 0 && err != nil || len(expected) > 0 && !errors.Is(err, apperr.ErrSandboxRecycleEventPublishFailed) {
				t.Errorf("wrong worker result: %v", err)
			}
			wantSent := len(b.items)
			if mode == "claim" {
				wantSent = 0
			}
			if len(b.sent) != wantSent || len(b.published)+len(b.failed) != wantSent {
				t.Errorf("batch stopped or acknowledgement duplicated: sent=%v published=%v failed=%v", b.sent, b.published, b.failed)
			}
			for _, id := range b.published {
				if b.publishErr[id] != nil {
					t.Errorf("failed publish acknowledged as success: id=%d", id)
				}
			}
			if mode != "claim" && len(b.failed) != len(b.publishErr) {
				t.Errorf("missing failed acknowledgements: %v", b.failed)
			}

		})
	}
}

func TestSharedLeaseConfirmationPrecedesWork(t *testing.T) {
	storeErr := errors.New("confirmation storage failed")
	for _, mode := range []string{"unavailable", "storage-error", "canceled", "late-success", "success"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "canceled" {
				cancel()
			}
			calls, ran := 0, false
			started, lost, err := background.WithRenewal(ctx, time.Second, func(callCtx context.Context) (bool, error) {
				calls++
				if _, ok := callCtx.Deadline(); !ok {
					t.Error("confirmation has no deadline")
				}
				switch mode {
				case "unavailable":
					return false, nil
				case "storage-error":
					return false, storeErr
				case "late-success":
					time.Sleep(1050 * time.Millisecond)
				}
				return true, nil
			}, func(context.Context) error { ran = true; return nil })
			if lost || started != (mode == "success") || ran != started {
				t.Fatalf("wrong phase: started=%v lost=%v ran=%v err=%v", started, lost, ran, err)
			}
			switch mode {
			case "storage-error":
				if !errors.Is(err, storeErr) {
					t.Fatal(err)
				}
			case "canceled":
				if !errors.Is(err, context.Canceled) || calls != 0 {
					t.Fatalf("canceled confirmation: calls=%d err=%v", calls, err)
				}
			case "late-success":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestSharedLeaseSlowConfirmationKeepsOriginalWindow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	calls := 0
	firstRequest := time.Now()
	workErr := errors.New("work cleanup failed")
	started, lost, err := background.WithRenewal(ctx, time.Second, func(callCtx context.Context) (bool, error) {
		calls++
		if calls == 1 {
			firstRequest = time.Now()
			time.Sleep(450 * time.Millisecond)
			return true, nil
		}
		deadline, ok := callCtx.Deadline()
		if !ok || deadline.Sub(firstRequest.Add(time.Second)) > 50*time.Millisecond {
			t.Errorf("confirmation response extended execution window: %v", deadline)
		}
		if elapsed := time.Since(firstRequest); elapsed > 700*time.Millisecond {
			t.Errorf("first heartbeat scheduled from response: %v", elapsed)
		}
		<-callCtx.Done()
		return true, nil
	}, func(workCtx context.Context) error {
		<-workCtx.Done()
		return errors.Join(workCtx.Err(), workErr)
	})
	if !started || !lost || calls != 2 || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, workErr) {
		t.Fatalf("wrong lost-lease result: started=%v lost=%v calls=%d err=%v", started, lost, calls, err)
	}
}

func TestSharedLeaseCancellationDuringConfirmation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := false
	started, lost, err := background.WithRenewal(ctx, time.Second, func(callCtx context.Context) (bool, error) {
		cancel()
		<-callCtx.Done()
		return true, nil
	}, func(context.Context) error { ran = true; return nil })
	if started || lost || ran || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled confirmation ran work: started=%v lost=%v ran=%v err=%v", started, lost, ran, err)
	}
}

func TestSharedLeaseRenewedThenLost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	calls := 0
	workErr := errors.New("work cleanup")
	started, lost, err := background.WithRenewal(ctx, time.Second, func(context.Context) (bool, error) {
		calls++
		return calls < 3, nil
	}, func(workCtx context.Context) error { <-workCtx.Done(); return workErr })
	if !started || !lost || calls != 3 || !errors.Is(err, workErr) {
		t.Fatalf("renewal sequence lost outcome: started=%v lost=%v calls=%d err=%v", started, lost, calls, err)
	}
}

func TestSharedLeasePanicWaitsForRenewalCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	renewing, finished := make(chan struct{}), make(chan struct{})
	calls := 0
	marker := errors.New("work panic")
	func() {
		defer func() {
			if recovered := recover(); recovered != nil && recovered != marker {
				t.Errorf("panic changed: %v", recovered)
			}
		}()
		_, _, err := background.WithRenewal(ctx, time.Second, func(callCtx context.Context) (bool, error) {
			calls++
			if calls == 1 {
				return true, nil
			}
			close(renewing)
			<-callCtx.Done()
			close(finished)
			return true, nil
		}, func(workCtx context.Context) error {
			select {
			case <-renewing:
				panic(marker)
			case <-workCtx.Done():
				return workCtx.Err()
			}
		})
		t.Errorf("work returned rather than propagating its panic: %v", err)
	}()
	select {
	case <-finished:
	default:
		t.Fatal("panic escaped before renewal cleanup")
	}
}

type scopeRecycleStore struct {
	Store
	TxStore
	initial, remaining []Sandbox
	confirmErr         error
	claimErrors        map[int64]error
	cancelOnClaim      context.CancelFunc
	reads, queues      int
	claims             int
	queueIDs           []int64
}

func (s *scopeRecycleStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s)
}

func (s *scopeRecycleStore) ListSandboxesByScopeRef(context.Context, int64, string) ([]Sandbox, error) {
	s.reads++
	if s.reads == 1 {
		return s.initial, nil
	}
	return s.remaining, s.confirmErr
}

func (s *scopeRecycleStore) QueueSandboxRecycle(_ context.Context, _, id int64, _ int16) (bool, error) {
	s.queues++
	s.queueIDs = append(s.queueIDs, id)
	return true, nil
}

func (s *scopeRecycleStore) ClaimSandboxRecycle(_ context.Context, _, id int64, _ int16, _ time.Duration) (Sandbox, bool, error) {
	s.claims++
	if s.cancelOnClaim != nil {
		s.cancelOnClaim()
	}
	return Sandbox{}, false, s.claimErrors[id]
}

func TestRecycleByScopeReportsOnlyConfirmedCompletion(t *testing.T) {
	const source = "experiment:2026:instance:2"
	const scope = source + ":scope:3"
	owned := Sandbox{ID: 1, TenantID: 1, SourceRef: source, ScopeRef: scope, Status: SandboxStatusRecycling}
	foreign := Sandbox{ID: 2, TenantID: 1, SourceRef: "experiment:2026:instance:9", ScopeRef: scope, Status: SandboxStatusRunning}
	confirmationErr := errors.New("could not confirm recycle completion")
	for _, tc := range []struct {
		name               string
		initial, remaining []Sandbox
		confirmErr         error
		wantErr            error
		reads, attempts    int
	}{
		{name: "empty scope is idempotent", reads: 1},
		{name: "another worker is still saving", initial: []Sandbox{owned}, remaining: []Sandbox{owned}, wantErr: apperr.ErrSandboxRecycleFailed, reads: 2, attempts: 1},
		{name: "another worker completed", initial: []Sandbox{owned}, reads: 2, attempts: 1},
		{name: "foreign source prevents any mutation", initial: []Sandbox{owned, foreign}, wantErr: apperr.ErrSandboxOwnershipInvalid, reads: 1},
		{name: "confirmation failure is not success", initial: []Sandbox{owned}, confirmErr: confirmationErr, wantErr: confirmationErr, reads: 2, attempts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &scopeRecycleStore{initial: tc.initial, remaining: tc.remaining, confirmErr: tc.confirmErr}
			svc := &Service{store: store, cfg: config.SandboxConfig{ReadyTimeoutSeconds: 1, ExecTimeoutSeconds: 1}}
			err := svc.RecycleByScopeRef(context.Background(), contracts.SandboxRecycleRequest{TenantID: 1, SourceRef: source, ScopeRef: scope})
			if !errors.Is(err, tc.wantErr) || store.reads != tc.reads || store.queues != tc.attempts || store.claims != tc.attempts {
				t.Fatalf("recycle result=%v reads=%d queue=%d claims=%d, want %v reads=%d attempts=%d", err, store.reads, store.queues, store.claims, tc.wantErr, tc.reads, tc.attempts)
			}
		})
	}
}

func TestRecycleByScopeRetainsFailuresWithoutSkippingOtherItems(t *testing.T) {
	const source = "experiment:2026:instance:2"
	const scope = source + ":scope:3"
	first := Sandbox{ID: 1, TenantID: 1, SourceRef: source, ScopeRef: scope, Status: SandboxStatusRecycling}
	second := first
	second.ID = 2
	firstErr, secondErr, confirmationErr := errors.New("first claim failed"), errors.New("second claim failed"), errors.New("confirmation failed")
	for _, cancel := range []bool{false, true} {
		t.Run(fmt.Sprint(cancel), func(t *testing.T) {
			ctx, cancelCtx := context.WithCancel(context.Background())
			defer cancelCtx()
			store := &scopeRecycleStore{initial: []Sandbox{second, first}, claimErrors: map[int64]error{1: firstErr, 2: secondErr}, confirmErr: confirmationErr}
			wantCauses, wantClaims, wantReads := []error{firstErr, secondErr, confirmationErr}, 2, 2
			if cancel {
				store.cancelOnClaim = cancelCtx
				wantCauses, wantClaims, wantReads = []error{firstErr, context.Canceled}, 1, 1
			}
			svc := &Service{store: store, cfg: config.SandboxConfig{ReadyTimeoutSeconds: 1, ExecTimeoutSeconds: 1}}
			err := svc.RecycleByScopeRef(ctx, contracts.SandboxRecycleRequest{TenantID: 1, SourceRef: source, ScopeRef: scope})
			for _, cause := range wantCauses {
				if !errors.Is(err, cause) {
					t.Errorf("recycle lost %v: %v", cause, err)
				}
			}
			if store.queues != 2 || store.claims != wantClaims || store.reads != wantReads {
				t.Fatalf("recycle queue=%d claims=%d reads=%d, want queue=2 claims=%d reads=%d", store.queues, store.claims, store.reads, wantClaims, wantReads)
			}
			if !slices.Equal(store.queueIDs, []int64{1, 2}) {
				t.Fatalf("scope recycle locked sandboxes out of ID order: %v", store.queueIDs)
			}
		})
	}
}

func TestSandboxWaitRequiresCanonicalBackendBinding(t *testing.T) {
	for _, scenario := range []string{"canonical", "other-account", "other-namespace", "extra-subject", "other-role", "foreign-owner", "deleting"} {
		t.Run(scenario, func(t *testing.T) {
			binding := &rbacv1.RoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: platformk8s.SandboxBackendRoleBindingName, Namespace: "sbx-1", UID: "binding-1", Labels: map[string]string{"app.kubernetes.io/part-of": "chaimir", "chaimir.io/managed-by": "chaimir-backend", "chaimir.io/namespace": "sbx-1"}},
				RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: platformk8s.SandboxBackendClusterRoleName},
				Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Namespace: platformk8s.SandboxBackendServiceAccountNamespace, Name: platformk8s.SandboxBackendServiceAccountName}},
			}
			switch scenario {
			case "other-account":
				binding.Subjects[0].Name = "other"
			case "other-namespace":
				binding.Subjects[0].Namespace = "other"
			case "extra-subject":
				binding.Subjects = append(binding.Subjects, binding.Subjects[0])
			case "other-role":
				binding.RoleRef.Name = "cluster-admin"
			case "foreign-owner":
				binding.Labels["chaimir.io/managed-by"] = "other"
			case "deleting":
				now := metav1.Now()
				binding.DeletionTimestamp = &now
			}
			client := fake.NewSimpleClientset(binding)
			err := platformk8s.WaitForSandboxBackendRBAC(context.Background(), client, "sbx-1", 30*time.Millisecond, time.Millisecond)
			if scenario == "canonical" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("unsafe binding accepted or wrong error: %v", err)
			}
		})
	}
}
