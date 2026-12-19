package explorationgraph

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
)

// 连动作一起否决只对驳回执行者的申请成立：成立时记在审批上，动作同样回到待执行（否决由执行者交回
// 已经查明的事实之后落图，见 RejectHeldAction）；批准带它、或用在假设的申请上，都被拒且什么都不改。
func TestDecideApprovalInMemory_VetoAction(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	seedNode(t, store, actionNode("a1", SourcePlanner, StateOpen))
	ok, err := store.ClaimAction(ctx, revTask, "a1", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	req, err := store.SuspendAction(ctx, revTask, "a1", "run-1", testDraft(`{"id":7}`, json.RawMessage(`{"v":1}`)))
	require.NoError(t, err)

	err = store.DecideApprovalInMemory(ctx, req.ID, approval.Decision{Approve: true, VetoAction: true, By: "user:admin"})
	require.ErrorIs(t, err, approval.ErrVetoNotAllowed, "批准没有「连动作一起否决」")
	n, err := store.GetNode(ctx, "a1")
	require.NoError(t, err)
	assert.Equal(t, StateAwaitingApproval, *n.State, "被拒的决定不动节点")
	got, err := store.Approval(ctx, req.ID)
	require.NoError(t, err)
	assert.Equal(t, approval.StatusPending, got.Status)

	require.NoError(t, store.DecideApprovalInMemory(ctx, req.ID, approval.Decision{VetoAction: true, By: "user:admin", Note: "整个动作都不要做"}))
	got, err = store.Approval(ctx, req.ID)
	require.NoError(t, err)
	assert.Equal(t, approval.StatusRejected, got.Status)
	assert.True(t, got.VetoAction, "读出来的审批带着它")
	n, err = store.GetNode(ctx, "a1")
	require.NoError(t, err)
	assert.Equal(t, StateOpen, *n.State, "动作回到待执行，等执行者交回已查明的事实")
	assert.True(t, n.Reviewed())
	assert.Empty(t, n.RejectedBy(), "否决还没落图：由执行者收尾时写")

	seedNode(t, store, hypothesisNode("h1"))
	ok, err = store.ClaimHypothesis(ctx, revTask, "h1", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	claim, err := store.SuspendVerification(ctx, revTask, "h1", "run-1", testDraft(`{}`, nil))
	require.NoError(t, err)
	err = store.DecideApprovalInMemory(ctx, claim.ID, approval.Decision{VetoAction: true, Note: "不要这样做"})
	require.ErrorIs(t, err, approval.ErrVetoNotAllowed, "假设的申请驳回后本来就落为无定论")
	n, err = store.GetNode(ctx, "h1")
	require.NoError(t, err)
	assert.True(t, n.HasVerificationStatus(VerificationAwaitingApproval), "被拒的决定不动节点")
}

// 本 run 持有的动作以被人否决结束：记下否决方、范围与原因，与被人直接否决的动作同一个终态；范围没给
// 按只否决这一步。已不由本 run 持有（已结束、被别的 run 认领）时落空，不覆盖外部决定。
func TestRejectHeldAction(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	seedNode(t, store, actionNode("a1", SourcePlanner, StateOpen))
	seedNode(t, store, actionNode("a2", SourcePlanner, StateOpen))
	for _, id := range []string{"a1", "a2"} {
		ok, err := store.ClaimAction(ctx, revTask, id, "run-1")
		require.NoError(t, err)
		require.True(t, ok)
	}

	ok, err := store.RejectHeldAction(ctx, revTask, "a1", "run-1", SourceUser, RejectStep, "不要做这个动作")
	require.NoError(t, err)
	require.True(t, ok)
	n, err := store.GetNode(ctx, "a1")
	require.NoError(t, err)
	assert.Equal(t, StateRejected, *n.State)
	assert.Equal(t, SourceUser, n.RejectedBy())
	assert.Equal(t, RejectStep, n.RejectionScope())
	require.NotNil(t, n.StateReason)
	assert.Equal(t, "不要做这个动作", *n.StateReason)

	ok, err = store.RejectHeldAction(ctx, revTask, "a1", "run-1", SourceUser, RejectStep, "再来一次")
	require.NoError(t, err)
	assert.False(t, ok, "已结束的动作不再迁移")

	ok, err = store.RejectHeldAction(ctx, revTask, "a2", "run-2", SourceUser, "", "别的 run")
	require.NoError(t, err)
	assert.False(t, ok, "动作由 run-1 持有")
	n, err = store.GetNode(ctx, "a2")
	require.NoError(t, err)
	assert.Equal(t, StateRunning, *n.State, "落空的否决什么都不写")
	assert.Empty(t, n.RejectedBy())

	ok, err = store.RejectHeldAction(ctx, revTask, "a2", "run-1", SourceUser, "", "范围没给")
	require.NoError(t, err)
	require.True(t, ok)
	n, err = store.GetNode(ctx, "a2")
	require.NoError(t, err)
	assert.Equal(t, RejectStep, n.RejectionScope(), "范围没给按只否决这一步")
}
