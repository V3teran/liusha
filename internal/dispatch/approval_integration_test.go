//go:build integration

package dispatch

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/task"
)

// suspendAction 建一个由 run 持有、随即挂起等批准的规划动作，返回动作与审批。
func (f steeringFixture) suspendAction(t *testing.T) (string, approval.Request) {
	t.Helper()
	ctx := context.Background()
	id := f.action(t, explorationgraph.StateOpen, explorationgraph.SourcePlanner)
	ok, err := f.graph.ClaimAction(ctx, f.taskID, id, "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	req, err := f.graph.SuspendForApproval(ctx, f.taskID, id, "run-1", approval.Draft{
		Rule:       approval.Rule{Code: "H1", Name: "写操作", Condition: "改动目标数据之前"},
		Reason:     "要改一条数据",
		Call:       &approval.Call{Tool: "echo", Arguments: json.RawMessage(`{}`)},
		Checkpoint: json.RawMessage(`{"tool_call_id":"c1","history":[]}`),
	})
	require.NoError(t, err)
	return id, req
}

// 人的决定与引导同一写法：锁任务行、改审批与节点、写回执一个事务；提交后唤醒没有在跑的任务
// （停驻的任务只由人的操作唤醒）。驳回必须写理由；已决定的、任务已结束的不能再决定。
func TestDecideApproval(t *testing.T) {
	ctx := context.Background()
	f := newSteeringFixture(t)

	approved, req := f.suspendAction(t)
	assert.Zero(t, f.liveRuns(t))
	decided, err := f.svc.DecideApproval(ctx, f.taskID, req.ID, true, "user:admin", "只改这一条")
	require.NoError(t, err)
	assert.Equal(t, approval.StatusApproved, decided.Status)
	assert.Equal(t, "user:admin", *decided.DecidedBy)
	assert.Equal(t, explorationgraph.StateOpen, f.state(t, approved))
	assert.Equal(t, 1, f.liveRuns(t), "批准后唤醒停驻的任务")
	_, err = f.svc.DecideApproval(ctx, f.taskID, req.ID, false, "user:admin", "改主意了")
	assert.ErrorIs(t, err, approval.ErrSettled)

	rejected, req2 := f.suspendAction(t)
	_, err = f.svc.DecideApproval(ctx, f.taskID, req2.ID, false, "user:admin", " ")
	assert.ErrorIs(t, err, approval.ErrNoteRequired)
	_, err = f.svc.DecideApproval(ctx, f.taskID, req2.ID, false, "user:admin", "不允许改生产数据")
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateOpen, f.state(t, rejected), "驳回的是那一次调用：动作回到待执行，执行者带着理由续跑")
	assert.Equal(t, 1, f.liveRuns(t), "已有存活的 run 时不重复投递")

	ops := map[string]string{}
	for _, m := range f.receipts(t) {
		ops[metaOf(t, m)["op"].(string)] = m.Content
	}
	assert.Equal(t, "只改这一条", ops[conversation.SteeringApprovalApproved], "回执正文是人的批注")
	assert.Equal(t, "不允许改生产数据", ops[conversation.SteeringApprovalRejected])

	_, req3 := f.suspendAction(t)
	_, err = f.svc.Tasks.Abort(ctx, f.taskID, "停止")
	require.NoError(t, err)
	_, err = f.svc.DecideApproval(ctx, f.taskID, req3.ID, true, "user:admin", "")
	assert.ErrorIs(t, err, task.ErrNotActive)
}

// 批次约束改写落在批次上，回执写进这一批每个进行中任务的时间线。
func TestUpdateBatchConstraints(t *testing.T) {
	ctx := context.Background()
	f := newSteeringFixture(t)
	tk, err := f.svc.Tasks.GetByID(ctx, f.taskID)
	require.NoError(t, err)

	require.NoError(t, f.svc.UpdateBatchConstraints(ctx, tk.AssignmentID, " 只测 a.test，不改数据 "))
	var stored string
	require.NoError(t, f.svc.DB.QueryRow(ctx, `SELECT constraints FROM assignment WHERE id = $1`, tk.AssignmentID).Scan(&stored))
	assert.Equal(t, "只测 a.test，不改数据", stored)
	receipts := f.receipts(t)
	require.Len(t, receipts, 1)
	assert.Equal(t, conversation.SteeringConstraintsUpdated, metaOf(t, receipts[0])["op"])
	assert.Equal(t, "只测 a.test，不改数据", receipts[0].Content)

	require.NoError(t, f.svc.UpdateBatchConstraints(ctx, tk.AssignmentID, ""))
	assert.Equal(t, "（已清空批次约束）", f.receipts(t)[1].Content)
}
