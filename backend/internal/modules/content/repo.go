// content repo 文件定义 M5 持久化接口和数据库事务边界,是 service 访问数据库的唯一入口。
package content

import (
	"context"
	"fmt"
	"strconv"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/modules/content/internal/sqlcgen"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/storeerr"

	"github.com/jackc/pgx/v5"
)

// Store 定义 service 所需的 content 持久化能力,不暴露 sqlc 行类型。
type Store interface {
	CloneTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	TenantReadTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	UsageTx(ctx context.Context, tenantID int64, sourceScope, sourceRef string, fn func(context.Context, TxStore) error) error
}

// TxStore 定义单个事务内可调用的数据访问能力。
type TxStore interface {
	ResolveReferenceIDs(context.Context, int64, []contracts.ContentItemRef) (map[contracts.ContentItemRef]int64, error)
	ReadReferenceNames(context.Context, int64, []int64) (map[int64]contracts.ContentItemRef, error)
	CreateItem(ctx context.Context, item ItemWithBody) (ItemWithBody, error)
	UpdateDraftItem(ctx context.Context, item ItemWithBody) (ItemWithBody, error)
	GetItemForUpdate(ctx context.Context, tenantID, id int64) (Item, error)
	GetItemWithBodyByID(ctx context.Context, tenantID, id int64) (ItemWithBody, error)
	GetVisibleItemWithBodyByID(ctx context.Context, tenantID, id int64) (ItemWithBody, error)
	GetItemWithBodyByRef(ctx context.Context, tenantID int64, code, version string) (ItemWithBody, error)
	ListItems(ctx context.Context, tenantID int64, filter ItemListFilter) ([]Item, int64, error)
	CountSharedItemsByType(ctx context.Context, keyword string) (pagex.FacetGroup, error)
	ListVersions(ctx context.Context, tenantID int64, code string) ([]Item, error)
	PublishItem(ctx context.Context, tenantID, id int64) (Item, error)
	DeprecateItem(ctx context.Context, tenantID, id int64) (Item, error)
	DeleteDraftItem(ctx context.Context, tenantID, id int64) (Item, error)
	SetVisibility(ctx context.Context, tenantID, id int64, visibility int16) (Item, error)
	ResolveUsageItems(ctx context.Context, tenantID int64, refs []contracts.ContentItemRef) ([]int64, error)
	ReplaceUsageRefs(ctx context.Context, tenantID int64, sourceScope, sourceRef string, itemIDs []int64) error
	CreateCategory(ctx context.Context, category Category) (Category, error)
	UpdateCategory(ctx context.Context, category Category) (Category, error)
	DeleteCategory(ctx context.Context, tenantID, id int64) (Category, error)
	ListCategories(ctx context.Context, tenantID int64) ([]Category, error)
	CreatePaper(ctx context.Context, paper Paper) (Paper, error)
	ReplacePaperItems(ctx context.Context, tenantID, paperID int64, items []PaperItem) ([]PaperItem, error)
	GetPaper(ctx context.Context, tenantID, id int64) (Paper, error)
	ListPapers(ctx context.Context, tenantID int64, page, size int) ([]Paper, int64, error)
	CountPapersByGenMode(ctx context.Context, tenantID int64) (map[string]int64, error)
	ListPaperItems(ctx context.Context, tenantID, paperID int64) ([]PaperItem, error)
	RandomPickItems(ctx context.Context, tenantID, viewerID int64, criteria PaperCriteria) ([]Item, error)
}

type store struct {
	database *db.DB
}

// CloneTx 只允许课程依赖随目标租户事务保存，不另开事务。
func (s *store) CloneTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	joined, err := s.database.WithTenantTxIfPresent(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
	if err == nil && !joined {
		return fmt.Errorf("内容复制缺少目标租户事务")
	}
	return err
}

type txStore struct {
	q *sqlcgen.Queries
}

// NewStore 创建 content 模块持久化入口,仅装配层应调用。
func NewStore(database *db.DB) Store {
	return &store{database: database}
}

// TenantTx 在注入 RLS 租户变量后访问 M5 租户表。
func (s *store) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("content store 未初始化")
	}
	return s.database.WithTenantTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

// TenantReadTx 只执行 M5 读取，借用同数据库、同租户普通事务或独立开启读取事务。
func (s *store) TenantReadTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	return s.database.WithTenantReadTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx)})
	})
}

// UsageTx 串行化同一业务来源的引用替换，并复用调用方的同租户普通事务。
func (s *store) UsageTx(ctx context.Context, tenantID int64, sourceScope, sourceRef string, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("content store 未初始化")
	}
	run := func(ctx context.Context, tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if err := q.LockContentUsageScope(ctx, sqlcgen.LockContentUsageScopeParams{TenantID: tenantID, SourceScope: sourceScope, SourceRef: sourceRef}); err != nil {
			return err
		}
		return fn(ctx, &txStore{q: q})
	}
	joined, err := s.database.WithTenantTxIfPresent(ctx, tenantID, run)
	if err != nil || joined {
		return err
	}
	return s.database.WithTenantTxID(ctx, tenantID, run)
}

// CreateItem 创建内容外壳与正文。
func (s *txStore) CreateItem(ctx context.Context, item ItemWithBody) (ItemWithBody, error) {
	if err := s.checkItemCategory(ctx, item.TenantID, item.CategoryID); err != nil {
		return ItemWithBody{}, err
	}
	body, err := encodeMap(item.Body)
	if err != nil {
		return ItemWithBody{}, err
	}
	row, err := s.q.CreateContentItem(ctx, sqlcgen.CreateContentItemParams{ID: item.ID, TenantID: item.TenantID, Code: item.Code, Version: item.Version, Type: item.Type, Title: item.Title, CategoryID: pgtypex.Int8(item.CategoryID), Difficulty: item.Difficulty, Tags: item.Tags, KnowledgePoints: item.KnowledgePoints, AuthorID: item.AuthorID, AuthorType: item.AuthorType, Visibility: item.Visibility, Status: item.Status, VersionHash: item.VersionHash, Body: body, SensitiveFields: item.SensitiveFields})
	if err != nil {
		if storeerr.IsMissing(err) {
			return ItemWithBody{}, apperr.ErrContentVersionConflict.WithCause(err)
		}
		return ItemWithBody{}, err
	}
	created := item
	created.Item = itemFromRow(sqlcgen.ListContentItemsRow(row))
	return created, nil
}

// UpdateDraftItem 更新草稿外壳与正文。
func (s *txStore) UpdateDraftItem(ctx context.Context, item ItemWithBody) (ItemWithBody, error) {
	if err := s.checkItemCategory(ctx, item.TenantID, item.CategoryID); err != nil {
		return ItemWithBody{}, err
	}
	body, err := encodeMap(item.Body)
	if err != nil {
		return ItemWithBody{}, err
	}
	row, err := s.q.UpdateDraftContentItem(ctx, sqlcgen.UpdateDraftContentItemParams{TenantID: item.TenantID, ID: item.ID, Title: item.Title, CategoryID: pgtypex.Int8(item.CategoryID), Difficulty: item.Difficulty, Tags: item.Tags, KnowledgePoints: item.KnowledgePoints, Visibility: item.Visibility, VersionHash: item.VersionHash, Body: body, SensitiveFields: item.SensitiveFields})
	if err != nil {
		return ItemWithBody{}, err
	}
	return ItemWithBody{Item: itemFromRow(sqlcgen.ListContentItemsRow(row)), Body: item.Body, SensitiveFields: item.SensitiveFields}, nil
}

// GetItemForUpdate 锁定本租户内容外壳，供同事务内校验和变更。
func (s *txStore) GetItemForUpdate(ctx context.Context, tenantID, id int64) (Item, error) {
	row, err := s.q.GetContentItemForUpdate(ctx, sqlcgen.GetContentItemForUpdateParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Item{}, err
	}
	return itemFromRow(sqlcgen.ListContentItemsRow(row)), nil
}

// GetItemWithBodyByID 按 ID 查询完整内容。
func (s *txStore) GetItemWithBodyByID(ctx context.Context, tenantID, id int64) (ItemWithBody, error) {
	row, err := s.q.GetContentItemWithBodyByID(ctx, sqlcgen.GetContentItemWithBodyByIDParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ItemWithBody{}, err
	}
	return itemWithBodyFromRow(sqlcgen.GetContentItemWithBodyByIDRow(row))
}

// GetVisibleItemWithBodyByID 读取本校内容或已发布共享内容，作者权限由服务校验。
func (s *txStore) GetVisibleItemWithBodyByID(ctx context.Context, tenantID, id int64) (ItemWithBody, error) {
	row, err := s.q.GetVisibleContentItemWithBodyByID(ctx, sqlcgen.GetVisibleContentItemWithBodyByIDParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ItemWithBody{}, err
	}
	return itemWithBodyFromRow(sqlcgen.GetContentItemWithBodyByIDRow(row))
}

// GetItemWithBodyByRef 按本校 code/version 查询完整内容。
func (s *txStore) GetItemWithBodyByRef(ctx context.Context, tenantID int64, code, version string) (ItemWithBody, error) {
	row, err := s.q.GetContentItemWithBodyByRef(ctx, sqlcgen.GetContentItemWithBodyByRefParams{Code: code, Version: version, TenantID: tenantID})
	if err != nil {
		return ItemWithBody{}, err
	}
	return itemWithBodyFromRow(sqlcgen.GetContentItemWithBodyByIDRow(row))
}

// CountSharedItemsByType 按题型聚合共享资源库(已发布且共享,套用关键词,不套用题型)。
func (s *txStore) CountSharedItemsByType(ctx context.Context, keyword string) (pagex.FacetGroup, error) {
	rows, err := s.q.CountSharedContentItemsByType(ctx, keyword)
	if err != nil {
		return nil, err
	}
	group := pagex.FacetGroup{}
	for _, row := range rows {
		group.Add(row.Type, row.Count)
	}
	return group, nil
}

// ListItems 查询内容分页。
func (s *txStore) ListItems(ctx context.Context, tenantID int64, filter ItemListFilter) ([]Item, int64, error) {
	limit, offset := pagex.LimitOffset(filter.Page, filter.Size)
	params := sqlcgen.ListContentItemsParams{TenantID: tenantID, Column2: filter.Type, Column3: filter.CategoryID, Column4: filter.Difficulty, Column5: filter.Tag, Column6: filter.KnowledgePoint, Column7: filter.Keyword, Column8: filter.Visibility, Column9: filter.Status, Column10: filter.AuthorID, Column11: filter.OnlyShared, AuthorID: filter.ViewerID, Limit: limit, Offset: offset}
	rows, err := s.q.ListContentItems(ctx, params)
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountContentItems(ctx, sqlcgen.CountContentItemsParams{TenantID: tenantID, Column2: filter.Type, Column3: filter.CategoryID, Column4: filter.Difficulty, Column5: filter.Tag, Column6: filter.KnowledgePoint, Column7: filter.Keyword, Column8: filter.Visibility, Column9: filter.Status, Column10: filter.AuthorID, Column11: filter.OnlyShared, AuthorID: filter.ViewerID})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Item, 0, len(rows))
	for _, row := range rows {
		out = append(out, itemFromRow(sqlcgen.ListContentItemsRow(row)))
	}
	return out, total, nil
}

// ListVersions 查询同 code 下版本。
func (s *txStore) ListVersions(ctx context.Context, tenantID int64, code string) ([]Item, error) {
	rows, err := s.q.ListContentVersions(ctx, sqlcgen.ListContentVersionsParams{TenantID: tenantID, Code: code})
	if err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(rows))
	for _, row := range rows {
		out = append(out, itemFromRow(sqlcgen.ListContentItemsRow(row)))
	}
	return out, nil
}

// PublishItem 发布草稿。
func (s *txStore) PublishItem(ctx context.Context, tenantID, id int64) (Item, error) {
	row, err := s.q.PublishContentItem(ctx, sqlcgen.PublishContentItemParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Item{}, err
	}
	return itemFromRow(sqlcgen.ListContentItemsRow(row)), nil
}

// DeprecateItem 弃用已发布内容。
func (s *txStore) DeprecateItem(ctx context.Context, tenantID, id int64) (Item, error) {
	row, err := s.q.DeprecateContentItem(ctx, sqlcgen.DeprecateContentItemParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Item{}, err
	}
	return itemFromRow(sqlcgen.ListContentItemsRow(row)), nil
}

// DeleteDraftItem 删除未引用草稿。
func (s *txStore) DeleteDraftItem(ctx context.Context, tenantID, id int64) (Item, error) {
	row, err := s.q.DeleteDraftContentItem(ctx, sqlcgen.DeleteDraftContentItemParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Item{}, err
	}
	return itemFromRow(sqlcgen.ListContentItemsRow(row)), nil
}

// SetVisibility 更新已发布内容可见性。
func (s *txStore) SetVisibility(ctx context.Context, tenantID, id int64, visibility int16) (Item, error) {
	row, err := s.q.SetContentVisibility(ctx, sqlcgen.SetContentVisibilityParams{TenantID: tenantID, ID: id, Visibility: visibility})
	if err != nil {
		return Item{}, err
	}
	return itemFromRow(sqlcgen.ListContentItemsRow(row)), nil
}

func (s *txStore) ResolveUsageItems(ctx context.Context, tenantID int64, refs []contracts.ContentItemRef) ([]int64, error) {
	codes, versions := make([]string, 0, len(refs)), make([]string, 0, len(refs))
	for _, ref := range refs {
		codes = append(codes, ref.ItemCode)
		versions = append(versions, ref.ItemVersion)
	}
	rows, err := s.q.LockPublishedContentItemsForUsage(ctx, sqlcgen.LockPublishedContentItemsForUsageParams{TenantID: tenantID, Codes: codes, Versions: versions})
	if err != nil {
		return nil, err
	}
	if len(rows) != len(refs) {
		return nil, apperr.ErrContentVersionNotPublished
	}
	return rows, nil
}

func (s *txStore) ReplaceUsageRefs(ctx context.Context, tenantID int64, sourceScope, sourceRef string, itemIDs []int64) error {
	return s.q.ReplaceContentUsageRefs(ctx, sqlcgen.ReplaceContentUsageRefsParams{TenantID: tenantID, SourceScope: sourceScope, SourceRef: sourceRef, ItemIds: itemIDs})
}

// CreateCategory 创建分类。
func (s *txStore) CreateCategory(ctx context.Context, category Category) (Category, error) {
	if err := s.q.LockContentCategoryScope(ctx, category.TenantID); err != nil {
		return Category{}, err
	}
	row, err := s.q.CreateContentCategory(ctx, sqlcgen.CreateContentCategoryParams{ID: category.ID, TenantID: category.TenantID, ParentID: pgtypex.Int8(category.ParentID), Name: category.Name, Sort: category.Sort})
	if err != nil {
		if storeerr.IsMissing(err) {
			return Category{}, apperr.ErrContentCategoryInvalid.WithCause(err)
		}
		return Category{}, err
	}
	return categoryFromRow(row), nil
}

// UpdateCategory 更新分类。
func (s *txStore) UpdateCategory(ctx context.Context, category Category) (Category, error) {
	if err := s.q.LockContentCategoryScope(ctx, category.TenantID); err != nil {
		return Category{}, err
	}
	row, err := s.q.UpdateContentCategory(ctx, sqlcgen.UpdateContentCategoryParams{TenantID: category.TenantID, ID: category.ID, ParentID: pgtypex.Int8(category.ParentID), Name: category.Name, Sort: category.Sort})
	if err != nil {
		if storeerr.IsMissing(err) {
			return Category{}, apperr.ErrContentCategoryInvalid.WithCause(err)
		}
		return Category{}, err
	}
	return categoryFromRow(row), nil
}

// DeleteCategory 删除空分类。
func (s *txStore) DeleteCategory(ctx context.Context, tenantID, id int64) (Category, error) {
	if err := s.q.LockContentCategoryScope(ctx, tenantID); err != nil {
		return Category{}, err
	}
	row, err := s.q.DeleteContentCategory(ctx, sqlcgen.DeleteContentCategoryParams{TenantID: tenantID, ID: id})
	if err != nil {
		if !storeerr.IsMissing(err) {
			return Category{}, err
		}
		_, lookupErr := s.q.GetActiveContentCategory(ctx, sqlcgen.GetActiveContentCategoryParams{TenantID: tenantID, ID: id})
		if storeerr.IsMissing(lookupErr) {
			return Category{}, apperr.ErrContentCategoryInvalid.WithCause(err)
		}
		if lookupErr != nil {
			return Category{}, lookupErr
		}
		return Category{}, apperr.ErrContentCategoryDeleteBlocked.WithCause(err)
	}
	return categoryFromRow(row), nil
}

// ListCategories 查询分类树。
func (s *txStore) ListCategories(ctx context.Context, tenantID int64) ([]Category, error) {
	rows, err := s.q.ListContentCategories(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]Category, 0, len(rows))
	for _, row := range rows {
		out = append(out, categoryFromRow(row))
	}
	return out, nil
}

// checkItemCategory 与分类删除串行化,避免题目引用已隐藏的分类。
func (s *txStore) checkItemCategory(ctx context.Context, tenantID, categoryID int64) error {
	if categoryID == 0 {
		return nil
	}
	if err := s.q.LockContentCategoryScope(ctx, tenantID); err != nil {
		return err
	}
	_, err := s.q.GetActiveContentCategory(ctx, sqlcgen.GetActiveContentCategoryParams{TenantID: tenantID, ID: categoryID})
	if storeerr.IsMissing(err) {
		return apperr.ErrContentCategoryInvalid.WithCause(err)
	}
	return err
}

// CreatePaper 创建试卷外壳。
func (s *txStore) CreatePaper(ctx context.Context, paper Paper) (Paper, error) {
	raw, err := criteriaJSON(paper.GenCriteria)
	if err != nil {
		return Paper{}, err
	}
	row, err := s.q.CreatePaper(ctx, sqlcgen.CreatePaperParams{ID: paper.ID, TenantID: paper.TenantID, Name: paper.Name, AuthorID: paper.AuthorID, GenMode: paper.GenMode, GenCriteria: raw})
	if err != nil {
		return Paper{}, err
	}
	return paperFromRow(row)
}

// ReplacePaperItems 锁定父试卷后整体替换题目集合，避免并发删除遗漏尚未提交的新行。
func (s *txStore) ReplacePaperItems(ctx context.Context, tenantID, paperID int64, items []PaperItem) ([]PaperItem, error) {
	if _, err := s.q.LockPaper(ctx, sqlcgen.LockPaperParams{TenantID: tenantID, ID: paperID}); err != nil {
		return nil, mapPaperError(err)
	}
	if err := s.q.DeletePaperItems(ctx, sqlcgen.DeletePaperItemsParams{TenantID: tenantID, PaperID: paperID}); err != nil {
		return nil, err
	}
	out := make([]PaperItem, 0, len(items))
	for _, item := range items {
		row, err := s.q.CreatePaperItem(ctx, sqlcgen.CreatePaperItemParams{TenantID: tenantID, PaperID: paperID, ItemID: item.ItemID, Score: item.Score, Seq: item.Seq})
		if err != nil {
			return nil, err
		}
		out = append(out, paperItemFromRow(row))
	}
	return out, nil
}

// GetPaper 按 ID 查询试卷。
func (s *txStore) GetPaper(ctx context.Context, tenantID, id int64) (Paper, error) {
	row, err := s.q.GetPaper(ctx, sqlcgen.GetPaperParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Paper{}, err
	}
	return paperFromRow(row)
}

// ListPapers 查询试卷分页。
func (s *txStore) ListPapers(ctx context.Context, tenantID int64, page, size int) ([]Paper, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := s.q.ListPapers(ctx, sqlcgen.ListPapersParams{TenantID: tenantID, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountPapers(ctx, tenantID)
	if err != nil {
		return nil, 0, err
	}
	out := make([]Paper, 0, len(rows))
	for _, row := range rows {
		paper, err := paperFromRow(row)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, paper)
	}
	return out, total, nil
}

// CountPapersByGenMode 按试卷生成方式统计全量数量。
func (s *txStore) CountPapersByGenMode(ctx context.Context, tenantID int64) (map[string]int64, error) {
	rows, err := s.q.CountPapersByGenMode(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, row := range rows {
		out[strconv.Itoa(int(row.GenMode))] = row.Count
	}
	return out, nil
}

// ListPaperItems 查询卷题集合。
func (s *txStore) ListPaperItems(ctx context.Context, tenantID, paperID int64) ([]PaperItem, error) {
	rows, err := s.q.ListPaperItems(ctx, sqlcgen.ListPaperItemsParams{TenantID: tenantID, PaperID: paperID})
	if err != nil {
		return nil, err
	}
	out := make([]PaperItem, 0, len(rows))
	for _, row := range rows {
		out = append(out, paperItemFromRow(row))
	}
	return out, nil
}

// RandomPickItems 在当前教师可见范围内按条件随机抽取已发布内容。
func (s *txStore) RandomPickItems(ctx context.Context, tenantID, viewerID int64, criteria PaperCriteria) ([]Item, error) {
	rows, err := s.q.RandomPickContentItems(ctx, sqlcgen.RandomPickContentItemsParams{TenantID: tenantID, Column2: criteria.Type, Column3: criteria.Difficulties, Column4: criteria.KnowledgePoints, ViewerID: viewerID, Limit: criteria.Count})
	if err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(rows))
	for _, row := range rows {
		out = append(out, itemFromRow(sqlcgen.ListContentItemsRow(row)))
	}
	return out, nil
}

func (s *txStore) ResolveReferenceIDs(ctx context.Context, tenantID int64, refs []contracts.ContentItemRef) (map[contracts.ContentItemRef]int64, error) {
	codes, versions := make([]string, 0, len(refs)), make([]string, 0, len(refs))
	for _, ref := range refs {
		codes = append(codes, ref.ItemCode)
		versions = append(versions, ref.ItemVersion)
	}
	rows, err := s.q.ResolveContentReferenceIDs(ctx, sqlcgen.ResolveContentReferenceIDsParams{TenantID: tenantID, Codes: codes, Versions: versions})
	if err != nil {
		return nil, err
	}
	out := make(map[contracts.ContentItemRef]int64, len(rows))
	for _, row := range rows {
		out[contracts.ContentItemRef{ItemCode: row.Code, ItemVersion: row.Version}] = row.ID
	}
	return out, nil
}

func (s *txStore) ReadReferenceNames(ctx context.Context, tenantID int64, ids []int64) (map[int64]contracts.ContentItemRef, error) {
	rows, err := s.q.ReadContentReferenceNames(ctx, sqlcgen.ReadContentReferenceNamesParams{TenantID: tenantID, ItemIds: ids})
	if err != nil {
		return nil, err
	}
	out := make(map[int64]contracts.ContentItemRef, len(rows))
	for _, row := range rows {
		out[row.ID] = contracts.ContentItemRef{ItemCode: row.Code, ItemVersion: row.Version}
	}
	return out, nil
}
