package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/workload"
	"chaimir/pkg/logging"
)

// RunPlatformSelftest 在已编译的平台组合中执行真实自检命令,结束后无论成功失败都回收临时资源。
func (s *Service) RunPlatformSelftest(ctx context.Context, req contracts.SandboxPlatformSelftestRequest) error {
	if err := validatePlatformSelftestRequest(req); err != nil {
		return err
	}
	if s.cfg.ReadyTimeoutSeconds <= 0 || s.cfg.SelftestRecycleTimeoutSeconds <= 0 {
		return apperr.ErrSandboxSelftestRecycleConfigInvalid
	}
	digest, err := contracts.CanonicalSnapshotDigest(req.CompositionSnapshot)
	if err != nil || digest != req.CompositionSnapshot.Digest {
		return apperr.ErrSandboxCreateRequestInvalid
	}
	plan, err := s.planForSnapshot(ctx, req.CompositionSnapshot)
	if err != nil {
		return err
	}
	workspace, err := workspaceForPlan(plan)
	if err != nil {
		return err
	}
	execTarget, err := privateExecutionTarget(req.ExecTarget, req.CompositionSnapshot)
	if err != nil {
		return err
	}

	selftestID := s.ids.Generate()
	sb := Sandbox{
		ID:             selftestID,
		TenantID:       0,
		Namespace:      "sbx-selftest-" + ids.Format(selftestID),
		Phase:          SandboxPhaseAllocating,
		Status:         SandboxStatusCreating,
		OwnerAccountID: 0,
	}
	plan.Sandbox = sb

	ctx = logging.WithAttrs(ctx, slog.Int64("sandbox_id", sb.ID), slog.String("namespace", sb.Namespace),
		slog.String("composition_digest", digest), slog.String("exec_target", execTarget))
	operationCtx, operationCancel := context.WithTimeout(ctx, time.Duration(req.TimeoutSec)*time.Second)
	defer operationCancel()
	started := time.Now()
	archives, runErr := s.prepareInitArchives(operationCtx, sb, plan.Workspace.PublicAssets, plan.Runtimes)
	if runErr == nil {
		runErr = s.orchestrator.CreateSandboxResources(operationCtx, plan, archives)
	}
	if runErr == nil {
		runErr = s.prepareWorkspaceBeforeAccess(operationCtx, sb, workspace)
	}
	if runErr == nil {
		runErr = operationCtx.Err()
	}
	logPlatformSelftestStage(operationCtx, "prepare", started, runErr)
	if runErr != nil {
		runErr = fmt.Errorf("平台自检资源准备失败: %w", runErr)
	} else {
		for index, command := range req.Commands {
			if err := operationCtx.Err(); err != nil {
				runErr = fmt.Errorf("平台自检第%d条命令开始前预算已结束: %w", index+1, err)
				logPlatformSelftestStage(operationCtx, "execute", time.Now(), runErr, slog.Int("command_index", index+1))
				break
			}
			started = time.Now()
			_, stderr, commandErr := s.orchestrator.Exec(operationCtx, sb.Namespace, execTarget, command, nil, false)
			if commandErr == nil {
				commandErr = operationCtx.Err()
			}
			logPlatformSelftestStage(operationCtx, "execute", started, commandErr,
				slog.Int("command_index", index+1), slog.String("executable", command[0]))
			if commandErr != nil {
				runErr = fmt.Errorf("平台自检命令 %q 执行失败: %w: %s", command[0], commandErr, strings.TrimSpace(string(stderr)))
				break
			}
		}
	}
	operationCancel()

	cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(s.cfg.SelftestRecycleTimeoutSeconds)*time.Second)
	defer cleanupCancel()
	started = time.Now()
	cleanupErr := s.orchestrator.DestroySandboxResources(cleanupCtx, sb)
	if cleanupErr == nil {
		cleanupErr = cleanupCtx.Err()
	}
	logPlatformSelftestStage(cleanupCtx, "cleanup", started, cleanupErr)
	if cleanupErr != nil {
		runErr = errors.Join(runErr, fmt.Errorf("回收平台自检资源失败: %w", cleanupErr))
	}
	if runErr != nil {
		return apperr.ErrSandboxSelftestFailed.WithCause(runErr)
	}
	return nil
}

// logPlatformSelftestStage 记录阶段和剩余预算，便于区分准备耗时、命令超时与回收失败。
func logPlatformSelftestStage(ctx context.Context, stage string, started time.Time, err error, attrs ...slog.Attr) {
	attrs = append(attrs, slog.String("stage", stage), slog.Duration("duration", time.Since(started)))
	if deadline, ok := ctx.Deadline(); ok {
		attrs = append(attrs, slog.Duration("remaining", time.Until(deadline)))
	}
	if err != nil {
		logging.ErrorContext(ctx, "platform sandbox selftest stage failed", apperr.ErrSandboxSelftestFailed.WithCause(err), attrs...)
		return
	}
	slog.Default().LogAttrs(ctx, slog.LevelInfo, "platform sandbox selftest stage completed", logging.AttrsFromContext(ctx, attrs...)...)
}

func privateExecutionTarget(target string, snapshot contracts.SandboxCompositionSnapshot) (string, error) {
	if safeExecTarget(target) {
		for _, component := range snapshot.PrivateSidecars {
			if target == "workspace/"+component.Name {
				return target, nil
			}
		}
	}
	return "", apperr.ErrSandboxContractRequestInvalid
}

// validatePlatformSelftestRequest 校验平台自检只能执行完整 argv,并限制在判题私有组合内。
func validatePlatformSelftestRequest(req contracts.SandboxPlatformSelftestRequest) error {
	if req.CompositionSnapshot.Spec.AccessProfile != contracts.SandboxAccessJudgePrivate || !safeExecTarget(strings.TrimSpace(req.ExecTarget)) || req.TimeoutSec <= 0 || len(req.Commands) == 0 {
		return apperr.ErrSandboxContractRequestInvalid
	}
	if strings.TrimSpace(req.CompositionSnapshot.Digest) == "" {
		return apperr.ErrSandboxCreateRequestInvalid
	}
	for _, command := range req.Commands {
		if !workload.ValidCommand(command) {
			return apperr.ErrSandboxContractRequestInvalid
		}
	}
	return nil
}
