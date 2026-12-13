// experiment rules 文件集中放置 M7 输入校验、状态机和组件编排规则。
package experiment

import (
	"fmt"
	"regexp"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"chaimir/pkg/apperr"
)

const maxCheckpointBindingOutputBytes = 16 * 1024

var componentIDPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)

// validateExperimentRequest 校验教师向导草稿的边界字段和组件结构。
func validateExperimentRequest(req ExperimentRequest, validJudgeMode func(string) bool) (ExperimentRequest, error) {
	req.Name = strings.TrimSpace(req.Name)
	req.Description = strings.TrimSpace(req.Description)
	req.TemplateRef = strings.TrimSpace(req.TemplateRef)
	req.TemplateVersion = strings.TrimSpace(req.TemplateVersion)
	if (req.TemplateRef == "") != (req.TemplateVersion == "") {
		return ExperimentRequest{}, apperr.ErrExperimentInvalid
	}
	if req.Name == "" || len(req.Name) > 255 {
		return ExperimentRequest{}, apperr.ErrExperimentInvalid
	}
	if req.CourseID < 0 || req.WizardStep < 1 || req.WizardStep > 4 {
		return ExperimentRequest{}, apperr.ErrExperimentInvalid
	}
	if req.CollabMode == 0 {
		req.CollabMode = CollabModeSolo
	}
	if req.CollabMode != CollabModeSolo && req.CollabMode != CollabModeGroup {
		return ExperimentRequest{}, apperr.ErrExperimentInvalid
	}
	if req.Components.Envs == nil {
		req.Components.Envs = []EnvComponentRequest{}
	}
	if req.Components.Sims == nil {
		req.Components.Sims = []SimComponent{}
	}
	if req.Components.Checkpoints == nil {
		req.Components.Checkpoints = []CheckpointComponent{}
	}
	if req.Components.Stages == nil {
		req.Components.Stages = []StageConfig{}
	}
	req.Components = normalizeComponentConfig(req.Components)
	if err := validateComponentConfig(req.Components, req.CollabMode, req.GroupConfig, validJudgeMode); err != nil {
		return ExperimentRequest{}, err
	}
	return req, nil
}

// validateComponentConfig 校验自由组合组件的引用完整性和分值边界。
func validateComponentConfig(cfg ComponentConfigRequest, collabMode int16, group GroupConfig, validJudgeMode func(string) bool) error {
	ids := map[string]bool{}
	envIDs := map[string]bool{}
	simIDs := map[string]bool{}
	for _, env := range cfg.Envs {
		id := strings.TrimSpace(env.ID)
		if !componentIDPattern.MatchString(id) || ids[id] || !env.AccessProfile.Valid() {
			return apperr.ErrExperimentInvalid
		}
		for _, runtime := range env.Runtimes {
			if strings.TrimSpace(runtime.InstanceCode) == "" || strings.TrimSpace(runtime.Code) == "" || strings.TrimSpace(runtime.ImageVersion) == "" {
				return apperr.ErrExperimentInvalid
			}
		}
		if err := validateEnvComponentSandboxContract(env); err != nil {
			return err
		}
		ids[id] = true
		envIDs[id] = true
	}
	for _, sim := range cfg.Sims {
		id := strings.TrimSpace(sim.ID)
		if !componentIDPattern.MatchString(id) || ids[id] || strings.TrimSpace(sim.PackageCode) == "" || strings.TrimSpace(sim.Version) == "" {
			return apperr.ErrExperimentInvalid
		}
		ids[id] = true
		simIDs[id] = true
	}
	checkpointIDs := map[string]bool{}
	for _, cp := range cfg.Checkpoints {
		if !componentIDPattern.MatchString(cp.ID) || checkpointIDs[cp.ID] || strings.TrimSpace(cp.ItemCode) == "" || strings.TrimSpace(cp.ItemVersion) == "" || cp.Score <= 0 {
			return apperr.ErrExperimentCheckpointInvalid
		}
		if cp.Mode != "" && !validJudgeMode(cp.Mode) {
			return apperr.ErrExperimentCheckpointInvalid
		}
		if cp.EnvID != "" && !envIDs[cp.EnvID] {
			return apperr.ErrExperimentCheckpointInvalid
		}
		if cp.SimID != "" && !simIDs[cp.SimID] {
			return apperr.ErrExperimentCheckpointInvalid
		}
		checkpointIDs[cp.ID] = true
	}
	if err := validateStageConfig(cfg, envIDs, simIDs, checkpointIDs); err != nil {
		return err
	}
	if collabMode == CollabModeGroup {
		if group.Size < 2 || len(group.Roles) == 0 {
			return apperr.ErrExperimentGroupInvalid
		}
	}
	return nil
}

// normalizeComponentConfig 统一清理当前组件契约中的标识和引用,保证持久化值与校验值一致。
func normalizeComponentConfig(cfg ComponentConfigRequest) ComponentConfigRequest {
	for idx := range cfg.Envs {
		cfg.Envs[idx].ID = strings.TrimSpace(cfg.Envs[idx].ID)
		for runtimeIndex := range cfg.Envs[idx].Runtimes {
			cfg.Envs[idx].Runtimes[runtimeIndex].InstanceCode = strings.TrimSpace(cfg.Envs[idx].Runtimes[runtimeIndex].InstanceCode)
			cfg.Envs[idx].Runtimes[runtimeIndex].Code = strings.TrimSpace(cfg.Envs[idx].Runtimes[runtimeIndex].Code)
			cfg.Envs[idx].Runtimes[runtimeIndex].ImageVersion = strings.TrimSpace(cfg.Envs[idx].Runtimes[runtimeIndex].ImageVersion)
		}
		cfg.Envs[idx].AccessProfile = contracts.SandboxAccessProfile(strings.TrimSpace(string(cfg.Envs[idx].AccessProfile)))
		for toolIdx := range cfg.Envs[idx].Tools {
			cfg.Envs[idx].Tools[toolIdx].Code = strings.TrimSpace(cfg.Envs[idx].Tools[toolIdx].Code)
			cfg.Envs[idx].Tools[toolIdx].Selection = strings.TrimSpace(cfg.Envs[idx].Tools[toolIdx].Selection)
		}
	}
	for idx := range cfg.Sims {
		cfg.Sims[idx].ID = strings.TrimSpace(cfg.Sims[idx].ID)
		cfg.Sims[idx].PackageCode = strings.TrimSpace(cfg.Sims[idx].PackageCode)
		cfg.Sims[idx].Version = strings.TrimSpace(cfg.Sims[idx].Version)
	}
	for idx := range cfg.Checkpoints {
		cfg.Checkpoints[idx].ID = strings.TrimSpace(cfg.Checkpoints[idx].ID)
		cfg.Checkpoints[idx].ItemCode = strings.TrimSpace(cfg.Checkpoints[idx].ItemCode)
		cfg.Checkpoints[idx].ItemVersion = strings.TrimSpace(cfg.Checkpoints[idx].ItemVersion)
		cfg.Checkpoints[idx].Mode = strings.TrimSpace(cfg.Checkpoints[idx].Mode)
		cfg.Checkpoints[idx].EnvID = strings.TrimSpace(cfg.Checkpoints[idx].EnvID)
		cfg.Checkpoints[idx].SimID = strings.TrimSpace(cfg.Checkpoints[idx].SimID)
	}
	for stageIdx := range cfg.Stages {
		stage := &cfg.Stages[stageIdx]
		stage.Title = strings.TrimSpace(stage.Title)
		for idx := range stage.Components.Envs {
			stage.Components.Envs[idx] = strings.TrimSpace(stage.Components.Envs[idx])
		}
		for idx := range stage.Components.Sims {
			stage.Components.Sims[idx] = strings.TrimSpace(stage.Components.Sims[idx])
		}
		if stage.UnlockCondition != nil {
			stage.UnlockCondition.Type = strings.TrimSpace(stage.UnlockCondition.Type)
			stage.UnlockCondition.CheckpointID = strings.TrimSpace(stage.UnlockCondition.CheckpointID)
		}
		for idx := range stage.ParamBindings {
			binding := &stage.ParamBindings[idx]
			binding.TargetComponent = strings.TrimSpace(binding.TargetComponent)
			binding.TargetParam = strings.TrimSpace(binding.TargetParam)
			binding.SourceType = strings.TrimSpace(binding.SourceType)
			binding.SourceRef = strings.TrimSpace(binding.SourceRef)
			binding.SourcePath = strings.TrimSpace(binding.SourcePath)
		}
	}
	return cfg
}

// validateEnvComponentSandboxContract 在 M7 输入边界落实 M2 沙箱配置合同,避免保存无法启动的实验定义。
func validateEnvComponentSandboxContract(env EnvComponentRequest) error {
	if env.KeepAlive {
		if env.KeepAliveMinutes <= 0 {
			return apperr.ErrExperimentInvalid
		}
	} else if env.KeepAliveMinutes != 0 {
		return apperr.ErrExperimentInvalid
	}
	if env.SnapshotEnabled {
		if env.SnapshotRetentionMinutes <= 0 {
			return apperr.ErrExperimentInvalid
		}
	} else if env.SnapshotRetentionMinutes != 0 {
		return apperr.ErrExperimentInvalid
	}
	return nil
}

// componentConfigRequestFromModel 将持久化快照投影为发布校验所需的声明,不把编译结果重新作为输入。
func componentConfigRequestFromModel(cfg ComponentConfig) ComponentConfigRequest {
	out := ComponentConfigRequest{
		Envs:        make([]EnvComponentRequest, 0, len(cfg.Envs)),
		Sims:        append([]SimComponent(nil), cfg.Sims...),
		Checkpoints: append([]CheckpointComponent(nil), cfg.Checkpoints...),
		Stages:      append([]StageConfig(nil), cfg.Stages...),
	}
	for _, env := range cfg.Envs {
		spec := env.CompositionSnapshot.Spec
		out.Envs = append(out.Envs, EnvComponentRequest{
			ID: env.ID,

			Runtimes:                 append([]contracts.CompositionRuntimeRef(nil), spec.Runtimes...),
			Infra:                    append([]contracts.CompositionComponentRef(nil), spec.Infra...),
			Tools:                    append([]contracts.CompositionComponentRef(nil), spec.Tools...),
			Links:                    append([]contracts.CompositionLink(nil), spec.Links...),
			AccessProfile:            spec.AccessProfile,
			ResourceProfile:          spec.ResourceProfile,
			NetworkProfile:           spec.NetworkProfile,
			InitAssets:               append([]contracts.CompositionInitAsset(nil), spec.InitAssets...),
			InitChainSteps:           append([]contracts.CompositionChainStep(nil), spec.InitChainSteps...),
			InitCodeRef:              env.InitCodeRef,
			InitScriptRef:            env.InitScriptRef,
			KeepAlive:                env.KeepAlive,
			SnapshotEnabled:          env.SnapshotEnabled,
			KeepAliveMinutes:         env.KeepAliveMinutes,
			SnapshotRetentionMinutes: env.SnapshotRetentionMinutes,
		})
	}
	return out
}

// validatePersistedCompositionSnapshot 校验实验持久化的完整快照与 digest 一致。
func validatePersistedCompositionSnapshot(env EnvComponent) error {
	digest, err := contracts.CanonicalSnapshotDigest(env.CompositionSnapshot)
	if err != nil || strings.TrimSpace(env.CompositionSnapshot.Digest) == "" || digest != env.CompositionSnapshot.Digest {
		return apperr.ErrExperimentInvalid
	}
	if env.ID == "" || env.ID != env.CompositionSnapshot.Spec.ID {
		return apperr.ErrExperimentInvalid
	}
	return nil
}

// validateStageConfig 校验阶段编排引用完整性、解锁条件和参数绑定来源。
func validateStageConfig(cfg ComponentConfigRequest, envIDs, simIDs, checkpointIDs map[string]bool) error {
	if len(cfg.Stages) == 0 {
		return nil
	}
	stageIDs := map[int32]bool{}
	stagedEnvs := map[string]bool{}
	stagedSims := map[string]bool{}
	for _, stage := range cfg.Stages {
		if stage.Stage <= 0 || stageIDs[stage.Stage] || strings.TrimSpace(stage.Title) == "" || len(stage.Title) > 128 || (len(stage.Components.Envs) == 0 && len(stage.Components.Sims) == 0) {
			return apperr.ErrExperimentInvalid
		}
		stageIDs[stage.Stage] = true
		for _, envID := range stage.Components.Envs {
			id := strings.TrimSpace(envID)
			if !envIDs[id] || stagedEnvs[id] {
				return apperr.ErrExperimentInvalid
			}
			stagedEnvs[id] = true
		}
		for _, simID := range stage.Components.Sims {
			id := strings.TrimSpace(simID)
			if !simIDs[id] || stagedSims[id] {
				return apperr.ErrExperimentInvalid
			}
			stagedSims[id] = true
		}
		stageSimIDs := make(map[string]bool, len(stage.Components.Sims))
		for _, simID := range stage.Components.Sims {
			stageSimIDs[strings.TrimSpace(simID)] = true
		}
		if err := validateUnlockCondition(stage.UnlockCondition, checkpointIDs); err != nil {
			return err
		}
		for _, binding := range stage.ParamBindings {
			if err := validateParamBinding(binding, stageSimIDs, checkpointIDs); err != nil {
				return err
			}
		}
	}
	if len(stagedEnvs) != len(envIDs) || len(stagedSims) != len(simIDs) {
		return apperr.ErrExperimentInvalid
	}
	return nil
}

// validateUnlockCondition 校验阶段解锁来源。
func validateUnlockCondition(cond *UnlockCondition, checkpointIDs map[string]bool) error {
	if cond == nil {
		return nil
	}
	switch strings.TrimSpace(cond.Type) {
	case "manual":
		return nil
	case "checkpoint":
		if !checkpointIDs[strings.TrimSpace(cond.CheckpointID)] || cond.MinScore < 0 {
			return apperr.ErrExperimentCheckpointInvalid
		}
		return nil
	default:
		return apperr.ErrExperimentInvalid
	}
}

// validateParamBinding 校验参数绑定只写入后续仿真 init_params。
func validateParamBinding(binding ParamBinding, simIDs, checkpointIDs map[string]bool) error {
	if !simIDs[strings.TrimSpace(binding.TargetComponent)] || strings.TrimSpace(binding.TargetParam) == "" {
		return apperr.ErrExperimentInvalid
	}
	switch strings.TrimSpace(binding.SourceType) {
	case "constant":
		return nil
	case "checkpoint":
		if !checkpointIDs[strings.TrimSpace(binding.SourceRef)] {
			return apperr.ErrExperimentCheckpointInvalid
		}
		return nil
	default:
		return apperr.ErrExperimentInvalid
	}
}

// normalizeBindingOutput 校验检查点绑定输出只能以小型 JSON 对象参与后续阶段参数注入。
func normalizeBindingOutput(input map[string]any) (map[string]any, error) {
	if input == nil {
		return map[string]any{}, nil
	}
	raw, err := jsonx.ObjectBytes(input, apperr.ErrExperimentCheckpointInvalid)
	if err != nil {
		return nil, err
	}
	if len(raw) > maxCheckpointBindingOutputBytes {
		return nil, apperr.ErrExperimentCheckpointInvalid
	}
	out, err := jsonx.ObjectMapStrict(raw)
	if err != nil {
		return nil, apperr.ErrExperimentCheckpointInvalid.WithCause(err)
	}
	return out, nil
}

// validatePublishResult 将发布前校验结果转换为是否允许发布。
func validatePublishResult(result ValidationResultDTO) error {
	for _, issue := range result.Issues {
		if issue.Level == ValidationLevelError {
			return apperr.ErrExperimentDependencyInvalid
		}
	}
	return nil
}

// hasExecutableComponent 判断实验发布是否至少编排了一个可执行组件。
func hasExecutableComponent(cfg ComponentConfig) bool {
	return len(cfg.Envs) > 0 || len(cfg.Sims) > 0 || len(cfg.Checkpoints) > 0
}

// validateInstanceStart 校验发起实例的定义状态与小组参数。
func validateInstanceStart(exp Experiment, groupID int64) error {
	if exp.Status != ExperimentStatusPublished {
		return apperr.ErrExperimentStateInvalid
	}
	if exp.CollabMode == CollabModeSolo && groupID != 0 {
		return apperr.ErrExperimentGroupInvalid
	}
	if exp.CollabMode == CollabModeGroup && groupID <= 0 {
		return apperr.ErrExperimentGroupInvalid
	}
	return nil
}

// canAccessInstance 判断当前账号是否可访问单人或小组实例。
func canAccessInstance(accountID int64, item ExperimentInstance, members []GroupMember) bool {
	if item.GroupID == 0 {
		return item.OwnerAccountID == accountID
	}
	for _, member := range members {
		if member.StudentID == accountID {
			return true
		}
	}
	return false
}

// ensureTeacherCanManage 校验教师作者或学校管理员对实验定义的管理边界。
func ensureTeacherCanManage(accountID int64, isSchoolAdmin bool, item Experiment) error {
	if isSchoolAdmin || item.AuthorID == accountID {
		return nil
	}
	return apperr.ErrForbidden
}

// validateInstanceTransition 校验实例状态机的单步操作。
func validateInstanceTransition(current, next int16) error {
	switch next {
	case InstanceStatusPaused:
		if current == InstanceStatusRunning {
			return nil
		}
	case InstanceStatusRunning:
		if current == InstanceStatusPaused || current == InstanceStatusReleased || current == InstanceStatusError {
			return nil
		}
	case InstanceStatusFinished:
		if current == InstanceStatusRunning || current == InstanceStatusPaused || current == InstanceStatusReleased {
			return nil
		}
	case InstanceStatusRecycled:
		if current != InstanceStatusRecycled {
			return nil
		}
	case InstanceStatusError:
		return nil
	case InstanceStatusReleased:
		if current == InstanceStatusRunning || current == InstanceStatusPaused || current == InstanceStatusCreating {
			return nil
		}
	}
	return apperr.ErrExperimentInstanceStateInvalid
}

type instanceFinishAction int

const (
	// instanceFinishPrepare 表示需要首次固化得分并生成 outbox。
	instanceFinishPrepare instanceFinishAction = iota
	// instanceFinishRetryRecycle 表示得分已固化,只需要续跑引擎回收。
	instanceFinishRetryRecycle
	// instanceFinishCompleted 表示实例已经完成全部回收,可幂等返回。
	instanceFinishCompleted
)

// resolveInstanceFinishAction 区分首次完成、回收补偿和已完成幂等返回,避免重复计分。
func resolveInstanceFinishAction(status int16) (instanceFinishAction, error) {
	switch status {
	case InstanceStatusFinished:
		return instanceFinishRetryRecycle, nil
	case InstanceStatusRecycled:
		return instanceFinishCompleted, nil
	default:
		if err := validateInstanceTransition(status, InstanceStatusFinished); err != nil {
			return instanceFinishPrepare, err
		}
		return instanceFinishPrepare, nil
	}
}

// checkpointByID 在组件配置中查找检查点定义。
func checkpointByID(exp Experiment, checkpointID string) (CheckpointComponent, bool) {
	for _, cp := range exp.Components.Checkpoints {
		if cp.ID == strings.TrimSpace(checkpointID) {
			return cp, true
		}
	}
	return CheckpointComponent{}, false
}

// validateManualScore 校验教师批改分处在平台统一百分制范围内。
func validateManualScore(score float64) error {
	if score < 0 || score > 100 {
		return apperr.ErrExperimentScoreInvalid
	}
	return nil
}

// InstanceSourceRef 按全局 source_ref 规范生成实验实例来源引用。
func InstanceSourceRef(id int64, year int) string {
	return fmt.Sprintf("experiment:%04d:instance:%s", year, ids.Format(id))
}

// InstanceScopeRef 为实验实例的每次资源运行生成独立作用域。
// source_ref 在整个实例生命周期内稳定,scope_ref 则随暂停后重建递增,避免 M2/M4
// 资源表的唯一作用域约束阻断恢复,也让每次回收只触及本次实际创建的资源。
func InstanceScopeRef(sourceRef string, generationID int64) string {
	return strings.TrimSpace(sourceRef) + ":scope:" + ids.Format(generationID)
}

// JudgeSubmissionSourceRef 生成一次检查点提交的唯一判题来源。
// submissionID 是检查点当前接受的提交版本，用于拒绝较旧的判题回调。
func JudgeSubmissionSourceRef(instanceSource string, submissionID int64, checkpointID string) string {
	return strings.Replace(strings.TrimSpace(instanceSource), ":instance:", ":judge:", 1) + "-" + ids.Format(submissionID) + "-" + strings.TrimSpace(checkpointID)
}

func instanceIDFromSourceRef(sourceRef string) (int64, bool) {
	parts := strings.Split(sourceRef, ":")
	if len(parts) != 4 || parts[0] != "experiment" || len(parts[1]) != 4 || parts[2] != "instance" {
		return 0, false
	}
	for _, digit := range parts[1] {
		if digit < '0' || digit > '9' {
			return 0, false
		}
	}
	return ids.Parse(parts[3])
}

// validExperimentSourceRef 校验事件来源确属 M7 实例。
func validExperimentSourceRef(sourceRef string) bool {
	_, valid := instanceIDFromSourceRef(sourceRef)
	return valid
}
