package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/workload"
	pkgcrypto "chaimir/pkg/crypto"
	"chaimir/pkg/logging"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

func TestRuntimeProbeDefaultsAndTarget(t *testing.T) {
	cfg := config.SandboxConfig{ProbeDefaultPeriodSeconds: 3, ProbeDefaultFailureThreshold: 5}
	component := workload.ComponentSpec{
		Name:           "runtime",
		Ports:          []workload.PortSpec{{Name: "rpc", ContainerPort: 8545, ServicePort: 8545, Protocol: "TCP"}},
		ReadinessProbe: workload.ProbeSpec{Type: " TCP ", Port: " rpc ", PeriodSeconds: 2},
	}
	for _, invalid := range [][]string{nil, {"command", "bad\narg"}} {
		component.PrepullCommand = invalid
		if err := validateRuntimeContainerSpec(&component, cfg, true); !errors.Is(err, apperr.ErrSandboxAdapterSpecInvalid) {
			t.Fatalf("accepted missing or malformed main image check: %v", err)
		}
	}
	component.PrepullCommand = []string{"runtime", "--version"}
	if err := validateRuntimeContainerSpec(&component, cfg, true); err != nil {
		t.Fatal(err)
	}
	if got := component.ReadinessProbe; got.Type != "tcp" || got.Port != "rpc" || got.PeriodSeconds != 2 || got.FailureThreshold != 5 {
		t.Fatalf("unexpected normalized probe: %+v", got)
	}
	component.ReadinessProbe.Port = "missing"
	if err := validateRuntimeContainerSpec(&component, cfg, true); !errors.Is(err, apperr.ErrSandboxProbeSpecInvalid) {
		t.Fatalf("undeclared readiness port: got %v", err)
	}
}

type selftestPlanStore struct {
	Store
	TxStore
	runtime         Runtime
	image           RuntimeImage
	verification    RuntimeVerification
	verificationErr error
	started         bool
	finishErr       error
	status          int16
	runtimeStatus   int16
	detail          []byte
}

func (s *selftestPlanStore) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s)
}

func (s *selftestPlanStore) GetRuntimeByIDForUpdate(context.Context, int64) (Runtime, error) {
	return s.runtime, nil
}

func (s *selftestPlanStore) ListRuntimeImages(context.Context, int64) ([]RuntimeImage, error) {
	return []RuntimeImage{s.image}, nil
}

func (s *selftestPlanStore) GetRuntimeImageByID(context.Context, int64, int64) (RuntimeImage, error) {
	return s.image, nil
}

func (s *selftestPlanStore) GetRuntimeImageByIDForUpdate(context.Context, int64, int64) (RuntimeImage, error) {
	return s.image, nil
}

func (s *selftestPlanStore) StartRuntimeSelftest(_ context.Context, proof RuntimeVerification, _ []byte) (RuntimeVerification, error) {
	s.started = true
	return proof, nil
}

func testFrozenWorkspace(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := testWorkspace(t).freeze()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func testWorkspace(t *testing.T) WorkspaceSpec {
	t.Helper()
	w, err := newWorkspaceSpec(testEnvironmentConfig())
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func testPrivateJudge(cfg config.SandboxConfig) contracts.SandboxPrivateSidecarSpec {
	image, _ := cfg.AttestedImage("base/judge-min")
	readOnly, mountWorkspace := true, false
	return contracts.SandboxPrivateSidecarSpec{Name: "grader", ImageURL: image, Command: []string{"sleep", "3600"}, PrepullCommand: []string{"tar", "--help"}, ReadOnlyRootFilesystem: &readOnly, MountWorkspace: &mountWorkspace, MountDomains: []string{VolumeDomainJudgePrivate}, Labels: map[string]string{studentAccessLabel: "false", "chaimir.io/sensitivity": "judge-private"}}
}

func TestZeroChainCompositionUsesOnlyWorkspaceImage(t *testing.T) {
	_, store := networkCompositionFixture(t)
	cfg := testEnvironmentConfig()
	cfg.PlatformImageAttestations = cfg.PlatformImageAttestations[:1]
	snapshot, err := CompilePlatformSandboxComposition(context.Background(), networkCompositionStore{store}, cfg,
		contracts.SandboxCompositionSpec{ID: "workspace-only", AccessProfile: contracts.SandboxAccessExperiment}, nil)
	if err != nil {
		t.Fatal(err)
	}
	image := cfg.PlatformImageAttestations[0].ImageURL
	if len(snapshot.ImageClosure) != 3 {
		t.Fatalf("workspace must retain the three isolated role probes: %v", snapshot.ImageClosure)
	}
	for _, component := range snapshot.ImageClosure {
		if component.ImageURL != image {
			t.Fatalf("zero-chain workspace has unnecessary image dependencies: %v", snapshot.ImageClosure)
		}
	}
	w, err := workspaceFromSnapshot(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if w.Archive.ImageURL != image || studentAccessibleContainer(w.Archive) || shouldMountWorkspace(w.Archive) {
		t.Fatalf("private archive must reuse the admitted image without student/workspace access: %+v", w.Archive)
	}
}

func TestJudgeRuntimeBindingFollowsFrozenEndpoint(t *testing.T) {
	svc, store := networkCompositionFixture(t)
	cfg := svc.cfg
	store.runtime.AdapterSpec.RuntimeContainer.Ports = []workload.PortSpec{{Name: "rpc", ContainerPort: 8545, ServicePort: 9000, Protocol: "TCP"}}
	spec := contracts.SandboxCompositionSpec{ID: "judge", AccessProfile: contracts.SandboxAccessJudgePrivate, Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: store.runtime.Code, ImageVersion: store.image.Version}}}
	judge := testPrivateJudge(cfg)
	judge.RuntimeBinding = &contracts.SandboxRuntimeBinding{RuntimeInstance: "chain", TargetEndpoint: "rpc", Protocol: "HTTP", ConfigBinding: "env:RPC_URL"}
	compile := func() (contracts.SandboxCompositionSnapshot, error) {
		return CompilePlatformSandboxComposition(t.Context(), networkCompositionStore{store}, cfg, spec, []contracts.SandboxPrivateSidecarSpec{judge})
	}
	snapshot, err := compile()
	if err != nil {
		t.Fatal(err)
	}
	plan, err := svc.planForSnapshot(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.PrivateSidecars[0].Env) != 0 || !slices.Contains(plan.PrivateSidecars[0].Env, workload.EnvVarSpec{Name: "RPC_URL", Value: "http://runtime-chain-sandbox:9000"}) {
		t.Fatalf("bad binding: %+v", plan.PrivateSidecars)
	}
	policies := (&K8sOrchestrator{}).allowSandboxPodLinkPolicies(plan)
	if len(policies) != 2 || policies[0].Spec.Ingress[0].Ports[0].Port.IntVal != 8545 || policies[1].Spec.Egress[0].Ports[0].Port.IntVal != 8545 || plan.PrivateLinks[0].From != "workspace" || plan.PrivateLinks[0].To != "chain-sandbox" {
		t.Fatalf("bad policies: %+v", policies)
	}
	spec.AccessProfile = contracts.SandboxAccessExperiment
	if _, err := compile(); err == nil {
		t.Fatal("student workspace acquired private link")
	}
	spec.AccessProfile = contracts.SandboxAccessJudgePrivate
	judge.RuntimeBinding.TargetEndpoint = "missing"
	if _, err := compile(); err == nil {
		t.Fatal("missing endpoint accepted")
	}
	judge.RuntimeBinding.TargetEndpoint = "rpc"
	judge.Env = []contracts.SandboxEnvVarSpec{{Name: "RPC_URL", Value: "fixed"}}
	if _, err := compile(); err == nil {
		t.Fatal("fixed URL overridden")
	}
}

func TestStandaloneJudgeCompositionMaterializesWorkspace(t *testing.T) {
	svc, store := networkCompositionFixture(t)
	cfg := testEnvironmentConfig()
	snapshot, err := CompilePlatformSandboxComposition(context.Background(), networkCompositionStore{store}, cfg, contracts.SandboxCompositionSpec{ID: "standalone", AccessProfile: contracts.SandboxAccessJudgePrivate}, []contracts.SandboxPrivateSidecarSpec{testPrivateJudge(cfg)})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := contracts.CanonicalSnapshotDigest(snapshot)
	if err != nil || digest != snapshot.Digest || len(snapshot.Runtimes) != 0 || len(snapshot.ImageClosure) == 0 {
		t.Fatalf("invalid standalone snapshot: digest=%s err=%v", digest, err)
	}
	plan, err := svc.planForSnapshot(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DefaultReqCPU, cfg.DefaultCPU, cfg.DefaultReqMemory, cfg.DefaultMemory = "100m", "1", "64Mi", "1Gi"
	pods, err := (&K8sOrchestrator{cfg: cfg}).podsForPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(pods) != 1 || pods[0].Name != "workspace" {
		t.Fatalf("unexpected Pods: %v", pods)
	}
	pod := pods[0]
	claims := []string{}
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			claims = append(claims, v.PersistentVolumeClaim.ClaimName)
		}
	}
	if !slices.Contains(claims, VolumeDomainWorkspace) {
		t.Fatalf("workspace PVC missing: %v", claims)
	}
	access := map[string]bool{}
	for _, c := range pod.Spec.Containers {
		for _, m := range c.VolumeMounts {
			if m.MountPath == "/judge-private" {
				access[c.Name] = !m.ReadOnly
			}
		}
	}
	if len(access) != 2 || !access["private-archive"] {
		t.Fatalf("invalid private volume writers: %v", access)
	}
	if writable, ok := access["grader"]; !ok || writable {
		t.Fatalf("grader access: %v", access)
	}
}

func testEnvironmentConfig() config.SandboxConfig {
	cfg := config.SandboxConfig{ImageRegistry: "registry.example"}
	for i, repo := range []string{"tool/workspace", "base/judge-min"} {
		digest := "sha256:" + strings.Repeat([]string{"c", "d"}[i], 64)
		cfg.PlatformImageAttestations = append(cfg.PlatformImageAttestations, config.PlatformImageAttestation{ImageURL: cfg.ImageRegistry + "/" + repo + "@" + digest, Digest: digest, CosignVerified: true, TrivyStatus: "passed"})
	}
	return cfg
}

func runtimeSelftestConfig(imageURL string) config.SandboxConfig {
	return config.SandboxConfig{
		ImageRegistry: "registry.example", SelftestTimeoutSeconds: 1, SelftestRecycleTimeoutSeconds: 1, ReadyTimeoutSeconds: 1,
		PlatformImageAttestations: append([]config.PlatformImageAttestation{{ImageURL: imageURL, Digest: strings.SplitN(imageURL, "@", 2)[1], CosignVerified: true, TrivyStatus: "passed"}}, testEnvironmentConfig().PlatformImageAttestations...),
	}
}

type catalogSelftestStore struct {
	*selftestPlanStore
	listed      Runtime
	listedProof RuntimeVerification
}

func (s catalogSelftestStore) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s)
}

func (s catalogSelftestStore) ListRuntimeSelftestCandidates(context.Context) ([]RuntimeVerification, error) {
	return []RuntimeVerification{s.listedProof}, nil
}

func TestRuntimeCatalogRechecksClaimBeforeCreatingResources(t *testing.T) {
	for _, tc := range []struct {
		name, detail string
		claim        bool
	}{
		{"queued", `{"result":"queued"}`, true},
		{"other-replica", `{"result":"running","attempt_id":"other","retry_after_unix":4102444800}`, false},
		{"expired", `{"result":"running","attempt_id":"lost","retry_after_unix":1}`, true},
		{"manual", `{"result":"running","attempt_id":"manual"}`, false},
		{"failed", `{"result":"failed"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, base, _ := terminalRecheckFixture(t)
			svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
			listed := base.runtime
			listed.Status, listed.SelftestStatus = RuntimeStatusOnboarding, RuntimeSelftestPending
			listedProof := RuntimeVerification{RuntimeID: listed.ID, ImageID: base.image.ID, ExecutionDigest: listed.ExecutionDigest, SelftestStatus: RuntimeSelftestPending, SelftestDetail: []byte(`{"result":"queued"}`)}
			locked := listed
			lockedProof := listedProof
			lockedProof.SelftestDetail = []byte(tc.detail)
			stop := errors.New("persistence boundary")
			baseStore := &selftestPlanStore{runtime: locked, image: base.image, verification: lockedProof, finishErr: stop}
			store := catalogSelftestStore{selftestPlanStore: baseStore, listed: listed, listedProof: listedProof}
			orchestrator := &selftestPlanOrchestrator{stop: errors.New("provision boundary")}
			svc.store, svc.orchestrator = store, orchestrator
			err := svc.ReconcileRuntimeCatalogOnce(context.Background())
			if store.started != tc.claim || (orchestrator.plan.Sandbox.ID != 0) != tc.claim || (tc.claim && !errors.Is(err, stop)) || (!tc.claim && err != nil) {
				t.Fatalf("claim=%v started=%v sandbox=%d err=%v", tc.claim, store.started, orchestrator.plan.Sandbox.ID, err)
			}
		})
	}
}

func TestRuntimeCatalogRecoversExpiredRetests(t *testing.T) {
	now := time.Unix(100, 0)
	for _, status := range []int16{RuntimeSelftestPending, RuntimeSelftestPassed, RuntimeSelftestFailed} {
		proof := RuntimeVerification{SelftestStatus: status, SelftestDetail: []byte(`{"result":"running","retry_after_unix":99}`)}
		if !catalogSelftestDue(proof, now) {
			t.Fatalf("expired attempt with previous status %d was lost", status)
		}
		proof.SelftestDetail = []byte(`{"result":"running","retry_after_unix":101}`)
		if catalogSelftestDue(proof, now) {
			t.Fatalf("live attempt with status %d was reclaimed", status)
		}
		proof.SelftestDetail = []byte(`{"result":"queued"}`)
		if catalogSelftestDue(proof, now) != (status == RuntimeSelftestPending) {
			t.Fatalf("finished result %d was queued again", status)
		}
	}
}

func TestGetRuntimeSelftestReadsVerificationRecord(t *testing.T) {
	svc, base, _ := terminalRecheckFixture(t)
	base.image.SelftestStatus = RuntimeSelftestPassed
	proof := RuntimeVerification{
		RuntimeID: base.runtime.ID, ImageID: base.image.ID, ExecutionDigest: base.runtime.ExecutionDigest,
		SelftestStatus: RuntimeSelftestFailed,
		SelftestDetail: json.RawMessage(`{"result":"failed","stage":"capability","reason":"probe rejected","trace_id":"trace-1"}`),
	}
	svc.store = &selftestPlanStore{runtime: base.runtime, image: base.image, verification: proof}
	got, err := svc.GetRuntimeSelftest(context.Background(), base.runtime.ID, base.image.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SelftestStatus != RuntimeSelftestFailed || got.ExecutionDigest != proof.ExecutionDigest || got.Detail.Stage != "capability" || got.Detail.TraceID != "trace-1" {
		t.Fatalf("selftest response did not use the exact verification record: %+v", got)
	}
}

func TestGetRuntimeSelftestTreatsMissingCurrentProofAsPending(t *testing.T) {
	svc, base, _ := terminalRecheckFixture(t)
	svc.store = &selftestPlanStore{runtime: base.runtime, image: base.image, verificationErr: pgx.ErrNoRows}
	got, err := svc.GetRuntimeSelftest(context.Background(), base.runtime.ID, base.image.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SelftestStatus != RuntimeSelftestPending || got.ExecutionDigest != base.runtime.ExecutionDigest {
		t.Fatalf("missing current proof was not reported as pending: %+v", got)
	}
}

func TestRuntimeSelftestRechecksCurrentImageAdmission(t *testing.T) {
	for _, scenario := range []string{"duplicate-image", "missing-runtime-proof", "missing-workspace-proof", "signed-short-digest", "unsigned-runtime", "failed-runtime-scan", "revoked-infra", "revoked-init", "inline-pod-container", "all-admitted"} {
		t.Run(scenario, func(t *testing.T) {
			svc, base, _ := terminalRecheckFixture(t)
			svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
			other := "registry.example/infra@sha256:" + strings.Repeat("b", 64)
			component := workload.ComponentSpec{Name: "extra", ImageURL: other}
			wantErr := error(apperr.ErrSandboxImageAttestationInvalid)
			switch scenario {
			case "duplicate-image":
				base.runtime.AdapterSpec.RuntimeContainer.ImageURL = base.image.ImageURL
				wantErr = apperr.ErrSandboxAdapterSpecInvalid
			case "missing-runtime-proof":
				svc.cfg.PlatformImageAttestations = nil
			case "missing-workspace-proof":
				svc.cfg.PlatformImageAttestations = svc.cfg.PlatformImageAttestations[:1]
			case "signed-short-digest":
				base.image.ImageURL = "registry.example/runtime@sha256:abc"
				svc.cfg.PlatformImageAttestations[0].ImageURL = base.image.ImageURL
				svc.cfg.PlatformImageAttestations[0].Digest = "sha256:abc"
			case "unsigned-runtime":
				svc.cfg.PlatformImageAttestations[0].CosignVerified = false
			case "failed-runtime-scan":
				svc.cfg.PlatformImageAttestations[0].TrivyStatus = "failed"
			case "revoked-infra":
				base.runtime.AdapterSpec.InfraSidecars = append(base.runtime.AdapterSpec.InfraSidecars, component)
				wantErr = apperr.ErrSandboxSidecarImageInvalid
			case "revoked-init":
				base.runtime.AdapterSpec.Pods[0].InitContainers = []workload.ComponentSpec{component}
				wantErr = apperr.ErrSandboxSidecarImageInvalid
			case "inline-pod-container":
				base.runtime.AdapterSpec.Pods[0].Containers = append(base.runtime.AdapterSpec.Pods[0].Containers, component)
				wantErr = apperr.ErrSandboxPodTopologyInvalid
			}
			finishErr := errors.New("selftest persistence boundary")
			store := &selftestPlanStore{runtime: base.runtime, image: base.image, finishErr: finishErr}
			orchestrator := &selftestPlanOrchestrator{stop: errors.New("resource preparation boundary")}
			svc.store, svc.orchestrator = store, orchestrator
			_, err := svc.RunRuntimeSelftest(context.Background(), base.runtime.ID, base.image.ID)
			if scenario == "all-admitted" {
				if !errors.Is(err, finishErr) || !store.started || orchestrator.plan.Sandbox.ID == 0 || !orchestrator.cleaned {
					t.Fatalf("admitted runtime did not reach resource preparation: err=%v started=%v plan=%+v cleaned=%v", err, store.started, orchestrator.plan, orchestrator.cleaned)
				}
				return
			}
			if !errors.Is(err, wantErr) || store.started || orchestrator.plan.Sandbox.ID != 0 || orchestrator.cleaned {
				t.Fatalf("revoked image reached selftest: err=%v want=%v started=%v sandbox=%d cleaned=%v", err, wantErr, store.started, orchestrator.plan.Sandbox.ID, orchestrator.cleaned)
			}
		})
	}
}

func (s *selftestPlanStore) GetRuntimeByID(context.Context, int64) (Runtime, error) {
	return s.runtime, nil
}

func (s *selftestPlanStore) GetRuntimeVerification(context.Context, int64, int64, string) (RuntimeVerification, error) {
	if s.verificationErr != nil {
		return RuntimeVerification{}, s.verificationErr
	}
	if s.verification.RuntimeID != 0 {
		return s.verification, nil
	}
	return RuntimeVerification{RuntimeID: s.runtime.ID, ImageID: s.image.ID, ExecutionDigest: s.runtime.ExecutionDigest, SelftestStatus: s.image.SelftestStatus, SelftestDetail: json.RawMessage(`{}`)}, nil
}

func (s *selftestPlanStore) FinishRuntimeSelftest(_ context.Context, proof RuntimeVerification, _ string, status int16, detail []byte) (RuntimeVerification, error) {
	s.status, s.detail = status, detail
	s.runtimeStatus = RuntimeStatusOnboarding
	if status == RuntimeSelftestPassed {
		s.runtimeStatus = RuntimeStatusAvailable
	}
	s.runtime.Status = s.runtimeStatus
	proof.SelftestStatus, proof.SelftestDetail = status, detail
	s.verification = proof
	return proof, s.finishErr
}

type selftestPlanOrchestrator struct {
	Orchestrator
	plan                   CreateSandboxPlan
	archives               []RuntimeInitArchive
	executedCommands       [][]string
	executedTargets        []string
	preflightErr           error
	stop                   error
	cleaned                bool
	cleanupErr             error
	failCommand            string
	transientCommand       string
	transientFailures      int
	waitForCleanupDeadline bool
	afterCreate            func()
}

func (*selftestPlanOrchestrator) CurrentPrepullTarget(context.Context) (PrepullTarget, error) {
	return testPrepullTarget(), nil
}

func (o *selftestPlanOrchestrator) CreateSandboxResources(_ context.Context, plan CreateSandboxPlan, archives []RuntimeInitArchive) error {
	o.plan, o.archives = plan, archives
	o.preflightErr = validateRuntimeIsolation(plan.Runtimes)
	if o.preflightErr != nil {
		return o.preflightErr
	}
	if o.afterCreate != nil {
		o.afterCreate()
	}
	return o.stop
}

func (o *selftestPlanOrchestrator) DestroySandboxResources(ctx context.Context, _ Sandbox) error {
	o.cleaned = true
	if o.waitForCleanupDeadline {
		<-ctx.Done()
		return nil
	}
	return errors.Join(o.cleanupErr, ctx.Err())
}

func (o *selftestPlanOrchestrator) Exec(_ context.Context, _, target string, command []string, _ []byte, _ bool) ([]byte, []byte, error) {
	o.executedCommands = append(o.executedCommands, slices.Clone(command))
	o.executedTargets = append(o.executedTargets, target)
	if command[0] == o.transientCommand && o.transientFailures > 0 {
		o.transientFailures--
		return nil, nil, errors.New("injected transient protocol readiness failure")
	}
	if command[0] == o.failCommand || (command[0] == "/usr/local/bin/chaimir-workspace" && len(command) > 1 && command[1] == o.failCommand) {
		return nil, nil, errors.New("injected execution failure")
	}
	return nil, nil, nil
}

func TestRuntimeSelftestUsesValidInstanceNames(t *testing.T) {
	instances := map[string]bool{}
	for _, code := range []string{"evm", strings.Repeat("a", 63), strings.Repeat("a", 63) + "b", strings.Repeat("a", 63) + "c"} {
		t.Run(code, func(t *testing.T) {
			if !codePattern.MatchString(code) {
				t.Fatal("fixture code is outside the registration contract")
			}
			svc, base, _ := terminalRecheckFixture(t)
			base.runtime.Code = code
			finishErr := errors.New("selftest persistence boundary")
			store := &selftestPlanStore{runtime: base.runtime, image: base.image, finishErr: finishErr}
			orchestrator := &selftestPlanOrchestrator{stop: errors.New("resource boundary")}
			svc.store, svc.orchestrator = store, orchestrator
			svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
			if _, err := svc.RunRuntimeSelftest(context.Background(), base.runtime.ID, base.image.ID); !errors.Is(err, finishErr) {
				t.Fatal(err)
			}
			if orchestrator.preflightErr != nil {
				t.Fatalf("registered runtime cannot pass selftest resource preflight: %v", orchestrator.preflightErr)
			}
			if len(orchestrator.plan.Runtimes) != 1 {
				t.Fatal("selftest requires its declared runtime")
			}
			selected := orchestrator.plan.Runtimes[0]
			if selected.Runtime.Code != code {
				t.Error("selftest lost its runtime identity or workspace instance")
			}
			if instances[selected.InstanceCode] {
				t.Error("different runtime codes share a selftest instance name")
			}
			instances[selected.InstanceCode] = true
			if !orchestrator.cleaned || store.status != RuntimeSelftestFailed {
				t.Error("injected preparation failure did not clean up and report failure")
			}
			var detail runtimeSelftestStoredDetail
			if err := json.Unmarshal(store.detail, &detail); err != nil || detail.Stage != "prepare" {
				t.Fatalf("preparation failure detail=%s err=%v", store.detail, err)
			}
		})
	}
}

func TestRuntimeSelftestRejectsInlinePodSecretsBeforeResources(t *testing.T) {
	svc, base, _ := terminalRecheckFixture(t)
	base.runtime.AdapterSpec.Pods[0].Containers[1].SecretEnv = []workload.SecretEnvVarSpec{{Name: "KEY", SecretName: "private", SecretKey: "key"}}
	store := &selftestPlanStore{runtime: base.runtime, image: base.image}
	orchestrator := &selftestPlanOrchestrator{}
	svc.store, svc.orchestrator = store, orchestrator
	svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
	_, err := svc.RunRuntimeSelftest(t.Context(), base.runtime.ID, base.image.ID)
	if !errors.Is(err, apperr.ErrSandboxPodTopologyInvalid) || store.started || orchestrator.plan.Sandbox.ID != 0 || orchestrator.cleaned {
		t.Fatalf("inline container reached selftest: err=%v started=%v", err, store.started)
	}
}

func TestRuntimeSelftestRejectsMissingProtocolBeforeResources(t *testing.T) {
	svc, base, _ := terminalRecheckFixture(t)
	base.runtime.AdapterLevel = RuntimeAdapterLevelHosted
	base.runtime.AdapterSpec.ProtocolSelftest = nil
	finishErr := errors.New("selftest persistence boundary")
	store := &selftestPlanStore{runtime: base.runtime, image: base.image, finishErr: finishErr}
	orchestrator := &selftestPlanOrchestrator{}
	svc.store, svc.orchestrator = store, orchestrator
	svc.cfg = runtimeSelftestConfig(base.image.ImageURL)

	if _, err := svc.RunRuntimeSelftest(context.Background(), base.runtime.ID, base.image.ID); !errors.Is(err, finishErr) {
		t.Fatal(err)
	}
	var detail runtimeSelftestStoredDetail
	if err := json.Unmarshal(store.detail, &detail); err != nil {
		t.Fatal(err)
	}
	if orchestrator.plan.Sandbox.ID != 0 || orchestrator.cleaned || len(orchestrator.executedCommands) != 0 ||
		store.status != RuntimeSelftestFailed || detail.Stage != "prepare" {
		t.Fatalf("L1 runtime without protocol evidence crossed the resource boundary: plan=%+v cleaned=%v commands=%v status=%d detail=%s",
			orchestrator.plan, orchestrator.cleaned, orchestrator.executedCommands, store.status, store.detail)
	}
}

func TestRuntimeSelftestPreparesPlatformInitAssets(t *testing.T) {
	svc, base, _ := terminalRecheckFixture(t)
	plan, _ := runtimeAssetPlan(t)
	data := initArchiveTar(t)
	adapter := plan.Runtimes[0].Runtime.AdapterSpec
	adapter.WorkspaceDir = base.runtime.AdapterSpec.WorkspaceDir
	adapter.InfraSidecars = append(adapter.InfraSidecars, base.runtime.AdapterSpec.InfraSidecars...)
	adapter.Pods = append(adapter.Pods, base.runtime.AdapterSpec.Pods...)
	for i := range adapter.InfraSidecars {
		adapter.InfraSidecars[i].ImageURL = base.image.ImageURL
	}
	for i := range adapter.Pods {
		for j := range adapter.Pods[i].InitContainers {
			adapter.Pods[i].InitContainers[j].ImageURL = base.image.ImageURL
		}
	}
	adapter.InitAssets[0].SourceRef = "s3://attach/0/sandbox/runtime-assets/genesis.tar"
	adapter.InitAssets[0].ExpectedSHA256 = pkgcrypto.SHA256Hex(data)
	base.runtime.AdapterSpec = adapter
	finishErr := errors.New("selftest persistence boundary")
	store := &selftestPlanStore{runtime: base.runtime, image: base.image, finishErr: finishErr}
	orchestrator := &selftestPlanOrchestrator{stop: errors.New("resource creation boundary")}
	objects := &initArchiveStorage{data: data}
	svc.store, svc.orchestrator, svc.objectStorage = store, orchestrator, objects
	svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
	svc.cfg.InitArchiveMaxBytes, svc.cfg.InitArchiveMaxFiles, svc.cfg.InitArchiveMaxUnpackedBytes = 1<<20, 10, 1<<20
	if _, err := svc.RunRuntimeSelftest(context.Background(), base.runtime.ID, base.image.ID); !errors.Is(err, finishErr) {
		t.Fatal(err)
	}
	if objects.reads != 1 || len(orchestrator.archives) != 1 || orchestrator.preflightErr != nil {
		t.Fatalf("platform runtime asset did not reach resource preparation: reads=%d archives=%v err=%v", objects.reads, orchestrator.archives, orchestrator.preflightErr)
	}
	archive := orchestrator.archives[0]
	if orchestrator.plan.Sandbox.TenantID != 0 || archive.RuntimeInstance != orchestrator.plan.Runtimes[0].InstanceCode || archive.TargetDomain != VolumeDomainRuntimeState || len(archive.Tarball) == 0 || !orchestrator.cleaned {
		t.Fatal("selftest lost asset ownership, destination or cleanup")
	}
}

func TestRuntimeSelftestWritesExecutionAndCleanupResult(t *testing.T) {
	for _, tt := range []struct {
		name        string
		failCommand string
		cleanupErr  error
		stage       string
	}{
		{name: "passed"},
		{name: "selected-image-delisted"},
		{name: "workspace-failure", failCommand: "prepare", stage: "workspace"},
		{name: "toolchain-failure", failCommand: "toolchain", stage: "toolchain"},
		{name: "cleanup-failure", cleanupErr: errors.New("cleanup failed"), stage: "recycle"},
		{name: "execution-and-cleanup-failure", failCommand: "toolchain", cleanupErr: errors.New("cleanup failed"), stage: "toolchain"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, base, _ := terminalRecheckFixture(t)
			adapter := &base.runtime.AdapterSpec
			adapter.RuntimeContainer.PrepullCommand = []string{"toolchain", "selftest"}
			finishErr := errors.New("selftest persistence boundary")
			store := &selftestPlanStore{runtime: base.runtime, image: base.image, finishErr: finishErr}
			orchestrator := &selftestPlanOrchestrator{cleanupErr: tt.cleanupErr, failCommand: tt.failCommand}
			if tt.name == "selected-image-delisted" {
				orchestrator.afterCreate = func() { store.image.Status = RuntimeImageStatusDisabled }
			}
			svc.store, svc.orchestrator = store, orchestrator
			svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
			ctx := logging.WithTrace(context.Background(), "selftest-trace")
			_, err := svc.RunRuntimeSelftest(ctx, base.runtime.ID, base.image.ID)
			if !errors.Is(err, finishErr) {
				t.Fatal(err)
			}
			if tt.cleanupErr != nil && !errors.Is(err, tt.cleanupErr) {
				t.Fatalf("persistence failure hid the cleanup failure: %v", err)
			}
			status, runtimeStatus, result := RuntimeSelftestPassed, RuntimeStatusAvailable, "passed"
			if tt.stage != "" {
				status, runtimeStatus, result = RuntimeSelftestFailed, RuntimeStatusOnboarding, "failed"
			}
			var detail runtimeSelftestStoredDetail
			if err := json.Unmarshal(store.detail, &detail); err != nil {
				t.Fatal(err)
			}
			if !orchestrator.cleaned || store.status != status || store.runtimeStatus != runtimeStatus || detail.Result != result || detail.Stage != tt.stage {
				t.Fatalf("unexpected selftest outcome: status=%d runtime=%d cleaned=%v detail=%s", store.status, store.runtimeStatus, orchestrator.cleaned, store.detail)
			}
			if tt.stage != "" && detail.TraceID != "selftest-trace" {
				t.Fatalf("selftest lost the request trace: %s", store.detail)
			}
		})
	}
}

func TestRuntimeSelftestRequiresAndExecutesHostedProtocolCheck(t *testing.T) {
	t.Run("missing command fails before resources", func(t *testing.T) {
		svc, base, _ := terminalRecheckFixture(t)
		base.runtime.AdapterLevel = RuntimeAdapterLevelHosted
		store := &selftestPlanStore{runtime: base.runtime, image: base.image}
		orchestrator := &selftestPlanOrchestrator{}
		svc.store, svc.orchestrator, svc.bus, svc.audit = store, orchestrator, &sandboxCreationBus{}, sandboxCreationAudit{}
		svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
		ctx := tenant.WithContext(logging.WithTrace(context.Background(), "selftest-trace"), tenant.Identity{IsPlatform: true, AccountID: 10})
		result, err := svc.RunRuntimeSelftest(ctx, base.runtime.ID, base.image.ID)
		if err != nil {
			t.Fatal(err)
		}
		var detail runtimeSelftestStoredDetail
		if decodeErr := json.Unmarshal(store.detail, &detail); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if result.SelftestStatus != RuntimeSelftestFailed || detail.Stage != "prepare" || orchestrator.plan.Sandbox.ID != 0 || orchestrator.cleaned {
			t.Fatalf("L1 without protocol check reached resources or passed: result=%+v detail=%+v sandbox=%d cleaned=%v", result, detail, orchestrator.plan.Sandbox.ID, orchestrator.cleaned)
		}
	})

	t.Run("read-only protocol command retries after pod readiness", func(t *testing.T) {
		svc, base, _ := terminalRecheckFixture(t)
		base.runtime.AdapterLevel = RuntimeAdapterLevelHosted
		base.runtime.AdapterSpec.ProtocolSelftest = []string{"probe-rpc"}
		base.runtime.AdapterSpec.RuntimeContainer.PrepullCommand = []string{"toolchain"}
		store := &selftestPlanStore{runtime: base.runtime, image: base.image}
		orchestrator := &selftestPlanOrchestrator{transientCommand: "probe-rpc", transientFailures: 2}
		svc.store, svc.orchestrator, svc.bus, svc.audit = store, orchestrator, &sandboxCreationBus{}, sandboxCreationAudit{}
		svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
		svc.cfg.ReadyTimeoutSeconds, svc.cfg.ReadyPollIntervalSeconds = 3, 1
		svc.cfg.SelftestTimeoutSeconds = 5
		ctx := tenant.WithContext(logging.WithTrace(context.Background(), "selftest-trace"), tenant.Identity{IsPlatform: true, AccountID: 10})
		result, err := svc.RunRuntimeSelftest(ctx, base.runtime.ID, base.image.ID)
		if err != nil || result.SelftestStatus != RuntimeSelftestPassed || !orchestrator.cleaned {
			t.Fatalf("hosted protocol selftest failed: result=%+v clean=%v err=%v", result, orchestrator.cleaned, err)
		}
		if len(orchestrator.executedCommands) < 3 {
			t.Fatalf("protocol check was not retried within the readiness window: %v", orchestrator.executedCommands)
		}
		wantTarget := runtimeExecTarget(orchestrator.plan.Runtimes[0].Runtime)
		for index := range 3 {
			if !slices.Equal(orchestrator.executedCommands[index], []string{"probe-rpc"}) || orchestrator.executedTargets[index] != wantTarget {
				t.Fatalf("protocol probe target/order changed at %d: target=%s command=%v", index, orchestrator.executedTargets[index], orchestrator.executedCommands[index])
			}
		}
	})
	t.Run("protocol failure blocks later stages and still recycles", func(t *testing.T) {
		svc, base, _ := terminalRecheckFixture(t)
		base.runtime.AdapterLevel = RuntimeAdapterLevelHosted
		base.runtime.AdapterSpec.ProtocolSelftest = []string{"probe-rpc"}
		base.runtime.AdapterSpec.RuntimeContainer.PrepullCommand = []string{"toolchain"}
		store := &selftestPlanStore{runtime: base.runtime, image: base.image}
		orchestrator := &selftestPlanOrchestrator{failCommand: "probe-rpc"}
		svc.store, svc.orchestrator, svc.bus, svc.audit = store, orchestrator, &sandboxCreationBus{}, sandboxCreationAudit{}
		svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
		ctx := tenant.WithContext(logging.WithTrace(context.Background(), "selftest-trace"), tenant.Identity{IsPlatform: true, AccountID: 10})
		result, err := svc.RunRuntimeSelftest(ctx, base.runtime.ID, base.image.ID)
		if err != nil || result.SelftestStatus != RuntimeSelftestFailed || !orchestrator.cleaned {
			t.Fatalf("protocol failure was not persisted and recycled: result=%+v cleaned=%v err=%v", result, orchestrator.cleaned, err)
		}
		var detail runtimeSelftestStoredDetail
		if decodeErr := json.Unmarshal(store.detail, &detail); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if detail.Stage != "protocol" || len(orchestrator.executedCommands) == 0 {
			t.Fatalf("protocol failure passed into later checks: detail=%+v commands=%v", detail, orchestrator.executedCommands)
		}
		for _, command := range orchestrator.executedCommands {
			if !slices.Equal(command, []string{"probe-rpc"}) {
				t.Fatalf("protocol failure reached a later check: %v", orchestrator.executedCommands)
			}
		}
	})
}

func TestRuntimeProtocolSelftestChangeInvalidatesApproval(t *testing.T) {
	previous := Runtime{Eco: "evm", AdapterLevel: RuntimeAdapterLevelHosted, Status: RuntimeStatusAvailable,
		AdapterSpec: AdapterSpec{ProtocolSelftest: []string{"probe-rpc-v1"}}}
	original, err := RuntimeExecutionDigest(previous.Eco, previous.AdapterLevel, previous.AdapterSpec, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"probe-rpc-v1", "probe-rpc-v2"} {
		t.Run(command, func(t *testing.T) {
			req := RuntimeRequest{Eco: previous.Eco, AdapterLevel: previous.AdapterLevel}
			spec := previous.AdapterSpec
			spec.ProtocolSelftest = []string{command}
			digest, err := RuntimeExecutionDigest(req.Eco, req.AdapterLevel, spec, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if (digest != original) != (command != "probe-rpc-v1") {
				t.Fatalf("protocol contract was not isolated: digest=%s original=%s", digest, original)
			}
		})
	}
}

func TestRuntimeProtocolSelftestContract(t *testing.T) {
	for _, test := range []struct {
		name    string
		runtime Runtime
		wantErr bool
	}{
		{name: "hosted command required", runtime: Runtime{AdapterLevel: RuntimeAdapterLevelHosted}, wantErr: true},
		{name: "hosted command accepted", runtime: Runtime{AdapterLevel: RuntimeAdapterLevelHosted, AdapterSpec: AdapterSpec{ProtocolSelftest: []string{"probe-rpc"}}}},
		{name: "standard has no second protocol path", runtime: Runtime{AdapterLevel: RuntimeAdapterLevelStandard, AdapterSpec: AdapterSpec{ProtocolSelftest: []string{"probe-rpc"}}}, wantErr: true},
		{name: "standard native contract remains independent", runtime: Runtime{AdapterLevel: RuntimeAdapterLevelStandard}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validateRuntimeProtocolSelftest(test.runtime); (err != nil) != test.wantErr {
				t.Fatalf("validateRuntimeProtocolSelftest() error=%v wantErr=%v", err, test.wantErr)
			}
		})
	}
}

func TestRuntimeSelftestChecksNativeSpecBeforeCreatingResources(t *testing.T) {
	for _, scenario := range []string{"unregistered", "missing-query", "missing-deploy", "valid", "catalog-valid", "query-only", "full-standard", "empty", "partial", "student-target", "unknown-target", "missing-timeout", "missing-tx-input"} {
		t.Run(scenario, func(t *testing.T) {
			svc, base, _ := terminalRecheckFixture(t)
			runtime := base.runtime
			runtime.AdapterLevel, runtime.PluginRef = RuntimeAdapterLevelPlugin, "test-capability"
			runtime.AdapterSpec.RuntimeContainer.PrepullCommand = []string{"toolchain"}
			runtime.AdapterSpec.Selftest = map[string]any{
				"query_target": "chain-id", "deploy_payload": map[string]any{"name": "example"},
				"tx_payload": map[string]any{"method": "example"},
			}
			pod := runtime.AdapterSpec.Pods[0].Name
			cmd := CapabilityCommandSpec{ExecTarget: pod + "/runtime", Command: []string{"helper"}, TimeoutSeconds: 1}
			switch scenario {
			case "query-only", "full-standard", "empty", "partial", "student-target", "unknown-target", "missing-timeout", "missing-tx-input":
				runtime.AdapterLevel, runtime.CapabilityImpl, runtime.PluginRef = RuntimeAdapterLevelStandard, BuiltinExecCapability, ""
				commands := CapabilityCommandSet{Query: cmd}
				switch scenario {
				case "empty":
					commands = CapabilityCommandSet{}
				case "partial":
					commands.Tx.ExecTarget = cmd.ExecTarget
				case "student-target":
					commands.Query.ExecTarget = pod + "/student"
				case "unknown-target":
					commands.Query.ExecTarget = pod + "/missing"
				case "missing-timeout":
					commands.Query.TimeoutSeconds = 0
				case "missing-tx-input":
					commands.Tx = cmd
					delete(runtime.AdapterSpec.Selftest, "tx_payload")
				case "full-standard":
					commands.Deploy, commands.Tx, commands.Reset = cmd, cmd, cmd
				}
				runtime.AdapterSpec.CapabilityCommands = commands
			}
			store := &selftestPlanStore{runtime: runtime, image: base.image}
			o := &selftestPlanOrchestrator{}
			capability := &runtimeSelftestCapability{}
			bus := &sandboxCreationBus{}
			svc.store, svc.orchestrator, svc.bus, svc.audit = store, o, bus, sandboxCreationAudit{}
			svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
			svc.cfg.ReadyPollIntervalSeconds, svc.cfg.ChainRPCTimeoutSeconds = 1, 1
			if scenario != "unregistered" {
				svc.capabilities = chainCapabilityRegistry{
					runtimeCapabilityKey(runtime.AdapterLevel, runtime.CapabilityImpl, runtime.PluginRef): func(Orchestrator) chainCapabilityHandler { return capability },
				}
			}
			switch scenario {
			case "missing-query":
				delete(runtime.AdapterSpec.Selftest, "query_target")
			case "missing-deploy":
				delete(runtime.AdapterSpec.Selftest, "deploy_payload")
			}
			ctx := tenant.WithContext(logging.WithTrace(context.Background(), "selftest-trace"), tenant.Identity{IsPlatform: true, AccountID: 10})
			var result RuntimeSelftestResponse
			var err error
			if scenario == "catalog-valid" {
				store.runtime.Status, store.runtime.SelftestStatus = RuntimeStatusOnboarding, RuntimeSelftestPending
				store.verification = RuntimeVerification{RuntimeID: store.runtime.ID, ImageID: store.image.ID, ExecutionDigest: store.runtime.ExecutionDigest, SelftestStatus: RuntimeSelftestPending, SelftestDetail: []byte(`{"result":"queued"}`)}
				svc.store = catalogSelftestStore{selftestPlanStore: store, listed: store.runtime, listedProof: store.verification}
				err = svc.ReconcileRuntimeCatalogOnce(logging.WithTrace(context.Background(), "catalog-trace"))
				result.SelftestStatus = store.status
			} else {
				result, err = svc.RunRuntimeSelftest(ctx, runtime.ID, base.image.ID)
			}
			if scenario == "valid" || scenario == "catalog-valid" || scenario == "full-standard" || scenario == "query-only" {
				want := []string{"query:chain-id", "deploy", "tx", "query:chain-id", "reset", "query:chain-id"}
				if scenario == "query-only" {
					want = []string{"query:chain-id"}
				}
				if err != nil || !o.cleaned || result.SelftestStatus != RuntimeSelftestPassed || !slices.Equal(capability.calls, want) {
					t.Fatalf("valid native selftest: result=%+v clean=%v calls=%v err=%v", result, o.cleaned, capability.calls, err)
				}
			} else {
				if o.plan.Sandbox.ID != 0 || o.cleaned || len(capability.calls) != 0 {
					t.Errorf("invalid native spec touched resources: sandbox=%d cleanup=%v capability=%v", o.plan.Sandbox.ID, o.cleaned, capability.calls)
				}
				if err != nil || result.SelftestStatus != RuntimeSelftestFailed || result.RuntimeStatus != RuntimeStatusOnboarding || result.Detail.Stage != "capability" || result.Detail.TraceID != "selftest-trace" {
					t.Errorf("did not return persisted failure: result=%+v err=%v", result, err)
				}
			}
			if !store.started || store.status != result.SelftestStatus || !slices.Equal(bus.subjects, []string{contracts.SubjectSandboxRuntimeSelftestCompleted}) {
				t.Fatalf("selftest lost attempt or completion: started=%v stored=%d subjects=%v", store.started, store.status, bus.subjects)
			}
		})
	}
}

type runtimeSelftestCapability struct{ resetCapability }

func (c *runtimeSelftestCapability) Deploy(context.Context, Sandbox, Runtime, map[string]any) (map[string]any, error) {
	c.calls = append(c.calls, "deploy")
	return nil, nil
}

func (c *runtimeSelftestCapability) SendTx(context.Context, Sandbox, Runtime, map[string]any) (map[string]any, error) {
	c.calls = append(c.calls, "tx")
	return nil, nil
}

func TestRuntimeSelftestHTTPResultRequiresWritebackAndPublish(t *testing.T) {
	for _, scenario := range []string{"completed-failure", "writeback-failure", "audit-failure", "publish-failure"} {
		t.Run(scenario, func(t *testing.T) {
			svc, base, _ := terminalRecheckFixture(t)
			base.runtime.AdapterLevel, base.runtime.PluginRef = RuntimeAdapterLevelPlugin, "unregistered"
			store := &selftestPlanStore{runtime: base.runtime, image: base.image}
			bus := &sandboxCreationBus{}
			audit := sandboxCreationAudit{}
			var logs bytes.Buffer
			switch scenario {
			case "writeback-failure":
				store.finishErr = errors.New("superseded attempt")
			case "audit-failure":
				audit.err = errors.New("audit unavailable")
			case "publish-failure":
				bus.err = fmt.Errorf("publish unavailable: %w", errors.Join(
					errors.New("token=fixture-credential"),
					errors.New(`retry: authorization='Bearer fixture quoted'`),
					errors.New("driver: postgres://user:fixture-token=hidden@localhost/db; password:\nfixture-next-line"),
					errors.New(`{"url":"https://example.test:443","password":"fixture-alpha@fixture-suffix"}`),
					errors.New(`{"password":"http://u:fixture-part","note":"X@host"}`),
					errors.New(`password='fixture-first'fixture-sibling'fixture spaced'`),
					errors.New(`dsn: postgres://user:fixture,punctuation;and'quote@localhost/db`),
					errors.New(`dsn: 'postgres://u,name:fixture-valid',token=fixture-embedded@localhost/db'`),
					errors.New(`url='https://example.test:443','token'='fixture-shell@fixture-neighbor/fixture-shell-path'`),
					errors.New(`url=https://example.test:443,token=fixture-bare@fixture-bare-tail/fixture-bare-path`),
					errors.New("stderr\x00 bytes=\xff"),
				))
				previous := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
				t.Cleanup(func() { slog.SetDefault(previous) })
			}
			svc.store, svc.bus, svc.audit = store, bus, audit
			svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
			router := gin.New()
			router.POST("/runtimes/:id/images/:img/selftest", (sandboxAPI{svc: svc}).runRuntimeSelftest)
			request := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/runtimes/%d/images/%d/selftest", base.runtime.ID, base.image.ID), nil)
			ctx := tenant.WithContext(logging.WithTrace(request.Context(), "selftest-trace"), tenant.Identity{IsPlatform: true, AccountID: 10})
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request.WithContext(ctx))
			var envelope struct {
				Code    string                   `json:"code"`
				Message string                   `json:"message"`
				Data    *RuntimeSelftestResponse `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if scenario != "completed-failure" {
				wantPublications := 0
				if scenario == "publish-failure" {
					wantPublications = 1
					var diagnostic string
					for line := range bytes.SplitSeq(bytes.TrimSpace(logs.Bytes()), []byte{'\n'}) {
						var record struct {
							Message string `json:"msg"`
							Error   string `json:"error"`
						}
						if err := json.Unmarshal(line, &record); err != nil {
							t.Fatal(err)
						}
						if record.Message == "request failed" {
							diagnostic = record.Error
						}
					}
					for _, want := range []string{
						"publish unavailable: token=***", "retry: authorization='***'", "driver: postgres://user:***@localhost/db; password:\n***",
						`{"url":"https://example.test:443","password":"***"}`, `{"password":"***","note":"X@host"}`, "password=***",
						`dsn: postgres://user:***@localhost/db`, `dsn: 'postgres://u,name:***`, `url='https://example.test:***`, `url=https://example.test:***`,
						`stderr\x00 bytes=` + "\uFFFD",
					} {
						if !strings.Contains(diagnostic, want) {
							t.Errorf("operator log lost redacted cause %q: %s", want, diagnostic)
						}
					}
					if strings.ContainsRune(diagnostic, 0) {
						t.Error("operator diagnostic contains a NUL byte")
					}
					for _, secret := range []string{
						"fixture-credential", "fixture quoted", "fixture-token=hidden", "fixture-next-line", "fixture-alpha", "fixture-suffix", "fixture-part",
						"fixture-first", "fixture-sibling", "fixture spaced", "fixture,punctuation", "and'quote", "fixture-shell", "fixture-neighbor", "fixture-bare", "fixture-valid", "fixture-embedded",
					} {
						if strings.Contains(logs.String(), secret) || strings.Contains(recorder.Body.String(), secret) {
							t.Error("publish credential escaped redaction")
						}
					}
				}
				if envelope.Code != apperr.ErrSandboxSelftestFailed.UserCode() || envelope.Message != apperr.ErrSandboxSelftestFailed.UserMessage() || envelope.Data != nil || len(bus.subjects) != wantPublications {
					t.Fatalf("incomplete operation exposed a terminal result: HTTP %d payload=%s emitted=%v", recorder.Code, recorder.Body, bus.subjects)
				}
				return
			}
			if recorder.Code != http.StatusOK || envelope.Code != apperr.CodeOK || envelope.Data == nil || envelope.Data.SelftestStatus != RuntimeSelftestFailed || envelope.Data.Detail.Stage != "capability" || envelope.Data.Detail.TraceID != "selftest-trace" || strings.Contains(recorder.Body.String(), "attempt_id") {
				t.Fatalf("invalid public selftest result: HTTP %d payload=%s", recorder.Code, recorder.Body)
			}
		})
	}
}

type platformSelftestStore struct {
	Store
	*terminalRecheckTx
	components     map[string]Tool
	reads          int
	lookupErr      error
	createErr      error
	createInput    CreateSandboxInput
	createCalls    int
	prepullStatus  int16
	snapshotWrites int
}

func (s *platformSelftestStore) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s)
}

func (s *platformSelftestStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s)
}

func (s *platformSelftestStore) EnsureTenantQuota(context.Context, TenantQuota) error {
	return nil
}

func (s *platformSelftestStore) GetTenantQuotaForUpdate(context.Context, int64) (TenantQuota, error) {
	return TenantQuota{MaxConcurrentSandbox: 10, MaxCPU: 100, MaxMemoryMB: 1 << 20}, nil
}

func (s *platformSelftestStore) CountActiveSandboxes(context.Context, int64) (int64, error) {
	return 0, nil
}

func (s *platformSelftestStore) CompositionPrepullReady(context.Context, string, string) (bool, error) {
	return s.prepullStatus == 0 || s.prepullStatus == ImagePrepullSucceeded, nil
}

func (s *platformSelftestStore) CreateSandbox(_ context.Context, input CreateSandboxInput) (Sandbox, error) {
	s.createInput = input
	s.createCalls++
	return Sandbox{}, s.createErr
}

func (s *platformSelftestStore) GetToolByCode(_ context.Context, code string) (Tool, error) {
	s.reads++
	return s.components[code], s.lookupErr
}

func platformSelftestFixture(t *testing.T) (*Service, *platformSelftestStore, *selftestPlanOrchestrator, contracts.SandboxPlatformSelftestRequest) {
	t.Helper()
	svc, base, _ := terminalRecheckFixture(t)
	var snapshot contracts.SandboxCompositionSnapshot
	if err := json.Unmarshal(base.sandbox.CompositionSnapshot, &snapshot); err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	image := "registry.example/runtime@" + digest
	snapshot.Spec.AccessProfile = contracts.SandboxAccessJudgePrivate
	snapshot.Components = nil
	snapshot.Runtimes[0].ImageURL = image
	base.image.ImageURL = image
	store := &platformSelftestStore{terminalRecheckTx: base, components: map[string]Tool{}}
	orchestrator := &selftestPlanOrchestrator{}
	svc.store, svc.orchestrator = store, orchestrator
	svc.cfg = runtimeSelftestConfig(image)
	snapshot.PrivateSidecars = []contracts.SandboxPrivateSidecarSpec{testPrivateJudge(svc.cfg)}
	sealTestComposition(t, &snapshot)
	return svc, store, orchestrator, contracts.SandboxPlatformSelftestRequest{CompositionSnapshot: snapshot, ExecTarget: "workspace/grader", Commands: [][]string{{"selftest"}}, TimeoutSec: 1}
}

func sealTestComposition(t *testing.T, snapshot *contracts.SandboxCompositionSnapshot) {
	t.Helper()
	var err error
	snapshot.ImageClosure, err = BuildImageClosure(*snapshot)
	if err != nil {
		t.Fatal(err)
	}
	digestTestComposition(t, snapshot)
}

func digestTestComposition(t *testing.T, snapshot *contracts.SandboxCompositionSnapshot) {
	t.Helper()
	var err error
	snapshot.Digest, err = contracts.CanonicalSnapshotDigest(*snapshot)
	if err != nil {
		t.Fatal(err)
	}
}

type sandboxAcceptedStore struct {
	*platformSelftestStore
	created    Sandbox
	frozen     contracts.SandboxCompositionSnapshot
	existing   []Sandbox
	concurrent []Sandbox
	committed  bool
	commitErr  error
	readErr    error
	reads      int
	readID     int64
	claims     chan bool
}

func (s *sandboxAcceptedStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	if err := fn(ctx, s); err != nil {
		return err
	}
	if s.created.ID > 0 && !s.committed {
		if s.commitErr != nil {
			return s.commitErr
		}
		s.committed = true
	}
	return nil
}

func (s *sandboxAcceptedStore) CreateSandbox(ctx context.Context, input CreateSandboxInput) (Sandbox, error) {
	if _, err := s.platformSelftestStore.CreateSandbox(ctx, input); err != nil {
		return Sandbox{}, err
	}
	if s.concurrent != nil {
		return Sandbox{}, apperr.ErrConflict
	}
	if s.frozen.Digest != input.CompositionDigest {
		return Sandbox{}, pgx.ErrNoRows
	}
	raw, err := json.Marshal(s.frozen)
	if err != nil {
		return Sandbox{}, err
	}
	s.created = Sandbox{
		ID: input.ID, TenantID: input.TenantID, Namespace: "sbx-" + ids.Format(input.ID),
		SourceRef: input.SourceRef, ScopeRef: input.ScopeRef, OwnerAccountID: input.OwnerAccountID,
		CompositionDigest: input.CompositionDigest, CompositionSnapshot: raw,
		InitCodeRef: input.InitCodeRef,
		Phase:       input.Phase, Status: input.Status, WorkspaceRevision: 1,
	}
	return s.created, nil
}

func (s *sandboxAcceptedStore) GetSandbox(_ context.Context, _, sandboxID int64) (Sandbox, error) {
	s.reads++
	s.readID = sandboxID
	return s.sandbox, s.readErr
}

func (s *sandboxAcceptedStore) ListSandboxesByScopeRef(context.Context, int64, string) ([]Sandbox, error) {
	if s.createCalls > 0 && s.concurrent != nil {
		return s.concurrent, nil
	}
	return s.existing, nil
}

func (s *sandboxAcceptedStore) ClaimSandboxResources(context.Context, int64, int64, int16, time.Duration) (Sandbox, bool, error) {
	s.claims <- s.committed
	return Sandbox{}, false, nil
}

type sandboxCreationBus struct {
	eventbus.Bus
	subjects []string
	err      error
}

func (b *sandboxCreationBus) Publish(_ context.Context, subject string, _ any) error {
	b.subjects = append(b.subjects, subject)
	return b.err
}

type sandboxCreationAudit struct{ err error }

func (a sandboxCreationAudit) Write(context.Context, audit.Entry) error { return a.err }

func sandboxAcceptedFixture(t *testing.T) (*Service, *sandboxAcceptedStore, *sandboxCreationBus, contracts.SandboxCreateRequest) {
	t.Helper()
	svc, base, _, fixture := platformSelftestFixture(t)
	svc.cfg.MaxCPU, svc.cfg.MaxMemory, svc.cfg.MaxPods = "100", "100Gi", "100"
	svc.cfg.DefaultReqCPU, svc.cfg.DefaultReqMemory, svc.cfg.DefaultCPU, svc.cfg.DefaultMemory = "100m", "64Mi", "100m", "64Mi"
	svc.cfg.ExecTimeoutSeconds = 1
	store := &sandboxAcceptedStore{platformSelftestStore: base, frozen: fixture.CompositionSnapshot, claims: make(chan bool, 1)}
	bus := &sandboxCreationBus{}
	svc.store, svc.audit, svc.bus = store, sandboxCreationAudit{}, bus
	req := contracts.SandboxCreateRequest{TenantID: 5, OwnerAccountID: 6, CompositionSnapshot: fixture.CompositionSnapshot,
		SourceRef: "experiment:2026:instance:4", ScopeRef: "experiment:2026:instance:4:run:1"}
	return svc, store, bus, req
}

func TestSandboxCreationReturnsAcceptedSnapshot(t *testing.T) {
	for _, withComponents := range []bool{false, true} {
		t.Run(fmt.Sprintf("components=%v", withComponents), func(t *testing.T) {
			svc, store, _, req := sandboxAcceptedFixture(t)
			if withComponents {
				for index, category := range []string{"infra", "tool"} {
					code := category + "-component"
					raw := json.RawMessage(`{"components":[],"command_policy":{"allowed_argv":[["analyze","input with spaces"]]}}`)
					req.CompositionSnapshot.Components = append(req.CompositionSnapshot.Components, contracts.CompiledComponentSnapshot{
						ComponentID: int64(10 + index), Code: code, Category: category, Kind: SandboxToolKindCommand, ResourceSpec: raw,
					})
					store.components[code] = Tool{ID: int64(10 + index), Code: code, Status: ToolStatusAvailable}
				}
				extra := req.CompositionSnapshot.Runtimes[0]
				extra.InstanceCode = "second-chain"
				req.CompositionSnapshot.Runtimes = append(req.CompositionSnapshot.Runtimes, extra)
				req.CompositionSnapshot.Spec.Runtimes = append(req.CompositionSnapshot.Spec.Runtimes,
					contracts.CompositionRuntimeRef{InstanceCode: extra.InstanceCode, Code: extra.Code, ImageVersion: extra.ImageVersion})
				sealTestComposition(t, &req.CompositionSnapshot)
			}
			store.frozen = req.CompositionSnapshot
			store.readErr = errors.New("detail unavailable after commit")
			info, err := svc.CreateSandbox(logging.WithTrace(context.Background(), "create-trace"), req)
			if err != nil {
				t.Fatalf("accepted creation reported failure: %v", err)
			}
			if !store.committed || store.createCalls != 1 || store.reads != 0 || info.SandboxID == 0 || info.SandboxID != store.created.ID ||
				info.TenantID != req.TenantID || info.OwnerAccountID != req.OwnerAccountID || info.Namespace != store.created.Namespace ||
				info.SourceRef != req.SourceRef || info.ScopeRef != req.ScopeRef || info.CompositionDigest != req.CompositionSnapshot.Digest ||
				info.WorkspaceRevision != 1 ||
				info.Phase != SandboxPhaseAllocating || info.Status != SandboxStatusCreating || info.ResourceUsage != nil || !info.Capabilities.Terminal {
				t.Fatalf("incomplete accepted snapshot: %+v, reads=%d committed=%v", info, store.reads, store.committed)
			}
			wantInstances := []string{"chain"}
			if withComponents {
				wantInstances = append(wantInstances, "second-chain")
				if len(info.ToolAccess) != 1 || info.ToolAccess[0].ToolCode != "tool-component" ||
					!reflect.DeepEqual(info.ToolAccess[0].AllowedArgv, [][]string{{"analyze", "input with spaces"}}) ||
					info.ToolAccess[0].Status != SandboxToolStatusStarting || !info.Capabilities.CommandTools ||
					info.ToolAccess[0].Endpoint != toolEndpoint(info.SandboxID, Tool{Code: "tool-component", Kind: SandboxToolKindCommand}) {
					t.Fatalf("tool capability or initial readiness lost: %+v", info)
				}
			} else if len(info.ToolAccess) != 0 || info.Capabilities.CommandTools {
				t.Fatalf("creation fabricated tool capabilities: %+v", info)
			}
			if !slices.Equal(info.RuntimeInstances, wantInstances) {
				t.Fatalf("runtime instances=%v, want %v", info.RuntimeInstances, wantInstances)
			}
			select {
			case committed := <-store.claims:
				if !committed {
					t.Fatal("startup scheduled before commit")
				}
			case <-time.After(time.Second):
				t.Fatal("accepted creation did not schedule startup")
			}
		})
	}
}

func TestSandboxCreationDoesNotAcceptFailedTransaction(t *testing.T) {
	for _, stage := range []string{"record", "audit", "commit"} {
		t.Run(stage, func(t *testing.T) {
			svc, store, bus, req := sandboxAcceptedFixture(t)
			failure := errors.New(stage + " failed")
			switch stage {
			case "record":
				store.createErr = failure
			case "audit":
				svc.audit = sandboxCreationAudit{err: failure}
			case "commit":
				store.commitErr = failure
			}
			info, err := svc.CreateSandbox(context.Background(), req)
			if !errors.Is(err, failure) || info.SandboxID != 0 || store.committed || store.reads != 0 || len(bus.subjects) != 0 {
				t.Fatalf("failed transaction was accepted: info=%+v err=%v committed=%v", info, err, store.committed)
			}
		})
	}
}

type boundSandboxCreationStore struct {
	*sandboxAcceptedStore
	inTx          bool
	notifications []func(context.Context) error
	workspaceKey  string
	workspaceErr  error
	workspaceRead struct {
		tenantID               int64
		sourceRef, componentID string
	}
}

func (s *boundSandboxCreationStore) GetSavedWorkspaceKey(_ context.Context, tenantID int64, sourceRef, componentID string) (string, error) {
	if !s.inTx {
		return "", errors.New("workspace lookup must run in the caller transaction")
	}
	s.workspaceRead.tenantID, s.workspaceRead.sourceRef, s.workspaceRead.componentID = tenantID, sourceRef, componentID
	return s.workspaceKey, s.workspaceErr
}

func (s *boundSandboxCreationStore) BindCreationTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error, notify func(context.Context) error) error {
	if !s.inTx || tenantID != 5 {
		return errors.New("bound creation requires the caller transaction")
	}
	if err := fn(ctx, s); err != nil {
		return err
	}
	s.notifications = append(s.notifications, notify)
	return nil
}

func TestBoundSandboxCreationCommitsWithCallerBeforeStartup(t *testing.T) {
	for _, outcome := range []string{"commit", "rollback", "record", "audit", "outside transaction"} {
		t.Run(outcome, func(t *testing.T) {
			svc, base, bus, req := sandboxAcceptedFixture(t)
			store := &boundSandboxCreationStore{sandboxAcceptedStore: base}
			svc.store = store
			failure := errors.New("adopting transaction failed")
			create, err := svc.PrepareBoundSandbox(context.Background(), req)
			if err != nil || create == nil || store.created.ID != 0 || store.createCalls != 0 || len(bus.subjects) != 0 {
				t.Fatalf("preflight caused effects: %v / %+v", err, store.created)
			}
			switch outcome {
			case "record":
				store.createErr = failure
			case "audit":
				svc.audit = sandboxCreationAudit{err: failure}
			}
			store.inTx = outcome != "outside transaction"
			info, err := create(context.Background(), nil)
			wantErr := outcome != "commit" && outcome != "rollback"
			if (err != nil) != wantErr || (wantErr && outcome != "outside transaction" && !errors.Is(err, failure)) {
				t.Fatalf("registration error=%v outcome=%s", err, outcome)
			}
			if store.committed || len(bus.subjects) != 0 {
				t.Fatal("registration started resources before caller commit")
			}
			select {
			case <-store.claims:
				t.Fatal("startup ran before caller commit")
			default:
			}
			if wantErr {
				if len(store.notifications) != 0 {
					t.Fatal("failed registration queued startup")
				}
				if outcome == "outside transaction" && store.createCalls != 0 {
					t.Fatal("standalone registration wrote a sandbox")
				}
				return
			}
			if info.SandboxID == 0 || info.SandboxID != store.created.ID || len(store.notifications) != 1 {
				t.Fatalf("registration lost its accepted identity: %+v", info)
			}
			store.inTx = false
			if outcome == "rollback" {
				store.created = Sandbox{}
				store.notifications = nil
				if store.committed || len(bus.subjects) != 0 {
					t.Fatal("rolled back registration was started")
				}
				return
			}
			store.committed = true
			if err := store.notifications[0](context.Background()); err != nil {
				t.Fatal(err)
			}
			select {
			case committed := <-store.claims:
				if !committed {
					t.Fatal("startup preceded commit")
				}
			case <-time.After(time.Second):
				t.Fatal("committed bound sandbox was not scheduled")
			}
		})
	}
}

func TestBoundSandboxRestoresWorkspaceByStableComponent(t *testing.T) {
	for _, outcome := range []string{"saved", "never saved", "lookup failed", "invalid key"} {
		t.Run(outcome, func(t *testing.T) {
			svc, base, _, req := sandboxAcceptedFixture(t)
			req.CompositionSnapshot.Spec.ID = "later-stage"
			sealTestComposition(t, &req.CompositionSnapshot)
			req.InitCodeRef = "s3://code/initial.tar"
			base.frozen = req.CompositionSnapshot
			store := &boundSandboxCreationStore{sandboxAcceptedStore: base}
			svc.store, svc.objectStorage = store, &initArchiveStorage{}
			create, err := svc.PrepareBoundSandbox(context.Background(), req)
			if err != nil || store.workspaceRead.tenantID != 0 {
				t.Fatalf("preflight read or rejected workspace history: %v", err)
			}
			want := req.InitCodeRef
			switch outcome {
			case "saved":
				store.workspaceKey, want = "history/later-stage.tar", "s3://code/history/later-stage.tar"
			case "lookup failed":
				store.workspaceErr = errors.New("workspace history unavailable")
			case "invalid key":
				store.workspaceKey = "../wrong.tar"
			}
			store.inTx = true
			_, err = create(context.Background(), nil)
			read := store.workspaceRead
			if read.tenantID != req.TenantID || read.sourceRef != req.SourceRef || read.componentID != "later-stage" {
				t.Fatalf("workspace history read under wrong identity: %+v", read)
			}
			if outcome == "lookup failed" || outcome == "invalid key" {
				if !errors.Is(err, apperr.ErrSandboxFilePersistFailed) || store.createCalls != 0 || len(store.notifications) != 0 {
					t.Fatalf("registration ignored workspace history failure: %v, writes=%d", err, store.createCalls)
				}
				return
			}
			if err != nil || store.created.InitCodeRef != want {
				t.Fatalf("registered initialization reference %q, want %q: %v", store.created.InitCodeRef, want, err)
			}
		})
	}
}

func TestBoundSandboxPreparationRejectsInvalidOwnershipAndSnapshot(t *testing.T) {
	for _, invalid := range []string{"digest", "snapshot", "preauthorized", "singleton", "battle source equal to scope"} {
		t.Run(invalid, func(t *testing.T) {
			svc, store, _, req := sandboxAcceptedFixture(t)
			switch invalid {
			case "digest":
				req.CompositionSnapshot.Digest = "incorrect"
			case "snapshot":
				req.CompositionSnapshot.Spec.ID = ""
			case "preauthorized":
				req.AuthorizedAccountIDs = []int64{8}
			case "singleton":
				req.ScopeRef = req.SourceRef
			case "battle source equal to scope":
				req.ScopeRef = req.SourceRef
				req.CompositionSnapshot.Spec.AccessProfile = contracts.SandboxAccessContestBattle
				sealTestComposition(t, &req.CompositionSnapshot)
			}
			create, err := svc.PrepareBoundSandbox(context.Background(), req)
			if err == nil || create != nil || store.createCalls != 0 {
				t.Fatalf("invalid preparation accepted: %v", err)
			}
		})
	}
}

func TestSandboxCreationKeepsExistingState(t *testing.T) {
	for _, readFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("read-fails=%v", readFails), func(t *testing.T) {
			svc, store, bus, req := sandboxAcceptedFixture(t)
			req.ScopeRef = req.SourceRef
			store.sandbox.SourceRef, store.sandbox.ScopeRef = req.SourceRef, req.ScopeRef
			store.sandbox.Status = SandboxStatusFailed
			store.existing = []Sandbox{store.sandbox}
			if readFails {
				store.readErr = errors.New("existing sandbox unreadable")
			}
			info, err := svc.CreateSandbox(context.Background(), req)
			if readFails {
				if !errors.Is(err, store.readErr) || info.SandboxID != 0 {
					t.Fatalf("existing read failure hidden: info=%+v err=%v", info, err)
				}
			} else if err != nil || info.SandboxID != store.sandbox.ID || info.Status != SandboxStatusFailed || info.Phase != store.sandbox.Phase {
				t.Fatalf("existing state replaced with accepted state: info=%+v err=%v", info, err)
			}
			if store.createCalls != 0 || store.reads != 1 || len(bus.subjects) != 0 {
				t.Fatal("idempotent request created or scheduled another sandbox")
			}
		})
	}
}

func TestSandboxCreationReusesOnlyItsSingleton(t *testing.T) {
	for _, profile := range []contracts.SandboxAccessProfile{contracts.SandboxAccessExperiment, contracts.SandboxAccessContestSolve,
		contracts.SandboxAccessVulnerabilityPrevalidate, contracts.SandboxAccessJudgePrivate} {
		for _, snapshotEnabled := range []bool{false, true} {
			for _, conflict := range []bool{false, true} {
				if conflict && snapshotEnabled {
					continue
				}
				t.Run(fmt.Sprintf("%s/snapshot=%v/conflict=%v", profile, snapshotEnabled, conflict), func(t *testing.T) {
					svc, store, _, req := sandboxAcceptedFixture(t)
					req.ScopeRef, req.SnapshotEnabled = req.SourceRef, snapshotEnabled
					req.CompositionSnapshot.Spec.AccessProfile = profile
					digest, err := contracts.CanonicalSnapshotDigest(req.CompositionSnapshot)
					if err != nil {
						t.Fatal(err)
					}
					req.CompositionSnapshot.Digest = digest
					store.sandbox.SourceRef, store.sandbox.ScopeRef = req.SourceRef, req.ScopeRef
					store.sandbox.AccessProfile, store.sandbox.Status = string(profile), SandboxStatusFailed
					component := store.sandbox
					component.ID, component.SourceRef = 10, req.SourceRef+":component"
					battle := store.sandbox
					battle.ID, battle.AccessProfile = 11, string(contracts.SandboxAccessContestBattle)
					store.existing = []Sandbox{component, battle, store.sandbox}
					if conflict {
						store.concurrent, store.existing = store.existing, nil
					}
					info, err := svc.CreateSandbox(context.Background(), req)
					if err != nil || info.SandboxID != store.sandbox.ID || store.readID != store.sandbox.ID {
						t.Fatalf("singleton lookup adopted an unrelated sandbox: info=%+v err=%v", info, err)
					}
					expectedCreates := 0
					if conflict {
						expectedCreates = 1
					}
					if store.createCalls != expectedCreates {
						t.Fatalf("unexpected creates=%d", store.createCalls)
					}
				})
			}
		}
	}
}

func TestBattleSandboxCreationDoesNotReuseEarlierAttempt(t *testing.T) {
	for _, sameScope := range []bool{false, true} {
		t.Run(fmt.Sprintf("same-scope=%v", sameScope), func(t *testing.T) {
			svc, store, _, req := sandboxAcceptedFixture(t)
			req.SourceRef = "contest:2026:battle:17"
			req.ScopeRef = req.SourceRef
			if !sameScope {
				req.ScopeRef += ":run:1"
			}
			req.CompositionSnapshot.Spec.AccessProfile = contracts.SandboxAccessContestBattle
			digest, err := contracts.CanonicalSnapshotDigest(req.CompositionSnapshot)
			if err != nil {
				t.Fatal(err)
			}
			req.CompositionSnapshot.Digest = digest
			store.sandbox.SourceRef, store.sandbox.ScopeRef = req.SourceRef, req.ScopeRef
			store.sandbox.Status = SandboxStatusFailed
			store.existing = []Sandbox{store.sandbox}
			store.frozen = req.CompositionSnapshot
			info, err := svc.CreateSandbox(context.Background(), req)
			if err != nil || store.createCalls != 1 || store.reads != 0 || info.SandboxID == store.sandbox.ID {
				t.Fatalf("battle attempt reused earlier environment: info=%+v err=%v creates=%d reads=%d", info, err, store.createCalls, store.reads)
			}
			if store.created.SourceRef != req.SourceRef || store.created.ScopeRef != req.ScopeRef {
				t.Fatalf("attempt escaped shared ownership and cleanup scope: %+v", store.created)
			}
			select {
			case committed := <-store.claims:
				if !committed {
					t.Fatal("startup scheduled before commit")
				}
			case <-time.After(time.Second):
				t.Fatal("fresh battle attempt was not scheduled")
			}
		})
	}
}

func TestBuildImageClosureFromFrozenWorkloads(t *testing.T) {
	image := "registry.example/test@sha256:" + strings.Repeat("a", 64)
	initImage := "registry.example/init@sha256:" + strings.Repeat("b", 64)
	holdImage := "registry.example/hold@sha256:" + strings.Repeat("c", 64)
	snapshot := contracts.SandboxCompositionSnapshot{Workspace: testFrozenWorkspace(t),
		Runtimes: []contracts.CompiledRuntimeSnapshot{{InstanceCode: "chain", Code: "test", ImageURL: image, ImageVersion: "catalog-version",
			AdapterSpec: json.RawMessage(`{"runtime_container":{"name":"main","prepull_command":["check"]},"infra_sidecars":[{"name":"hold","image_url":"` + holdImage + `","prepull_command":["sleep","60"]}],"pods":[{"name":"node","init_containers":[{"name":"setup","image_url":"` + initImage + `","prepull_command":["check"]}]}]}`)}},
		Components: []contracts.CompiledComponentSnapshot{{Category: "tool", Code: "editor", ResourceSpec: json.RawMessage(`{"components":[{"image_url":"` + image + `","prepull_command":["editor-check"]}]}`)}},
	}
	items, err := BuildImageClosure(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	items = slices.DeleteFunc(items, func(i contracts.ImageClosureItem) bool { return i.Category == "workspace" })
	if len(items) != 4 {
		t.Fatalf("expected runtime, hold, init container and tool: %+v", items)
	}
	if items[0].Version != "catalog-version" {
		t.Errorf("runtime catalog version: %q", items[0].Version)
	}
	if init := items[2]; init.Code != "chain/node/init/setup" || init.ImageURL != initImage || !slices.Equal(init.PrepullCommand, []string{"check"}) {
		t.Errorf("unexpected init container: %+v", init)
	}
	if tool := items[3]; tool.Code != "editor" || tool.Version != "sha256-aaaaaaaaaaaaaaaa" || !slices.Equal(tool.PrepullCommand, []string{"editor-check"}) {
		t.Errorf("unexpected tool sharing the runtime image: %+v", tool)
	}
	declaration := snapshot.Runtimes[0].AdapterSpec
	snapshot.Runtimes[0].AdapterSpec = json.RawMessage(`{"runtime_container":{"name":"main"},"pods":[{"name":"node","init_containers":[{"name":"seed","image_url":"@self","prepull_command":["seed-check"]}]}]}`)
	bound, err := BuildImageClosure(snapshot)
	if err != nil || !slices.ContainsFunc(bound, func(item contracts.ImageClosureItem) bool {
		return item.Code == "chain/node/init/seed" && item.ImageURL == image
	}) {
		t.Fatalf("runtime init did not follow frozen image: %v, %v", bound, err)
	}
	snapshot.Runtimes[0].AdapterSpec = json.RawMessage(`{"runtime_container":{"name":"main","image_url":"other"}}`)
	if _, err := BuildImageClosure(snapshot); err == nil {
		t.Fatal("closure accepted a second main image")
	}
	snapshot.Runtimes[0].AdapterSpec = declaration
	snapshot.Runtimes[0].InstanceCode = "b"
	twin := snapshot.Runtimes[0]
	twin.InstanceCode = "a"
	snapshot.Runtimes = append(snapshot.Runtimes, twin)
	snapshot.PrivateSidecars = []contracts.SandboxPrivateSidecarSpec{{Name: "judge", ImageURL: image, PrepullCommand: []string{"check"}}}
	snapshot.ImageClosure, err = BuildImageClosure(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(snapshot.Runtimes)
	slices.Reverse(snapshot.ImageClosure)
	replay, err := BuildImageClosure(snapshot)
	if err != nil || !contracts.EqualImageClosure(replay, snapshot.ImageClosure) {
		t.Fatalf("reordering changed shared image ownership: %v", err)
	}
	if err := validateCompositionImageClosure(snapshot); err != nil {
		t.Fatalf("valid reordered closure rejected: %v", err)
	}
	raw, err := json.Marshal(snapshot.ImageClosure)
	if err != nil {
		t.Fatal(err)
	}
	response, err := prepullResponseFromModel(CompositionPrepull{ImageClosure: raw})
	if err != nil || response.ImageCount != 4 {
		t.Fatalf("expected workspace, shared, hold and init images: %+v, %v", response, err)
	}
	var sources []string
	for _, item := range snapshot.ImageClosure {
		if item.ImageURL == image {
			sources = append(sources, item.Code)
		}
	}
	slices.Sort(sources)
	if !slices.Equal(sources, []string{"a/test", "b/test", "editor", "judge"}) {
		t.Fatalf("shared image sources: %v", sources)
	}
	specs, err := prepullImageSpecs(snapshot.ImageClosure)
	if err != nil {
		t.Fatalf("valid closure not usable for pre-pull: %v", err)
	}
	var commands []string
	for _, spec := range specs {
		if spec.ImageURL == image {
			commands = append(commands, strings.Join(spec.Command, " "))
		}
	}
	slices.Sort(commands)
	if !slices.Equal(commands, []string{"check", "editor-check"}) {
		t.Fatalf("shared image self-tests: %v", commands)
	}
	snapshot.ImageClosure[0].Code = "substituted"
	if err := validateCompositionImageClosure(snapshot); err == nil {
		t.Fatal("substituted component accepted")
	}
	snapshot.Components[0].ResourceSpec = json.RawMessage(`{"components":false}`)
	if items, err := BuildImageClosure(snapshot); err == nil || items != nil {
		t.Fatalf("invalid workload yielded a partial closure: %+v, %v", items, err)
	}
}

func TestPlatformSelftestUsesEveryFrozenComponent(t *testing.T) {
	for _, mode := range []string{"complete", "disabled", "identity-changed", "image-revoked", "invalid-frozen-spec", "lookup-failure"} {
		t.Run(mode, func(t *testing.T) {
			svc, store, orchestrator, req := platformSelftestFixture(t)
			for index, category := range []string{"infra", "tool"} {
				code := category + "-component"
				digest := "sha256:" + strings.Repeat(string(rune('b'+index)), 64)
				image := "registry.example/" + code + "@" + digest
				raw, err := json.Marshal(ToolResourceSpec{Components: []workload.ComponentSpec{{Name: "worker", ImageURL: image}}})
				if err != nil {
					t.Fatal(err)
				}
				req.CompositionSnapshot.Components = append(req.CompositionSnapshot.Components, contracts.CompiledComponentSnapshot{
					ComponentID: int64(10 + index), Code: code, Category: category, Kind: SandboxToolKindCommand, ResourceSpec: raw,
				})
				// 当前目录规格故意不同，执行计划始终使用冻结镜像与组件类型。
				store.components[code] = Tool{ID: int64(10 + index), Code: code, Status: ToolStatusAvailable, Category: "changed", Kind: SandboxToolKindBuiltin}
				svc.cfg.PlatformImageAttestations = append(svc.cfg.PlatformImageAttestations, config.PlatformImageAttestation{ImageURL: image, Digest: digest, CosignVerified: true, TrivyStatus: "passed"})
			}
			tool := store.components["tool-component"]
			switch mode {
			case "disabled":
				tool.Status = ToolStatusDisabled
			case "identity-changed":
				tool.ID++
			case "image-revoked":
				svc.cfg.PlatformImageAttestations = svc.cfg.PlatformImageAttestations[:1]
			case "invalid-frozen-spec":
				req.CompositionSnapshot.Components[1].ResourceSpec = json.RawMessage(`{"unknown":true}`)
			case "lookup-failure":
				store.lookupErr = errors.New("component lookup unavailable")
			}
			if mode != "lookup-failure" {
				store.components["tool-component"] = tool
			}
			if mode == "invalid-frozen-spec" {
				digestTestComposition(t, &req.CompositionSnapshot)
			} else {
				sealTestComposition(t, &req.CompositionSnapshot)
			}
			err := svc.RunPlatformSelftest(context.Background(), req)
			if mode != "complete" && mode != "disabled" {
				if err == nil || orchestrator.plan.Sandbox.ID != 0 || orchestrator.cleaned {
					t.Fatalf("invalid component reached resource execution: err=%v created=%v cleaned=%v", err, orchestrator.plan.Sandbox.ID != 0, orchestrator.cleaned)
				}
				return
			}
			if err != nil || store.reads != 2 || len(orchestrator.plan.Tools) != 2 || !orchestrator.cleaned {
				t.Fatalf("selftest skipped frozen components: err=%v reads=%d tools=%v", err, store.reads, orchestrator.plan.Tools)
			}
			for index, item := range orchestrator.plan.Tools {
				frozen := req.CompositionSnapshot.Components[index]
				if item.Code != frozen.Code || item.Category != frozen.Category || item.Kind != frozen.Kind || len(item.ResourceSpec.Components) != 1 {
					t.Fatalf("selftest replaced frozen component with current catalog values: %+v", item)
				}
			}
		})
	}
}

func TestPlatformSelftestRejectsUnwritableWorkspaceBeforeGrader(t *testing.T) {
	svc, _, orchestrator, req := platformSelftestFixture(t)
	orchestrator.failCommand = "prepare"
	err := svc.RunPlatformSelftest(t.Context(), req)
	if !errors.Is(err, apperr.ErrSandboxSelftestFailed) || !orchestrator.cleaned || !slices.Equal(orchestrator.executedTargets, []string{"workspace/init-script"}) {
		t.Fatalf("failed workspace preparation did not stop the grader and recycle: targets=%v cleaned=%v err=%v", orchestrator.executedTargets, orchestrator.cleaned, err)
	}
}

func TestPlatformSelftestRejectsMissingCleanupBudget(t *testing.T) {
	svc, _, orchestrator, req := platformSelftestFixture(t)
	svc.cfg.SelftestRecycleTimeoutSeconds = 0
	if err := svc.RunPlatformSelftest(context.Background(), req); !errors.Is(err, apperr.ErrSandboxSelftestRecycleConfigInvalid) || orchestrator.plan.Sandbox.ID != 0 || orchestrator.cleaned {
		t.Fatalf("invalid cleanup budget reached execution: err=%v cleaned=%v", err, orchestrator.cleaned)
	}
}

func TestPlatformSelftestCannotPassAfterCleanupDeadline(t *testing.T) {
	svc, _, orchestrator, req := platformSelftestFixture(t)
	orchestrator.waitForCleanupDeadline = true
	if err := svc.RunPlatformSelftest(context.Background(), req); !errors.Is(err, context.DeadlineExceeded) || !orchestrator.cleaned {
		t.Fatalf("expired cleanup reported success: err=%v cleaned=%v", err, orchestrator.cleaned)
	}
}

func TestSandboxCreationPreservesInitializationAndCallerInput(t *testing.T) {
	for _, scenario := range []string{"accepted", "tampered-digest", "invalid-lifetime"} {
		t.Run(scenario, func(t *testing.T) {
			svc, store, _, fixture := platformSelftestFixture(t)
			store.createErr = errors.New("sandbox persistence boundary")
			svc.cfg.MaxCPU, svc.cfg.MaxMemory, svc.cfg.MaxPods = "100", "100Gi", "100"
			svc.cfg.DefaultReqCPU, svc.cfg.DefaultReqMemory, svc.cfg.DefaultCPU, svc.cfg.DefaultMemory = "100m", "64Mi", "100m", "64Mi"
			req := contracts.SandboxCreateRequest{TenantID: 5, OwnerAccountID: 6, AuthorizedAccountIDs: []int64{6, 7, 7},
				CompositionSnapshot: fixture.CompositionSnapshot, SourceRef: " experiment:2026:instance:4 ",
				ScopeRef: " experiment:2026:instance:4:run:1 ", InitCodeRef: " s3://code/5/saved.tar ", InitScriptRef: " s3://attachments/5/init.sh "}
			want := store.createErr
			switch scenario {
			case "tampered-digest":
				req.CompositionSnapshot.Digest = "sha256:" + strings.Repeat("f", 64)
				want = apperr.ErrSandboxCreateRequestInvalid
			case "invalid-lifetime":
				req.KeepAliveMinutes = 1
				want = apperr.ErrSandboxCreateRequestInvalid
			}
			before, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			_, err = svc.CreateSandbox(context.Background(), req)
			if !errors.Is(err, want) {
				t.Fatalf("creation returned %v, want %v", err, want)
			}
			after, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatal("creation mutated caller input")
			}
			if scenario != "accepted" {
				if store.createCalls != 0 {
					t.Fatal("invalid request reached persistence")
				}
				return
			}
			input := store.createInput
			if store.createCalls != 1 || input.SourceRef != strings.TrimSpace(req.SourceRef) || input.ScopeRef != strings.TrimSpace(req.ScopeRef) ||
				input.InitCodeRef != strings.TrimSpace(req.InitCodeRef) || input.InitScriptRef != strings.TrimSpace(req.InitScriptRef) ||
				input.OwnerAccountID != 6 || !slices.Equal(input.SharedAccountIDs, []int64{7}) {
				t.Fatalf("creation lost normalized input or restored initialization: %+v", input)
			}
			if input.CompositionDigest != req.CompositionSnapshot.Digest || input.AccessProfile != string(req.CompositionSnapshot.Spec.AccessProfile) {
				t.Fatal("creation changed the frozen composition identity")
			}
		})
	}
}

func TestFrozenPlanAdmissionMatchesAcrossEntrypoints(t *testing.T) {
	for _, mode := range []string{"runtime-target", "tool-target", "unknown-target", "runtime-disabled", "image-disabled", "tool-disabled", "missing-private-script", "prepull-pending", "private-sidecar", "private-image-revoked"} {
		for _, entry := range []string{"template", "create", "restore", "platform-selftest"} {
			t.Run(mode+"/"+entry, func(t *testing.T) {
				svc, store, orchestrator, req := platformSelftestFixture(t)
				store.createErr = errors.New("sandbox record boundary")
				snapshot := &req.CompositionSnapshot
				var adapter AdapterSpec
				if err := json.Unmarshal(snapshot.Runtimes[0].AdapterSpec, &adapter); err != nil {
					t.Fatal(err)
				}
				adapter.RuntimeContainer.Ports = []workload.PortSpec{{Name: "rpc", ContainerPort: 8545}}
				raw, err := json.Marshal(adapter)
				if err != nil {
					t.Fatal(err)
				}
				snapshot.Runtimes[0].AdapterSpec = raw
				peer := snapshot.Runtimes[0]
				peer.InstanceCode = "peer"
				snapshot.Runtimes = append(snapshot.Runtimes, peer)
				snapshot.Spec.Runtimes = append(snapshot.Spec.Runtimes, contracts.CompositionRuntimeRef{InstanceCode: "peer", Code: peer.Code, ImageVersion: peer.ImageVersion})
				for index, code := range []string{"relay", "indexer"} {
					spec := ToolResourceSpec{Components: []workload.ComponentSpec{{Name: "worker", ImageURL: store.image.ImageURL,
						Ports: []workload.PortSpec{{Name: "api", ContainerPort: 9000}}}}}
					if code == "relay" && (mode == "runtime-target" || mode == "tool-target" || mode == "unknown-target") {
						target, port := "peer-sandbox", workload.NetworkPortRef{Name: "rpc", Port: 8545}
						switch mode {
						case "tool-target":
							target, port = toolComponentPodName("indexer", "worker"), workload.NetworkPortRef{Name: "api", Port: 9000}
						case "unknown-target":
							target = "outside-composition"
						}
						spec.NetworkRules = []workload.NetworkRuleSpec{{Name: "relay-provider", From: "worker", To: target, Ports: []workload.NetworkPortRef{port}}}
					}
					raw, err := json.Marshal(spec)
					if err != nil {
						t.Fatal(err)
					}
					store.components[code] = Tool{ID: int64(10 + index), Code: code, Status: ToolStatusAvailable}
					snapshot.Components = append(snapshot.Components, contracts.CompiledComponentSnapshot{ComponentID: int64(10 + index), Code: code,
						Category: "tool", Kind: SandboxToolKindCommand, ResourceSpec: raw})
				}
				switch mode {
				case "runtime-disabled":
					store.runtime.Status = RuntimeStatusDisabled
				case "image-disabled":
					store.image.Status = RuntimeImageStatusDisabled
				case "tool-disabled":
					tool := store.components["relay"]
					tool.Status = ToolStatusDisabled
					store.components["relay"] = tool
				case "prepull-pending":
					store.prepullStatus = ImagePrepullRunning
				}
				if strings.HasPrefix(mode, "private-") {
					image := "registry.example/judge@sha256:" + strings.Repeat("b", 64)
					readOnly, mountWorkspace := true, false
					snapshot.PrivateSidecars = []contracts.SandboxPrivateSidecarSpec{{Name: "judge", ImageURL: image, Command: []string{"sleep", "3600"}, PrepullCommand: []string{"tar", "--help"}, ReadOnlyRootFilesystem: &readOnly, MountWorkspace: &mountWorkspace, MountDomains: []string{VolumeDomainJudgePrivate}, Labels: map[string]string{studentAccessLabel: "false", "chaimir.io/sensitivity": "judge-private"}}}
					req.ExecTarget = "workspace/judge"
					if mode == "private-sidecar" {
						svc.cfg.PlatformImageAttestations = append(svc.cfg.PlatformImageAttestations, config.PlatformImageAttestation{
							ImageURL: image, Digest: "sha256:" + strings.Repeat("b", 64), CosignVerified: true, TrivyStatus: "passed",
						})
					}
				}
				sealTestComposition(t, snapshot)
				if mode == "missing-private-script" {
					w := testWorkspace(t)
					w.Workload.Ops.ScriptExecTarget = ""
					var err error
					snapshot.Workspace, err = w.freeze()
					if err != nil {
						t.Fatal(err)
					}
					digestTestComposition(t, snapshot)
				}
				svc.cfg.MaxCPU, svc.cfg.MaxMemory, svc.cfg.MaxPods = "100", "100Gi", "100"
				svc.cfg.DefaultReqCPU, svc.cfg.DefaultReqMemory, svc.cfg.DefaultCPU, svc.cfg.DefaultMemory = "100m", "64Mi", "100m", "64Mi"
				source := "experiment:2026:instance:4"
				switch entry {
				case "template":
					err = svc.ValidateSandboxTemplate(context.Background(), contracts.SandboxCreateRequest{TenantID: 5, OwnerAccountID: 6,
						SourceRef: source, ScopeRef: source + ":run:1", CompositionSnapshot: *snapshot})
				case "create":
					_, err = svc.CreateSandbox(context.Background(), contracts.SandboxCreateRequest{TenantID: 5, OwnerAccountID: 6,
						SourceRef: source, ScopeRef: source + ":run:1", CompositionSnapshot: *snapshot})
				case "restore":
					raw, marshalErr := json.Marshal(snapshot)
					if marshalErr != nil {
						t.Fatal(marshalErr)
					}
					_, err = svc.planForExistingSandbox(context.Background(), Sandbox{CompositionDigest: snapshot.Digest, CompositionSnapshot: raw})
				case "platform-selftest":
					err = svc.RunPlatformSelftest(context.Background(), req)
				}
				wantOK := mode == "runtime-target" || mode == "tool-target" || strings.HasSuffix(mode, "disabled") || mode == "private-sidecar" || mode == "prepull-pending" && entry == "template"
				accepted := err == nil || entry == "create" && errors.Is(err, store.createErr)
				if accepted != wantOK {
					t.Fatalf("admission disagrees with frozen composition: err=%v wantOK=%v", err, wantOK)
				}
				if !wantOK && orchestrator.plan.Sandbox.ID != 0 {
					t.Fatal("invalid frozen plan reached resource creation")
				}
			})
		}
	}
}

type networkCompositionStore struct{ *platformSelftestStore }

func (s networkCompositionStore) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s)
}

func (s networkCompositionStore) GetRuntimeByCode(context.Context, string) (Runtime, error) {
	return s.runtime, nil
}

func (s networkCompositionStore) GetRuntimeImageByVersionForShare(context.Context, int64, string) (RuntimeImage, error) {
	if s.image.Status != RuntimeImageStatusAvailable {
		return RuntimeImage{}, pgx.ErrNoRows
	}
	return s.image, nil
}

func (s networkCompositionStore) ListTools(context.Context) ([]Tool, error) {
	tools := make([]Tool, 0, len(s.components))
	for _, tool := range s.components {
		tools = append(tools, tool)
	}
	return tools, nil
}

func (s networkCompositionStore) RegisterCompositionSnapshot(context.Context, string, []byte) error {
	s.snapshotWrites++
	return nil
}

func networkCompositionFixture(t *testing.T) (*Service, *platformSelftestStore) {
	t.Helper()
	svc, store, _, request := platformSelftestFixture(t)
	if err := json.Unmarshal(request.CompositionSnapshot.Runtimes[0].AdapterSpec, &store.runtime.AdapterSpec); err != nil {
		t.Fatal(err)
	}
	store.runtime.AdapterSpec.InfraSidecars = append(store.runtime.AdapterSpec.InfraSidecars, workload.ComponentSpec{Name: "hold", ImageURL: store.image.ImageURL, PrepullCommand: []string{"sidecar-check"}})
	return svc, store
}

func TestVersionedCapabilitiesConstrainDependenciesAndBindings(t *testing.T) {
	required := CapabilityRef{Name: "publisher/rpc", Version: "2", Operations: []string{"receipt", "trace"}}
	for _, test := range []struct {
		name     string
		provided CapabilityRef
		want     bool
	}{
		{"complete", CapabilityRef{Name: "publisher/rpc", Version: "2", Operations: []string{"trace", "submit", "receipt"}}, true},
		{"interface only", CapabilityRef{Name: "publisher/rpc", Version: "2"}, false},
		{"missing operation", CapabilityRef{Name: "publisher/rpc", Version: "2", Operations: []string{"receipt"}}, false},
		{"different version", CapabilityRef{Name: "publisher/rpc", Version: "1", Operations: []string{"trace", "receipt"}}, false},
		{"different publisher", CapabilityRef{Name: "other/rpc", Version: "2", Operations: []string{"trace", "receipt"}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			svc, store := networkCompositionFixture(t)
			svc.store = networkCompositionStore{store}
			store.runtime.AdapterSpec.Capabilities.Provides = []CapabilityRef{test.provided}
			store.runtime.AdapterSpec.RuntimeContainer.Ports = []workload.PortSpec{{Name: "rpc", ContainerPort: 9000, ServicePort: 9000, Protocol: "TCP"}}
			binding := ComponentBinding{Name: "rpc", Capability: required, SourceComponent: "worker", SourceEndpoint: "component", Endpoint: "rpc", Protocol: "HTTP", ConfigBinding: "env:TARGET"}
			store.components = map[string]Tool{"consumer": {Code: "consumer", Name: "Consumer", Category: "tool", Status: ToolStatusAvailable,
				ResourceSpec: ToolResourceSpec{Capabilities: CapabilityConstraints{Placement: "sandbox", Requires: []CapabilityRef{required}},
					Components: []workload.ComponentSpec{{Name: "worker", ImageURL: store.image.ImageURL}}, Bindings: []ComponentBinding{binding}}}}
			req := CompositionPreviewRequest{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "target", Code: store.runtime.Code, ImageVersion: store.image.Version}}, Tools: []contracts.CompositionComponentRef{{Code: "consumer", Selection: "explicit"}}}
			preview, err := svc.PreviewComposition(context.Background(), req)
			if err != nil || preview.Complete != test.want || len(preview.Bindings) != 1 || (len(preview.Bindings[0].Options) == 1) != test.want {
				t.Fatalf("preview=%+v err=%v cause=%v want=%v", preview, err, errors.Unwrap(err), test.want)
			}
			if !test.want {
				if len(preview.Requirements) != 1 || !reflect.DeepEqual(preview.Requirements[0].Capability, required) {
					t.Fatalf("missing interface detail: %+v", preview)
				}
				_, err := svc.CompilePlatformSandboxComposition(context.Background(), contracts.SandboxCompositionSpec{ID: "version-check", AccessProfile: contracts.SandboxAccessJudgePrivate, Runtimes: req.Runtimes, Tools: req.Tools}, nil)
				if err == nil || store.snapshotWrites != 0 {
					t.Fatalf("incompatible interface froze snapshot: err=%v writes=%d", err, store.snapshotWrites)
				}
			}
			if store.snapshotWrites != 0 {
				t.Fatal("preview persisted a snapshot")
			}
		})
	}
}

func TestCapabilityOrderDoesNotChangeFrozenComposition(t *testing.T) {
	svc, store := networkCompositionFixture(t)
	svc.store = networkCompositionStore{store}
	store.runtime.AdapterSpec.Capabilities.Provides = []CapabilityRef{{Name: "publisher/rpc", Version: "2", Operations: []string{"trace", "receipt"}}, {Name: "chain", Version: "1"}}
	spec := contracts.SandboxCompositionSpec{ID: "stable-interfaces", AccessProfile: contracts.SandboxAccessJudgePrivate, Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "target", Code: store.runtime.Code, ImageVersion: store.image.Version}}}
	first, err := svc.CompilePlatformSandboxComposition(context.Background(), spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(store.runtime.AdapterSpec.Capabilities.Provides[0].Operations)
	slices.Reverse(store.runtime.AdapterSpec.Capabilities.Provides)
	second, err := svc.CompilePlatformSandboxComposition(context.Background(), spec, nil)
	if err != nil || first.Digest != second.Digest {
		t.Fatalf("capability order changed digest: %s %s %v", first.Digest, second.Digest, err)
	}
}

func TestNamedRuntimesDoNotMergeOperationGuarantees(t *testing.T) {
	runtimes := map[string]CapabilityConstraints{
		"receipt-node": {Provides: []CapabilityRef{{Name: "publisher/rpc", Version: "2", Operations: []string{"receipt"}}}},
		"trace-node":   {Provides: []CapabilityRef{{Name: "publisher/rpc", Version: "2", Operations: []string{"trace"}}}},
	}
	required := CapabilityRef{Name: "publisher/rpc", Version: "2", Operations: []string{"receipt", "trace"}}
	if capabilityProvided(runtimes, nil, nil, required, "consumer") {
		t.Fatal("separate runtime endpoints were combined into one operation guarantee")
	}
	if err := validateCapabilityCardinality(aggregateRuntimeCapabilities([]CapabilityConstraints{runtimes["receipt-node"], runtimes["trace-node"]}), nil, nil); err != nil {
		t.Fatalf("named runtimes with different operation sets conflict: %v", err)
	}
}

func TestCatalogResolvesTransitiveProviderBeforeRequestingAChoice(t *testing.T) {
	svc, store := networkCompositionFixture(t)
	svc.store = networkCompositionStore{store}
	component := func(code, category string, provides, requires []string) Tool {
		refs := func(names []string) []CapabilityRef {
			var result []CapabilityRef
			for _, name := range names {
				result = append(result, CapabilityRef{Name: name, Version: "1"})
			}
			return result
		}
		return Tool{Code: code, Category: category, Status: ToolStatusAvailable, ResourceSpec: ToolResourceSpec{Capabilities: CapabilityConstraints{Placement: "sandbox", Provides: refs(provides), Requires: refs(requires)}}}
	}
	store.components = map[string]Tool{
		"viewer":   component("viewer", "tool", nil, []string{"storage"}),
		"analyzer": component("analyzer", "tool", nil, []string{"index"}),
		"indexer":  component("indexer", "infra", []string{"index"}, []string{"history"}),
		"archive":  component("archive", "infra", []string{"history", "storage"}, nil),
		"cache":    component("cache", "infra", []string{"storage"}, nil),
	}
	req := CompositionPreviewRequest{Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: store.runtime.Code, ImageVersion: store.image.Version}}, Tools: []contracts.CompositionComponentRef{{Code: "viewer", Selection: "explicit"}, {Code: "analyzer", Selection: "explicit"}}}
	for range 2 {
		preview, err := svc.PreviewComposition(context.Background(), req)
		if err != nil || !preview.Complete || len(preview.Infra) != 2 || preview.Infra[0].Code != "archive" || preview.Infra[1].Code != "indexer" {
			t.Fatalf("unexpected preview: %+v, %v", preview, err)
		}
		slices.Reverse(req.Tools)
	}
	req.Tools = req.Tools[:1]
	ctx := context.Background()
	store.runtime.AdapterSpec.RuntimeContainer.Ports = []workload.PortSpec{{Name: "rpc", ContainerPort: 9000, ServicePort: 8000, Protocol: "TCP"}}
	req.Runtimes = append(req.Runtimes, contracts.CompositionRuntimeRef{InstanceCode: "peer", Code: store.runtime.Code, ImageVersion: store.image.Version})
	req.Links = []contracts.CompositionLink{{SourceComponent: "chain", SourceEndpoint: "rpc", TargetComponent: "peer", TargetEndpoint: "rpc", Protocol: "TCP", AccessScope: "sandbox", ConfigBinding: "env:TARGET"}}
	checkRequirement := func(candidates []string) {
		t.Helper()
		preview, err := svc.PreviewComposition(ctx, req)
		if err != nil || preview.Complete || len(preview.Requirements) != 1 || !slices.Equal(preview.Links, req.Links) {
			t.Fatalf("unexpected unresolved preview: %+v, %v", preview, err)
		}
		need := preview.Requirements[0]
		if need.SourceComponent != "viewer" || need.Capability.Name != "storage" || need.Capability.Version != "1" || need.Candidates == nil || !slices.Equal(need.Candidates, candidates) {
			t.Fatalf("unexpected provider options: %+v", need)
		}
		spec := contracts.SandboxCompositionSpec{ID: "viewer", AccessProfile: contracts.SandboxAccessJudgePrivate, Runtimes: req.Runtimes, Tools: req.Tools, Links: req.Links}
		if _, err := svc.CompilePlatformSandboxComposition(ctx, spec, nil); err == nil || store.snapshotWrites != 0 {
			t.Fatalf("unresolved freeze: err=%v writes=%d", err, store.snapshotWrites)
		}
	}
	checkRequirement([]string{"archive", "cache"})
	req.Infra = []contracts.CompositionComponentRef{{Code: "cache", Selection: "explicit"}}
	preview, err := svc.PreviewComposition(ctx, req)
	if err != nil || !preview.Complete || len(preview.Requirements) != 0 || !slices.Equal(preview.Links, req.Links) {
		t.Fatalf("unexpected resolved preview: %+v, %v", preview, err)
	}
	req.Infra = nil
	delete(store.components, "archive")
	cache := store.components["cache"]
	cache.ResourceSpec.Components = []workload.ComponentSpec{{Name: "cache", ImageURL: store.image.ImageURL}}
	cache.ResourceSpec.Capabilities.ConfigSchema = map[string]any{"type": "object", "required": []any{"region"}, "properties": map[string]any{"region": map[string]any{"type": "string", "x-chaimir-env": "REGION"}}}
	store.components["cache"] = cache
	checkRequirement([]string{"cache"})
	req.Infra = []contracts.CompositionComponentRef{{Code: "cache", Selection: "explicit", Params: map[string]any{"region": "school"}}}
	if preview, err := svc.PreviewComposition(ctx, req); err != nil || !preview.Complete {
		t.Fatalf("configured provider: %+v, %v", preview, err)
	}
	req.Infra = nil
	delete(store.components, "cache")
	checkRequirement([]string{})
}

func TestCompositionFreezeRequiresRegisteredInitCapability(t *testing.T) {
	svc, store := networkCompositionFixture(t)
	catalog := networkCompositionStore{store}
	svc.store = catalog
	store.runtime.AdapterLevel = RuntimeAdapterLevelPlugin
	store.runtime.PluginRef = "unregistered"
	spec := contracts.SandboxCompositionSpec{
		ID: "chain-init", AccessProfile: contracts.SandboxAccessJudgePrivate,
		Runtimes:       []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: store.runtime.Code, ImageVersion: store.image.Version}},
		InitChainSteps: []contracts.CompositionChainStep{{RuntimeInstance: "chain", Op: "query", Target: "chain-id"}},
	}
	for _, compile := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"tenant", func(ctx context.Context) error { _, err := svc.CompileSandboxComposition(ctx, 5, spec); return err }},
		{"platform", func(ctx context.Context) error {
			_, err := svc.CompilePlatformSandboxComposition(ctx, spec, nil)
			return err
		}},
		{"catalog seed", func(ctx context.Context) error {
			_, err := CompilePlatformSandboxComposition(ctx, catalog, svc.cfg, spec, nil)
			return err
		}},
	} {
		t.Run(compile.name, func(t *testing.T) {
			store.snapshotWrites = 0
			if err := compile.run(context.Background()); !errors.Is(err, apperr.ErrSandboxCapabilityUnavailable) || store.snapshotWrites != 0 {
				t.Fatalf("missing capability: err=%v snapshot writes=%d", err, store.snapshotWrites)
			}
			svc.capabilities = builtInChainCapabilities()
			if compile.name != "catalog seed" {
				svc.capabilities[chainCapabilityKey{level: RuntimeAdapterLevelPlugin, ref: "unregistered"}] = func(Orchestrator) chainCapabilityHandler {
					t.Fatal("compilation must not construct an execution handler")
					return nil
				}
				if err := compile.run(context.Background()); err != nil || store.snapshotWrites != 1 {
					t.Fatalf("registered plugin: err=%v writes=%d", err, store.snapshotWrites)
				}
			}
			store.snapshotWrites = 0
			svc.capabilities = builtInChainCapabilities()
			store.runtime.AdapterLevel, store.runtime.PluginRef, store.runtime.CapabilityImpl = RuntimeAdapterLevelStandard, "", BuiltinExecCapability
			store.runtime.AdapterSpec.CapabilityCommands.Query = CapabilityCommandSpec{Command: []string{"native-query"}}
			if err := compile.run(context.Background()); err != nil || store.snapshotWrites != 1 {
				t.Fatalf("built-in capability: err=%v writes=%d", err, store.snapshotWrites)
			}
			store.runtime.AdapterLevel, store.runtime.PluginRef = RuntimeAdapterLevelPlugin, "unregistered"
		})
	}
}

type initStartupStore struct{ *platformSelftestStore }

func (s initStartupStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s)
}

func (s initStartupStore) ClaimSandboxResources(context.Context, int64, int64, int16, time.Duration) (Sandbox, bool, error) {
	return s.sandbox, true, nil
}

func (s initStartupStore) GetSandboxForUpdate(context.Context, int64, int64) (Sandbox, error) {
	return s.sandbox, nil
}

func TestFrozenInitCapabilityRejectedBeforeSideEffects(t *testing.T) {
	for _, entry := range []string{"template", "create", "first start", "paused restore", "snapshot restore"} {
		t.Run(entry, func(t *testing.T) {
			svc, store, orchestrator, req := platformSelftestFixture(t)
			svc.store = initStartupStore{store}
			svc.cfg.ExecTimeoutSeconds = 1
			svc.cfg.MaxCPU, svc.cfg.MaxMemory, svc.cfg.MaxPods = "100", "100Gi", "100"
			svc.cfg.DefaultReqCPU, svc.cfg.DefaultReqMemory, svc.cfg.DefaultCPU, svc.cfg.DefaultMemory = "100m", "64Mi", "100m", "64Mi"
			store.createErr = errors.New("unexpected sandbox record creation")
			orchestrator.stop = errors.New("resource creation boundary")
			snapshot := req.CompositionSnapshot
			snapshot.Runtimes[0].AdapterLevel = RuntimeAdapterLevelPlugin
			snapshot.Runtimes[0].PluginRef, store.runtime.PluginRef = "unregistered", "unregistered"
			store.runtime.AdapterLevel = snapshot.Runtimes[0].AdapterLevel
			store.runtime.CapabilityImpl = snapshot.Runtimes[0].CapabilityImpl
			snapshot.Spec.InitChainSteps = []contracts.CompositionChainStep{{RuntimeInstance: "chain", Op: "query", Target: "chain-id"}}
			sealTestComposition(t, &snapshot)
			create := contracts.SandboxCreateRequest{TenantID: 5, OwnerAccountID: 6,
				SourceRef: "experiment:2026:instance:4", ScopeRef: "experiment:2026:instance:4:run:1", CompositionSnapshot: snapshot}
			ctx := context.Background()
			var err error
			switch entry {
			case "template":
				err = svc.ValidateSandboxTemplate(ctx, create)
			case "create":
				_, err = svc.CreateSandbox(ctx, create)
			default:
				store.sandbox.CompositionDigest = snapshot.Digest
				store.sandbox.Status, store.sandbox.Phase = SandboxStatusCreating, SandboxPhaseAllocating
				store.sandbox.CompositionSnapshot, err = json.Marshal(snapshot)
				if err != nil {
					t.Fatal(err)
				}
				if entry == "paused restore" {
					store.sandbox.Phase = SandboxPhaseFullyReady
				} else if entry == "snapshot restore" {
					store.sandbox.SnapshotRef = "retained-snapshot"
				}
				err = svc.startSandbox(ctx, store.sandbox.TenantID, store.sandbox.ID)
			}
			if strings.HasSuffix(entry, "restore") {
				if !errors.Is(err, orchestrator.stop) || orchestrator.plan.DeferTools {
					t.Fatalf("restore must reach allocation without initializing: err=%v defer tools=%v", err, orchestrator.plan.DeferTools)
				}
				return
			}
			if !errors.Is(err, apperr.ErrSandboxCapabilityUnavailable) || store.createCalls != 0 || orchestrator.plan.Sandbox.ID != 0 {
				t.Fatalf("missing capability: err=%v sandbox writes=%d resource sandbox=%d", err, store.createCalls, orchestrator.plan.Sandbox.ID)
			}
		})
	}
}

func TestFrozenRuntimeCapabilityIdentitySurvivesCatalogChange(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(*Runtime)
	}{
		{name: "adapter level", mutate: func(runtime *Runtime) { runtime.AdapterLevel = RuntimeAdapterLevelPlugin }},
		{name: "capability implementation", mutate: func(runtime *Runtime) { runtime.CapabilityImpl = "changed-capability" }},
		{name: "plugin reference", mutate: func(runtime *Runtime) { runtime.PluginRef = "changed-plugin" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, store, orchestrator, req := platformSelftestFixture(t)
			snapshot := req.CompositionSnapshot
			snapshot.Runtimes[0].AdapterLevel = RuntimeAdapterLevelStandard
			snapshot.Runtimes[0].CapabilityImpl = BuiltinExecCapability
			snapshot.Runtimes[0].PluginRef = ""
			store.runtime.AdapterLevel = snapshot.Runtimes[0].AdapterLevel
			store.runtime.CapabilityImpl = snapshot.Runtimes[0].CapabilityImpl
			store.runtime.PluginRef = snapshot.Runtimes[0].PluginRef
			digest, err := RuntimeExecutionDigest(store.runtime.Eco, store.runtime.AdapterLevel, store.runtime.AdapterSpec, store.runtime.CapabilityImpl, store.runtime.PluginRef)
			if err != nil {
				t.Fatal(err)
			}
			snapshot.Runtimes[0].ExecutionDigest = digest
			store.image.ExecutionDigest = digest
			tt.mutate(&store.runtime)
			store.runtime.ExecutionDigest, err = RuntimeExecutionDigest(store.runtime.Eco, store.runtime.AdapterLevel, store.runtime.AdapterSpec, store.runtime.CapabilityImpl, store.runtime.PluginRef)
			if err != nil {
				t.Fatal(err)
			}
			sealTestComposition(t, &snapshot)

			plan, err := svc.planForSnapshot(t.Context(), snapshot)
			if err != nil || len(plan.Runtimes) != 1 {
				t.Fatalf("verified frozen identity was blocked: %v", err)
			}
			frozen := plan.Runtimes[0].Runtime
			if frozen.AdapterLevel != snapshot.Runtimes[0].AdapterLevel || frozen.CapabilityImpl != snapshot.Runtimes[0].CapabilityImpl || frozen.PluginRef != snapshot.Runtimes[0].PluginRef || frozen.ExecutionDigest != snapshot.Runtimes[0].ExecutionDigest {
				t.Fatalf("current catalog replaced frozen execution: %+v", frozen)
			}
			if store.createCalls != 0 || len(orchestrator.executedCommands) != 0 {
				t.Fatalf("read-only planning crossed a side-effect boundary: creates=%d execs=%d", store.createCalls, len(orchestrator.executedCommands))
			}
		})
	}
}

func TestFrozenRuntimeRequiresItsOwnVersionedProof(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*RuntimeImage)
	}{
		{"another image", func(image *RuntimeImage) { image.ID++ }},
		{"another execution contract", func(image *RuntimeImage) { image.ExecutionDigest = strings.Repeat("e", 64) }},
		{"pending", func(image *RuntimeImage) { image.SelftestStatus = RuntimeSelftestPending }},
		{"failed", func(image *RuntimeImage) { image.SelftestStatus = RuntimeSelftestFailed }},
	} {
		t.Run(test.name, func(t *testing.T) {
			svc, store, orchestrator, req := platformSelftestFixture(t)
			test.mutate(&store.image)
			if _, err := svc.planForSnapshot(t.Context(), req.CompositionSnapshot); !errors.Is(err, apperr.ErrSandboxRuntimeUnavailable) {
				t.Fatalf("unproved frozen runtime was admitted: %v", err)
			}
			if store.createCalls != 0 || len(orchestrator.executedCommands) != 0 {
				t.Fatal("unproved runtime crossed a side-effect boundary")
			}
		})
	}
}

func TestFrozenRuntimeExecutionDigestIsRequired(t *testing.T) {
	for _, digest := range []string{"", "abc", strings.Repeat("g", 64), strings.Repeat("A", 64)} {
		t.Run(digest, func(t *testing.T) {
			_, _, _, req := platformSelftestFixture(t)
			req.CompositionSnapshot.Runtimes[0].ExecutionDigest = digest
			if _, err := contracts.CanonicalSnapshotDigest(req.CompositionSnapshot); err == nil {
				t.Fatal("missing or malformed execution digest was accepted")
			}
		})
	}
}

func TestRuntimeCanCompileAndLoadInfraDependency(t *testing.T) {
	svc, store := networkCompositionFixture(t)
	store.runtime.AdapterSpec.RuntimeContainer.Ports = []workload.PortSpec{{Name: "rpc", ContainerPort: 8545, ServicePort: 8545, Protocol: "TCP"}}
	noWorkspace := false
	store.components["database"] = Tool{ID: 10, Code: "database", Category: "infra", Kind: SandboxToolKindInfra, Status: ToolStatusAvailable,
		ResourceSpec: ToolResourceSpec{
			Components: []workload.ComponentSpec{{Name: "worker", ImageURL: store.image.ImageURL, MountWorkspace: &noWorkspace,
				Ports: []workload.PortSpec{{Name: "api", ContainerPort: 9000, ServicePort: 9000, Protocol: "TCP"}}}},
			Services: []workload.ServiceSpec{{Name: "infra-database", Component: "worker",
				Ports: []workload.ServicePortSpec{{Name: "api", Port: 9000, TargetPort: "api", Protocol: "TCP"}}}},
			Capabilities: CapabilityConstraints{Placement: "sandbox"},
		}}
	spec := contracts.SandboxCompositionSpec{ID: "runtime-dependency", AccessProfile: contracts.SandboxAccessJudgePrivate,
		Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: store.runtime.Code, ImageVersion: store.image.Version}},
		Infra:    []contracts.CompositionComponentRef{{Code: "database", Selection: "explicit"}},
		Links: []contracts.CompositionLink{{SourceComponent: "chain", SourceEndpoint: "rpc", TargetComponent: "database", TargetEndpoint: "api",
			Protocol: "TCP", AccessScope: "sandbox", ConfigBinding: "env:DATABASE_URL", RequiredAtStart: true}},
	}
	snapshot, err := CompilePlatformSandboxComposition(context.Background(), networkCompositionStore{store}, runtimeSelftestConfig(store.image.ImageURL), spec, nil)
	if err != nil {
		t.Fatalf("runtime cannot compile a declared infra dependency: %v", err)
	}
	plan, err := svc.planForSnapshot(context.Background(), snapshot)
	if err != nil || len(plan.Runtimes) != 1 || len(plan.Tools) != 1 {
		t.Fatalf("compiled dependency cannot load: plan=%+v err=%v", plan, err)
	}
	rules := plan.Runtimes[0].Runtime.AdapterSpec.NetworkRules
	if len(rules) != 1 || rules[0].From != "chain-sandbox" || rules[0].To != toolComponentPodName("database", "worker") {
		t.Fatalf("runtime dependency did not retain real Pod targets: %+v", rules)
	}
}

func TestCompositionPreviewAndFreezeShareConnectionAdmission(t *testing.T) {
	for _, tt := range []struct {
		name, scope, protocol, targetEndpoint string
		accepted                              bool
	}{
		{"valid", "sandbox", "TCP", "rpc", true},
		{"invalid scope", "public", "TCP", "rpc", false},
		{"unsupported protocol", "sandbox", "UDP", "rpc", false},
		{"unknown endpoint", "sandbox", "TCP", "missing", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, store := networkCompositionFixture(t)
			catalogStore := networkCompositionStore{store}
			svc.store = catalogStore
			store.runtime.AdapterSpec.RuntimeContainer.Ports = []workload.PortSpec{{Name: "rpc", ContainerPort: 9000, ServicePort: 8000, Protocol: "TCP"}}
			spec := contracts.SandboxCompositionSpec{ID: "shared-connection", AccessProfile: contracts.SandboxAccessJudgePrivate,
				Runtimes: []contracts.CompositionRuntimeRef{
					{InstanceCode: "chain", Code: store.runtime.Code, ImageVersion: store.image.Version},
					{InstanceCode: "peer", Code: store.runtime.Code, ImageVersion: store.image.Version},
				},
				Links: []contracts.CompositionLink{{SourceComponent: "chain", SourceEndpoint: "rpc", TargetComponent: "peer", TargetEndpoint: tt.targetEndpoint,
					Protocol: tt.protocol, AccessScope: tt.scope, ConfigBinding: "env:TARGET"}},
			}
			ctx := context.Background()
			preview, previewErr := svc.PreviewComposition(ctx, CompositionPreviewRequest{
				Runtimes: spec.Runtimes, Links: spec.Links,
			})
			if store.snapshotWrites != 0 {
				t.Fatalf("preview wrote %d snapshots", store.snapshotWrites)
			}
			snapshot, freezeErr := CompilePlatformSandboxComposition(ctx, catalogStore, svc.cfg, spec, nil)
			if !tt.accepted {
				if previewErr == nil || freezeErr == nil || store.snapshotWrites != 0 {
					t.Fatalf("rejected connection: preview=%v freeze=%v writes=%d", previewErr, freezeErr, store.snapshotWrites)
				}
				return
			}
			if previewErr != nil || freezeErr != nil {
				t.Fatalf("expected accepted connection: preview=%v freeze=%v", previewErr, freezeErr)
			}
			if !preview.Complete || !slices.Equal(preview.Links, spec.Links) || !slices.Equal(snapshot.Spec.Links, preview.Links) || snapshot.Digest == "" || store.snapshotWrites != 1 {
				t.Fatalf("connection not preserved: preview=%+v frozen links=%+v digest=%q writes=%d", preview, snapshot.Spec.Links, snapshot.Digest, store.snapshotWrites)
			}
		})
	}
}

func TestCompositionLinksUseServiceAddressAndPodPort(t *testing.T) {
	for _, sourceRuntime := range []bool{true, false} {
		for _, targetRuntime := range []bool{true, false} {
			for _, mapping := range []string{"same", "remapped", "renamed", "collision"} {
				if targetRuntime && (mapping == "renamed" || mapping == "collision") {
					continue
				}
				for _, protocol := range []string{"TCP", "HTTP", "HTTPS", "WS", "WSS", "GRPC"} {
					t.Run(fmt.Sprintf("source-runtime=%t/target-runtime=%t/%s/%s", sourceRuntime, targetRuntime, mapping, protocol), func(t *testing.T) {
						svc, store := networkCompositionFixture(t)
						const servicePort int32 = 8000
						containerPort, portName := servicePort, "api"
						if mapping != "same" {
							containerPort = 9000
							if mapping != "remapped" {
								portName = "backend"
							}
						}
						noWorkspace := false
						store.runtime.AdapterSpec.RuntimeContainer.Ports = []workload.PortSpec{{Name: "rpc", ContainerPort: containerPort, ServicePort: servicePort, Protocol: "TCP"}}
						store.runtime.AdapterSpec.Capabilities.Provides = []CapabilityRef{{Name: "test-api", Version: "1"}}
						spec := contracts.SandboxCompositionSpec{ID: "port-mapping", AccessProfile: contracts.SandboxAccessJudgePrivate,
							Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: store.runtime.Code, ImageVersion: store.image.Version}}}
						source, sourceEndpoint, sourceRole := "chain", "rpc", "chain-sandbox"
						if !sourceRuntime {
							source, sourceEndpoint, sourceRole = "client", "component", toolComponentPodName("client", "worker")
							store.components["client"] = Tool{ID: 11, Code: "client", Category: "tool", Kind: SandboxToolKindCommand, Status: ToolStatusAvailable,
								ResourceSpec: ToolResourceSpec{Components: []workload.ComponentSpec{{Name: "worker", ImageURL: store.image.ImageURL, MountWorkspace: &noWorkspace}},
									Capabilities: CapabilityConstraints{Placement: "sandbox"},
									Bindings:     []ComponentBinding{{Name: "target", SourceComponent: "worker", SourceEndpoint: "component", Capability: CapabilityRef{Name: "test-api", Version: "1"}, Endpoint: "api", Protocol: protocol, ConfigBinding: "env:TARGET"}}}}
							spec.Tools = []contracts.CompositionComponentRef{{Code: "client", Selection: "explicit"}}
						}
						target, targetEndpoint, targetRole, targetService := "database", "api", toolComponentPodName("database", "worker"), "infra-database"
						if targetRuntime {
							target, targetEndpoint, targetRole, targetService = "peer", "rpc", "peer-sandbox", "runtime-peer-sandbox"
							spec.Runtimes = append(spec.Runtimes, contracts.CompositionRuntimeRef{InstanceCode: "peer", Code: store.runtime.Code, ImageVersion: store.image.Version})
							if !sourceRuntime {
								client := store.components["client"]
								client.ResourceSpec.Bindings[0].Endpoint = "rpc"
								store.components["client"] = client
							}
						} else {
							ports := []workload.PortSpec{{Name: portName, ContainerPort: containerPort, ServicePort: servicePort, Protocol: "TCP"}}
							if mapping == "collision" {
								ports = append(ports, workload.PortSpec{Name: "api", ContainerPort: 9001, Protocol: "TCP"})
							}
							store.components["database"] = Tool{ID: 10, Code: "database", Category: "infra", Kind: SandboxToolKindInfra, Status: ToolStatusAvailable,
								ResourceSpec: ToolResourceSpec{Components: []workload.ComponentSpec{{Name: "worker", ImageURL: store.image.ImageURL, MountWorkspace: &noWorkspace, Ports: ports}},
									Services:     []workload.ServiceSpec{{Name: targetService, Component: "worker", Ports: []workload.ServicePortSpec{{Name: "api", Port: servicePort, TargetPort: portName, Protocol: "TCP"}}}},
									Capabilities: CapabilityConstraints{Placement: "sandbox", Provides: []CapabilityRef{{Name: "test-api", Version: "1"}}}}}
							spec.Infra = []contracts.CompositionComponentRef{{Code: "database", Selection: "explicit"}}
						}
						spec.Links = []contracts.CompositionLink{{SourceComponent: source, SourceEndpoint: sourceEndpoint, TargetComponent: target, TargetEndpoint: targetEndpoint,
							Protocol: protocol, AccessScope: "sandbox", ConfigBinding: "env:TARGET"}}
						snapshot, err := CompilePlatformSandboxComposition(context.Background(), networkCompositionStore{store}, runtimeSelftestConfig(store.image.ImageURL), spec, nil)
						if err != nil {
							t.Fatal(err)
						}
						plan, err := svc.planForSnapshot(context.Background(), snapshot)
						if err != nil {
							t.Fatal(err)
						}
						var env []workload.EnvVarSpec
						if sourceRuntime {
							runtime, _ := plan.RuntimeInstance(source)
							env = runtime.Runtime.AdapterSpec.RuntimeContainer.Env
						} else {
							for _, tool := range plan.Tools {
								if tool.Code == source {
									env = tool.ResourceSpec.Components[0].Env
								}
							}
						}
						want := fmt.Sprintf("%s:%d", targetService, servicePort)
						if protocol != "TCP" && protocol != "GRPC" {
							want = strings.ToLower(protocol) + "://" + want
						}
						if len(env) != 1 || env[0].Name != "TARGET" || env[0].Value != want {
							t.Fatalf("connection address=%+v want=%s", env, want)
						}
						orchestrator := &K8sOrchestrator{}
						policies := append(orchestrator.allowSandboxPodLinkPolicies(plan), orchestrator.allowToolPodLinkPolicies(plan)...)
						if len(policies) != 2 {
							t.Fatalf("expected two link policies, got %d", len(policies))
						}
						for _, policy := range policies {
							if len(policy.Spec.Ingress) > 0 {
								rule := policy.Spec.Ingress[0]
								if policy.Spec.PodSelector.MatchLabels["chaimir.io/pod-role"] != targetRole || rule.From[0].PodSelector.MatchLabels["chaimir.io/pod-role"] != sourceRole || len(rule.Ports) != 1 || rule.Ports[0].Port.IntVal != containerPort {
									t.Fatalf("ingress does not match target Pod port: %+v", policy.Spec)
								}
							} else {
								rule := policy.Spec.Egress[0]
								if policy.Spec.PodSelector.MatchLabels["chaimir.io/pod-role"] != sourceRole || rule.To[0].PodSelector.MatchLabels["chaimir.io/pod-role"] != targetRole || len(rule.Ports) != 1 || rule.Ports[0].Port.IntVal != containerPort {
									t.Fatalf("egress does not match target Pod port: %+v", policy.Spec)
								}
							}
						}
					})
				}
			}
		}
	}
}

func TestFrozenToolNetworkPortsResolveBeforePolicy(t *testing.T) {
	for _, target := range []string{"local", "runtime", "tool"} {
		for _, tt := range []struct {
			name  string
			ports []workload.NetworkPortRef
			valid bool
		}{
			{"named", []workload.NetworkPortRef{{Name: "rpc"}}, true},
			{"name-overrides-number", []workload.NetworkPortRef{{Name: "rpc", Port: 8000}}, true},
			{"number", []workload.NetworkPortRef{{Port: 9000}}, true},
			{"unknown-name", []workload.NetworkPortRef{{Name: "missing", Port: 9000}}, false},
			{"unknown-number", []workload.NetworkPortRef{{Port: 8000}}, false},
			{"duplicate", []workload.NetworkPortRef{{Name: "rpc"}, {Port: 9000}}, false},
			{"empty", nil, false},
		} {
			t.Run(target+"/"+tt.name, func(t *testing.T) {
				svc, store := networkCompositionFixture(t)
				store.runtime.AdapterSpec.RuntimeContainer.Ports = []workload.PortSpec{{Name: "rpc", ContainerPort: 9000, ServicePort: 8000, Protocol: "TCP"}}
				noWorkspace := false
				to := "backend"
				switch target {
				case "runtime":
					to = "chain-sandbox"
				case "tool":
					to = toolComponentPodName("database", "backend")
				}
				store.components["database"] = Tool{ID: 10, Code: "database", Category: "infra", Kind: SandboxToolKindInfra, Status: ToolStatusAvailable,
					ResourceSpec: ToolResourceSpec{Capabilities: CapabilityConstraints{Placement: "sandbox"},
						Components: []workload.ComponentSpec{
							{Name: "worker", ImageURL: store.image.ImageURL, MountWorkspace: &noWorkspace},
							{Name: "backend", ImageURL: store.image.ImageURL, MountWorkspace: &noWorkspace, Ports: []workload.PortSpec{{Name: "rpc", ContainerPort: 9000, Protocol: "TCP"}}},
						},
						NetworkRules: []workload.NetworkRuleSpec{{Name: "read-api", From: "worker", To: to, Ports: append([]workload.NetworkPortRef(nil), tt.ports...)}},
					}}
				spec := contracts.SandboxCompositionSpec{ID: "named-network", AccessProfile: contracts.SandboxAccessJudgePrivate,
					Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: store.runtime.Code, ImageVersion: store.image.Version}},
					Infra:    []contracts.CompositionComponentRef{{Code: "database", Selection: "explicit"}}}
				snapshot, err := CompilePlatformSandboxComposition(context.Background(), networkCompositionStore{store}, runtimeSelftestConfig(store.image.ImageURL), spec, nil)
				if !tt.valid {
					if err == nil {
						t.Fatal("invalid network port reached frozen snapshot")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				var frozen ToolResourceSpec
				if err := json.Unmarshal(snapshot.Components[0].ResourceSpec, &frozen); err != nil {
					t.Fatal(err)
				}
				if got := frozen.NetworkRules[0].Ports[0].Port; got != 9000 {
					t.Errorf("snapshot did not resolve named port: got=%d", got)
				}
				// 冻结装载也必须解析名称，不能依赖编译时留在内存里的数值。
				if tt.ports[0].Name != "" {
					frozen.NetworkRules[0].Ports[0].Port = 0
					snapshot.Components[0].ResourceSpec, err = json.Marshal(frozen)
					if err != nil {
						t.Fatal(err)
					}
					sealTestComposition(t, &snapshot)
				}
				plan, err := svc.planForSnapshot(context.Background(), snapshot)
				if err != nil {
					t.Fatal(err)
				}
				for _, policy := range (&K8sOrchestrator{}).allowToolPodLinkPolicies(plan) {
					if len(policy.Spec.Ingress) > 0 {
						if got := policy.Spec.Ingress[0].Ports[0].Port.IntVal; got != 9000 {
							t.Errorf("ingress uses unresolved port %d", got)
						}
					} else if got := policy.Spec.Egress[0].Ports[0].Port.IntVal; got != 9000 {
						t.Errorf("egress uses unresolved port %d", got)
					}
				}
			})
		}
	}
}

func TestCompositionRejectsUnsupportedLinkProtocols(t *testing.T) {
	for _, protocol := range []string{"UDP", "SCTP", "ICMP", ""} {
		t.Run(protocol, func(t *testing.T) {
			_, store := networkCompositionFixture(t)
			transport := "TCP"
			if protocol == "UDP" {
				transport = "UDP"
			}
			store.runtime.AdapterSpec.RuntimeContainer.Ports = []workload.PortSpec{{Name: "rpc", ContainerPort: 9000, ServicePort: 8000, Protocol: transport}}
			spec := contracts.SandboxCompositionSpec{ID: "unsupported-protocol", AccessProfile: contracts.SandboxAccessJudgePrivate,
				Runtimes: []contracts.CompositionRuntimeRef{
					{InstanceCode: "chain", Code: store.runtime.Code, ImageVersion: store.image.Version},
					{InstanceCode: "peer", Code: store.runtime.Code, ImageVersion: store.image.Version},
				},
				Links: []contracts.CompositionLink{{SourceComponent: "chain", SourceEndpoint: "rpc", TargetComponent: "peer", TargetEndpoint: "rpc", Protocol: protocol, AccessScope: "sandbox", ConfigBinding: "env:TARGET"}},
			}
			if _, err := CompilePlatformSandboxComposition(context.Background(), networkCompositionStore{store}, runtimeSelftestConfig(store.image.ImageURL), spec, nil); err == nil {
				t.Fatal("unsupported protocol produced a frozen connection")
			}
		})
	}
}

func TestServiceAdmissionMatchesCompilationAndFrozenLoading(t *testing.T) {
	for _, mode := range []string{"distinct", "service-default-tcp", "service-udp", "tool-tool", "tool-runtime", "same-tool", "invalid-name", "runtime-port-collision", "runtime-invalid-port-name", "unknown-component", "unknown-target-port", "service-tcp-to-udp", "service-udp-to-tcp", "route-duplicate", "route-udp", "route-query", "route-fragment"} {
		for _, entry := range []string{"compile", "frozen-load"} {
			t.Run(mode+"/"+entry, func(t *testing.T) {
				svc, store := networkCompositionFixture(t)
				store.runtime.AdapterSpec.RuntimeContainer.Ports = []workload.PortSpec{{Name: "rpc", ContainerPort: 9000, ServicePort: 8000, Protocol: "TCP"}}
				noWorkspace := false
				for i, code := range []string{"left", "right"} {
					store.components[code] = Tool{ID: int64(10 + i), Code: code, Category: "infra", Kind: SandboxToolKindInfra, Status: ToolStatusAvailable,
						ResourceSpec: ToolResourceSpec{Capabilities: CapabilityConstraints{Placement: "sandbox"},
							Components: []workload.ComponentSpec{{Name: "worker", ImageURL: store.image.ImageURL, MountWorkspace: &noWorkspace,
								Ports: []workload.PortSpec{{Name: "api", ContainerPort: 9000, Protocol: "TCP"}}}},
							Services: []workload.ServiceSpec{{Name: "service-" + code, Component: "worker", Ports: []workload.ServicePortSpec{{Name: "api", Port: 8000, TargetPort: "api", Protocol: "TCP"}}}},
						}}
				}
				spec := contracts.SandboxCompositionSpec{ID: "service-admission", AccessProfile: contracts.SandboxAccessJudgePrivate,
					Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: store.runtime.Code, ImageVersion: store.image.Version}},
					Infra:    []contracts.CompositionComponentRef{{Code: "left", Selection: "explicit"}, {Code: "right", Selection: "explicit"}}}
				var snapshot contracts.SandboxCompositionSnapshot
				var err error
				if entry == "frozen-load" {
					snapshot, err = CompilePlatformSandboxComposition(context.Background(), networkCompositionStore{store}, runtimeSelftestConfig(store.image.ImageURL), spec, nil)
					if err != nil {
						t.Fatal(err)
					}
				}
				right := store.components["right"]
				switch mode {
				case "tool-tool":
					right.ResourceSpec.Services[0].Name = "service-left"
				case "tool-runtime":
					right.ResourceSpec.Services[0].Name = "runtime-chain-sandbox"
				case "same-tool":
					right.ResourceSpec.Services = append(right.ResourceSpec.Services, right.ResourceSpec.Services[0])
				case "invalid-name":
					right.ResourceSpec.Services[0].Name = "1invalid"
				case "runtime-port-collision":
					store.runtime.AdapterSpec.RuntimeContainer.Ports = append(store.runtime.AdapterSpec.RuntimeContainer.Ports,
						workload.PortSpec{Name: "rpc-alt", ContainerPort: 9001, ServicePort: 8000, Protocol: "TCP"})
				case "runtime-invalid-port-name":
					store.runtime.AdapterSpec.RuntimeContainer.Ports[0].Name = "rpc_invalid"
				case "unknown-component":
					right.ResourceSpec.Services[0].Component = "missing"
				case "unknown-target-port":
					right.ResourceSpec.Services[0].Ports[0].TargetPort = "missing"
				case "service-tcp-to-udp":
					right.ResourceSpec.Components[0].Ports[0].Protocol = "UDP"
				case "service-udp-to-tcp":
					right.ResourceSpec.Services[0].Ports[0].Protocol = "UDP"
				case "service-default-tcp":
					right.ResourceSpec.Services[0].Ports[0].Protocol = ""
					right.ResourceSpec.Components[0].Ports[0].Protocol = ""
				case "service-udp":
					right.ResourceSpec.Services[0].Ports[0].Protocol = "UDP"
					right.ResourceSpec.Components[0].Ports[0].Protocol = "UDP"
				case "route-duplicate", "route-udp", "route-query", "route-fragment":
					right.ResourceSpec.Routes = []workload.RouteSpec{{PathPrefix: "/", Service: "service-right", Port: "api"}}
					switch mode {
					case "route-duplicate":
						right.ResourceSpec.Routes = append(right.ResourceSpec.Routes, right.ResourceSpec.Routes[0])
					case "route-udp":
						right.ResourceSpec.Services[0].Ports[0].Protocol = "UDP"
						right.ResourceSpec.Components[0].Ports[0].Protocol = "UDP"
					case "route-query":
						right.ResourceSpec.Routes[0].PathPrefix = "/api?bad=1"
					case "route-fragment":
						right.ResourceSpec.Routes[0].PathPrefix = "/api#bad"
					}
				}
				store.components["right"] = right
				if entry == "compile" {
					_, err = CompilePlatformSandboxComposition(context.Background(), networkCompositionStore{store}, runtimeSelftestConfig(store.image.ImageURL), spec, nil)
				} else {
					snapshot.Runtimes[0].AdapterSpec, err = json.Marshal(store.runtime.AdapterSpec)
					if err != nil {
						t.Fatal(err)
					}
					for i := range snapshot.Components {
						component := &snapshot.Components[i]
						component.ResourceSpec, err = json.Marshal(store.components[component.Code].ResourceSpec)
						if err != nil {
							t.Fatal(err)
						}
					}
					sealTestComposition(t, &snapshot)
					_, err = svc.planForSnapshot(context.Background(), snapshot)
				}
				validMode := mode == "distinct" || mode == "service-default-tcp" || mode == "service-udp"
				if (err == nil) != validMode {
					t.Fatalf("service admission disagrees: error=%v wantValid=%t", err, validMode)
				}
			})
		}
	}
}

func prepullTestSnapshot(t *testing.T, runtime Runtime, image RuntimeImage, tools []Tool) contracts.SandboxCompositionSnapshot {
	t.Helper()
	if image.Version == "" {
		image.Version = "test"
	}
	adapterRaw, err := json.Marshal(runtime.AdapterSpec)
	if err != nil {
		t.Fatalf("编码运行时适配器快照失败: %v", err)
	}
	snapshot := contracts.SandboxCompositionSnapshot{
		Workspace: testFrozenWorkspace(t),
		Spec: contracts.SandboxCompositionSpec{
			ID: "test-prepull", Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "source-chain", Code: runtime.Code, ImageVersion: image.Version}}, AccessProfile: contracts.SandboxAccessExperiment,
		},
		Runtimes: []contracts.CompiledRuntimeSnapshot{{
			RuntimeID: runtime.ID, ImageID: image.ID, Code: runtime.Code, Eco: runtime.Eco,
			AdapterSpec: adapterRaw, ExecutionDigest: runtime.ExecutionDigest, ImageURL: image.ImageURL, ImageVersion: image.Version,
			InstanceCode: "source-chain",
		}},
	}
	for _, tool := range tools {
		resourceRaw, err := json.Marshal(tool.ResourceSpec)
		if err != nil {
			t.Fatalf("编码工具 %s 快照失败: %v", tool.Code, err)
		}
		snapshot.Components = append(snapshot.Components, contracts.CompiledComponentSnapshot{ComponentID: tool.ID, Category: "tool", Code: tool.Code, Kind: tool.Kind, ResourceSpec: resourceRaw})
	}
	snapshot.ImageClosure, err = BuildImageClosure(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

type imageDisableStore struct {
	Store
	TxStore
	runtime    Runtime
	image      RuntimeImage
	runtimes   map[int64]Runtime
	images     map[int64]RuntimeImage
	tool       Tool
	snapshot   []byte
	attempt    CompositionPrepull
	persistErr error
}

func (s *imageDisableStore) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	image, attempt := s.image, s.attempt
	if err := fn(ctx, s); err != nil {
		s.image, s.attempt = image, attempt
		return err
	}
	return nil
}

func (s *imageDisableStore) GetRuntimeImageByID(_ context.Context, runtimeID, imageID int64) (RuntimeImage, error) {
	if s.image.RuntimeID == runtimeID && s.image.ID == imageID {
		return s.image, nil
	}
	if image, ok := s.images[imageID]; ok && image.RuntimeID == runtimeID {
		return image, nil
	}
	return RuntimeImage{}, pgx.ErrNoRows
}
func (s *imageDisableStore) GetRuntimeImageByIDForUpdate(ctx context.Context, runtimeID, imageID int64) (RuntimeImage, error) {
	return s.GetRuntimeImageByID(ctx, runtimeID, imageID)
}
func (s *imageDisableStore) GetRuntimeByID(_ context.Context, id int64) (Runtime, error) {
	if id == s.runtime.ID {
		return s.runtime, nil
	}
	if runtime, ok := s.runtimes[id]; ok {
		return runtime, nil
	}
	return Runtime{}, pgx.ErrNoRows
}
func (s *imageDisableStore) GetToolByCode(_ context.Context, code string) (Tool, error) {
	if s.tool.Code == code {
		return s.tool, nil
	}
	return Tool{}, pgx.ErrNoRows
}
func (s *imageDisableStore) GetCompositionSnapshot(context.Context, string) ([]byte, error) {
	return s.snapshot, nil
}
func (s *imageDisableStore) GetCompositionPrepullForUpdate(context.Context, string, string) (CompositionPrepull, error) {
	if s.attempt.AttemptID == "" {
		return CompositionPrepull{}, pgx.ErrNoRows
	}
	return s.attempt, nil
}

func (s *imageDisableStore) CompositionPrepullReady(context.Context, string, string) (bool, error) {
	return s.attempt.Status == ImagePrepullSucceeded, nil
}
func (s *imageDisableStore) StartCompositionPrepull(_ context.Context, targetKey, digest, attemptID string, detail []byte, staleBefore time.Time) (CompositionPrepull, error) {
	var snapshot contracts.SandboxCompositionSnapshot
	if err := json.Unmarshal(s.snapshot, &snapshot); err != nil {
		return CompositionPrepull{}, err
	}
	closure, err := json.Marshal(snapshot.ImageClosure)
	if err != nil {
		return CompositionPrepull{}, err
	}
	s.attempt = CompositionPrepull{TargetKey: targetKey, CompositionDigest: digest, AttemptID: attemptID,
		Status: ImagePrepullRunning, StartedAt: time.Now(), ImageClosure: closure, Detail: detail}
	return s.attempt, nil
}
func (s *imageDisableStore) UpdateCompositionPrepull(_ context.Context, _, _, attemptID string, status int16, desired, ready int32, detail []byte) (CompositionPrepull, error) {
	if s.attempt.AttemptID != attemptID || s.attempt.Status != ImagePrepullRunning {
		return CompositionPrepull{}, pgx.ErrNoRows
	}
	s.attempt.Status, s.attempt.DesiredNodes, s.attempt.ReadyNodes, s.attempt.Detail = status, desired, ready, detail
	return s.attempt, nil
}
func (s *imageDisableStore) DisableRuntimeImage(context.Context, int64, int64) (RuntimeImage, error) {
	if s.persistErr != nil {
		return RuntimeImage{}, s.persistErr
	}
	s.image.Status = RuntimeImageStatusDisabled
	return s.image, nil
}

type compositionPublicationStore struct {
	*platformSelftestStore
	snapshot []byte
	inTx     bool
	joins    int
}

func (s *compositionPublicationStore) JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if !s.inTx || tenantID != 5 {
		return errors.New("missing publication transaction")
	}
	s.joins++
	return fn(ctx, s)
}
func (s *compositionPublicationStore) GetCompositionSnapshot(context.Context, string) ([]byte, error) {
	return s.snapshot, nil
}
func TestCompositionPublicationChecksCatalogInCallerTransaction(t *testing.T) {
	for _, mode := range []string{"accepted", "runtime-delisted", "image-delisted", "tool-delisted", "proof-failed", "prepull-pending", "image-revoked", "corrupt", "missing-transaction", "wrong-tenant"} {
		t.Run(mode, func(t *testing.T) {
			svc, base, orchestrator, req := platformSelftestFixture(t)
			base.components["helper"] = Tool{ID: 10, Code: "helper", Status: ToolStatusAvailable}
			raw, err := json.Marshal(ToolResourceSpec{Components: []workload.ComponentSpec{{Name: "worker", ImageURL: base.image.ImageURL}}})
			if err != nil {
				t.Fatal(err)
			}
			req.CompositionSnapshot.Components = []contracts.CompiledComponentSnapshot{{ComponentID: 10, Code: "helper", Category: "tool", Kind: SandboxToolKindCommand, ResourceSpec: raw}}
			sealTestComposition(t, &req.CompositionSnapshot)
			snapshot, err := json.Marshal(req.CompositionSnapshot)
			if err != nil {
				t.Fatal(err)
			}
			store := &compositionPublicationStore{platformSelftestStore: base, snapshot: snapshot, inTx: true}
			svc.store = store
			digests := []string{req.CompositionSnapshot.Digest, req.CompositionSnapshot.Digest}
			if err := svc.ValidateCompositionPublication(t.Context(), 5, digests); err != nil {
				t.Fatalf("baseline publication: %v", err)
			}
			tenantID := int64(5)
			switch mode {
			case "runtime-delisted":
				store.runtime.Status = RuntimeStatusDisabled
			case "image-delisted":
				store.image.Status = RuntimeImageStatusDisabled
			case "tool-delisted":
				tool := store.components["helper"]
				tool.Status = ToolStatusDisabled
				store.components["helper"] = tool
			case "proof-failed":
				store.image.SelftestStatus = RuntimeSelftestFailed
			case "prepull-pending":
				store.prepullStatus = ImagePrepullRunning
			case "image-revoked":
				svc.cfg.PlatformImageAttestations = nil
			case "corrupt":
				store.snapshot = []byte(`{}`)
			case "missing-transaction":
				store.inTx = false
			case "wrong-tenant":
				tenantID = 6
			}
			err = svc.ValidateCompositionPublication(t.Context(), tenantID, digests)
			if (err == nil) != (mode == "accepted") {
				t.Fatalf("publication mode=%s: %v", mode, err)
			}
			if store.snapshotWrites != 0 || store.createCalls != 0 || orchestrator.plan.Sandbox.ID != 0 {
				t.Fatal("publication check performed a write or resource action")
			}
		})
	}
}

func TestRuntimeImageDelistingPreservesFrozenProof(t *testing.T) {
	for _, mode := range []string{"succeeded", "running", "persistence-failure", "audit-failure", "missing-image", "invalid-id"} {
		t.Run(mode, func(t *testing.T) {
			svc, base, _ := terminalRecheckFixture(t)
			original := CompositionPrepull{AttemptID: "existing", Status: ImagePrepullSucceeded, Detail: []byte(`{"result":"succeeded"}`)}
			if mode == "running" {
				original.Status = ImagePrepullRunning
			}
			store := &imageDisableStore{runtime: base.runtime, image: base.image, attempt: original}
			orchestrator := &imageDisableOrchestrator{daemonSet: true}
			svc.store, svc.orchestrator, svc.audit = store, orchestrator, sandboxCreationAudit{}
			runtimeID, imageID := base.runtime.ID, base.image.ID
			var want error
			switch mode {
			case "persistence-failure":
				store.persistErr = errors.New("catalog write failed")
				want = apperr.ErrSandboxImageDisableFailed
			case "audit-failure":
				svc.audit = sandboxCreationAudit{err: errors.New("audit write failed")}
				want = apperr.ErrSandboxAuditFailed
			case "missing-image":
				imageID++
				want = apperr.ErrSandboxRuntimeImageNotFound
			case "invalid-id":
				imageID = 0
				want = apperr.ErrSandboxImageDisableParamInvalid
			}
			ctx := tenant.WithContext(t.Context(), tenant.Identity{IsPlatform: true, AccountID: 7})
			image, err := svc.DisableRuntimeImage(ctx, runtimeID, imageID)
			if !errors.Is(err, want) {
				t.Fatalf("delisting result: %v, want %v", err, want)
			}
			if want == nil {
				if image.Status != RuntimeImageStatusDisabled || store.image.Status != RuntimeImageStatusDisabled {
					t.Fatal("catalog selection remained open")
				}
				if _, err := svc.DisableRuntimeImage(ctx, runtimeID, imageID); err != nil {
					t.Fatalf("repeat delisting: %v", err)
				}
			} else if store.image.Status != base.image.Status {
				t.Fatal("failed transaction changed catalog status")
			}
			if !reflect.DeepEqual(store.attempt, original) || !orchestrator.daemonSet || orchestrator.cleanupCalls != 0 {
				t.Fatalf("catalog delisting altered an existing proof or workload: %+v cleanup=%d", store.attempt, orchestrator.cleanupCalls)
			}
		})
	}
}

type imageDisableOrchestrator struct {
	Orchestrator
	duringPrepull func()
	cleanupErr    error
	daemonSet     bool
	cleanupCalls  int
	prepullCalls  int
	target        *PrepullTarget
	cleaned       []CompositionPrepull
}

func testPrepullTarget() PrepullTarget {
	return PrepullTarget{Key: strings.Repeat("a", 64), Nodes: []PrepullNode{{Name: "worker", UID: "node-1"}}}
}

func (o *imageDisableOrchestrator) CurrentPrepullTarget(context.Context) (PrepullTarget, error) {
	if o.target != nil {
		return *o.target, nil
	}
	return testPrepullTarget(), nil
}

func (o *imageDisableOrchestrator) PrepullComposition(context.Context, CompositionPrepull, PrepullTarget, []PrepullImageSpec, func(PrepullResult) error) (PrepullResult, error) {
	o.prepullCalls++
	if o.duringPrepull != nil {
		o.duringPrepull()
	}
	// 模拟目录变更发生后，预拉取收到 K8s 创建成功的响应。
	o.daemonSet = true
	return PrepullResult{DesiredNodes: 1, ReadyNodes: 1, DaemonSet: "late-prepull"}, nil
}

func TestPrepullChecksAllCompositionMembers(t *testing.T) {
	for _, scenario := range []string{"admitted", "onboarding", "partner-disabled", "partner-image-disabled", "partner-identity-changed", "partner-version-changed", "tool-disabled", "tool-identity-changed", "during-partner-disabled", "during-partner-image-disabled", "during-tool-disabled", "during-primary-delisted", "during-target-changed"} {
		t.Run(scenario, func(t *testing.T) {
			svc, base, _ := terminalRecheckFixture(t)
			base.runtime.AdapterSpec.RuntimeContainer.PrepullCommand = []string{"selftest"}
			base.runtime.AdapterSpec.InfraSidecars[0].PrepullCommand = []string{"init-selftest"}
			base.runtime.AdapterSpec.InfraSidecars = append(base.runtime.AdapterSpec.InfraSidecars, workload.ComponentSpec{
				Name: "hold", ImageURL: base.image.ImageURL, PrepullCommand: []string{"sidecar-check"},
			})
			partner := base.runtime
			partner.ID, partner.Code = 3, "partner"
			image := base.image
			image.ID, image.RuntimeID = 4, partner.ID
			tool := Tool{ID: 5, Code: "terminal", Kind: SandboxToolKindBuiltin, Status: ToolStatusAvailable}
			snapshot := prepullTestSnapshot(t, base.runtime, base.image, []Tool{tool})
			other := prepullTestSnapshot(t, partner, image, nil)
			other.Spec.Runtimes[0].InstanceCode, other.Runtimes[0].InstanceCode = "partner-chain", "partner-chain"
			snapshot.Spec.Runtimes = append(snapshot.Spec.Runtimes, other.Spec.Runtimes...)
			snapshot.Runtimes = append(snapshot.Runtimes, other.Runtimes...)
			sealTestComposition(t, &snapshot)
			raw, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			store := &imageDisableStore{runtime: base.runtime, image: base.image, snapshot: raw,
				runtimes: map[int64]Runtime{partner.ID: partner}, images: map[int64]RuntimeImage{image.ID: image}, tool: tool}
			orchestrator := &imageDisableOrchestrator{}
			change := func() {
				switch strings.TrimPrefix(scenario, "during-") {
				case "onboarding":
					partner.Status, partner.SelftestStatus = RuntimeStatusOnboarding, RuntimeSelftestPending
				case "partner-disabled":
					partner.Status = RuntimeStatusDisabled
				case "partner-image-disabled":
					image.Status = RuntimeImageStatusDisabled
				case "partner-identity-changed":
					partner.Code = "replaced"
				case "partner-version-changed":
					image.Version = "replaced"
				case "tool-disabled":
					store.tool.Status = ToolStatusDisabled
				case "tool-identity-changed":
					store.tool.ID++
				case "primary-delisted":
					ctx := tenant.WithContext(t.Context(), tenant.Identity{IsPlatform: true, AccountID: 7})
					if _, err := svc.DisableRuntimeImage(ctx, store.image.RuntimeID, store.image.ID); err != nil {
						t.Fatalf("delist during prepull: %v", err)
					}
				case "target-changed":
					orchestrator.target = &PrepullTarget{Key: strings.Repeat("b", 64), Nodes: []PrepullNode{{Name: "worker", UID: "replacement"}}}
				}
				store.runtimes[partner.ID], store.images[image.ID] = partner, image
			}
			if strings.HasPrefix(scenario, "during-") {
				orchestrator.duringPrepull = change
			} else {
				change()
			}
			svc.store, svc.orchestrator, svc.audit = store, orchestrator, sandboxCreationAudit{}
			svc.cfg = runtimeSelftestConfig(base.image.ImageURL)
			svc.cfg.PrepullTimeoutSeconds, svc.cfg.PrepullPollIntervalSeconds = 1, 1
			ctx := tenant.WithContext(context.Background(), tenant.Identity{IsPlatform: true, AccountID: 7})
			_, err = svc.PrepullComposition(ctx, snapshot.Digest)
			if scenario == "admitted" || scenario == "onboarding" || strings.HasSuffix(scenario, "disabled") || strings.HasSuffix(scenario, "delisted") {
				if err != nil || store.attempt.Status != ImagePrepullSucceeded || orchestrator.prepullCalls != 1 {
					if err != nil {
						t.Log(logging.ErrorText(err))
					}
					t.Fatalf("valid composition rejected: err=%v attempt=%+v calls=%d", err, store.attempt, orchestrator.prepullCalls)
				}
				attemptID := store.attempt.AttemptID
				if _, err := svc.PrepullComposition(ctx, snapshot.Digest); err != nil || orchestrator.prepullCalls != 1 || store.attempt.AttemptID != attemptID {
					t.Fatalf("successful composition proof was not reused: err=%v attempt=%+v calls=%d", err, store.attempt, orchestrator.prepullCalls)
				}
				return
			}
			if err == nil || store.attempt.Status == ImagePrepullSucceeded {
				t.Fatalf("invalid composition gained a proof: err=%v status=%d", err, store.attempt.Status)
			}
			if strings.HasPrefix(scenario, "during-") && (len(orchestrator.cleaned) != 1 || orchestrator.cleaned[0].AttemptID != store.attempt.AttemptID || orchestrator.cleaned[0].TargetKey != testPrepullTarget().Key) {
				t.Fatal("executor did not clean its original exact attempt")
			}
			if !strings.HasPrefix(scenario, "during-") && (store.attempt.AttemptID != "" || orchestrator.prepullCalls != 0) {
				t.Fatal("rejected composition started a prepull")
			}
		})
	}
}
func (o *imageDisableOrchestrator) DeletePrepullDaemonSet(_ context.Context, attempt CompositionPrepull) error {
	o.cleanupCalls++
	o.cleaned = append(o.cleaned, attempt)
	if o.cleanupErr != nil {
		return o.cleanupErr
	}
	o.daemonSet = false
	return nil
}

func (*imageDisableStore) LockCompositionCatalog(context.Context, contracts.SandboxCompositionSnapshot) error {
	return nil
}

func TestNewCompositionRejectsDelistedCatalog(t *testing.T) {
	for _, mode := range []string{"runtime", "image", "tool"} {
		t.Run(mode, func(t *testing.T) {
			svc, store := networkCompositionFixture(t)
			svc.store = networkCompositionStore{store}
			spec := contracts.SandboxCompositionSpec{ID: "new-selection", AccessProfile: contracts.SandboxAccessExperiment,
				Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "ledger", Code: store.runtime.Code, ImageVersion: store.image.Version}}}
			if mode == "tool" {
				spec.Tools = []contracts.CompositionComponentRef{{Code: "withdrawn", Selection: "explicit"}}
				store.components["withdrawn"] = Tool{ID: 10, Code: "withdrawn", Category: "tool", Kind: SandboxToolKindCommand, Status: ToolStatusAvailable,
					ResourceSpec: ToolResourceSpec{Capabilities: CapabilityConstraints{Placement: "sandbox"}, Components: []workload.ComponentSpec{{Name: "worker", ImageURL: store.image.ImageURL}}}}
			}
			if _, err := svc.CompileSandboxComposition(t.Context(), 5, spec); err != nil {
				t.Fatalf("valid selection failed before delisting: %v", err)
			}
			writes := store.snapshotWrites
			switch mode {
			case "runtime":
				store.runtime.Status = RuntimeStatusDisabled
			case "image":
				store.image.Status = RuntimeImageStatusDisabled
			case "tool":
				tool := store.components["withdrawn"]
				tool.Status = ToolStatusDisabled
				store.components["withdrawn"] = tool
			}
			if _, err := svc.CompileSandboxComposition(t.Context(), 5, spec); err == nil {
				t.Fatal("new composition accepted a delisted catalog entry")
			}
			if store.snapshotWrites != writes {
				t.Fatal("rejected selection persisted a snapshot")
			}
		})
	}
}

func TestCompositionAdmissionBeforePreviewAndFreeze(t *testing.T) {
	for _, target := range []string{"workspace", "runtime", "duplicate-image", "sidecar", "tool", "auto-infra"} {
		t.Run(target, func(t *testing.T) {
			svc, store := networkCompositionFixture(t)
			svc.store = networkCompositionStore{store}
			image, _ := svc.cfg.AttestedImage("base/judge-min")
			capability := CapabilityRef{Name: "storage", Version: "1"}
			store.components["viewer"] = Tool{ID: 10, Code: "viewer", Category: "tool", Kind: SandboxToolKindCommand, Status: ToolStatusAvailable,
				ResourceSpec: ToolResourceSpec{Capabilities: CapabilityConstraints{Placement: "sandbox", Requires: []CapabilityRef{capability}}, Components: []workload.ComponentSpec{{Name: "viewer", ImageURL: image}}}}
			store.components["storage"] = Tool{ID: 11, Code: "storage", Category: "infra", Kind: SandboxToolKindInfra, Status: ToolStatusAvailable,
				ResourceSpec: ToolResourceSpec{Capabilities: CapabilityConstraints{Placement: "sandbox", Provides: []CapabilityRef{capability}}, Components: []workload.ComponentSpec{{Name: "store", ImageURL: image}}}}
			spec := contracts.SandboxCompositionSpec{ID: "admission", AccessProfile: contracts.SandboxAccessExperiment,
				Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "ledger", Code: store.runtime.Code, ImageVersion: store.image.Version}},
				Tools:    []contracts.CompositionComponentRef{{Code: "viewer", Selection: "explicit"}}}
			req := CompositionPreviewRequest{Runtimes: spec.Runtimes, Tools: spec.Tools}
			if preview, err := svc.PreviewComposition(t.Context(), req); err != nil || !preview.Complete || len(preview.Infra) != 1 {
				t.Fatalf("admitted dependency missing: %+v, %v", preview, err)
			}
			other := "registry.example/other@" + workload.ImageDigest(image)
			switch target {
			case "workspace":
				svc.cfg.PlatformImageAttestations = slices.DeleteFunc(svc.cfg.PlatformImageAttestations, func(p config.PlatformImageAttestation) bool { return strings.Contains(p.ImageURL, "/tool/workspace@") })
			case "duplicate-image":
				store.runtime.AdapterSpec.RuntimeContainer.ImageURL = image
			case "runtime":
				store.image.ImageURL = other
			case "sidecar":
				store.runtime.AdapterSpec.InfraSidecars[0].ImageURL = other
			case "tool":
				store.components["viewer"].ResourceSpec.Components[0].ImageURL = other
			case "auto-infra":
				store.components["storage"].ResourceSpec.Components[0].ImageURL = other
			}
			preview, err := svc.PreviewComposition(t.Context(), req)
			if target == "auto-infra" {
				if err != nil || preview.Complete || len(preview.Infra) != 0 || len(preview.Requirements) != 1 || len(preview.Requirements[0].Candidates) != 0 {
					t.Fatalf("invalid automatic provider offered: %+v, %v", preview, err)
				}
			} else if err == nil {
				t.Fatal("preview accepted a missing image proof")
			}
			if _, err := svc.CompileSandboxComposition(t.Context(), 5, spec); err == nil || store.snapshotWrites != 0 {
				t.Fatalf("revoked selection: err=%v writes=%d", err, store.snapshotWrites)
			}
		})
	}
}

func TestCatalogImageFreezesForExperimentAndContest(t *testing.T) {
	svc, store := networkCompositionFixture(t)
	svc.store = networkCompositionStore{store}
	store.runtime.Code = "unlisted-ledger"
	store.image.ImageURL = "registry.example/unlisted-ledger@sha256:" + strings.Repeat("c", 64)
	svc.cfg.PlatformImageAttestations = append(svc.cfg.PlatformImageAttestations, config.PlatformImageAttestation{ImageURL: store.image.ImageURL, Digest: "sha256:" + strings.Repeat("c", 64), CosignVerified: true, TrivyStatus: "passed"})
	store.runtime.AdapterLevel = RuntimeAdapterLevelStandard
	store.runtime.CapabilityImpl = BuiltinExecCapability
	svc.capabilities = builtInChainCapabilities()
	for _, profile := range []contracts.SandboxAccessProfile{contracts.SandboxAccessExperiment, contracts.SandboxAccessContestSolve} {
		spec := contracts.SandboxCompositionSpec{ID: "catalog-ledger", AccessProfile: profile, Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "ledger", Code: store.runtime.Code, ImageVersion: store.image.Version}}}
		snap, err := svc.CompileSandboxComposition(t.Context(), 5, spec)
		if err != nil {
			t.Fatalf("%s: %v", profile, err)
		}
		if len(snap.Runtimes) != 1 || snap.Runtimes[0].Code != store.runtime.Code || snap.Runtimes[0].ImageURL != store.image.ImageURL || snap.Spec.AccessProfile != profile || snap.Digest == "" {
			t.Fatalf("%s did not freeze selected runtime", profile)
		}
	}
}

type compositionReadStore struct {
	Store
	TxStore
	rows     map[string][]byte
	requests [][]string
	tenantID int64
	platform bool
	failure  error
}

func (s *compositionReadStore) CompositionReadTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	s.tenantID = tenantID
	if s.failure != nil {
		return s.failure
	}
	return fn(ctx, s)
}
func (s *compositionReadStore) PlatformCompositionReadTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	s.platform = true
	if s.failure != nil {
		return s.failure
	}
	return fn(ctx, s)
}
func (s *compositionReadStore) ListCompositionSnapshots(_ context.Context, digests []string) (map[string][]byte, error) {
	s.requests = append(s.requests, slices.Clone(digests))
	return s.rows, nil
}
func TestCompositionReadBatchesAndRejectsIncompleteRegistry(t *testing.T) {
	snapshot := contracts.SandboxCompositionSnapshot{Workspace: []byte("{}"), Spec: contracts.SandboxCompositionSpec{ID: "frozen-env", AccessProfile: contracts.SandboxAccessExperiment}}
	var err error
	snapshot.Digest, err = contracts.CanonicalSnapshotDigest(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range []bool{false, true} {
		for _, mode := range []string{"ok", "missing", "corrupt", "digest-mismatch", "invalid-reference", "invalid-tenant", "read-failure"} {
			t.Run(fmt.Sprintf("%s/platform=%t", mode, platform), func(t *testing.T) {
				store := &compositionReadStore{rows: map[string][]byte{snapshot.Digest: raw}}
				tenantID := int64(5)
				digests := []string{snapshot.Digest, snapshot.Digest}
				switch mode {
				case "missing":
					delete(store.rows, snapshot.Digest)
				case "corrupt":
					store.rows[snapshot.Digest] = []byte("{}")
				case "digest-mismatch":
					altered := snapshot
					altered.Spec.ID = "other"
					store.rows[snapshot.Digest], err = json.Marshal(altered)
					if err != nil {
						t.Fatal(err)
					}
				case "invalid-reference":
					digests = []string{"bad"}
				case "invalid-tenant":
					tenantID = 0
				case "read-failure":
					store.failure = errors.New("database refused")
				}
				svc := NewCompositionReader(store)
				var got map[string]contracts.SandboxCompositionSnapshot
				var err error
				if platform && mode == "invalid-tenant" {
					return
				}
				if platform {
					got, err = svc.LoadPlatformSandboxCompositions(t.Context(), digests)
				} else {
					got, err = svc.LoadSandboxCompositions(t.Context(), tenantID, digests)
				}
				if (err == nil) != (mode == "ok") {
					t.Fatalf("mode %s: result=%v err=%v", mode, got, err)
				}
				if mode == "ok" && (len(got) != 1 || got[snapshot.Digest].Spec.ID != snapshot.Spec.ID || len(store.requests) != 1 || len(store.requests[0]) != 1 || (platform != store.platform) || (!platform && store.tenantID != 5)) {
					t.Fatalf("frozen read did not batch exact references: %+v %+v", got, store)
				}
				if err != nil && got != nil {
					t.Fatal("partial private snapshots escaped a failed batch")
				}
			})
		}
	}

}
