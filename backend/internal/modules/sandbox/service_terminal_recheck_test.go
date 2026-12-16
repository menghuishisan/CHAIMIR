package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/workload"
	"chaimir/internal/platform/ws"
	pkgcrypto "chaimir/pkg/crypto"
	"chaimir/pkg/limitio"
	"chaimir/pkg/snowflake"
	"chaimir/pkg/terminal"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
)

func TestSandboxExecOutputLimit(t *testing.T) {
	for _, tc := range []struct {
		name, stdout, stderr string
		wantLimit            bool
	}{
		{"exact on both streams", "1234", "abcd", false},
		{"overflow on stdout", "12345", "", true},
		{"overflow on stderr", "", "abcde", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var late io.Writer
			out, diagnostic, err := limitio.Capture(t.Context(), 4, func(ctx context.Context, stdout, stderr io.Writer) error {
				late = stdout
				_, _ = io.WriteString(stdout, tc.stdout)
				_, _ = io.WriteString(stderr, tc.stderr)
				if errors.Is(context.Cause(ctx), limitio.ErrLimitExceeded) != tc.wantLimit {
					t.Fatalf("executor context cause = %v", context.Cause(ctx))
				}
				return nil // A transport can discard the stream copier's write error.
			})
			if string(out) != tc.stdout[:min(4, len(tc.stdout))] || string(diagnostic) != tc.stderr[:min(4, len(tc.stderr))] {
				t.Fatalf("captured stdout=%q stderr=%q", out, diagnostic)
			}
			if tc.wantLimit {
				if !errors.Is(err, limitio.ErrLimitExceeded) || !errors.Is(sandboxExecFailure(apperr.ErrInternal, err, diagnostic), apperr.ErrSandboxExecOutputLimitExceeded) {
					t.Fatalf("expected sandbox output limit, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if n, err := io.WriteString(late, "late"); n != 0 || !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("late write = (%d, %v)", n, err)
			}
		})
	}
	parent, cancel := context.WithCancelCause(t.Context())
	failure := errors.New("command failed")
	_, _, err := limitio.Capture(parent, 4, func(context.Context, io.Writer, io.Writer) error {
		cancel(context.DeadlineExceeded)
		return failure
	})
	if !errors.Is(err, failure) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("command and cancellation causes = %v", err)
	}
}

type terminalRecheckTx struct {
	TxStore
	sandbox                   Sandbox
	runtime                   Runtime
	image                     RuntimeImage
	active                    int
	activeAttempts            int
	chainLocks                int
	runtimeReads              int
	leaseReleaseCalls         int
	leaseReleaseSawReadyState bool
	leaseReleaseErr           error
}

func (tx *terminalRecheckTx) GetSandbox(context.Context, int64, int64) (Sandbox, error) {
	return tx.sandbox, nil
}
func (tx *terminalRecheckTx) GetSandboxForUpdate(context.Context, int64, int64) (Sandbox, error) {
	return tx.sandbox, nil
}
func (tx *terminalRecheckTx) UpdateSandboxPhaseStatus(_ context.Context, _, _ int64, phase, status int16) (Sandbox, error) {
	tx.sandbox.Phase, tx.sandbox.Status = phase, status
	if tx.sandbox.PreparationOutcome == 0 && (status == SandboxStatusFailed || phase == SandboxPhaseReady || phase == SandboxPhaseFullyReady) {
		if status == SandboxStatusFailed {
			tx.sandbox.PreparationOutcome = SandboxPreparationFailed
		} else {
			tx.sandbox.PreparationOutcome = SandboxPreparationSucceeded
		}
		tx.sandbox.PreparationFinishedAt = time.Now()
	}
	return tx.sandbox, nil
}
func (tx *terminalRecheckTx) ReleaseSandboxResourceLease(_ context.Context, _, _ int64, token string) (bool, error) {
	tx.leaseReleaseCalls++
	if tx.leaseReleaseErr != nil {
		return false, tx.leaseReleaseErr
	}
	tx.leaseReleaseSawReadyState = token == tx.sandbox.resourceLeaseToken &&
		(tx.sandbox.Phase == SandboxPhaseReady || tx.sandbox.Phase == SandboxPhaseFullyReady) &&
		(tx.sandbox.Status == SandboxStatusReady || tx.sandbox.Status == SandboxStatusRunning)
	if !tx.leaseReleaseSawReadyState {
		return false, nil
	}
	tx.sandbox.resourceLeaseToken = ""
	tx.sandbox.resourceLeaseUntil = time.Time{}
	return true, nil
}
func (tx *terminalRecheckTx) GetRuntimeByID(context.Context, int64) (Runtime, error) {
	tx.runtimeReads++
	return tx.runtime, nil
}
func (tx *terminalRecheckTx) GetRuntimeImageByID(context.Context, int64, int64) (RuntimeImage, error) {
	return tx.image, nil
}
func (tx *terminalRecheckTx) GetRuntimeVerification(_ context.Context, runtimeID, imageID int64, digest string) (RuntimeVerification, error) {
	if runtimeID != tx.runtime.ID || imageID != tx.image.ID || digest != tx.image.ExecutionDigest {
		return RuntimeVerification{}, pgx.ErrNoRows
	}
	return RuntimeVerification{RuntimeID: runtimeID, ImageID: imageID, ExecutionDigest: digest, SelftestStatus: tx.image.SelftestStatus}, nil
}
func (tx *terminalRecheckTx) LockSandboxChain(context.Context, int64, int64) error {
	tx.chainLocks++
	return nil
}
func (tx *terminalRecheckTx) MarkSandboxActive(_ context.Context, sb Sandbox, accountID, expected int64) (int64, error) {
	tx.activeAttempts++
	if accountID != 0 && !sandboxAccountAuthorized(tx.sandbox, accountID) {
		return 0, apperr.ErrSandboxOwnershipInvalid
	}
	if expected != 0 {
		if tx.sandbox.WorkspaceRevision != expected {
			return 0, apperr.ErrConflict
		}
		tx.sandbox.WorkspaceRevision++
	}
	tx.active++
	tx.sandbox.Status = SandboxStatusRunning
	return tx.sandbox.WorkspaceRevision, nil
}

type terminalRecheckStore struct {
	Store
	tx *terminalRecheckTx
}

func (s terminalRecheckStore) TenantTx(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) error {
	active := s.tx.active
	sandbox := s.tx.sandbox
	err := fn(ctx, s.tx)
	if err != nil {
		s.tx.active = active
		s.tx.sandbox = sandbox
	}
	return err
}
func (s terminalRecheckStore) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return fn(ctx, s.tx)
}

type terminalRecheckIdentity struct{ contracts.AccountReader }

func (terminalRecheckIdentity) RequireTenantModules(context.Context, int64, ...string) error {
	return nil
}

type terminalRecheckOrchestrator struct {
	Orchestrator
	toolErr error
	streams int
	targets []string
}

func (*terminalRecheckOrchestrator) CurrentPrepullTarget(context.Context) (PrepullTarget, error) {
	return testPrepullTarget(), nil
}

func (o *terminalRecheckOrchestrator) ToolReady(context.Context, Sandbox, Tool) error {
	return o.toolErr
}
func (o *terminalRecheckOrchestrator) ExecStream(_ context.Context, _, target string, _ []string, _ io.Reader, _ io.Writer, _ io.Writer, _ bool, _ terminal.SizeQueue) error {
	o.streams++
	o.targets = append(o.targets, target)
	return nil
}

func terminalRecheckFixture(t *testing.T) (*Service, *terminalRecheckTx, contracts.SandboxPrincipalRequest) {
	t.Helper()
	imageURL := "registry.example/runtime@sha256:" + strings.Repeat("a", 64)
	mountWorkspace := true
	adapter, err := json.Marshal(AdapterSpec{
		WorkspaceDir:     "/workspace",
		VolumeDomains:    []VolumeDomainSpec{{Name: VolumeDomainWorkspace, MountPath: "/workspace"}},
		RuntimeContainer: workload.ComponentSpec{Name: "runtime"},
		InfraSidecars: []workload.ComponentSpec{{Name: "init-script", ImageURL: imageURL, MountWorkspace: &mountWorkspace,
			EphemeralMounts: []workload.EphemeralMountSpec{{Name: "tmp", MountPath: "/tmp"}}},
			{Name: "student", ImageURL: imageURL, PrepullCommand: []string{"selftest"}, MountWorkspace: &mountWorkspace, Labels: map[string]string{studentAccessLabel: "true"}}},
		Pods: []workload.PodSpec{{Name: "sandbox", Containers: []workload.ComponentSpec{
			{Name: "runtime"}, {Name: "student"}, {Name: "init-script"},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var original AdapterSpec
	if err := json.Unmarshal(adapter, &original); err != nil {
		t.Fatal(err)
	}
	executionDigest, err := RuntimeExecutionDigest("", 0, original, "", "")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := contracts.SandboxCompositionSnapshot{
		Workspace:  testFrozenWorkspace(t),
		Spec:       contracts.SandboxCompositionSpec{ID: "terminal-test", AccessProfile: contracts.SandboxAccessExperiment, Runtimes: []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: "evm", ImageVersion: "1"}}},
		Runtimes:   []contracts.CompiledRuntimeSnapshot{{InstanceCode: "chain", RuntimeID: 1, ImageID: 2, Code: "evm", ImageVersion: "1", ImageURL: imageURL, ExecutionDigest: executionDigest, AdapterSpec: adapter}},
		Components: []contracts.CompiledComponentSnapshot{{ComponentID: 3, Category: "tool", Code: "checker", Kind: SandboxToolKindCommand, ResourceSpec: json.RawMessage(`{"components":[{"name":"checker","image_url":"` + imageURL + `"}]}`)}},
	}
	sealTestComposition(t, &snapshot)
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	sb := Sandbox{ID: 4, TenantID: 5, Namespace: "sandbox-4", SourceRef: "experiment:2026:instance:4", OwnerAccountID: 6, SharedAccountIDs: []int64{7}, Phase: SandboxPhaseFullyReady, Status: SandboxStatusIdle, CompositionDigest: snapshot.Digest, CompositionSnapshot: raw, WorkspaceRevision: 1}
	runtime, image, err := runtimeSnapshotForInstance(snapshot, "chain")
	if err != nil {
		t.Fatal(err)
	}
	runtime.Status, runtime.SelftestStatus = RuntimeStatusAvailable, RuntimeSelftestPassed
	image.Status, image.SelftestStatus = RuntimeImageStatusAvailable, RuntimeSelftestPassed
	tx := &terminalRecheckTx{sandbox: sb, runtime: runtime, image: image}
	node, err := snowflake.NewNode(1)
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{cfg: runtimeSelftestConfig(imageURL), store: terminalRecheckStore{tx: tx}, identity: terminalRecheckIdentity{}, orchestrator: &terminalRecheckOrchestrator{}, ids: node}
	access := contracts.SandboxPrincipalRequest{
		TenantID: sb.TenantID, SandboxID: sb.ID, SourceRef: sb.SourceRef,
		Principal: contracts.SandboxAccessPrincipal{AuthorizationID: 8, AuthorizationRevision: 1, SubjectTenantID: 9, SubjectAccountID: 10, SourceRef: sb.SourceRef},
	}
	return svc, tx, access
}

func TestWorkspaceWebSocketOriginUsesTransportAndTrustedProxy(t *testing.T) {
	policy := ws.NewOriginPolicy(nil, []string{"127.0.0.1"})
	for _, tc := range []struct {
		name, target, peer, origin string
		forwarded                  []string
		allowed                    bool
	}{
		{"direct TLS from proxy subnet", "https://school.example/ws", "127.0.0.1:1234", "https://school.example", nil, true},
		{"direct TLS refuses HTTP origin", "https://school.example/ws", "127.0.0.1:1234", "http://school.example", nil, false},
		{"TLS terminated at proxy", "http://school.example/ws", "127.0.0.1:1234", "https://school.example", []string{"https"}, true},
		{"untrusted forwarded scheme", "http://school.example/ws", "192.0.2.1:1234", "https://school.example", []string{"https"}, false},
		{"ambiguous forwarded scheme", "https://school.example/ws", "127.0.0.1:1234", "https://school.example", []string{"https", "http"}, false},
		{"invalid forwarded scheme", "http://school.example/ws", "127.0.0.1:1234", "http://school.example", []string{"invalid"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.RemoteAddr = tc.peer
			req.Header.Set("Origin", tc.origin)
			for _, scheme := range tc.forwarded {
				req.Header.Add("X-Forwarded-Proto", scheme)
			}
			if got := policy.Check(req); got != tc.allowed {
				t.Fatalf("WebSocket origin accepted = %v, want %v", got, tc.allowed)
			}
		})
	}
}

func TestWebSocketSubscriptionRegistration(t *testing.T) {
	hub, err := ws.NewHub(ws.NewOriginPolicy(nil, nil), ws.HubOptions{ReadTimeout: time.Minute, WriteTimeout: time.Second, PingInterval: time.Minute / 2, ReadLimit: 1024})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		if err := hub.Serve(w, r, func(c *ws.Conn) error {
			if err := c.Subscribe([]string{"a"}, "unbound"); err == nil || hub.Broadcast("a", []byte("unexpected")) != 0 {
				return errors.New("unbound subscription was accepted")
			}
			if err := c.BindSession(c.Context(), ws.SessionKey{TenantID: 1, AccountID: 2}); err != nil {
				return err
			}
			if err := c.Subscribe([]string{"a", " "}, "invalid"); err == nil || hub.Broadcast("a", []byte("unexpected")) != 0 {
				return errors.New("partial subscription on invalid batch")
			}
			if err := c.Subscribe([]string{"a"}, make(chan int)); err == nil || hub.Broadcast("a", []byte("unexpected")) != 0 {
				return errors.New("subscription despite encoding failure")
			}
			if err := c.Subscribe([]string{"a", "b", "a"}, "ready"); err != nil {
				return err
			}
			for _, topic := range []string{"a", "b"} {
				if n := hub.Broadcast(topic, []byte(`"`+topic+`"`)); n != 1 {
					return fmt.Errorf("broadcast reached %d connections", n)
				}
			}
			return nil
		}); err != nil {
			t.Errorf("serve: %v", err)
		}
	}))
	defer server.Close()
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ready", "a", "b"} {
		var got string
		if err := client.ReadJSON(&got); err != nil || got != want {
			t.Fatalf("want %q, received %q, err %v", want, got, err)
		}
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("subscription did not end")
	}
	if hub.Broadcast("a", nil) != 0 || hub.Broadcast("b", nil) != 0 {
		t.Fatal("closed session still receiving broadcasts")
	}
}

func TestWebSocketDrainBeforeBinding(t *testing.T) {
	for _, interactive := range []bool{false, true} {
		t.Run(fmt.Sprintf("interactive=%t", interactive), func(t *testing.T) {
			hub, err := ws.NewHub(ws.NewOriginPolicy(nil, nil), ws.HubOptions{ReadTimeout: time.Minute, WriteTimeout: time.Second, PingInterval: time.Minute / 2, ReadLimit: 1024})
			if err != nil {
				t.Fatal(err)
			}
			serve := hub.Serve
			if interactive {
				serve = hub.ServeInteractive
			}
			entered := make(chan struct{}, 2)
			finished := make(chan struct{}, 2)
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() { finished <- struct{}{} }()
				err := serve(w, r, func(c *ws.Conn) error {
					entered <- struct{}{}
					select {
					case <-c.Context().Done():
						return c.Context().Err()
					case <-release:
						return context.Canceled
					}
				})
				if err != nil {
					http.Error(w, "draining", http.StatusServiceUnavailable)
				}
			}))
			defer server.Close()
			defer close(release)
			dialer := websocket.Dialer{HandshakeTimeout: 2 * time.Second}
			endpoint := "ws" + strings.TrimPrefix(server.URL, "http")
			client, _, err := dialer.Dial(endpoint, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("handler not entered")
			}
			if err := hub.CloseAll("server_draining"); err != nil {
				t.Fatal(err)
			}
			if err := client.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := client.ReadMessage(); !websocket.IsCloseError(err, websocket.CloseGoingAway) {
				t.Fatalf("unbound connection was not drained: %v", err)
			}
			select {
			case <-finished:
			case <-time.After(2 * time.Second):
				t.Fatal("handler did not exit")
			}
			late, resp, err := dialer.Dial(endpoint, nil)
			if late != nil {
				late.Close()
			}
			if resp != nil {
				defer resp.Body.Close()
			}
			if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("late handshake was not rejected: %v", err)
			}
		})
	}
}

func TestSandboxProgressRouteSendsAuthorizedTopicSnapshot(t *testing.T) {
	for _, test := range []struct {
		name      string
		accountID int64
		allowed   bool
	}{
		{name: "owner", accountID: 6, allowed: true},
		{name: "shared account", accountID: 7, allowed: true},
		{name: "unrelated account", accountID: 8},
	} {
		t.Run(test.name, func(t *testing.T) {
			svc, _, _ := terminalRecheckFixture(t)
			hub, err := ws.NewHub(ws.NewOriginPolicy(nil, nil), ws.HubOptions{
				ReadTimeout: time.Minute, WriteTimeout: time.Second, PingInterval: time.Minute / 2, ReadLimit: 1024,
			})
			if err != nil {
				t.Fatal(err)
			}
			svc.sessions = hub
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Request = c.Request.WithContext(tenant.WithContext(c.Request.Context(), tenant.Identity{
					TenantID: 5, AccountID: test.accountID,
				}))
			})
			(sandboxAPI{svc: svc, hub: hub}).registerInteractiveSocketRoutes(router.Group("/api/v1/sandbox"))
			server := httptest.NewServer(router)
			defer server.Close()

			dialer := websocket.Dialer{HandshakeTimeout: 2 * time.Second}
			client, _, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/api/v1/sandbox/sandboxes/4/progress", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if err := client.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			kind, raw, err := client.ReadMessage()
			if !test.allowed {
				if !websocket.IsCloseError(err, websocket.CloseAbnormalClosure) {
					t.Fatalf("unauthorized progress connection did not close before data: frame=%s err=%v", raw, err)
				}
				return
			}
			if err != nil || kind != websocket.TextMessage {
				t.Fatalf("progress frame: kind=%d err=%v", kind, err)
			}
			var frame struct {
				Topic   string `json:"topic"`
				Payload struct {
					Phase   int16  `json:"phase"`
					Status  int16  `json:"status"`
					Stage   string `json:"stage"`
					Message string `json:"message"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(raw, &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Topic != "tenant:5:sandbox:4:progress" || frame.Payload.Phase != SandboxPhaseFullyReady ||
				frame.Payload.Status != SandboxStatusIdle || frame.Payload.Stage == "" || frame.Payload.Message == "" {
				t.Fatalf("invalid first progress snapshot: %s", raw)
			}
			const update = `{"progress":75}`
			if hub.Broadcast(frame.Topic, []byte(update)) != 1 {
				t.Fatal("progress update did not reach the registered connection")
			}
			if kind, message, err := client.ReadMessage(); err != nil || kind != websocket.TextMessage || string(message) != update {
				t.Fatalf("progress update: %q, %v", message, err)
			}
			if err := hub.CloseSession(ws.SessionKey{TenantID: 5, AccountID: test.accountID, Scope: sandboxProgressSessionScope(4)}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := client.ReadMessage(); !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
				t.Fatalf("expected revoked progress connection to close: %v", err)
			}
			if hub.Broadcast(frame.Topic, []byte(update)) != 0 {
				t.Fatal("revoked connection retained a subscription")
			}
		})
	}
}

func TestTerminalTargetsDoNotUpdateActivity(t *testing.T) {
	for _, principal := range []bool{false, true} {
		for _, container := range []string{"", "workspace/student-shell", "workspace/private-archive", "chain-sandbox/student", "chain-sandbox/runtime", "unknown/container"} {
			svc, tx, access := terminalRecheckFixture(t)
			var err error
			if principal {
				_, err = svc.TerminalTargetForPrincipal(context.Background(), access, container)
			} else {
				_, err = svc.TerminalTargetForOwner(context.Background(), 5, 6, 4, container)
			}
			allowed := container == "" || container == "workspace/student-shell"
			if (err == nil) != allowed {
				t.Fatalf("principal=%v container=%q error=%v", principal, container, err)
			}
			if tx.active != 0 {
				t.Fatalf("target lookup wrote state: principal=%v container=%q active=%d", principal, container, tx.active)
			}
		}
	}
}

func TestTerminalRechecksWorkspaceImageAdmission(t *testing.T) {
	for _, principal := range []bool{false, true} {
		t.Run(fmt.Sprint(principal), func(t *testing.T) {
			svc, tx, access := terminalRecheckFixture(t)
			target := func() error {
				if principal {
					_, err := svc.TerminalTargetForPrincipal(context.Background(), access, "")
					return err
				}
				_, err := svc.TerminalTargetForOwner(context.Background(), tx.sandbox.TenantID, tx.sandbox.OwnerAccountID, tx.sandbox.ID, "")
				return err
			}
			tx.image.Status = RuntimeImageStatusDisabled
			if err := target(); err != nil {
				t.Fatalf("unrelated runtime blocked workspace: %v", err)
			}
			for i := range svc.cfg.PlatformImageAttestations {
				if strings.Contains(svc.cfg.PlatformImageAttestations[i].ImageURL, "/tool/workspace@") {
					svc.cfg.PlatformImageAttestations[i].CosignVerified = false
				}
			}
			if err := target(); err == nil || tx.active != 0 {
				t.Fatalf("revoked workspace image: err=%v activity=%d", err, tx.active)
			}
		})
	}
}

func TestTerminalAttachRechecksOwnerAndPrincipalBeforeSideEffects(t *testing.T) {
	svc, tx, access := terminalRecheckFixture(t)
	target, err := svc.TerminalTargetForPrincipal(context.Background(), access, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*contracts.SandboxTerminalTarget){
		func(v *contracts.SandboxTerminalTarget) { v.TenantID++ },
		func(v *contracts.SandboxTerminalTarget) { v.SandboxID++ },
		func(v *contracts.SandboxTerminalTarget) { v.Namespace = "forged" },
		func(v *contracts.SandboxTerminalTarget) { v.Container = "chain-sandbox/runtime" },
		func(v *contracts.SandboxTerminalTarget) { v.Command = []string{"forged"} },
	} {
		forged := target
		mutate(&forged)
		if err := svc.AttachSandboxTerminal(context.Background(), access, forged, nil, io.Discard, nil); !errors.Is(err, apperr.ErrSandboxOwnershipInvalid) {
			t.Fatalf("forged principal target accepted: %v", err)
		}
	}
	ownerTarget, err := svc.TerminalTargetForOwner(context.Background(), 5, 6, 4, "")
	if err != nil {
		t.Fatal(err)
	}
	tx.sandbox.SharedAccountIDs = nil
	if err := svc.AttachTerminalForOwner(context.Background(), 5, 7, ownerTarget, nil, io.Discard, nil); !errors.Is(err, apperr.ErrSandboxOwnershipInvalid) {
		t.Fatalf("revoked member attached: %v", err)
	}
	if tx.active != 0 || svc.orchestrator.(*terminalRecheckOrchestrator).streams != 0 {
		t.Fatalf("rejected target changed state: active=%d", tx.active)
	}
	if err := svc.AttachTerminalForOwner(context.Background(), 5, 6, ownerTarget, nil, io.Discard, nil); err != nil {
		t.Fatalf("owner attach failed: %v", err)
	}
	if tx.active != 1 || svc.orchestrator.(*terminalRecheckOrchestrator).streams != 1 {
		t.Fatalf("valid attach side effects mismatch: active=%d streams=%d", tx.active, svc.orchestrator.(*terminalRecheckOrchestrator).streams)
	}
}

func TestToolProxyValidatesTargetBeforeMarkingActive(t *testing.T) {
	for _, principal := range []bool{false, true} {
		for _, validRoute := range []bool{false, true} {
			svc, tx, access := terminalRecheckFixture(t)
			var snapshot contracts.SandboxCompositionSnapshot
			if err := json.Unmarshal(tx.sandbox.CompositionSnapshot, &snapshot); err != nil {
				t.Fatal(err)
			}
			spec := ToolResourceSpec{Components: []workload.ComponentSpec{{Name: "browser", ImageURL: tx.image.ImageURL}}}
			if validRoute {
				spec.Components[0].Ports = []workload.PortSpec{{Name: "http", ContainerPort: 9000, Protocol: "TCP"}}
				spec.Services = []workload.ServiceSpec{{Name: "browser", Component: "browser", Ports: []workload.ServicePortSpec{{Name: "http", Port: 8080, TargetPort: "http", Protocol: "TCP"}}}}
				spec.Routes = []workload.RouteSpec{{PathPrefix: "/", Service: "browser", Port: "http"}}
			}
			snapshot.Components[0].Kind = SandboxToolKindWebEmbed
			var err error
			snapshot.Components[0].ResourceSpec, err = json.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			sealTestComposition(t, &snapshot)
			tx.sandbox.CompositionDigest = snapshot.Digest
			tx.sandbox.CompositionSnapshot, err = json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if principal {
				_, err = svc.ToolProxyTargetForPrincipal(context.Background(), access, "checker", "/")
			} else {
				_, err = svc.ToolProxyTargetForOwner(context.Background(), 5, 6, 4, "checker", "/")
			}
			if (err == nil) != validRoute {
				t.Fatalf("principal=%v validRoute=%v error=%v", principal, validRoute, err)
			}
			wantActive := 0
			if validRoute {
				wantActive = 1
			}
			if tx.active != wantActive {
				t.Fatalf("principal=%v validRoute=%v activity=%d want=%d", principal, validRoute, tx.active, wantActive)
			}
		}
	}
}

func proxyRouteFixture(t *testing.T, routes []workload.RouteSpec) (*Service, *terminalRecheckTx, contracts.SandboxPrincipalRequest) {
	t.Helper()
	svc, tx, access := terminalRecheckFixture(t)
	var snapshot contracts.SandboxCompositionSnapshot
	if err := json.Unmarshal(tx.sandbox.CompositionSnapshot, &snapshot); err != nil {
		t.Fatal(err)
	}
	spec := ToolResourceSpec{Routes: routes}
	for _, name := range []string{"web", "api", "v2"} {
		spec.Components = append(spec.Components, workload.ComponentSpec{Name: name, ImageURL: tx.image.ImageURL, Ports: []workload.PortSpec{{Name: "http", ContainerPort: 9000, Protocol: "TCP"}}})
		spec.Services = append(spec.Services, workload.ServiceSpec{Name: "service-" + name, Component: name,
			Ports: []workload.ServicePortSpec{{Name: "http", Port: 8000, TargetPort: "http", Protocol: "TCP"}}})
	}
	var err error
	snapshot.Components[0].Kind = SandboxToolKindWebEmbed
	snapshot.Components[0].ResourceSpec, err = json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	sealTestComposition(t, &snapshot)
	tx.sandbox.CompositionDigest = snapshot.Digest
	tx.sandbox.CompositionSnapshot, err = json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return svc, tx, access
}

func TestToolObservationFailureClosesOnlyAffectedTool(t *testing.T) {
	svc, tx, access := proxyRouteFixture(t, []workload.RouteSpec{{PathPrefix: "/", Service: "service-web", Port: "http"}})
	o := svc.orchestrator.(*terminalRecheckOrchestrator)
	snapshot, err := verifiedCompositionSnapshot(tx.sandbox)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []int16{SandboxToolStatusReady, SandboxToolStatusUnknown, SandboxToolStatusReady} {
		o.toolErr = nil
		if want == SandboxToolStatusUnknown {
			o.toolErr = errors.New("tool observation unavailable")
		}
		tools, err := svc.currentSandboxTools(t.Context(), tx.sandbox, snapshot)
		if err != nil || len(tools) != 1 || tools[0].Status != want {
			t.Fatalf("want status %d: tools=%v err=%v", want, tools, err)
		}
		if want == SandboxToolStatusUnknown {
			_, err = svc.ToolProxyTargetForOwner(t.Context(), 5, 6, 4, "checker", "/")
			if !errors.Is(err, apperr.ErrSandboxToolProxyUnavailable) {
				t.Fatalf("owner proxy: %v", err)
			}
			_, err = svc.ToolProxyTargetForPrincipal(t.Context(), access, "checker", "/")
			if !errors.Is(err, apperr.ErrSandboxToolProxyUnavailable) || tx.activeAttempts != 0 {
				t.Fatalf("principal proxy: %v active=%d", err, tx.activeAttempts)
			}
		}
	}
	if _, err = svc.ToolProxyTargetForOwner(t.Context(), 5, 6, 4, "checker", "/"); err != nil || tx.active != 1 {
		t.Fatalf("recovered proxy: %v active=%d", err, tx.active)
	}
}

type proxySessionValidator struct{}

func (proxySessionValidator) ValidateAccessSession(context.Context, auth.SessionIdentity) error {
	return nil
}

func TestOwnerToolProxyUsesLongestDeclaredPath(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, key := range []string{
			"Authorization", "Cookie", "Proxy-Authorization", "X-Api-Key", "X-CSRF-Token",
			auth.ServiceNameHeader, auth.ServiceTenantHeader, auth.ServiceSourceRefHeader,
			auth.ServiceTimestampHeader, auth.ServiceSignatureHeader,
		} {
			if value := r.Header.Get(key); value != "" {
				t.Errorf("platform credential %s reached the tool", key)
			}
		}
		if _, err := io.WriteString(w, r.Host+"|"+r.URL.RequestURI()); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(upstream.Close)
	// 保留生产代理选择的 Host，只将网络拨号导向本机 HTTP 服务。
	previous := http.DefaultTransport
	transport := previous.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(upstream.URL, "http://"))
	}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = previous; transport.CloseIdleConnections() })

	for _, reverse := range []bool{false, true} {
		for _, tc := range []struct {
			path, service string
			noRoot        bool
		}{
			{path: "/", service: "web"}, {path: "/assets/app.js", service: "web"}, {path: "/api", service: "api"}, {path: "/api/", service: "api"},
			{path: "/api/blocks", service: "api"}, {path: "/api/v2/blocks", service: "v2"}, {path: "/apix", service: "web"}, {path: "/api%20", service: "web"},
			{path: "/api/blocks", service: "api", noRoot: true}, {path: "/apix", noRoot: true}, {path: "/other", noRoot: true},
		} {
			t.Run(fmt.Sprintf("reverse=%t,root=%t%s", reverse, !tc.noRoot, tc.path), func(t *testing.T) {
				routes := []workload.RouteSpec{{PathPrefix: "/", Service: "service-web", Port: "http"},
					{PathPrefix: "/api", Service: "service-api", Port: "http"}, {PathPrefix: "/api/v2", Service: "service-v2", Port: "http"}}
				if tc.noRoot {
					routes = routes[1:]
				}
				if reverse {
					slices.Reverse(routes)
				}
				svc, tx, _ := proxyRouteFixture(t, routes)
				manager := auth.NewManager(config.AuthConfig{JWTSigningKey: strings.Repeat("k", 32), JWTIssuer: "test", AccessTTLMin: 5, PathTicketTTLSeconds: 60})
				manager.SetSessionValidator(proxySessionValidator{})
				accessToken, err := manager.IssueAccess(5, 6, 7, false)
				if err != nil {
					t.Fatal(err)
				}
				router := gin.New()
				router.Any("/api/v1/sandbox/sandboxes/:id/tools/:tool_code/*proxy_path", manager.BrowserAccessMiddleware(), (sandboxAPI{svc: svc, authn: manager}).toolProxy)
				req := httptest.NewRequest(http.MethodGet, "/api/v1/sandbox/sandboxes/4/tools/checker"+tc.path+"?q=block%2Fone&ticket=entry-only", nil)
				req.Header.Set("Authorization", "Bearer "+accessToken)
				req.Header.Set("Cookie", "platform=must-stay-on-platform")
				req.Header.Set("Proxy-Authorization", "must-stay-on-platform")
				req.Header.Set("X-Api-Key", "must-stay-on-platform")
				req.Header.Set("X-CSRF-Token", "must-stay-on-platform")
				req.Header.Set(auth.ServiceNameHeader, "must-stay-on-platform")
				req.Header.Set(auth.ServiceTenantHeader, "5")
				req.Header.Set(auth.ServiceSourceRefHeader, "MUST-STAY-ON-PLATFORM")
				req.Header.Set(auth.ServiceTimestampHeader, "1")
				req.Header.Set(auth.ServiceSignatureHeader, "must-stay-on-platform")
				ctx, cancel := context.WithCancel(req.Context())
				defer cancel()
				req = req.WithContext(ctx)
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				if tc.service == "" {
					var envelope struct{ Code string }
					if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Code != apperr.ErrSandboxToolProxyUnavailable.UserCode() || tx.active != 0 {
						t.Fatalf("unmatched path was accepted: body=%q activity=%d err=%v", response.Body.String(), tx.active, err)
					}
					return
				}
				want := "service-" + tc.service + ".sandbox-4.svc.cluster.local:8000|" + tc.path + "?q=block%2Fone"
				if response.Code != http.StatusOK || response.Body.String() != want || tx.active != 1 {
					t.Fatalf("wrong proxy route: status=%d body=%q activity=%d want=%q", response.Code, response.Body.String(), tx.active, want)
				}
			})
		}
	}
}

func TestToolProxyOwnerAndPrincipalUseSamePathRules(t *testing.T) {
	for _, principal := range []bool{false, true} {
		for _, tc := range []struct {
			path, namespace, service string
		}{
			{path: "/api", namespace: "sandbox-4", service: "api"},
			{path: "/api/blocks", namespace: "sandbox-4", service: "api"},
			{path: "/apix", namespace: "sandbox-4"},
			{path: "/other", namespace: "sandbox-4"},
			{path: "/api"},
		} {
			t.Run(fmt.Sprintf("principal=%t,namespace=%s%s", principal, tc.namespace, tc.path), func(t *testing.T) {
				svc, tx, access := proxyRouteFixture(t, []workload.RouteSpec{{PathPrefix: "/api", Service: "service-api", Port: "http"}})
				tx.sandbox.Namespace = tc.namespace
				var tool contracts.SandboxToolProxy
				var err error
				if principal {
					tool, err = svc.ToolProxyTargetForPrincipal(context.Background(), access, "checker", tc.path)
				} else {
					tool, err = svc.ToolProxyTargetForOwner(context.Background(), 5, 6, 4, "checker", tc.path)
				}
				target := tool.Target
				if tc.service == "" {
					if err == nil || target != nil || tx.active != 0 {
						t.Fatalf("invalid target wrote activity: target=%v err=%v activity=%d", target, err, tx.active)
					}
					return
				}
				want := "http://service-api.sandbox-4.svc.cluster.local:8000"
				if err != nil || target == nil || tool.ScheduleSave == nil || target.String() != want || tx.active != 1 {
					t.Fatalf("proxy target mismatch: target=%v err=%v activity=%d want=%s", target, err, tx.active, want)
				}
			})
		}
	}
}

type terminalSessionCloser struct {
	sessions []ws.SessionKey
	err      error
}

func (c *terminalSessionCloser) CloseSession(session ws.SessionKey) error {
	c.sessions = append(c.sessions, session)
	return c.err
}

func TestSandboxRevocationFanoutClosesExactSessions(t *testing.T) {
	hub := &terminalSessionCloser{}
	event := contracts.SandboxSessionsRevokedEvent{TenantID: 5, Sessions: []contracts.SandboxSessionRef{{SandboxID: 4, AccountID: 6}, {SandboxID: 7, AccountID: 8}}}
	data, err := json.Marshal(map[string]any{"tenant_id": event.TenantID, "trace_id": "sandbox-control-test", "sessions": event.Sessions})
	if err != nil {
		t.Fatal(err)
	}
	if err := handleSandboxSessionsRevoked(hub)(context.Background(), data); err != nil {
		t.Fatal(err)
	}
	want := []ws.SessionKey{{TenantID: 5, AccountID: 6, Scope: sandboxTerminalSessionScope(4)}, {TenantID: 5, AccountID: 6, Scope: sandboxProgressSessionScope(4)}, {TenantID: 5, AccountID: 8, Scope: sandboxTerminalSessionScope(7)}, {TenantID: 5, AccountID: 8, Scope: sandboxProgressSessionScope(7)}}
	if !slices.Equal(hub.sessions, want) {
		t.Fatalf("closed sessions=%+v want=%+v", hub.sessions, want)
	}
}

type sessionRevocationBus struct {
	eventbus.Bus
	event   any
	subject string
	ctxErr  error
	err     error
}

type sandboxRevocationStore struct {
	Store
	TxStore
	changed []int64
	commit  func(context.Context) error
}

func (s *sandboxRevocationStore) AuthorizationTx(ctx context.Context, _ int64, write func(context.Context, TxStore) error, notify func(context.Context) error) error {
	if err := write(ctx, s); err != nil {
		return err
	}
	s.commit = notify
	return nil
}

func (s *sandboxRevocationStore) RevokeSandboxSharedAccount(_ context.Context, tenantID, accountID int64, sources []string) ([]int64, error) {
	if tenantID != 5 || accountID != 6 || !slices.Equal(sources, []string{"experiment:2026:instance:2", "experiment:2026:instance:3"}) {
		return nil, apperr.ErrSandboxContractRequestInvalid
	}
	return s.changed, nil
}

func TestSandboxHistoricalRevocationNotifiesOnlyAfterCommit(t *testing.T) {
	for _, commit := range []bool{false, true} {
		store := &sandboxRevocationStore{changed: []int64{4, 7}}
		bus := &sessionRevocationBus{}
		svc := &Service{store: store, bus: bus}
		ctx := context.Background()
		if err := svc.RevokeSandboxSharedAccount(ctx, 5, 6, []string{"experiment:2026:instance:2", "experiment:2026:instance:3"}); err != nil || store.commit == nil || bus.event != nil {
			t.Fatalf("revocation did not defer notification: err=%v event=%#v", err, bus.event)
		}
		if commit {
			bus.err = apperr.ErrEventBusMissing
			if err := store.commit(ctx); !errors.Is(err, bus.err) {
				t.Fatalf("lost notification error: %v", err)
			}
			event, ok := bus.event.(contracts.SandboxSessionsRevokedEvent)
			if !ok || event.TenantID != 5 || !slices.Equal(event.Sessions, []contracts.SandboxSessionRef{{SandboxID: 7, AccountID: 6}}) {
				t.Fatalf("first notification failure skipped later sandbox: %#v", bus.event)
			}
		}
	}
}

func (b *sessionRevocationBus) Publish(ctx context.Context, subject string, event any) error {
	b.event, b.subject, b.ctxErr = event, subject, ctx.Err()
	return b.err
}
func TestSandboxRevocationBroadcastSurvivesRequestCancellation(t *testing.T) {
	bus := &sessionRevocationBus{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := publishSandboxSessionsRevoked(ctx, bus, 5, 4, []int64{6, 8}); err != nil {
		t.Fatal(err)
	}
	event, ok := bus.event.(contracts.SandboxSessionsRevokedEvent)
	if !ok || bus.subject != contracts.SubjectSandboxSessionsRevoked || bus.ctxErr != nil || event.TenantID != 5 || !slices.Equal(event.Sessions, []contracts.SandboxSessionRef{{SandboxID: 4, AccountID: 6}, {SandboxID: 4, AccountID: 8}}) {
		t.Fatalf("revocation fanout mismatch: subject=%q event=%#v ctxErr=%v", bus.subject, bus.event, bus.ctxErr)
	}
	if err := publishSandboxSessionsRevoked(context.Background(), bus, 5, 4, nil); err != nil {
		t.Fatalf("empty revoke should not publish: %v", err)
	}
}

type workspaceWriteOrchestrator struct {
	Orchestrator
	onExec func()
	stdin  []byte
	target string
	execs  int
	err    error
	stdout []byte
}

func (o *workspaceWriteOrchestrator) Exec(_ context.Context, _, target string, _ []string, stdin []byte, _ bool) ([]byte, []byte, error) {
	o.stdin = stdin
	o.target = target
	o.execs++
	if o.onExec != nil {
		o.onExec()
	}
	return o.stdout, nil, o.err
}

func TestWorkspaceWritesValidateAndRecordBeforeExec(t *testing.T) {
	failure := errors.New("injected failure")
	for _, tt := range []struct {
		name       string
		expected   int64
		execErr    error
		wantExecs  int
		wantActive int
		wantRev    int64
		wantError  error
	}{
		{name: "conflict", expected: 99, wantRev: 1, wantError: apperr.ErrConflict},
		{name: "exec-failure", expected: 1, execErr: failure, wantExecs: 1, wantRev: 1, wantError: failure},
		{name: "success", expected: 1, wantExecs: 1, wantActive: 1, wantRev: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, tx, access := terminalRecheckFixture(t)
			o := &workspaceWriteOrchestrator{err: tt.execErr}
			svc.orchestrator = o
			content := base64.StdEncoding.EncodeToString([]byte("new content"))
			_, err := svc.WriteSandboxFileForPrincipal(t.Context(), access, contracts.SandboxWorkspaceFileWrite{
				RelativePath: "main.txt", ContentBase64: &content, ExpectedContentSHA256: new(string), ExpectedRevision: tt.expected,
			})
			if !errors.Is(err, tt.wantError) {
				t.Fatalf("unexpected result: got=%v want=%v", err, tt.wantError)
			}
			if o.execs != tt.wantExecs || tx.active != tt.wantActive || tx.sandbox.WorkspaceRevision != tt.wantRev {
				t.Fatalf("execution/activity/revision mismatch: %d/%d/%d", o.execs, tx.active, tx.sandbox.WorkspaceRevision)
			}
		})
	}
}

func TestWorkspaceWriteBody(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"missing", `{"relative_path":"empty.txt","expected_content_sha256":"","expected_revision":1}`, false},
		{"null", `{"relative_path":"empty.txt","expected_content_sha256":"","expected_revision":1,"content_base64":null}`, false},
		{"unexpected access", `{"relative_path":"empty.txt","expected_content_sha256":"","expected_revision":1,"content_base64":"","access":{}}`, false},
		{"missing precondition", `{"relative_path":"empty.txt","expected_revision":1,"content_base64":""}`, false},
		{"invalid precondition", `{"relative_path":"empty.txt","expected_revision":1,"content_base64":"","expected_content_sha256":"new"}`, false},
		{"query path only", `{"expected_revision":1,"content_base64":"","expected_content_sha256":""}`, false},
		{"empty file", `{"relative_path":"empty.txt","expected_content_sha256":"","expected_revision":1,"content_base64":""}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, tx, _ := terminalRecheckFixture(t)
			o := &workspaceWriteOrchestrator{}
			svc.orchestrator = o
			router := gin.New()
			router.PUT("/sandboxes/:id/files", (sandboxAPI{svc: svc}).writeFile)
			ctx := tenant.WithContext(t.Context(), tenant.Identity{TenantID: 5, AccountID: 6})
			req := httptest.NewRequestWithContext(ctx, http.MethodPut, "/sandboxes/4/files?path=empty.txt", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)
			var result struct {
				Code string
				Data contracts.SandboxWorkspaceFileWritten
			}
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if tc.valid {
				if result.Code != apperr.CodeOK || result.Data.WorkspaceRevision != 2 || result.Data.ContentSHA256 != pkgcrypto.SHA256Hex(nil) || o.execs != 1 || tx.active != 1 {
					t.Fatalf("empty file write: response=%s execs=%d active=%d", response.Body, o.execs, tx.active)
				}
			} else if result.Code != apperr.CodeSandboxFileWriteRequestInvalid || o.execs != 0 || tx.active != 0 || tx.sandbox.WorkspaceRevision != 1 {
				t.Fatalf("invalid file write: response=%s execs=%d active=%d", response.Body, o.execs, tx.active)
			}
		})
	}
}

func TestWorkspaceSaveFailureRollsBackActivityForEveryEntryPoint(t *testing.T) {
	failure := errors.New("injected archive failure")
	for _, entryPoint := range []string{"owner", "principal", "source"} {
		t.Run(entryPoint, func(t *testing.T) {
			svc, tx, access := terminalRecheckFixture(t)
			svc.orchestrator = &workspaceWriteOrchestrator{err: failure}
			var err error
			switch entryPoint {
			case "owner":
				_, err = svc.SaveSandboxFilesForOwner(t.Context(), access.TenantID, 6, access.SandboxID)
			case "principal":
				_, err = svc.SaveSandboxFilesForPrincipal(t.Context(), access)
			case "source":
				_, err = svc.SaveSandboxFiles(t.Context(), contracts.SandboxSaveRequest{TenantID: access.TenantID, SandboxID: access.SandboxID, SourceRef: access.SourceRef})
			}
			if !errors.Is(err, apperr.ErrSandboxFilePersistFailed) || !errors.Is(err, failure) {
				t.Fatalf("archive failure was not preserved: %v", err)
			}
			if tx.activeAttempts != 1 || tx.active != 0 || tx.sandbox.Status != SandboxStatusIdle {
				t.Fatalf("failed save committed activity: attempts=%d active=%d status=%d", tx.activeAttempts, tx.active, tx.sandbox.Status)
			}
		})
	}
}

func (tx *terminalRecheckTx) UpdateSandboxCode(_ context.Context, _, _ int64, key, hash string) error {
	tx.sandbox.CodeStorageKey, tx.sandbox.CodeHash = key, hash
	return nil
}

func (s *initArchiveStorage) Put(_ context.Context, _, _ string, r io.Reader, _ int64, _ string) error {
	if s.err != nil {
		return s.err
	}
	data, err := io.ReadAll(r)
	s.data = data
	return err
}

type revokeDuringModuleCheck struct {
	contracts.AccountReader
	tx *terminalRecheckTx
}

func (r revokeDuringModuleCheck) RequireTenantModules(context.Context, int64, ...string) error {
	r.tx.sandbox.SharedAccountIDs = nil
	return nil
}

func TestSandboxObservationRechecksSharedMemberAfterModuleCheck(t *testing.T) {
	svc, tx, access := terminalRecheckFixture(t)
	member := tx.sandbox.SharedAccountIDs[0]
	svc.identity = revokeDuringModuleCheck{tx: tx}
	svc.orchestrator = nil
	_, err := svc.GetSandboxForOwner(t.Context(), access.TenantID, member, access.SandboxID)
	if !errors.Is(err, apperr.ErrSandboxOwnershipInvalid) {
		t.Fatalf("sandbox details after member removal: %v", err)
	}
	tx.sandbox.SharedAccountIDs = []int64{member}
	topic, _, err := svc.ProgressSubscription(t.Context(), access.TenantID, member, access.SandboxID)
	if !errors.Is(err, apperr.ErrSandboxOwnershipInvalid) || topic != "" {
		t.Fatalf("progress after member removal: topic=%q err=%v", topic, err)
	}
}

func TestWorkspaceRechecksMembershipAtActivation(t *testing.T) {
	for _, operation := range []string{"read", "write", "list", "save", "terminal"} {
		t.Run(operation, func(t *testing.T) {
			svc, tx, access := terminalRecheckFixture(t)
			tenantID, sandboxID := access.TenantID, access.SandboxID
			member := tx.sandbox.SharedAccountIDs[0]
			target, err := svc.TerminalTargetForOwner(t.Context(), tenantID, member, sandboxID, "")
			if err != nil {
				t.Fatal(err)
			}
			svc.identity = revokeDuringModuleCheck{tx: tx}
			switch operation {
			case "read":
				_, err = svc.ReadSandboxFileForOwner(t.Context(), tenantID, member, sandboxID, "main.txt")
			case "write":
				content := ""
				_, err = svc.PutSandboxFileForOwner(t.Context(), tenantID, member, sandboxID, contracts.SandboxWorkspaceFileWrite{RelativePath: "main.txt", ContentBase64: &content, ExpectedContentSHA256: new(string), ExpectedRevision: 1})
			case "list":
				_, err = svc.ListSandboxFilesForOwner(t.Context(), tenantID, member, sandboxID, ".")
			case "save":
				_, err = svc.SaveSandboxFilesForOwner(t.Context(), tenantID, member, sandboxID)
			case "terminal":
				err = svc.AttachTerminalForOwner(t.Context(), tenantID, member, target, nil, io.Discard, nil)
			}
			if !errors.Is(err, apperr.ErrSandboxOwnershipInvalid) || tx.activeAttempts != 1 || tx.active != 0 || tx.sandbox.WorkspaceRevision != 1 {
				t.Fatalf("membership changed before activation: err=%v attempts=%d activity=%d revision=%d", err, tx.activeAttempts, tx.active, tx.sandbox.WorkspaceRevision)
			}
		})
	}
}

func TestWorkspaceSaveDuringResourceLease(t *testing.T) {
	svc, tx, access := terminalRecheckFixture(t)
	tx.sandbox.resourceLeaseToken = "pause"
	tx.sandbox.resourceLeaseUntil = time.Now().Add(time.Minute)
	o := &workspaceWriteOrchestrator{stdout: initArchiveTar(t)}
	svc.orchestrator, svc.objectStorage = o, &initArchiveStorage{}
	_, err := svc.SaveSandboxFilesForOwner(t.Context(), access.TenantID, 6, access.SandboxID)
	if !errors.Is(err, apperr.ErrSandboxStateInvalid) || o.execs != 0 || tx.activeAttempts != 0 {
		t.Fatalf("ordinary save during pause: err=%v execs=%d active=%d", err, o.execs, tx.activeAttempts)
	}
	original := tx.sandbox
	tx.sandbox.resourceLeaseToken = "recycle"
	tx.sandbox.Status = SandboxStatusRecycling
	if _, err := svc.saveSandboxFiles(t.Context(), original, saveBeforeRelease, 0); !errors.Is(err, apperr.ErrSandboxStateInvalid) || o.execs != 0 {
		t.Fatalf("stale lease used for archive: err=%v execs=%d", err, o.execs)
	}
	if _, err := svc.saveSandboxFiles(t.Context(), tx.sandbox, saveBeforeRelease, 0); err != nil || o.execs != 1 || o.target != workspaceArchiveExecTarget(tx.sandbox) || tx.activeAttempts != 0 {
		t.Fatalf("lease holder archive: err=%v execs=%d target=%s activity=%d", err, o.execs, o.target, tx.activeAttempts)
	}
}

func TestWorkspacePendingSaveOnClose(t *testing.T) {
	for _, scenario := range []string{"automatic", "explicit success", "upload failure", "later edit"} {
		t.Run(scenario, func(t *testing.T) {
			svc, tx, access := terminalRecheckFixture(t)
			svc.saveTimers = make(map[int64]*time.Timer)
			svc.cfg.FileSaveDebounceMs = 60_000
			svc.cfg.ExecTimeoutSeconds = 2
			o := &workspaceWriteOrchestrator{stdout: initArchiveTar(t)}
			storage := &initArchiveStorage{}
			svc.orchestrator, svc.objectStorage = o, storage
			defer svc.Close()
			svc.scheduleDebouncedSave(t.Context(), tx.sandbox.TenantID, tx.sandbox.ID)
			wantExecs, wantActive := 1, 0
			if scenario != "automatic" {
				if scenario == "upload failure" {
					storage.err = errors.New("upload failed")
					wantExecs = 2
				} else {
					wantActive = 1
				}
				if scenario == "later edit" {
					wantExecs = 2
					o.onExec = func() { svc.scheduleDebouncedSave(t.Context(), tx.sandbox.TenantID, tx.sandbox.ID) }
				}
				saved, err := svc.SaveSandboxFilesForPrincipal(t.Context(), access)
				if !errors.Is(err, storage.err) {
					t.Fatalf("save error = %v", err)
				}
				if err != nil && (tx.sandbox.CodeStorageKey != "" || tx.sandbox.Status != SandboxStatusIdle) {
					t.Fatal("failed upload committed activity or code reference")
				}
				if err == nil && (saved.WorkspaceRevision != tx.sandbox.WorkspaceRevision || saved.CodeHash != pkgcrypto.SHA256Hex(storage.data) || saved.CodeStorageKey != "s3://code/"+tx.sandbox.CodeStorageKey) {
					t.Fatalf("saved revision or content mismatch: %+v", saved)
				}
				storage.err = nil
			}
			if err := svc.Close(); err != nil {
				t.Fatal(err)
			}
			if o.execs != wantExecs || tx.active != wantActive || tx.sandbox.CodeHash != pkgcrypto.SHA256Hex(o.stdout) {
				t.Fatalf("archive executions=%d activity=%d hash=%s", o.execs, tx.active, tx.sandbox.CodeHash)
			}
		})
	}
}

func TestWorkspaceListFailureRollsBackActivity(t *testing.T) {
	failure := errors.New("injected list failure")
	svc, tx, access := terminalRecheckFixture(t)
	o := &workspaceWriteOrchestrator{err: failure}
	svc.orchestrator = o
	_, err := svc.ListSandboxFilesForPrincipal(t.Context(), access, ".")
	if !errors.Is(err, failure) || o.execs != 1 || tx.active != 0 || tx.sandbox.Status != SandboxStatusIdle {
		t.Fatalf("failed list committed activity: err=%v execs=%d active=%d status=%d", err, o.execs, tx.active, tx.sandbox.Status)
	}
}

func TestInvalidExecTargetDoesNotUpdateActivity(t *testing.T) {
	svc, tx, access := terminalRecheckFixture(t)
	svc.cfg.ExecTimeoutSeconds = 1
	o := &workspaceWriteOrchestrator{}
	svc.orchestrator = o
	_, err := svc.ExecSandboxCommand(context.Background(), contracts.SandboxExecRequest{
		TenantID: access.TenantID, SandboxID: access.SandboxID, SourceRef: access.SourceRef,
		Command: []string{"echo"}, Container: "bad//container",
	})
	if !errors.Is(err, apperr.ErrSandboxContractRequestInvalid) || tx.active != 0 || o.execs != 0 {
		t.Fatalf("invalid exec target changed activity: err=%v activity=%d execs=%d", err, tx.active, o.execs)
	}
}

type resetCapability struct {
	chainCapabilityHandler
	calls     []string
	deadlines []time.Time
	resetErr  error
	queryErr  error
}

func (c *resetCapability) Reset(ctx context.Context, _ Sandbox, _ Runtime) error {
	c.calls = append(c.calls, "reset")
	deadline, _ := ctx.Deadline()
	c.deadlines = append(c.deadlines, deadline)
	return c.resetErr
}

func (c *resetCapability) Query(ctx context.Context, _ Sandbox, _ Runtime, target string) (map[string]any, error) {
	c.calls = append(c.calls, "query:"+target)
	deadline, _ := ctx.Deadline()
	c.deadlines = append(c.deadlines, deadline)
	return nil, c.queryErr
}

type resetOrchestrator struct {
	Orchestrator
	targets  []string
	archives []RuntimeInitArchive
	err      error
}

func (o *resetOrchestrator) ResetSandboxRuntime(_ context.Context, _ CreateSandboxPlan, instance string, archives []RuntimeInitArchive) error {
	o.targets = append(o.targets, instance)
	o.archives = archives
	return o.err
}

type initArchiveStorage struct {
	objectStorage
	data  []byte
	err   error
	reads int
}

func (s *initArchiveStorage) BucketCode() string   { return "code" }
func (s *initArchiveStorage) BucketAttach() string { return "attach" }
func (s *initArchiveStorage) Get(context.Context, string, string) (io.ReadCloser, error) {
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	return io.NopCloser(bytes.NewReader(s.data)), nil
}

func initArchiveTar(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	if err := writer.WriteHeader(&tar.Header{Name: "genesis.json", Mode: 0600, Size: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestInitAssetOwnershipAndDigest(t *testing.T) {
	data := initArchiveTar(t)
	for _, tt := range []struct {
		name      string
		tenant    int64
		ref       string
		badHash   bool
		emptyHash bool
		unsafe    bool
		wantRead  bool
		wantOK    bool
	}{
		{name: "platform-selftest", ref: "s3://attach/0/sandbox/runtime-assets/genesis.tar", wantRead: true, wantOK: true},
		{name: "shared-runtime-in-tenant", tenant: 456, ref: "s3://attach/0/sandbox/runtime-assets/genesis.tar", wantRead: true, wantOK: true},
		{name: "teacher-owned", tenant: 456, ref: "s3://attach/456/genesis.tar", wantRead: true, wantOK: true},
		{name: "teacher-code-bucket", tenant: 456, ref: "s3://code/456/genesis.tar", wantRead: true, wantOK: true},
		{name: "other-tenant", tenant: 456, ref: "s3://attach/789/genesis.tar"},
		{name: "platform-cannot-read-teacher", ref: "s3://attach/456/genesis.tar"},
		{name: "negative-tenant", tenant: -1, ref: "s3://attach/0/genesis.tar"},
		{name: "wrong-bucket", tenant: 456, ref: "s3://reports/0/genesis.tar"},
		{name: "prefix-lookalike", tenant: 456, ref: "s3://attach/00/genesis.tar"},
		{name: "invalid-ref", tenant: 456, ref: "s3://attach/0/../genesis.tar"},
		{name: "shared-digest-mismatch", tenant: 456, ref: "s3://attach/0/genesis.tar", badHash: true, wantRead: true},
		{name: "shared-digest-required", tenant: 456, ref: "s3://attach/0/genesis.tar", emptyHash: true},
		{name: "shared-unsafe-archive", tenant: 456, ref: "s3://attach/0/genesis.tar", unsafe: true, wantRead: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plan, _ := runtimeAssetPlan(t)
			objects := &initArchiveStorage{data: data}
			if tt.unsafe {
				objects.data = []byte("not an archive")
			}
			asset := &plan.Runtimes[0].Runtime.AdapterSpec.InitAssets[0]
			asset.SourceRef, asset.ExpectedSHA256 = tt.ref, pkgcrypto.SHA256Hex(objects.data)
			if tt.badHash {
				asset.ExpectedSHA256 = strings.Repeat("b", 64)
			}
			if tt.emptyHash {
				asset.ExpectedSHA256 = ""
			}
			svc := &Service{objectStorage: objects, cfg: config.SandboxConfig{InitArchiveMaxBytes: 1 << 20, InitArchiveMaxFiles: 10, InitArchiveMaxUnpackedBytes: 1 << 20}}
			archives, err := svc.prepareInitArchives(context.Background(), Sandbox{TenantID: tt.tenant}, plan.Workspace.PublicAssets, plan.Runtimes)
			if (err == nil) != tt.wantOK || (objects.reads != 0) != tt.wantRead {
				t.Fatalf("ownership or digest boundary violated: err=%v reads=%d", err, objects.reads)
			}
			if tt.wantOK {
				if len(archives) != 1 || archives[0].RuntimeInstance != "chain" || archives[0].TargetDomain != VolumeDomainRuntimeState {
					t.Fatalf("lost runtime asset destination: %v", archives)
				}
				reader := tar.NewReader(bytes.NewReader(archives[0].Tarball))
				header, err := reader.Next()
				if err != nil || header.Name != "genesis.json" {
					t.Fatalf("archive was not safely repacked: header=%v err=%v", header, err)
				}
			}
		})
	}
}

type initAssetCompileStore struct {
	Store
	entered bool
	stop    error
}

func (s *initAssetCompileStore) PlatformTx(context.Context, func(context.Context, TxStore) error) error {
	s.entered = true
	return s.stop
}

func TestTeacherCompositionRejectsUnownedInitAssetsBeforeFreezing(t *testing.T) {
	for _, tt := range []struct {
		name string
		ref  string
		own  bool
	}{
		{name: "own-attachment", ref: "s3://attach/456/genesis.tar", own: true},
		{name: "own-code", ref: "s3://code/456/genesis.tar", own: true},
		{name: "arbitrary-platform-object", ref: "s3://attach/0/genesis.tar"},
		{name: "other-tenant", ref: "s3://attach/789/genesis.tar"},
		{name: "wrong-bucket", ref: "s3://reports/456/genesis.tar"},
		{name: "invalid-ref", ref: "s3://attach/456/../genesis.tar"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stop := errors.New("catalog transaction boundary")
			store := &initAssetCompileStore{stop: stop}
			svc := &Service{cfg: testEnvironmentConfig(), store: store, objectStorage: &initArchiveStorage{}}
			spec := contracts.SandboxCompositionSpec{ID: "assets", AccessProfile: contracts.SandboxAccessExperiment,
				Runtimes:   []contracts.CompositionRuntimeRef{{InstanceCode: "chain", Code: "evm", ImageVersion: "v1"}},
				InitAssets: []contracts.CompositionInitAsset{{Name: "genesis", SourceRef: tt.ref, TargetRuntimeInstance: "chain", TargetDomain: VolumeDomainRuntimeState, ExpectedSHA256: strings.Repeat("a", 64)}}}
			if _, err := contracts.CanonicalDigest(spec); err != nil {
				t.Fatal(err)
			}
			_, err := svc.CompileSandboxComposition(context.Background(), 456, spec)
			if store.entered != tt.own || (tt.own && !errors.Is(err, stop)) || (!tt.own && !errors.Is(err, apperr.ErrSandboxInitObjectRefInvalid)) {
				t.Fatalf("teacher material reached the shared snapshot registry: err=%v entered=%v", err, store.entered)
			}
		})
	}
}

func initScriptWorkspace() workspaceExecution {
	mount := true
	return workspaceExecution{directory: "/workspace", ops: WorkspaceOps{
		ExecTarget: "node/student", ScriptExecTarget: "node/worker", RunScript: []string{"run"}, PrepareWorkspace: []string{"prepare"},
		ReadFile: []string{"read"}, WriteFile: []string{"write"}, ListFiles: []string{"list"}, PackTar: []string{"pack"}, UnpackTar: []string{"unpack"}, Selftest: []string{"selftest"}, Terminal: []string{"terminal"},
	}, pods: []workload.PodSpec{{Name: "node", Containers: []workload.ComponentSpec{{
		Name: "worker", MountWorkspace: &mount, EphemeralMounts: []workload.EphemeralMountSpec{{Name: "tmp", MountPath: "/tmp"}},
	}, {Name: "student", MountWorkspace: &mount, Labels: map[string]string{studentAccessLabel: "true"}}}}}}
}

func TestWorkspaceWorkloadIsolationAndTopology(t *testing.T) {
	spec := testWorkspace(t)
	workspace := spec.Workload
	execution, err := spec.execution()
	if err != nil {
		t.Fatal(err)
	}
	if target, err := initScriptExecTarget(execution); err != nil || target != workspace.Ops.ScriptExecTarget {
		t.Fatalf("private initializer is unreachable: %q %v", target, err)
	}
	studentFound := false
	for _, pod := range execution.pods {
		for _, component := range pod.Containers {
			if pod.Name+"/"+component.Name == workspace.Ops.ExecTarget {
				studentFound = true
				if !studentAccessibleContainer(component) || !shouldMountWorkspace(component) || len(component.SecretEnv) != 0 || len(component.WritableMountDomains) != 0 {
					t.Fatal("student workspace has invalid access")
				}
				for _, domain := range component.MountDomains {
					if domain != VolumeDomainPublicAssets {
						t.Fatalf("student workspace can read private domain %q", domain)
					}
				}
			}
		}
	}
	if !studentFound {
		t.Fatal("student workspace is unreachable")
	}
	// A catalog consumer must not mutate another environment or the initializer.
	workspace.Containers[0].Labels["chaimir.io/student-access"] = "changed"
	workspace.Containers[0].Resources.Limits["memory"] = "1Gi"
	*workspace.Containers[0].MountWorkspace = false
	workspace.Containers[0].Command[0] = "changed"
	workspace.Containers[0].PrepullCommand[0] = "changed"
	workspace.Containers[0].MountDomains[0] = VolumeDomainJudgePrivate
	workspace.Ops.ReadFile[0] = "changed"
	other := NewWorkspaceWorkload("other-image")
	if !shouldMountWorkspace(workspace.Containers[1]) || workspace.Containers[1].Resources.Limits["memory"] != "256Mi" || workspace.Containers[1].Labels["chaimir.io/student-access"] != "false" || workspace.Containers[1].Command[0] != "sleep" || workspace.Containers[1].PrepullCommand[0] != "/usr/local/bin/chaimir-workspace" || workspace.Containers[1].MountDomains[0] != VolumeDomainPublicAssets {
		t.Fatal("student configuration mutated the private initializer")
	}
	if !shouldMountWorkspace(other.Containers[0]) || other.Containers[0].Resources.Limits["memory"] != "256Mi" || other.Containers[0].Labels["chaimir.io/student-access"] != "true" || other.Containers[0].Command[0] != "sleep" || other.Ops.ReadFile[0] != "/usr/local/bin/chaimir-workspace" || workspace.Ops.WriteFile[0] != "/usr/local/bin/chaimir-workspace" {
		t.Fatal("workspace configuration leaked across environments or operations")
	}
}

func TestWorkspaceTerminalUsesOnlyItsDeclaredEntry(t *testing.T) {
	for _, mode := range []string{"declared", "reordered", "other-student", "private", "missing", "secret", "private-domain", "writable-domain", "no-workspace"} {
		t.Run(mode, func(t *testing.T) {
			definition := NewWorkspaceWorkload("workspace-image")
			workspace := workspaceExecution{directory: "/workspace", ops: definition.Ops,
				pods: []workload.PodSpec{{Name: definition.Pod.Name, Containers: definition.Containers}}}
			other := definition.Containers[0]
			other.Name = "other-student"
			workspace.pods[0].Containers = append([]workload.ComponentSpec{other}, workspace.pods[0].Containers...)
			requested := ""
			switch mode {
			case "reordered":
				slices.Reverse(workspace.pods[0].Containers)
			case "other-student":
				requested = "workspace/other-student"
			case "private":
				requested = workspace.ops.ScriptExecTarget
			case "missing":
				workspace.ops.ExecTarget = ""
			case "secret":
				workspace.pods[0].Containers[1].SecretEnv = []workload.SecretEnvVarSpec{{Name: "PRIVATE", SecretName: "key", SecretKey: "value"}}
			case "private-domain":
				workspace.pods[0].Containers[1].MountDomains = []string{VolumeDomainJudgePrivate}
			case "writable-domain":
				workspace.pods[0].Containers[1].WritableMountDomains = []string{VolumeDomainPublicAssets}
			case "no-workspace":
				mount := false
				workspace.pods[0].Containers[1].MountWorkspace = &mount
			}
			target, err := workspace.terminalTarget(requested)
			allowed := mode == "declared" || mode == "reordered"
			if allowed && (err != nil || target != definition.Ops.ExecTarget) {
				t.Fatalf("declared target changed: %q %v", target, err)
			}
			if !allowed && !errors.Is(err, apperr.ErrSandboxOwnershipInvalid) {
				t.Fatalf("invalid target accepted: %q %v", target, err)
			}
		})
	}
}

func TestWorkspaceMountRejectsMissingDeclaration(t *testing.T) {
	mount := true
	for _, plan := range []CreateSandboxPlan{
		{},
		{Runtimes: []RuntimePlan{{InstanceCode: "other"}}},
		{Runtimes: []RuntimePlan{{InstanceCode: "chain", Runtime: Runtime{AdapterSpec: AdapterSpec{WorkspaceDir: "/workspace"}}}}},
	} {
		if _, err := (&K8sOrchestrator{}).containerFromTool(plan, Tool{}, workload.ComponentSpec{MountWorkspace: &mount}); !errors.Is(err, apperr.ErrSandboxWorkspaceOpsInvalid) {
			t.Fatalf("tool silently used an undeclared workspace: %v", err)
		}
	}
}

func TestWorkspacePlanSelectionIsExplicit(t *testing.T) {
	plan := CreateSandboxPlan{Workspace: testWorkspace(t), Runtimes: []RuntimePlan{
		{InstanceCode: "first", Runtime: Runtime{AdapterSpec: AdapterSpec{WorkspaceDir: "/first"}}},
		{InstanceCode: "second", Runtime: Runtime{AdapterSpec: AdapterSpec{WorkspaceDir: "/second"}}},
	}}
	workspace, err := workspaceForPlan(plan)
	if err != nil || workspace.directory != plan.Workspace.Directory {
		t.Fatalf("workspace followed runtime order: %q %v", workspace.directory, err)
	}
	plan.Workspace = WorkspaceSpec{}
	if _, err := workspaceForPlan(plan); !errors.Is(err, apperr.ErrSandboxWorkspaceOpsInvalid) {
		t.Fatalf("missing workspace silently used a runtime: %v", err)
	}
}

func TestWorkspaceSourceRejectsBeforeCatalogAccess(t *testing.T) {
	for _, operation := range []string{"write", "restore", "exec"} {
		t.Run(operation, func(t *testing.T) {
			svc, tx, access := terminalRecheckFixture(t)
			source := "experiment:2026:instance:5"
			access.SourceRef = source
			access.Principal.SourceRef = source
			var err error
			switch operation {
			case "write":
				_, err = svc.WriteSandboxFileForPrincipal(t.Context(), access, contracts.SandboxWorkspaceFileWrite{
					ContentBase64: new(string), ExpectedContentSHA256: new(string), ExpectedRevision: 1, RelativePath: "code.txt",
				})
			case "restore":
				err = svc.RestoreSandboxArchive(context.Background(), contracts.SandboxArchiveRestoreRequest{
					TenantID: 5, SandboxID: 4, SourceRef: source, ObjectRef: "s3://code/5/workspace.tar",
				})
			case "exec":
				_, err = svc.ExecSandboxCommand(context.Background(), contracts.SandboxExecRequest{
					TenantID: 5, SandboxID: 4, SourceRef: source, Command: []string{"true"},
				})
			}
			if !errors.Is(err, apperr.ErrSandboxOwnershipInvalid) || tx.runtimeReads != 0 || tx.active != 0 {
				t.Fatalf("wrong source reached catalog or side effects: err=%v reads=%d active=%d", err, tx.runtimeReads, tx.active)
			}
		})
	}
}

func TestSharedInitAssetsDoNotAuthorizeWorkspaceOrScripts(t *testing.T) {
	workspace := initScriptWorkspace()
	if _, err := initScriptExecTarget(workspace); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []int64{0, 456} {
		objects := &initArchiveStorage{}
		svc := &Service{objectStorage: objects}
		sb := Sandbox{TenantID: tenant}
		ref := "s3://attach/0/sandbox/runtime-assets/genesis.tar"
		if err := svc.restoreArchiveToWorkspace(context.Background(), sb, workspace, ref, "", "."); !errors.Is(err, apperr.ErrSandboxInitObjectRefInvalid) {
			t.Fatalf("workspace restore accepted platform material: tenant=%d err=%v", tenant, err)
		}
		if err := svc.runInitScriptIfNeeded(context.Background(), sb, workspace, ref); !errors.Is(err, apperr.ErrSandboxInitObjectRefInvalid) {
			t.Fatalf("script execution accepted platform material: tenant=%d err=%v", tenant, err)
		}
		if objects.reads != 0 {
			t.Fatal("unowned material reached object storage")
		}
	}
}

type initScriptOrchestrator struct {
	Orchestrator
	input  []byte
	target string
	err    error
}

func (o *initScriptOrchestrator) Exec(_ context.Context, _, target string, _ []string, input []byte, _ bool) ([]byte, []byte, error) {
	o.input, o.target = input, target
	return []byte("private stdout"), []byte("private stderr"), o.err
}

func TestInitScriptKeepsBoundedTenantReadAndPrivateExecution(t *testing.T) {
	readFailure := errors.New("object unavailable")
	execFailure := errors.New("execution failed")
	for _, tt := range []struct {
		name string
		data []byte
		read error
		exec error
		want error
	}{
		{name: "success", data: []byte("echo initialized\n")},
		{name: "empty", want: apperr.ErrSandboxInitArchiveTooLarge},
		{name: "too-large", data: bytes.Repeat([]byte("a"), 65), want: apperr.ErrSandboxInitArchiveTooLarge},
		{name: "read-failure", read: readFailure, want: readFailure},
		{name: "execution-failure", data: []byte("echo private\n"), exec: execFailure, want: execFailure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc, tx, _ := terminalRecheckFixture(t)
			orchestrator := &initScriptOrchestrator{err: tt.exec}
			svc.orchestrator, svc.objectStorage = orchestrator, &initArchiveStorage{data: tt.data, err: tt.read}
			svc.cfg.InitArchiveMaxBytes = 64
			err := svc.runInitScriptIfNeeded(context.Background(), tx.sandbox, initScriptWorkspace(), "s3://attach/5/init.sh")
			if !errors.Is(err, tt.want) {
				t.Fatalf("script result=%v want=%v", err, tt.want)
			}
			if tt.want == nil || tt.exec != nil {
				if orchestrator.target != "node/worker" || !bytes.Equal(orchestrator.input, tt.data) {
					t.Fatal("script did not reach the private worker through stdin")
				}
			} else if orchestrator.target != "" {
				t.Fatal("invalid object reached execution")
			}
			if err != nil && (strings.Contains(err.Error(), "private stdout") || strings.Contains(err.Error(), "private stderr")) {
				t.Fatal("execution error exposed private script output")
			}
		})
	}
}

func TestRuntimeResetPreparesAllAssetsBeforeDestruction(t *testing.T) {
	data := initArchiveTar(t)
	for _, name := range []string{"success", "read-failure", "digest-mismatch", "unsafe-archive", "invalid-declaration"} {
		t.Run(name, func(t *testing.T) {
			plan, _ := runtimeAssetPlan(t)
			store := &initArchiveStorage{data: data}
			if name == "unsafe-archive" {
				store.data = []byte("not an archive")
			}
			asset := &plan.Runtimes[0].Runtime.AdapterSpec.InitAssets[0]
			asset.ExpectedSHA256 = pkgcrypto.SHA256Hex(store.data)
			if name == "read-failure" {
				store.err = errors.New("object unavailable")
			}
			if name == "digest-mismatch" {
				asset.ExpectedSHA256 = strings.Repeat("b", 64)
			}
			if name == "invalid-declaration" {
				asset.ExpectedSHA256 = ""
			}
			plan.Runtimes[0].Runtime.AdapterSpec.Selftest = map[string]any{"query_target": "chain-id"}
			plan.Runtimes[0].Runtime.AdapterSpec.CapabilityCommands.ResetStrategy = "recreate_runtime"
			o := &resetOrchestrator{}
			cap := &resetCapability{}
			s := &Service{orchestrator: o, objectStorage: store, cfg: config.SandboxConfig{
				ReadyTimeoutSeconds: 2, ReadyPollIntervalSeconds: 1, ChainRPCTimeoutSeconds: 1,
				InitArchiveMaxBytes: 1 << 20, InitArchiveMaxFiles: 10, InitArchiveMaxUnpackedBytes: 1 << 20,
			}}
			err := s.resetRuntimeForPlan(context.Background(), plan, "chain", cap)
			if name == "success" {
				if err != nil || len(o.archives) != 1 || o.archives[0].RuntimeInstance != "chain" || o.archives[0].TargetDomain != VolumeDomainRuntimeState || len(o.archives[0].Tarball) == 0 || !slices.Equal(cap.calls, []string{"query:chain-id"}) {
					t.Fatalf("validated assets were not passed to the reset: err=%v archives=%v query=%v", err, o.archives, cap.calls)
				}
			} else if err == nil || len(o.targets) != 0 || len(cap.calls) != 0 {
				t.Fatalf("invalid assets reached destructive reset: err=%v resets=%v query=%v", err, o.targets, cap.calls)
			}
			if name == "invalid-declaration" && store.reads != 0 {
				t.Fatal("invalid declaration reached object storage")
			}
		})
	}
}

func TestRuntimeResetVerifiesNativeReadiness(t *testing.T) {
	failure := errors.New("native query rejected")
	for _, tt := range []struct {
		name     string
		strategy string
		resetErr error
		queryErr error
		want     []string
		wantErr  error
	}{
		{name: "native", want: []string{"reset", "query:chain-id"}},
		{name: "recreate", strategy: "recreate_runtime", want: []string{"query:chain-id"}},
		{name: "native-reset-failure", resetErr: failure, want: []string{"reset"}, wantErr: failure},
		{name: "recreate-failure", strategy: "recreate_runtime", resetErr: failure, wantErr: failure},
		{name: "native-not-ready", queryErr: failure, want: []string{"reset", "query:chain-id"}, wantErr: failure},
		{name: "recreated-not-ready", strategy: "recreate_runtime", queryErr: failure, want: []string{"query:chain-id"}, wantErr: failure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cap := &resetCapability{resetErr: tt.resetErr, queryErr: tt.queryErr}
			o := &resetOrchestrator{err: tt.resetErr}
			s := &Service{orchestrator: o, cfg: config.SandboxConfig{ReadyTimeoutSeconds: 2, ReadyPollIntervalSeconds: 1, ChainRPCTimeoutSeconds: 1}}
			plan := CreateSandboxPlan{Runtimes: []RuntimePlan{{InstanceCode: "workspace"}, {InstanceCode: "selected", Runtime: Runtime{AdapterSpec: AdapterSpec{
				Selftest: map[string]any{"query_target": "chain-id"}, CapabilityCommands: CapabilityCommandSet{ResetStrategy: tt.strategy},
			}}}}}
			err := s.resetRuntimeForPlan(context.Background(), plan, "selected", cap)
			if !errors.Is(err, tt.wantErr) || !slices.Equal(cap.calls, tt.want) {
				t.Fatalf("reset returned before native verification: err=%v calls=%v want=%v", err, cap.calls, tt.want)
			}
			if tt.strategy == "recreate_runtime" && !slices.Equal(o.targets, []string{"selected"}) {
				t.Fatalf("wrong runtime reset: %v", o.targets)
			}
			for _, deadline := range cap.deadlines {
				if deadline.IsZero() || !deadline.Equal(cap.deadlines[0]) {
					t.Fatalf("reset and verification must share one deadline: %v", cap.deadlines)
				}
			}
		})
	}
}

func TestRuntimeResetRejectsInvalidInputsBeforeExecution(t *testing.T) {
	for _, name := range []string{"missing-instance", "empty-target", "non-string-target", "invalid-timeout", "invalid-poll", "invalid-rpc-timeout", "canceled"} {
		t.Run(name, func(t *testing.T) {
			o := &resetOrchestrator{}
			cap := &resetCapability{}
			s := &Service{orchestrator: o, cfg: config.SandboxConfig{ReadyTimeoutSeconds: 2, ReadyPollIntervalSeconds: 1, ChainRPCTimeoutSeconds: 1}}
			plan := CreateSandboxPlan{Runtimes: []RuntimePlan{{InstanceCode: "chain", Runtime: Runtime{AdapterSpec: AdapterSpec{
				Selftest: map[string]any{"query_target": "chain-id"}, CapabilityCommands: CapabilityCommandSet{ResetStrategy: "recreate_runtime"},
			}}}}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch name {
			case "missing-instance":
				plan.Runtimes = nil
			case "empty-target":
				plan.Runtimes[0].Runtime.AdapterSpec.Selftest["query_target"] = "  "
			case "non-string-target":
				plan.Runtimes[0].Runtime.AdapterSpec.Selftest["query_target"] = 12
			case "invalid-timeout":
				s.cfg.ReadyTimeoutSeconds = 0
			case "invalid-poll":
				s.cfg.ReadyPollIntervalSeconds = 0
			case "invalid-rpc-timeout":
				s.cfg.ChainRPCTimeoutSeconds = 0
			case "canceled":
				cancel()
			}
			if err := s.resetRuntimeForPlan(ctx, plan, "chain", cap); err == nil || len(o.targets) != 0 || len(cap.calls) != 0 {
				t.Fatalf("invalid reset performed work: err=%v targets=%v calls=%v", err, o.targets, cap.calls)
			}
		})
	}
}

func freezeTestCapability(t *testing.T, tx *terminalRecheckTx, level int16, impl, plugin string, adapter AdapterSpec) {
	t.Helper()
	var snapshot contracts.SandboxCompositionSnapshot
	if err := json.Unmarshal(tx.sandbox.CompositionSnapshot, &snapshot); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(adapter)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Runtimes[0].AdapterSpec = raw
	snapshot.Runtimes[0].AdapterLevel = level
	snapshot.Runtimes[0].PluginRef = plugin
	tx.runtime.AdapterLevel = level
	tx.runtime.PluginRef = plugin
	snapshot.Runtimes[0].CapabilityImpl = impl
	tx.runtime.CapabilityImpl = impl
	digest, err := RuntimeExecutionDigest(tx.runtime.Eco, level, adapter, impl, plugin)
	if err != nil {
		t.Fatal(err)
	}
	tx.runtime.ExecutionDigest, tx.image.ExecutionDigest = digest, digest
	snapshot.Runtimes[0].ExecutionDigest = digest
	snapshot.Digest, err = contracts.CanonicalSnapshotDigest(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	tx.sandbox.CompositionDigest = snapshot.Digest
	tx.sandbox.CompositionSnapshot, err = json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
}

func TestChainRoutesRecheckMembershipBeforeExecution(t *testing.T) {
	for _, tc := range []struct {
		path, payload, expected string
		locks                   int
	}{
		{"deploy", `{"contract_ref":"sample"}`, `{"contract_ref":"sample"}`, 1},
		{"tx", `{"data":"0x1234","target_ref":"sample"}`, `{"data":"0x1234","target_ref":"sample"}`, 1},
		{"query?runtime_instance=chain&target=chainId", "", `{"target":"chainId"}`, 0},
	} {
		t.Run(tc.path, func(t *testing.T) {
			s, tx, _ := terminalRecheckFixture(t)
			adapter := tx.runtime.AdapterSpec
			target := adapter.Pods[0].Name + "/runtime"
			for name, spec := range map[string]*CapabilityCommandSpec{"deploy": &adapter.CapabilityCommands.Deploy, "tx": &adapter.CapabilityCommands.Tx, "query": &adapter.CapabilityCommands.Query} {
				*spec = CapabilityCommandSpec{ExecTarget: target, Command: []string{"helper", name}, TimeoutSeconds: 1}
			}
			freezeTestCapability(t, tx, RuntimeAdapterLevelStandard, BuiltinExecCapability, "", adapter)
			o := &workspaceWriteOrchestrator{stdout: []byte(`{"ok":true}`)}
			s.orchestrator, s.capabilities = o, builtInChainCapabilities()
			router := gin.New()
			(sandboxAPI{svc: s}).registerChainRoutes(router)
			send := func() string {
				ctx := tenant.WithContext(t.Context(), tenant.Identity{TenantID: 5, AccountID: 7})
				method, body := http.MethodGet, ""
				if tc.payload != "" {
					method, body = http.MethodPost, `{"runtime_instance":"chain","payload":`+tc.payload+`}`
				}
				req := httptest.NewRequestWithContext(ctx, method, "/sandboxes/4/chain/"+tc.path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				var result struct{ Code string }
				if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				return result.Code
			}
			if code := send(); code != apperr.CodeOK || o.execs != 1 || o.target != target || string(o.stdin) != tc.expected || tx.chainLocks != tc.locks {
				t.Fatalf("code=%s execs=%d target=%s stdin=%s locks=%d", code, o.execs, o.target, o.stdin, tx.chainLocks)
			}
			s.identity = revokeDuringModuleCheck{tx: tx}
			if code := send(); code != apperr.CodeSandboxOwnershipInvalid || o.execs != 1 || tx.activeAttempts != 1 {
				t.Fatalf("revoked member: code=%s execs=%d attempts=%d", code, o.execs, tx.activeAttempts)
			}
		})
	}
}

func TestReadOnlySandboxOperations(t *testing.T) {
	s, tx, access := terminalRecheckFixture(t)
	adapter := tx.runtime.AdapterSpec
	adapter.CapabilityCommands.Query = CapabilityCommandSpec{ExecTarget: adapter.Pods[0].Name + "/runtime", Command: []string{"helper", "query"}, TimeoutSeconds: 1}
	freezeTestCapability(t, tx, RuntimeAdapterLevelStandard, BuiltinExecCapability, "", adapter)
	o := &workspaceWriteOrchestrator{stdout: []byte(`{"chain_id":"1"}`)}
	s.orchestrator, s.capabilities = o, builtInChainCapabilities()
	ctx := t.Context()
	req := contracts.SandboxChainDeployRequest{TenantID: access.TenantID, SandboxID: access.SandboxID, SourceRef: access.SourceRef, RuntimeInstance: "chain", Payload: map[string]any{"name": "demo"}}
	_, err := s.ChainDeploy(ctx, req)
	if !errors.Is(err, apperr.ErrSandboxCapabilityUnavailable) {
		t.Fatalf("deploy: %v", err)
	}
	_, err = s.ChainSendTx(ctx, contracts.SandboxChainTxRequest(req))
	if !errors.Is(err, apperr.ErrSandboxCapabilityUnavailable) {
		t.Fatalf("transaction: %v", err)
	}
	err = s.ChainReset(ctx, contracts.SandboxChainResetRequest{TenantID: req.TenantID, SandboxID: req.SandboxID, SourceRef: req.SourceRef, RuntimeInstance: "chain"})
	if !errors.Is(err, apperr.ErrSandboxCapabilityUnavailable) {
		t.Fatalf("reset: %v", err)
	}
	if o.execs != 0 || tx.activeAttempts != 0 || tx.sandbox.Status != SandboxStatusIdle {
		t.Fatalf("rejected writes touched sandbox: exec=%d active=%d", o.execs, tx.active)
	}
	out, err := s.ChainQuery(ctx, contracts.SandboxChainQueryRequest{TenantID: req.TenantID, SandboxID: req.SandboxID, SourceRef: req.SourceRef, RuntimeInstance: "chain", Target: "chainId"})
	if err != nil || out["chain_id"] != "1" || o.execs != 1 || tx.active != 1 {
		t.Fatalf("query: result=%v err=%v exec=%d active=%d", out, err, o.execs, tx.active)
	}
}

func TestChainCapabilityUsesFrozenIdentityAfterCatalogChange(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(*Runtime)
	}{
		{name: "adapter level", mutate: func(runtime *Runtime) { runtime.AdapterLevel = RuntimeAdapterLevelPlugin }},
		{name: "capability implementation", mutate: func(runtime *Runtime) { runtime.CapabilityImpl = "changed-capability" }},
		{name: "plugin reference", mutate: func(runtime *Runtime) { runtime.PluginRef = "changed-plugin" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, tx, access := terminalRecheckFixture(t)
			adapter := tx.runtime.AdapterSpec
			adapter.CapabilityCommands.Query = CapabilityCommandSpec{ExecTarget: adapter.Pods[0].Name + "/runtime", Command: []string{"helper", "query"}, TimeoutSeconds: 1}
			freezeTestCapability(t, tx, RuntimeAdapterLevelStandard, BuiltinExecCapability, "", adapter)
			tt.mutate(&tx.runtime)
			s.orchestrator, s.capabilities = &workspaceWriteOrchestrator{stdout: []byte(`{"chain_id":"1"}`)}, builtInChainCapabilities()

			_, err := s.ChainQuery(t.Context(), contracts.SandboxChainQueryRequest{
				TenantID: access.TenantID, SandboxID: access.SandboxID, SourceRef: access.SourceRef, RuntimeInstance: "chain", Target: "chainId",
			})
			if err != nil || s.orchestrator.(*workspaceWriteOrchestrator).execs != 1 || tx.activeAttempts != 1 {
				t.Fatalf("catalog change replaced or blocked the verified frozen capability: err=%v execs=%d active=%d", err, s.orchestrator.(*workspaceWriteOrchestrator).execs, tx.activeAttempts)
			}
		})
	}
}

func TestPluginResetUsesRegisteredCapability(t *testing.T) {
	s, tx, access := terminalRecheckFixture(t)
	adapter := tx.runtime.AdapterSpec
	adapter.Selftest = map[string]any{"query_target": "chain-id"}
	freezeTestCapability(t, tx, RuntimeAdapterLevelPlugin, "", "registered-plugin", adapter)
	cap := &resetCapability{}
	s.capabilities = chainCapabilityRegistry{{level: RuntimeAdapterLevelPlugin, ref: "registered-plugin"}: func(Orchestrator) chainCapabilityHandler { return cap }}
	s.cfg.ReadyTimeoutSeconds, s.cfg.ReadyPollIntervalSeconds, s.cfg.ChainRPCTimeoutSeconds = 2, 1, 1
	if err := s.ChainReset(context.Background(), contracts.SandboxChainResetRequest{
		TenantID: access.TenantID, SandboxID: access.SandboxID, SourceRef: access.SourceRef, RuntimeInstance: "chain",
	}); err != nil {
		t.Fatalf("registered plugin reset rejected: %v", err)
	}
	if !slices.Equal(cap.calls, []string{"reset", "query:chain-id"}) {
		t.Fatalf("plugin reset skipped native verification: %v", cap.calls)
	}
}

func TestChainCapabilityResolutionAndProjectionUseSelectedLevel(t *testing.T) {
	builtin, plugin := execChainCapability{}, &resetCapability{}
	s := &Service{capabilities: builtInChainCapabilities()}
	s.capabilities[chainCapabilityKey{level: RuntimeAdapterLevelPlugin, ref: "registered-plugin"}] = func(Orchestrator) chainCapabilityHandler { return plugin }
	for _, tt := range []struct {
		name       string
		runtime    Runtime
		capability chainCapabilityHandler
		operations []string
		canReset   bool
	}{
		{name: "L1 cannot resolve L2", runtime: Runtime{AdapterLevel: RuntimeAdapterLevelHosted, CapabilityImpl: BuiltinExecCapability}},
		{name: "L3 cannot resolve L2", runtime: Runtime{AdapterLevel: RuntimeAdapterLevelPlugin, PluginRef: BuiltinExecCapability}},
		{name: "L2 cannot resolve L3", runtime: Runtime{AdapterLevel: RuntimeAdapterLevelStandard, CapabilityImpl: "registered-plugin"}},
		{name: "L2 projects only declared operations", runtime: Runtime{AdapterLevel: RuntimeAdapterLevelStandard, CapabilityImpl: BuiltinExecCapability,
			AdapterSpec: AdapterSpec{CapabilityCommands: CapabilityCommandSet{Query: CapabilityCommandSpec{Command: []string{"native-query"}}}}},
			capability: builtin, operations: []string{ChainOperationQuery}},
		{name: "registered reset with a readiness query", runtime: Runtime{AdapterLevel: RuntimeAdapterLevelStandard, CapabilityImpl: BuiltinExecCapability,
			AdapterSpec: AdapterSpec{CapabilityCommands: CapabilityCommandSet{Query: CapabilityCommandSpec{Command: []string{"query"}}, ResetStrategy: "recreate_runtime"}, Selftest: map[string]any{"query_target": "chainId"}}},
			capability: builtin, operations: []string{ChainOperationQuery}, canReset: true},
		{name: "L3 uses the registered plugin without commands", runtime: Runtime{AdapterLevel: RuntimeAdapterLevelPlugin, PluginRef: "registered-plugin"},
			capability: plugin, operations: []string{ChainOperationDeploy, ChainOperationTransaction, ChainOperationQuery}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			capability, err := s.resolveCapability(tt.runtime)
			var wantError error
			if tt.capability == nil {
				wantError = apperr.ErrSandboxCapabilityUnavailable
			}
			if capability != tt.capability || !errors.Is(err, wantError) {
				t.Errorf("resolved capability: got %T, err=%v; want %T, err=%v", capability, err, tt.capability, wantError)
			}
			item := orchestrationCatalogResponse(s.capabilities, []CatalogRuntime{{Runtime: tt.runtime}}, nil).Runtimes[0]
			if item.CanResetForInit != tt.canReset || !slices.Equal(item.ChainOperations, tt.operations) {
				t.Errorf("catalog advertised operations %v, reset %v; want %v, %v", item.ChainOperations, item.CanResetForInit, tt.operations, tt.canReset)
			}
			if ops := s.capabilities.runtimeChainOperations(tt.runtime); !slices.Equal(ops, tt.operations) {
				t.Errorf("projected operations: got %v, want %v", ops, tt.operations)
			}
		})
	}
}

func TestInitChainStepsPrepareWholeSequenceBeforeExecution(t *testing.T) {
	const plugin = "fixture"
	cap := &resetCapability{}
	s := &Service{capabilities: chainCapabilityRegistry{
		{level: RuntimeAdapterLevelPlugin, ref: plugin}: func(Orchestrator) chainCapabilityHandler { return cap },
	}, cfg: config.SandboxConfig{ReadyTimeoutSeconds: 2, ReadyPollIntervalSeconds: 1, ChainRPCTimeoutSeconds: 1}}
	plan := CreateSandboxPlan{
		Runtimes: []RuntimePlan{
			{InstanceCode: "primary", Runtime: Runtime{AdapterLevel: RuntimeAdapterLevelPlugin, PluginRef: plugin}},
			{InstanceCode: "peer", Runtime: Runtime{AdapterLevel: RuntimeAdapterLevelPlugin, PluginRef: "missing"}},
		},
		InitChainSteps: []contracts.CompositionChainStep{
			{RuntimeInstance: "primary", Op: "query", Target: "first"},
			{RuntimeInstance: "peer", Op: "query", Target: "second"},
		},
	}
	if steps, err := s.capabilities.prepareInitChainSteps(plan); !errors.Is(err, apperr.ErrSandboxCapabilityUnavailable) || len(steps) != 0 || len(cap.calls) != 0 {
		t.Fatalf("later missing capability left partial work: steps=%d calls=%v err=%v", len(steps), cap.calls, err)
	}
	plan.Runtimes[1].Runtime.PluginRef = plugin
	plan.InitChainSteps[1] = contracts.CompositionChainStep{RuntimeInstance: "peer", Op: "reset"}
	if steps, err := s.capabilities.prepareInitChainSteps(plan); !errors.Is(err, apperr.ErrSandboxSelftestSpecInvalid) || len(steps) != 0 {
		t.Fatalf("reset without a verification query: steps=%d err=%v", len(steps), err)
	}
	plan.Runtimes[1].Runtime.AdapterSpec.Selftest = map[string]any{"query_target": "second"}
	steps, err := s.capabilities.prepareInitChainSteps(plan)
	if err != nil || len(cap.calls) != 0 {
		t.Fatalf("valid preparation must be side-effect free: calls=%v err=%v", cap.calls, err)
	}
	if err := s.executeInitChainSteps(context.Background(), plan, steps); err != nil || !slices.Equal(cap.calls, []string{"query:first", "reset", "query:second"}) {
		t.Fatalf("execution order or reset verification changed: calls=%v err=%v", cap.calls, err)
	}
}

func TestChainCommandRequiresJSONObject(t *testing.T) {
	for _, tt := range []struct {
		name   string
		output string
		valid  bool
	}{
		{name: "no-output"},
		{name: "whitespace", output: " \n\t"},
		{name: "null", output: "null"},
		{name: "array", output: "[]"},
		{name: "string", output: `"ok"`},
		{name: "truncated", output: `{"height":`},
		{name: "multiple-values", output: "{}{}"},
		{name: "empty-object", output: "{}", valid: true},
		{name: "query-result", output: "{\"height\":12}\n", valid: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := &workspaceWriteOrchestrator{stdout: []byte(tt.output)}
			cap := execChainCapability{orchestrator: o}
			out, err := cap.Query(context.Background(), Sandbox{}, Runtime{AdapterSpec: AdapterSpec{
				CapabilityCommands: CapabilityCommandSet{Query: CapabilityCommandSpec{Command: []string{"native-query"}, ExecTarget: "node/runtime", TimeoutSeconds: 1}},
			}}, "chain-id")
			if (err == nil) != tt.valid || (tt.valid && out == nil) || o.execs != 1 {
				t.Fatalf("invalid native response accepted: out=%v err=%v execs=%d", out, err, o.execs)
			}
		})
	}
}

func TestChainCommandRejectsUnresolvedTimeout(t *testing.T) {
	for _, seconds := range []int32{0, -1} {
		o := &workspaceWriteOrchestrator{stdout: []byte("{}")}
		cap := execChainCapability{orchestrator: o}
		_, err := cap.Query(context.Background(), Sandbox{}, Runtime{AdapterSpec: AdapterSpec{
			CapabilityCommands: CapabilityCommandSet{Query: CapabilityCommandSpec{Command: []string{"native-query"}, ExecTarget: "node/runtime", TimeoutSeconds: seconds}},
		}}, "chain-id")
		if !errors.Is(err, apperr.ErrSandboxCapabilityUnavailable) || o.execs != 0 {
			t.Fatalf("unresolved timeout %d silently executed: err=%v execs=%d", seconds, err, o.execs)
		}
	}
}

func (*terminalRecheckTx) LockCompositionCatalog(context.Context, contracts.SandboxCompositionSnapshot) error {
	return nil
}

func TestWorkspaceLoadRejectsIncompleteOrUnsafeExecution(t *testing.T) {
	for _, mode := range []string{"valid", "relative-directory", "root-directory", "unclean-directory", "missing-volume", "different-mount", "missing-read", "shell-write", "missing-pack", "private-student", "secret-student", "missing-initializer", "student-initializer", "shared-initializer-tmp"} {
		t.Run(mode, func(t *testing.T) {
			w := testWorkspace(t)
			switch mode {
			case "relative-directory":
				w.Directory = "workspace"
			case "root-directory":
				w.Directory = "/"
			case "unclean-directory":
				w.Directory = "/workspace/../workspace"
			case "missing-volume":
				w.Domains = nil
			case "different-mount":
				w.Domains[0].MountPath = "/different"
			case "missing-read":
				w.Workload.Ops.ReadFile = nil
			case "shell-write":
				w.Workload.Ops.WriteFile = []string{"sh", "-c", "write"}
			case "missing-pack":
				w.Workload.Ops.PackTar = nil
			case "private-student":
				w.Workload.Containers[0].MountDomains = []string{VolumeDomainJudgePrivate}
			case "secret-student":
				w.Workload.Containers[0].SecretEnv = []workload.SecretEnvVarSpec{{Name: "KEY", SecretName: "private", SecretKey: "key"}}
			case "missing-initializer":
				w.Workload.Ops.ScriptExecTarget = "workspace/missing"
			case "student-initializer":
				w.Workload.Containers[1].Labels[studentAccessLabel] = "true"
			case "shared-initializer-tmp":
				w.Workload.Containers[1].EphemeralMounts = nil
			}
			plan := CreateSandboxPlan{Workspace: w}
			_, err := workspaceForPlan(plan)
			if mode == "valid" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, apperr.ErrSandboxWorkspaceOpsInvalid) {
				t.Fatalf("invalid workspace accepted: %v", err)
			}
		})
	}
}

func TestWorkspaceFileConsumersRejectUnsafeFrozenTarget(t *testing.T) {
	for _, operation := range []string{"write", "read", "list", "restore", "archive"} {
		t.Run(operation, func(t *testing.T) {
			svc, tx, access := terminalRecheckFixture(t)
			o := &workspaceWriteOrchestrator{}
			svc.orchestrator = o
			svc.cfg.ExecTimeoutSeconds = 2
			var snapshot contracts.SandboxCompositionSnapshot
			if err := json.Unmarshal(tx.sandbox.CompositionSnapshot, &snapshot); err != nil {
				t.Fatal(err)
			}
			var workspace WorkspaceSpec
			if err := json.Unmarshal(snapshot.Workspace, &workspace); err != nil {
				t.Fatal(err)
			}
			workspace.Workload.Containers[0].SecretEnv = []workload.SecretEnvVarSpec{{Name: "KEY", SecretName: "private", SecretKey: "key"}}
			var err error
			snapshot.Workspace, err = workspace.freeze()
			if err != nil {
				t.Fatal(err)
			}
			snapshot.Digest, err = contracts.CanonicalSnapshotDigest(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			tx.sandbox.CompositionDigest = snapshot.Digest
			tx.sandbox.CompositionSnapshot, err = json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			switch operation {
			case "write":
				_, err = svc.WriteSandboxFileForPrincipal(t.Context(), access, contracts.SandboxWorkspaceFileWrite{ContentBase64: new(string), ExpectedContentSHA256: new(string), ExpectedRevision: 1, RelativePath: "code.txt"})
			case "read":
				_, err = svc.ReadSandboxFileForPrincipal(t.Context(), access, "code.txt")
			case "list":
				_, err = svc.ListSandboxFilesForPrincipal(t.Context(), access, ".")
			case "restore":
				err = svc.RestoreSandboxArchive(context.Background(), contracts.SandboxArchiveRestoreRequest{TenantID: access.TenantID, SandboxID: access.SandboxID, SourceRef: access.SourceRef, ObjectRef: "code/9/input.tar"})
			case "archive":
				sb := tx.sandbox
				sb.resourceLeaseToken = "archive-owner"
				_, err = svc.saveSandboxFiles(t.Context(), sb, saveBeforeRelease, 0)
			}
			if !errors.Is(err, apperr.ErrSandboxWorkspaceOpsInvalid) || o.execs != 0 || tx.active != 0 || tx.sandbox.WorkspaceRevision != 1 {
				t.Fatalf("unsafe workspace produced side effects: err=%v execs=%d active=%d revision=%d", err, o.execs, tx.active, tx.sandbox.WorkspaceRevision)
			}
		})
	}
}

func TestStartupPublishesExecutableStateOnlyAfterAtomicLeaseRelease(t *testing.T) {
	svc, tx, _ := terminalRecheckFixture(t)
	tx.sandbox.Phase = SandboxPhaseAllocating
	tx.sandbox.Status = SandboxStatusCreating
	tx.sandbox.resourceLeaseToken = "startup-lease"
	tx.sandbox.resourceLeaseUntil = time.Now().Add(time.Minute)

	advanced, err := svc.advanceStartupState(context.Background(), tx.sandbox,
		SandboxPhaseReady, SandboxStatusReady, SandboxStatusCreating)
	if err != nil || !advanced {
		t.Fatalf("atomic startup completion advanced=%v err=%v", advanced, err)
	}
	if tx.leaseReleaseCalls != 1 || !tx.leaseReleaseSawReadyState || tx.sandbox.resourceLeaseToken != "" ||
		!sandboxExecAllowed(tx.sandbox) || tx.sandbox.PreparationOutcome != SandboxPreparationSucceeded || tx.sandbox.PreparationFinishedAt.IsZero() {
		t.Fatalf("startup published an unusable ready state: sandbox=%+v release_calls=%d release_saw_ready=%v",
			tx.sandbox, tx.leaseReleaseCalls, tx.leaseReleaseSawReadyState)
	}
}

func TestStartupCompletionRollsBackWhenLeaseReleaseFails(t *testing.T) {
	svc, tx, _ := terminalRecheckFixture(t)
	tx.sandbox.Phase = SandboxPhaseAllocating
	tx.sandbox.Status = SandboxStatusCreating
	tx.sandbox.resourceLeaseToken = "startup-lease"
	tx.sandbox.resourceLeaseUntil = time.Now().Add(time.Minute)
	failure := errors.New("lease release failed")
	tx.leaseReleaseErr = failure
	advanced, err := svc.advanceStartupState(context.Background(), tx.sandbox,
		SandboxPhaseReady, SandboxStatusReady, SandboxStatusCreating)
	if advanced || !errors.Is(err, failure) || tx.sandbox.Phase != SandboxPhaseAllocating ||
		tx.sandbox.Status != SandboxStatusCreating || tx.sandbox.resourceLeaseToken != "startup-lease" {
		t.Fatalf("failed lease release published readiness: advanced=%v err=%v phase=%d status=%d lease=%q",
			advanced, err, tx.sandbox.Phase, tx.sandbox.Status, tx.sandbox.resourceLeaseToken)
	}
}
