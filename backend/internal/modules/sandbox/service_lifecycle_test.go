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
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/background"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/eventbus"
	platformk8s "chaimir/internal/platform/k8s"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/workload"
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

type startupFailureStore struct {
	*platformSelftestStore
	leaseUntil time.Time
}

func (s *startupFailureStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s)
}

func (s *startupFailureStore) ClaimSandboxResources(context.Context, int64, int64, int16, time.Duration) (Sandbox, bool, error) {
	s.sandbox.resourceLeaseToken = "startup-lease"
	s.sandbox.resourceLeaseUntil = s.leaseUntil
	return s.sandbox, true, nil
}

func (s *startupFailureStore) GetSandboxForUpdate(context.Context, int64, int64) (Sandbox, error) {
	return s.sandbox, nil
}

func (s *startupFailureStore) RenewSandboxResourceLease(_ context.Context, _, _ int64, token string, _ time.Duration) (bool, error) {
	if token != s.sandbox.resourceLeaseToken || token == "" {
		return false, nil
	}
	s.sandbox.resourceLeaseUntil = time.Now().Add(time.Minute)
	return true, nil
}

func (s *startupFailureStore) ReleaseSandboxResourceLease(_ context.Context, _, _ int64, token string) (bool, error) {
	if token != s.sandbox.resourceLeaseToken || token == "" {
		return false, nil
	}
	s.sandbox.resourceLeaseToken = ""
	s.sandbox.resourceLeaseUntil = time.Time{}
	return true, nil
}

func (s *startupFailureStore) UpdateSandboxPhaseStatus(_ context.Context, _, _ int64, phase, status int16) (Sandbox, error) {
	s.sandbox.Phase, s.sandbox.Status = phase, status
	if s.sandbox.PreparationOutcome == 0 && (status == SandboxStatusFailed || phase == SandboxPhaseReady || phase == SandboxPhaseFullyReady) {
		if status == SandboxStatusFailed {
			s.sandbox.PreparationOutcome = SandboxPreparationFailed
		} else {
			s.sandbox.PreparationOutcome = SandboxPreparationSucceeded
		}
		s.sandbox.PreparationFinishedAt = time.Now()
	}
	return s.sandbox, nil
}

func TestStartupFailureCleansOwnedPartialResourcesBeforeFailureWriteback(t *testing.T) {
	svc, base, orchestrator, request := platformSelftestFixture(t)
	createErr := errors.New("partial resource creation failed")
	orchestrator.stop = createErr
	svc.cfg.ExecTimeoutSeconds = 1
	svc.bus = &sandboxCreationBus{}
	var snapshot contracts.SandboxCompositionSnapshot
	if err := json.Unmarshal(base.sandbox.CompositionSnapshot, &snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot = request.CompositionSnapshot
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	base.sandbox.CompositionSnapshot = raw
	base.sandbox.CompositionDigest = snapshot.Digest
	base.sandbox.Phase, base.sandbox.Status = SandboxPhaseAllocating, SandboxStatusCreating
	store := &startupFailureStore{platformSelftestStore: base, leaseUntil: time.Now().Add(time.Minute)}
	svc.store = store

	err = svc.startSandbox(context.Background(), base.sandbox.TenantID, base.sandbox.ID)
	if !errors.Is(err, createErr) {
		t.Fatalf("startup error=%v, want creation error", err)
	}
	if !orchestrator.cleaned {
		t.Fatal("partial resources were not cleaned before failure writeback")
	}
	if store.sandbox.Status != SandboxStatusFailed || store.sandbox.resourceLeaseToken != "" {
		t.Fatalf("failure writeback status=%d lease=%q", store.sandbox.Status, store.sandbox.resourceLeaseToken)
	}
	if store.sandbox.PreparationOutcome != SandboxPreparationFailed || store.sandbox.PreparationFinishedAt.IsZero() {
		t.Fatalf("startup failure result was not stored on the sandbox: %+v", store.sandbox)
	}
}

func TestStartupFailureDoesNotCleanResourcesAfterLeaseOwnershipChanges(t *testing.T) {
	svc, base, orchestrator, _ := platformSelftestFixture(t)
	svc.cfg.ExecTimeoutSeconds = 1
	store := &startupFailureStore{platformSelftestStore: base, leaseUntil: time.Now().Add(time.Minute)}
	store.sandbox.Phase, store.sandbox.Status = SandboxPhaseAllocating, SandboxStatusCreating
	store.sandbox.resourceLeaseToken = "other-worker"
	store.sandbox.resourceLeaseUntil = time.Now().Add(time.Minute)
	svc.store = store
	err := svc.cleanupStartupResources(context.Background(), Sandbox{ID: store.sandbox.ID, TenantID: store.sandbox.TenantID, Phase: SandboxPhaseAllocating, Status: SandboxStatusCreating, resourceLeaseToken: "startup-lease", resourceLeaseUntil: time.Now().Add(time.Minute)})
	if err != nil || orchestrator.cleaned {
		t.Fatalf("stale startup cleanup changed resources: err=%v cleaned=%v", err, orchestrator.cleaned)
	}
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
			sealTestComposition(t, &snapshot)
			var err error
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
	subjects   []string
	order      *[]string
}

func (bus *recycleIdentityBus) Publish(_ context.Context, subject string, payload any) error {
	if subject != contracts.SubjectSandboxRecycled && subject != contracts.SubjectSandboxImageRevoked && subject != contracts.SubjectSandboxSessionsRevoked {
		return errors.New("unexpected sandbox lifecycle event subject")
	}
	bus.subjects = append(bus.subjects, subject)
	if bus.order != nil {
		*bus.order = append(*bus.order, "publish:"+subject)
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

func (tx *recycleOutboxDeliveryTx) MarkSandboxLifecycleOutboxPublished(context.Context, int64, int64, string) (SandboxLifecycleOutbox, error) {
	tx.published++
	return SandboxLifecycleOutbox{}, nil
}

func (tx *recycleOutboxDeliveryTx) MarkSandboxLifecycleOutboxFailed(context.Context, int64, int64, string, string) (SandboxLifecycleOutbox, error) {
	tx.failed++
	return SandboxLifecycleOutbox{}, nil
}

type recycleOutboxDeliveryStore struct {
	Store
	tx *recycleOutboxDeliveryTx
}

func (store recycleOutboxDeliveryStore) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, store.tx)
}

func TestLifecycleOutboxWireRetainsLifecycleScope(t *testing.T) {
	for _, eventType := range []string{SandboxLifecycleEventImageRevoked, SandboxLifecycleEventRecycled} {
		for _, publishFailure := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", eventType, publishFailure), func(t *testing.T) {
				scope := "experiment:course:instance:3:run:4"
				item := SandboxLifecycleOutbox{ID: 5, TenantID: 1, SandboxID: 2,
					SourceRef: "experiment:course:instance:3", ScopeRef: scope, EventType: eventType, Reason: "image_security_revoked", OccurredAt: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
				tx := &recycleOutboxDeliveryTx{}
				bus := &recycleIdentityBus{}
				if publishFailure {
					bus.publishErr = errors.New("broker unavailable")
				}
				svc := &Service{store: recycleOutboxDeliveryStore{tx: tx}, bus: bus}
				err := svc.publishSandboxLifecycleOutboxItem(context.Background(), item)
				if (err != nil) != publishFailure {
					t.Fatalf("delivery error=%v wantFailure=%v", err, publishFailure)
				}
				var wire map[string]any
				if err := json.Unmarshal(bus.wire, &wire); err != nil {
					t.Fatal(err)
				}
				wantSubject := contracts.SubjectSandboxImageRevoked
				if eventType == SandboxLifecycleEventRecycled {
					wantSubject = contracts.SubjectSandboxRecycled
				}
				if wire["event_id"] != fmt.Sprint(item.ID) || wire["scope_ref"] != scope || wire["source_ref"] != item.SourceRef || wire["sandbox_id"] != float64(item.SandboxID) || len(bus.subjects) != 1 || bus.subjects[0] != wantSubject {
					t.Fatalf("recycle identity changed before publication: %s", bus.wire)
				}
				if eventType == SandboxLifecycleEventImageRevoked && wire["revoked_at"] == nil || eventType == SandboxLifecycleEventRecycled && wire["recycled_at"] == nil {
					t.Fatalf("event timestamp did not match event type: %s", bus.wire)
				}
				if publishFailure && (tx.published != 0 || tx.failed != 1) || !publishFailure && (tx.published != 1 || tx.failed != 0) {
					t.Fatalf("incorrect delivery state: published=%d failed=%d", tx.published, tx.failed)
				}
			})
		}
	}
}

type outboxErrorBatch struct {
	Store
	TxStore
	t                       *testing.T
	items                   []SandboxLifecycleOutbox
	claimErr                error
	publishErr              map[int64]error
	markErr                 map[int64]error
	published, failed, sent []int64
}

func (b *outboxErrorBatch) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, b)
}

func (b *outboxErrorBatch) ClaimPendingSandboxLifecycleOutbox(_ context.Context, _ int32, _ int32, _, _ time.Time) ([]SandboxLifecycleOutbox, error) {
	return b.items, b.claimErr
}

func (b *outboxErrorBatch) checkLease(tenantID, id int64, token string) {
	b.t.Helper()
	item := b.items[id-1]
	if tenantID != item.TenantID || token != item.LeaseToken {
		b.t.Fatalf("outbox identity changed: tenant=%d id=%d lease=%q", tenantID, id, token)
	}
}

func (b *outboxErrorBatch) MarkSandboxLifecycleOutboxPublished(_ context.Context, tenantID, id int64, token string) (SandboxLifecycleOutbox, error) {
	b.checkLease(tenantID, id, token)
	b.published = append(b.published, id)
	return SandboxLifecycleOutbox{}, b.markErr[id]
}

func (b *outboxErrorBatch) MarkSandboxLifecycleOutboxFailed(_ context.Context, tenantID, id int64, reason, token string) (SandboxLifecycleOutbox, error) {
	b.checkLease(tenantID, id, token)
	if cause := b.publishErr[id]; cause == nil || reason != cause.Error() {
		b.t.Fatalf("wrong persisted failure for id %d: %q", id, reason)
	}
	b.failed = append(b.failed, id)
	return SandboxLifecycleOutbox{}, b.markErr[id]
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
	expected := contracts.SandboxRecycledEvent{EventID: fmt.Sprint(item.ID), TenantID: item.TenantID, TraceID: item.TraceID, SandboxID: item.SandboxID, SourceRef: item.SourceRef, ScopeRef: item.ScopeRef, Reason: item.Reason, RecycledAt: item.OccurredAt}
	if item.EventType != SandboxLifecycleEventRecycled || event != expected || subject != contracts.SubjectSandboxRecycled || logging.TraceFromContext(ctx) != item.TraceID {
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
				b.items = append(b.items, SandboxLifecycleOutbox{ID: id, TenantID: id + 10, TraceID: fmt.Sprint("outbox-", id), LeaseToken: fmt.Sprint("lease-", id), SandboxID: id + 20, SourceRef: fmt.Sprint("source:", id), ScopeRef: fmt.Sprint("scope:", id), Reason: "expired", EventType: SandboxLifecycleEventRecycled, OccurredAt: at})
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

			svc := &Service{store: b, bus: outboxErrorBus{batch: b}, cfg: config.SandboxConfig{LifecycleOutboxBatchSize: 3, LifecycleOutboxStaleMs: 1000, LifecycleOutboxMaxAttempts: 5}}
			err := svc.RunSandboxLifecycleOutboxOnce(context.Background())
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

func (s *scopeRecycleStore) GetSandboxForUpdate(_ context.Context, tenantID, sandboxID int64) (Sandbox, error) {
	for _, sb := range s.initial {
		if sb.TenantID == tenantID && sb.ID == sandboxID {
			return sb, nil
		}
	}
	return Sandbox{}, apperr.ErrSandboxNotFound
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

func (s *scopeRecycleStore) ClaimSandboxRecycle(_ context.Context, _, id int64, _ int16, _ time.Duration, _ bool) (Sandbox, bool, error) {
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
				Name: platformk8s.SandboxBackendRoleBindingName, Namespace: "sbx-1", UID: "binding-1", Labels: map[string]string{"app.kubernetes.io/part-of": "chaimir", "chaimir.io/managed-by": "chaimir-backend", "chaimir.io/namespace": "sbx-1"},
				RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: platformk8s.SandboxBackendClusterRoleName},
				Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Namespace: platformk8s.SandboxBackendServiceAccountNamespace, Name: platformk8s.SandboxBackendServiceAccountName}},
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

type snapshotPersistenceTx struct {
	TxStore
	sandbox   Sandbox
	updateErr error
}

func (tx *snapshotPersistenceTx) UpdateSandboxSnapshot(_ context.Context, _, _ int64, _ string, ref string, domains []string, createdAt, expireAt time.Time) (Sandbox, error) {
	if tx.updateErr != nil {
		return Sandbox{}, tx.updateErr
	}
	tx.sandbox.SnapshotRef, tx.sandbox.SnapshotDomains = ref, slices.Clone(domains)
	tx.sandbox.SnapshotCreatedAt, tx.sandbox.SnapshotExpireAt = createdAt, expireAt
	return tx.sandbox, nil
}

func (tx *snapshotPersistenceTx) GetSandboxForUpdate(context.Context, int64, int64) (Sandbox, error) {
	return tx.sandbox, nil
}

type snapshotPersistenceStore struct {
	Store
	tx        *snapshotPersistenceTx
	commitErr error
}

func (store *snapshotPersistenceStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	before := store.tx.sandbox
	if err := fn(ctx, store.tx); err != nil {
		store.tx.sandbox = before
		return err
	}
	return store.commitErr
}

type snapshotCompensationOrchestrator struct {
	Orchestrator
	calls  int
	result SnapshotResult
	err    error
}

func (o *snapshotCompensationOrchestrator) CompensateSandboxSnapshot(_ context.Context, _ CreateSandboxPlan, result SnapshotResult) error {
	o.calls++
	o.result = result
	return o.err
}

func TestSandboxSnapshotRegistrationCompensatesOnlyDefiniteRollback(t *testing.T) {
	rootErr := errors.New("snapshot registration rejected")
	cases := []struct {
		name      string
		updateErr error
		commitErr error
		wantCalls int
		wantCause error
	}{
		{name: "update rollback", updateErr: rootErr, wantCalls: 1, wantCause: rootErr},
		{name: "commit outcome unknown", commitErr: errors.Join(storeerr.ErrCommitOutcomeUnknown, rootErr), wantCalls: 0, wantCause: storeerr.ErrCommitOutcomeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := &snapshotPersistenceTx{sandbox: Sandbox{ID: 4, TenantID: 5, resourceLeaseToken: "lease", resourceLeaseUntil: time.Now().Add(time.Minute)}}
			tx.updateErr = tc.updateErr
			store := &snapshotPersistenceStore{tx: tx, commitErr: tc.commitErr}
			orchestrator := &snapshotCompensationOrchestrator{}
			svc := &Service{store: store, orchestrator: orchestrator, cfg: config.SandboxConfig{ReadyTimeoutSeconds: 1}}
			result := SnapshotResult{
				Ref:     "sandbox-4/snapshot-4-attempt",
				Domains: []string{"workspace"},
				Created: []CreatedSnapshot{{Domain: "workspace", Name: "snapshot-4-attempt-workspace", UID: "snapshot-uid", ResourceVersion: "7"}},
			}
			_, err := svc.persistSandboxSnapshot(context.Background(), Sandbox{ID: 4, TenantID: 5, resourceLeaseToken: "lease", SnapshotExpireAt: time.Now().Add(time.Minute)}, CreateSandboxPlan{}, result)
			if !errors.Is(err, tc.wantCause) || orchestrator.calls != tc.wantCalls {
				t.Fatalf("registration err=%v compensation calls=%d, want cause=%v calls=%d", err, orchestrator.calls, tc.wantCause, tc.wantCalls)
			}
		})
	}
}

type recycleResourceOrchestrator struct {
	Orchestrator
	calls []string
	errs  map[string]error
}

func (o *recycleResourceOrchestrator) PrepareWorkspaceArchive(context.Context, CreateSandboxPlan) error {
	o.calls = append(o.calls, "archive")
	return o.errs["archive"]
}
func (o *recycleResourceOrchestrator) StopSandboxCompute(context.Context, Sandbox) error {
	o.calls = append(o.calls, "stop")
	return o.errs["stop"]
}
func (o *recycleResourceOrchestrator) CreateSnapshot(context.Context, CreateSandboxPlan, time.Duration) (SnapshotResult, error) {
	o.calls = append(o.calls, "snapshot")
	return SnapshotResult{}, o.errs["snapshot"]
}
func (o *recycleResourceOrchestrator) StopComputeKeepSnapshot(context.Context, Sandbox) error {
	o.calls = append(o.calls, "keep")
	return o.errs["keep"]
}
func (o *recycleResourceOrchestrator) DestroySandboxResources(context.Context, Sandbox) error {
	o.calls = append(o.calls, "destroy")
	return o.errs["destroy"]
}

func TestRecycleResourceFailuresStopBeforeLaterExternalSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  map[string]error
		want []string
	}{
		{name: "archive", err: map[string]error{"archive": errors.New("archive failed")}, want: []string{"archive"}},
		{name: "stop", err: map[string]error{"stop": errors.New("stop failed")}, want: []string{"stop"}},
		{name: "snapshot", err: map[string]error{"snapshot": errors.New("snapshot failed")}, want: []string{"stop", "snapshot"}},
		{name: "final cleanup", err: map[string]error{"keep": errors.New("cleanup failed")}, want: []string{"stop", "keep"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, tx, _ := terminalRecheckFixture(t)
			o := &recycleResourceOrchestrator{errs: tc.err}
			svc.orchestrator = o
			sb := tx.sandbox
			sb.Status, sb.Phase, sb.resourceLeaseToken = SandboxStatusRecycling, SandboxPhaseFullyReady, "lease"
			sb.SnapshotEnabled = tc.name == "snapshot"
			sb.SnapshotExpireAt = time.Now().Add(time.Hour)
			if tc.name == "final cleanup" {
				sb.SnapshotRef = "sandbox-4/snapshot-4-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			}
			if err := svc.recycleResources(context.Background(), sb, tc.name == "archive"); err == nil {
				t.Fatal("resource failure was lost")
			}
			if !slices.Equal(o.calls, tc.want) {
				t.Fatalf("external side effects=%v, want=%v", o.calls, tc.want)
			}
		})
	}
}

type recycleRetryTx struct {
	*terminalRecheckTx
	store *recycleRetryStore
}

func (tx *recycleRetryTx) ClaimSandboxRecycle(_ context.Context, tenantID, sandboxID int64, expectedStatus int16, _ time.Duration, revoked bool) (Sandbox, bool, error) {
	if tx.store.current.TenantID != tenantID || tx.store.current.ID != sandboxID || tx.store.current.Status != expectedStatus || tx.store.current.resourceLeaseToken != "" {
		return Sandbox{}, false, nil
	}
	tx.store.claims++
	tx.store.current.Status = SandboxStatusRecycling
	tx.store.current.imageSecurityRevoked = tx.store.current.imageSecurityRevoked || revoked
	tx.store.current.resourceLeaseToken = fmt.Sprintf("recycle-lease-%d", tx.store.claims)
	tx.store.current.resourceLeaseUntil = time.Now().Add(time.Minute)
	return tx.store.current, true, nil
}

func (tx *recycleRetryTx) RenewSandboxResourceLease(_ context.Context, tenantID, sandboxID int64, token string, _ time.Duration) (bool, error) {
	if tx.store.current.TenantID != tenantID || tx.store.current.ID != sandboxID || tx.store.current.resourceLeaseToken != token {
		return false, nil
	}
	tx.store.current.resourceLeaseUntil = time.Now().Add(time.Minute)
	return true, nil
}

func (tx *recycleRetryTx) GetSandboxForUpdate(_ context.Context, tenantID, sandboxID int64) (Sandbox, error) {
	if tx.store.current.TenantID != tenantID || tx.store.current.ID != sandboxID {
		return Sandbox{}, apperr.ErrSandboxNotFound
	}
	return tx.store.current, nil
}

func (tx *recycleRetryTx) GetSandboxImageRevocationOutbox(_ context.Context, tenantID, sandboxID int64) (SandboxLifecycleOutbox, error) {
	for _, item := range slices.Backward(tx.store.outboxItems) {

		if item.TenantID == tenantID && item.SandboxID == sandboxID && item.EventType == SandboxLifecycleEventImageRevoked {
			return item, nil
		}
	}
	return SandboxLifecycleOutbox{}, apperr.ErrSandboxRecycleFailed
}

func (tx *recycleRetryTx) ReleaseSandboxResourceLease(_ context.Context, tenantID, sandboxID int64, token string) (bool, error) {
	if tx.store.current.TenantID != tenantID || tx.store.current.ID != sandboxID || tx.store.current.resourceLeaseToken != token {
		return false, nil
	}
	tx.store.current.resourceLeaseToken = ""
	tx.store.current.resourceLeaseUntil = time.Time{}
	return true, nil
}

func (tx *recycleRetryTx) CompleteSandboxRecycle(_ context.Context, tenantID, sandboxID int64, token string) (bool, error) {
	if tx.store.current.TenantID != tenantID || tx.store.current.ID != sandboxID || tx.store.current.resourceLeaseToken != token {
		return false, nil
	}
	if tx.store.completeFailures > 0 {
		tx.store.completeFailures--
		return false, tx.store.completeErr
	}
	tx.store.current.Status = SandboxStatusDestroyed
	if tx.store.current.imageSecurityRevoked && (tx.store.current.SnapshotRef == "" || !tx.store.current.SnapshotExpireAt.After(time.Now())) {
		tx.store.current.SnapshotRef = ""
		tx.store.current.SnapshotDomains = nil
		tx.store.current.SnapshotCreatedAt = time.Time{}
		tx.store.current.SnapshotExpireAt = time.Time{}
	}
	tx.store.current.resourceLeaseToken = ""
	tx.store.current.resourceLeaseUntil = time.Time{}
	return true, nil
}

func (tx *recycleRetryTx) CreateSandboxLifecycleOutbox(_ context.Context, id int64, sb Sandbox, eventType, reason, traceID string, occurredAt time.Time) (SandboxLifecycleOutbox, error) {
	tx.store.outbox++
	item := SandboxLifecycleOutbox{ID: id, TenantID: sb.TenantID, SandboxID: sb.ID, SourceRef: sb.SourceRef, ScopeRef: sb.ScopeRef, Reason: reason, TraceID: traceID, EventType: eventType, OccurredAt: occurredAt, Status: LifecycleOutboxStatusPending}
	tx.store.outboxItems = append(tx.store.outboxItems, item)
	return item, nil
}

type recycleRetryStore struct {
	*terminalRecheckStore
	current              Sandbox
	claims               int
	completeFailures     int
	completeErr          error
	outbox               int
	outboxItems          []SandboxLifecycleOutbox
	publishedOutbox      int
	revocationCandidates []Sandbox
}

func (tx *recycleRetryTx) ListImageRevocationCandidates(_ context.Context, _ []string, afterID int64, limit int32) ([]Sandbox, error) {
	var candidates []Sandbox
	for _, candidate := range tx.store.revocationCandidates {
		if candidate.ID > afterID && len(candidates) < int(limit) {
			candidates = append(candidates, candidate)
		}
	}
	return candidates, nil
}

func TestImageRevocationIgnoresStillAdmittedCandidate(t *testing.T) {
	svc, baseTx, _ := terminalRecheckFixture(t)
	current := baseTx.sandbox
	current.Status = SandboxStatusRunning
	baseStore := svc.store.(terminalRecheckStore)
	store := &recycleRetryStore{terminalRecheckStore: &baseStore, current: current,
		revocationCandidates: []Sandbox{current}}
	orchestrator := &recycleRetryOrchestrator{}
	svc.store, svc.orchestrator = store, orchestrator
	svc.cfg.ExecTimeoutSeconds = 1
	if _, revoked := imageSecurityDisposition(svc.cfg, current); revoked {
		t.Fatal("fixture must be admitted before the candidate scan")
	}
	handled, err := svc.reconcileRevokedImageSandboxes(context.Background(), 10)
	if err != nil || len(handled) != 0 {
		t.Fatalf("still admitted candidate was handled as revoked: handled=%v err=%v", handled, err)
	}
	if err := svc.recycleOne(context.Background(), current, "image_security_revoked"); err != nil {
		t.Fatal(err)
	}
	if store.claims != 0 || len(orchestrator.calls) != 0 || store.current.Status != SandboxStatusRunning {
		t.Fatalf("still admitted sandbox entered recycle: claims=%d calls=%v status=%d",
			store.claims, orchestrator.calls, store.current.Status)
	}
}

func (s *recycleRetryStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	return fn(ctx, &recycleRetryTx{terminalRecheckTx: s.tx, store: s})
}

func (s *recycleRetryStore) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, &recycleRetryTx{terminalRecheckTx: s.tx, store: s})
}

func (tx *recycleRetryTx) ClaimSandboxLifecycleOutboxByID(_ context.Context, tenantID, id int64, maxAttempts int32, staleBefore, leaseUntil time.Time) (SandboxLifecycleOutbox, bool, error) {
	for i, item := range tx.store.outboxItems {
		claimable := item.Status == LifecycleOutboxStatusPending || item.Status == LifecycleOutboxStatusFailed ||
			(item.Status == LifecycleOutboxStatusPublishing && !item.LeaseUntil.After(staleBefore))
		if item.TenantID == tenantID && item.ID == id && claimable && item.RetryCount < maxAttempts {
			item.Status, item.LeaseToken, item.LeaseUntil = LifecycleOutboxStatusPublishing, fmt.Sprintf("lease-%d", id), leaseUntil
			item.RetryCount++
			tx.store.outboxItems[i] = item
			return item, true, nil
		}
	}
	return SandboxLifecycleOutbox{}, false, nil
}

func TestImageRevocationWaitsForExistingOutboxPublisher(t *testing.T) {
	svc, baseTx, _ := terminalRecheckFixture(t)
	current := baseTx.sandbox
	current.Status = SandboxStatusRecycling
	current.imageSecurityRevoked = true
	baseStore := svc.store.(terminalRecheckStore)
	store := &recycleRetryStore{terminalRecheckStore: &baseStore, current: current}
	store.outboxItems = append(store.outboxItems, SandboxLifecycleOutbox{
		ID: 9, TenantID: current.TenantID, SandboxID: current.ID, EventType: SandboxLifecycleEventImageRevoked,
		Status: LifecycleOutboxStatusPublishing, RetryCount: 1, LeaseToken: "other-publisher", LeaseUntil: time.Now().Add(time.Minute),
	})
	orchestrator := &recycleRetryOrchestrator{}
	bus := &recycleIdentityBus{}
	svc.store, svc.orchestrator, svc.bus, svc.audit = store, orchestrator, bus, sandboxCreationAudit{}
	svc.cfg.ReadyTimeoutSeconds, svc.cfg.ExecTimeoutSeconds = 1, 1
	svc.cfg.LifecycleOutboxStaleMs, svc.cfg.LifecycleOutboxMaxAttempts = 1000, 3
	svc.cfg.PlatformImageAttestations = nil

	if err := svc.recycleOne(context.Background(), current, "image_security_revoked"); err != nil {
		t.Fatalf("concurrent recycle result=%v", err)
	}
	if store.claims != 0 || len(orchestrator.calls) != 0 || len(bus.subjects) != 0 {
		t.Fatalf("recycle competed with active event publisher: claims=%d cleanup=%v publishes=%v", store.claims, orchestrator.calls, bus.subjects)
	}
}

func (tx *recycleRetryTx) MarkSandboxLifecycleOutboxPublished(_ context.Context, tenantID, id int64, token string) (SandboxLifecycleOutbox, error) {
	for i, item := range tx.store.outboxItems {
		if item.TenantID == tenantID && item.ID == id && item.LeaseToken == token {
			item.Status = LifecycleOutboxStatusPublished
			tx.store.outboxItems[i] = item
			tx.store.publishedOutbox++
			return item, nil
		}
	}
	return SandboxLifecycleOutbox{}, apperr.ErrSandboxRecycleFailed
}

type recycleRetryOrchestrator struct {
	Orchestrator
	calls      []string
	namespaces []string
	order      *[]string
	destroyErr error
}

func (o *recycleRetryOrchestrator) StopSandboxCompute(_ context.Context, sb Sandbox) error {
	o.calls = append(o.calls, "stop")
	o.namespaces = append(o.namespaces, sb.Namespace)
	return nil
}

func (o *recycleRetryOrchestrator) DestroySandboxResources(_ context.Context, sb Sandbox) error {
	o.calls = append(o.calls, "destroy")
	o.namespaces = append(o.namespaces, sb.Namespace)
	if o.order != nil {
		*o.order = append(*o.order, "destroy")
	}
	return o.destroyErr
}

func (o *recycleRetryOrchestrator) StopComputeKeepSnapshot(_ context.Context, sb Sandbox) error {
	o.calls = append(o.calls, "keep")
	o.namespaces = append(o.namespaces, sb.Namespace)
	if o.order != nil {
		*o.order = append(*o.order, "keep")
	}
	return nil
}

func TestRecycleRetriesAfterTerminalTransactionFailureWithSameOwnedResources(t *testing.T) {
	svc, tx, _ := terminalRecheckFixture(t)
	store := &recycleRetryStore{
		terminalRecheckStore: func() *terminalRecheckStore {
			base := svc.store.(terminalRecheckStore)
			return &base
		}(),
		current:          tx.sandbox,
		completeFailures: 1,
		completeErr:      errors.New("terminal transaction rolled back"),
	}
	store.current.Status = SandboxStatusRecycling
	store.current.Phase = SandboxPhaseAllocating
	orchestrator := &recycleRetryOrchestrator{}
	svc.store, svc.orchestrator, svc.cfg.ReadyTimeoutSeconds, svc.cfg.ExecTimeoutSeconds = store, orchestrator, 1, 1
	svc.audit, svc.bus = sandboxCreationAudit{}, &sandboxCreationBus{}
	first := store.current
	if err := svc.recycleOne(context.Background(), first, "retryable"); err == nil || !errors.Is(err, store.completeErr) {
		t.Fatalf("first recycle error=%v, want terminal failure", err)
	}
	if store.current.Status != SandboxStatusRecycling || store.current.resourceLeaseToken != "" {
		t.Fatalf("failed terminal write changed lifecycle: status=%d lease=%q", store.current.Status, store.current.resourceLeaseToken)
	}
	if store.claims != 1 || !slices.Equal(orchestrator.calls, []string{"stop", "destroy"}) {
		t.Fatalf("first cleanup claims=%d calls=%v", store.claims, orchestrator.calls)
	}
	if err := svc.recycleOne(context.Background(), store.current, "retryable"); err != nil {
		t.Fatalf("retry recycle failed: %v", err)
	}
	if store.current.Status != SandboxStatusDestroyed || store.current.resourceLeaseToken != "" {
		t.Fatalf("successful retry lifecycle: status=%d lease=%q", store.current.Status, store.current.resourceLeaseToken)
	}
	if store.claims != 2 || !slices.Equal(orchestrator.calls, []string{"stop", "destroy", "stop", "destroy"}) || !slices.Equal(orchestrator.namespaces, []string{"sandbox-4", "sandbox-4", "sandbox-4", "sandbox-4"}) {
		t.Fatalf("retry touched unexpected resources: claims=%d calls=%v namespaces=%v", store.claims, orchestrator.calls, orchestrator.namespaces)
	}
	if store.outbox != 1 {
		t.Fatalf("terminal outbox mismatch: outbox=%d", store.outbox)
	}
}

func TestImageSecurityRevocationStopsComputeAndRetainsOnlyExistingLiveSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name         string
		snapshot     bool
		wantCalls    []string
		wantSnapshot bool
	}{
		{name: "retain an existing snapshot through its original expiry", snapshot: true, wantCalls: []string{"keep"}, wantSnapshot: true},
		{name: "delete namespace when no live snapshot exists", wantCalls: []string{"destroy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, baseTx, _ := terminalRecheckFixture(t)
			current := baseTx.sandbox
			current.Status = SandboxStatusRunning
			if tc.snapshot {
				current.SnapshotRef = "sandbox-4/snapshot-4-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				current.SnapshotDomains = []string{"workspace"}
				current.SnapshotCreatedAt = time.Now().Add(-time.Minute)
				current.SnapshotExpireAt = time.Now().Add(time.Hour)
			}
			baseStore := svc.store.(terminalRecheckStore)
			store := &recycleRetryStore{terminalRecheckStore: &baseStore, current: current}
			orchestrator := &recycleRetryOrchestrator{}
			svc.store, svc.orchestrator = store, orchestrator
			var order []string
			orchestrator.order = &order
			svc.audit, svc.bus = sandboxCreationAudit{}, &recycleIdentityBus{order: &order}
			svc.cfg.RecycleBatchSize, svc.cfg.ReadyIdleTimeoutSeconds, svc.cfg.ReadyTimeoutSeconds = 1, 1, 1
			svc.cfg.ExecTimeoutSeconds = 1
			svc.cfg.LifecycleOutboxStaleMs, svc.cfg.LifecycleOutboxMaxAttempts = 1000, 3
			svc.cfg.PlatformImageAttestations = nil

			if err := svc.recycleOne(context.Background(), current, "scheduled"); err != nil {
				t.Fatalf("security revoke recycle: %v", err)
			}
			if len(order) < 2 || order[0] != "publish:"+contracts.SubjectSandboxImageRevoked || order[len(order)-1] != tc.wantCalls[0] {
				t.Fatalf("security event was not published before resource cleanup: %v", order)
			}
			if !slices.Equal(orchestrator.calls, tc.wantCalls) || !slices.Equal(orchestrator.namespaces, []string{current.Namespace}) {
				t.Fatalf("revocation side effects=%v namespaces=%v, want %v in %q", orchestrator.calls, orchestrator.namespaces, tc.wantCalls, current.Namespace)
			}
			if store.current.Status != SandboxStatusDestroyed || !store.current.imageSecurityRevoked || store.outbox != 2 || store.publishedOutbox != 1 {
				t.Fatalf("revocation lifecycle status=%d revoked=%t outbox=%d published=%d", store.current.Status, store.current.imageSecurityRevoked, store.outbox, store.publishedOutbox)
			}
			if got := store.current.SnapshotRef != ""; got != tc.wantSnapshot {
				t.Fatalf("snapshot retained=%t, want %t", got, tc.wantSnapshot)
			}
			if tc.wantSnapshot && (!store.current.SnapshotExpireAt.After(time.Now()) || !slices.Equal(store.current.SnapshotDomains, []string{"workspace"})) {
				t.Fatalf("existing snapshot retention was changed: ref=%q domains=%v expires=%v", store.current.SnapshotRef, store.current.SnapshotDomains, store.current.SnapshotExpireAt)
			}
			if !tc.wantSnapshot && (!store.current.SnapshotExpireAt.IsZero() || len(store.current.SnapshotDomains) != 0) {
				t.Fatalf("unusable snapshot metadata retained: domains=%v expires=%v", store.current.SnapshotDomains, store.current.SnapshotExpireAt)
			}
			if _, err := svc.prepareSandboxResume(context.Background(), store.current); !errors.Is(err, apperr.ErrSandboxImageAttestationInvalid) {
				t.Fatalf("revoked sandbox resume error=%v", err)
			}
		})
	}
}

func TestImageRevocationEventSurvivesNamespaceCleanupFailure(t *testing.T) {
	svc, baseTx, _ := terminalRecheckFixture(t)
	current := baseTx.sandbox
	current.Status = SandboxStatusRunning
	baseStore := svc.store.(terminalRecheckStore)
	store := &recycleRetryStore{terminalRecheckStore: &baseStore, current: current}
	cleanupFailure := errors.New("namespace cleanup failed")
	var order []string
	orchestrator := &recycleRetryOrchestrator{order: &order, destroyErr: cleanupFailure}
	bus := &recycleIdentityBus{order: &order}
	svc.store, svc.orchestrator, svc.bus, svc.audit = store, orchestrator, bus, sandboxCreationAudit{}
	svc.cfg.ReadyTimeoutSeconds, svc.cfg.ExecTimeoutSeconds = 1, 1
	svc.cfg.LifecycleOutboxStaleMs, svc.cfg.LifecycleOutboxMaxAttempts = 1000, 3
	svc.cfg.PlatformImageAttestations = nil
	if err := svc.recycleOne(context.Background(), current, "scheduled"); err == nil || !errors.Is(err, cleanupFailure) {
		t.Fatalf("namespace cleanup result=%v, want cleanup failure", err)
	}
	if len(store.outboxItems) != 1 || store.outboxItems[0].EventType != SandboxLifecycleEventImageRevoked || store.publishedOutbox != 1 {
		t.Fatalf("revocation event not retained and published independently: items=%+v published=%d", store.outboxItems, store.publishedOutbox)
	}
	if len(order) < 2 || order[0] != "publish:"+contracts.SubjectSandboxImageRevoked || order[len(order)-1] != "destroy" {
		t.Fatalf("revocation delivery and cleanup order=%v", order)
	}
}

func TestRecycleSavedSkipsOnlyFinalArchiveOnRetry(t *testing.T) {
	ready := Sandbox{Phase: SandboxPhaseReady, Status: SandboxStatusRecycling, recycleSaved: true}
	if shouldPersistBeforeRecycle(ready) {
		t.Fatal("recycle_saved did not suppress repeated final archive")
	}
	ready.recycleSaved = false
	if !shouldPersistBeforeRecycle(ready) {
		t.Fatal("missing recycle_saved skipped required final archive")
	}
}

func TestSandboxReadinessPollBackoffResetsWhenLifecycleProgresses(t *testing.T) {
	base := time.Second
	for _, tc := range []struct {
		name      string
		current   time.Duration
		progress  bool
		wantDelay time.Duration
	}{
		{name: "state changed", current: 4 * time.Second, progress: true, wantDelay: time.Second},
		{name: "first unchanged observation", current: time.Second, wantDelay: 2 * time.Second},
		{name: "grows to cap", current: 4 * time.Second, wantDelay: 5 * time.Second},
		{name: "stays at cap", current: 5 * time.Second, wantDelay: 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextSandboxReadinessPollInterval(base, tc.current, tc.progress); got != tc.wantDelay {
				t.Fatalf("nextSandboxReadinessPollInterval()=%s, want %s", got, tc.wantDelay)
			}
		})
	}
}

type lifecycleReadStore struct {
	lock func(int64) (contracts.SandboxLifecycle, error)
	Store
	TxStore
	read func() (contracts.SandboxLifecycle, error)
}

func (s lifecycleReadStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if tenantID != 5 {
		return errors.New("unexpected tenant")
	}
	return fn(ctx, s)
}

func (tx lifecycleReadStore) GetSandboxLifecycle(_ context.Context, tenantID, sandboxID int64) (contracts.SandboxLifecycle, error) {
	if tenantID != 5 || sandboxID != 17 {
		return contracts.SandboxLifecycle{}, errors.New("unexpected scope")
	}
	return tx.read()
}

func (s lifecycleReadStore) JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if tenantID != 5 {
		return errors.New("wrong tenant")
	}
	return fn(ctx, s)
}
func (s lifecycleReadStore) LockSandboxLifecycle(_ context.Context, tenantID, id int64, source, scope string) (contracts.SandboxLifecycle, error) {
	if tenantID != 5 || source != "experiment:2026:instance:21" || scope != source+":scope:21" {
		return contracts.SandboxLifecycle{}, errors.New("wrong scope")
	}
	return s.lock(id)
}
func TestConfirmSandboxesDestroyed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int16
		failure error
		want    bool
	}{
		{"all destroyed", SandboxStatusDestroyed, nil, true}, {"snapshot resumed", SandboxStatusCreating, nil, false}, {"scope mismatch", 0, apperr.ErrSandboxOwnershipInvalid, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []int64
			svc := Service{store: lifecycleReadStore{lock: func(id int64) (contracts.SandboxLifecycle, error) {
				order = append(order, id)
				if id == 17 {
					return contracts.SandboxLifecycle{Status: SandboxStatusDestroyed}, nil
				}
				return contracts.SandboxLifecycle{Status: tc.status}, tc.failure
			}}}
			ids := []int64{81, 17, 17}
			ok, err := svc.ConfirmSandboxesDestroyed(t.Context(), 5, "experiment:2026:instance:21", "experiment:2026:instance:21:scope:21", ids)
			if ok != tc.want || !errors.Is(err, tc.failure) || !slices.Equal(order, []int64{17, 81}) || !slices.Equal(ids, []int64{81, 17, 17}) {
				t.Fatalf("destroyed=%v error=%v order=%v source=%v", ok, err, order, ids)
			}
		})
	}
}

func TestWaitSandboxReadyUsesCommittedLifecycle(t *testing.T) {
	ready := contracts.SandboxLifecycle{Status: contracts.SandboxStatusReady, Phase: contracts.SandboxPhaseReady}
	initializing := contracts.SandboxLifecycle{Status: contracts.SandboxStatusRunning, Phase: contracts.SandboxPhaseInitializing}
	initialized := contracts.SandboxLifecycle{Status: contracts.SandboxStatusRunning, Phase: contracts.SandboxPhaseFullyReady}
	for _, tc := range []struct {
		name     string
		states   []contracts.SandboxLifecycle
		firstErr error
		failure  bool
	}{
		{"no initialization", []contracts.SandboxLifecycle{ready}, nil, false},
		{"initialization", []contracts.SandboxLifecycle{initializing, initialized}, nil, false},
		{"transient deadline", []contracts.SandboxLifecycle{{}, ready}, context.DeadlineExceeded, false},
		{"read failure", []contracts.SandboxLifecycle{{}}, apperr.ErrSandboxNotFound, true},
		{"failed", []contracts.SandboxLifecycle{{Status: contracts.SandboxStatusFailed}}, nil, true},
		{"recycling", []contracts.SandboxLifecycle{{Phase: contracts.SandboxPhaseReady, Status: contracts.SandboxStatusRecycling}}, nil, true},
		{"destroyed", []contracts.SandboxLifecycle{{Status: contracts.SandboxStatusDestroyed}}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			svc := Service{store: lifecycleReadStore{read: func() (contracts.SandboxLifecycle, error) {
				if calls >= len(tc.states) {
					t.Fatal("unexpected poll")
				}
				state := tc.states[calls]
				calls++
				if calls == 1 {
					return state, tc.firstErr
				}
				return state, nil
			}}}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := svc.WaitSandboxReady(ctx, 5, 17, time.Millisecond)
			if (err != nil) != tc.failure || calls != len(tc.states) || (tc.failure && tc.firstErr != nil && !errors.Is(err, tc.firstErr)) {
				t.Fatalf("polls=%d error=%v", calls, err)
			}
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	calls := 0
	svc := Service{store: lifecycleReadStore{read: func() (contracts.SandboxLifecycle, error) {
		calls++
		if calls == 1 {
			return initializing, nil
		}
		cancel()
		return ready, nil
	}}}
	err := svc.WaitSandboxReady(ctx, 5, 17, time.Millisecond)
	want := fmt.Sprintf("last_status=%d last_phase=%d", initializing.Status, initializing.Phase)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), want) {
		t.Fatalf("late Ready overrode cancellation: %v", err)
	}
	deadline, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	calls = 0
	err = svc.WaitSandboxReady(deadline, 5, 17, time.Second)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), want) {
		t.Fatalf("lost final observation: %v", err)
	}
}
