package sandbox

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/intx"
	"chaimir/internal/platform/workload"
	"chaimir/internal/platform/ws"
	"chaimir/pkg/terminal"

	k8sexec "k8s.io/client-go/util/exec"
)

const studentAccessLabel = "chaimir.io/student-access"

func sandboxTerminalSessionScope(sandboxID int64) string {
	return "sandbox:" + ids.Format(sandboxID) + ":terminal"
}

func sandboxProgressSessionScope(sandboxID int64) string {
	return "sandbox:" + ids.Format(sandboxID) + ":progress"
}

func (s *Service) closeSandboxSessions(tenantID, accountID, sandboxID int64) error {
	if s.sessions == nil {
		return nil
	}
	return closeSandboxSessionsFor(s.sessions, tenantID, accountID, sandboxID)
}

func closeSandboxSessionsFor(hub ws.SessionCloser, tenantID, accountID, sandboxID int64) error {
	if tenantID <= 0 || accountID <= 0 || sandboxID <= 0 {
		return apperr.ErrSandboxContractRequestInvalid
	}
	if hub == nil {
		return apperr.ErrSandboxToolProxyUnavailable
	}
	return errors.Join(
		hub.CloseSession(ws.SessionKey{TenantID: tenantID, AccountID: accountID, Scope: sandboxTerminalSessionScope(sandboxID)}),
		hub.CloseSession(ws.SessionKey{TenantID: tenantID, AccountID: accountID, Scope: sandboxProgressSessionScope(sandboxID)}),
	)
}

// TerminalTargetForOwner 校验用户归属并解析允许进入的终端容器。
func (s *Service) TerminalTargetForOwner(ctx context.Context, tenantID, accountID, sandboxID int64, container string) (contracts.SandboxTerminalTarget, error) {
	sb, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID)
	if err != nil {
		return contracts.SandboxTerminalTarget{}, err
	}
	return s.terminalTarget(sb, container)
}

func (s *Service) terminalTarget(sb Sandbox, container string) (contracts.SandboxTerminalTarget, error) {
	workspace, err := s.workspaceForSandbox(sb)
	if err != nil {
		return contracts.SandboxTerminalTarget{}, err
	}
	if !sandboxExecAllowed(sb) {
		return contracts.SandboxTerminalTarget{}, apperr.ErrSandboxStateInvalid
	}
	target, err := workspace.terminalTarget(container)
	if err != nil {
		return contracts.SandboxTerminalTarget{}, err
	}
	return contracts.SandboxTerminalTarget{
		TenantID: sb.TenantID, SandboxID: sb.ID, Namespace: sb.Namespace, Container: target,
		Command: workspaceCommand(workspace.ops.Terminal, workspace.directory, workspace.directory),
	}, nil
}

// AttachTerminalForOwner 在连接时复核当前账号和终端目标。
func (s *Service) AttachTerminalForOwner(ctx context.Context, tenantID, accountID int64, target contracts.SandboxTerminalTarget, stdin io.Reader, stdout io.Writer, sizes terminal.SizeQueue) error {
	sb, err := s.sandboxForOwner(ctx, tenantID, accountID, target.SandboxID)
	if err != nil {
		return err
	}
	return s.attachTerminal(ctx, sb, accountID, target, stdin, stdout, sizes)
}

func (s *Service) attachTerminal(ctx context.Context, sb Sandbox, accountID int64, target contracts.SandboxTerminalTarget, stdin io.Reader, stdout io.Writer, sizes terminal.SizeQueue) error {
	expected, err := s.terminalTarget(sb, target.Container)
	if err != nil {
		return err
	}
	if expected.TenantID != target.TenantID || expected.SandboxID != target.SandboxID || expected.Namespace != target.Namespace || expected.Container != target.Container || !slices.Equal(expected.Command, target.Command) {
		return apperr.ErrSandboxOwnershipInvalid
	}
	if err := s.markSandboxExecutionActive(ctx, sb, accountID); err != nil {
		return err
	}
	return s.orchestrator.ExecStream(ctx, expected.Namespace, expected.Container, expected.Command, stdin, stdout, stdout, true, sizes)
}

// ToolProxyTargetForOwner 校验用户归属并解析 Web 工具代理目标。
func (s *Service) ToolProxyTargetForOwner(ctx context.Context, tenantID, accountID, sandboxID int64, toolCode, proxyPath string) (contracts.SandboxToolProxy, error) {
	sb, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID)
	if err != nil {
		return contracts.SandboxToolProxy{}, err
	}
	return s.toolProxyTarget(ctx, sb, accountID, toolCode, proxyPath)
}

func (s *Service) toolProxyTarget(ctx context.Context, sb Sandbox, accountID int64, toolCode, proxyPath string) (contracts.SandboxToolProxy, error) {
	tool, err := s.readySandboxTool(ctx, sb, SandboxToolKindWebEmbed, toolCode)
	if err != nil {
		return contracts.SandboxToolProxy{}, err
	}
	target, err := toolProxyURL(sb, tool, proxyPath)
	if err != nil {
		return contracts.SandboxToolProxy{}, err
	}
	if err := s.markSandboxExecutionActive(ctx, sb, accountID); err != nil {
		return contracts.SandboxToolProxy{}, err
	}
	tenantID, sandboxID := sb.TenantID, sb.ID
	return contracts.SandboxToolProxy{Target: target, ScheduleSave: func(ctx context.Context) { s.scheduleDebouncedSave(ctx, tenantID, sandboxID) }}, nil
}

// toolProxyURL 保持最长路径段匹配；不得因声明顺序把请求发往其他组件。
func toolProxyURL(sb Sandbox, tool SandboxTool, proxyPath string) (*url.URL, error) {
	if err := validateToolServicesAndRoutes(&tool.ResourceSpec); err != nil {
		return nil, apperr.ErrSandboxToolProxyUnavailable.WithCause(err)
	}
	proxyPath = "/" + strings.TrimPrefix(proxyPath, "/")
	var selected *workload.RouteSpec
	for i := range tool.ResourceSpec.Routes {
		route := &tool.ResourceSpec.Routes[i]
		prefix := route.PathPrefix
		if prefix != "/" && proxyPath != prefix && !strings.HasPrefix(proxyPath, prefix+"/") {
			continue
		}
		if selected == nil || len(prefix) > len(selected.PathPrefix) {
			selected = route
		}
	}
	if selected == nil || strings.TrimSpace(sb.Namespace) == "" {
		return nil, apperr.ErrSandboxToolProxyUnavailable.WithCause(fmt.Errorf("工具 %s 的路径 %q 无有效 Service 目标", tool.ToolCode, proxyPath))
	}
	for _, service := range tool.ResourceSpec.Services {
		if service.Name != selected.Service {
			continue
		}
		for _, port := range service.Ports {
			if port.Name == selected.Port {
				return &url.URL{Scheme: "http", Host: fmt.Sprintf("%s.%s.svc.cluster.local:%d", service.Name, sb.Namespace, port.Port)}, nil
			}
		}
	}
	return nil, apperr.ErrSandboxToolProxyUnavailable
}

// RunCommandToolForOwner 在命令工具容器中执行一次受控 argv 命令。
func (s *Service) RunCommandToolForOwner(ctx context.Context, tenantID, accountID, sandboxID int64, toolCode string, req contracts.SandboxCommandToolRequest) (contracts.SandboxCommandToolResult, error) {
	if tenantID <= 0 || accountID <= 0 || sandboxID <= 0 || strings.TrimSpace(toolCode) == "" || !workload.ValidNonShellCommand(req.Command) {
		return contracts.SandboxCommandToolResult{}, apperr.ErrSandboxToolRunRequestInvalid
	}
	sb, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID)
	if err != nil {
		return contracts.SandboxCommandToolResult{}, err
	}
	return s.runCommandTool(ctx, sb, accountID, toolCode, req)
}

func (s *Service) runCommandTool(ctx context.Context, sb Sandbox, accountID int64, toolCode string, req contracts.SandboxCommandToolRequest) (contracts.SandboxCommandToolResult, error) {
	tool, err := s.readySandboxTool(ctx, sb, SandboxToolKindCommand, toolCode)
	if err != nil {
		return contracts.SandboxCommandToolResult{}, err
	}
	stdin, err := decodeOptionalBase64(req.StdinBase64)
	if err != nil {
		return contracts.SandboxCommandToolResult{}, apperr.ErrSandboxToolRunRequestInvalid.WithCause(err)
	}
	target := commandToolExecTarget(tool)
	if target == "" {
		return contracts.SandboxCommandToolResult{}, apperr.ErrSandboxToolProxyUnavailable
	}
	if !commandToolCommandAllowed(tool.ResourceSpec.CommandPolicy, req.Command) {
		return contracts.SandboxCommandToolResult{}, apperr.ErrSandboxToolRunRequestInvalid
	}
	defaultTimeout, ok := intx.Int32(s.cfg.ExecTimeoutSeconds)
	if !ok || defaultTimeout <= 0 {
		return contracts.SandboxCommandToolResult{}, apperr.ErrSandboxToolRunRequestInvalid
	}
	timeoutSec := commandToolTimeoutSeconds(tool.ResourceSpec.CommandPolicy, req.TimeoutSec, defaultTimeout)
	if timeoutSec <= 0 {
		return contracts.SandboxCommandToolResult{}, apperr.ErrSandboxToolRunRequestInvalid
	}
	if err := s.markSandboxExecutionActive(ctx, sb, accountID); err != nil {
		return contracts.SandboxCommandToolResult{}, err
	}
	execCtx, cancel := context.WithTimeout(ctx, timeDurationSeconds(int(timeoutSec)))
	defer cancel()
	stdout, stderr, execErr := s.orchestrator.Exec(execCtx, sb.Namespace, target, req.Command, stdin, false)
	exitCode := 0
	if execErr != nil {
		var exited bool
		exitCode, exited = commandToolExitCode(execErr)
		if !exited {
			return contracts.SandboxCommandToolResult{}, sandboxExecFailure(apperr.ErrSandboxExecFailed, execErr, stderr)
		}
	}
	return contracts.SandboxCommandToolResult{StdoutBase64: base64.StdEncoding.EncodeToString(stdout), StderrBase64: base64.StdEncoding.EncodeToString(stderr), ExitCode: exitCode}, nil
}

func commandToolExitCode(err error) (int, bool) {
	if exitErr, ok := errors.AsType[k8sexec.CodeExitError](err); ok {
		return exitErr.ExitStatus(), true
	}
	return 0, false
}

func commandToolExecTarget(tool SandboxTool) string {
	if len(tool.ResourceSpec.Components) == 0 {
		return ""
	}
	component := tool.ResourceSpec.Components[0]
	if strings.TrimSpace(component.Name) == "" {
		return ""
	}
	return toolComponentPodName(tool.ToolCode, component.Name) + "/" + component.Name
}

func commandToolCommandAllowed(policy CommandToolPolicy, command []string) bool {
	if !workload.ValidNonShellCommand(command) {
		return false
	}
	for _, allowed := range policy.AllowedArgv {
		if slices.Equal(command, allowed) {
			return true
		}
	}
	return false
}

func commandToolTimeoutSeconds(policy CommandToolPolicy, requested, platformMax int32) int32 {
	if requested <= 0 {
		requested = policy.DefaultTimeoutSeconds
	}
	limit := policy.MaxTimeoutSeconds
	if platformMax > 0 && (limit <= 0 || platformMax < limit) {
		limit = platformMax
	}
	if limit <= 0 {
		return 0
	}
	if requested > limit {
		return limit
	}
	return requested
}

func decodeOptionalBase64(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(raw)
}

func runtimeExecTarget(runtime Runtime) string {
	for _, pod := range podGroupForRuntime(runtime) {
		for _, container := range pod.Containers {
			if container.Name == runtime.AdapterSpec.RuntimeContainer.Name {
				return pod.Name + "/" + container.Name
			}
		}
	}
	return "sandbox/" + runtime.AdapterSpec.RuntimeContainer.Name
}

func podGroupForRuntime(runtime Runtime) []workload.PodSpec {
	return podTopologyForAdapter(runtime.AdapterSpec)
}
