package sandbox

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/workload"
	"chaimir/pkg/apperr"
)

type WorkspaceSpec struct {
	PublicAssets []InitAssetSpec        `json:"-"`
	Directory    string                 `json:"directory"`
	Domains      []VolumeDomainSpec     `json:"domains"`
	Workload     WorkspaceWorkload      `json:"workload"`
	Archive      workload.ComponentSpec `json:"archive"`
	ArchiveOps   PrivateArchiveOps      `json:"archive_ops"`
}

func newWorkspaceSpec(cfg config.SandboxConfig) (WorkspaceSpec, error) {
	image, ok := cfg.AttestedImage("tool/workspace")
	if !ok {
		return WorkspaceSpec{}, fmt.Errorf("工作区镜像未准入")
	}
	archive, ok := cfg.AttestedImage("base/judge-min")
	if !ok {
		return WorkspaceSpec{}, fmt.Errorf("私有归档镜像未准入")
	}
	readOnly, mount := true, false
	w := WorkspaceSpec{Directory: "/workspace", Workload: NewWorkspaceWorkload(image),
		Domains: []VolumeDomainSpec{
			{Name: VolumeDomainWorkspace, MountPath: "/workspace", StudentAccess: VolumeAccessReadWrite, Persistence: VolumePersistenceObjectStorageCode, SnapshotScope: VolumeSnapshotAlways},
			{Name: VolumeDomainPublicAssets, MountPath: "/public-assets", StudentAccess: VolumeAccessReadOnly, Persistence: VolumePersistenceEphemeral, SnapshotScope: VolumeSnapshotNever},
			{Name: VolumeDomainJudgePrivate, MountPath: "/judge-private", StudentAccess: VolumeAccessNone, Persistence: VolumePersistenceEphemeral, SnapshotScope: VolumeSnapshotNever},
		},
		Archive: workload.ComponentSpec{Name: "private-archive", ImageURL: archive, Command: []string{"sleep", "2147483647"}, ReadOnlyRootFilesystem: &readOnly, MountWorkspace: &mount,
			Labels: map[string]string{"chaimir.io/student-access": "false", "chaimir.io/sensitivity": "judge-private"}, MountDomains: []string{VolumeDomainJudgePrivate}, WritableMountDomains: []string{VolumeDomainJudgePrivate},
			EphemeralMounts: []workload.EphemeralMountSpec{{Name: "private-archive-tmp", MountPath: "/tmp"}}, PrepullCommand: []string{"tar", "--help"}},
		ArchiveOps: PrivateArchiveOps{ExecTarget: "workspace/private-archive", UnpackTar: []string{"tar", "-C", "{{domain}}", "-xf", "-"}},
	}
	return w, nil
}

// adapter projects only shared workload primitives; it does not create a chain identity.
func (w WorkspaceSpec) adapter() AdapterSpec {
	components := append([]workload.ComponentSpec(nil), w.Workload.Containers...)
	components = append(components, w.Archive)
	pod := w.Workload.Pod
	pod.Containers = append(append([]workload.ComponentSpec(nil), pod.Containers...), workload.ComponentSpec{Name: w.Archive.Name})
	return AdapterSpec{WorkspaceDir: w.Directory, VolumeDomains: w.Domains, InfraSidecars: components, Pods: []workload.PodSpec{pod}, WorkspaceOps: w.Workload.Ops, PrivateArchiveOps: w.ArchiveOps}
}

func workspaceFromSnapshot(snapshot contracts.SandboxCompositionSnapshot) (WorkspaceSpec, error) {
	var w WorkspaceSpec
	if err := jsonx.DecodeStrictKnownFields(snapshot.Workspace, &w); err != nil {
		return w, err
	}
	if _, err := workspaceExecutionFromAdapter(w.adapter()); err != nil {
		return WorkspaceSpec{}, err
	}
	adapter := w.adapter()
	if err := normalizeAndValidateVolumeDomains(&adapter); err != nil {
		return WorkspaceSpec{}, err
	}
	if err := validateAdapterComponentMountDomains(adapter); err != nil {
		return WorkspaceSpec{}, err
	}
	pod := w.Workload.Pod
	if pod.Name != "workspace" || len(pod.InitContainers) != 0 || len(pod.Containers) != len(w.Workload.Containers) {
		return WorkspaceSpec{}, apperr.ErrSandboxPodTopologyInvalid
	}
	names := map[string]bool{w.Archive.Name: true}
	for _, component := range w.Workload.Containers {
		if component.PrepullHold != (pod.Name+"/"+component.Name == w.Workload.Ops.ExecTarget) || !mountNamePattern.MatchString(component.Name) || names[component.Name] {
			return WorkspaceSpec{}, apperr.ErrSandboxPodTopologyInvalid
		}
		names[component.Name] = true
	}
	delete(names, w.Archive.Name)
	for _, ref := range pod.Containers {
		if !names[ref.Name] || !podContainerIsReferenceOnly(ref) {
			return WorkspaceSpec{}, apperr.ErrSandboxPodTopologyInvalid
		}
		delete(names, ref.Name)
	}
	archive := w.Archive
	if err := validatePrivateArchiveOps(w.ArchiveOps); err != nil {
		return WorkspaceSpec{}, err
	}
	if archive.PrepullHold || !mountNamePattern.MatchString(archive.Name) || w.ArchiveOps.ExecTarget != pod.Name+"/"+archive.Name || studentAccessibleContainer(archive) || shouldMountWorkspace(archive) || len(archive.SecretEnv) != 0 || !slices.Equal(archive.MountDomains, []string{VolumeDomainJudgePrivate}) || !slices.Equal(archive.WritableMountDomains, []string{VolumeDomainJudgePrivate}) {
		return WorkspaceSpec{}, apperr.ErrSandboxPrivateDomainInvalid
	}
	assets, _, err := compositionAssetTargets(snapshot.Spec.InitAssets)
	if err != nil {
		return WorkspaceSpec{}, err
	}
	w.PublicAssets = assets
	return w, nil
}

func (w WorkspaceSpec) freeze() (json.RawMessage, error) { return json.Marshal(w) }

type workspaceExecution struct {
	directory string
	ops       WorkspaceOps
	pods      []workload.PodSpec
}

func workspaceExecutionFromAdapter(adapter AdapterSpec) (workspaceExecution, error) {
	w := workspaceExecution{directory: adapter.WorkspaceDir, ops: adapter.WorkspaceOps, pods: podTopologyForAdapter(adapter)}
	domain, ok := volumeDomainByName(adapter, VolumeDomainWorkspace)
	if !ok || !path.IsAbs(w.directory) || w.directory == "/" || path.Clean(w.directory) != w.directory || domain.MountPath != w.directory {
		return workspaceExecution{}, apperr.ErrSandboxWorkspaceOpsInvalid
	}
	if err := validateWorkspaceOps(w.ops); err != nil {
		return workspaceExecution{}, err
	}
	if _, err := w.terminalTarget(""); err != nil {
		return workspaceExecution{}, apperr.ErrSandboxWorkspaceOpsInvalid.WithCause(err)
	}
	if _, err := initScriptExecTarget(w); err != nil {
		return workspaceExecution{}, err
	}
	return w, nil
}

func workspaceExecutionSnapshot(sb Sandbox) (workspaceExecution, error) {
	snapshot, err := verifiedCompositionSnapshot(sb)
	if err != nil {
		return workspaceExecution{}, err
	}
	w, err := workspaceFromSnapshot(snapshot)
	if err != nil {
		return workspaceExecution{}, err
	}
	return workspaceExecutionFromAdapter(w.adapter())
}

func workspaceForPlan(plan CreateSandboxPlan) (workspaceExecution, error) {
	return workspaceExecutionFromAdapter(plan.Workspace.adapter())
}

func (w workspaceExecution) terminalTarget(requested string) (string, error) {
	target := strings.TrimSpace(w.ops.ExecTarget)
	if !explicitExecTarget(target) || (strings.TrimSpace(requested) != "" && strings.TrimSpace(requested) != target) {
		return "", apperr.ErrSandboxOwnershipInvalid
	}
	for _, pod := range w.pods {
		for _, component := range pod.Containers {
			if pod.Name+"/"+component.Name != target {
				continue
			}
			if !studentAccessibleContainer(component) || !shouldMountWorkspace(component) || len(component.SecretEnv) != 0 || len(component.WritableMountDomains) != 0 {
				return "", apperr.ErrSandboxOwnershipInvalid
			}
			for _, domain := range component.MountDomains {
				if strings.TrimSpace(domain) != VolumeDomainPublicAssets {
					return "", apperr.ErrSandboxOwnershipInvalid
				}
			}
			return target, nil
		}
	}
	return "", apperr.ErrSandboxOwnershipInvalid
}

type WorkspaceWorkload struct {
	Containers []workload.ComponentSpec `json:"containers"`
	Pod        workload.PodSpec         `json:"pod"`
	Ops        WorkspaceOps             `json:"ops"`
}

// NewWorkspaceWorkload supplies the public workspace and its separate private
// initializer. The caller owns all returned state and supplies an attested image.
func NewWorkspaceWorkload(imageURL string) WorkspaceWorkload {
	component := func(name, home string, student bool) workload.ComponentSpec {
		readOnly, mount := true, true
		access := "false"
		if student {
			access = "true"
		}
		return workload.ComponentSpec{
			Name: name, ImageURL: imageURL, Command: []string{"sleep", "2147483647"},
			Env: []workload.EnvVarSpec{{Name: "HOME", Value: home}},
			Resources: workload.ResourceSpec{
				Requests: map[string]string{"cpu": "50m", "memory": "64Mi"},
				Limits:   map[string]string{"cpu": "250m", "memory": "256Mi"},
			},
			ReadOnlyRootFilesystem: &readOnly, MountWorkspace: &mount,
			Labels:          map[string]string{"chaimir.io/student-access": access},
			MountDomains:    []string{VolumeDomainPublicAssets},
			EphemeralMounts: []workload.EphemeralMountSpec{{Name: name + "-tmp", MountPath: "/tmp"}},
			PrepullCommand:  []string{"/usr/local/bin/chaimir-workspace", "selftest"},
		}
	}
	student := component("student-shell", "/runtime-state/workspace-home", true)
	student.EphemeralMounts = append(student.EphemeralMounts, workload.EphemeralMountSpec{
		Name: "student-shell-home", MountPath: "/runtime-state/workspace-home",
	})
	student.PrepullHold = true
	initializer := component("init-script", "/tmp", false)
	initializer.Labels["chaimir.io/sensitivity"] = "init-script"
	command := func(action string, args ...string) []string {
		return append([]string{"/usr/local/bin/chaimir-workspace", action}, args...)
	}
	return WorkspaceWorkload{
		Containers: []workload.ComponentSpec{student, initializer},
		Pod:        workload.PodSpec{Name: "workspace", Containers: []workload.ComponentSpec{{Name: student.Name}, {Name: initializer.Name}}},
		Ops: WorkspaceOps{
			ExecTarget: "workspace/student-shell", ScriptExecTarget: "workspace/init-script",
			CleanWorkspace: command("clean", "{{workspace}}"),
			ReadFile:       command("read", "{{workspace}}", "{{path}}"),
			WriteFile:      command("write", "{{workspace}}", "{{path}}"),
			ListFiles:      command("list", "{{workspace}}", "{{path}}"),
			PackTar:        command("pack", "{{workspace}}", "{{path}}"),
			UnpackTar:      command("unpack", "{{workspace}}", "{{path}}"),
			RunScript:      command("run", "{{workspace}}", "{{workspace}}"),
			Terminal:       command("terminal", "{{workspace}}"), Selftest: command("selftest"),
		},
	}
}
