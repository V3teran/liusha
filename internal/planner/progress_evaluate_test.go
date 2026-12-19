package planner

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/graphtools"
)

// 进展评估里同样写出动作预算，已用按「被认领过即算」的口径——与预算的判定、摘要里的那一句是同一句；
// 不设预算时没有这一行。
func TestProgressEvaluateTool_ShowsTheActionBudget(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	ctx := graphtools.WithTaskID(context.Background(), "t-budget")
	running, done, open := explorationgraph.StateRunning, explorationgraph.StateCompleted, explorationgraph.StateOpen
	claimed := json.RawMessage(`{"claimed_by":"run-1"}`)
	for _, n := range []explorationgraph.Node{
		{ID: "a1", TaskID: "t-budget", Kind: core.KindAction, State: &done, SourceType: explorationgraph.SourcePlanner,
			Content: []byte(`{"instruction":"做过"}`), Metadata: claimed},
		{ID: "a2", TaskID: "t-budget", Kind: core.KindAction, State: &running, SourceType: explorationgraph.SourcePlanner,
			Content: []byte(`{"instruction":"在做"}`), Metadata: claimed},
		{ID: "a3", TaskID: "t-budget", Kind: core.KindAction, State: &open, SourceType: explorationgraph.SourcePlanner,
			Content: []byte(`{"instruction":"待做"}`)},
	} {
		_, err := store.CreateNode(ctx, n)
		require.NoError(t, err)
	}

	res, err := NewProgressEvaluateTool(store, 0).Execute(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.NotContains(t, res.Output, "动作预算")

	res, err = NewProgressEvaluateTool(store, 4).Execute(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "- 已坐实结果: 0\n- 动作预算: 已用 2 / 上限 4\n", "待执行的不算已用，被认领过的不论结局都算")
}

// 规划者的两个图工具读的是同一个 ctx 上的任务编号：规划引擎经 graphtools.WithTaskID 注入一次，
// graph_read 与 progress_evaluate 都取得到。
func TestProgressEvaluateTool_ReadsTaskIDLikeGraphRead(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	tool := NewProgressEvaluateTool(store, 0)

	res, err := tool.Execute(context.Background(), nil)
	require.NoError(t, err)
	assert.Equal(t, "task_id not in context", res.Error)

	res, err = tool.Execute(graphtools.WithTaskID(context.Background(), "t-ctx"), nil)
	require.NoError(t, err)
	require.Empty(t, res.Error)
	assert.Contains(t, res.Output, "## 任务进展")
}
