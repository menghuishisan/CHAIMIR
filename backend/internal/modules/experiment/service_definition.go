// experiment service_definition 文件实现实验定义、向导草稿和发布前校验。
package experiment

import (
	"chaimir/internal/platform/tenant"
	"context"
	"fmt"
	"log/slog"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pagex"
	"chaimir/pkg/apperr"
	"chaimir/pkg/logging"
)

// ListExperiments 查询当前租户实验定义列表。
func (s *Service) ListExperiments(ctx context.Context, courseID int64, status int16, keyword string, page, size int) ([]ExperimentDTO, int64, int, int, pagex.Facets, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return nil, 0, 0, 0, nil, err
	}
	page, size = pagex.Normalize(page, size)
	keyword = strings.TrimSpace(keyword)
	items := []Experiment{}
	var total int64
	var byStatus []statusCount
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		items, total, err = tx.ListExperiments(ctx, id.TenantID, courseID, status, keyword, page, size)
		if err != nil {
			return err
		}
		byStatus, err = tx.CountExperimentsByStatus(ctx, id.TenantID, courseID, keyword)
		return err
	}); err != nil {
		return nil, 0, 0, 0, nil, err
	}
	out := make([]ExperimentDTO, 0, len(items))
	for _, item := range items {
		out = append(out, experimentDTOFromModel(item))
	}
	return out, total, page, size, statusFacets(byStatus), nil
}

// GetExperimentForTeacher 读取教师可管理的单个实验定义,避免详情页搬运全量列表。
func (s *Service) GetExperimentForTeacher(ctx context.Context, experimentID int64) (ExperimentDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ExperimentDTO{}, err
	}
	if experimentID <= 0 {
		return ExperimentDTO{}, apperr.ErrExperimentNotFound
	}
	var item Experiment
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		item, err = tx.GetExperiment(ctx, id.TenantID, experimentID)
		if err != nil {
			return err
		}
		return s.ensureTeacherCanManage(ctx, id.AccountID, item)
	}); err != nil {
		return ExperimentDTO{}, err
	}
	return experimentDTOFromModel(item), nil
}

// ListPublishedExperiments 查询学生可发现的已发布实验，并返回最小安全投影。
func (s *Service) ListPublishedExperiments(ctx context.Context, courseID int64, keyword string, page, size int) ([]StudentExperimentDTO, int64, int, int, map[string]map[string]int64, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return nil, 0, 0, 0, nil, err
	}
	page, size = pagex.Normalize(page, size)
	keyword = strings.TrimSpace(keyword)
	items := []Experiment{}
	var total int64
	groupByExperiment := map[int64]int64{}
	progress := map[int64]StudentExperimentProgressDTO{}
	var facets map[string]map[string]int64
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		items, total, err = tx.ListExperiments(ctx, id.TenantID, courseID, ExperimentStatusPublished, keyword, page, size)
		if err != nil {
			return err
		}
		experimentIDs := make([]int64, 0, len(items))
		for _, item := range items {
			experimentIDs = append(experimentIDs, item.ID)
		}
		groupByExperiment, err = tx.ListStudentGroupsForExperiments(ctx, id.TenantID, id.AccountID, experimentIDs)
		if err != nil {
			return err
		}
		// 本人进度与列表同页一次聚合,不让卡片逐个取实例
		progress, err = tx.ListStudentLatestInstancesForExperiments(ctx, id.TenantID, id.AccountID, experimentIDs)
		if err != nil {
			return err
		}
		facets, err = tx.CountPublishedExperimentsByShape(ctx, id.TenantID, courseID)
		return err
	}); err != nil {
		return nil, 0, 0, 0, nil, err
	}
	out := make([]StudentExperimentDTO, 0, len(items))
	faces, err := s.studentCheckpointFaces(ctx, id.TenantID, items)
	if err != nil {
		return nil, 0, 0, 0, nil, err
	}
	for _, item := range items {
		dto := studentExperimentDTOFromModel(item, groupByExperiment[item.ID])
		if err := attachStudentCheckpointFaces(&dto, item, faces); err != nil {
			return nil, 0, 0, 0, nil, apperr.ErrExperimentInvalid.WithCause(err)
		}
		out = append(out, dto)
	}
	return applyStudentProgress(out, progress), total, page, size, facets, nil
}

// GetPublishedExperimentForStudent 读取单个已发布实验的学生投影。
// 与 ListPublishedExperiments 共用同一门槛(已发布)与同一投影函数,只是单条形态:
// 学生实验详情页需支持深链与刷新,且沉浸式工作台退出后回落到该页,不能依赖列表态。
func (s *Service) GetPublishedExperimentForStudent(ctx context.Context, experimentID int64) (StudentExperimentDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return StudentExperimentDTO{}, err
	}
	var item Experiment
	var groupID int64
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		item, err = tx.GetExperiment(ctx, id.TenantID, experimentID)
		if err != nil {
			return err
		}
		if item.Status != ExperimentStatusPublished {
			return apperr.ErrExperimentNotFound
		}
		groups, err := tx.ListStudentGroupsForExperiments(ctx, id.TenantID, id.AccountID, []int64{experimentID})
		if err != nil {
			return err
		}
		groupID = groups[experimentID]
		return nil
	}); err != nil {
		return StudentExperimentDTO{}, err
	}
	faces, err := s.studentCheckpointFaces(ctx, id.TenantID, []Experiment{item})
	if err != nil {
		return StudentExperimentDTO{}, err
	}
	dto := studentExperimentDTOFromModel(item, groupID)
	if err := attachStudentCheckpointFaces(&dto, item, faces); err != nil {
		return StudentExperimentDTO{}, apperr.ErrExperimentInvalid.WithCause(err)
	}
	return dto, nil
}

// studentCheckpointFaces 批量读取学生可见题面,并按稳定题目版本引用去重。
func (s *Service) studentCheckpointFaces(ctx context.Context, tenantID int64, items []Experiment) (map[string]contracts.ContentItemSnapshot, error) {
	refs := make([]contracts.ContentItemRef, 0)
	seen := map[string]struct{}{}
	for _, item := range items {
		for _, checkpoint := range item.Components.Checkpoints {
			key := checkpoint.ItemCode + "\x00" + checkpoint.ItemVersion
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			refs = append(refs, contracts.ContentItemRef{ItemCode: checkpoint.ItemCode, ItemVersion: checkpoint.ItemVersion})
		}
	}
	out := make(map[string]contracts.ContentItemSnapshot, len(refs))
	for start := 0; start < len(refs); start += 100 {
		end := min(start+100, len(refs))
		batch, err := s.content.BatchGetContentFace(ctx, tenantID, refs[start:end])
		if err != nil {
			return nil, apperr.ErrExperimentInvalid.WithCause(err)
		}
		for _, face := range batch {
			out[face.ItemCode+"\x00"+face.ItemVersion] = face
		}
	}
	return out, nil
}

// CreateExperiment 创建服务端持久化的实验编排向导草稿。
func (s *Service) CreateExperiment(ctx context.Context, req ExperimentRequest) (ExperimentDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ExperimentDTO{}, err
	}
	req, err = validateExperimentRequest(req, isValidJudgeSandboxMode)
	if err != nil {
		return ExperimentDTO{}, err
	}
	compiledComponents, err := s.compileEnvironmentComponents(ctx, id.TenantID, req.Components)
	if err != nil {
		return ExperimentDTO{}, err
	}
	item := Experiment{ID: s.ids.Generate(), TenantID: id.TenantID, CourseID: req.CourseID.Int64(), AuthorID: id.AccountID, TemplateRef: req.TemplateRef, TemplateVersion: req.TemplateVersion, Name: req.Name, Description: req.Description, Components: compiledComponents, CollabMode: req.CollabMode, GroupConfig: req.GroupConfig, RequireReport: req.RequireReport, WizardStep: req.WizardStep}
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		item, err = tx.CreateExperiment(ctx, item)
		if err != nil {
			return err
		}
		if err := s.enqueueExperimentSourceEvent(ctx, tx, item); err != nil {
			return err
		}
		return s.writeAudit(ctx, id.TenantID, id.AccountID, contracts.RoleNumTeacher, "experiment.create", auditTargetExperiment, item.ID, map[string]any{"course_id": item.CourseID})
	}); err != nil {
		return ExperimentDTO{}, err
	}
	return experimentDTOFromModel(item), nil
}

// UpdateExperiment 保存实验向导草稿当前步骤和组件编排。
func (s *Service) UpdateExperiment(ctx context.Context, experimentID int64, req ExperimentRequest) (ExperimentDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ExperimentDTO{}, err
	}
	req, err = validateExperimentRequest(req, isValidJudgeSandboxMode)
	if err != nil {
		return ExperimentDTO{}, err
	}
	var current Experiment
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		current, err = tx.GetExperiment(ctx, id.TenantID, experimentID)
		if err != nil {
			return err
		}
		if err := s.ensureTeacherCanManage(ctx, id.AccountID, current); err != nil {
			return err
		}
		if current.Status != ExperimentStatusDraft {
			return apperr.ErrExperimentStateInvalid
		}
		return nil
	}); err != nil {
		return ExperimentDTO{}, err
	}
	compiledComponents, err := s.compileEnvironmentComponents(ctx, id.TenantID, req.Components)
	if err != nil {
		return ExperimentDTO{}, err
	}
	current.CourseID = req.CourseID.Int64()
	current.TemplateRef = req.TemplateRef
	current.TemplateVersion = req.TemplateVersion
	current.Name = req.Name
	current.Description = req.Description
	current.Components = compiledComponents
	current.CollabMode = req.CollabMode
	current.GroupConfig = req.GroupConfig
	current.RequireReport = req.RequireReport
	current.WizardStep = req.WizardStep
	var item Experiment
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		if err := s.ensureTeacherCanManage(ctx, id.AccountID, current); err != nil {
			return err
		}
		// 编译期间可能首次发布；UPDATE 只写仍处于草稿态的定义。
		var err error
		item, err = tx.UpdateExperiment(ctx, current)
		if err != nil {
			return err
		}
		if err := s.enqueueExperimentSourceEvent(ctx, tx, item); err != nil {
			return err
		}
		return s.writeAudit(ctx, id.TenantID, id.AccountID, contracts.RoleNumTeacher, "experiment.update", auditTargetExperiment, item.ID, map[string]any{"wizard_step": item.WizardStep})
	}); err != nil {
		return ExperimentDTO{}, err
	}
	return experimentDTOFromModel(item), nil
}

// ValidateExperiment 执行发布前校验并返回所有阻断和提醒问题。
func (s *Service) ValidateExperiment(ctx context.Context, experimentID int64) (ValidationResultDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ValidationResultDTO{}, err
	}
	var item Experiment
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		item, err = tx.GetExperiment(ctx, id.TenantID, experimentID)
		return err
	}); err != nil {
		return ValidationResultDTO{}, err
	}
	if err := s.ensureTeacherCanManage(ctx, id.AccountID, item); err != nil {
		return ValidationResultDTO{}, err
	}
	return s.validateExperimentComponents(ctx, item), nil
}

// PublishExperiment 发布实验定义,并登记其 M5 模板和检查点引用。
func (s *Service) PublishExperiment(ctx context.Context, experimentID int64) (ExperimentDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ExperimentDTO{}, err
	}
	var item Experiment
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		current, err := tx.GetExperiment(ctx, id.TenantID, experimentID)
		if err != nil {
			return err
		}
		if err := s.ensureTeacherCanManage(ctx, id.AccountID, current); err != nil {
			return err
		}
		if current.Status != ExperimentStatusDraft && current.Status != ExperimentStatusUnpublished {
			return apperr.ErrExperimentStateInvalid
		}
		item = current
		return nil
	}); err != nil {
		return ExperimentDTO{}, err
	}
	result := s.validateExperimentComponents(ctx, item)
	if err := validatePublishResult(result); err != nil {
		return ExperimentDTO{}, err
	}
	digests := make([]string, 0, len(item.Components.Envs))
	if len(item.Components.Envs) > 0 {
		if s.sandbox == nil {
			return ExperimentDTO{}, apperr.ErrExperimentSandboxUnavailable
		}
		for _, env := range item.Components.Envs {
			digests = append(digests, env.CompositionSnapshot.Digest)
		}
		if err := s.sandbox.PrepareCompositions(ctx, digests); err != nil {
			return ExperimentDTO{}, apperr.ErrExperimentSandboxUnavailable.WithCause(err)
		}
	}
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		if len(digests) > 0 {
			if err := s.sandbox.ValidateCompositionPublication(ctx, id.TenantID, digests); err != nil {
				return apperr.ErrExperimentSandboxUnavailable.WithCause(err)
			}
		}
		item, err = tx.PublishExperimentIfUnchanged(ctx, id.TenantID, experimentID, item.UpdatedAt)
		if err != nil {
			return err
		}
		if err := s.refreshContentUsageRefs(ctx, item); err != nil {
			return err
		}
		if err := s.enqueueExperimentSourceEvent(ctx, tx, item); err != nil {
			return err
		}
		return s.writeAudit(ctx, id.TenantID, id.AccountID, contracts.RoleNumTeacher, "experiment.publish", auditTargetExperiment, item.ID, map[string]any{"course_id": item.CourseID})
	}); err != nil {
		return ExperimentDTO{}, err
	}
	return experimentDTOFromModel(item), nil
}

// UnpublishExperiment 下架实验定义,不影响已创建实例和结果。
func (s *Service) UnpublishExperiment(ctx context.Context, experimentID int64) (ExperimentDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ExperimentDTO{}, err
	}
	var item Experiment
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		current, err := tx.GetExperiment(ctx, id.TenantID, experimentID)
		if err != nil {
			return err
		}
		if err := s.ensureTeacherCanManage(ctx, id.AccountID, current); err != nil {
			return err
		}
		if current.Status != ExperimentStatusPublished {
			return apperr.ErrExperimentStateInvalid
		}
		item, err = tx.UnpublishExperiment(ctx, id.TenantID, experimentID)
		if err != nil {
			return err
		}
		if err := s.enqueueExperimentSourceEvent(ctx, tx, item); err != nil {
			return err
		}
		return s.writeAudit(ctx, id.TenantID, id.AccountID, contracts.RoleNumTeacher, "experiment.unpublish", auditTargetExperiment, item.ID, nil)
	}); err != nil {
		return ExperimentDTO{}, err
	}
	return experimentDTOFromModel(item), nil
}

// validateExperimentComponents 校验模板、检查点内容和分值结构。
func (s *Service) validateExperimentComponents(ctx context.Context, item Experiment) ValidationResultDTO {
	result := ValidationResultDTO{OK: true, Issues: []ValidationIssueDTO{}}
	add := func(level, message string) {
		result.Issues = append(result.Issues, ValidationIssueDTO{Level: level, Message: message})
		if level == ValidationLevelError {
			result.OK = false
		}
	}
	// 草稿允许先保存空编排,但发布必须至少包含一个可执行组件。
	if !hasExecutableComponent(item.Components) {
		add(ValidationLevelError, "实验至少需要配置一个环境、仿真或检查点")
	}
	if err := validateComponentConfig(componentConfigRequestFromModel(item.Components), item.CollabMode, item.GroupConfig, isValidJudgeSandboxMode); err != nil {
		add(ValidationLevelError, "实验组件配置不完整")
	}
	for _, env := range item.Components.Envs {
		if err := validatePersistedCompositionSnapshot(env); err != nil {
			add(ValidationLevelError, fmt.Sprintf("环境 %s 的组合快照无效", env.ID))
		}
	}
	if s.sandbox == nil && len(item.Components.Envs) > 0 {
		add(ValidationLevelError, "实验环境服务暂时不可用")
	}
	if s.sandbox != nil {
		for _, env := range item.Components.Envs {
			req := contracts.SandboxCreateRequest{
				TenantID:                 item.TenantID,
				CompositionSnapshot:      env.CompositionSnapshot,
				InitCodeRef:              env.InitCodeRef,
				InitScriptRef:            env.InitScriptRef,
				OwnerAccountID:           item.AuthorID,
				SourceRef:                fmt.Sprintf("experiment:%d:definition:%s", item.CreatedAt.Year(), ids.Format(item.ID)),
				ScopeRef:                 fmt.Sprintf("experiment:%d:definition:%s", item.CreatedAt.Year(), ids.Format(item.ID)),
				KeepAlive:                env.KeepAlive,
				SnapshotEnabled:          env.SnapshotEnabled,
				KeepAliveMinutes:         env.KeepAliveMinutes,
				SnapshotRetentionMinutes: env.SnapshotRetentionMinutes,
			}
			if err := s.sandbox.ValidateSandboxTemplate(ctx, req); err != nil {
				add(ValidationLevelError, fmt.Sprintf("环境 %s 当前不可调度", env.ID))
			}
		}
	}
	if s.sim == nil && len(item.Components.Sims) > 0 {
		add(ValidationLevelError, "仿真服务暂时不可用")
	}
	if s.sim != nil {
		for _, sim := range item.Components.Sims {
			if err := s.sim.ValidatePackage(ctx, item.TenantID, sim.PackageCode, sim.Version); err != nil {
				logging.ErrorContext(ctx, "experiment simulation validation failed", apperr.AsAppError(err), slog.Int64("experiment_id", item.ID), slog.String("component_id", sim.ID))
				add(ValidationLevelError, fmt.Sprintf("仿真 %s 引用的场景版本暂时无法运行", sim.ID))
			}
		}
	}
	if s.judge == nil && len(item.Components.Checkpoints) > 0 {
		add(ValidationLevelError, "检查点判分服务暂时不可用")
	}
	if item.TemplateRef != "" {
		if _, err := s.content.GetContentFace(ctx, item.TenantID, contracts.ContentItemRef{ItemCode: item.TemplateRef, ItemVersion: item.TemplateVersion}); err != nil {
			add(ValidationLevelError, "实验模板版本暂时无法引用")
		}
	}
	var total float64
	for _, cp := range item.Components.Checkpoints {
		total += cp.Score
		if _, err := s.content.GetContentFace(ctx, item.TenantID, contracts.ContentItemRef{ItemCode: cp.ItemCode, ItemVersion: cp.ItemVersion}); err != nil {
			add(ValidationLevelError, fmt.Sprintf("检查点 %s 引用的题目版本暂时无法使用", cp.ID))
			continue
		}
		if s.judge != nil {
			if _, err := s.judge.GetJudgeInputRequirements(ctx, item.TenantID, cp.ItemCode, cp.ItemVersion, contracts.JudgeInputContext{SandboxMode: sandboxModeForCheckpoint(cp), AccessProfile: contracts.SandboxAccessExperiment}); err != nil {
				logging.ErrorContext(ctx, "experiment checkpoint validation failed", apperr.AsAppError(err), slog.Int64("experiment_id", item.ID), slog.String("checkpoint_id", cp.ID))
				add(ValidationLevelError, fmt.Sprintf("检查点 %s 的判分配置暂时无法使用", cp.ID))
			}
		}
	}
	if len(item.Components.Checkpoints) > 0 && (total < 99.99 || total > 100.01) {
		add(ValidationLevelWarning, fmt.Sprintf("检查点分值合计 %.2f,非 100", total))
	}
	return result
}

// refreshContentUsageRefs 在发布时登记 M5 内容引用,用于删除保护和复用统计。
func (s *Service) refreshContentUsageRefs(ctx context.Context, item Experiment) error {
	refs := make([]contracts.ContentItemRef, 0, 1+len(item.Components.Checkpoints))
	if item.TemplateRef != "" {
		refs = append(refs, contracts.ContentItemRef{ItemCode: item.TemplateRef, ItemVersion: item.TemplateVersion})
	}
	for _, cp := range item.Components.Checkpoints {
		refs = append(refs, contracts.ContentItemRef{ItemCode: cp.ItemCode, ItemVersion: cp.ItemVersion})
	}
	sourceRef := fmt.Sprintf("experiment:%d:definition:%s", item.CreatedAt.Year(), ids.Format(item.ID))
	if err := s.content.ReplaceUsageRefs(ctx, item.TenantID, "experiment.definition", sourceRef, refs); err != nil {
		return apperr.ErrExperimentContentUsageFailed.WithCause(err)
	}
	return nil
}
