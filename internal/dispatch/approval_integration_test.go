//go:build integration

package dispatch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/task"
)

// suspendAction 建一个由 run 持有、随即挂起等批准的规划动作，返回动作与审批。被拦下的是一次
// echo 调用，比中规则的操作按 key 区分：key 相同即同一个操作。
func (f steeringFixture) suspendAction(t *testing.T, key string) (string, approval.Request) {
	t.Helper()
	ctx := context.Background()
	id := f.action(t, explorationgraph.StateOpen, explorationgraph.SourcePlanner)
	ok, err := f.graph.ClaimAction(ctx, f.taskID, id, "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	req, err := f.graph.SuspendAction(ctx, f.taskID, id, "run-1", approval.Draft{
		Suspension: approval.Suspension{
			Rule:       approval.Rule{Code: "H1", Name: "写操作"},
			Reason:     "比中 H1「写操作」：echo 的每一次操作",
			Call:       approval.Call{Tool: "echo", Arguments: json.RawMessage(`{"key":"` + key + `"}`)},
			Operations: []registry.Operation{{Tool: "echo", Fields: map[string]string{"key": key}}},
		},
		Checkpoint: json.RawMessage(`{"tool_call_id":"c1","history":[]}`),
	})
	require.NoError(t, err)
	return id, req
}

func (f steeringFixture) approval(t *testing.T, id string) approval.Request {
	t.Helper()
	r, err := f.graph.Approval(context.Background(), id)
	require.NoError(t, err)
	return r
}

// 人的决定与引导同一写法：锁任务行、改审批与节点、写回执一个事务；提交后唤醒没有在跑的任务
// （停驻的任务只由人的操作唤醒）。驳回必须写理由；已决定的、任务已结束的不能再决定；连动作一起
// 否决只对驳回成立。
func TestDecideApproval(t *testing.T) {
	ctx := context.Background()
	f := newSteeringFixture(t)

	approved, req := f.suspendAction(t, "a")
	assert.Zero(t, f.liveRuns(t))
	decided, err := f.svc.DecideApproval(ctx, f.taskID, req.ID, approval.Decision{Approve: true, By: "user:admin", Note: "只改这一条"})
	require.NoError(t, err)
	assert.Equal(t, approval.StatusApproved, decided.Status)
	assert.Equal(t, "user:admin", *decided.DecidedBy)
	assert.Equal(t, explorationgraph.StateOpen, f.state(t, approved))
	assert.Equal(t, 1, f.liveRuns(t), "批准后唤醒停驻的任务")
	_, err = f.svc.DecideApproval(ctx, f.taskID, req.ID, approval.Decision{By: "user:admin", Note: "改主意了"})
	assert.ErrorIs(t, err, approval.ErrSettled)

	rejected, req2 := f.suspendAction(t, "b")
	_, err = f.svc.DecideApproval(ctx, f.taskID, req2.ID, approval.Decision{By: "user:admin", Note: " "})
	assert.ErrorIs(t, err, approval.ErrNoteRequired)
	_, err = f.svc.DecideApproval(ctx, f.taskID, req2.ID, approval.Decision{By: "user:admin", Note: "不允许改生产数据"})
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateOpen, f.state(t, rejected), "驳回的是那一次调用：动作回到待执行，执行者带着理由续跑")
	assert.Equal(t, 1, f.liveRuns(t), "已有存活的 run 时不重复投递")

	ops := map[string]string{}
	for _, m := range f.receipts(t) {
		ops[metaOf(t, m)["op"].(string)] = m.Content
	}
	assert.Equal(t, "只改这一条", ops[conversation.SteeringApprovalApproved], "回执正文是人的批注")
	assert.Equal(t, "不允许改生产数据", ops[conversation.SteeringApprovalRejected])

	req4Node, req4 := f.suspendAction(t, "d")
	_, err = f.svc.DecideApproval(ctx, f.taskID, req4.ID, approval.Decision{Approve: true, VetoAction: true, By: "user:admin", Note: ""})
	assert.ErrorIs(t, err, approval.ErrVetoNotAllowed, "批准没有「连动作一起否决」")
	assert.Equal(t, explorationgraph.StateAwaitingApproval, f.state(t, req4Node), "什么都不改")

	_, req3 := f.suspendAction(t, "c")
	_, err = f.svc.Tasks.Abort(ctx, f.taskID, task.EndingStopped, "停止")
	require.NoError(t, err)
	_, err = f.svc.DecideApproval(ctx, f.taskID, req3.ID, approval.Decision{Approve: true, By: "user:admin", Note: ""})
	assert.ErrorIs(t, err, task.ErrNotActive)
}

// 人连动作一起否决：审批记成已驳回（veto_action，理由是人写的），动作回到待执行——由执行者认领后交回
// 已经查明的事实、以被人否决收尾；回执带着 veto_action。同一个操作的别的申请一并落定时只驳回调用，
// 它们背后的动作不连带着被否决：人否决的是他看着的那一个。
func TestDecideApproval_VetoAction(t *testing.T) {
	ctx := context.Background()
	f := newSteeringFixture(t)

	vetoed, req := f.suspendAction(t, "veto")
	twin, twinReq := f.suspendAction(t, "veto")
	_, other := f.suspendAction(t, "unrelated")

	decided, err := f.svc.DecideApproval(ctx, f.taskID, req.ID, approval.Decision{VetoAction: true, By: "user:admin", Note: "这个动作整个不要做"})
	require.NoError(t, err)
	assert.Equal(t, approval.StatusRejected, decided.Status)
	assert.True(t, decided.VetoAction)
	assert.Equal(t, "这个动作整个不要做", decided.Note)
	assert.Equal(t, explorationgraph.StateOpen, f.state(t, vetoed), "动作回到待执行，等执行者交回已查明的事实后以否决收尾")

	got := f.approval(t, twinReq.ID)
	assert.Equal(t, approval.StatusRejected, got.Status, "同一个操作的另一个申请一并驳回")
	assert.False(t, got.VetoAction, "一并落定的只驳回调用：那个动作不连带着被否决")
	assert.Equal(t, explorationgraph.StateOpen, f.state(t, twin))
	assert.Equal(t, approval.StatusPending, f.approval(t, other.ID).Status, "别的操作留着等人")

	var vetoReceipt bool
	for _, r := range f.receipts(t) {
		meta := metaOf(t, r)
		if meta["approval_id"] == req.ID {
			assert.Equal(t, conversation.SteeringApprovalRejected, meta["op"])
			assert.Equal(t, true, meta["veto_action"], "回执写明连动作一起否决")
			assert.True(t, strings.HasPrefix(r.Content, "这个动作整个不要做"), "回执正文是人的理由：%s", r.Content)
			vetoReceipt = true
		}
	}
	assert.True(t, vetoReceipt, "连动作一起否决有一条驳回回执")
	assert.Equal(t, 1, f.liveRuns(t), "连动作一起否决同样唤醒停驻的任务")
}

// 假设的申请驳回后本来就落为无定论：连动作一起否决用不上，什么都不改。
func TestDecideApproval_VetoNotAllowedOnHypothesis(t *testing.T) {
	ctx := context.Background()
	f := newSteeringFixture(t)
	pending := explorationgraph.VerificationPending
	hypothesisID, err := f.graph.CreateNode(ctx, explorationgraph.Node{
		ID: uuid.NewString(), TaskID: f.taskID, Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
		VerificationStatus: &pending,
		Content:            []byte(`{"category":"hypothesis","statement":"主张","repro":{}}`), CreatedAt: time.Now(),
	})
	require.NoError(t, err)
	ok, err := f.graph.ClaimHypothesis(ctx, f.taskID, hypothesisID, "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	req, err := f.graph.SuspendVerification(ctx, f.taskID, hypothesisID, "run-1", approval.Draft{
		Suspension: approval.Suspension{
			Rule:       approval.Rule{Code: "H1", Name: "写操作"},
			Reason:     "比中 H1「写操作」",
			Call:       approval.Call{Tool: "echo", Arguments: json.RawMessage(`{}`)},
			Operations: []registry.Operation{{Tool: "echo", Fields: map[string]string{"key": "claim"}}},
		},
		Checkpoint: json.RawMessage(`{"tool_call_id":"c1","history":[]}`),
	})
	require.NoError(t, err)
	_, err = f.svc.DecideApproval(ctx, f.taskID, req.ID, approval.Decision{VetoAction: true, By: "user:admin", Note: "不要这样做"})
	assert.ErrorIs(t, err, approval.ErrVetoNotAllowed)
	assert.Equal(t, approval.StatusPending, f.approval(t, req.ID).Status, "什么都不改")
}

// 人对一个操作的决定在本任务里作数：两个动作卡在同一个操作上，人决定其中一个，另一个在同一事务里
// 一并落定（批准随批准、驳回随驳回），回执写明；别的操作的申请留着等人。
func TestDecideApproval_SettlesSameOperationTogether(t *testing.T) {
	ctx := context.Background()
	f := newSteeringFixture(t)

	_, first := f.suspendAction(t, "same")
	twin, second := f.suspendAction(t, "same")
	other, third := f.suspendAction(t, "other")

	_, err := f.svc.DecideApproval(ctx, f.taskID, first.ID, approval.Decision{Approve: true, By: "user:admin", Note: "可以"})
	require.NoError(t, err)
	got := f.approval(t, second.ID)
	assert.Equal(t, approval.StatusApproved, got.Status, "同一个操作的另一个申请随之批准")
	require.NotNil(t, got.DecidedBy)
	assert.Equal(t, "user:admin", *got.DecidedBy)
	assert.Equal(t, explorationgraph.StateOpen, f.state(t, twin), "它的动作同样回到待执行，从断点继续")
	assert.Equal(t, approval.StatusPending, f.approval(t, third.ID).Status, "别的操作留着等人")
	assert.Equal(t, explorationgraph.StateAwaitingApproval, f.state(t, other))
	receipts := f.receipts(t)
	require.Len(t, receipts, 1, "一并落定的不另写回执")
	assert.True(t, strings.HasSuffix(receipts[0].Content, "（同一操作的另外 1 个申请一并处理）"), receipts[0].Content)

	_, fourth := f.suspendAction(t, "other")
	_, err = f.svc.DecideApproval(ctx, f.taskID, third.ID, approval.Decision{By: "user:admin", Note: "不允许"})
	require.NoError(t, err)
	got = f.approval(t, fourth.ID)
	assert.Equal(t, approval.StatusRejected, got.Status, "驳回同样随之落定")
	assert.Equal(t, "不允许", got.Note)

	// 已经一并落定的不能再决定
	_, err = f.svc.DecideApproval(ctx, f.taskID, second.ID, approval.Decision{By: "user:admin", Note: "改主意了"})
	assert.ErrorIs(t, err, approval.ErrSettled)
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
