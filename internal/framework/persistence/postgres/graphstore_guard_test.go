//go:build integration

package postgres

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/core"
)

// 写入侧的输入护栏：缺编号、缺类型、缺归属、缺关系、边为 nil、元数据序列化不开都拒绝，
// 不写半行。内存实现不校验这些（nil 边甚至会崩），这是 PostgreSQL 实现自己的护栏。
func TestGraphStore_InputValidation(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	s := NewGraphStore(pool)
	ctx := t.Context()
	dbtest.SeedTask(t, pool, "11111111-1111-4111-8111-111111111111")
	task := "11111111-1111-4111-8111-111111111111"

	n := func() *core.GraphNode {
		return &core.GraphNode{ID: "a0000001-0000-4000-8000-000000000001", TaskID: task,
			Kind: string(core.KindAction), State: "open", Content: json.RawMessage(`{}`), Metadata: map[string]interface{}{}}
	}

	require.Error(t, s.CreateNode(ctx, nil), "nil 节点应被拒")
	badKind := n()
	badKind.Kind = ""
	require.Error(t, s.CreateNode(ctx, badKind), "缺类型应被拒")
	badTask := n()
	badTask.TaskID = ""
	require.Error(t, s.CreateNode(ctx, badTask), "缺归属应被拒")
	stateless := n()
	stateless.ID = "a0000001-0000-4000-8000-000000000002"
	stateless.Kind = string(core.KindObservation)
	stateless.State = ""
	require.NoError(t, s.CreateNode(ctx, stateless), "观察节点没有状态是合法的")
	unmarshalable := n()
	unmarshalable.Metadata = map[string]interface{}{"k": make(chan int)}
	require.Error(t, s.CreateNode(ctx, unmarshalable), "序列化不开的元数据应被拒")

	existing := n()
	require.NoError(t, s.CreateNode(ctx, existing))

	require.Error(t, s.UpdateNode(ctx, "", core.GraphNodeUpdate{State: "open"}), "空编号的更新应被拒")
	require.Error(t, s.UpdateNode(ctx, existing.ID, core.GraphNodeUpdate{}), "没有字段可更新应被拒")
	require.Error(t, s.UpdateNode(ctx, existing.ID, core.GraphNodeUpdate{Metadata: map[string]interface{}{"k": make(chan int)}}),
		"序列化不开的元数据更新应被拒")

	require.Error(t, s.DeleteNode(ctx, ""), "空编号的删除应被拒")

	require.Error(t, s.CreateEdge(ctx, nil), "nil 边应被拒")
	noRel := &core.GraphEdge{TaskID: task, From: existing.ID, To: existing.ID}
	require.Error(t, s.CreateEdge(ctx, noRel), "缺关系应被拒")
}

// 显式给定的创建时间照实落库（边的创建时间随边读写往返，内存实现会丢掉它）。
func TestGraphStore_EdgeCreatedAtRoundTrips(t *testing.T) {
	pool := dbtest.NewPgPool(t)
	t.Cleanup(pool.Close)
	s := NewGraphStore(pool)
	ctx := t.Context()
	task := "11111111-1111-4111-8111-111111111112"
	dbtest.SeedTask(t, pool, task)
	a := "a0000002-0000-4000-8000-000000000001"
	b := "a0000002-0000-4000-8000-000000000002"
	for _, id := range []string{a, b} {
		require.NoError(t, s.CreateNode(ctx, &core.GraphNode{ID: id, TaskID: task,
			Kind: string(core.KindAction), State: "open", Content: json.RawMessage(`{}`), Metadata: map[string]interface{}{}}))
	}
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, s.CreateEdge(ctx, &core.GraphEdge{TaskID: task, From: a, To: b, Relation: "generates", CreatedAt: base}))

	edges, err := s.ListEdges(ctx, core.GraphEdgeQuery{TaskID: task, From: a})
	require.NoError(t, err)
	require.Len(t, edges, 1)
	assert.Equal(t, base.Unix(), edges[0].CreatedAt.Unix())
}
