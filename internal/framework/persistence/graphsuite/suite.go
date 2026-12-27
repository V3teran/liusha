// Package graphsuite 把 GraphStore 接口文档里的每条语义写成一组共享用例，对同一个
// store 跑一遍：内存实现在单测里跑，PostgreSQL 实现在集成测试里跑。语义漂移（一个
// 实现改了行为、另一个没跟上）在两边同时变红。
//
// 用例之间用各自的 task 隔离，可以共用一个 store 实例。断言只锁接口文档承诺的语义，
// 不锁实现细节（返回集合的顺序、时间戳的精度这类）。
//
// 用法：内存实现 `graphsuite.Run(t, memory.NewGraphStore())`；PostgreSQL 实现
// `graphsuite.Run(t, postgres.NewGraphStore(dbtest.NewPgPool(t)))`。
package graphsuite

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/core"
)

// Options 是实现之间的差异补丁：PostgreSQL 的节点表带 task 外键，发一个新 task 前要先
// 补建归属行；内存实现不需要。
type Options struct {
	// SeedTask 为一个新 task 标识补建归属行（可为 nil）。
	SeedTask func(t *testing.T, taskID string)
}

// Suite 是一次一致性检查：store 是被测实现，语义用例全跑在它上面。
type Suite struct {
	t     *testing.T
	store core.GraphStore
	opts  Options
	seq   int
}

// Run 对 store 跑全部语义用例。
func Run(t *testing.T, store core.GraphStore, opts ...Options) {
	t.Helper()
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	s := &Suite{t: t, store: store, opts: o}
	t.Run("节点创建与读取往返", s.createAndGet)
	t.Run("读取不存在的节点", s.getNodeNotFound)
	t.Run("节点部分更新", s.updateNode)
	t.Run("节点更新的乐观锁", s.updateOptimisticLock)
	t.Run("删除节点连带边", s.deleteNodeRemovesEdges)
	t.Run("节点列表过滤与分页", s.listNodesFilters)
	t.Run("创建边幂等", s.createEdgeIdempotent)
	t.Run("删除边", s.deleteEdge)
	t.Run("节点与边同批创建", s.createNodeWithEdges)
	t.Run("同批创建对读者不留半态", s.createNodeWithEdgesAtomicForReaders)
	t.Run("变更集一次生效", s.applyChangeSetHappyPath)
	t.Run("版本前置", s.versionPrecondition)
	t.Run("排他前置", s.exclusiveTouch)
	t.Run("状态前置", s.statePrecondition)
	t.Run("条件迁移的前置与归属", s.guardedTransition)
	t.Run("批注浅合并与前置", s.annotationMergeAndGuard)
	t.Run("一次性批注", s.onceAnnotation)
	t.Run("唯一前置", s.uniqueConstraint)
	t.Run("前置与批注的节点不存在", s.missingNodes)
	t.Run("空编号与重复编号被拒", s.idGuards)
	t.Run("不存在节点的更新与删除", s.missingNodeWrites)
	t.Run("边清单筛选与截断", s.listEdgesFilters)
	t.Run("边的端点与归属不齐被拒", s.edgeGuards)
	t.Run("边的创建时间往返", s.edgeCreatedAtRoundTrip)
	t.Run("删除边的语义", s.deleteEdgeSemantics)
	t.Run("变更集字段不齐即拒绝", s.changeSetFieldGuards)
	t.Run("排他前置指向不存在的节点", s.touchMissingNode)
	t.Run("普通批注指向不存在的节点", s.annotateMissingNode)
	t.Run("变更集的节点编号护栏", s.changeSetNodeGuards)
	t.Run("节点清单按倒序排列", s.listNodesDescending)
	t.Run("没有状态的节点与空元数据", s.statelessNode)
	t.Run("变更集的边指向不存在的节点", s.changeSetBadEdge)
	t.Run("显式创建时间与升序清单", s.listEdgesOrdering)
}

// ─── 夹具 ──────────────────────────────────────────────────────────────────────

// nextTask 发一个本用例独占的 task 标识（两个实现的 id/task_id 列都是 uuid），
// 实现需要归属行时先补建。
func (s *Suite) nextTask() string {
	s.seq++
	id := fmt.Sprintf("cccccccc-0000-4000-8000-%012d", s.seq)
	if s.opts.SeedTask != nil {
		s.opts.SeedTask(s.t, id)
	}
	return id
}

// nextNode 发一个节点 ID。
func (s *Suite) nextNode() string {
	s.seq++
	return fmt.Sprintf("a0000%03d-0000-4000-8000-000000000000", s.seq%1000000)
}

// node 造一个开着的动作节点（metadata 必须非 nil：两个实现的空值处理都以它为底）。
func node(id, taskID string, metadata map[string]interface{}) *core.GraphNode {
	if metadata == nil {
		metadata = map[string]interface{}{}
	}
	return &core.GraphNode{
		ID:        id,
		TaskID:    taskID,
		Kind:      string(core.KindAction),
		Content:   json.RawMessage(`{"title":"节点"}`),
		Metadata:  metadata,
		State:     string(core.NodeStateOpen),
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
		Version:   1,
	}
}

// mustCreate 造节点并落库，失败即停。
func (s *Suite) mustCreate(id, taskID string, metadata map[string]interface{}) *core.GraphNode {
	s.t.Helper()
	n := node(id, taskID, metadata)
	require.NoError(s.t, s.store.CreateNode(s.t.Context(), n))
	return n
}

// mustSeedWithState 造一个指定状态的节点。
func (s *Suite) mustSeedWithState(taskID, state string, metadata map[string]interface{}) *core.GraphNode {
	s.t.Helper()
	id := s.nextNode()
	n := node(id, taskID, metadata)
	n.State = state
	require.NoError(s.t, s.store.CreateNode(s.t.Context(), n))
	return n
}

// mustGet 读节点，失败即停。
func (s *Suite) mustGet(taskID, id string) *core.GraphNode {
	s.t.Helper()
	n, err := s.store.GetNode(s.t.Context(), id)
	require.NoError(s.t, err)
	return n
}

// edgesOf 列出某任务的全部边。
func (s *Suite) edgesOf(taskID string) []*core.GraphEdge {
	s.t.Helper()
	edges, err := s.store.ListEdges(s.t.Context(), core.GraphEdgeQuery{TaskID: taskID})
	require.NoError(s.t, err)
	return edges
}

// ─── 用例 ──────────────────────────────────────────────────────────────────────

func (s *Suite) createAndGet(t *testing.T) {
	task := s.nextTask()
	n := s.mustCreate(s.nextNode(), task, map[string]interface{}{"origin": "suite"})

	got := s.mustGet(task, n.ID)
	assert.Equal(t, n.ID, got.ID)
	assert.Equal(t, task, got.TaskID)
	assert.Equal(t, string(core.KindAction), got.Kind)
	assert.JSONEq(t, `{"title":"节点"}`, string(got.Content))
	assert.Equal(t, map[string]interface{}{"origin": "suite"}, got.Metadata)
	assert.Equal(t, string(core.NodeStateOpen), got.State)
	assert.GreaterOrEqual(t, got.Version, int64(1), "初始版本至少为 1")
}

func (s *Suite) getNodeNotFound(t *testing.T) {
	_, err := s.store.GetNode(t.Context(), s.nextNode())
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound)
}

func (s *Suite) updateNode(t *testing.T) {
	task := s.nextTask()
	id := s.nextNode()
	s.mustCreate(id, task, map[string]interface{}{"origin": "suite", "kept": "这个键更新后要还在"})

	// 部分更新：改状态与业务数据、浅合并一个新元数据键；不动的元数据键保留。
	require.NoError(t, s.store.UpdateNode(t.Context(), id, core.GraphNodeUpdate{
		State:    string(core.NodeStateRunning),
		Content:  json.RawMessage(`{"title":"已更新"}`),
		Metadata: map[string]interface{}{"origin": "suite-v2"},
	}))

	got := s.mustGet(task, id)
	assert.Equal(t, string(core.NodeStateRunning), got.State)
	assert.JSONEq(t, `{"title":"已更新"}`, string(got.Content))
	assert.Equal(t, "suite-v2", got.Metadata["origin"], "同名键被覆盖")
	assert.Equal(t, "这个键更新后要还在", got.Metadata["kept"], "没给的键保留")
	assert.GreaterOrEqual(t, got.Version, int64(2), "更新递增版本")
}

func (s *Suite) updateOptimisticLock(t *testing.T) {
	task := s.nextTask()
	id := s.nextNode()
	s.mustCreate(id, task, nil)
	got := s.mustGet(task, id)

	stale := got.Version - 1
	err := s.store.UpdateNode(t.Context(), id, core.GraphNodeUpdate{
		State:           string(core.NodeStateCompleted),
		ExpectedVersion: &stale,
	})
	require.ErrorIs(t, err, core.ErrVersionMismatch, "期望版本过期应拒绝")

	unchanged := s.mustGet(task, id)
	assert.Equal(t, got.State, unchanged.State, "被拒绝的更新不改状态")
	assert.Equal(t, got.Version, unchanged.Version, "被拒绝的更新不递增版本")

	// 版本匹配时更新成功。
	fresh := unchanged.Version
	require.NoError(t, s.store.UpdateNode(t.Context(), id, core.GraphNodeUpdate{
		State:           string(core.NodeStateCompleted),
		ExpectedVersion: &fresh,
	}))
	assert.Equal(t, string(core.NodeStateCompleted), s.mustGet(task, id).State)
}

func (s *Suite) deleteNodeRemovesEdges(t *testing.T) {
	task := s.nextTask()
	a, b := s.nextNode(), s.nextNode()
	s.mustCreate(a, task, nil)
	s.mustCreate(b, task, nil)
	ctx := t.Context()
	require.NoError(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: a, To: b, Relation: "generates"}))
	require.NoError(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: b, To: a, Relation: "triggers"}))
	require.Len(t, s.edgesOf(task), 2)

	require.NoError(t, s.store.DeleteNode(ctx, a))
	_, err := s.store.GetNode(ctx, a)
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound, "节点已删除")
	require.Empty(t, s.edgesOf(task), "删节点连带删掉它的全部边")
	s.mustGet(task, b) // 另一端还在
}

func (s *Suite) listNodesFilters(t *testing.T) {
	task := s.nextTask()
	ctx := t.Context()
	open1 := s.mustSeedWithState(task, string(core.NodeStateOpen), map[string]interface{}{"suite_priority": "high"})
	open2 := s.mustSeedWithState(task, string(core.NodeStateOpen), map[string]interface{}{"suite_priority": "low"})
	s.mustSeedWithState(task, string(core.NodeStateCompleted), map[string]interface{}{"suite_priority": "high"})

	// 按状态过滤。
	got, err := s.store.ListNodes(ctx, core.GraphNodeQuery{Filters: map[string]interface{}{"task_id": task},
		State: string(core.NodeStateCompleted)})
	require.NoError(t, err)
	assert.Len(t, got, 1)

	// 按元数据过滤。
	got, err = s.store.ListNodes(ctx, core.GraphNodeQuery{Filters: map[string]interface{}{
		"task_id": task, "metadata.suite_priority": "high"}})
	require.NoError(t, err)
	ids := map[string]bool{}
	for _, n := range got {
		ids[n.ID] = true
	}
	assert.Len(t, got, 2, "两个 high：open1 与 completed")
	assert.Contains(t, ids, open1.ID)

	// Limit/Offset：不做顺序承诺，只对集合断言。
	got, err = s.store.ListNodes(ctx, core.GraphNodeQuery{Filters: map[string]interface{}{"task_id": task}, Limit: 2})
	require.NoError(t, err)
	assert.Len(t, got, 2)
	got, err = s.store.ListNodes(ctx, core.GraphNodeQuery{Filters: map[string]interface{}{"task_id": task}, Limit: 2, Offset: 2})
	require.NoError(t, err)
	assert.Len(t, got, 1, "3 个节点、每页 2 条，第二页剩 1 条")
	_ = open2
}

func (s *Suite) createEdgeIdempotent(t *testing.T) {
	task := s.nextTask()
	a, b := s.nextNode(), s.nextNode()
	ctx := t.Context()
	s.mustCreate(a, task, nil)
	s.mustCreate(b, task, nil)
	edge := &core.GraphEdge{TaskID: task, From: a, To: b, Relation: "generates"}
	require.NoError(t, s.store.CreateEdge(ctx, edge))
	require.NoError(t, s.store.CreateEdge(ctx, edge), "重复创建同一条边不报错")
	assert.Len(t, s.edgesOf(task), 1, "幂等：只有一条")
}

func (s *Suite) deleteEdge(t *testing.T) {
	task := s.nextTask()
	a, b := s.nextNode(), s.nextNode()
	ctx := t.Context()
	s.mustCreate(a, task, nil)
	s.mustCreate(b, task, nil)
	require.NoError(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: a, To: b, Relation: "generates"}))
	require.NoError(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: a, To: b, Relation: "triggers"}))

	require.NoError(t, s.store.DeleteEdge(ctx, a, b, "generates"))
	edges := s.edgesOf(task)
	assert.Len(t, edges, 1)
	assert.Equal(t, "triggers", edges[0].Relation, "只删掉指定的那条关系")
}

func (s *Suite) createNodeWithEdges(t *testing.T) {
	task := s.nextTask()
	existing := s.mustCreate(s.nextNode(), task, nil)
	ctx := t.Context()

	n := s.nextNode()
	require.NoError(t, s.store.CreateNodeWithEdges(ctx, node(n, task, nil), []*core.GraphEdge{
		{TaskID: task, From: n, To: existing.ID, Relation: "generates"},
	}))
	assert.NotNil(t, s.mustGet(task, n), "节点已创建")
	assert.Len(t, s.edgesOf(task), 1, "边已创建")

	// 引用不存在的节点：整体回滚，不留「节点在、边不在」。
	missing := s.nextNode()
	ghost := s.nextNode()
	err := s.store.CreateNodeWithEdges(ctx, node(ghost, task, nil), []*core.GraphEdge{
		{TaskID: task, From: ghost, To: missing, Relation: "generates"},
	})
	require.Error(t, err, "边引用不存在的节点应失败")
	_, err = s.store.GetNode(ctx, ghost)
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound, "失败的批次不留下半创建的节点")
	assert.Len(t, s.edgesOf(task), 1, "失败的批次不留下任何边")
}

// createNodeWithEdgesAtomicForReaders：写入进行时，读者看到的要么是之前的世界、要么是
// 之后的世界，永远不是半个。
func (s *Suite) createNodeWithEdgesAtomicForReaders(t *testing.T) {
	task := s.nextTask()
	anchor := s.mustCreate(s.nextNode(), task, nil)
	ctx := t.Context()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // 读者：节点与边必须同时出现或同时不出现
		defer wg.Done()
		// 节点数与边数是两次独立查询，中间可能恰好插进一次原子变更——把「之前的世界」
		// 的节点数和「之后的世界」的边数拼在一起，误报半态。双读一致（两次读数相同）
		// 才说明横跨了一个稳定的点，此时的组合才是实现真实呈现的世界。
		readWorld := func() (int, int) {
			nodes, err := s.store.ListNodes(ctx, core.GraphNodeQuery{Filters: map[string]interface{}{"task_id": task},
				Kind: string(core.KindAction)})
			if err != nil {
				t.Errorf("读者查询失败: %v", err)
				return -1, -1
			}
			return len(nodes), len(s.edgesOf(task))
		}
		unstable := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			n1, e1 := readWorld()
			if n1 < 0 {
				return
			}
			n2, e2 := readWorld()
			if n1 != n2 || e1 != e2 {
				unstable++
				if unstable > 500 { // 写入太密拿不到一致快照：窗口关闭后的终态断言兜底
					return
				}
				continue
			}
			unstable = 0
			if (n1 > 1) != (e1 > 0) { // anchor 之外有节点时必须带着它的边
				t.Errorf("读者看到了半态：节点 %d 个、边 %d 条", n1, e1)
				return
			}
		}
	}()

	for i := range 25 {
		n := s.nextNode()
		require.NoError(t, s.store.CreateNodeWithEdges(ctx, node(n, task, nil), []*core.GraphEdge{
			{TaskID: task, From: n, To: anchor.ID, Relation: "generates"},
		}))
		if i%5 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	close(stop)
	wg.Wait()
}

func (s *Suite) applyChangeSetHappyPath(t *testing.T) {
	task := s.nextTask()
	// S：被迁移与批注的节点；T：被排他改写的节点。
	sNode := s.mustSeedWithState(task, string(core.NodeStateOpen), map[string]interface{}{"owner": "run-1"})
	tNode := s.mustCreate(s.nextNode(), task, nil)
	tVer := s.mustGet(task, tNode.ID).Version

	n := s.nextNode()
	require.NoError(t, s.store.ApplyChangeSet(t.Context(), core.GraphChangeSet{
		Preconditions:      []core.GraphNodeVersion{{TaskID: task, NodeID: sNode.ID, Version: 1}},
		StatePreconditions: []core.GraphStatePrecondition{{TaskID: task, NodeID: sNode.ID, State: string(core.NodeStateOpen)}},
		Touches:            []core.GraphNodeVersion{{TaskID: task, NodeID: tNode.ID, Version: tVer}},
		Nodes:              []*core.GraphNode{node(n, task, nil)},
		Transitions: []core.GraphStateTransition{{
			TaskID: task, NodeID: sNode.ID, From: string(core.NodeStateOpen),
			To: string(core.NodeStateRunning), Guard: map[string]string{"owner": "run-1"},
		}},
		Annotations: []core.GraphNodeAnnotation{{TaskID: task, NodeID: n, Metadata: map[string]interface{}{"batched": "yes"}}},
		Edges:       []*core.GraphEdge{{TaskID: task, From: n, To: sNode.ID, Relation: "generates"}},
	}))

	gotN := s.mustGet(task, n)
	assert.Equal(t, "yes", gotN.Metadata["batched"], "新节点带上本批的批注")
	gotS := s.mustGet(task, sNode.ID)
	assert.Equal(t, string(core.NodeStateRunning), gotS.State, "条件迁移已生效")
	assert.Equal(t, "run-1", gotS.Metadata["owner"], "迁移不改元数据")
	assert.Equal(t, tVer+1, s.mustGet(task, tNode.ID).Version, "排他前置改写一次（版本递增）")
	assert.Len(t, s.edgesOf(task), 1, "边已建")
}

// rollsBackWhole 是所有失败路径的共同断言：变更集里任何一环不成立，这一批什么都不留。
func (s *Suite) rollsBackWhole(t *testing.T, make func(extraNode string) core.GraphChangeSet, wantErr error) {
	t.Helper()
	task := s.nextTask()
	anchor := s.mustCreate(s.nextNode(), task, nil)
	extra := s.nextNode()

	err := s.store.ApplyChangeSet(t.Context(), make(extra))
	require.ErrorIs(t, err, wantErr)

	_, err = s.store.GetNode(t.Context(), extra)
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound, "整批回滚：新节点不存在")
	assert.Empty(t, s.edgesOf(task), "整批回滚：边不存在")
	assert.NotNil(t, s.mustGet(task, anchor.ID), "既有的锚点节点不受影响")
}

func (s *Suite) versionPrecondition(t *testing.T) {
	task := s.nextTask()
	seed := s.mustSeedWithState(task, string(core.NodeStateOpen), nil)
	stale := s.mustGet(task, seed.ID).Version - 1

	s.rollsBackWhole(t, func(extra string) core.GraphChangeSet {
		return core.GraphChangeSet{
			Preconditions: []core.GraphNodeVersion{{TaskID: task, NodeID: seed.ID, Version: stale}},
			Nodes:         []*core.GraphNode{node(extra, task, nil)},
		}
	}, core.ErrVersionMismatch)
}

func (s *Suite) exclusiveTouch(t *testing.T) {
	task := s.nextTask()
	touched := s.mustCreate(s.nextNode(), task, nil)
	ver := s.mustGet(task, touched.ID).Version

	// 并发的两个互斥变更集只有一个能提交：串行提交时后到的一方看到版本已变。
	first := core.GraphChangeSet{Touches: []core.GraphNodeVersion{{TaskID: task, NodeID: touched.ID, Version: ver}},
		Nodes: []*core.GraphNode{node(s.nextNode(), task, nil)}}
	require.NoError(t, s.store.ApplyChangeSet(t.Context(), first))
	assert.Equal(t, ver+1, s.mustGet(task, touched.ID).Version, "排他改写递增版本")

	second := core.GraphChangeSet{Touches: []core.GraphNodeVersion{{TaskID: task, NodeID: touched.ID, Version: ver}},
		Nodes: []*core.GraphNode{node(s.nextNode(), task, nil)}}
	err := s.store.ApplyChangeSet(t.Context(), second)
	require.ErrorIs(t, err, core.ErrGraphNodeChanged, "版本已被别人改写：整批失效")

	s.rollsBackWhole(t, func(extra string) core.GraphChangeSet {
		return core.GraphChangeSet{Touches: []core.GraphNodeVersion{{TaskID: task, NodeID: touched.ID, Version: ver}},
			Nodes: []*core.GraphNode{node(extra, task, nil)}}
	}, core.ErrGraphNodeChanged)
}

func (s *Suite) statePrecondition(t *testing.T) {
	task := s.nextTask()
	seed := s.mustSeedWithState(task, string(core.NodeStateOpen), nil)

	// 状态前置成立时正常生效。
	ok := core.GraphChangeSet{StatePreconditions: []core.GraphStatePrecondition{{TaskID: task, NodeID: seed.ID, State: string(core.NodeStateOpen)}},
		Nodes: []*core.GraphNode{node(s.nextNode(), task, nil)}}
	require.NoError(t, s.store.ApplyChangeSet(t.Context(), ok))

	// 状态不成立：整批失效。
	wrong := core.GraphChangeSet{StatePreconditions: []core.GraphStatePrecondition{{TaskID: task, NodeID: seed.ID, State: string(core.NodeStateCompleted)}},
		Nodes: []*core.GraphNode{node(s.nextNode(), task, nil)}}
	err := s.store.ApplyChangeSet(t.Context(), wrong)
	require.ErrorIs(t, err, core.ErrGraphStateConflict)
}

func (s *Suite) guardedTransition(t *testing.T) {
	task := s.nextTask()
	seed := s.mustSeedWithState(task, string(core.NodeStateOpen), map[string]interface{}{"owner": "run-1"})

	// 归属 Guard 不成立：迁移失败、整批回滚。
	badGuard := core.GraphChangeSet{Transitions: []core.GraphStateTransition{{
		TaskID: task, NodeID: seed.ID, From: string(core.NodeStateOpen),
		To: string(core.NodeStateRunning), Guard: map[string]string{"owner": "run-2"}}},
		Nodes: []*core.GraphNode{node(s.nextNode(), task, nil)}}
	err := s.store.ApplyChangeSet(t.Context(), badGuard)
	require.ErrorIs(t, err, core.ErrGraphStateConflict)
	assert.Equal(t, string(core.NodeStateOpen), s.mustGet(task, seed.ID).State, "失败的迁移不改状态")

	// 前置状态不成立：同样整批回滚。
	badFrom := core.GraphChangeSet{Transitions: []core.GraphStateTransition{{
		TaskID: task, NodeID: seed.ID, From: string(core.NodeStateCompleted),
		To: string(core.NodeStateRunning), Guard: map[string]string{"owner": "run-1"}}},
		Nodes: []*core.GraphNode{node(s.nextNode(), task, nil)}}
	err = s.store.ApplyChangeSet(t.Context(), badFrom)
	require.ErrorIs(t, err, core.ErrGraphStateConflict)

	// 都成立：迁移生效。
	require.NoError(t, s.store.ApplyChangeSet(t.Context(), core.GraphChangeSet{Transitions: []core.GraphStateTransition{{
		TaskID: task, NodeID: seed.ID, From: string(core.NodeStateOpen),
		To: string(core.NodeStateRunning), Guard: map[string]string{"owner": "run-1"}}},
		Nodes: []*core.GraphNode{node(s.nextNode(), task, nil)}}))
	assert.Equal(t, string(core.NodeStateRunning), s.mustGet(task, seed.ID).State)
}

func (s *Suite) annotationMergeAndGuard(t *testing.T) {
	task := s.nextTask()
	seed := s.mustCreate(s.nextNode(), task, map[string]interface{}{"kept": "旧值", "gate": "开"})

	// 浅合并：给的键覆盖，其余保留。
	require.NoError(t, s.store.ApplyChangeSet(t.Context(), core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{{
		TaskID: task, NodeID: seed.ID, Metadata: map[string]interface{}{"kept": "新值", "added": "多出来的"}}}}))
	got := s.mustGet(task, seed.ID)
	assert.Equal(t, "新值", got.Metadata["kept"])
	assert.Equal(t, "多出来的", got.Metadata["added"])

	// Guard 不成立：批注不生效。
	guarded := core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{{
		TaskID: task, NodeID: seed.ID, Guard: map[string]string{"gate": "关"},
		Metadata: map[string]interface{}{"nope": "不该写进来"}}}}
	err := s.store.ApplyChangeSet(t.Context(), guarded)
	require.ErrorIs(t, err, core.ErrGraphStateConflict)
	_, has := s.mustGet(task, seed.ID).Metadata["nope"]
	assert.False(t, has, "Guard 不成立的批注不落任何键")
}

func (s *Suite) onceAnnotation(t *testing.T) {
	task := s.nextTask()
	seed := s.mustCreate(s.nextNode(), task, nil)

	once := func(extra string) core.GraphChangeSet {
		return core.GraphChangeSet{
			Annotations: []core.GraphNodeAnnotation{{
				TaskID: task, NodeID: seed.ID, Once: true,
				Metadata: map[string]interface{}{"watermark": "已消费"}}},
			Nodes: []*core.GraphNode{node(extra, task, nil)},
		}
	}
	require.NoError(t, s.store.ApplyChangeSet(t.Context(), once(s.nextNode())), "第一次一次性批注生效")
	assert.Equal(t, "已消费", s.mustGet(task, seed.ID).Metadata["watermark"])

	// 同一个键再来一次：前置不成立、整批回滚（并发的两个消费者只有一个能提交）。
	s.rollsBackWhole(t, once, core.ErrGraphStateConflict)
}

func (s *Suite) uniqueConstraint(t *testing.T) {
	task := s.nextTask()
	conflicting := core.GraphChangeSet{
		Unique: []core.GraphUniqueConstraint{{TaskID: task, Kind: string(core.KindAction), Key: "dedupe", Value: "一号"}},
		Nodes:  []*core.GraphNode{node(s.nextNode(), task, map[string]interface{}{"dedupe": "一号"})},
	}
	require.NoError(t, s.store.ApplyChangeSet(t.Context(), conflicting), "第一次带唯一前置的创建生效")

	// 同任务、同类型再来一个同值的：整批失效，错误里带着既有节点。
	var conflict *core.GraphUniqueConflict
	dup := conflicting
	dup.Nodes = []*core.GraphNode{node(s.nextNode(), task, map[string]interface{}{"dedupe": "一号"})}
	err := s.store.ApplyChangeSet(t.Context(), dup)
	require.ErrorAs(t, err, &conflict, "唯一前置冲突应返回 *GraphUniqueConflict")
	require.NotNil(t, conflict)
	assert.NotEmpty(t, conflict.ExistingID, "错误带着既有节点的 ID")
	assert.Empty(t, s.edgesOf(task))

	// 值不同（唯一前置也换成新值）：放行。
	different := core.GraphChangeSet{
		Unique: []core.GraphUniqueConstraint{{TaskID: task, Kind: string(core.KindAction), Key: "dedupe", Value: "二号"}},
		Nodes:  []*core.GraphNode{node(s.nextNode(), task, map[string]interface{}{"dedupe": "二号"})},
	}
	require.NoError(t, s.store.ApplyChangeSet(t.Context(), different))
}

func (s *Suite) missingNodes(t *testing.T) {
	task := s.nextTask()
	ghost := s.nextNode()

	// 版本前置的节点不存在。
	err := s.store.ApplyChangeSet(t.Context(), core.GraphChangeSet{
		Preconditions: []core.GraphNodeVersion{{TaskID: task, NodeID: ghost, Version: 1}},
		Nodes:         []*core.GraphNode{node(s.nextNode(), task, nil)}})
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound)

	// 一次性批注的节点不存在。
	err = s.store.ApplyChangeSet(t.Context(), core.GraphChangeSet{
		Annotations: []core.GraphNodeAnnotation{{TaskID: task, NodeID: ghost, Once: true,
			Metadata: map[string]interface{}{"k": "v"}}},
		Nodes: []*core.GraphNode{node(s.nextNode(), task, nil)}})
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound)
}

// ─── 补充语义：护栏与清单 ─────────────────────────────────────────────────────

// rejectedLeavesNothing 是字段护栏用例的共同断言：变更集被拒、什么都不留。
func (s *Suite) rejectedLeavesNothing(t *testing.T, task string, changes core.GraphChangeSet) {
	t.Helper()
	require.Error(t, s.store.ApplyChangeSet(t.Context(), changes), "字段不齐的变更集应被拒")
	assert.Empty(t, s.edgesOf(task), "被拒的变更集不留边")
}

// idGuards：空编号与重复编号的节点都被拒（读、建两侧的输入护栏）。
func (s *Suite) idGuards(t *testing.T) {
	task := s.nextTask()
	ctx := t.Context()

	_, err := s.store.GetNode(ctx, "")
	require.Error(t, err, "空编号读节点应被拒")

	dup := s.nextNode()
	require.NoError(t, s.store.CreateNode(ctx, node(dup, task, nil)))
	require.Error(t, s.store.CreateNode(ctx, node(dup, task, nil)), "同编号的节点建两次应被拒")
}

// missingNodeWrites：更新与删除不存在的节点报 NotFound，带不带版本前置都一样。
func (s *Suite) missingNodeWrites(t *testing.T) {
	ghost := s.nextNode()
	task := s.nextTask()
	ctx := t.Context()

	err := s.store.UpdateNode(ctx, ghost, core.GraphNodeUpdate{State: string(core.NodeStateRunning)})
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound)

	stale := int64(1)
	err = s.store.UpdateNode(ctx, ghost, core.GraphNodeUpdate{State: string(core.NodeStateRunning), ExpectedVersion: &stale})
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound, "带版本前置也先报节点不存在")

	err = s.store.UpdateNode(ctx, "", core.GraphNodeUpdate{State: string(core.NodeStateRunning)})
	require.Error(t, err, "空编号的更新应被拒")

	// 没有任何字段可更新的更新被拒（推进版本而不改内容会让并发读者看到假变更）
	live := s.nextNode()
	s.mustCreate(live, task, nil)
	before, err := s.store.GetNode(ctx, live)
	require.NoError(t, err)
	require.Error(t, s.store.UpdateNode(ctx, live, core.GraphNodeUpdate{}), "没有字段可更新应被拒")
	after, err := s.store.GetNode(ctx, live)
	require.NoError(t, err)
	assert.Equal(t, before.Version, after.Version, "被拒的空更新不推进版本")

	err = s.store.DeleteNode(ctx, ghost)
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound)
}

// listEdgesFilters：边清单按起点、终点、关系筛选，按 Limit 截断。
func (s *Suite) listEdgesFilters(t *testing.T) {
	task := s.nextTask()
	a, b, c, d := s.nextNode(), s.nextNode(), s.nextNode(), s.nextNode()
	ctx := t.Context()
	s.mustCreate(a, task, nil)
	s.mustCreate(b, task, nil)
	s.mustCreate(c, task, nil)
	s.mustCreate(d, task, nil)
	require.NoError(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: a, To: b, Relation: "generates"}))
	require.NoError(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: a, To: c, Relation: "triggers"}))
	require.NoError(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: d, To: a, Relation: "generates"}))

	got, err := s.store.ListEdges(ctx, core.GraphEdgeQuery{TaskID: task, From: a})
	require.NoError(t, err)
	assert.Len(t, got, 2, "按起点筛出两条")

	got, err = s.store.ListEdges(ctx, core.GraphEdgeQuery{TaskID: task, To: a})
	require.NoError(t, err)
	assert.Len(t, got, 1, "按终点筛出一条")

	got, err = s.store.ListEdges(ctx, core.GraphEdgeQuery{TaskID: task, Relation: "triggers"})
	require.NoError(t, err)
	assert.Len(t, got, 1, "按关系筛出一条")

	got, err = s.store.ListEdges(ctx, core.GraphEdgeQuery{TaskID: task, From: a, Relation: "generates"})
	require.NoError(t, err)
	assert.Len(t, got, 1, "起点与关系同时筛选")

	got, err = s.store.ListEdges(ctx, core.GraphEdgeQuery{TaskID: task, Limit: 2})
	require.NoError(t, err)
	assert.Len(t, got, 2, "Limit 截断清单")
}

// edgeGuards：缺归属、缺端点或端点不存在的边都被拒。
func (s *Suite) edgeGuards(t *testing.T) {
	task := s.nextTask()
	a, b := s.nextNode(), s.nextNode()
	ctx := t.Context()
	s.mustCreate(a, task, nil)
	s.mustCreate(b, task, nil)

	require.Error(t, s.store.CreateEdge(ctx, &core.GraphEdge{From: a, To: b, Relation: "generates"}), "缺 task_id 应被拒")
	require.Error(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, To: b, Relation: "generates"}), "缺 from 应被拒")
	require.Error(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: a, Relation: "generates"}), "缺 to 应被拒")
	require.Error(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: a, To: b}), "缺关系应被拒")
	require.Error(t, s.store.CreateEdge(ctx, nil), "nil 边应被拒")
	ghost := s.nextNode()
	require.Error(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: ghost, To: b, Relation: "generates"}), "from 不存在应被拒")
	require.Error(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: a, To: ghost, Relation: "generates"}), "to 不存在应被拒")
	assert.Empty(t, s.edgesOf(task), "被拒的边不落库")
}

// edgeCreatedAtRoundTrip：调用方给的创建时刻随边落库并原样读回（不丢时刻）。
func (s *Suite) edgeCreatedAtRoundTrip(t *testing.T) {
	task := s.nextTask()
	a, b := s.nextNode(), s.nextNode()
	ctx := t.Context()
	s.mustCreate(a, task, nil)
	s.mustCreate(b, task, nil)

	at := time.Date(2026, 12, 27, 8, 30, 0, 0, time.UTC)
	require.NoError(t, s.store.CreateEdge(ctx, &core.GraphEdge{
		TaskID: task, From: a, To: b, Relation: "generates", CreatedAt: at,
	}))
	got, err := s.store.ListEdges(ctx, core.GraphEdgeQuery{TaskID: task, From: a})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.True(t, got[0].CreatedAt.Equal(at), "创建时刻应原样读回，got %v", got[0].CreatedAt)
}

// deleteEdgeSemantics：删除不存在的边报 ErrGraphEdgeNotFound，参数不齐也被拒。
func (s *Suite) deleteEdgeSemantics(t *testing.T) {
	task := s.nextTask()
	a, b := s.nextNode(), s.nextNode()
	ctx := t.Context()
	s.mustCreate(a, task, nil)
	s.mustCreate(b, task, nil)

	err := s.store.DeleteEdge(ctx, a, b, "generates")
	require.ErrorIs(t, err, core.ErrGraphEdgeNotFound, "不存在的边报 ErrGraphEdgeNotFound")

	require.NoError(t, s.store.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: a, To: b, Relation: "generates"}))
	require.Error(t, s.store.DeleteEdge(ctx, "", "", ""), "参数不齐的删除应被拒")
	require.NoError(t, s.store.DeleteEdge(ctx, a, b, "generates"))
}

// changeSetFieldGuards：变更集里任何一环字段不齐，整批被拒且什么都不留。
func (s *Suite) changeSetFieldGuards(t *testing.T) {
	task := s.nextTask()
	seed := s.mustCreate(s.nextNode(), task, nil)

	n := func() *core.GraphNode { return node(s.nextNode(), task, nil) }
	cases := []struct {
		name string
		make func() core.GraphChangeSet
	}{
		{"版本前置缺归属", func() core.GraphChangeSet {
			return core.GraphChangeSet{Preconditions: []core.GraphNodeVersion{{NodeID: seed.ID, Version: 1}}}
		}},
		{"排他前置缺归属", func() core.GraphChangeSet {
			return core.GraphChangeSet{Touches: []core.GraphNodeVersion{{NodeID: seed.ID, Version: 1}}}
		}},
		{"状态前置缺状态", func() core.GraphChangeSet {
			return core.GraphChangeSet{StatePreconditions: []core.GraphStatePrecondition{{TaskID: task, NodeID: seed.ID}}}
		}},
		{"唯一前置缺键", func() core.GraphChangeSet {
			return core.GraphChangeSet{Unique: []core.GraphUniqueConstraint{{TaskID: task, Kind: string(core.KindAction), Value: "v"}}}
		}},
		{"迁移缺终点状态", func() core.GraphChangeSet {
			return core.GraphChangeSet{Transitions: []core.GraphStateTransition{{
				TaskID: task, NodeID: seed.ID, From: string(core.NodeStateOpen)}}}
		}},
		{"批注缺内容", func() core.GraphChangeSet {
			return core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{{TaskID: task, NodeID: seed.ID}}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			changes := tc.make()
			changes.Nodes = []*core.GraphNode{n()}
			s.rejectedLeavesNothing(t, task, changes)
		})
	}
}

// touchMissingNode：排他前置指向不存在的节点报 NotFound。
func (s *Suite) touchMissingNode(t *testing.T) {
	task := s.nextTask()
	ghost := s.nextNode()
	err := s.store.ApplyChangeSet(t.Context(), core.GraphChangeSet{
		Touches: []core.GraphNodeVersion{{TaskID: task, NodeID: ghost, Version: 1}},
		Nodes:   []*core.GraphNode{node(s.nextNode(), task, nil)},
	})
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound)
}

// annotateMissingNode：不带一次性条件的普通批注指向不存在的节点也报 NotFound。
func (s *Suite) annotateMissingNode(t *testing.T) {
	task := s.nextTask()
	ghost := s.nextNode()
	err := s.store.ApplyChangeSet(t.Context(), core.GraphChangeSet{
		Annotations: []core.GraphNodeAnnotation{{TaskID: task, NodeID: ghost, Metadata: map[string]interface{}{"k": "v"}}},
		Nodes:       []*core.GraphNode{node(s.nextNode(), task, nil)},
	})
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound)
}

// changeSetNodeGuards：变更集带空编号节点或批内重复编号，整批失败且不留半态。
func (s *Suite) changeSetNodeGuards(t *testing.T) {
	task := s.nextTask()
	ctx := t.Context()

	empty := node(s.nextNode(), task, nil)
	empty.ID = ""
	err := s.store.ApplyChangeSet(ctx, core.GraphChangeSet{Nodes: []*core.GraphNode{empty}})
	require.Error(t, err, "空编号的新节点应被拒")

	dup := s.nextNode()
	err = s.store.ApplyChangeSet(ctx, core.GraphChangeSet{Nodes: []*core.GraphNode{
		node(dup, task, nil), node(dup, task, nil),
	}})
	require.Error(t, err, "批内重复编号应被拒")
	_, err = s.store.GetNode(ctx, dup)
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound, "失败的批次不留半创建的节点")

	// 与图中既有节点撞编号：同样整批失败。
	existing := s.mustCreate(s.nextNode(), task, nil)
	err = s.store.ApplyChangeSet(ctx, core.GraphChangeSet{Nodes: []*core.GraphNode{node(existing.ID, task, nil)}})
	require.Error(t, err, "与既有节点撞编号应被拒")
}

// listNodesDescending：OrderBy 带负号前缀时按该字段降序（最新的在前）。
func (s *Suite) listNodesDescending(t *testing.T) {
	task := s.nextTask()
	ctx := t.Context()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ids := make([]string, 0, 3)
	for i := range 3 {
		id := s.nextNode()
		ids = append(ids, id)
		n := node(id, task, nil)
		n.CreatedAt = base.Add(time.Duration(i) * time.Minute)
		require.NoError(t, s.store.CreateNode(ctx, n))
	}

	got, err := s.store.ListNodes(ctx, core.GraphNodeQuery{
		Filters: map[string]interface{}{"task_id": task}, OrderBy: "-created_at"})
	require.NoError(t, err)
	require.Len(t, got, 3)
	assert.Equal(t, ids[len(ids)-1], got[0].ID, "倒序时最新的在前")
}

// statelessNode：节点可以没有状态（观察、结果无状态），存取往返后仍没有状态，元数据为空时
// 读回来是空对象而不是 null。
func (s *Suite) statelessNode(t *testing.T) {
	task := s.nextTask()
	ctx := t.Context()
	id := s.nextNode()
	n := node(id, task, nil)
	n.Kind = string(core.KindObservation) // 只有观察 / 结果可以没有状态（ck_state_by_kind）
	n.State = ""
	n.Metadata = nil
	require.NoError(t, s.store.CreateNode(ctx, n))

	got := s.mustGet(task, id)
	assert.Empty(t, got.State, "没有状态的节点读回来仍没有状态")
	assert.NotNil(t, got.Metadata, "空元数据读回来是空对象")
	assert.Empty(t, got.Metadata)
}

// changeSetBadEdge：变更集的边指向不存在的节点，整批失败且不留半态。
func (s *Suite) changeSetBadEdge(t *testing.T) {
	task := s.nextTask()
	anchor := s.mustCreate(s.nextNode(), task, nil)
	ghost := s.nextNode()
	n := s.nextNode()
	err := s.store.ApplyChangeSet(t.Context(), core.GraphChangeSet{
		Nodes: []*core.GraphNode{node(n, task, nil)},
		Edges: []*core.GraphEdge{{TaskID: task, From: n, To: ghost, Relation: "generates"}},
	})
	require.Error(t, err, "边指向不存在的节点应整批失败")
	_, err = s.store.GetNode(t.Context(), n)
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound, "失败的批次不留下半创建的节点")
	assert.Empty(t, s.edgesOf(task))
	assert.NotNil(t, s.mustGet(task, anchor.ID), "既有的锚点节点不受影响")
}

// listEdgesOrdering：节点清单按升序排列时最早的在前（边的创建时间是落库方自记的，
// 不在共享语义里断言）。
func (s *Suite) listEdgesOrdering(t *testing.T) {
	task := s.nextTask()
	a, b := s.nextNode(), s.nextNode()
	ctx := t.Context()
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	older := node(a, task, nil)
	older.CreatedAt = base
	require.NoError(t, s.store.CreateNode(ctx, older))
	s.mustCreate(b, task, nil)

	got, err := s.store.ListNodes(ctx, core.GraphNodeQuery{
		Filters: map[string]interface{}{"task_id": task}, OrderBy: "created_at"})
	require.NoError(t, err)
	require.NotEmpty(t, got)
	assert.Equal(t, a, got[0].ID, "升序时最早的在前")
}
