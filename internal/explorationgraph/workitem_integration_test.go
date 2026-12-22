//go:build integration

package explorationgraph

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/workgroup"
)

// 消息引用的工作项：节点与它此刻的主文本（目标取 description、动作取 instruction、观察与结果取
// statement），按传入的编号顺序交回；过长的主文本截到够认出是哪一件事，假设按「假设」认。
// 不属于这个任务的、根本不存在的编号整体拒绝——消息里不留指向别处的引用。
func TestWorkItems(t *testing.T) {
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, other := uuid.NewString(), uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	dbtest.SeedTask(t, pool, other)

	objective, action, result, hypothesis := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	open, pending := StateOpen, VerificationPending
	for _, n := range []Node{
		{ID: objective, TaskID: taskID, Kind: core.KindObjective, State: &open, SourceType: SourceUser, Content: []byte(`{"description":"  核对订单导出  "}`)},
		{ID: action, TaskID: taskID, Kind: core.KindAction, State: &open, SourceType: SourcePlanner, Content: []byte(`{"instruction":"导出订单","risk":"low"}`)},
		{ID: result, TaskID: taskID, Kind: core.KindResult, SourceType: SourceEvaluator, Content: []byte(`{"statement":"` + strings.Repeat("长", workItemTitleRunes+50) + `"}`)},
		{ID: hypothesis, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor, VerificationStatus: &pending, Content: []byte(`{"category":"hypothesis","statement":"导出接口未校验权限"}`)},
	} {
		_, err := store.CreateNode(ctx, n)
		require.NoError(t, err)
	}
	foreign := uuid.NewString()
	_, err := store.CreateNode(ctx, Node{ID: foreign, TaskID: other, Kind: core.KindAction, State: &open, SourceType: SourcePlanner, Content: []byte(`{"instruction":"别的任务的动作"}`)})
	require.NoError(t, err)

	items, err := store.WorkItems(ctx, taskID, []string{objective, action, result, hypothesis})
	require.NoError(t, err)
	require.Equal(t, []workgroup.Ref{
		{ID: objective, Kind: "objective", Title: "核对订单导出"},
		{ID: action, Kind: "action", Title: "导出订单"},
		{ID: result, Kind: "result", Title: strings.Repeat("长", workItemTitleRunes) + "…"},
		{ID: hypothesis, Kind: "hypothesis", Title: "导出接口未校验权限"},
	}, items)

	for _, ids := range [][]string{{action, foreign}, {uuid.NewString()}} {
		_, err := store.WorkItems(ctx, taskID, ids)
		require.ErrorIs(t, err, ErrNotWorkItem, "ids=%v", ids)
	}
	node, err := store.GetNode(ctx, action)
	require.NoError(t, err)
	require.Equal(t, "导出订单", node.Title(), "动作的主文本是指令，不取别的字段")
}
