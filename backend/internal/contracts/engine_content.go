// contracts 定义第 1 层题库与模板中心对外暴露的内容读取、判题配置与系统导入契约。
package contracts

import "context"

const (
	// ContentTypeTheoryQuestion 表示 M5 理论题,供跨模块契约判型。
	ContentTypeTheoryQuestion int16 = 3
)

// ContentItemRef 是业务模块锁定内容版本时使用的稳定引用。
type ContentItemRef struct {
	ItemCode    string `json:"item_code"`
	ItemVersion string `json:"item_version"`
}

// ContentReferenceReadService 只读取同租户的确切版本身份，不返回正文或答案。
// 借用同库同租户普通事务；维护上下文使用独立普通租户读取。
type ContentReferenceReadService interface {
	ResolveContentReferences(context.Context, int64, []ContentItemRef) (map[ContentItemRef]int64, error)
	ReadContentReferences(context.Context, int64, []int64) (map[int64]ContentItemRef, error)
}

// ContentClonePlan 隐藏正文，只返回新引用及由 M5 持有的目标保存、对象补偿操作。
// 准备失败仍返回部分计划且 Save 为空；调用方登记非空 Discard 并统一补偿。Discard 沿用传入 context。
type ContentClonePlan struct {
	Refs    map[ContentItemRef]ContentItemRef
	Save    func(context.Context) error
	Discard func(context.Context) error
}

// ContentCloneService 仅供已完成课程锁内授权的 M6/M7 复制依赖，调用前结束来源事务。
// Save 必须借用同数据库、同目标租户普通事务；调用方只在未尝试提交时 Discard。
type ContentCloneService interface {
	PrepareContentClone(ctx context.Context, sourceTenantID int64, refs []ContentItemRef) (ContentClonePlan, error)
}

// ContentItemSnapshot 是 M5 对外输出的题面或全量内容快照。
type ContentItemSnapshot struct {
	ItemCode        string         `json:"item_code"`
	ItemVersion     string         `json:"item_version"`
	Type            int16          `json:"type"`
	Title           string         `json:"title"`
	Difficulty      int16          `json:"difficulty"`
	Visibility      int16          `json:"visibility"`
	Tags            []string       `json:"tags"`
	KnowledgePoints []string       `json:"knowledge_points"`
	Body            map[string]any `json:"body"`
	VersionHash     string         `json:"version_hash"`
	Status          int16          `json:"status"`
}

// ContentJudgeSpec 是 M5 提供给 M3 的黑盒判题配置快照。
type ContentJudgeSpec struct {
	ItemCode    string         `json:"item_code"`
	ItemVersion string         `json:"item_version"`
	JudgerCode  string         `json:"judger_code"`
	MaxScore    int32          `json:"max_score"`
	SuiteRef    string         `json:"suite_ref"`
	Expectation map[string]any `json:"expectation"`
	VersionHash string         `json:"version_hash"`
}

// ContentSystemImportRequest 是系统或外部源固化内容时的内部请求。
type ContentSystemImportRequest struct {
	TenantID         int64          `json:"tenant_id"`
	Code             string         `json:"code"`
	Version          string         `json:"version"`
	Type             int16          `json:"type"`
	Title            string         `json:"title"`
	CategoryID       int64          `json:"category_id"`
	Difficulty       int16          `json:"difficulty"`
	Tags             []string       `json:"tags"`
	KnowledgePoints  []string       `json:"knowledge_points"`
	AuthorID         int64          `json:"author_id"`
	AuthorType       int16          `json:"author_type"`
	Visibility       int16          `json:"visibility"`
	Body             map[string]any `json:"body"`
	SensitiveFields  []string       `json:"sensitive_fields"`
	AutoPublish      bool           `json:"auto_publish"`
	SystemImportNote map[string]any `json:"system_import_note"`
}

// ContentFaceReader 只返回已剥除答案、flag、判题配置和测试用例的题面。
type ContentFaceReader interface {
	GetContentFace(ctx context.Context, tenantID int64, ref ContentItemRef) (ContentItemSnapshot, error)
}

// ContentBatchFaceReader 批量读取题面,供需要按页或整卷展开的消费者使用。
type ContentBatchFaceReader interface {
	BatchGetContentFace(ctx context.Context, tenantID int64, refs []ContentItemRef) ([]ContentItemSnapshot, error)
}

// ContentFullReader 仅允许受控的内部执行或教师作者路径读取全量内容。
type ContentFullReader interface {
	GetContentFull(ctx context.Context, tenantID int64, ref ContentItemRef) (ContentItemSnapshot, error)
}

// ContentUsageRefWriter 是内容引用集合唯一写入口;使用次数由引用集合统计。
type ContentUsageRefWriter interface {
	ReplaceUsageRefs(ctx context.Context, tenantID int64, sourceScope, sourceRef string, refs []ContentItemRef) error
}

// TeachingContentService 是 M6 实际需要的题面读取与作业引用写入能力。
type TeachingContentService interface {
	ContentFaceReader
	ContentUsageRefWriter
}

// ExperimentContentService 是 M7 实际需要的题面、批量题面与引用写入能力。
type ExperimentContentService interface {
	ContentFaceReader
	ContentBatchFaceReader
	ContentUsageRefWriter
}

// ContestContentService 是 M8 实际需要的题面、受控全量读取与引用写入能力。
type ContestContentService interface {
	ContentFaceReader
	ContentFullReader
	ContentUsageRefWriter
}

// ContentJudgeReadService 是 M5 对 M3 判题路径暴露的只读判题配置契约。
//
// 硬约束:该契约只供判题服务在隔离执行路径读取黑盒判题配置,不得把返回的 expectation、suite_ref 或 judge_config 派生内容回传给学生端。
type ContentJudgeReadService interface {
	// GetJudgeSpec 按租户与锁定版本读取判题配置与答案快照,强制保留多租户边界。
	GetJudgeSpec(ctx context.Context, tenantID int64, itemCode, itemVersion string) (ContentJudgeSpec, error)
}

// ContentImportService 是 M5 对 M8 等内部模块暴露的系统建题契约。
//
// 硬约束:调用方必须使用服务端已验签的租户上下文,请求体 TenantID 只能为空或与上下文一致;AuthorType 只能是系统或外部源,不得伪装教师来源。
type ContentImportService interface {
	// SystemImportContent 固化自包含题目；完全相同的重复导入返回原内容，不覆盖不同内容。
	SystemImportContent(ctx context.Context, req ContentSystemImportRequest) (ContentItemSnapshot, error)
}
