// sim row_convert 文件负责 sqlc 行到 M4 领域模型的纯转换。
package sim

import (
	"fmt"

	"chaimir/internal/modules/sim/internal/sqlcgen"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/apperr"
	pkgcrypto "chaimir/pkg/crypto"
	"chaimir/pkg/jsonvalue"
	"github.com/jackc/pgx/v5/pgtype"
)

// packageFromRow 转换平台级仿真包行。
func packageFromRow(row sqlcgen.SimPackage) (Package, error) {
	bundleHash, err := pkgcrypto.SHA256HexFromBytes(row.BundleHash)
	if err != nil {
		return Package{}, apperr.ErrSimPackageDataCorrupt.WithCause(fmt.Errorf("仿真包 %d 的 bundle_hash 数据异常: %w", row.ID, err))
	}
	compute, err := packageCompute(row.AuthorType)
	if err != nil {
		return Package{}, err
	}
	interactionSchema, err := decodeInteractionSchema(row.InteractionSchema)
	if err != nil {
		return Package{}, apperr.ErrSimPackageDataCorrupt.WithCause(fmt.Errorf("仿真包 %d 的 interaction_schema 数据异常: %w", row.ID, err))
	}
	return Package{
		ID:                row.ID,
		Code:              row.Code,
		Version:           row.Version,
		Name:              row.Name,
		Category:          row.Category,
		Compute:           compute,
		ScaleLimit:        scaleLimitFromStorage(row.MaxNodes, row.MaxTick, row.MaxEvents),
		BundleKey:         row.BundleKey,
		BundleHash:        bundleHash,
		Entry:             pgtypex.TextValue(row.Entry),
		BackendAdapter:    pgtypex.TextValue(row.BackendAdapter),
		InteractionSchema: interactionSchema,
		AuthorType:        row.AuthorType,
		AuthorID:          pgtypex.Int8Value(row.AuthorID),
		Status:            row.Status,
		CreatedAt:         timex.FromTimestamptz(row.CreatedAt),
		UpdatedAt:         timex.FromTimestamptz(row.UpdatedAt),
	}, nil
}

// packageFromPreviewRow 转换带审核租约的预览认领行。
func packageFromPreviewRow(row sqlcgen.ClaimSimPackagesForPreviewRow) (Package, error) {
	pkg, err := packageFromRow(sqlcgen.SimPackage{
		ID: row.ID, Code: row.Code, Version: row.Version, Name: row.Name, Category: row.Category,
		MaxNodes: row.MaxNodes, MaxTick: row.MaxTick, MaxEvents: row.MaxEvents, BundleKey: row.BundleKey, BundleHash: row.BundleHash,
		Entry: row.Entry, BackendAdapter: row.BackendAdapter,
		InteractionSchema: row.InteractionSchema, AuthorType: row.AuthorType,
		AuthorID: row.AuthorID, Status: row.Status, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	})
	if err != nil {
		return Package{}, err
	}
	pkg.PreviewReviewID = row.ReviewID
	pkg.PreviewLeaseToken = row.PreviewLeaseToken
	pkg.PreviewAttemptCount = row.PreviewAttemptCount
	return pkg, nil
}

// reviewFromFields 转换审核记录并解析审核报告。
func reviewFromFields(id, packageID, submitterID int64, previewReport []byte, reviewerID pgtype.Int8, result int16, comment pgtype.Text, submittedAt, reviewedAt pgtype.Timestamptz) (Review, error) {
	report, err := reportFromJSON(previewReport)
	if err != nil {
		return Review{}, apperr.ErrSimReviewDataCorrupt.WithCause(fmt.Errorf("审核记录 %d 的预览报告数据异常: %w", id, err))
	}
	return Review{
		ID:            id,
		PackageID:     packageID,
		SubmitterID:   submitterID,
		PreviewReport: report,
		ReviewerID:    pgtypex.Int8Value(reviewerID),
		Result:        result,
		Comment:       pgtypex.TextValue(comment),
		SubmittedAt:   timex.FromTimestamptz(submittedAt),
		ReviewedAt:    timex.FromTimestamptz(reviewedAt),
	}, nil
}

// reviewInfoFromRow 转换带包摘要的审核列表行。
func reviewInfoFromRow(row sqlcgen.ListSimReviewsRow) (ReviewInfo, error) {
	review, err := reviewFromFields(row.ID, row.PackageID, row.SubmitterID, row.PreviewReport, row.ReviewerID, row.Result, row.Comment, row.SubmittedAt, row.ReviewedAt)
	if err != nil {
		return ReviewInfo{}, err
	}
	compute, err := packageCompute(row.AuthorType)
	if err != nil {
		return ReviewInfo{}, err
	}
	return ReviewInfo{Review: review, PackageCode: row.Code, PackageVersion: row.Version, PackageName: row.Name, Category: row.Category, Compute: compute, PackageStatus: row.Status}, nil
}

// sessionFromRow 转换仿真会话行。
func sessionFromRow(row sqlcgen.GetSimSessionRow, sharedAccountIDs []int64) (Session, error) {
	compute, err := packageCompute(row.AuthorType)
	if err != nil {
		return Session{}, err
	}
	params, err := jsonx.ObjectMapStrict(row.InitParams)
	if err != nil {
		return Session{}, apperr.ErrSimSessionDataCorrupt.WithCause(fmt.Errorf("仿真会话 %d 的 init_params 数据异常: %w", row.ID, err))
	}
	return Session{
		ID:               row.ID,
		TenantID:         row.TenantID,
		PackageID:        row.PackageID,
		SourceRef:        row.SourceRef,
		ScopeRef:         row.ScopeRef,
		OwnerAccountID:   row.OwnerAccountID,
		SharedAccountIDs: append([]int64{}, sharedAccountIDs...),
		Seed:             row.Seed,
		InitParams:       params,
		Compute:          compute,
		Status:           row.Status,
	}, nil
}

// sessionWithPackageFromRow 保留回放和隔离执行所需的包信息。
func sessionWithPackageFromRow(row sqlcgen.GetSimSessionWithPackageRow, sharedAccountIDs []int64) (SessionWithPackage, error) {
	session, err := sessionFromRow(sqlcgen.GetSimSessionRow{ID: row.ID, TenantID: row.TenantID, PackageID: row.PackageID, SourceRef: row.SourceRef, ScopeRef: row.ScopeRef, OwnerAccountID: row.OwnerAccountID, Seed: row.Seed, InitParams: row.InitParams, AuthorType: row.AuthorType, Status: row.Status}, sharedAccountIDs)
	if err != nil {
		return SessionWithPackage{}, err
	}
	interactionSchema, err := decodeInteractionSchema(row.InteractionSchema)
	if err != nil {
		return SessionWithPackage{}, apperr.ErrSimPackageDataCorrupt.WithCause(fmt.Errorf("仿真包 %d 的 interaction_schema 数据异常: %w", row.PackageID, err))
	}
	bundleHash, err := pkgcrypto.SHA256HexFromBytes(row.BundleHash)
	if err != nil {
		return SessionWithPackage{}, apperr.ErrSimPackageDataCorrupt.WithCause(fmt.Errorf("仿真包 %d 的 bundle_hash 数据异常: %w", row.PackageID, err))
	}
	return SessionWithPackage{
		Session: session, PackageCode: row.Code, PackageVersion: row.Version,
		PackageName: row.Name, Category: row.Category, ScaleLimit: scaleLimitFromStorage(row.MaxNodes, row.MaxTick, row.MaxEvents),
		BundleKey: row.BundleKey, BundleHash: bundleHash, Entry: pgtypex.TextValue(row.Entry),
		BackendAdapter:    pgtypex.TextValue(row.BackendAdapter),
		InteractionSchema: interactionSchema, PackageStatus: row.PackageStatus,
	}, nil
}

// actionFromRow 转换操作序列行。
func actionFromRow(row sqlcgen.SimActionLog) (Action, error) {
	payload, err := jsonx.ObjectMapStrict(row.Payload)
	if err != nil {
		return Action{}, apperr.ErrSimSessionDataCorrupt.WithCause(fmt.Errorf("仿真会话 %d 的操作记录 %d payload 数据异常: %w", row.SessionID, row.Seq, err))
	}
	return Action{Seq: row.Seq, AtTick: row.AtTick, EventType: row.EventType, Payload: payload}, nil
}

// shareFromRow 转换分享码索引。
func shareFromRow(row sqlcgen.SimShare) Share {
	return Share{TenantID: row.TenantID, SessionID: row.SessionID, Code: row.Code, ExpireAt: timex.FromTimestamptz(row.ExpireAt)}
}

// reportFromJSON 解码审核报告。
func reportFromJSON(raw []byte) (ValidationReport, error) {
	var out ValidationReport
	if len(raw) == 0 {
		return out, nil
	}
	if err := jsonvalue.DecodeKnownFields(raw, &out); err != nil {
		return ValidationReport{}, err
	}
	return out, nil
}

// decodeInteractionSchema 解码交互白名单,并恢复参数索引。
func decodeInteractionSchema(raw []byte) (InteractionSchema, error) {
	if len(raw) == 0 {
		return normalizeInteractionSchema(InteractionSchema{}), nil
	}
	var out InteractionSchema
	if err := jsonvalue.DecodeKnownFields(raw, &out); err != nil {
		return InteractionSchema{}, err
	}
	return normalizeInteractionSchema(out), nil
}

func scaleLimitFromStorage(nodes, maxTick, maxEvents int32) map[string]any {
	return map[string]any{"nodes": nodes, "max_tick": maxTick, "max_events": maxEvents}
}
