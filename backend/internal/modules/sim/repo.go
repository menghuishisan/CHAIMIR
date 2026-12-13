// sim repo 文件定义 M4 持久化接口和数据库事务边界,是 service 访问数据库的唯一入口。
package sim

import (
	"context"
	"fmt"
	"time"

	"chaimir/internal/modules/sim/internal/sqlcgen"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/apperr"
	pkgcrypto "chaimir/pkg/crypto"

	"github.com/jackc/pgx/v5"
)

// Store 定义 service 所需的 sim 持久化能力,不暴露 sqlc 行类型。
type Store interface {
	AuthorizationTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error, notify func(context.Context) error) error
	PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error
	PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error
	TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
}

// TxStore 定义单个事务内可调用的 sim 数据访问能力。
type TxStore interface {
	GetPackageByCodeVersion(ctx context.Context, code, version string) (Package, error)
	GetPackageByID(ctx context.Context, id int64) (Package, error)
	GetPackageForUpdate(ctx context.Context, id int64) (Package, error)
	ListPackages(ctx context.Context, status int16, category, keyword string, authorID int64, limit, offset int32) ([]Package, int64, error)
	CountPackagesByCategory(ctx context.Context, status int16, keyword string, authorID int64) (map[string]int64, error)
	CountPackagesByStatus(ctx context.Context, category, keyword string, authorID int64) (map[int16]int64, error)
	ListPackageVersions(ctx context.Context, code string) ([]Package, error)
	CreatePackage(ctx context.Context, pkg Package) (Package, error)
	UpsertBuiltinPackage(ctx context.Context, pkg Package) (Package, error)
	ArchiveRetiredBuiltinPackages(ctx context.Context, liveKeys []string) ([]Package, error)
	UpdatePackageDraft(ctx context.Context, pkg Package) (Package, error)
	UpdatePackageStatus(ctx context.Context, id int64, status int16) (Package, error)
	CreateReview(ctx context.Context, id, packageID, submitterID int64, report ValidationReport) (Review, error)
	GetReview(ctx context.Context, id int64) (Review, error)
	GetLatestReviewForPackage(ctx context.Context, packageID int64) (Review, error)
	ListReviews(ctx context.Context, result int16, limit, offset int32) ([]ReviewInfo, int64, error)
	LatestRejections(ctx context.Context, packageIDs []int64) (map[int64]string, error)
	CountReviewsByResult(ctx context.Context) (map[int16]int64, error)
	MergeValidationReport(ctx context.Context, reviewID, packageID int64, leaseToken string, report ValidationReport) (Review, error)
	ReleasePreviewLease(ctx context.Context, reviewID, packageID int64, leaseToken string) (int64, error)
	RenewPreviewLease(ctx context.Context, reviewID, packageID int64, leaseToken string, leaseUntil time.Time) (bool, error)
	ExhaustPreviewAttempts(ctx context.Context, limit, maxAttempts int32, staleBefore time.Time, report ValidationReport) error
	ClaimPackagesForPreview(ctx context.Context, limit, maxAttempts int32, staleBefore, leaseUntil time.Time, leaseToken string) ([]Package, error)
	CompleteReview(ctx context.Context, id int64, result int16, reviewerID int64, comment string) (Review, error)
	CreateSession(ctx context.Context, session Session) (Session, error)
	GetSession(ctx context.Context, tenantID, sessionID int64) (Session, error)
	GetSessionWithPackage(ctx context.Context, tenantID, sessionID int64) (SessionWithPackage, error)
	CountActiveIsolatedSessions(ctx context.Context, tenantID int64) (int64, error)
	LockIsolatedSessionCreation(ctx context.Context, tenantID int64) error
	ArchiveSession(ctx context.Context, tenantID, sessionID int64) (Session, error)
	ReplaceSessionAuthorizedAccounts(ctx context.Context, tenantID, sessionID int64, accountIDs []int64) error
	RevokeSessionSharedAccount(ctx context.Context, tenantID, accountID int64, sourceRefs []string) ([]int64, error)
	ArchiveSessionsByScopeRef(ctx context.Context, tenantID int64, scopeRef, sourceRef string) ([]Session, error)
	GetLastAction(ctx context.Context, tenantID, sessionID int64) (Action, error)
	LockSessionActions(ctx context.Context, tenantID, sessionID int64) error
	GetActionBySeq(ctx context.Context, tenantID, sessionID int64, seq int32) (Action, error)
	CreateAction(ctx context.Context, tenantID, sessionID int64, action Action) (Action, error)
	ListActions(ctx context.Context, tenantID, sessionID int64) ([]Action, error)
	CreateShare(ctx context.Context, share Share) (Share, error)
	GetShareByCode(ctx context.Context, code string) (Share, error)
}

type store struct {
	database *db.DB
}

type txStore struct {
	q *sqlcgen.Queries
}

// NewStore 创建 sim 模块持久化入口,仅装配层应调用。
func NewStore(database *db.DB) Store {
	return &store{database: database}
}

// PlatformTx 以 M4 维护角色操作仿真包和审核记录，并允许同事务追加平台审计。
func (s *store) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return apperr.ErrInternal.WithCause(fmt.Errorf("sim store 未初始化"))
	}
	return s.database.WithPlatformTx(ctx, "sim", func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

// PrivilegedTx 仅用于公开分享码预认证定位这类无租户上下文的 M4 自有表读取。
func (s *store) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return apperr.ErrInternal.WithCause(fmt.Errorf("sim store 未初始化"))
	}
	return s.database.WithPrivilegedModuleTx(ctx, "sim", func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

// TenantTx 在注入 RLS 租户变量后访问租户内会话、操作、检查点和分享表。
func (s *store) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return apperr.ErrInternal.WithCause(fmt.Errorf("sim store 未初始化"))
	}
	return s.database.WithTenantTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

func (s *store) JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	joined, err := s.database.WithTenantTxIfPresent(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
	if err == nil && !joined {
		return fmt.Errorf("仿真会话绑定缺少同租户事务")
	}
	return err
}

// AuthorizationTx 只为共享授权写入借用调用方事务，撤权广播延后到持有者成功提交。
func (s *store) AuthorizationTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error, notify func(context.Context) error) error {
	if s == nil || s.database == nil {
		return apperr.ErrInternal.WithCause(fmt.Errorf("sim store 未初始化"))
	}
	return s.database.WithTenantMutationTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	}, notify)
}

// GetPackageByCodeVersion 按 code/version 查询包。
func (s *txStore) GetPackageByCodeVersion(ctx context.Context, code, version string) (Package, error) {
	row, err := s.q.GetSimPackageByCodeVersion(ctx, sqlcgen.GetSimPackageByCodeVersionParams{Code: code, Version: version})
	if err != nil {
		return Package{}, err
	}
	return packageFromRow(row)
}

// GetPackageByID 按 ID 查询包。
func (s *txStore) GetPackageByID(ctx context.Context, id int64) (Package, error) {
	row, err := s.q.GetSimPackageByID(ctx, id)
	if err != nil {
		return Package{}, err
	}
	return packageFromRow(row)
}

// GetPackageForUpdate 读取并锁定当前包，生命周期校验与对象替换使用同一版本。
func (s *txStore) GetPackageForUpdate(ctx context.Context, id int64) (Package, error) {
	row, err := s.q.GetSimPackageForUpdate(ctx, id)
	if err != nil {
		return Package{}, err
	}
	return packageFromRow(row)
}

// ListPackages 查询包分页;authorID > 0 时只返回该教师作者的包。
func (s *txStore) ListPackages(ctx context.Context, status int16, category, keyword string, authorID int64, limit, offset int32) ([]Package, int64, error) {
	params := sqlcgen.ListSimPackagesParams{Column1: status, Column2: category, Column3: keyword, Limit: limit, Offset: offset, Column6: authorID}
	rows, err := s.q.ListSimPackages(ctx, params)
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountSimPackages(ctx, sqlcgen.CountSimPackagesParams{Column1: status, Column2: category, Column3: keyword, Column4: authorID})
	if err != nil {
		return nil, 0, err
	}
	items, err := packagesFromRows(rows)
	return items, total, err
}

// CountPackagesByCategory 按分类统计仿真包:套用状态、关键词与作者范围,不套用分类筛选。
func (s *txStore) CountPackagesByCategory(ctx context.Context, status int16, keyword string, authorID int64) (map[string]int64, error) {
	rows, err := s.q.CountSimPackagesByCategory(ctx, sqlcgen.CountSimPackagesByCategoryParams{Status: status, Keyword: keyword, AuthorID: authorID})
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, row := range rows {
		out[row.Category] = row.Count
	}
	return out, nil
}

// ListPackageVersions 查询同 code 下所有版本。
func (s *txStore) ListPackageVersions(ctx context.Context, code string) ([]Package, error) {
	rows, err := s.q.ListSimPackageVersions(ctx, code)
	if err != nil {
		return nil, err
	}
	return packagesFromRows(rows)
}

// CreatePackage 新建仿真包版本。
func (s *txStore) CreatePackage(ctx context.Context, pkg Package) (Package, error) {
	bundleHash, err := pkgcrypto.DecodeSHA256Hex(pkg.BundleHash)
	if err != nil {
		return Package{}, apperr.ErrSimPackageInvalid.WithCause(err)
	}
	maxNodes, maxTick, maxEvents, err := scaleLimitStorage(pkg.ScaleLimit)
	if err != nil {
		return Package{}, err
	}
	interactionSchema, err := jsonx.AnyBytes(pkg.InteractionSchema, apperr.ErrSimPackageInvalid)
	if err != nil {
		return Package{}, err
	}
	row, err := s.q.CreateSimPackage(ctx, sqlcgen.CreateSimPackageParams{ID: pkg.ID, Code: pkg.Code, Version: pkg.Version, Name: pkg.Name, Category: pkg.Category, MaxNodes: maxNodes, MaxTick: maxTick, MaxEvents: maxEvents, BundleKey: pkg.BundleKey, BundleHash: bundleHash, Entry: pgtypex.Text(pkg.Entry), BackendAdapter: pgtypex.Text(pkg.BackendAdapter), InteractionSchema: interactionSchema, AuthorType: pkg.AuthorType, AuthorID: pgtypex.Int8(pkg.AuthorID), Status: pkg.Status})
	if err != nil {
		return Package{}, err
	}
	return packageFromRow(row)
}

// UpsertBuiltinPackage 幂等写入平台内置仿真包。
// 内置包由平台标准库随版本交付,不经审核流程,故 author_type/status 由 SQL 固定,
// 调用方只提供协议字段;重复部署按 (code, version) 覆盖,不新建行。
func (s *txStore) UpsertBuiltinPackage(ctx context.Context, pkg Package) (Package, error) {
	bundleHash, err := pkgcrypto.DecodeSHA256Hex(pkg.BundleHash)
	if err != nil {
		return Package{}, apperr.ErrSimPackageInvalid.WithCause(err)
	}
	maxNodes, maxTick, maxEvents, err := scaleLimitStorage(pkg.ScaleLimit)
	if err != nil {
		return Package{}, err
	}
	interactionSchema, err := jsonx.AnyBytes(pkg.InteractionSchema, apperr.ErrSimPackageInvalid)
	if err != nil {
		return Package{}, err
	}
	row, err := s.q.UpsertBuiltinSimPackage(ctx, sqlcgen.UpsertBuiltinSimPackageParams{ID: pkg.ID, Code: pkg.Code, Version: pkg.Version, Name: pkg.Name, Category: pkg.Category, MaxNodes: maxNodes, MaxTick: maxTick, MaxEvents: maxEvents, BundleKey: pkg.BundleKey, BundleHash: bundleHash, InteractionSchema: interactionSchema})
	if err != nil {
		return Package{}, err
	}
	return packageFromRow(row)
}

// ArchiveRetiredBuiltinPackages 下架已不在标准库中的内置包,liveKeys 为 "code@version" 列表。
func (s *txStore) ArchiveRetiredBuiltinPackages(ctx context.Context, liveKeys []string) ([]Package, error) {
	rows, err := s.q.ArchiveRetiredBuiltinSimPackages(ctx, liveKeys)
	if err != nil {
		return nil, err
	}
	out := make([]Package, 0, len(rows))
	for _, row := range rows {
		pkg, err := packageFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, pkg)
	}
	return out, nil
}

// UpdatePackageDraft 更新草稿或退回包。
// 不更新 compute/backend_adapter/author_type:它们按作者类型派生,更新包不改变作者。
func (s *txStore) UpdatePackageDraft(ctx context.Context, pkg Package) (Package, error) {
	bundleHash, err := pkgcrypto.DecodeSHA256Hex(pkg.BundleHash)
	if err != nil {
		return Package{}, apperr.ErrSimPackageInvalid.WithCause(err)
	}
	maxNodes, maxTick, maxEvents, err := scaleLimitStorage(pkg.ScaleLimit)
	if err != nil {
		return Package{}, err
	}
	interactionSchema, err := jsonx.AnyBytes(pkg.InteractionSchema, apperr.ErrSimPackageInvalid)
	if err != nil {
		return Package{}, err
	}
	row, err := s.q.UpdateSimPackageDraft(ctx, sqlcgen.UpdateSimPackageDraftParams{ID: pkg.ID, Name: pkg.Name, Category: pkg.Category, MaxNodes: maxNodes, MaxTick: maxTick, MaxEvents: maxEvents, BundleKey: pkg.BundleKey, BundleHash: bundleHash, Entry: pgtypex.Text(pkg.Entry), InteractionSchema: interactionSchema, Status: pkg.Status})
	if err != nil {
		return Package{}, err
	}
	return packageFromRow(row)
}

// UpdatePackageStatus 更新包生命周期状态。
func (s *txStore) UpdatePackageStatus(ctx context.Context, id int64, status int16) (Package, error) {
	row, err := s.q.UpdateSimPackageStatus(ctx, sqlcgen.UpdateSimPackageStatusParams{ID: id, Status: status})
	if err != nil {
		return Package{}, err
	}
	return packageFromRow(row)
}

// CreateReview 创建待审记录。
func (s *txStore) CreateReview(ctx context.Context, id, packageID, submitterID int64, report ValidationReport) (Review, error) {
	raw, err := jsonx.AnyBytes(report, apperr.ErrSimPackageValidationFailed)
	if err != nil {
		return Review{}, err
	}
	row, err := s.q.CreateSimPackageReview(ctx, sqlcgen.CreateSimPackageReviewParams{ID: id, PackageID: packageID, SubmitterID: submitterID, PreviewReport: raw})
	if err != nil {
		return Review{}, err
	}
	return reviewFromFields(row.ID, row.PackageID, row.SubmitterID, row.PreviewReport, row.ReviewerID, row.Result, row.Comment, row.SubmittedAt, row.ReviewedAt)
}

// GetReview 按 ID 查询审核记录。
func (s *txStore) GetReview(ctx context.Context, id int64) (Review, error) {
	row, err := s.q.GetSimReviewByID(ctx, id)
	if err != nil {
		return Review{}, err
	}
	return reviewFromFields(row.ID, row.PackageID, row.SubmitterID, row.PreviewReport, row.ReviewerID, row.Result, row.Comment, row.SubmittedAt, row.ReviewedAt)
}

// GetLatestReviewForPackage 查询包的最新审核记录。
func (s *txStore) GetLatestReviewForPackage(ctx context.Context, packageID int64) (Review, error) {
	row, err := s.q.GetLatestSimReviewForPackage(ctx, packageID)
	if err != nil {
		return Review{}, err
	}
	return reviewFromFields(row.ID, row.PackageID, row.SubmitterID, row.PreviewReport, row.ReviewerID, row.Result, row.Comment, row.SubmittedAt, row.ReviewedAt)
}

// LatestRejections 返回每个包最近一次退回的审核意见;没有退回记录的包不在结果里。
func (s *txStore) LatestRejections(ctx context.Context, packageIDs []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(packageIDs) == 0 {
		return out, nil
	}
	rows, err := s.q.ListLatestRejectionsByPackages(ctx, packageIDs)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.PackageID] = pgtypex.TextValue(row.Comment)
	}
	return out, nil
}

// CountReviewsByResult 按审核结论聚合全部审核记录。
func (s *txStore) CountReviewsByResult(ctx context.Context) (map[int16]int64, error) {
	rows, err := s.q.CountSimReviewsByResult(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int16]int64, len(rows))
	for _, row := range rows {
		out[row.Result] = row.Count
	}
	return out, nil
}

// CountPackagesByStatus 按状态聚合仿真场景(套用分类、关键词与作者范围,按场景去重)。
func (s *txStore) CountPackagesByStatus(ctx context.Context, category, keyword string, authorID int64) (map[int16]int64, error) {
	rows, err := s.q.CountSimPackagesByStatus(ctx, sqlcgen.CountSimPackagesByStatusParams{Category: category, Keyword: keyword, AuthorID: authorID})
	if err != nil {
		return nil, err
	}
	out := make(map[int16]int64, len(rows))
	for _, row := range rows {
		out[row.Status] = row.Count
	}
	return out, nil
}

// ListReviews 查询审核分页。
func (s *txStore) ListReviews(ctx context.Context, result int16, limit, offset int32) ([]ReviewInfo, int64, error) {
	rows, err := s.q.ListSimReviews(ctx, sqlcgen.ListSimReviewsParams{Column1: result, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountSimReviews(ctx, result)
	if err != nil {
		return nil, 0, err
	}
	items := make([]ReviewInfo, 0, len(rows))
	for _, row := range rows {
		item, err := reviewInfoFromRow(row)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}
	return items, total, nil
}

// MergeValidationReport 合并动态预览报告。
func (s *txStore) MergeValidationReport(ctx context.Context, reviewID, packageID int64, leaseToken string, report ValidationReport) (Review, error) {
	raw, err := dynamicValidationReportJSON(report)
	if err != nil {
		return Review{}, err
	}
	row, err := s.q.MergeSimValidationReport(ctx, sqlcgen.MergeSimValidationReportParams{ReviewID: reviewID, PackageID: packageID, PreviewReport: raw, LeaseToken: leaseToken})
	if err != nil {
		return Review{}, err
	}
	return reviewFromFields(row.ID, row.PackageID, row.SubmitterID, row.PreviewReport, row.ReviewerID, row.Result, row.Comment, row.SubmittedAt, row.ReviewedAt)
}

// ReleasePreviewLease 仅释放仍属于本 worker 的预览租约,避免基础设施故障被误判为包内容问题。
func (s *txStore) ReleasePreviewLease(ctx context.Context, reviewID, packageID int64, leaseToken string) (int64, error) {
	return s.q.ReleaseSimPreviewLease(ctx, sqlcgen.ReleaseSimPreviewLeaseParams{ReviewID: reviewID, PackageID: packageID, LeaseToken: leaseToken})
}

// RenewPreviewLease 延长仍由当前 worker 持有的预览租约。
func (s *txStore) RenewPreviewLease(ctx context.Context, reviewID, packageID int64, leaseToken string, leaseUntil time.Time) (bool, error) {
	updated, err := s.q.RenewSimPreviewLease(ctx, sqlcgen.RenewSimPreviewLeaseParams{
		ReviewID: reviewID, PackageID: packageID, LeaseToken: leaseToken, LeaseUntil: timex.RequiredTimestamptz(leaseUntil),
	})
	return updated == 1, err
}

// ExhaustPreviewAttempts 将最后一次预览在 worker 崩溃后遗留的过期租约收敛为受控终态报告。
func (s *txStore) ExhaustPreviewAttempts(ctx context.Context, limit, maxAttempts int32, staleBefore time.Time, report ValidationReport) error {
	raw, err := dynamicValidationReportJSON(report)
	if err != nil {
		return err
	}
	_, err = s.q.ExhaustSimPreviewAttempts(ctx, sqlcgen.ExhaustSimPreviewAttemptsParams{PageLimit: limit, MaxAttempts: maxAttempts, StaleBefore: timex.RequiredTimestamptz(staleBefore), PreviewReport: raw})
	return err
}

// ClaimPackagesForPreview 认领待隔离预览的包,SKIP LOCKED 保证多副本认领互不重复。
func (s *txStore) ClaimPackagesForPreview(ctx context.Context, limit, maxAttempts int32, staleBefore, leaseUntil time.Time, leaseToken string) ([]Package, error) {
	rows, err := s.q.ClaimSimPackagesForPreview(ctx, sqlcgen.ClaimSimPackagesForPreviewParams{PageLimit: limit, MaxAttempts: maxAttempts, StaleBefore: timex.RequiredTimestamptz(staleBefore), LeaseUntil: timex.RequiredTimestamptz(leaseUntil), LeaseToken: leaseToken})
	if err != nil {
		return nil, err
	}
	out := make([]Package, 0, len(rows))
	for _, row := range rows {
		pkg, err := packageFromPreviewRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, pkg)
	}
	return out, nil
}

// CompleteReview 完成审核记录。
func (s *txStore) CompleteReview(ctx context.Context, id int64, result int16, reviewerID int64, comment string) (Review, error) {
	row, err := s.q.CompleteSimReview(ctx, sqlcgen.CompleteSimReviewParams{ID: id, Result: result, ReviewerID: pgtypex.Int8(reviewerID), Comment: pgtypex.Text(comment)})
	if err != nil {
		return Review{}, err
	}
	return reviewFromFields(row.ID, row.PackageID, row.SubmitterID, row.PreviewReport, row.ReviewerID, row.Result, row.Comment, row.SubmittedAt, row.ReviewedAt)
}

// CreateSession 新建仿真会话。
func (s *txStore) CreateSession(ctx context.Context, session Session) (Session, error) {
	raw, err := jsonx.AnyBytes(session.InitParams, apperr.ErrSimSessionInvalid)
	if err != nil {
		return Session{}, err
	}
	row, err := s.q.CreateSimSession(ctx, sqlcgen.CreateSimSessionParams{ID: session.ID, TenantID: session.TenantID, PackageID: session.PackageID, SourceRef: session.SourceRef, ScopeRef: session.ScopeRef, OwnerAccountID: session.OwnerAccountID, Seed: session.Seed, InitParams: raw})
	if err != nil {
		if db.IsForeignKeyViolation(err) {
			return Session{}, apperr.ErrSimSessionInvalid.WithCause(err)
		}
		return Session{}, err
	}
	if err := s.q.InsertSimSessionAccessGrants(ctx, sqlcgen.InsertSimSessionAccessGrantsParams{
		TenantID: session.TenantID, SessionID: session.ID, AccountIds: session.SharedAccountIDs,
	}); err != nil {
		if db.IsForeignKeyViolation(err) {
			return Session{}, apperr.ErrSimSessionInvalid.WithCause(err)
		}
		return Session{}, err
	}
	return sessionFromRow(sqlcgen.GetSimSessionRow(row), session.SharedAccountIDs)
}

// GetSession 查询仿真会话。
func (s *txStore) GetSession(ctx context.Context, tenantID, sessionID int64) (Session, error) {
	row, err := s.q.GetSimSession(ctx, sqlcgen.GetSimSessionParams{TenantID: tenantID, ID: sessionID})
	if err != nil {
		return Session{}, err
	}
	return s.loadSession(ctx, row)
}

// GetSessionWithPackage 查询回放需要的会话和包摘要。
func (s *txStore) GetSessionWithPackage(ctx context.Context, tenantID, sessionID int64) (SessionWithPackage, error) {
	row, err := s.q.GetSimSessionWithPackage(ctx, sqlcgen.GetSimSessionWithPackageParams{TenantID: tenantID, ID: sessionID})
	if err != nil {
		return SessionWithPackage{}, err
	}
	accounts, err := s.q.ListSimSessionAccessGrants(ctx, sqlcgen.ListSimSessionAccessGrantsParams{TenantID: row.TenantID, SessionID: row.ID})
	if err != nil {
		return SessionWithPackage{}, err
	}
	return sessionWithPackageFromRow(row, accounts)
}

// CountActiveIsolatedSessions 统计本租户预留并发额度的可用隔离会话。
func (s *txStore) CountActiveIsolatedSessions(ctx context.Context, tenantID int64) (int64, error) {
	return s.q.CountActiveIsolatedSimSessions(ctx, tenantID)
}

func (s *txStore) LockIsolatedSessionCreation(ctx context.Context, tenantID int64) error {
	return s.q.LockIsolatedSimSessionCreation(ctx, tenantID)
}

// ArchiveSession 只允许归档，重复调用不会恢复执行。
func (s *txStore) ArchiveSession(ctx context.Context, tenantID, sessionID int64) (Session, error) {
	row, err := s.q.ArchiveSimSession(ctx, sqlcgen.ArchiveSimSessionParams{TenantID: tenantID, ID: sessionID})
	if err != nil {
		return Session{}, err
	}
	return s.loadSession(ctx, sqlcgen.GetSimSessionRow(row))
}

func (s *txStore) LockSessionActions(ctx context.Context, tenantID, sessionID int64) error {
	_, err := s.q.LockSimSessionActionSequence(ctx, sqlcgen.LockSimSessionActionSequenceParams{TenantID: tenantID, ID: sessionID})
	return err
}

// ReplaceSessionAuthorizedAccounts 在调用方已锁定并校验会话后替换共享账号。
func (s *txStore) ReplaceSessionAuthorizedAccounts(ctx context.Context, tenantID, sessionID int64, accountIDs []int64) error {
	if err := s.q.ReplaceSimSessionAccessGrants(ctx, sqlcgen.ReplaceSimSessionAccessGrantsParams{
		TenantID: tenantID, SessionID: sessionID, AccountIds: accountIDs,
	}); err != nil {
		if db.IsForeignKeyViolation(err) {
			return apperr.ErrSimSessionInvalid.WithCause(err)
		}
		return err
	}
	return nil
}

func (s *txStore) RevokeSessionSharedAccount(ctx context.Context, tenantID, accountID int64, sourceRefs []string) ([]int64, error) {
	return s.q.RevokeSimSharedAccount(ctx, sqlcgen.RevokeSimSharedAccountParams{TenantID: tenantID, AccountID: accountID, SourceRefs: sourceRefs})
}

// ArchiveSessionsByScopeRef 按生命周期作用域归档会话,同时校验稳定来源归属。
func (s *txStore) ArchiveSessionsByScopeRef(ctx context.Context, tenantID int64, scopeRef, sourceRef string) ([]Session, error) {
	rows, err := s.q.ArchiveSimSessionsByScopeRef(ctx, sqlcgen.ArchiveSimSessionsByScopeRefParams{TenantID: tenantID, ScopeRef: scopeRef, SourceRef: sourceRef})
	if err != nil {
		return nil, err
	}
	return s.loadSessions(ctx, rows)
}

func (s *txStore) loadSession(ctx context.Context, row sqlcgen.GetSimSessionRow) (Session, error) {
	accounts, err := s.q.ListSimSessionAccessGrants(ctx, sqlcgen.ListSimSessionAccessGrantsParams{
		TenantID: row.TenantID, SessionID: row.ID,
	})
	if err != nil {
		return Session{}, err
	}
	return sessionFromRow(row, accounts)
}

func (s *txStore) loadSessions(ctx context.Context, rows []sqlcgen.ArchiveSimSessionsByScopeRefRow) ([]Session, error) {
	if len(rows) == 0 {
		return []Session{}, nil
	}
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	grants, err := s.q.ListSimSessionAccessGrantsForSessions(ctx, ids)
	if err != nil {
		return nil, err
	}
	accountsBySession := make(map[[2]int64][]int64, len(rows))
	for _, grant := range grants {
		key := [2]int64{grant.TenantID, grant.SessionID}
		accountsBySession[key] = append(accountsBySession[key], grant.AccountID)
	}
	items := make([]Session, 0, len(rows))
	for _, row := range rows {
		item, err := sessionFromRow(sqlcgen.GetSimSessionRow(row), accountsBySession[[2]int64{row.TenantID, row.ID}])
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

// GetLastAction 查询会话最后一条操作。
func (s *txStore) GetLastAction(ctx context.Context, tenantID, sessionID int64) (Action, error) {
	row, err := s.q.GetLastSimAction(ctx, sqlcgen.GetLastSimActionParams{TenantID: tenantID, SessionID: sessionID})
	if err != nil {
		return Action{}, err
	}
	return actionFromRow(row)
}

// GetActionBySeq 查询指定 seq 操作。
func (s *txStore) GetActionBySeq(ctx context.Context, tenantID, sessionID int64, seq int32) (Action, error) {
	row, err := s.q.GetSimActionBySeq(ctx, sqlcgen.GetSimActionBySeqParams{TenantID: tenantID, SessionID: sessionID, Seq: seq})
	if err != nil {
		return Action{}, err
	}
	return actionFromRow(row)
}

// CreateAction 创建操作序列项。
func (s *txStore) CreateAction(ctx context.Context, tenantID, sessionID int64, action Action) (Action, error) {
	raw, err := jsonx.AnyBytes(action.Payload, apperr.ErrSimActionSeqInvalid)
	if err != nil {
		return Action{}, err
	}
	row, err := s.q.CreateSimAction(ctx, sqlcgen.CreateSimActionParams{TenantID: tenantID, SessionID: sessionID, Seq: action.Seq, AtTick: action.AtTick, EventType: action.EventType, Payload: raw})
	if err != nil {
		return Action{}, err
	}
	return actionFromRow(row)
}

// ListActions 查询回放操作序列。
func (s *txStore) ListActions(ctx context.Context, tenantID, sessionID int64) ([]Action, error) {
	rows, err := s.q.ListSimActions(ctx, sqlcgen.ListSimActionsParams{TenantID: tenantID, SessionID: sessionID})
	if err != nil {
		return nil, err
	}
	items := make([]Action, 0, len(rows))
	for _, row := range rows {
		item, err := actionFromRow(row)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (s *txStore) CreateShare(ctx context.Context, share Share) (Share, error) {
	row, err := s.q.CreateSimShare(ctx, sqlcgen.CreateSimShareParams{TenantID: share.TenantID, SessionID: share.SessionID, Code: share.Code, ExpireAt: timex.Timestamptz(share.ExpireAt)})
	if err != nil {
		return Share{}, err
	}
	return shareFromRow(row), nil
}

// GetShareByCode 按公开分享码查询分享索引,仅允许在特权预解析或对应租户事务中调用。
func (s *txStore) GetShareByCode(ctx context.Context, code string) (Share, error) {
	row, err := s.q.GetSimShareByCode(ctx, code)
	if err != nil {
		return Share{}, err
	}
	return shareFromRow(row), nil
}

// packagesFromRows 批量转换包行。
func packagesFromRows(rows []sqlcgen.SimPackage) ([]Package, error) {
	items := make([]Package, 0, len(rows))
	for _, row := range rows {
		item, err := packageFromRow(row)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

// dynamicValidationReportJSON 只序列化受控动态报告字段,避免覆盖上传阶段生成的静态安全门禁。
// preview_frames 与两项结论同属隔离预览产出:审核人需要凭样例帧判断算法实现是否正确,
// 故它必须随结论一并写入,不能只落两个 passed 徽章。
func dynamicValidationReportJSON(report ValidationReport) ([]byte, error) {
	payload := map[string]any{
		"determinism_check": report.DeterminismCheck,
		"worker_preview":    report.WorkerPreview,
	}
	if len(report.PreviewFrames) > 0 {
		payload["preview_frames"] = report.PreviewFrames
	}
	return jsonx.AnyBytes(payload, apperr.ErrSimPackageValidationFailed)
}

func scaleLimitStorage(scale map[string]any) (int32, int32, int32, error) {
	if !validManifestScaleLimit(scale) {
		return 0, 0, 0, apperr.ErrSimPackageInvalid
	}
	return int32(jsonx.IntFromAny(scale["nodes"])), int32(jsonx.IntFromAny(scale["max_tick"])), int32(jsonx.IntFromAny(scale["max_events"])), nil
}
