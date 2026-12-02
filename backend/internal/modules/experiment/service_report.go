package experiment

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"path"
	"path/filepath"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/storage"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/timex"
	"chaimir/internal/platform/upload"
	"chaimir/pkg/apperr"
	"chaimir/pkg/logging"
)

// GetStudentReport 读取当前学生在实验实例下的报告批改结果。
// 访问边界沿用实例成员校验,输出使用不含对象引用的学生专用投影。
func (s *Service) GetStudentReport(ctx context.Context, instanceID int64) (StudentReportDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return StudentReportDTO{}, err
	}
	var report ExperimentReport
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		inst, err := tx.GetInstance(ctx, id.TenantID, instanceID)
		if err != nil {
			return err
		}
		if err := ensureInstanceAccess(ctx, tx, id.AccountID, inst); err != nil {
			return err
		}
		report, err = tx.GetReportByInstanceStudent(ctx, id.TenantID, instanceID, id.AccountID)
		return err
	}); err != nil {
		return StudentReportDTO{}, err
	}
	return studentReportDTOFromModel(report), nil
}

// SubmitReport 校验并上传实验报告,对象引用只由服务端生成后写入报告记录。
func (s *Service) SubmitReport(ctx context.Context, instanceID int64, req ReportUploadRequest) (ReportDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ReportDTO{}, err
	}
	contentType, err := normalizedReportContentType(req.FileName, req.ContentType, req.Content)
	if err != nil {
		return ReportDTO{}, apperr.ErrExperimentReportInvalid.WithCause(err)
	}
	if err := s.ensureReportUploadAllowed(ctx, id.TenantID, id.AccountID, instanceID); err != nil {
		return ReportDTO{}, err
	}

	uploadID := s.ids.Generate()
	storedFileName := "report-" + ids.Format(uploadID) + strings.ToLower(filepath.Ext(strings.TrimSpace(req.FileName)))
	plan, err := s.files.PlanUpload(ctx, storage.PlanUploadRequest{
		TenantID:          id.TenantID,
		AccountID:         id.AccountID,
		Module:            experimentModuleName,
		ResourceType:      experimentReportResource,
		ResourceID:        ids.Format(instanceID),
		NestedResourceIDs: []string{ids.Format(id.AccountID)},
		FileName:          storedFileName,
		ContentType:       contentType,
		MaxBytes:          s.reportMaxBytes,
		ExpectedBucket:    s.storage.BucketReport(),
		AllowedFileName:   true,
		Content:           req.Content,
		KindValidator:     reportFileKindValid,
		ScanPolicy:        s.reportScanPolicy,
	})
	if err != nil {
		return ReportDTO{}, apperr.ErrExperimentReportInvalid.WithCause(err)
	}
	if err := validateReportObjectRef(s.storage.BucketReport(), id.TenantID, instanceID, id.AccountID, plan.ObjectRef); err != nil {
		return ReportDTO{}, err
	}
	if err := s.storage.Put(ctx, plan.Bucket, plan.Key, bytes.NewReader(req.Content), plan.Size, plan.ContentType); err != nil {
		return ReportDTO{}, apperr.ErrExperimentReportInvalid.WithCause(storage.CompensateUpload(ctx, s.cleanupTimeout, err, false, func(ctx context.Context) error {
			return s.storage.Delete(ctx, plan.Bucket, plan.Key)
		}))
	}

	var report ExperimentReport
	var previousContentRef string
	var profiles map[int64]contracts.AccountInfo
	shouldPublish := false
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		inst, err := tx.GetInstanceForUpdate(ctx, id.TenantID, instanceID)
		if err != nil {
			return err
		}
		if err := ensureInstanceAccess(ctx, tx, id.AccountID, inst); err != nil {
			return err
		}
		if inst.Status == InstanceStatusRecycled || inst.Status == InstanceStatusError || inst.Status == InstanceStatusRecycling {
			return apperr.ErrExperimentInstanceStateInvalid
		}
		previous, previousErr := tx.GetReportByInstanceStudent(ctx, id.TenantID, instanceID, id.AccountID)
		if previousErr == nil {
			previousContentRef = previous.ContentRef
		} else if !errors.Is(previousErr, apperr.ErrExperimentReportNotFound) {
			return previousErr
		}
		report, err = tx.UpsertReport(ctx, ExperimentReport{ID: s.ids.Generate(), TenantID: id.TenantID, InstanceID: instanceID, StudentID: id.AccountID, ContentRef: plan.ObjectRef})
		if err != nil {
			return err
		}
		if inst.Status == InstanceStatusFinished {
			score, err := tx.SumScores(ctx, id.TenantID, instanceID)
			if err != nil {
				return err
			}
			inst, _, err = tx.UpdateInstanceScoreIfChanged(ctx, id.TenantID, instanceID, score)
			if err != nil {
				return err
			}
			if err := s.enqueueExperimentEventOutbox(ctx, tx, inst); err != nil {
				return err
			}
			shouldPublish = true
		}
		profiles, err = s.reportProfiles(ctx, id.TenantID, []ExperimentReport{report})
		if err != nil {
			return err
		}
		if err := s.writeAudit(ctx, id.TenantID, id.AccountID, contracts.RoleNumStudent, "experiment.report.submit", auditTargetReport, report.ID, map[string]any{"instance_id": instanceID}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		err = storage.CompensateUpload(ctx, s.cleanupTimeout, err, errors.Is(err, db.ErrCommitOutcomeUnknown), func(ctx context.Context) error { return s.storage.Delete(ctx, plan.Bucket, plan.Key) })
		return ReportDTO{}, err
	}
	if shouldPublish {
		s.drainExperimentEventOutboxBestEffort(ctx)
	}
	if previousContentRef != "" && previousContentRef != plan.ObjectRef {
		s.deletePreviousReportObject(ctx, id.TenantID, instanceID, id.AccountID, previousContentRef)
	}
	s.publishInstanceChanged(ctx, id.TenantID, instanceID)
	return reportDTOFromModel(report, profiles), nil
}

// ensureReportUploadAllowed 在写对象前复用实例访问规则,阻止越权或终态上传。
func (s *Service) ensureReportUploadAllowed(ctx context.Context, tenantID, accountID, instanceID int64) error {
	return s.store.TenantTx(ctx, tenantID, func(ctx context.Context, tx TxStore) error {
		inst, err := tx.GetInstance(ctx, tenantID, instanceID)
		if err != nil {
			return err
		}
		if err := ensureInstanceAccess(ctx, tx, accountID, inst); err != nil {
			return err
		}
		if inst.Status == InstanceStatusRecycled || inst.Status == InstanceStatusError || inst.Status == InstanceStatusRecycling {
			return apperr.ErrExperimentInstanceStateInvalid
		}
		return nil
	})
}

// normalizedReportContentType 校验声明 MIME 与文件扩展名一致,再以内容签名确认真实类型。
func normalizedReportContentType(fileName, declared string, content []byte) (string, error) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(fileName)))
	var expected string
	switch ext {
	case ".pdf":
		expected = "application/pdf"
	case ".md", ".markdown":
		expected = "text/markdown"
	case ".txt":
		expected = "text/plain"
	default:
		return "", errors.New("实验报告文件类型不受支持")
	}
	declared = strings.TrimSpace(declared)
	if declared != "" {
		mediaType, _, err := mime.ParseMediaType(declared)
		if err != nil {
			return "", fmt.Errorf("实验报告声明类型非法: %w", err)
		}
		declared = mediaType
	}
	if declared != "" && declared != "application/octet-stream" && declared != expected {
		return "", errors.New("实验报告声明类型与扩展名不一致")
	}
	if !reportFileKindValid(fileName, expected, content) {
		return "", errors.New("实验报告内容与文件类型不一致")
	}
	return expected, nil
}

// reportFileKindValid 把通用附件校验收窄为实验报告允许的三类文档。
func reportFileKindValid(fileName, contentType string, content []byte) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(fileName))) {
	case ".pdf", ".md", ".markdown", ".txt":
		return upload.AttachmentKindValid(fileName, contentType, content)
	default:
		return false
	}
}

// deletePreviousReportObject 只删除当前实例和学生受控前缀内的旧报告对象。
func (s *Service) deletePreviousReportObject(ctx context.Context, tenantID, instanceID, studentID int64, raw string) {
	if err := validateReportObjectRef(s.storage.BucketReport(), tenantID, instanceID, studentID, raw); err != nil {
		logging.ErrorContext(ctx, "旧实验报告引用不在受控路径,跳过清理", apperr.AsAppError(err))
		return
	}
	ref, err := storage.ParseObjectRef(raw)
	if err != nil {
		logging.ErrorContext(ctx, "解析旧实验报告引用失败", err)
		return
	}
	if err := storage.CompensateUpload(ctx, s.cleanupTimeout, nil, false, func(ctx context.Context) error {
		return s.storage.Delete(ctx, ref.Bucket, ref.Key)
	}); err != nil {
		logging.ErrorContext(ctx, "清理已替换实验报告失败", err)
	}
}

// reportProfiles 把报告提交者一次批量解析为账号档案,避免逐条调用形成 N+1。
func (s *Service) reportProfiles(ctx context.Context, tenantID int64, reports []ExperimentReport) (map[int64]contracts.AccountInfo, error) {
	seen := make(map[int64]struct{}, len(reports))
	accountIDs := make([]int64, 0, len(reports))
	for _, report := range reports {
		if _, ok := seen[report.StudentID]; ok {
			continue
		}
		seen[report.StudentID] = struct{}{}
		accountIDs = append(accountIDs, report.StudentID)
	}
	if len(accountIDs) == 0 {
		return map[int64]contracts.AccountInfo{}, nil
	}
	accounts, err := s.roles.BatchGetAccounts(ctx, tenantID, accountIDs)
	if err != nil {
		return nil, apperr.ErrExperimentReportInvalid.WithCause(err)
	}
	profiles := make(map[int64]contracts.AccountInfo, len(accounts))
	for _, account := range accounts {
		profiles[account.AccountID] = account
	}
	return profiles, nil
}

// validateReportObjectRef 校验报告对象引用必须绑定租户、实例和学生路径。
func validateReportObjectRef(bucket string, tenantID, instanceID, studentID int64, raw string) error {
	ref, err := storage.ParseObjectRef(strings.TrimSpace(raw))
	if err != nil {
		return apperr.ErrExperimentReportInvalid.WithCause(err)
	}
	if ref.Bucket != bucket {
		return apperr.ErrExperimentReportInvalid
	}
	prefix, err := storage.ObjectKey(tenantID, "experiment", "report", ids.Format(instanceID), ids.Format(studentID))
	if err != nil {
		return apperr.ErrExperimentReportInvalid.WithCause(err)
	}
	clean := path.Clean(ref.Key)
	if clean != ref.Key || !strings.HasPrefix(ref.Key, prefix+"/") {
		return apperr.ErrExperimentReportInvalid
	}
	return nil
}

// ListReports 查询某实验下的报告列表;status 传 0 表示不按批改状态过滤。
func (s *Service) ListReports(ctx context.Context, experimentID int64, status int16, page, size int) ([]ReportDTO, int64, int, int, pagex.Facets, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return nil, 0, 0, 0, nil, err
	}
	page, size = pagex.Normalize(page, size)
	var items []ExperimentReport
	var total int64
	var byStatus []statusCount
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		exp, err := tx.GetExperiment(ctx, id.TenantID, experimentID)
		if err != nil {
			return err
		}
		if err := s.ensureTeacherCanManage(ctx, id.AccountID, exp); err != nil {
			return err
		}
		items, total, err = tx.ListReports(ctx, id.TenantID, experimentID, status, page, size)
		if err != nil {
			return err
		}
		byStatus, err = tx.CountReportsByStatus(ctx, id.TenantID, experimentID)
		return err
	}); err != nil {
		return nil, 0, 0, 0, nil, err
	}
	profiles, err := s.reportProfiles(ctx, id.TenantID, items)
	if err != nil {
		return nil, 0, 0, 0, nil, err
	}
	out := make([]ReportDTO, 0, len(items))
	for _, item := range items {
		out = append(out, reportDTOFromModel(item, profiles))
	}
	return out, total, page, size, statusFacets(byStatus), nil
}

// IssueReportAccess 校验教师管理权限并签发一次性报告文件下载授权。
func (s *Service) IssueReportAccess(ctx context.Context, reportID int64) (ReportAccessDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ReportAccessDTO{}, err
	}
	var report ExperimentReport
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		report, err = tx.GetReport(ctx, id.TenantID, reportID)
		if err != nil {
			return err
		}
		inst, err := tx.GetInstance(ctx, id.TenantID, report.InstanceID)
		if err != nil {
			return err
		}
		exp, err := tx.GetExperiment(ctx, id.TenantID, inst.ExperimentID)
		if err != nil {
			return err
		}
		return s.ensureTeacherCanManage(ctx, id.AccountID, exp)
	}); err != nil {
		return ReportAccessDTO{}, err
	}
	if err := validateReportObjectRef(s.storage.BucketReport(), id.TenantID, report.InstanceID, report.StudentID, report.ContentRef); err != nil {
		return ReportAccessDTO{}, err
	}
	token, grant, err := s.files.IssueDownloadGrant(storage.IssueDownloadGrantRequest{
		TenantID:         id.TenantID,
		ResourceTenantID: id.TenantID,
		AccountID:        id.AccountID,
		ObjectRef:        report.ContentRef,
		Module:           experimentModuleName,
		ResourceType:     experimentReportResource,
		ResourceID:       ids.Format(report.InstanceID),
		Mode:             storage.DownloadModeDownload,
	})
	if err != nil {
		return ReportAccessDTO{}, apperr.ErrExperimentReportInvalid.WithCause(err)
	}
	if err := s.writeAudit(ctx, id.TenantID, id.AccountID, contracts.RoleNumTeacher, "experiment.report.download", auditTargetReport, report.ID, map[string]any{"instance_id": report.InstanceID}); err != nil {
		return ReportAccessDTO{}, err
	}
	return ReportAccessDTO{Token: token, ExpiresAt: timex.RFC3339OrEmpty(grant.ExpiresAt)}, nil
}

// GradeReport 批改实验报告并重算对应实例得分。
func (s *Service) GradeReport(ctx context.Context, reportID int64, req GradeReportRequest) (ReportDTO, error) {
	id, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ReportDTO{}, err
	}
	req.Comment = strings.TrimSpace(req.Comment)
	if req.ManualScore == nil || req.SubmittedAt.IsZero() {
		return ReportDTO{}, apperr.ErrExperimentScoreInvalid
	}
	manualScore := *req.ManualScore
	if err := validateManualScore(manualScore); err != nil {
		return ReportDTO{}, err
	}
	var report ExperimentReport
	var profiles map[int64]contracts.AccountInfo
	shouldPublish := false
	if err := s.store.TenantTx(ctx, id.TenantID, func(ctx context.Context, tx TxStore) error {
		current, err := tx.GetReport(ctx, id.TenantID, reportID)
		if err != nil {
			return err
		}
		inst, err := tx.GetInstanceForUpdate(ctx, id.TenantID, current.InstanceID)
		if err != nil {
			return err
		}
		current, err = tx.GetReport(ctx, id.TenantID, reportID)
		if err != nil {
			return err
		}
		exp, err := tx.GetExperiment(ctx, id.TenantID, inst.ExperimentID)
		if err != nil {
			return err
		}
		if err := s.ensureTeacherCanManage(ctx, id.AccountID, exp); err != nil {
			return err
		}
		if !req.SubmittedAt.Equal(current.SubmittedAt) {
			return apperr.New(apperr.CodeConflict, "报告已重新提交,请刷新并审阅最新报告后再批改")
		}
		report, err = tx.GradeReport(ctx, id.TenantID, reportID, manualScore, req.Comment)
		if err != nil {
			return err
		}
		if inst.Status == InstanceStatusFinished || inst.Status == InstanceStatusRecycled {
			if err := s.syncTerminalCheckpointResults(ctx, tx, inst, exp); err != nil {
				return err
			}
			score, err := tx.SumScores(ctx, id.TenantID, inst.ID)
			if err != nil {
				return err
			}
			var changed bool
			inst, changed, err = tx.UpdateInstanceScoreIfChanged(ctx, id.TenantID, inst.ID, score)
			if err != nil {
				return err
			}
			shouldPublish = changed || current.Status != ReportStatusGraded
			if shouldPublish {
				if err := s.enqueueExperimentEventOutbox(ctx, tx, inst); err != nil {
					return err
				}
			}
		}
		profiles, err = s.reportProfiles(ctx, id.TenantID, []ExperimentReport{report})
		if err != nil {
			return err
		}
		return s.writeAudit(ctx, id.TenantID, id.AccountID, contracts.RoleNumTeacher, "experiment.report.grade", auditTargetReport, report.ID, map[string]any{"manual_score": manualScore})
	}); err != nil {
		return ReportDTO{}, err
	}
	if shouldPublish {
		s.drainExperimentEventOutboxBestEffort(ctx)
	}
	s.publishInstanceChanged(ctx, id.TenantID, report.InstanceID)
	return reportDTOFromModel(report, profiles), nil
}
