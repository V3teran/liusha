// Package postgres 是 framework/core 图存储接口的 PostgreSQL 实现（生产装配唯一后端）。
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	lidb "github.com/V3teran/liusha/internal/db"
	"github.com/V3teran/liusha/internal/framework/core"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// GraphStore 是基于 PostgreSQL 的 core.GraphStore 实现。
//
// 表结构映射：
// - core.GraphNode → exploration_node 表
// - core.GraphEdge → exploration_edge 表
//
// 字段映射（9 列，唯一事实源 = content + metadata）：
// - core.GraphNode.ID → exploration_node.id (uuid)
// - core.GraphNode.TaskID → exploration_node.task_id (uuid，归属与查询维度)
// - core.GraphNode.Kind → exploration_node.kind（查询维度）
// - core.GraphNode.Content → exploration_node.content (JSONB)
// - core.GraphNode.Metadata → exploration_node.metadata (JSONB，含验证状态等扩展位)
// - core.GraphNode.State → exploration_node.state（查询维度）
// - core.GraphNode.CreatedAt/UpdatedAt/Version → 同名列
//
// 假设观察的验证状态（pending/awaiting_approval/confirmed/refuted/inconclusive）以枚举原文存
// metadata["verification_status"]，由复现门独占写权流转（人对复现配方的决定经审批落定）。
type GraphStore struct {
	pool      graphDB
	nodeTable string // 节点表名（默认 exploration_node）
	edgeTable string // 边表名（默认 exploration_edge）
}

// 默认表名（liusha 探索图业务的 schema）。
const (
	defaultNodeTable = "exploration_node"
	defaultEdgeTable = "exploration_edge"
)

// NewGraphStore 创建新的 PostgreSQL core.GraphStore（默认探索图表名）。
func NewGraphStore(pool graphDB) *GraphStore {
	return &GraphStore{pool: pool, nodeTable: defaultNodeTable, edgeTable: defaultEdgeTable}
}

// graphDB 由 pgxpool.Pool 与 pgx.Tx 共同满足，允许按调用方的事务视图读取图。
type graphDB interface {
	execer
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

// execer 抽象 pool 与 tx 共有的 Exec 能力，让节点/边 INSERT 可在事务内外复用。
type execer interface {
	Exec(ctx context.Context, sql string, args ...interface{}) (pgconn.CommandTag, error)
}

// CreateNode 创建新节点。
func (s *GraphStore) CreateNode(ctx context.Context, node *core.GraphNode) error {
	return s.insertNode(ctx, s.pool, node)
}

func (s *GraphStore) insertNode(ctx context.Context, db execer, node *core.GraphNode) error {
	if node == nil {
		return errors.New("node cannot be nil")
	}
	if node.ID == "" {
		return errors.New("node ID cannot be empty")
	}
	if node.Kind == "" {
		return errors.New("node kind cannot be empty")
	}

	taskID := node.TaskID
	if taskID == "" {
		return errors.New("node task_id is required")
	}

	// nil 按空对象落库：json.Marshal(nil map) 是 null，而元数据的读者按对象解析——
	// 同一个空值在两个实现里要长一个样（内存实现给 nil 兜底成空 map）。
	metadata := node.Metadata
	if metadata == nil {
		metadata = map[string]interface{}{}
	}
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("marshal metadata: %w", err)
	}

	query := `
		INSERT INTO ` + s.nodeTable + ` (
			id, task_id, kind, content,
			state, version,
			metadata,
			created_at, updated_at
		) VALUES (
			$1, $2, $3, $4,
			$5, $6,
			$7,
			$8, $9
		)
	`

	now := time.Now()
	if !node.CreatedAt.IsZero() {
		now = node.CreatedAt
	}

	// Version 默认为 1（新节点）
	version := node.Version
	if version == 0 {
		version = 1
	}

	_, err = db.Exec(ctx, query,
		node.ID,
		taskID,
		node.Kind,
		lidb.ScrubJSONB(node.Content),
		nullString(node.State),
		version,
		lidb.ScrubJSONB(metadataJSON),
		now,
		now,
	)

	if err != nil {
		return fmt.Errorf("insert node: %w", err)
	}

	return nil
}

// GetNode 获取节点。
func (s *GraphStore) GetNode(ctx context.Context, id string) (*core.GraphNode, error) {
	if id == "" {
		return nil, errors.New("node ID cannot be empty")
	}

	query := `
		SELECT
			id, task_id, kind, content, state, version,
			metadata, created_at, updated_at
		FROM ` + s.nodeTable + `
		WHERE id = $1
	`

	var node core.GraphNode
	var state *string
	var metadataJSON []byte

	err := s.pool.QueryRow(ctx, query, id).Scan(
		&node.ID,
		&node.TaskID,
		&node.Kind,
		&node.Content,
		&state,
		&node.Version,
		&metadataJSON,
		&node.CreatedAt,
		&node.UpdatedAt,
	)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, core.ErrGraphNodeNotFound
		}
		return nil, fmt.Errorf("query node: %w", err)
	}

	// 解析 metadata
	if len(metadataJSON) > 0 {
		if err := json.Unmarshal(metadataJSON, &node.Metadata); err != nil {
			return nil, fmt.Errorf("unmarshal metadata: %w", err)
		}
	}
	if node.Metadata == nil {
		node.Metadata = make(map[string]interface{})
	}

	if state != nil {
		node.State = *state
	}

	return &node, nil
}

// UpdateNode 更新节点。
func (s *GraphStore) UpdateNode(ctx context.Context, id string, update core.GraphNodeUpdate) error {
	if id == "" {
		return errors.New("node ID cannot be empty")
	}

	// 构建动态 UPDATE 语句
	setParts := []string{}
	args := []interface{}{}
	argIndex := 1

	if update.Content != nil {
		setParts = append(setParts, fmt.Sprintf("content = $%d", argIndex))
		args = append(args, lidb.ScrubJSONB(update.Content))
		argIndex++
	}

	if update.State != "" {
		setParts = append(setParts, fmt.Sprintf("state = $%d", argIndex))
		args = append(args, update.State)
		argIndex++
	}

	if update.Metadata != nil {
		metadataJSON, err := json.Marshal(update.Metadata)
		if err != nil {
			return fmt.Errorf("marshal metadata: %w", err)
		}
		setParts = append(setParts, fmt.Sprintf("metadata = COALESCE(metadata, '{}'::jsonb) || $%d::jsonb", argIndex))
		args = append(args, lidb.ScrubJSONB(metadataJSON))
		argIndex++
	}

	if len(setParts) == 0 {
		return errors.New("no fields to update")
	}

	// updated_at 随每次更新刷新（BEFORE UPDATE 触发器 trg_expl_node_updated_at 以 now() 落定）
	setParts = append(setParts, fmt.Sprintf("updated_at = $%d", argIndex))
	args = append(args, time.Now())
	argIndex++

	// 构建 WHERE 条件：id + 可选的 version 检查
	whereParts := []string{fmt.Sprintf("id = $%d", argIndex)}
	args = append(args, id)
	argIndex++

	if update.ExpectedVersion != nil {
		// 乐观锁：只有当前 version 匹配时才更新
		whereParts = append(whereParts, fmt.Sprintf("version = $%d", argIndex))
		args = append(args, *update.ExpectedVersion)
		// argIndex++ 是最后一个参数，无需递增
	}

	query := fmt.Sprintf(`
		UPDATE `+s.nodeTable+`
		SET %s
		WHERE %s
	`, strings.Join(setParts, ", "), strings.Join(whereParts, " AND "))

	result, err := s.pool.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update node: %w", err)
	}

	if result.RowsAffected() == 0 {
		// 区分两种情况：节点不存在 vs 版本不匹配
		if update.ExpectedVersion != nil {
			// 检查节点是否存在
			var exists bool
			checkQuery := "SELECT EXISTS(SELECT 1 FROM " + s.nodeTable + " WHERE id = $1)"
			err := s.pool.QueryRow(ctx, checkQuery, id).Scan(&exists)
			if err != nil {
				return fmt.Errorf("check node existence: %w", err)
			}
			if !exists {
				return core.ErrGraphNodeNotFound
			}
			// 节点存在但版本不匹配
			return core.ErrVersionMismatch
		}
		return core.ErrGraphNodeNotFound
	}

	return nil
}

// DeleteNode 删除节点及其所有边。
func (s *GraphStore) DeleteNode(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("node ID cannot be empty")
	}

	// 删除节点（CASCADE 会自动删除相关的边）
	query := "DELETE FROM " + s.nodeTable + " WHERE id = $1"

	result, err := s.pool.Exec(ctx, query, id)
	if err != nil {
		return fmt.Errorf("delete node: %w", err)
	}

	if result.RowsAffected() == 0 {
		return core.ErrGraphNodeNotFound
	}

	return nil
}

// ListNodes 查询节点列表。
func (s *GraphStore) ListNodes(ctx context.Context, query core.GraphNodeQuery) ([]*core.GraphNode, error) {
	// 1. 构建 SQL 查询
	sqlQuery, args := s.buildListNodesSQL(query)

	// 2. 执行查询并返回结果
	return executeListNodesQuery(ctx, s.pool, sqlQuery, args)
}

// CreateNodeWithEdges 在单个事务内创建节点及其关联边。
func (s *GraphStore) CreateNodeWithEdges(ctx context.Context, node *core.GraphNode, edges []*core.GraphEdge) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := s.insertNode(ctx, tx, node); err != nil {
		return err
	}
	for _, edge := range edges {
		if err := s.insertEdge(ctx, tx, edge); err != nil {
			return err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// ApplyChangeSet 在单个事务内应用变更集：版本前置 → 建节点 → 条件状态迁移 → 元数据
// 批注 → 建边。版本前置以 FOR SHARE 读取：并发改写先提交则读到新版本（前置不成立，
// 返回 core.ErrVersionMismatch），未提交则等它落定后再读；读到后节点被共享锁定到
// 本事务提交。迁移是单语句 CAS（WHERE state = From 且元数据满足 Guard），零行受影响
// 即前置不成立，回滚并返回 core.ErrGraphStateConflict。
func (s *GraphStore) ApplyChangeSet(ctx context.Context, changes core.GraphChangeSet) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := s.ApplyChangeSetTx(ctx, tx, changes); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// ApplyChangeSetTx 在调用方事务内应用变更集（语义同 ApplyChangeSet）：变更集要与图之外的
// 写入（如验证审计链）一同落定时用它。出错时调用方须回滚事务。
func (s *GraphStore) ApplyChangeSetTx(ctx context.Context, tx pgx.Tx, changes core.GraphChangeSet) error {
	for _, p := range changes.Preconditions {
		if err := s.checkPrecondition(ctx, tx, p); err != nil {
			return err
		}
	}
	if err := s.touch(ctx, tx, changes.Touches); err != nil {
		return err
	}
	for _, p := range changes.StatePreconditions {
		if err := s.checkStatePrecondition(ctx, tx, p); err != nil {
			return err
		}
	}
	for _, u := range changes.Unique {
		if err := s.checkUnique(ctx, tx, u); err != nil {
			return err
		}
	}

	for _, node := range changes.Nodes {
		if err := s.insertNode(ctx, tx, node); err != nil {
			return err
		}
	}

	for _, t := range changes.Transitions {
		if t.TaskID == "" || t.NodeID == "" || t.From == "" || t.To == "" {
			return errors.New("state transition requires task_id, node_id, from and to")
		}
		query, args := s.transitionSQL(t)
		tag, err := tx.Exec(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("transition %s %s→%s: %w", t.NodeID, t.From, t.To, err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("transition %s %s→%s: %w", t.NodeID, t.From, t.To, core.ErrGraphStateConflict)
		}
	}

	for _, a := range changes.Annotations {
		if err := s.annotate(ctx, tx, a); err != nil {
			return err
		}
	}

	for _, edge := range changes.Edges {
		if err := s.insertEdge(ctx, tx, edge); err != nil {
			return err
		}
	}
	return nil
}

// checkPrecondition 在事务内校验一条版本前置并共享锁定该节点（见 ApplyChangeSet）。
func (s *GraphStore) checkPrecondition(ctx context.Context, tx pgx.Tx, p core.GraphNodeVersion) error {
	if p.TaskID == "" || p.NodeID == "" {
		return errors.New("version precondition requires task_id and node_id")
	}
	var version int64
	err := tx.QueryRow(ctx, `SELECT version FROM `+s.nodeTable+` WHERE id = $1 AND task_id = $2 FOR SHARE`,
		p.NodeID, p.TaskID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("precondition %s: %w", p.NodeID, core.ErrGraphNodeNotFound)
	}
	if err != nil {
		return fmt.Errorf("precondition %s: %w", p.NodeID, err)
	}
	if version != p.Version {
		return fmt.Errorf("precondition %s version %d≠%d: %w", p.NodeID, version, p.Version, core.ErrVersionMismatch)
	}
	return nil
}

// touch 在事务内执行排他前置（见 GraphChangeSet.Touches）：以读取时的版本为条件改写节点
// 一次（版本触发器递增）。并发的另一事务已改写它并提交，则版本条件不成立；未提交则在行锁
// 上等它落定后按新版本重判。按节点 ID 定序加锁，两个事务排他同一组节点时不会互相死锁。
func (s *GraphStore) touch(ctx context.Context, tx pgx.Tx, touches []core.GraphNodeVersion) error {
	ordered := slices.Clone(touches)
	slices.SortFunc(ordered, func(a, b core.GraphNodeVersion) int { return strings.Compare(a.NodeID, b.NodeID) })
	for _, t := range ordered {
		if t.TaskID == "" || t.NodeID == "" {
			return errors.New("touch requires task_id and node_id")
		}
		tag, err := tx.Exec(ctx, `UPDATE `+s.nodeTable+` SET version = version WHERE id = $1 AND task_id = $2 AND version = $3`,
			t.NodeID, t.TaskID, t.Version)
		if err != nil {
			return fmt.Errorf("touch %s: %w", t.NodeID, err)
		}
		if tag.RowsAffected() > 0 {
			continue
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+s.nodeTable+` WHERE id = $1 AND task_id = $2)`,
			t.NodeID, t.TaskID).Scan(&exists); err != nil {
			return fmt.Errorf("touch %s: %w", t.NodeID, err)
		}
		if !exists {
			return fmt.Errorf("touch %s: %w", t.NodeID, core.ErrGraphNodeNotFound)
		}
		return fmt.Errorf("touch %s version %d: %w", t.NodeID, t.Version, core.ErrGraphNodeChanged)
	}
	return nil
}

// checkStatePrecondition 在事务内校验一条状态前置并共享锁定该节点：并发改写它的状态先提交
// 则前置不成立，未提交则等它落定后再判定；判定之后节点被锁定到本事务提交。
func (s *GraphStore) checkStatePrecondition(ctx context.Context, tx pgx.Tx, p core.GraphStatePrecondition) error {
	if p.TaskID == "" || p.NodeID == "" || p.State == "" {
		return errors.New("state precondition requires task_id, node_id and state")
	}
	query, args := appendMetadataGuard(`SELECT 1 FROM `+s.nodeTable+` WHERE id = $1 AND task_id = $2 AND state = $3`,
		[]interface{}{p.NodeID, p.TaskID, p.State}, p.Guard)
	var one int
	err := tx.QueryRow(ctx, query+` FOR SHARE`, args...).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("precondition %s state %s: %w", p.NodeID, p.State, core.ErrGraphStateConflict)
	}
	if err != nil {
		return fmt.Errorf("precondition %s: %w", p.NodeID, err)
	}
	return nil
}

// checkUnique 在事务内校验一条唯一前置：先按（任务, 类型, 键, 值）取事务级咨询锁，让带同一
// 前置的并发变更集串行，再查既有节点——后到的一方在锁上等先到的一方提交，查得到它的节点。
func (s *GraphStore) checkUnique(ctx context.Context, tx pgx.Tx, u core.GraphUniqueConstraint) error {
	if u.TaskID == "" || u.Kind == "" || u.Key == "" || u.Value == "" {
		return errors.New("unique constraint requires task_id, kind, key and value")
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"graph-unique:"+u.TaskID+":"+u.Kind+":"+u.Key+":"+u.Value); err != nil {
		return fmt.Errorf("lock unique %s: %w", u.Key, err)
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT id::text FROM `+s.nodeTable+`
		WHERE task_id = $1 AND kind = $2 AND metadata->>$3 = $4
		ORDER BY created_at LIMIT 1`, u.TaskID, u.Kind, u.Key, u.Value).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check unique %s: %w", u.Key, err)
	}
	return &core.GraphUniqueConflict{ExistingID: id}
}

// transitionSQL 构造一条条件迁移：状态前置 + Guard 的逐键相等前置。
func (s *GraphStore) transitionSQL(t core.GraphStateTransition) (string, []interface{}) {
	query := `
		UPDATE ` + s.nodeTable + `
		SET state = $1, updated_at = $2
		WHERE id = $3 AND task_id = $4 AND state = $5`
	args := []interface{}{t.To, time.Now(), t.NodeID, t.TaskID, t.From}
	return appendMetadataGuard(query, args, t.Guard)
}

// appendMetadataGuard 给 UPDATE 追加元数据前置：guard 的每个键在节点元数据里须等于给定值。
func appendMetadataGuard(query string, args []interface{}, guard map[string]string) (string, []interface{}) {
	keys := make([]string, 0, len(guard))
	for k := range guard {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		query += fmt.Sprintf(" AND metadata->>$%d = $%d", len(args)+1, len(args)+2)
		args = append(args, k, guard[k])
	}
	return query, args
}

// annotate 在事务内浅合并一条元数据批注。一次性批注（Once）以「键均不存在」
// 为条件，与 UPDATE 同语句判定：零行受影响时再区分节点不存在与键已存在。
func (s *GraphStore) annotate(ctx context.Context, tx pgx.Tx, a core.GraphNodeAnnotation) error {
	if a.TaskID == "" || a.NodeID == "" || len(a.Metadata) == 0 {
		return errors.New("annotation requires task_id, node_id and metadata")
	}
	patch, err := json.Marshal(a.Metadata)
	if err != nil {
		return fmt.Errorf("marshal annotation %s: %w", a.NodeID, err)
	}
	query := `
		UPDATE ` + s.nodeTable + `
		SET metadata = COALESCE(metadata, '{}'::jsonb) || $1::jsonb, updated_at = $2
		WHERE id = $3 AND task_id = $4`
	args := []interface{}{patch, time.Now(), a.NodeID, a.TaskID}
	if a.Once {
		keys := make([]string, 0, len(a.Metadata))
		for k := range a.Metadata {
			keys = append(keys, k)
		}
		query += fmt.Sprintf(` AND NOT (COALESCE(metadata, '{}'::jsonb) ?| $%d::text[])`, len(args)+1)
		args = append(args, keys)
	}
	query, args = appendMetadataGuard(query, args, a.Guard)
	tag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("annotate %s: %w", a.NodeID, err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	if a.Once || len(a.Guard) > 0 {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+s.nodeTable+` WHERE id = $1 AND task_id = $2)`,
			a.NodeID, a.TaskID).Scan(&exists); err != nil {
			return fmt.Errorf("annotate %s: %w", a.NodeID, err)
		}
		if exists {
			return fmt.Errorf("annotate %s: %w", a.NodeID, core.ErrGraphStateConflict)
		}
	}
	return fmt.Errorf("annotate %s: %w", a.NodeID, core.ErrGraphNodeNotFound)
}

func nullString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
