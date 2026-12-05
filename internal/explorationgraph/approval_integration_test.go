//go:build integration

package explorationgraph

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/core"
)

// 审批与节点状态同属一个事实：挂起与建审批同事务；人的决定先改审批、再改节点；节点经别的
// 路径离开待批准（目标调整撤回……）时，触发器把审批落成已收回。批准的调用至多取走一次。
func TestApprovalPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)

	const (
		taskID = "ddddddd1-dddd-4ddd-8ddd-dddddddddddd"
		runID  = "run-approval"
	)
	dbtest.SeedTask(t, pool, taskID)
	require.NoError(t, CreateRootObjective(ctx, pool, taskID, "目标"))
	rule, err := approval.NewRuleStore(pool).Create(ctx, approval.RuleDraft{Name: "写操作", Condition: "改动目标数据之前", Enabled: true})
	require.NoError(t, err)

	action := func(id string, source SourceType) {
		t.Helper()
		open := StateOpen
		_, err := store.CreateNode(ctx, Node{ID: id, TaskID: taskID, Kind: core.KindAction, State: &open,
			SourceType: source, Content: []byte(`{"instruction":"x"}`), CreatedAt: time.Now()})
		require.NoError(t, err)
		ok, err := store.ClaimAction(ctx, taskID, id, runID)
		require.NoError(t, err)
		require.True(t, ok)
	}
	suspend := func(id string) approval.Request {
		t.Helper()
		req, err := store.SuspendForApproval(ctx, taskID, id, runID, approval.Draft{
			Rule: rule, Reason: "要改一条数据",
			Call:       &approval.Call{Tool: "echo", Arguments: json.RawMessage(`{"id":7}`)},
			Checkpoint: json.RawMessage(`{"tool_call_id":"c1","history":[]}`),
		})
		require.NoError(t, err)
		return req
	}
	decide := func(id string, d ApprovalDecision) (approval.Request, error) {
		var out approval.Request
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			r, err := DecideApprovalTx(ctx, tx, taskID, id, d)
			out = r
			return err
		})
		return out, err
	}
	state := func(id string) State {
		t.Helper()
		n, err := store.GetNode(ctx, id)
		require.NoError(t, err)
		return *n.State
	}

	t.Run("挂起、批准、取走调用至多一次", func(t *testing.T) {
		const id = "6c2f6a9e-2222-4222-8222-000000000001"
		action(id, SourcePlanner)
		req := suspend(id)
		assert.Equal(t, StateAwaitingApproval, state(id))
		st, err := store.Stats(ctx, taskID)
		require.NoError(t, err)
		assert.Equal(t, 1, st.AwaitingActions)

		_, err = store.SuspendForApproval(ctx, taskID, id, runID, approval.Draft{Rule: rule, Call: &approval.Call{Tool: "echo"}})
		assert.ErrorIs(t, err, ErrActionNotHeld, "已不由本 run 持有的动作不能再挂起")

		decided, err := decide(req.ID, ApprovalDecision{Approve: true, By: "user:admin", Note: "只改这一条"})
		require.NoError(t, err)
		assert.Equal(t, approval.StatusApproved, decided.Status)
		assert.Equal(t, StateOpen, state(id))
		_, err = decide(req.ID, ApprovalDecision{Approve: true})
		assert.ErrorIs(t, err, approval.ErrSettled, "已决定的审批不能再决定")

		ok, err := store.ClaimAction(ctx, taskID, id, "run-next")
		require.NoError(t, err)
		require.True(t, ok)
		res, err := store.TakeDecision(ctx, taskID, id, "run-other")
		require.NoError(t, err)
		assert.Nil(t, res, "只有持有动作的 run 能取走")
		res, err = store.TakeDecision(ctx, taskID, id, "run-next")
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, approval.StatusApproved, res.Approval.Status)
		assert.Equal(t, "echo", res.Approval.Call.Tool)
		assert.Equal(t, "只改这一条", res.Approval.Note)
		assert.NotNil(t, res.Approval.ResumedAt)
		assert.JSONEq(t, `{"tool_call_id":"c1","history":[]}`, string(res.Checkpoint))
		again, err := store.TakeDecision(ctx, taskID, id, "run-next")
		require.NoError(t, err)
		assert.Nil(t, again, "被批准的调用至多执行一次")
	})

	t.Run("驳回的是这一次调用：动作回到待执行、断点保留，执行者带着理由续跑", func(t *testing.T) {
		const id = "6c2f6a9e-2222-4222-8222-000000000002"
		action(id, SourcePlanner)
		req := suspend(id)
		decided, err := decide(req.ID, ApprovalDecision{By: "user:admin", Note: "不允许改生产数据"})
		require.NoError(t, err)
		assert.Equal(t, approval.StatusRejected, decided.Status)
		n, err := store.GetNode(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, StateOpen, *n.State, "驳回不结束动作")
		assert.True(t, n.Reviewed())
		assert.Empty(t, n.RejectedBy())

		rejected, err := store.RejectedCalls(ctx, taskID)
		require.NoError(t, err)
		require.Len(t, rejected, 1)
		assert.Equal(t, req.ID, rejected[0].ID)
		assert.Equal(t, "不允许改生产数据", rejected[0].Note)
		assert.JSONEq(t, `{"id":7}`, string(rejected[0].Call.Arguments))

		ok, err := store.ClaimAction(ctx, taskID, id, "run-next")
		require.NoError(t, err)
		require.True(t, ok)
		res, err := store.TakeDecision(ctx, taskID, id, "run-next")
		require.NoError(t, err)
		require.NotNil(t, res, "驳回同样从断点继续")
		assert.Equal(t, approval.StatusRejected, res.Approval.Status)
		assert.JSONEq(t, `{"tool_call_id":"c1","history":[]}`, string(res.Checkpoint))
		again, err := store.TakeDecision(ctx, taskID, id, "run-next")
		require.NoError(t, err)
		assert.Nil(t, again, "每个决定至多续跑一次")
	})

	t.Run("目标调整撤回等批准的规划动作，审批随之收回", func(t *testing.T) {
		const id = "6c2f6a9e-2222-4222-8222-000000000003"
		action(id, SourcePlanner)
		req := suspend(id)
		_, err := WithdrawPlannedActions(ctx, pool, taskID, "目标已调整")
		require.NoError(t, err)
		assert.Equal(t, StateAborted, state(id))
		got, err := store.Approval(ctx, req.ID)
		require.NoError(t, err)
		assert.Equal(t, approval.StatusWithdrawn, got.Status, "触发器在同一事务里把审批落成已收回")
		require.NotNil(t, got.Call, "读出的审批带着申请时的调用")
		assert.Equal(t, "echo", got.Call.Tool)
		_, err = decide(req.ID, ApprovalDecision{Approve: true})
		assert.ErrorIs(t, err, approval.ErrSettled)
	})

	t.Run("假设：待批准写入，批准后待验证，驳回后以 not_approved 落成无定论", func(t *testing.T) {
		const id = "6c2f6a9e-2222-4222-8222-000000000004"
		action(id, SourcePlanner)
		claim := func(nodeID string) approval.Request {
			t.Helper()
			awaiting := VerificationAwaitingApproval
			req, err := store.CreateClaimForApproval(ctx, Node{
				ID: nodeID, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
				VerificationStatus: &awaiting, Content: []byte(`{"category":"hypothesis","statement":"主张","repro":{}}`),
				CreatedAt: time.Now(),
			}, []Edge{{TaskID: taskID, SrcID: id, Rel: RelGenerates, DstID: nodeID, CreatedAt: time.Now()}},
				id, runID, approval.Draft{Rule: rule, Reason: "复现会改数据"})
			require.NoError(t, err)
			return req
		}
		approvedClaim, rejectedClaim := "6c2f6a9e-2222-4222-8222-000000000005", "6c2f6a9e-2222-4222-8222-000000000006"
		a := claim(approvedClaim)
		b := claim(rejectedClaim)
		st, err := store.Stats(ctx, taskID)
		require.NoError(t, err)
		assert.Equal(t, 2, st.AwaitingClaims)

		_, err = decide(a.ID, ApprovalDecision{Approve: true, By: "user:admin"})
		require.NoError(t, err)
		n, err := store.GetNode(ctx, approvedClaim)
		require.NoError(t, err)
		assert.True(t, n.HasVerificationStatus(VerificationPending))
		assert.Equal(t, a.ID, n.ApprovalID())

		_, err = decide(b.ID, ApprovalDecision{By: "user:admin", Note: "不允许"})
		require.NoError(t, err)
		n, err = store.GetNode(ctx, rejectedClaim)
		require.NoError(t, err)
		assert.True(t, n.HasVerificationStatus(VerificationInconclusive), "人不允许复现：主张没被检验，不是被证伪")
		assert.Equal(t, InconclusiveNotApproved, n.InconclusiveReason())
		assert.Equal(t, "不允许", n.InconclusiveDetail())
		assert.Empty(t, n.RefuteReason())
		got, err := store.Approval(ctx, a.ID)
		require.NoError(t, err)
		assert.Equal(t, approval.RequestedByExecutor, got.RequestedBy)
	})

	t.Run("评估者复现前替没申请的假设补上审批：只能从待验证转入", func(t *testing.T) {
		const claimID = "6c2f6a9e-2222-4222-8222-000000000008"
		pending := VerificationPending
		_, err := store.CreateNode(ctx, Node{ID: claimID, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
			VerificationStatus: &pending, Content: []byte(`{"category":"hypothesis","statement":"漏标的主张","repro":{}}`),
			CreatedAt: time.Now()})
		require.NoError(t, err)

		req, err := store.HoldClaimForApproval(ctx, taskID, claimID, approval.Draft{Rule: rule, Reason: "配方第 2 步改数据"})
		require.NoError(t, err)
		n, err := store.GetNode(ctx, claimID)
		require.NoError(t, err)
		assert.True(t, n.HasVerificationStatus(VerificationAwaitingApproval))
		assert.Equal(t, req.ID, n.ApprovalID())
		got, err := store.Approval(ctx, req.ID)
		require.NoError(t, err)
		assert.Equal(t, approval.RequestedByEvaluator, got.RequestedBy)
		assert.Equal(t, approval.SubjectClaim, got.Subject)

		_, err = store.HoldClaimForApproval(ctx, taskID, claimID, approval.Draft{Rule: rule, Reason: "再来一次"})
		assert.ErrorIs(t, err, ErrHypothesisSettled, "已不在待验证的假设不能再转")

		_, err = decide(req.ID, ApprovalDecision{Approve: true, By: "user:admin"})
		require.NoError(t, err)
	})

	t.Run("收件箱与计数只看进行中任务的待处理审批", func(t *testing.T) {
		const id = "6c2f6a9e-2222-4222-8222-000000000007"
		action(id, SourcePlanner)
		req := suspend(id)
		inbox := approval.NewStore(pool)
		n, err := inbox.CountPending(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		items, total, err := inbox.List(ctx, approval.Filter{Pending: true})
		require.NoError(t, err)
		require.Equal(t, 1, total)
		assert.Equal(t, req.ID, items[0].ID)
		assert.Equal(t, "x", items[0].Instruction)
		assert.Equal(t, "echo", items[0].Call.Tool)
		all, total, err := inbox.List(ctx, approval.Filter{TaskID: taskID})
		require.NoError(t, err)
		assert.Equal(t, len(all), total)
		assert.GreaterOrEqual(t, total, 5)

		_, err = pool.Exec(ctx, `UPDATE task SET status = 'aborted' WHERE id = $1`, taskID)
		require.NoError(t, err)
		n, err = inbox.CountPending(ctx)
		require.NoError(t, err)
		assert.Equal(t, 0, n, "任务结束后不再需要人处理")
	})
}
