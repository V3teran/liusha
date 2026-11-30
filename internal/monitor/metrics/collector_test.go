package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

func addNodes(t *testing.T, g *explorationgraph.Store, kind core.NodeKind, n int, at time.Time) {
	t.Helper()
	for i := 0; i < n; i++ {
		_, err := g.CreateNode(context.Background(), explorationgraph.Node{
			ID: fmt.Sprintf("%s-%d-%d", kind, at.UnixNano(), i), TaskID: "t", Kind: kind,
			Content: json.RawMessage(`{}`), CreatedAt: at,
		})
		require.NoError(t, err)
	}
}

func TestSnapshot_CountsTheLastHour(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	g := explorationgraph.NewMemoryStore()
	addNodes(t, g, core.KindAction, 10, now.Add(-10*time.Minute))
	addNodes(t, g, core.KindResult, 1, now.Add(-5*time.Minute))
	c := &Collector{graph: g, taskID: "t", now: func() time.Time { return now }}

	s, err := c.Snapshot(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 10.0, s.ActionRatePerHour)
	assert.Equal(t, 1.0, s.ResultRatePerHour)
	assert.InDelta(t, 0.1, s.AvgResultActionRatio, 1e-9)
}

// 速率按节点的创建时间算：续跑时读到的两小时前的动作不是「本小时」的；没有新节点时窗口
// 照样往前走，过了一小时旧值自然归零（不必等下一次写入才淘汰）。
func TestSnapshot_OldNodesAgeOut(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	g := explorationgraph.NewMemoryStore()
	addNodes(t, g, core.KindAction, 3, now.Add(-2*time.Hour))
	addNodes(t, g, core.KindAction, 2, now.Add(-30*time.Minute))
	c := &Collector{graph: g, taskID: "t", now: func() time.Time { return now }}

	s, err := c.Snapshot(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2.0, s.ActionRatePerHour, "两小时前的动作不计入")

	c.now = func() time.Time { return now.Add(time.Hour) }
	s, err = c.Snapshot(context.Background())
	require.NoError(t, err)
	assert.Zero(t, s.ActionRatePerHour, "一小时没有新动作，速率归零")
	assert.Zero(t, s.AvgResultActionRatio)
}

func TestSnapshot_EmptyGraph(t *testing.T) {
	s, err := NewCollector(explorationgraph.NewMemoryStore(), "t").Snapshot(context.Background())
	require.NoError(t, err)
	assert.Equal(t, Snapshot{}, s)
}
