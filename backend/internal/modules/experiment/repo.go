// experiment repo 文件定义 M7 持久化接口和数据库事务边界,只操作实验模块自有表。
package experiment

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"chaimir/internal/contracts"

	"chaimir/internal/modules/experiment/internal/sqlcgen"
	"chaimir/internal/platform/db"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/pagex"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/apperr"
	pkgcrypto "chaimir/pkg/crypto"

	"github.com/jackc/pgx/v5"
)

// Store 定义 service 所需的 experiment 持久化事务入口。
type Store interface {
	// JoinTenantTx 仅借用已存在的普通租户事务。
	JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	// TenantTx 在注入 RLS 租户变量后访问 M7 租户表。
	TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error
	// PrivilegedTx 在受控后台任务中跨租户扫描 M7 自有表。
	PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error
}

// TxStore 定义单个事务内可调用的数据访问能力,不暴露 sqlc 行类型。
type TxStore interface {
	ListCourseExperimentsForClone(context.Context, int64, int64, int64, []int64) ([]Experiment, error)
	CreateExperiment(context.Context, Experiment) (Experiment, error)
	GetExperiment(context.Context, int64, int64) (Experiment, error)
	ListExperiments(context.Context, int64, int64, int16, string, int, int) ([]Experiment, int64, error)
	CountPublishedExperimentsByShape(context.Context, int64, int64) (map[string]map[string]int64, error)
	UpdateExperiment(context.Context, Experiment) (Experiment, error)
	UnpublishExperiment(context.Context, int64, int64) (Experiment, error)
	PublishExperimentIfUnchanged(context.Context, int64, int64, time.Time) (Experiment, error)
	CreateGroup(context.Context, ExperimentGroup) (ExperimentGroup, error)
	GetGroup(context.Context, int64, int64) (ExperimentGroup, error)
	GetGroupForUpdate(context.Context, int64, int64) (ExperimentGroup, error)
	ListGroupsByExperiment(context.Context, int64, int64) ([]ExperimentGroup, error)
	ListGroupMembers(context.Context, int64, int64) ([]GroupMember, error)
	GetGroupMember(context.Context, int64, int64, int64) (GroupMember, error)
	ListStudentGroupsForExperiments(context.Context, int64, int64, []int64) (map[int64]int64, error)
	ListStudentLatestInstancesForExperiments(context.Context, int64, int64, []int64) (map[int64]StudentExperimentProgressDTO, error)
	UpsertGroupMember(context.Context, GroupMember) (GroupMember, error)
	DeleteGroupMember(context.Context, int64, int64, int64) error
	LockInstanceCreation(context.Context, int64) error
	GetActiveGroupInstance(context.Context, int64, int64, int64) (ExperimentInstance, error)
	ListGroupInstanceSources(context.Context, int64, int64) ([]string, error)
	GetEntryInstance(context.Context, int64, int64, int64, int64) (ExperimentInstance, error)
	CreateInstance(context.Context, ExperimentInstance) (ExperimentInstance, error)
	GetInstance(context.Context, int64, int64) (ExperimentInstance, error)
	GetInstanceForUpdate(context.Context, int64, int64) (ExperimentInstance, error)
	GetInstanceBySourceRef(context.Context, int64, string) (ExperimentInstance, error)
	UpdateInstanceResources(context.Context, int64, int64, int64, []SandboxRef, []SimSessionRef, int16) (ExperimentInstance, error)
	SetInstanceStatus(context.Context, int64, int64, int16) (ExperimentInstance, error)
	FinishInstance(context.Context, int64, int64) (ExperimentInstance, error)
	TouchInstance(context.Context, int64, int64) (ExperimentInstance, error)
	ExpireUnboundInstanceCreations(context.Context, int64, int32) ([]instanceKey, error)
	ClaimRecyclableInstances(context.Context, int, int, int32) ([]instanceRecycleCandidate, error)
	ListLiveInstancesByCourse(context.Context, int64, int64) ([]instanceRecycleCandidate, error)
	ListTeacherInstances(context.Context, int64, int64, int16, int, int) ([]ExperimentInstance, int64, error)
	UpsertCheckpoint(context.Context, CheckpointResult) (CheckpointResult, error)
	ListCheckpoints(context.Context, int64, int64) ([]CheckpointResult, error)
	UpsertReport(context.Context, ExperimentReport) (ExperimentReport, error)
	GradeReport(context.Context, int64, int64, int64, float64, string) (ExperimentReport, error)
	GetReportByInstanceStudent(context.Context, int64, int64, int64) (ExperimentReport, error)
	ListReports(context.Context, int64, int64, int16, int, int) ([]ExperimentReport, int64, error)
	// CountExperimentsByStatus、CountReportsByStatus、CountTeacherInstancesByStatus 是对应列表的状态分段计数
	CountExperimentsByStatus(context.Context, int64, int64, string) ([]statusCount, error)
	CountReportsByStatus(context.Context, int64, int64) ([]statusCount, error)
	CountTeacherInstancesByStatus(context.Context, int64, int64) ([]statusCount, error)
	SumScores(context.Context, int64, int64) (float64, error)
	HasPendingInstanceReports(context.Context, int64, int64) (bool, error)
	Stats(context.Context, int64, int64) (ExperimentStatsSnapshot, error)
	CreateExperimentEventOutbox(context.Context, ExperimentEventOutbox) (ExperimentEventOutbox, error)
	ClaimPendingExperimentEventOutbox(context.Context, int32, int32, time.Time, time.Time) ([]ExperimentEventOutbox, error)
	MarkExperimentEventOutboxPublished(context.Context, int64, int64, string) (ExperimentEventOutbox, error)
	MarkExperimentEventOutboxFailed(context.Context, int64, int64, string, string) (ExperimentEventOutbox, error)
}

type store struct {
	database     *db.DB
	compositions contracts.SandboxCompositionReadService
	references   contracts.ContentReferenceReadService
}
type txStore struct {
	q            *sqlcgen.Queries
	compositions contracts.SandboxCompositionReadService
	references   contracts.ContentReferenceReadService
}
type instanceKey struct{ tenantID, instanceID int64 }

type instanceRecycleCandidate struct {
	ID, TenantID, GenerationID int64
	Status                     int16
	LastActiveAt               time.Time
}

// NewStore 创建 experiment 模块持久化入口,仅装配层应调用。
func NewStore(database *db.DB, compositions contracts.SandboxCompositionReadService, references contracts.ContentReferenceReadService) Store {
	return &store{database: database, compositions: compositions, references: references}
}

func (s *store) JoinTenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	joined, err := s.database.WithTenantTxIfPresent(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx), compositions: s.compositions, references: s.references})
	})
	if err == nil && !joined {
		return fmt.Errorf("实验写入缺少同租户事务")
	}
	return err
}

// TenantTx 在当前租户事务中执行 M7 自有表读写。
func (s *store) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("experiment store 未初始化")
	}
	return s.database.WithTenantTxID(ctx, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx), compositions: s.compositions, references: s.references})
	})
}

// PrivilegedTx 在 experiment 模块自有表内执行受控后台扫描事务。
func (s *store) PrivilegedTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	if s == nil || s.database == nil {
		return fmt.Errorf("experiment store 未初始化")
	}
	return s.database.WithPrivilegedModuleTx(ctx, "experiment", func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &txStore{q: sqlcgen.New(tx), compositions: s.compositions, references: s.references})
	})
}

func mapLookupError(err error, notFound *apperr.Error) error {
	if db.IsNoRows(err) {
		return notFound.WithCause(err)
	}
	return apperr.AsAppError(err)
}

// ListCourseExperimentsForClone 一次锁定课程实验与课时引用的作者未绑定实验。
func (tx *txStore) ListCourseExperimentsForClone(ctx context.Context, tenantID, courseID, teacherID int64, lessonIDs []int64) ([]Experiment, error) {
	rows, err := tx.q.ListCourseExperimentsForClone(ctx, sqlcgen.ListCourseExperimentsForCloneParams{TenantID: tenantID, CourseID: courseID, SourceTeacherID: teacherID, LessonExperimentIds: lessonIDs})
	if err != nil {
		return nil, err
	}
	return tx.loadExperiments(ctx, rows)
}

// CreateExperiment 创建向导草稿。
func (tx *txStore) CreateExperiment(ctx context.Context, item Experiment) (Experiment, error) {
	templateID, err := tx.resolveTemplate(ctx, item)
	if err != nil {
		return Experiment{}, err
	}
	components, err := encodeComponentConfig(item.Components)
	if err != nil {
		return Experiment{}, err
	}
	groupConfig, err := jsonx.AnyBytes(item.GroupConfig, apperr.ErrExperimentGroupInvalid)
	if err != nil {
		return Experiment{}, err
	}
	row, err := tx.q.CreateExperiment(ctx, sqlcgen.CreateExperimentParams{ID: item.ID, TenantID: item.TenantID, CourseID: pgtypex.Int8(item.CourseID), AuthorID: item.AuthorID, TemplateItemID: pgtypex.Int8(templateID), Name: item.Name, Description: item.Description, Components: components, CollabMode: item.CollabMode, GroupConfig: groupConfig, RequireReport: item.RequireReport, WizardStep: item.WizardStep})
	if err != nil {
		return Experiment{}, apperr.ErrExperimentInvalid.WithCause(err)
	}
	return tx.loadExperiment(ctx, row)
}

// GetExperiment 读取实验定义。
func (tx *txStore) GetExperiment(ctx context.Context, tenantID, id int64) (Experiment, error) {
	row, err := tx.q.GetExperiment(ctx, sqlcgen.GetExperimentParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Experiment{}, mapLookupError(err, apperr.ErrExperimentNotFound)
	}
	return tx.loadExperiment(ctx, row)
}

// ListExperiments 查询实验定义分页。
func (tx *txStore) ListExperiments(ctx context.Context, tenantID, courseID int64, status int16, keyword string, page, size int) ([]Experiment, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListExperiments(ctx, sqlcgen.ListExperimentsParams{TenantID: tenantID, CourseID: courseID, Status: status, Keyword: keyword, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, apperr.ErrExperimentInvalid.WithCause(err)
	}
	total, err := tx.q.CountExperiments(ctx, sqlcgen.CountExperimentsParams{TenantID: tenantID, CourseID: courseID, Status: status, Keyword: keyword})
	if err != nil {
		return nil, 0, apperr.ErrExperimentInvalid.WithCause(err)
	}
	out, err := tx.loadExperiments(ctx, rows)
	return out, total, err
}

// CountPublishedExperimentsByShape 统计学生可见已发布实验的协作与报告形态。
func (tx *txStore) CountPublishedExperimentsByShape(ctx context.Context, tenantID, courseID int64) (map[string]map[string]int64, error) {
	rows, err := tx.q.CountPublishedExperimentsByShape(ctx, sqlcgen.CountPublishedExperimentsByShapeParams{TenantID: tenantID, PublishedStatus: ExperimentStatusPublished, CourseID: courseID})
	if err != nil {
		return nil, apperr.ErrExperimentInvalid.WithCause(err)
	}
	out := map[string]map[string]int64{"collab_mode": {}, "require_report": {"true": 0, "false": 0}}
	for _, row := range rows {
		out["collab_mode"][strconv.Itoa(int(row.CollabMode))] += row.Count
		out["require_report"][strconv.FormatBool(row.RequireReport)] += row.Count
	}
	return out, nil
}

// UpdateExperiment 更新草稿实验定义。
func (tx *txStore) UpdateExperiment(ctx context.Context, item Experiment) (Experiment, error) {
	templateID, err := tx.resolveTemplate(ctx, item)
	if err != nil {
		return Experiment{}, err
	}
	components, err := encodeComponentConfig(item.Components)
	if err != nil {
		return Experiment{}, err
	}
	groupConfig, err := jsonx.AnyBytes(item.GroupConfig, apperr.ErrExperimentGroupInvalid)
	if err != nil {
		return Experiment{}, err
	}
	row, err := tx.q.UpdateExperiment(ctx, sqlcgen.UpdateExperimentParams{TenantID: item.TenantID, ID: item.ID, CourseID: pgtypex.Int8(item.CourseID), TemplateItemID: pgtypex.Int8(templateID), Name: item.Name, Description: item.Description, Components: components, CollabMode: item.CollabMode, GroupConfig: groupConfig, RequireReport: item.RequireReport, WizardStep: item.WizardStep})
	if err != nil {
		return Experiment{}, apperr.ErrExperimentStateInvalid.WithCause(err)
	}
	return tx.loadExperiment(ctx, row)
}

// UnpublishExperiment 仅允许将已发布实验下架。
func (tx *txStore) UnpublishExperiment(ctx context.Context, tenantID, id int64) (Experiment, error) {
	row, err := tx.q.UnpublishExperiment(ctx, sqlcgen.UnpublishExperimentParams{TenantID: tenantID, ID: id})
	if err != nil {
		return Experiment{}, apperr.ErrExperimentStateInvalid.WithCause(err)
	}
	return tx.loadExperiment(ctx, row)
}

// PublishExperimentIfUnchanged 仅发布预拉取期间未被编辑的草稿版本。
func (tx *txStore) PublishExperimentIfUnchanged(ctx context.Context, tenantID, id int64, expectedUpdatedAt time.Time) (Experiment, error) {
	row, err := tx.q.PublishExperimentIfUnchanged(ctx, sqlcgen.PublishExperimentIfUnchangedParams{
		TenantID: tenantID, ID: id, ExpectedUpdatedAt: timex.RequiredTimestamptz(expectedUpdatedAt),
	})
	if err != nil {
		return Experiment{}, apperr.ErrExperimentStateInvalid.WithCause(err)
	}
	return tx.loadExperiment(ctx, row)
}

// CreateGroup 创建多人协作小组。
func (tx *txStore) CreateGroup(ctx context.Context, item ExperimentGroup) (ExperimentGroup, error) {
	row, err := tx.q.CreateExperimentGroup(ctx, sqlcgen.CreateExperimentGroupParams{ID: item.ID, TenantID: item.TenantID, ExperimentID: item.ExperimentID, Name: item.Name})
	if err != nil {
		return ExperimentGroup{}, apperr.ErrExperimentGroupInvalid.WithCause(err)
	}
	return groupFromRows(row, nil), nil
}

// GetGroup 读取小组和成员。
func (tx *txStore) GetGroup(ctx context.Context, tenantID, id int64) (ExperimentGroup, error) {
	row, err := tx.q.GetExperimentGroup(ctx, sqlcgen.GetExperimentGroupParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ExperimentGroup{}, mapLookupError(err, apperr.ErrExperimentGroupNotFound)
	}
	members, err := tx.q.ListGroupMembers(ctx, sqlcgen.ListGroupMembersParams{TenantID: tenantID, GroupID: id})
	if err != nil {
		return ExperimentGroup{}, apperr.ErrExperimentGroupInvalid.WithCause(err)
	}
	return groupFromRows(row, members), nil
}

// GetGroupForUpdate 锁住小组行,使成员变更与共享沙箱授权同步串行化。
func (tx *txStore) GetGroupForUpdate(ctx context.Context, tenantID, id int64) (ExperimentGroup, error) {
	row, err := tx.q.GetExperimentGroupForUpdate(ctx, sqlcgen.GetExperimentGroupForUpdateParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ExperimentGroup{}, mapLookupError(err, apperr.ErrExperimentGroupNotFound)
	}
	return groupFromRows(row, nil), nil
}

// ListGroupsByExperiment 按实验一次取齐全部分组及其成员,供教师编组视角使用。
// 成员按实验一次查回后在内存里按 group_id 归并,不逐组查询。
func (tx *txStore) ListGroupsByExperiment(ctx context.Context, tenantID, experimentID int64) ([]ExperimentGroup, error) {
	rows, err := tx.q.ListExperimentGroups(ctx, sqlcgen.ListExperimentGroupsParams{TenantID: tenantID, ExperimentID: experimentID})
	if err != nil {
		return nil, apperr.ErrExperimentGroupInvalid.WithCause(err)
	}
	memberRows, err := tx.q.ListGroupMembersByExperiment(ctx, sqlcgen.ListGroupMembersByExperimentParams{TenantID: tenantID, ExperimentID: experimentID})
	if err != nil {
		return nil, apperr.ErrExperimentGroupInvalid.WithCause(err)
	}
	byGroup := make(map[int64][]sqlcgen.GroupMember, len(rows))
	for _, member := range memberRows {
		byGroup[member.GroupID] = append(byGroup[member.GroupID], member)
	}
	out := make([]ExperimentGroup, 0, len(rows))
	for _, row := range rows {
		out = append(out, groupFromRows(row, byGroup[row.ID]))
	}
	return out, nil
}

// ListGroupMembers 查询小组成员列表。
func (tx *txStore) ListGroupMembers(ctx context.Context, tenantID, groupID int64) ([]GroupMember, error) {
	rows, err := tx.q.ListGroupMembers(ctx, sqlcgen.ListGroupMembersParams{TenantID: tenantID, GroupID: groupID})
	if err != nil {
		return nil, apperr.ErrExperimentGroupInvalid.WithCause(err)
	}
	out := make([]GroupMember, 0, len(rows))
	for _, row := range rows {
		out = append(out, groupMemberFromRow(row))
	}
	return out, nil
}

// GetGroupMember 读取单个小组成员。
func (tx *txStore) GetGroupMember(ctx context.Context, tenantID, groupID, studentID int64) (GroupMember, error) {
	row, err := tx.q.GetGroupMember(ctx, sqlcgen.GetGroupMemberParams{TenantID: tenantID, GroupID: groupID, StudentID: studentID})
	if err != nil {
		return GroupMember{}, apperr.ErrExperimentGroupMemberDenied.WithCause(err)
	}
	return groupMemberFromRow(row), nil
}

// ListStudentLatestInstancesForExperiments 批量返回学生在给定实验集合中最近一次实验的进度,键为实验 ID;
// 小组实验看学生所在小组的实验,从没开始过的实验不在结果里。
func (tx *txStore) ListStudentLatestInstancesForExperiments(ctx context.Context, tenantID, studentID int64, experimentIDs []int64) (map[int64]StudentExperimentProgressDTO, error) {
	out := map[int64]StudentExperimentProgressDTO{}
	if len(experimentIDs) == 0 {
		return out, nil
	}
	rows, err := tx.q.ListStudentLatestInstancesForExperiments(ctx, sqlcgen.ListStudentLatestInstancesForExperimentsParams{TenantID: tenantID, StudentID: studentID, ExperimentIds: experimentIDs})
	if err != nil {
		return nil, err
	}
	instanceIDs := make([]int64, 0, len(rows))
	for _, row := range rows {
		if row.FinishedAt.Valid {
			instanceIDs = append(instanceIDs, row.InstanceID)
		}
	}
	scores, err := tx.instanceScores(ctx, tenantID, instanceIDs)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ExperimentID] = StudentExperimentProgressDTO{Status: row.Status, Score: scores[row.InstanceID], PassedCheckpoints: row.PassedCheckpoints}
	}
	return out, nil
}

// ListStudentGroupsForExperiments 批量返回学生在给定实验集合中所属的小组,键为实验 ID、值为小组 ID。
func (tx *txStore) ListStudentGroupsForExperiments(ctx context.Context, tenantID, studentID int64, experimentIDs []int64) (map[int64]int64, error) {
	if len(experimentIDs) == 0 {
		return map[int64]int64{}, nil
	}
	rows, err := tx.q.ListStudentGroupsForExperiments(ctx, sqlcgen.ListStudentGroupsForExperimentsParams{TenantID: tenantID, StudentID: studentID, ExperimentIds: experimentIDs})
	if err != nil {
		return nil, apperr.ErrExperimentGroupInvalid.WithCause(err)
	}
	out := make(map[int64]int64, len(rows))
	for _, row := range rows {
		out[row.ExperimentID] = row.GroupID
	}
	return out, nil
}

// UpsertGroupMember 新增或更新小组成员角色。
func (tx *txStore) UpsertGroupMember(ctx context.Context, item GroupMember) (GroupMember, error) {
	row, err := tx.q.UpsertGroupMember(ctx, sqlcgen.UpsertGroupMemberParams{TenantID: item.TenantID, GroupID: item.GroupID, StudentID: item.StudentID, Role: item.Role})
	if err != nil {
		return GroupMember{}, apperr.ErrExperimentGroupInvalid.WithCause(err)
	}
	return groupMemberFromRow(row), nil
}

// DeleteGroupMember 移除小组成员;删除不存在的成员按幂等成功处理。
func (tx *txStore) DeleteGroupMember(ctx context.Context, tenantID, groupID, studentID int64) error {
	if err := tx.q.DeleteGroupMember(ctx, sqlcgen.DeleteGroupMemberParams{TenantID: tenantID, GroupID: groupID, StudentID: studentID}); err != nil {
		return apperr.ErrExperimentGroupInvalid.WithCause(err)
	}
	return nil
}

// LockInstanceCreation 锁定同一实验实例创建键,保证幂等检查和创建处于同一事务序列。
func (tx *txStore) LockInstanceCreation(ctx context.Context, lockKey int64) error {
	return tx.q.LockInstanceCreation(ctx, lockKey)
}

// GetActiveGroupInstance 查询小组当前共享实例。
func (tx *txStore) GetActiveGroupInstance(ctx context.Context, tenantID, experimentID, groupID int64) (ExperimentInstance, error) {
	lockedID, err := tx.q.GetActiveGroupInstance(ctx, sqlcgen.GetActiveGroupInstanceParams{TenantID: tenantID, ExperimentID: experimentID, GroupID: pgtypex.Int8(groupID)})
	if err != nil {
		return ExperimentInstance{}, err
	}
	return tx.GetInstance(ctx, tenantID, lockedID)
}

func (tx *txStore) ListGroupInstanceSources(ctx context.Context, tenantID, groupID int64) ([]string, error) {
	rows, err := tx.q.ListGroupInstanceSources(ctx, sqlcgen.ListGroupInstanceSourcesParams{TenantID: tenantID, GroupID: pgtypex.Int8(groupID)})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, InstanceSourceRef(row.ID, timex.FromTimestamptz(row.StartedAt).UTC().Year()))
	}
	return out, nil
}

func (tx *txStore) GetEntryInstance(ctx context.Context, tenantID, experimentID, ownerID, groupID int64) (ExperimentInstance, error) {
	lockedID, err := tx.q.GetEntryInstance(ctx, sqlcgen.GetEntryInstanceParams{TenantID: tenantID, ExperimentID: experimentID, OwnerAccountID: ownerID, GroupID: pgtypex.Int8(groupID)})
	if err != nil {
		return ExperimentInstance{}, err
	}
	return tx.GetInstance(ctx, tenantID, lockedID)
}

// CreateInstance 创建实验实例控制记录。
func (tx *txStore) CreateInstance(ctx context.Context, item ExperimentInstance) (ExperimentInstance, error) {
	row, err := tx.q.CreateExperimentInstance(ctx, sqlcgen.CreateExperimentInstanceParams{ID: item.ID, TenantID: item.TenantID, ExperimentID: item.ExperimentID, OwnerAccountID: item.OwnerAccountID, GroupID: pgtypex.Int8(item.GroupID), GenerationID: item.GenerationID, StartedAt: timex.RequiredTimestamptz(item.StartedAt)})
	if err != nil {
		return ExperimentInstance{}, apperr.ErrExperimentInstanceInvalid.WithCause(err)
	}
	return tx.instanceWithScore(ctx, row)
}

// GetInstance 读取实验实例。
func (tx *txStore) GetInstance(ctx context.Context, tenantID, id int64) (ExperimentInstance, error) {
	row, err := tx.q.GetExperimentInstance(ctx, sqlcgen.GetExperimentInstanceParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ExperimentInstance{}, mapLookupError(err, apperr.ErrExperimentInstanceNotFound)
	}
	return tx.instanceWithScore(ctx, row)
}

// GetInstanceForUpdate 先取得行锁，再用新语句快照读取明细汇总，避免等待期间的旧分数。
func (tx *txStore) GetInstanceForUpdate(ctx context.Context, tenantID, id int64) (ExperimentInstance, error) {
	lockedID, err := tx.q.GetExperimentInstanceForUpdate(ctx, sqlcgen.GetExperimentInstanceForUpdateParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ExperimentInstance{}, mapLookupError(err, apperr.ErrExperimentInstanceNotFound)
	}
	return tx.GetInstance(ctx, tenantID, lockedID)
}

// GetInstanceBySourceRef 按实例身份定位并核对完整来源，拒绝伪造年份。
func (tx *txStore) GetInstanceBySourceRef(ctx context.Context, tenantID int64, sourceRef string) (ExperimentInstance, error) {
	id, valid := instanceIDFromSourceRef(sourceRef)
	if !valid {
		return ExperimentInstance{}, apperr.ErrExperimentInstanceNotFound
	}
	inst, err := tx.GetInstance(ctx, tenantID, id)
	if err != nil {
		return ExperimentInstance{}, err
	}
	if inst.SourceRef != sourceRef {
		return ExperimentInstance{}, apperr.ErrExperimentInstanceNotFound
	}
	return inst, nil
}

// UpdateInstanceResources 保存实例已创建的 M2/M4 引用。
func (tx *txStore) UpdateInstanceResources(ctx context.Context, tenantID, id, generationID int64, sandboxes []SandboxRef, sims []SimSessionRef, status int16) (ExperimentInstance, error) {
	if generationID <= 0 {
		return ExperimentInstance{}, apperr.ErrExperimentInstanceInvalid
	}
	sandboxRaw, err := jsonx.AnyBytes(sandboxes, apperr.ErrExperimentInstanceInvalid)
	if err != nil {
		return ExperimentInstance{}, err
	}
	simRaw, err := jsonx.AnyBytes(sims, apperr.ErrExperimentInstanceInvalid)
	if err != nil {
		return ExperimentInstance{}, err
	}
	row, err := tx.q.UpdateInstanceResources(ctx, sqlcgen.UpdateInstanceResourcesParams{TenantID: tenantID, ID: id, GenerationID: generationID, SandboxRefs: sandboxRaw, SimSessionRefs: simRaw, Status: status})
	if err != nil {
		return ExperimentInstance{}, apperr.ErrExperimentInstanceStateInvalid.WithCause(err)
	}
	return tx.instanceWithScore(ctx, row)
}

// SetInstanceStatus 保存实例状态。
func (tx *txStore) SetInstanceStatus(ctx context.Context, tenantID, id int64, status int16) (ExperimentInstance, error) {
	row, err := tx.q.SetInstanceStatus(ctx, sqlcgen.SetInstanceStatusParams{TenantID: tenantID, ID: id, Status: status})
	if err != nil {
		return ExperimentInstance{}, apperr.ErrExperimentInstanceStateInvalid.WithCause(err)
	}
	return tx.instanceWithScore(ctx, row)
}

// FinishInstance 写入完成事实，并返回当前明细的精确汇总。
func (tx *txStore) FinishInstance(ctx context.Context, tenantID, id int64) (ExperimentInstance, error) {
	row, err := tx.q.FinishExperimentInstance(ctx, sqlcgen.FinishExperimentInstanceParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ExperimentInstance{}, apperr.ErrExperimentScoreInvalid.WithCause(err)
	}
	return tx.instanceWithScore(ctx, row)
}

// TouchInstance 刷新实例活跃时间。
func (tx *txStore) TouchInstance(ctx context.Context, tenantID, id int64) (ExperimentInstance, error) {
	row, err := tx.q.TouchExperimentInstance(ctx, sqlcgen.TouchExperimentInstanceParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ExperimentInstance{}, mapLookupError(err, apperr.ErrExperimentInstanceNotFound)
	}
	return tx.instanceWithScore(ctx, row)
}

func (tx *txStore) ExpireUnboundInstanceCreations(ctx context.Context, timeoutSeconds int64, limit int32) ([]instanceKey, error) {
	rows, err := tx.q.ExpireUnboundInstanceCreationsAcrossTenants(ctx, sqlcgen.ExpireUnboundInstanceCreationsAcrossTenantsParams{CreateTimeoutSeconds: timeoutSeconds, BatchLimit: limit})
	if err != nil {
		return nil, apperr.ErrExperimentRecycleFailed.WithCause(err)
	}
	out := make([]instanceKey, 0, len(rows))
	for _, row := range rows {
		out = append(out, instanceKey{tenantID: row.TenantID, instanceID: row.ID})
	}
	return out, nil
}

// ClaimRecyclableInstances 跨租户认领需要回收的 M7 自有实例。
func (tx *txStore) ClaimRecyclableInstances(ctx context.Context, pausedTimeoutSeconds, idleTimeoutSeconds int, limit int32) ([]instanceRecycleCandidate, error) {
	rows, err := tx.q.ClaimRecyclableInstancesAcrossTenants(ctx, sqlcgen.ClaimRecyclableInstancesAcrossTenantsParams{Column1: fmt.Sprintf("%d", pausedTimeoutSeconds), Column2: fmt.Sprintf("%d", idleTimeoutSeconds), Limit: limit})
	if err != nil {
		return nil, apperr.ErrExperimentRecycleFailed.WithCause(err)
	}
	out := make([]instanceRecycleCandidate, 0, len(rows))
	for _, row := range rows {
		out = append(out, instanceRecycleCandidate{ID: row.ID, TenantID: row.TenantID, GenerationID: row.GenerationID, Status: row.Status, LastActiveAt: timex.FromTimestamptz(row.LastActiveAt)})
	}
	return out, nil
}

// ListLiveInstancesByCourse 列出课程下仍占用引擎资源的实例,供课程结束级联回收。
func (tx *txStore) ListLiveInstancesByCourse(ctx context.Context, tenantID, courseID int64) ([]instanceRecycleCandidate, error) {
	rows, err := tx.q.ListLiveInstancesByCourse(ctx, sqlcgen.ListLiveInstancesByCourseParams{TenantID: tenantID, CourseID: pgtypex.Int8(courseID)})
	if err != nil {
		return nil, apperr.ErrExperimentRecycleFailed.WithCause(err)
	}
	out := make([]instanceRecycleCandidate, 0, len(rows))
	for _, row := range rows {
		out = append(out, instanceRecycleCandidate{ID: row.ID, TenantID: row.TenantID, GenerationID: row.GenerationID, Status: row.Status, LastActiveAt: timex.FromTimestamptz(row.LastActiveAt)})
	}
	return out, nil
}

// ListTeacherInstances 查询教师可见的活跃实例及全量总数。
func (tx *txStore) ListTeacherInstances(ctx context.Context, tenantID, teacherID int64, status int16, page, size int) ([]ExperimentInstance, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListTeacherInstances(ctx, sqlcgen.ListTeacherInstancesParams{TenantID: tenantID, TeacherID: teacherID, Status: status, PageLimit: limit, PageOffset: offset})
	if err != nil {
		return nil, 0, apperr.ErrExperimentInvalid.WithCause(err)
	}
	out := make([]ExperimentInstance, 0, len(rows))
	for _, row := range rows {
		item, err := instanceFromRow(row)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	instanceIDs := make([]int64, 0, len(out))
	for _, item := range out {
		if item.isSettled() {
			instanceIDs = append(instanceIDs, item.ID)
		}
	}
	scores, err := tx.instanceScores(ctx, tenantID, instanceIDs)
	if err != nil {
		return nil, 0, err
	}
	for i := range out {
		out[i].Score = scores[out[i].ID]
	}
	total, err := tx.q.CountTeacherInstances(ctx, sqlcgen.CountTeacherInstancesParams{TenantID: tenantID, TeacherID: teacherID, Status: status})
	if err != nil {
		return nil, 0, apperr.ErrExperimentInvalid.WithCause(err)
	}
	return out, total, nil
}

// UpsertCheckpoint 新增或更新检查点结果。
func (tx *txStore) UpsertCheckpoint(ctx context.Context, item CheckpointResult) (CheckpointResult, error) {
	if item.BindingOutput == nil {
		item.BindingOutput = map[string]any{}
	}
	bindingOutput, err := jsonx.AnyBytes(item.BindingOutput, apperr.ErrExperimentCheckpointInvalid)
	if err != nil {
		return CheckpointResult{}, err
	}
	judgeTaskID := pgtypex.Int8When(0, false)
	if item.JudgeTaskRef != "" {
		id, ok := ids.Parse(item.JudgeTaskRef)
		if !ok {
			return CheckpointResult{}, apperr.ErrExperimentCheckpointInvalid
		}
		judgeTaskID = pgtypex.Int8(id)
	}
	row, err := tx.q.UpsertCheckpointResult(ctx, sqlcgen.UpsertCheckpointResultParams{SubmissionID: item.SubmissionID, TenantID: item.TenantID, InstanceID: item.InstanceID, CheckpointID: item.CheckpointID, JudgeTaskID: judgeTaskID, Passed: item.Passed, Column7: fmt.Sprintf("%.2f", item.Score), DetailRef: pgtypex.Text(item.DetailRef), BindingOutput: bindingOutput})
	if db.IsNoRows(err) {
		return CheckpointResult{}, apperr.ErrExperimentInstanceStateInvalid.WithCause(err)
	}
	if err != nil {
		return CheckpointResult{}, apperr.ErrExperimentCheckpointInvalid.WithCause(err)
	}
	return checkpointFromUpsertRow(row)
}

// ListCheckpoints 查询实例检查点结果。
func (tx *txStore) ListCheckpoints(ctx context.Context, tenantID, instanceID int64) ([]CheckpointResult, error) {
	rows, err := tx.q.ListCheckpointResults(ctx, sqlcgen.ListCheckpointResultsParams{TenantID: tenantID, InstanceID: instanceID})
	if err != nil {
		return nil, apperr.ErrExperimentCheckpointInvalid.WithCause(err)
	}
	out := make([]CheckpointResult, 0, len(rows))
	for _, row := range rows {
		item, err := checkpointFromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// UpsertReport 保存学生实验报告引用。
func (tx *txStore) UpsertReport(ctx context.Context, item ExperimentReport) (ExperimentReport, error) {
	row, err := tx.q.UpsertExperimentReport(ctx, sqlcgen.UpsertExperimentReportParams{TenantID: item.TenantID, InstanceID: item.InstanceID, StudentID: item.StudentID, ContentRef: item.ContentRef})
	if err != nil {
		return ExperimentReport{}, apperr.ErrExperimentReportInvalid.WithCause(err)
	}
	return reportFromUpsertRow(row), nil
}

// GradeReport 保存教师报告批改分和评语。
func (tx *txStore) GradeReport(ctx context.Context, tenantID, instanceID, studentID int64, score float64, comment string) (ExperimentReport, error) {
	row, err := tx.q.GradeExperimentReport(ctx, sqlcgen.GradeExperimentReportParams{TenantID: tenantID, InstanceID: instanceID, StudentID: studentID, Column4: fmt.Sprintf("%.2f", score), Comment: pgtypex.Text(comment)})
	if err != nil {
		return ExperimentReport{}, mapLookupError(err, apperr.ErrExperimentReportNotFound)
	}
	return reportFromGradeRow(row), nil
}

// GetReportByInstanceStudent 读取当前学生在指定实例下提交的报告。
func (tx *txStore) GetReportByInstanceStudent(ctx context.Context, tenantID, instanceID, studentID int64) (ExperimentReport, error) {
	row, err := tx.q.GetExperimentReportByInstanceStudent(ctx, sqlcgen.GetExperimentReportByInstanceStudentParams{TenantID: tenantID, InstanceID: instanceID, StudentID: studentID})
	if err != nil {
		return ExperimentReport{}, mapLookupError(err, apperr.ErrExperimentReportNotFound)
	}
	return ExperimentReport{TenantID: row.TenantID, InstanceID: row.InstanceID, StudentID: row.StudentID, ContentRef: row.ContentRef, ManualScore: row.ManualScore, Comment: pgtypex.TextValue(row.Comment), Status: row.Status, SubmittedAt: timex.FromTimestamptz(row.SubmittedAt)}, nil
}

// CountExperimentsByStatus 按状态聚合教师实验列表(套用课程与关键词,不套用状态)。
func (tx *txStore) CountExperimentsByStatus(ctx context.Context, tenantID, courseID int64, keyword string) ([]statusCount, error) {
	rows, err := tx.q.CountExperimentsByStatus(ctx, sqlcgen.CountExperimentsByStatusParams{TenantID: tenantID, CourseID: courseID, Keyword: keyword})
	if err != nil {
		return nil, apperr.ErrExperimentInvalid.WithCause(err)
	}
	out := make([]statusCount, 0, len(rows))
	for _, row := range rows {
		out = append(out, statusCount{Status: row.Status, Count: row.Count})
	}
	return out, nil
}

// CountReportsByStatus 按批改状态聚合一个实验的报告。
func (tx *txStore) CountReportsByStatus(ctx context.Context, tenantID, experimentID int64) ([]statusCount, error) {
	rows, err := tx.q.CountExperimentReportsByStatus(ctx, sqlcgen.CountExperimentReportsByStatusParams{TenantID: tenantID, ExperimentID: experimentID})
	if err != nil {
		return nil, apperr.ErrExperimentReportInvalid.WithCause(err)
	}
	out := make([]statusCount, 0, len(rows))
	for _, row := range rows {
		out = append(out, statusCount{Status: row.Status, Count: row.Count})
	}
	return out, nil
}

// CountTeacherInstancesByStatus 按状态聚合教学监控的实验环境(范围同 ListTeacherInstances)。
func (tx *txStore) CountTeacherInstancesByStatus(ctx context.Context, tenantID, teacherID int64) ([]statusCount, error) {
	rows, err := tx.q.CountTeacherInstancesByStatus(ctx, sqlcgen.CountTeacherInstancesByStatusParams{TenantID: tenantID, TeacherID: teacherID})
	if err != nil {
		return nil, apperr.ErrExperimentInvalid.WithCause(err)
	}
	out := make([]statusCount, 0, len(rows))
	for _, row := range rows {
		out = append(out, statusCount{Status: row.Status, Count: row.Count})
	}
	return out, nil
}

// ListReports 查询实验报告分页。
// status 传 0 表示不按批改状态过滤;总数按同一条件计,与列表同口径。
func (tx *txStore) ListReports(ctx context.Context, tenantID, experimentID int64, status int16, page, size int) ([]ExperimentReport, int64, error) {
	limit, offset := pagex.LimitOffset(page, size)
	rows, err := tx.q.ListExperimentReports(ctx, sqlcgen.ListExperimentReportsParams{TenantID: tenantID, ExperimentID: experimentID, Status: status, Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, apperr.ErrExperimentReportInvalid.WithCause(err)
	}
	total, err := tx.q.CountExperimentReports(ctx, sqlcgen.CountExperimentReportsParams{TenantID: tenantID, ExperimentID: experimentID, Status: status})
	if err != nil {
		return nil, 0, apperr.ErrExperimentReportInvalid.WithCause(err)
	}
	out := make([]ExperimentReport, 0, len(rows))
	for _, row := range rows {
		out = append(out, reportFromListRow(row))
	}
	return out, total, nil
}

func (tx *txStore) instanceWithScore(ctx context.Context, row sqlcgen.ExperimentInstance) (ExperimentInstance, error) {
	item, err := instanceFromRow(row)
	if err != nil {
		return ExperimentInstance{}, err
	}
	if item.isSettled() {
		item.Score, err = tx.SumScores(ctx, item.TenantID, item.ID)
		if err != nil {
			return ExperimentInstance{}, err
		}
	}
	return item, nil
}

func (tx *txStore) instanceScores(ctx context.Context, tenantID int64, instanceIDs []int64) (map[int64]float64, error) {
	out := make(map[int64]float64, len(instanceIDs))
	if len(instanceIDs) == 0 {
		return out, nil
	}
	rows, err := tx.q.ListInstanceScores(ctx, sqlcgen.ListInstanceScoresParams{TenantID: tenantID, InstanceIds: instanceIDs})
	if err != nil {
		return nil, apperr.ErrExperimentScoreInvalid.WithCause(err)
	}
	for _, row := range rows {
		out[row.InstanceID] = row.Score
	}
	return out, nil
}

// SumScores 汇总检查点和已批改报告得分。
func (tx *txStore) SumScores(ctx context.Context, tenantID, instanceID int64) (float64, error) {
	score, err := tx.q.SumInstanceScores(ctx, sqlcgen.SumInstanceScoresParams{TenantID: tenantID, InstanceID: instanceID})
	if err != nil {
		return 0, apperr.ErrExperimentScoreInvalid.WithCause(err)
	}
	return score, nil
}

// Stats 返回租户或课程维度实验统计。
func (tx *txStore) Stats(ctx context.Context, tenantID, courseID int64) (ExperimentStatsSnapshot, error) {
	row, err := tx.q.ExperimentStats(ctx, sqlcgen.ExperimentStatsParams{TenantID: tenantID, Column2: courseID})
	if err != nil {
		return ExperimentStatsSnapshot{}, apperr.ErrExperimentInvalid.WithCause(err)
	}
	return ExperimentStatsSnapshot{ExperimentCount: row.ExperimentCount, ActiveInstanceCount: row.ActiveInstanceCount}, nil
}

// CreateExperimentEventOutbox 与业务变更同事务保存事件，得分修订由唯一SQL生成。
func (tx *txStore) CreateExperimentEventOutbox(ctx context.Context, item ExperimentEventOutbox) (ExperimentEventOutbox, error) {
	subject, err := experimentEventSubjectCode(item.Subject)
	if err != nil {
		return ExperimentEventOutbox{}, apperr.ErrExperimentEventFailed.WithCause(err)
	}
	row, err := tx.q.CreateExperimentEventOutbox(ctx, sqlcgen.CreateExperimentEventOutboxParams{ID: item.ID, TenantID: item.TenantID, ExperimentID: item.ExperimentID, AggregateID: item.AggregateID, EventRevision: item.EventRevision, Subject: subject, Payload: item.Payload})
	if err != nil {
		return ExperimentEventOutbox{}, apperr.ErrExperimentEventFailed.WithCause(err)
	}
	return experimentEventOutbox(row)
}

// ClaimPendingExperimentEventOutbox 跨租户领取待发布、失败待重试或卡住超时的得分事件。
func (tx *txStore) ClaimPendingExperimentEventOutbox(ctx context.Context, limit, maxAttempts int32, staleBefore, leaseUntil time.Time) ([]ExperimentEventOutbox, error) {
	leaseToken, err := pkgcrypto.RandomToken(48)
	if err != nil {
		return nil, apperr.ErrExperimentEventFailed.WithCause(err)
	}
	rows, err := tx.q.ClaimPendingExperimentEventOutbox(ctx, sqlcgen.ClaimPendingExperimentEventOutboxParams{LeaseToken: leaseToken, LeaseUntil: timex.RequiredTimestamptz(leaseUntil), StaleBefore: timex.RequiredTimestamptz(staleBefore), PageLimit: limit, MaxAttempts: maxAttempts})
	if err != nil {
		return nil, apperr.ErrExperimentEventFailed.WithCause(err)
	}
	out := make([]ExperimentEventOutbox, 0, len(rows))
	for _, row := range rows {
		item, err := experimentEventOutbox(row)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// MarkExperimentEventOutboxPublished 标记得分事件投递成功。
func (tx *txStore) MarkExperimentEventOutboxPublished(ctx context.Context, tenantID, id int64, leaseToken string) (ExperimentEventOutbox, error) {
	row, err := tx.q.MarkExperimentEventOutboxPublished(ctx, sqlcgen.MarkExperimentEventOutboxPublishedParams{TenantID: tenantID, ID: id, LeaseToken: leaseToken})
	if err != nil {
		return ExperimentEventOutbox{}, apperr.ErrExperimentEventFailed.WithCause(err)
	}
	return experimentEventOutbox(row)
}

// MarkExperimentEventOutboxFailed 标记得分事件投递失败并保留脱敏原因。
func (tx *txStore) MarkExperimentEventOutboxFailed(ctx context.Context, tenantID, id int64, reason, leaseToken string) (ExperimentEventOutbox, error) {
	row, err := tx.q.MarkExperimentEventOutboxFailed(ctx, sqlcgen.MarkExperimentEventOutboxFailedParams{TenantID: tenantID, ID: id, LastError: pgtypex.Text(reason), LeaseToken: leaseToken})
	if err != nil {
		return ExperimentEventOutbox{}, apperr.ErrExperimentEventFailed.WithCause(err)
	}
	return experimentEventOutbox(row)
}

// HasPendingInstanceReports 区分待批改报告和已经评分为零的报告。
func (tx *txStore) HasPendingInstanceReports(ctx context.Context, tenantID, instanceID int64) (bool, error) {
	return tx.q.HasPendingInstanceReports(ctx, sqlcgen.HasPendingInstanceReportsParams{TenantID: tenantID, InstanceID: instanceID})
}
