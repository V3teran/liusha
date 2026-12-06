package explorationgraph

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
)

// 内存后端取走决定的前置与 PG 同一口径：只有持有动作（running 且认领者是它）的 run 取得到，每个
// 决定至多取走一次——用内存后端的测试据此也测得出「决定被别的 run 取走」这类错。
func TestTakeDecision_MemoryRequiresHoldingTheAction(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	seedNode(t, store, actionNode("a1", SourcePlanner, StateOpen))
	rule := approval.Rule{Code: "H1", Name: "写操作", Condition: "改动数据之前", Enabled: true}

	ok, err := store.ClaimAction(ctx, revTask, "a1", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	req, err := store.SuspendForApproval(ctx, revTask, "a1", "run-1", approval.Draft{
		Rule: rule, Reason: "要改一条数据",
		Call: &approval.Call{Tool: "echo", Arguments: json.RawMessage(`{"id":7}`)}, Checkpoint: json.RawMessage(`{"v":1}`),
	})
	require.NoError(t, err)
	require.NoError(t, store.DecideApprovalInMemory(ctx, req.ID, ApprovalDecision{Approve: true, By: "user:admin", Note: "只改这一条"}))

	// 动作回到待执行、还没被认领：没有 run 持有它
	res, err := store.TakeDecision(ctx, revTask, "a1", "run-1")
	require.NoError(t, err)
	assert.Nil(t, res, "动作不在执行中，取不到")

	ok, err = store.ClaimAction(ctx, revTask, "a1", "run-2")
	require.NoError(t, err)
	require.True(t, ok)

	res, err = store.TakeDecision(ctx, revTask, "a1", "run-1")
	require.NoError(t, err)
	assert.Nil(t, res, "动作由 run-2 持有，别的 run 取不到")
	res, err = store.TakeDecision(ctx, "t-other", "a1", "run-2")
	require.NoError(t, err)
	assert.Nil(t, res, "审批不属于这个任务")

	res, err = store.TakeDecision(ctx, revTask, "a1", "run-2")
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, req.ID, res.Approval.ID)
	assert.Equal(t, "只改这一条", res.Approval.Note)
	assert.JSONEq(t, `{"v":1}`, string(res.Checkpoint))

	again, err := store.TakeDecision(ctx, revTask, "a1", "run-2")
	require.NoError(t, err)
	assert.Nil(t, again, "每个决定至多取走一次")
}
