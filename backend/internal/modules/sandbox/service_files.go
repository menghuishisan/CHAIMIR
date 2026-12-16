package sandbox

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"path"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/intx"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/timex"
	"chaimir/internal/platform/upload"
	"chaimir/internal/platform/workload"
	"chaimir/pkg/crypto"
	"chaimir/pkg/jsonvalue"
	"chaimir/pkg/logging"
)

// FindSavedSandboxWorkspaceArchiveBySourceRef 查询单工作区来源的保存历史，不依赖前一代沙箱 ID。
func (s *Service) FindSavedSandboxWorkspaceArchiveBySourceRef(ctx context.Context, tenantID int64, sourceRef string) (string, error) {
	sourceRef = strings.TrimSpace(sourceRef)
	if tenantID <= 0 || !auth.ValidSourceRef(sourceRef) {
		return "", apperr.ErrSandboxContractRequestInvalid
	}
	var archive string
	err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		archive, err = s.findSavedWorkspaceArchive(ctx, tx, tenantID, sourceRef, "")
		return err
	})
	return archive, err
}

func (s *Service) findSavedWorkspaceArchive(ctx context.Context, tx TxStore, tenantID int64, sourceRef, componentID string) (string, error) {
	key, err := tx.GetSavedWorkspaceKey(ctx, tenantID, sourceRef, componentID)
	if err != nil {
		return "", apperr.ErrSandboxFilePersistFailed.WithCause(err)
	}
	if key == "" {
		return "", nil
	}
	ref, err := storage.ObjectRefString(s.objectStorage.BucketCode(), key)
	if err != nil {
		return "", apperr.ErrSandboxFilePersistFailed.WithCause(err)
	}
	return ref, nil
}

func (s *Service) putSandboxFile(ctx context.Context, sb Sandbox, accountID int64, req contracts.SandboxWorkspaceFileWrite) (contracts.SandboxWorkspaceFileWritten, error) {
	if req.ContentBase64 == nil || req.ExpectedContentSHA256 == nil || req.ExpectedRevision <= 0 || !auth.ValidSourceRef(sb.SourceRef) {
		return contracts.SandboxWorkspaceFileWritten{}, apperr.ErrSandboxFileWriteRequestInvalid
	}
	expected := *req.ExpectedContentSHA256
	if expected == "" {
		expected = "new"
	} else if len(expected) != 64 || expected != strings.ToLower(expected) || !crypto.ValidSHA256Hex(expected) {
		return contracts.SandboxWorkspaceFileWritten{}, apperr.ErrSandboxFileWriteRequestInvalid
	}
	relative, err := validateWorkspacePath(req.RelativePath)
	if err != nil {
		return contracts.SandboxWorkspaceFileWritten{}, err
	}
	content, err := base64.StdEncoding.DecodeString(*req.ContentBase64)
	if err != nil {
		return contracts.SandboxWorkspaceFileWritten{}, apperr.ErrSandboxFileWriteRequestInvalid.WithCause(err)
	}
	workspace, err := s.workspaceForSandbox(sb)
	if err != nil {
		return contracts.SandboxWorkspaceFileWritten{}, err
	}
	if !sandboxExecAllowed(sb) {
		return contracts.SandboxWorkspaceFileWritten{}, apperr.ErrSandboxStateInvalid
	}
	target := path.Join(workspace.directory, relative)
	command := append(workspaceCommand(workspace.ops.WriteFile, workspace.directory, target), expected)
	ctx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ExecTimeoutSeconds))
	defer cancel()
	var revision int64
	if err := s.store.TenantTx(ctx, sb.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		revision, err = tx.MarkSandboxActive(ctx, sb, accountID, req.ExpectedRevision)
		if err != nil {
			return err
		}
		if _, stderr, err := s.orchestrator.Exec(ctx, sb.Namespace, workspace.ops.ExecTarget, command, content, false); err != nil {
			if string(bytes.TrimSpace(stderr)) == "workspace_file_conflict" {
				return apperr.ErrConflict
			}
			return sandboxExecFailure(apperr.ErrSandboxFileInvalid, err, stderr)
		}
		return nil
	}); err != nil {
		return contracts.SandboxWorkspaceFileWritten{}, err
	}
	s.scheduleDebouncedSave(ctx, sb.TenantID, sb.ID)
	return contracts.SandboxWorkspaceFileWritten{WorkspaceRevision: revision, ContentSHA256: crypto.SHA256Hex(content)}, nil
}

// PutSandboxPrivateArchive 把隐藏判题归档写入私有执行域。
func (s *Service) PutSandboxPrivateArchive(ctx context.Context, req contracts.SandboxPrivateArchiveInjectRequest) error {
	if req.TenantID <= 0 || req.SandboxID <= 0 || req.ContentBase64 == "" || !auth.ValidSourceRef(req.SourceRef) {
		return apperr.ErrSandboxPrivateArchiveInvalid
	}
	if strings.TrimSpace(req.Domain) != VolumeDomainJudgePrivate || strings.TrimSpace(req.ArchiveName) == "" {
		return apperr.ErrSandboxPrivateArchiveInvalid
	}
	content, err := base64.StdEncoding.DecodeString(req.ContentBase64)
	if err != nil {
		return apperr.ErrSandboxPrivateArchiveInvalid.WithCause(err)
	}
	if int64(len(content)) > s.cfg.InitArchiveMaxBytes {
		return apperr.ErrSandboxPrivateArchiveInvalid
	}
	tarball, err := upload.SafeArchiveTar(req.ArchiveName, content, upload.ArchiveLimits{MaxFiles: s.cfg.InitArchiveMaxFiles, MaxUnpackedBytes: s.cfg.InitArchiveMaxUnpackedBytes})
	if err != nil {
		return apperr.ErrSandboxPrivateArchiveInvalid.WithCause(err)
	}
	sb, runtime, err := s.sandboxEnvironmentForSource(ctx, req.TenantID, req.SandboxID, req.SourceRef)
	if err != nil {
		return err
	}
	if err := s.markSandboxExecutionActive(ctx, sb, 0); err != nil {
		return err
	}
	domain, ok := volumeDomainByName(runtime.adapter(), req.Domain)
	if !ok || domain.StudentAccess != VolumeAccessNone || domain.SnapshotScope != VolumeSnapshotNever {
		return apperr.ErrSandboxPrivateDomainInvalid
	}
	command := workspaceCommand(runtime.ArchiveOps.UnpackTar, domain.MountPath, domain.MountPath)
	if _, stderr, err := s.orchestrator.Exec(ctx, sb.Namespace, strings.TrimSpace(runtime.ArchiveOps.ExecTarget), command, tarball, false); err != nil {
		return sandboxExecFailure(apperr.ErrSandboxPrivateArchiveInvalid, err, stderr)
	}
	return nil
}

// PutSandboxFileForOwner 校验操作者归属后写入工作区文件。
func (s *Service) PutSandboxFileForOwner(ctx context.Context, tenantID, accountID, sandboxID int64, req contracts.SandboxWorkspaceFileWrite) (contracts.SandboxWorkspaceFileWritten, error) {
	sb, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID)
	if err != nil {
		return contracts.SandboxWorkspaceFileWritten{}, err
	}
	return s.putSandboxFile(ctx, sb, accountID, req)
}

func (s *Service) readSandboxFile(ctx context.Context, sb Sandbox, accountID int64, relativePath string) (contracts.SandboxWorkspaceFileRead, error) {
	ctx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ExecTimeoutSeconds))
	defer cancel()
	relative, err := validateWorkspacePath(relativePath)
	if err != nil {
		return contracts.SandboxWorkspaceFileRead{}, err
	}
	workspace, err := s.workspaceForSandbox(sb)
	if err != nil {
		return contracts.SandboxWorkspaceFileRead{}, err
	}
	target := path.Join(workspace.directory, relative)
	command := workspaceCommand(workspace.ops.ReadFile, workspace.directory, target)
	var out contracts.SandboxWorkspaceFileRead
	if err := s.store.TenantTx(ctx, sb.TenantID, func(ctx context.Context, tx TxStore) error {
		revision, err := activateSandbox(ctx, tx, sb, accountID)
		if err != nil {
			return err
		}
		stdout, stderr, err := s.orchestrator.Exec(ctx, sb.Namespace, workspace.ops.ExecTarget, command, nil, false)
		if err != nil {
			return sandboxExecFailure(apperr.ErrSandboxFileReadFailed, err, stderr)
		}
		out = contracts.SandboxWorkspaceFileRead{
			RelativePath:      relative,
			ContentBase64:     base64.StdEncoding.EncodeToString(stdout),
			ContentSHA256:     crypto.SHA256Hex(stdout),
			ContentSize:       int64(len(stdout)),
			WorkspaceRevision: revision,
		}
		return nil
	}); err != nil {
		return contracts.SandboxWorkspaceFileRead{}, err
	}
	return out, nil
}

// ReadSandboxFileForOwner 校验操作者归属后读取工作区文件。
func (s *Service) ReadSandboxFileForOwner(ctx context.Context, tenantID, accountID, sandboxID int64, relativePath string) (contracts.SandboxWorkspaceFileRead, error) {
	sb, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID)
	if err != nil {
		return contracts.SandboxWorkspaceFileRead{}, err
	}
	return s.readSandboxFile(ctx, sb, accountID, relativePath)
}

func (s *Service) listSandboxFiles(ctx context.Context, sb Sandbox, accountID int64, relativePath string) (contracts.SandboxWorkspaceFileList, error) {
	ctx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ExecTimeoutSeconds))
	defer cancel()
	relative, err := validateWorkspaceListPath(relativePath)
	if err != nil {
		return contracts.SandboxWorkspaceFileList{}, err
	}
	workspace, err := s.workspaceForSandbox(sb)
	if err != nil {
		return contracts.SandboxWorkspaceFileList{}, err
	}
	target := path.Join(workspace.directory, relative)
	command := workspaceCommand(workspace.ops.ListFiles, workspace.directory, target)
	var visible []contracts.SandboxWorkspaceFileEntry
	if err := s.store.TenantTx(ctx, sb.TenantID, func(ctx context.Context, tx TxStore) error {
		_, err := activateSandbox(ctx, tx, sb, accountID)
		if err != nil {
			return err
		}
		stdout, stderr, err := s.orchestrator.Exec(ctx, sb.Namespace, workspace.ops.ExecTarget, command, nil, false)
		if err != nil {
			return sandboxExecFailure(apperr.ErrSandboxFileListFailed, err, stderr)
		}
		var entries []contracts.SandboxWorkspaceFileEntry
		if err := jsonvalue.DecodeKnownFields(stdout, &entries); err != nil {
			return apperr.ErrSandboxFileListDecodeFailed.WithCause(err)
		}
		visible = make([]contracts.SandboxWorkspaceFileEntry, 0, len(entries))
		for _, entry := range entries {
			if strings.TrimSpace(entry.Name) == "" || entry.Size < 0 {
				return apperr.ErrSandboxFileEntryInvalid
			}
			if workload.IsPrivateWorkspacePath(entry.RelativePath) {
				continue
			}
			if _, err := validateWorkspacePath(entry.RelativePath); err != nil {
				return apperr.ErrSandboxFileEntryInvalid.WithCause(err)
			}
			visible = append(visible, entry)
		}
		return nil
	}); err != nil {
		return contracts.SandboxWorkspaceFileList{}, err
	}
	return contracts.SandboxWorkspaceFileList{RelativePath: relative, Entries: visible}, nil
}

// ListSandboxFilesForOwner 校验操作者归属后列出工作区目录。
func (s *Service) ListSandboxFilesForOwner(ctx context.Context, tenantID, accountID, sandboxID int64, relativePath string) (contracts.SandboxWorkspaceFileList, error) {
	sb, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID)
	if err != nil {
		return contracts.SandboxWorkspaceFileList{}, err
	}
	return s.listSandboxFiles(ctx, sb, accountID, relativePath)
}

// SaveSandboxFiles 保存由业务来源绑定的工作区。
func (s *Service) SaveSandboxFiles(ctx context.Context, req contracts.SandboxSaveRequest) (contracts.SandboxWorkspaceSave, error) {
	if req.TenantID <= 0 || req.SandboxID <= 0 || !auth.ValidSourceRef(req.SourceRef) {
		return contracts.SandboxWorkspaceSave{}, apperr.ErrSandboxContractRequestInvalid
	}
	sb, err := s.sandboxForSource(ctx, req.TenantID, req.SandboxID, req.SourceRef)
	if err != nil {
		return contracts.SandboxWorkspaceSave{}, err
	}
	return s.saveSandboxFiles(ctx, sb, saveOnRequest, 0)
}

type workspaceSaveMode uint8

const (
	saveOnRequest workspaceSaveMode = iota
	saveDebounced
	saveBeforeRelease
)

func (s *Service) saveSandboxFiles(ctx context.Context, sb Sandbox, mode workspaceSaveMode, accountID int64) (contracts.SandboxWorkspaceSave, error) {
	ctx, cancel := context.WithTimeout(ctx, timeDurationSeconds(s.cfg.ExecTimeoutSeconds))
	defer cancel()
	tenantID, sandboxID := sb.TenantID, sb.ID
	var pending *time.Timer
	if mode != saveDebounced {
		s.asyncMu.Lock()
		pending = s.saveTimers[sandboxID]
		s.asyncMu.Unlock()
	}
	var workspace workspaceExecution
	var err error
	if mode == saveBeforeRelease {
		if sb.resourceLeaseToken == "" {
			return contracts.SandboxWorkspaceSave{}, apperr.ErrSandboxStateInvalid
		}
		workspace, err = workspaceExecutionSnapshot(sb)
	} else {
		if !sandboxExecAllowed(sb) {
			return contracts.SandboxWorkspaceSave{}, apperr.ErrSandboxStateInvalid
		}
		workspace, err = s.workspaceForSandbox(sb)
	}
	if err != nil {
		return contracts.SandboxWorkspaceSave{}, err
	}
	target := workspace.ops.ExecTarget
	if mode == saveBeforeRelease {
		target = workspaceArchiveExecTarget(sb)
	}
	command := workspaceCommand(workspace.ops.PackTar, workspace.directory, workspace.directory)
	var saved contracts.SandboxWorkspaceSave
	if err := s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		revision, err := lockWorkspaceForSave(ctx, tx, sb, mode, accountID)
		if err != nil {
			return err
		}
		stdout, stderr, err := s.orchestrator.Exec(ctx, sb.Namespace, target, command, nil, false)
		if err != nil {
			return sandboxExecFailure(apperr.ErrSandboxFilePersistFailed, err, stderr)
		}
		stdout, err = workload.SanitizeWorkspaceArchive(stdout)
		if err != nil {
			return apperr.ErrSandboxFilePersistFailed.WithCause(err)
		}
		// 同内容对象可能已被其他提交引用，事务失败时仍须保留。
		hash := crypto.SHA256Hex(stdout)
		key, err := storage.ObjectKey(tenantID, "sandbox", "code", ids.Format(sandboxID), hash+".tar")
		if err != nil {
			return apperr.ErrSandboxFilePersistFailed.WithCause(err)
		}
		ref, err := storage.ObjectRefString(s.objectStorage.BucketCode(), key)
		if err != nil {
			return apperr.ErrSandboxFilePersistFailed.WithCause(err)
		}
		if err := s.objectStorage.Put(ctx, s.objectStorage.BucketCode(), key, bytes.NewReader(stdout), int64(len(stdout)), "application/x-tar"); err != nil {
			return apperr.ErrSandboxFilePersistFailed.WithCause(err)
		}
		if err := tx.UpdateSandboxCode(ctx, tenantID, sandboxID, key, hash); err != nil {
			return apperr.ErrSandboxFilePersistFailed.WithCause(err)
		}
		saved = contracts.SandboxWorkspaceSave{CodeStorageKey: ref, CodeHash: hash, WorkspaceRevision: revision}
		return nil
	}); err != nil {
		return contracts.SandboxWorkspaceSave{}, err
	}
	if pending != nil {
		s.asyncMu.Lock()
		if s.saveTimers[sandboxID] == pending {
			s.cancelDebouncedSaveLocked(sandboxID)
		}
		s.asyncMu.Unlock()
	}
	return saved, nil
}

func lockWorkspaceForSave(ctx context.Context, tx TxStore, sb Sandbox, mode workspaceSaveMode, accountID int64) (int64, error) {
	if mode == saveOnRequest {
		return activateSandbox(ctx, tx, sb, accountID)
	}
	locked, err := tx.GetSandboxForUpdate(ctx, sb.TenantID, sb.ID)
	if err != nil {
		return 0, apperr.ErrSandboxFilePersistFailed.WithCause(err)
	}
	if locked.SourceRef != sb.SourceRef || locked.Namespace != sb.Namespace || locked.CompositionDigest != sb.CompositionDigest {
		return 0, apperr.ErrConflict
	}
	if !sandboxWorkspaceSaveAllowed(locked, sb.resourceLeaseToken) {
		return 0, apperr.ErrSandboxStateInvalid
	}
	return locked.WorkspaceRevision, nil
}

// SaveSandboxFilesForOwner 校验操作者归属后立即持久化工作区。
func (s *Service) SaveSandboxFilesForOwner(ctx context.Context, tenantID, accountID, sandboxID int64) (contracts.SandboxWorkspaceSave, error) {
	sb, err := s.sandboxForOwner(ctx, tenantID, accountID, sandboxID)
	if err != nil {
		return contracts.SandboxWorkspaceSave{}, err
	}
	return s.saveSandboxFiles(ctx, sb, saveOnRequest, accountID)
}

// ExecSandboxCommand 在沙箱内执行受限内部命令。
func (s *Service) ExecSandboxCommand(ctx context.Context, req contracts.SandboxExecRequest) (contracts.SandboxExecResult, error) {
	if req.TenantID <= 0 || req.SandboxID <= 0 || !workload.ValidNonShellCommand(req.Command) || !auth.ValidSourceRef(req.SourceRef) {
		return contracts.SandboxExecResult{}, apperr.ErrSandboxContractRequestInvalid
	}
	sb, runtime, err := s.sandboxEnvironmentForSource(ctx, req.TenantID, req.SandboxID, req.SourceRef)
	if err != nil {
		return contracts.SandboxExecResult{}, err
	}
	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		var ok bool
		timeoutSec, ok = intx.Int32(s.cfg.ExecTimeoutSeconds)
		if !ok {
			return contracts.SandboxExecResult{}, apperr.ErrSandboxContractRequestInvalid
		}
	}
	if timeoutSec <= 0 {
		return contracts.SandboxExecResult{}, apperr.ErrSandboxContractRequestInvalid
	}
	execCtx, cancel := context.WithTimeout(ctx, timeDurationSeconds(int(timeoutSec)))
	defer cancel()
	target := runtime.Workload.Ops.ExecTarget
	if strings.TrimSpace(req.Container) != "" {
		snapshot, snapshotErr := verifiedCompositionSnapshot(sb)
		if snapshotErr != nil {
			return contracts.SandboxExecResult{}, snapshotErr
		}
		if err := validatePrivateSidecars(privateSidecarsFromContract(snapshot.PrivateSidecars), s.cfg, runtime.adapter()); err != nil {
			return contracts.SandboxExecResult{}, err
		}
		target, err = privateExecutionTarget(req.Container, snapshot)
		if err != nil {
			return contracts.SandboxExecResult{}, apperr.ErrSandboxContractRequestInvalid
		}
	}
	if err := s.markSandboxExecutionActive(ctx, sb, 0); err != nil {
		return contracts.SandboxExecResult{}, err
	}
	stdout, stderr, err := s.orchestrator.Exec(execCtx, sb.Namespace, target, req.Command, req.Stdin, false)
	if err != nil {
		return contracts.SandboxExecResult{}, sandboxExecFailure(apperr.ErrSandboxExecFailed, err, stderr)
	}
	return contracts.SandboxExecResult{Stdout: stdout, Stderr: stderr}, nil
}

func safeExecTarget(target string) bool {
	podName, containerName := splitExecTarget(target)
	return mountNamePattern.MatchString(podName) && mountNamePattern.MatchString(containerName)
}

func (s *Service) sandboxEnvironmentForSource(ctx context.Context, tenantID, sandboxID int64, source string) (Sandbox, WorkspaceSpec, error) {
	sb, err := s.sandboxForSource(ctx, tenantID, sandboxID, source)
	if err != nil {
		return Sandbox{}, WorkspaceSpec{}, err
	}
	w, err := s.workspaceSpecForSandbox(sb)
	return sb, w, err
}

func timeDurationSeconds(sec int) time.Duration {
	return time.Duration(sec) * time.Second
}

func sandboxExecAllowed(sb Sandbox) bool {
	return sb.resourceLeaseToken == "" && contracts.SandboxExecutionReady(sb.Phase, sb.Status)
}

func sandboxWorkspaceSaveAllowed(sb Sandbox, leaseToken string) bool {
	if leaseToken == "" {
		return sandboxExecAllowed(sb)
	}
	phaseReady := sb.Phase == SandboxPhaseReady || sb.Phase == SandboxPhaseFullyReady
	statusReady := sb.Status == SandboxStatusReady || sb.Status == SandboxStatusRunning || sb.Status == SandboxStatusIdle || sb.Status == SandboxStatusRecycling
	return phaseReady && statusReady && sb.resourceLeaseToken == leaseToken && sb.resourceLeaseUntil.After(timex.Now())
}

func volumeDomainByName(spec AdapterSpec, name string) (VolumeDomainSpec, bool) {
	for _, domain := range spec.VolumeDomains {
		if domain.Name == strings.TrimSpace(name) {
			return domain, true
		}
	}
	return VolumeDomainSpec{}, false
}

func workspaceCommand(template []string, workspaceDir, targetPath string) []string {
	out := make([]string, 0, len(template))
	for _, part := range template {
		part = strings.ReplaceAll(part, WorkspacePlaceholderRoot, workspaceDir)
		part = strings.ReplaceAll(part, WorkspacePlaceholderPath, targetPath)
		part = strings.ReplaceAll(part, WorkspacePlaceholderDomain, targetPath)
		out = append(out, part)
	}
	return out
}

func (s *Service) scheduleDebouncedSave(ctx context.Context, tenantID, sandboxID int64) {
	delay := time.Duration(s.cfg.FileSaveDebounceMs) * time.Millisecond
	if delay <= 0 {
		return
	}
	traceAttrs := logging.AttrsFromContext(ctx)
	s.asyncMu.Lock()
	defer s.asyncMu.Unlock()
	if s.closing {
		return
	}
	s.cancelDebouncedSaveLocked(sandboxID)
	s.asyncTasks.Add(1)
	saveBase := logging.WithAttrs(context.WithoutCancel(ctx), traceAttrs...)
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		s.asyncMu.Lock()
		if s.saveTimers[sandboxID] != timer {
			s.asyncMu.Unlock()
			return
		}
		delete(s.saveTimers, sandboxID)
		s.asyncMu.Unlock()
		var err error
		defer func() { s.finishAsync(err) }()
		saveCtx, cancel := context.WithTimeout(saveBase, timeDurationSeconds(s.cfg.ExecTimeoutSeconds))
		defer cancel()
		sb, err := s.sandboxRecord(saveCtx, tenantID, sandboxID)
		if err == nil {
			_, err = s.saveSandboxFiles(saveCtx, sb, saveDebounced, 0)
		}
		if err != nil {
			logging.ErrorContext(saveCtx, "sandbox debounced file save failed", apperr.AsAppError(err), slog.Int64("tenant_id", tenantID), slog.Int64("sandbox_id", sandboxID))
		}
	})
	s.saveTimers[sandboxID] = timer
}

func (s *Service) cancelDebouncedSaveLocked(sandboxID int64) {
	if timer := s.saveTimers[sandboxID]; timer != nil {
		timer.Stop()
		delete(s.saveTimers, sandboxID)
		s.asyncTasks.Done()
	}
}

func (s *Service) sandboxWorkspaceForSource(ctx context.Context, tenantID, sandboxID int64, source string) (Sandbox, workspaceExecution, error) {
	sb, err := s.sandboxForSource(ctx, tenantID, sandboxID, source)
	if err != nil {
		return Sandbox{}, workspaceExecution{}, err
	}
	workspace, err := s.workspaceForSandbox(sb)
	return sb, workspace, err
}
