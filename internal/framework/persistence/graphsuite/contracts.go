package graphsuite

import (
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/core"
)

func (s *Suite) nodeInputContract() {
	t := s.t
	ctx := t.Context()
	task := s.nextTask()
	noKind := node(s.nextNode(), task, nil)
	noKind.Kind = ""
	for _, bad := range []*core.GraphNode{
		noKind, node(s.nextNode(), "", nil), node("", task, nil),
		node(s.nextNode(), task, map[string]any{"bad": make(chan int)}), nil,
	} {
		require.Error(t, s.store.CreateNode(ctx, bad))
		first := node(s.nextNode(), task, nil)
		require.Error(t, s.store.ApplyChangeSet(ctx, core.GraphChangeSet{Nodes: []*core.GraphNode{first, bad}}))
		_, err := s.store.GetNode(ctx, first.ID)
		require.ErrorIs(t, err, core.ErrGraphNodeNotFound)
	}
	_, err := s.store.GetNode(ctx, "")
	require.Error(t, err)
	require.NotErrorIs(t, err, core.ErrGraphNodeNotFound)
	err = s.store.DeleteNode(ctx, "")
	require.Error(t, err)
	require.NotErrorIs(t, err, core.ErrGraphNodeNotFound)
}

func (s *Suite) edgeInputContract() {
	t := s.t
	ctx := t.Context()
	task := s.nextTask()
	anchor := s.mustCreate(s.nextNode(), task, nil)
	child := node(s.nextNode(), task, nil)
	bad := &core.GraphEdge{TaskID: task, From: anchor.ID, To: child.ID}
	require.Error(t, s.store.CreateNodeWithEdges(ctx, child, []*core.GraphEdge{bad}))
	_, err := s.store.GetNode(ctx, child.ID)
	require.ErrorIs(t, err, core.ErrGraphNodeNotFound)
	edges, err := s.store.ListEdges(ctx, core.GraphEdgeQuery{TaskID: task})
	require.NoError(t, err)
	assert.Empty(t, edges)
}

// 写入参数和读到的快照都不应成为绕过 UpdateNode 的写入口。
func (s *Suite) metadataIsolation() {
	t := s.t
	ctx := t.Context()
	task, id := s.nextTask(), s.nextNode()
	children := []any{map[string]any{"name": "原值"}}
	s.mustCreate(id, task, map[string]any{"children": children})
	children[0] = "修改输入"
	first := s.mustGet(task, id)
	require.Equal(t, []any{map[string]any{"name": "原值"}}, first.Metadata["children"])
	first.Metadata["children"].([]any)[0].(map[string]any)["name"] = "修改快照"
	second := s.mustGet(task, id)
	assert.Equal(t, []any{map[string]any{"name": "原值"}}, second.Metadata["children"])
	assert.Equal(t, first.Version, second.Version)

	labels := []string{"甲"}
	require.NoError(t, s.store.UpdateNode(ctx, id, core.GraphNodeUpdate{Metadata: map[string]any{"labels": labels}}))
	labels[0] = "乙"
	info := map[string]any{"status": "原值"}
	require.NoError(t, s.store.ApplyChangeSet(ctx, core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{
		{TaskID: task, NodeID: id, Metadata: map[string]any{"info": info}},
	}}))
	info["status"] = "改变批注"
	nodes, err := s.store.ListNodes(ctx, core.GraphNodeQuery{Filters: map[string]any{"task_id": task}})
	require.NoError(t, err)
	require.Len(t, nodes, 1)
	assert.Equal(t, []any{"甲"}, nodes[0].Metadata["labels"])
	require.Equal(t, map[string]any{"status": "原值"}, nodes[0].Metadata["info"])
	nodes[0].Metadata["info"].(map[string]any)["status"] = "修改列表"
	assert.Equal(t, map[string]any{"status": "原值"}, s.mustGet(task, id).Metadata["info"])

	before := s.mustGet(task, id)
	bad := map[string]any{"bad": make(chan int)}
	require.Error(t, s.store.UpdateNode(ctx, id, core.GraphNodeUpdate{Metadata: bad, State: string(core.NodeStateRunning)}))
	require.Error(t, s.store.ApplyChangeSet(ctx, core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{
		{TaskID: task, NodeID: id, Metadata: map[string]any{"extra": true}},
		{TaskID: task, NodeID: id, Metadata: bad},
	}}))
	assert.Equal(t, before, s.mustGet(task, id))
}

func (s *Suite) defaultListOrder() {
	t := s.t
	ctx := t.Context()
	task := s.nextTask()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ids := []string{s.nextNode(), s.nextNode(), s.nextNode()}
	for i, id := range ids {
		n := node(id, task, nil)
		n.CreatedAt = base.Add(time.Duration(i) * time.Minute)
		require.NoError(t, s.store.CreateNode(ctx, n))
		if i != 0 {
			require.NoError(t, s.store.CreateEdge(ctx, &core.GraphEdge{
				TaskID: task, From: ids[0], To: id, Relation: "generates", CreatedAt: n.CreatedAt,
			}))
		}
	}
	nodes, err := s.store.ListNodes(ctx, core.GraphNodeQuery{Filters: map[string]any{"task_id": task}, Limit: 1})
	require.NoError(t, err)
	require.Len(t, nodes, 1)
	assert.Equal(t, ids[2], nodes[0].ID)
	edges, err := s.store.ListEdges(ctx, core.GraphEdgeQuery{TaskID: task, Limit: 1})
	require.NoError(t, err)
	require.Len(t, edges, 1)
	assert.Equal(t, ids[2], edges[0].To)
}

// 节点落库时更新时间就是创建时间，调用方单给的更新时间不生效。先后只能写在创建时间上：在时钟
// 粒度粗的平台上几个节点的创建时刻相同，靠「先创建的更早」排先后并不可靠。
func (s *Suite) creationTimestamps() {
	t := s.t
	ctx := t.Context()
	task := s.nextTask()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	onlyUpdated := node(s.nextNode(), task, nil)
	onlyUpdated.UpdatedAt = at
	require.NoError(t, s.store.CreateNode(ctx, onlyUpdated))
	stored := s.mustGet(task, onlyUpdated.ID)
	assert.True(t, stored.CreatedAt.Equal(stored.UpdatedAt))
	assert.False(t, stored.UpdatedAt.Equal(at), "单给的更新时间不生效")

	both := node(s.nextNode(), task, nil)
	both.CreatedAt, both.UpdatedAt = at, at.Add(time.Minute)
	require.NoError(t, s.store.CreateNode(ctx, both))
	stored = s.mustGet(task, both.ID)
	assert.True(t, stored.UpdatedAt.Equal(at), "更新时间跟着创建时间走，不取单给的那个")
}
