package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// GraphStore 是探索图的持久化接口：只含通用图操作（节点、边、查询、变更集），
// 不含业务语义——目标收敛、复现门晋升等由上层 explorationgraph 组合实现。
//
// 实现：framework/persistence/postgres（生产唯一后端）、framework/persistence/memory（单测替身）。
type GraphStore interface {
	// ========================================
	// 节点操作
	// ========================================

	// CreateNode 创建新节点
	CreateNode(ctx context.Context, node *GraphNode) error

	// GetNode 获取节点（不存在返回 ErrGraphNodeNotFound）
	GetNode(ctx context.Context, id string) (*GraphNode, error)

	// UpdateNode 更新节点（部分更新）
	UpdateNode(ctx context.Context, id string, update GraphNodeUpdate) error

	// DeleteNode 删除节点（及其所有边）
	DeleteNode(ctx context.Context, id string) error

	// ListNodes 查询节点列表
	ListNodes(ctx context.Context, query GraphNodeQuery) ([]*GraphNode, error)

	// CreateNodeWithEdges 在单个事务内创建节点及其关联边：
	// 任一写入失败则整体回滚，不留"节点在、边不在"的半一致态。
	// edges 中的边引用该节点或图中已存在的节点。
	CreateNodeWithEdges(ctx context.Context, node *GraphNode, edges []*GraphEdge) error

	// ApplyChangeSet 在单个事务内应用变更集：先校验版本前置，再建节点，逐条执行
	// 条件状态迁移，然后合并元数据批注，最后建边。版本前置不成立返回
	// ErrVersionMismatch，排他前置不成立返回 ErrGraphNodeChanged；任一迁移的前置状态
	// 不成立、或一次性批注的键已存在，返回 ErrGraphStateConflict；前置或批注的节点不存在返回 ErrGraphNodeNotFound；任一写入
	// 失败返回对应错误——各种情况都整体回滚，图上不留部分生效的变更。
	ApplyChangeSet(ctx context.Context, changes GraphChangeSet) error

	// ========================================
	// 边操作
	// ========================================

	// CreateEdge 创建边（幂等：重复创建不报错）
	CreateEdge(ctx context.Context, edge *GraphEdge) error

	// ListEdges 查询边列表
	ListEdges(ctx context.Context, query GraphEdgeQuery) ([]*GraphEdge, error)

	// DeleteEdge 删除边
	DeleteEdge(ctx context.Context, from, to, relation string) error
}

// GraphNode 是图节点的通用表示。
type GraphNode struct {
	// ID 是节点的唯一标识符（UUID）
	ID string `json:"id"`

	// TaskID 是节点所属任务（归属维度，必填）
	TaskID string `json:"task_id"`

	// Kind 是节点类型（如 "action", "hypothesis", "finding"）
	Kind string `json:"kind"`

	// Content 是节点的业务数据（JSON）
	Content json.RawMessage `json:"content"`

	// Metadata 是节点的元数据（任意 key-value）
	Metadata map[string]interface{} `json:"metadata,omitempty"`

	// State 是节点状态（如 "open", "running", "completed"）
	State string `json:"state,omitempty"`

	// CreatedAt 是创建时间
	CreatedAt time.Time `json:"created_at"`

	// UpdatedAt 是更新时间
	UpdatedAt time.Time `json:"updated_at"`

	// Version 是乐观锁版本号（每次更新自增）
	Version int64 `json:"version"`
}

// GraphEdge 是图边的通用表示。
type GraphEdge struct {
	// TaskID 是边所属任务的标识（边的归属维度，用于任务级查询）
	TaskID string `json:"task_id"`

	// From 是起始节点 ID
	From string `json:"from"`

	// To 是目标节点 ID
	To string `json:"to"`

	// Relation 是边的关系类型（取值由探索图包定义）
	Relation string `json:"relation"`

	// Metadata 是边的元数据（可选）
	Metadata map[string]interface{} `json:"metadata,omitempty"`

	// CreatedAt 是创建时间
	CreatedAt time.Time `json:"created_at"`
}

// GraphChangeSet 是一组必须整体生效的图写入：同一个决策产生的新节点、
// 节点的状态迁移与元数据批注，以及连接它们的边。迁移、批注与边都可以作用于
// 本变更集的新节点（新节点最先生效）。
type GraphChangeSet struct {
	// Preconditions 是版本前置：这些节点的当前版本须等于给定值，否则整批不生效。
	// 用于「决策依据未变」——一个决策读取某节点后做出，落图时该节点若已被改写，
	// 决策即失效。
	Preconditions []GraphNodeVersion

	// StatePreconditions 是状态前置：这些节点当前须处于给定状态且元数据满足 Guard，否则
	// 整批不生效（ErrGraphStateConflict）。前置节点只读不写，且在变更集提交前不会被并发
	// 改写。用于「仍由我持有时才写」——例如执行方只在动作仍由本 run 认领时写观察。
	StatePreconditions []GraphStatePrecondition

	// Touches 是排他前置：这些节点的当前版本须等于给定值（读取时的版本），并由本变更集
	// 改写一次（版本递增、不改内容）；否则整批不生效（ErrGraphNodeChanged）。版本前置只读
	// 不写、彼此不排斥；排他前置用于「读了它才做出、彼此互斥的决定」——带同一节点的并发
	// 变更集只有一个能提交，后到的一方看到版本已变。
	Touches []GraphNodeVersion

	// Nodes 是要新建的节点
	Nodes []*GraphNode

	// Transitions 是条件状态迁移（CAS 语义）
	Transitions []GraphStateTransition

	// Annotations 是元数据批注（浅合并：给出的键覆盖，其余键保留）
	Annotations []GraphNodeAnnotation

	// Edges 是要新建的边（可引用本变更集的新节点或图中既有节点）
	Edges []*GraphEdge

	// Unique 是新节点的唯一前置：同任务、同类型的既有节点中不得有元数据键等于给定值的；
	// 已有时整批不生效，返回 *GraphUniqueConflict（带既有节点 ID）。并发的两个变更集
	// 带同一前置时串行判定，后提交的一方看得到先提交的节点。
	Unique []GraphUniqueConstraint
}

// GraphUniqueConstraint 是一条唯一前置（见 GraphChangeSet.Unique）。
type GraphUniqueConstraint struct {
	TaskID string
	Kind   string
	Key    string
	Value  string
}

// GraphUniqueConflict 表示唯一前置不成立：ExistingID 是已带着该值的节点。
type GraphUniqueConflict struct{ ExistingID string }

func (e *GraphUniqueConflict) Error() string {
	return "unique constraint conflicts with node " + e.ExistingID
}

// GraphNodeVersion 是变更集的一条版本前置。前置节点只读不写；判定按最新提交的
// 版本进行，且节点在变更集提交前不会被并发改写——改写它的写入要么先提交（前置
// 随之不成立），要么等变更集提交后才落定（之后的读写都能看到变更集的写入）。
type GraphNodeVersion struct {
	// TaskID 是节点所属任务（按任务隔离，必填）
	TaskID string

	// NodeID 是作为依据的节点
	NodeID string

	// Version 是决策读取该节点时的版本
	Version int64
}

// GraphStatePrecondition 是一条状态前置（见 GraphChangeSet.StatePreconditions）。
type GraphStatePrecondition struct {
	TaskID string
	NodeID string
	State  string
	Guard  map[string]string
}

// GraphStateTransition 是一条条件状态迁移：节点当前状态为 From 时迁到 To。
type GraphStateTransition struct {
	// TaskID 是节点所属任务（迁移按任务隔离，必填）
	TaskID string

	// NodeID 是被迁移的节点
	NodeID string

	// From 是前置状态
	From string

	// To 是目标状态
	To string

	// Guard 是附加前置：节点元数据中这些键须等于给定值（按迁移前的元数据判定）。
	// 用于归属校验——只有认领者才能迁移它认领的节点。
	Guard map[string]string
}

// GraphNodeAnnotation 是对节点元数据的一次浅合并写入。
type GraphNodeAnnotation struct {
	// TaskID 是节点所属任务（批注按任务隔离，必填）
	TaskID string

	// NodeID 是被批注的节点
	NodeID string

	// Metadata 是要合并的键值（覆盖同名键，不触碰其余键）
	Metadata map[string]interface{}

	// Once 为真时批注是一次性的：Metadata 中任一键在节点上已存在，即视为前置
	// 不成立（ErrGraphStateConflict）。用于「消费即标记」的水位——并发的两个
	// 消费者只有一个能提交，另一个整体回滚。
	Once bool

	// Guard 是附加前置：节点元数据中这些键须等于给定值（按本条批注之前的元数据判定），
	// 否则前置不成立（ErrGraphStateConflict）。用于「只在仍处于某状态时落定」——
	// 例如结论只写给仍待验证的假设，重叠的两轮验证只有一轮能落定。
	Guard map[string]string
}

// GraphNodeUpdate 是节点的部分更新。
type GraphNodeUpdate struct {
	// Content 更新业务数据（nil 表示不更新）
	Content json.RawMessage `json:"content,omitempty"`

	// Metadata 浅合并进元数据（nil 表示不更新；给出的键覆盖，其余键保留——
	// 元数据承载 task_id/source_type 等身份字段，整体替换会抹掉它们）
	Metadata map[string]interface{} `json:"metadata,omitempty"`

	// State 更新状态（空字符串表示不更新）
	State string `json:"state,omitempty"`

	// ExpectedVersion 是乐观锁的期望版本号（nil 表示不检查版本）
	// 如果提供，则只有当前版本与 ExpectedVersion 匹配时才会更新
	ExpectedVersion *int64 `json:"expected_version,omitempty"`
}

// GraphNodeQuery 是节点查询条件。
type GraphNodeQuery struct {
	// Kind 按节点类型过滤（空字符串表示不过滤）
	Kind string `json:"kind,omitempty"`

	// State 按状态过滤（空字符串表示不过滤）
	State string `json:"state,omitempty"`

	// Filters 是自定义过滤条件（key 是字段路径，value 是期望值）
	// 例如：{"task_id": "task-123"}（task_id 走归属列），{"metadata.priority": "high"}
	Filters map[string]interface{} `json:"filters,omitempty"`

	// Limit 限制返回数量（0 表示不限制）
	Limit int `json:"limit,omitempty"`

	// Offset 分页偏移（0 表示从头开始）
	Offset int `json:"offset,omitempty"`

	// OrderBy 排序字段（如 "created_at", "-confidence" 表示降序）
	OrderBy string `json:"order_by,omitempty"`
}

// GraphEdgeQuery 是边查询条件。
type GraphEdgeQuery struct {
	// TaskID 按任务归属过滤（空字符串表示不过滤）
	TaskID string `json:"task_id,omitempty"`

	// From 起始节点 ID（空字符串表示不过滤）
	From string `json:"from,omitempty"`

	// To 目标节点 ID（空字符串表示不过滤）
	To string `json:"to,omitempty"`

	// Relation 关系类型（空字符串表示不过滤）
	Relation string `json:"relation,omitempty"`

	// Limit 限制返回数量（0 表示不限制）
	Limit int `json:"limit,omitempty"`
}

// 错误定义
var (
	// ErrGraphNodeNotFound 节点不存在
	ErrGraphNodeNotFound = errors.New("graph node not found")

	// ErrGraphEdgeNotFound 边不存在
	ErrGraphEdgeNotFound = errors.New("graph edge not found")

	// ErrVersionMismatch 版本不匹配（乐观锁冲突）
	ErrVersionMismatch = errors.New("version mismatch: optimistic lock conflict")

	// ErrGraphInvalidQuery 查询条件无效
	ErrGraphInvalidQuery = errors.New("invalid graph query")

	// ErrGraphStateConflict 状态迁移的前置状态不成立（节点已被并发流转或不存在）
	ErrGraphStateConflict = errors.New("graph state conflict")

	// ErrGraphNodeChanged 排他前置不成立：节点在读取之后已被改写（见 GraphChangeSet.Touches）
	ErrGraphNodeChanged = errors.New("graph node changed since read")
)
