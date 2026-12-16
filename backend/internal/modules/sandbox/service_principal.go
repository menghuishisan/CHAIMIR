package sandbox

import (
	"context"
	"io"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/workload"
	"chaimir/pkg/terminal"
)

func validatePrincipalAccess(access contracts.SandboxPrincipalRequest) error {
	if access.TenantID <= 0 || access.SandboxID <= 0 || !auth.ValidSourceRef(access.SourceRef) ||
		access.Principal.AuthorizationID <= 0 || access.Principal.AuthorizationRevision <= 0 ||
		access.Principal.SubjectTenantID <= 0 || access.Principal.SubjectAccountID <= 0 ||
		strings.TrimSpace(access.Principal.SourceRef) != strings.TrimSpace(access.SourceRef) {
		return apperr.ErrSandboxOwnershipInvalid
	}
	return nil
}

// 业务授权由调用网关逐请求校验；状态观察不要求当前目录允许执行。
func (s *Service) sandboxForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest) (Sandbox, error) {
	if err := validatePrincipalAccess(access); err != nil {
		return Sandbox{}, err
	}
	return s.sandboxForSource(ctx, access.TenantID, access.SandboxID, access.SourceRef)
}

// GetSandboxForPrincipal 返回经业务网关授权的沙箱摘要。
func (s *Service) GetSandboxForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest) (contracts.SandboxInfo, error) {
	sb, err := s.sandboxForPrincipal(ctx, access)
	if err != nil {
		return contracts.SandboxInfo{}, err
	}
	return s.sandboxInfo(ctx, sb)
}

// ReadSandboxFileForPrincipal 读取经业务授权的公开工作区文件。
func (s *Service) ReadSandboxFileForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest, relativePath string) (contracts.SandboxWorkspaceFileRead, error) {
	sb, err := s.sandboxForPrincipal(ctx, access)
	if err != nil {
		return contracts.SandboxWorkspaceFileRead{}, err
	}
	return s.readSandboxFile(ctx, sb, 0, relativePath)
}

// ListSandboxFilesForPrincipal 列出经业务授权的公开工作区目录。
func (s *Service) ListSandboxFilesForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest, relativePath string) (contracts.SandboxWorkspaceFileList, error) {
	sb, err := s.sandboxForPrincipal(ctx, access)
	if err != nil {
		return contracts.SandboxWorkspaceFileList{}, err
	}
	return s.listSandboxFiles(ctx, sb, 0, relativePath)
}

// WriteSandboxFileForPrincipal 写入经业务授权的公开工作区文件。
func (s *Service) WriteSandboxFileForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest, req contracts.SandboxWorkspaceFileWrite) (contracts.SandboxWorkspaceFileWritten, error) {
	sb, err := s.sandboxForPrincipal(ctx, access)
	if err != nil {
		return contracts.SandboxWorkspaceFileWritten{}, err
	}
	return s.putSandboxFile(ctx, sb, 0, req)
}

// SaveSandboxFilesForPrincipal 立即保存经业务授权的工作区。
func (s *Service) SaveSandboxFilesForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest) (contracts.SandboxWorkspaceSave, error) {
	sb, err := s.sandboxForPrincipal(ctx, access)
	if err != nil {
		return contracts.SandboxWorkspaceSave{}, err
	}
	return s.saveSandboxFiles(ctx, sb, saveOnRequest, 0)
}

// RunCommandToolForPrincipal 在业务网关已经校验授权的情况下执行工具白名单内命令。
func (s *Service) RunCommandToolForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest, toolCode string, req contracts.SandboxCommandToolRequest) (contracts.SandboxCommandToolResult, error) {
	if strings.TrimSpace(toolCode) == "" || !workload.ValidNonShellCommand(req.Command) {
		return contracts.SandboxCommandToolResult{}, apperr.ErrSandboxToolRunRequestInvalid
	}
	sb, err := s.sandboxForPrincipal(ctx, access)
	if err != nil {
		return contracts.SandboxCommandToolResult{}, err
	}
	return s.runCommandTool(ctx, sb, 0, toolCode, req)
}

// TerminalTargetForPrincipal 返回业务授权主体可进入的学生终端目标。
func (s *Service) TerminalTargetForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest, container string) (contracts.SandboxTerminalTarget, error) {
	sb, err := s.sandboxForPrincipal(ctx, access)
	if err != nil {
		return contracts.SandboxTerminalTarget{}, err
	}
	return s.terminalTarget(sb, container)
}

// AttachSandboxTerminal 按业务授权主体重新校验目标后连接终端。
func (s *Service) AttachSandboxTerminal(ctx context.Context, access contracts.SandboxPrincipalRequest, target contracts.SandboxTerminalTarget, stdin io.Reader, stdout io.Writer, sizes terminal.SizeQueue) error {
	sb, err := s.sandboxForPrincipal(ctx, access)
	if err != nil {
		return err
	}
	return s.attachTerminal(ctx, sb, 0, target, stdin, stdout, sizes)
}

// ProgressSubscriptionForPrincipal 返回经业务授权的进度主题及当前状态。
func (s *Service) ProgressSubscriptionForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest) (string, contracts.SandboxProgressMessage, error) {
	sb, err := s.sandboxForPrincipal(ctx, access)
	if err != nil {
		return "", contracts.SandboxProgressMessage{}, err
	}
	return progressTopic(sb.TenantID, sb.ID), progressFromState(sb.Phase, sb.Status, ""), nil
}

// ToolProxyTargetForPrincipal 返回业务授权主体可代理的 Web 工具内部目标。
func (s *Service) ToolProxyTargetForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest, toolCode, proxyPath string) (contracts.SandboxToolProxy, error) {
	sb, err := s.sandboxForPrincipal(ctx, access)
	if err != nil {
		return contracts.SandboxToolProxy{}, err
	}
	return s.toolProxyTarget(ctx, sb, 0, toolCode, proxyPath)
}

// ChainDeployForPrincipal 执行经业务授权的链部署。
func (s *Service) ChainDeployForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest, runtimeInstance string, payload map[string]any) (map[string]any, error) {
	if err := validatePrincipalAccess(access); err != nil {
		return nil, err
	}
	return s.ChainDeploy(ctx, contracts.SandboxChainDeployRequest{TenantID: access.TenantID, SandboxID: access.SandboxID, SourceRef: access.SourceRef, RuntimeInstance: runtimeInstance, Payload: payload})
}

// ChainSendTxForPrincipal 执行经业务授权的链交易。
func (s *Service) ChainSendTxForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest, runtimeInstance string, payload map[string]any) (map[string]any, error) {
	if err := validatePrincipalAccess(access); err != nil {
		return nil, err
	}
	return s.ChainSendTx(ctx, contracts.SandboxChainTxRequest{TenantID: access.TenantID, SandboxID: access.SandboxID, SourceRef: access.SourceRef, RuntimeInstance: runtimeInstance, Payload: payload})
}

// ChainQueryForPrincipal 执行经业务授权的链查询。
func (s *Service) ChainQueryForPrincipal(ctx context.Context, access contracts.SandboxPrincipalRequest, runtimeInstance, target string) (map[string]any, error) {
	if err := validatePrincipalAccess(access); err != nil {
		return nil, err
	}
	return s.ChainQuery(ctx, contracts.SandboxChainQueryRequest{TenantID: access.TenantID, SandboxID: access.SandboxID, SourceRef: access.SourceRef, RuntimeInstance: runtimeInstance, Target: target})
}
