// Package memory 提供框架核心接口的进程内实现，专供单元测试做快速替身——
// 生产装配一律走 postgres 版（见 explorationgraph.NewStore 与 runner 装配）。
package memory

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/V3teran/liusha/internal/framework/core"
)

// GraphStore 内存实现的 core.GraphStore（用于测试）
type GraphStore struct {
	mu    sync.RWMutex
	nodes map[string]*core.GraphNode
	edges []*core.GraphEdge
}

// NewGraphStore 创建内存 core.GraphStore
func NewGraphStore() core.GraphStore {
	return &GraphStore{
		nodes: make(map[string]*core.GraphNode),
		edges: make([]*core.GraphEdge, 0),
	}
}

// copyGraphNode 深拷贝节点（含全部字段），避免调用方与 store 内部状态共享引用。
func copyGraphNode(node *core.GraphNode) *core.GraphNode {
	nodeCopy := &core.GraphNode{
		ID:        node.ID,
		TaskID:    node.TaskID,
		Kind:      node.Kind,
		Content:   append([]byte(nil), node.Content...),
		State:     node.State,
		Version:   node.Version,
		Metadata:  make(map[string]interface{}),
		CreatedAt: node.CreatedAt,
		UpdatedAt: node.UpdatedAt,
	}

	for k, v := range node.Metadata {
		nodeCopy.Metadata[k] = v
	}
	return nodeCopy
}

// CreateNode 创建节点
func (s *GraphStore) CreateNode(_ context.Context, node *core.GraphNode) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.nodes[node.ID]; exists {
		return fmt.Errorf("node %s already exists", node.ID)
	}

	nodeCopy := copyGraphNode(node)

	// Version 默认为 1
	if nodeCopy.Version == 0 {
		nodeCopy.Version = 1
	}

	// 时间戳由 store 维护：未显式指定时取当前时间
	now := time.Now()
	if nodeCopy.CreatedAt.IsZero() {
		nodeCopy.CreatedAt = now
	}
	if nodeCopy.UpdatedAt.IsZero() {
		nodeCopy.UpdatedAt = now
	}

	for k, v := range node.Metadata {
		nodeCopy.Metadata[k] = v
	}

	s.nodes[node.ID] = nodeCopy
	return nil
}

// GetNode 获取节点
func (s *GraphStore) GetNode(_ context.Context, id string) (*core.GraphNode, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	node, exists := s.nodes[id]
	if !exists {
		return nil, core.ErrGraphNodeNotFound
	}

	return copyGraphNode(node), nil
}

// UpdateNode 更新节点。空编号与没有字段的更新是输入错误（对齐 postgres），先于存在性检查。
func (s *GraphStore) UpdateNode(_ context.Context, id string, update core.GraphNodeUpdate) error {
	if id == "" {
		return errors.New("node ID cannot be empty")
	}
	hasFields := update.Content != nil || update.State != "" || update.Metadata != nil
	if !hasFields {
		return errors.New("no fields to update")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	node, exists := s.nodes[id]
	if !exists {
		return core.ErrGraphNodeNotFound
	}

	// 乐观锁检查
	if update.ExpectedVersion != nil {
		if node.Version != *update.ExpectedVersion {
			return core.ErrVersionMismatch
		}
	}

	if update.Content != nil {
		node.Content = append([]byte(nil), update.Content...)
	}

	if update.State != "" {
		node.State = update.State
	}

	if update.Metadata != nil {
		for k, v := range update.Metadata {
			node.Metadata[k] = v
		}
	}

	// 更新后递增 version，并刷新 UpdatedAt
	node.Version++
	node.UpdatedAt = time.Now()

	return nil
}

// DeleteNode 删除节点
func (s *GraphStore) DeleteNode(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.nodes[id]; !exists {
		return fmt.Errorf("%w: %s", core.ErrGraphNodeNotFound, id)
	}

	delete(s.nodes, id)

	// 删除相关边
	newEdges := make([]*core.GraphEdge, 0)
	for _, edge := range s.edges {
		if edge.From != id && edge.To != id {
			newEdges = append(newEdges, edge)
		}
	}
	s.edges = newEdges

	return nil
}

// ListNodes 查询节点列表
func (s *GraphStore) ListNodes(_ context.Context, query core.GraphNodeQuery) ([]*core.GraphNode, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]*core.GraphNode, 0)

	for _, node := range s.nodes {
		// 过滤 Kind
		if query.Kind != "" && node.Kind != query.Kind {
			continue
		}

		// 过滤 State
		if query.State != "" && node.State != query.State {
			continue
		}

		// 过滤 Metadata
		match := true
		for k, v := range query.Filters {
			if k == "task_id" {
				if node.TaskID != v {
					match = false
					break
				}
				continue
			}
			// 支持 "metadata.xxx" 嵌套访问
			if len(k) > 9 && k[:9] == "metadata." {
				metaKey := k[9:]
				if node.Metadata[metaKey] != v {
					match = false
					break
				}
			} else if node.Metadata[k] != v {
				// 直接访问
				match = false
				break
			}
		}

		if !match {
			continue
		}

		result = append(result, copyGraphNode(node))
	}

	// 排序后再截取，与 Postgres 的 ORDER BY ... LIMIT 语义一致（map 遍历序随机）
	sortGraphNodes(result, query.OrderBy)
	if query.Offset > 0 {
		if query.Offset >= len(result) {
			return []*core.GraphNode{}, nil
		}
		result = result[query.Offset:]
	}
	if query.Limit > 0 && len(result) > query.Limit {
		result = result[:query.Limit]
	}

	return result, nil
}

// sortGraphNodes 按 OrderBy 排序（支持 created_at / updated_at，"-" 前缀降序）；
// 同值按 ID 兜底，保证结果确定。未指定排序时按 ID 排，避免随机序。
func sortGraphNodes(nodes []*core.GraphNode, orderBy string) {
	desc := strings.HasPrefix(orderBy, "-")
	field := strings.TrimPrefix(orderBy, "-")
	key := func(n *core.GraphNode) time.Time {
		switch field {
		case "created_at":
			return n.CreatedAt
		case "updated_at":
			return n.UpdatedAt
		default:
			return time.Time{}
		}
	}
	sort.SliceStable(nodes, func(i, j int) bool {
		ki, kj := key(nodes[i]), key(nodes[j])
		if !ki.Equal(kj) {
			if desc {
				return ki.After(kj)
			}
			return ki.Before(kj)
		}
		return nodes[i].ID < nodes[j].ID
	})
}

// CreateNodeWithEdges 在单锁内创建节点及边：经变更集先校验、再统一生效——与 Postgres 事务
// 实现一样全有或全无，并发读者也看不到没有溯源边的节点或终将回滚的节点。
func (s *GraphStore) CreateNodeWithEdges(ctx context.Context, node *core.GraphNode, edges []*core.GraphEdge) error {
	return s.ApplyChangeSet(ctx, core.GraphChangeSet{Nodes: []*core.GraphNode{node}, Edges: edges})
}

// ApplyChangeSet 在单锁内先校验整个变更集、再统一生效——任一校验不过即原样
// 返回、不留部分写入，与 Postgres 事务实现的"全有或全无"语义一致：新节点先于
// 迁移、批注与边生效，后三者都可以作用于本批新节点。
func (s *GraphStore) ApplyChangeSet(_ context.Context, changes core.GraphChangeSet) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkPreconditions(changes.Preconditions); err != nil {
		return err
	}
	if err := s.checkTouches(changes.Touches); err != nil {
		return err
	}
	if err := s.checkStatePreconditions(changes.StatePreconditions); err != nil {
		return err
	}
	if err := s.checkUnique(changes.Unique); err != nil {
		return err
	}
	newNodes, err := s.checkNewNodes(changes.Nodes)
	if err != nil {
		return err
	}
	lookup := func(id string) (*core.GraphNode, bool) {
		if n, ok := newNodes[id]; ok {
			return n, true
		}
		n, ok := s.nodes[id]
		return n, ok
	}
	if err := checkTransitions(changes.Transitions, lookup); err != nil {
		return err
	}
	if err := checkAnnotations(changes.Annotations, lookup); err != nil {
		return err
	}
	if err := checkEdges(changes.Edges, lookup); err != nil {
		return err
	}
	s.applyChangeSet(changes)
	return nil
}

// checkPreconditions 校验版本前置：节点存在、属于声明的任务且版本一致（调用方持锁）。
func (s *GraphStore) checkPreconditions(preconditions []core.GraphNodeVersion) error {
	for _, p := range preconditions {
		if p.TaskID == "" || p.NodeID == "" {
			return fmt.Errorf("version precondition requires task_id and node_id")
		}
		node, ok := s.nodes[p.NodeID]
		if !ok || node.TaskID != p.TaskID {
			return fmt.Errorf("precondition %s: %w", p.NodeID, core.ErrGraphNodeNotFound)
		}
		if node.Version != p.Version {
			return fmt.Errorf("precondition %s version %d≠%d: %w", p.NodeID, node.Version, p.Version, core.ErrVersionMismatch)
		}
	}
	return nil
}

// checkTouches 校验排他前置：节点存在、属于声明的任务且版本仍是读取时的版本（调用方持锁）。
func (s *GraphStore) checkTouches(touches []core.GraphNodeVersion) error {
	for _, t := range touches {
		if t.TaskID == "" || t.NodeID == "" {
			return fmt.Errorf("touch requires task_id and node_id")
		}
		node, ok := s.nodes[t.NodeID]
		if !ok || node.TaskID != t.TaskID {
			return fmt.Errorf("touch %s: %w", t.NodeID, core.ErrGraphNodeNotFound)
		}
		if node.Version != t.Version {
			return fmt.Errorf("touch %s version %d≠%d: %w", t.NodeID, node.Version, t.Version, core.ErrGraphNodeChanged)
		}
	}
	return nil
}

// checkStatePreconditions 校验状态前置：节点存在、属于声明的任务、处于给定状态且元数据满足
// Guard（调用方持锁）。
func (s *GraphStore) checkStatePreconditions(preconditions []core.GraphStatePrecondition) error {
	for _, p := range preconditions {
		if p.TaskID == "" || p.NodeID == "" || p.State == "" {
			return fmt.Errorf("state precondition requires task_id, node_id and state")
		}
		node, ok := s.nodes[p.NodeID]
		if !ok || node.TaskID != p.TaskID || node.State != p.State || !guardHolds(node, p.Guard) {
			return fmt.Errorf("precondition %s state %s: %w", p.NodeID, p.State, core.ErrGraphStateConflict)
		}
	}
	return nil
}

// checkUnique 校验唯一前置：同任务、同类型的既有节点中没有元数据键等于给定值的（调用方持锁）。
// 有多个时取最早创建的那个（与 Postgres 实现同序）。
func (s *GraphStore) checkUnique(constraints []core.GraphUniqueConstraint) error {
	for _, u := range constraints {
		if u.TaskID == "" || u.Kind == "" || u.Key == "" || u.Value == "" {
			return fmt.Errorf("unique constraint requires task_id, kind, key and value")
		}
		var first *core.GraphNode
		for _, n := range s.nodes {
			if n.TaskID != u.TaskID || n.Kind != u.Kind {
				continue
			}
			if v, ok := n.Metadata[u.Key].(string); !ok || v != u.Value {
				continue
			}
			if first == nil || n.CreatedAt.Before(first.CreatedAt) {
				first = n
			}
		}
		if first != nil {
			return &core.GraphUniqueConflict{ExistingID: first.ID}
		}
	}
	return nil
}

// checkNewNodes 校验新节点 ID 非空且不与图中/本批节点重复（调用方持锁）。
func (s *GraphStore) checkNewNodes(nodes []*core.GraphNode) (map[string]*core.GraphNode, error) {
	newNodes := make(map[string]*core.GraphNode, len(nodes))
	for _, node := range nodes {
		if node == nil || node.ID == "" {
			return nil, fmt.Errorf("node ID cannot be empty")
		}
		if _, exists := s.nodes[node.ID]; exists {
			return nil, fmt.Errorf("node %s already exists", node.ID)
		}
		if _, dup := newNodes[node.ID]; dup {
			return nil, fmt.Errorf("node %s already exists", node.ID)
		}
		newNodes[node.ID] = node
	}
	return newNodes, nil
}

// checkTransitions 按序校验迁移前置：同一变更集内对同一节点的连续迁移以前一条
// 的结果为前置。
func checkTransitions(transitions []core.GraphStateTransition, lookup func(string) (*core.GraphNode, bool)) error {
	states := make(map[string]string, len(transitions))
	for _, t := range transitions {
		if t.TaskID == "" || t.NodeID == "" || t.From == "" || t.To == "" {
			return fmt.Errorf("state transition requires task_id, node_id, from and to")
		}
		node, exists := lookup(t.NodeID)
		current, seen := states[t.NodeID]
		if !seen && exists {
			current = node.State
		}
		if !exists || node.TaskID != t.TaskID || current != t.From || !guardHolds(node, t.Guard) {
			return fmt.Errorf("transition %s %s→%s: %w", t.NodeID, t.From, t.To, core.ErrGraphStateConflict)
		}
		states[t.NodeID] = t.To
	}
	return nil
}

// checkAnnotations 校验批注目标存在且属于声明的任务；一次性批注（Once）的键
// 不得已在节点上，也不得已由本批更早的批注写入；Guard 按本条批注之前的元数据（含本批
// 更早的批注）判定（与 Postgres 逐条 UPDATE 同序）。
func checkAnnotations(annotations []core.GraphNodeAnnotation, lookup func(string) (*core.GraphNode, bool)) error {
	written := map[string]map[string]interface{}{} // 本批已写入的键值：nodeID → key → value
	for _, a := range annotations {
		if a.TaskID == "" || a.NodeID == "" || len(a.Metadata) == 0 {
			return fmt.Errorf("annotation requires task_id, node_id and metadata")
		}
		node, exists := lookup(a.NodeID)
		if !exists || node.TaskID != a.TaskID {
			return fmt.Errorf("annotate %s: %w", a.NodeID, core.ErrGraphNodeNotFound)
		}
		if written[a.NodeID] == nil {
			written[a.NodeID] = map[string]interface{}{}
		}
		current := func(k string) (interface{}, bool) {
			if v, ok := written[a.NodeID][k]; ok {
				return v, true
			}
			v, ok := node.Metadata[k]
			return v, ok
		}
		for k := range a.Metadata {
			if _, set := current(k); a.Once && set {
				return fmt.Errorf("annotate %s: key %q already set: %w", a.NodeID, k, core.ErrGraphStateConflict)
			}
		}
		for k, want := range a.Guard {
			if got, _ := current(k); got != want {
				return fmt.Errorf("annotate %s: guard %q: %w", a.NodeID, k, core.ErrGraphStateConflict)
			}
		}
		for k, v := range a.Metadata {
			written[a.NodeID][k] = v
		}
	}
	return nil
}

// checkEdges 校验边的任务归属与端点存在（端点可以是本批新节点）。
func checkEdges(edges []*core.GraphEdge, lookup func(string) (*core.GraphNode, bool)) error {
	for _, edge := range edges {
		if edge == nil || edge.TaskID == "" {
			return fmt.Errorf("edge task_id cannot be empty")
		}
		for _, end := range []string{edge.From, edge.To} {
			if _, exists := lookup(end); !exists {
				return fmt.Errorf("%w: edge endpoint %s", core.ErrGraphNodeNotFound, end)
			}
		}
	}
	return nil
}

// applyChangeSet 让已校验的变更集生效：建节点 → 迁移 → 批注 → 建边（调用方持锁）。
func (s *GraphStore) applyChangeSet(changes core.GraphChangeSet) {
	now := time.Now()
	for _, node := range changes.Nodes {
		nodeCopy := copyGraphNode(node)
		if nodeCopy.Version == 0 {
			nodeCopy.Version = 1
		}
		if nodeCopy.CreatedAt.IsZero() {
			nodeCopy.CreatedAt = now
		}
		if nodeCopy.UpdatedAt.IsZero() {
			nodeCopy.UpdatedAt = now
		}
		s.nodes[node.ID] = nodeCopy
	}
	// 排他前置改写一次节点（版本递增，与 Postgres 的空改写触发版本递增一致）
	for _, t := range changes.Touches {
		node := s.nodes[t.NodeID]
		node.Version++
		node.UpdatedAt = now
	}
	// 逐条迁移（与 Postgres 每条 UPDATE 各自触发版本递增一致）
	for _, t := range changes.Transitions {
		node := s.nodes[t.NodeID]
		node.State = t.To
		node.Version++
		node.UpdatedAt = now
	}
	for _, a := range changes.Annotations {
		node := s.nodes[a.NodeID]
		for k, v := range a.Metadata {
			node.Metadata[k] = v
		}
		node.Version++
		node.UpdatedAt = now
	}
	for _, edge := range changes.Edges {
		if s.hasEdge(edge) {
			continue
		}
		edgeCopy := &core.GraphEdge{
			TaskID:    edge.TaskID,
			From:      edge.From,
			To:        edge.To,
			Relation:  edge.Relation,
			Metadata:  make(map[string]interface{}, len(edge.Metadata)),
			CreatedAt: edge.CreatedAt,
		}
		for k, v := range edge.Metadata {
			edgeCopy.Metadata[k] = v
		}
		s.edges = append(s.edges, edgeCopy)
	}
}

// guardHolds 判断节点元数据满足迁移的 Guard（逐键字符串相等）。
func guardHolds(node *core.GraphNode, guard map[string]string) bool {
	for k, want := range guard {
		if got, ok := node.Metadata[k].(string); !ok || got != want {
			return false
		}
	}
	return true
}

// hasEdge 判断同 (task_id, from, relation, to) 的边是否已存在（调用方持锁）。
func (s *GraphStore) hasEdge(edge *core.GraphEdge) bool {
	for _, existing := range s.edges {
		if existing.TaskID == edge.TaskID && existing.From == edge.From &&
			existing.Relation == edge.Relation && existing.To == edge.To {
			return true
		}
	}
	return false
}

// CreateEdge 创建边。nil 边与缺任务、端点、关系的输入护栏对齐 postgres；
// CreatedAt 随边落库并回读（不丢调用方给的时刻）。
func (s *GraphStore) CreateEdge(_ context.Context, edge *core.GraphEdge) error {
	if edge == nil {
		return errors.New("edge cannot be nil")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if edge.TaskID == "" {
		return fmt.Errorf("edge task_id cannot be empty")
	}
	if edge.From == "" || edge.To == "" {
		return fmt.Errorf("edge from/to cannot be empty")
	}
	if edge.Relation == "" {
		return fmt.Errorf("edge relation cannot be empty")
	}

	// 检查节点是否存在
	if _, exists := s.nodes[edge.From]; !exists {
		return fmt.Errorf("%w: from node %s", core.ErrGraphNodeNotFound, edge.From)
	}

	if _, exists := s.nodes[edge.To]; !exists {
		return fmt.Errorf("%w: to node %s", core.ErrGraphNodeNotFound, edge.To)
	}

	// 深拷贝
	edgeCopy := &core.GraphEdge{
		TaskID:    edge.TaskID,
		From:      edge.From,
		To:        edge.To,
		Relation:  edge.Relation,
		Metadata:  make(map[string]interface{}),
		CreatedAt: edge.CreatedAt,
	}

	for k, v := range edge.Metadata {
		edgeCopy.Metadata[k] = v
	}

	// 幂等：同 (task_id, from, relation, to) 已存在则跳过
	for _, existing := range s.edges {
		if existing.TaskID == edge.TaskID && existing.From == edge.From &&
			existing.Relation == edge.Relation && existing.To == edge.To {
			return nil
		}
	}

	s.edges = append(s.edges, edgeCopy)
	return nil
}

// ListEdges 查询边列表
func (s *GraphStore) ListEdges(_ context.Context, query core.GraphEdgeQuery) ([]*core.GraphEdge, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]*core.GraphEdge, 0)

	for _, edge := range s.edges {
		// 过滤 TaskID
		if query.TaskID != "" && edge.TaskID != query.TaskID {
			continue
		}

		// 过滤 From
		if query.From != "" && edge.From != query.From {
			continue
		}

		// 过滤 To
		if query.To != "" && edge.To != query.To {
			continue
		}

		// 过滤 Relation
		if query.Relation != "" && edge.Relation != query.Relation {
			continue
		}

		// 深拷贝
		edgeCopy := &core.GraphEdge{
			TaskID:    edge.TaskID,
			From:      edge.From,
			To:        edge.To,
			Relation:  edge.Relation,
			Metadata:  make(map[string]interface{}),
			CreatedAt: edge.CreatedAt,
		}

		for k, v := range edge.Metadata {
			edgeCopy.Metadata[k] = v
		}

		result = append(result, edgeCopy)

		// 限制数量
		if query.Limit > 0 && len(result) >= query.Limit {
			break
		}
	}

	return result, nil
}

// DeleteEdge 删除边
func (s *GraphStore) DeleteEdge(_ context.Context, from, to, relation string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	found := false
	newEdges := make([]*core.GraphEdge, 0)

	for _, edge := range s.edges {
		if edge.From == from && edge.To == to && edge.Relation == relation {
			found = true
		} else {
			newEdges = append(newEdges, edge)
		}
	}

	if !found {
		return fmt.Errorf("%w", core.ErrGraphEdgeNotFound)
	}

	s.edges = newEdges
	return nil
}
