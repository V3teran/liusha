//go:build integration

package explorationgraph

import (
	"context"
	"encoding/json"
	"errors"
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
	// waitForLockWait 等到库里有一个事务正在等锁（至多 5 秒）。集成测试的库是独占的，等的只会是
	// 用例刚起的那个事务。
	waitForLockWait := func(t *testing.T, ctx context.Context) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var waiting int
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`).Scan(&waiting))
			if waiting > 0 {
				return
			}
			require.True(t, time.Now().Before(deadline), "等到有事务在等锁")
			time.Sleep(20 * time.Millisecond)
		}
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

	t.Run("人的最新决定作数：同一次调用后来又被批准，先前的驳回不再列", func(t *testing.T) {
		const (
			first  = "6c2f6a9e-2222-4222-8222-000000000011"
			second = "6c2f6a9e-2222-4222-8222-000000000012"
			third  = "6c2f6a9e-2222-4222-8222-000000000013"
			fourth = "6c2f6a9e-2222-4222-8222-000000000014"
			fifth  = "6c2f6a9e-2222-4222-8222-000000000015"
			sixth  = "6c2f6a9e-2222-4222-8222-000000000016"
		)
		suspendCall := func(id string, source SourceType, args string) approval.Request {
			t.Helper()
			action(id, source)
			req, err := store.SuspendForApproval(ctx, taskID, id, runID, approval.Draft{
				Rule: rule, Reason: "要改一条数据", Call: &approval.Call{Tool: "echo", Arguments: json.RawMessage(args)},
			})
			require.NoError(t, err)
			return req
		}
		// 决定逐个落下：后一个决定在前一个生效之后才写入，决定时刻（写入时的时钟）必然更晚
		listed := func(r approval.Request) bool {
			t.Helper()
			rejected, err := store.RejectedCalls(ctx, taskID)
			require.NoError(t, err)
			for _, got := range rejected {
				if got.ID == r.ID {
					return true
				}
			}
			return false
		}
		decideLater := func(id string, d ApprovalDecision) approval.Request {
			t.Helper()
			r, err := decide(id, d)
			require.NoError(t, err)
			return r
		}

		// 同一次调用（参数按 JSON 的意思相同，键的先后不算）：先驳回、后批准
		turnedDown := suspendCall(first, SourcePlanner, `{"id":81,"note":"x"}`)
		decideLater(turnedDown.ID, ApprovalDecision{By: "user:admin", Note: "先不做"})
		assert.True(t, listed(turnedDown), "驳回之后列在人驳回的操作里")
		allowed := suspendCall(second, SourceUser, `{"note":"x","id":81}`)
		decideLater(allowed.ID, ApprovalDecision{Approve: true, By: "user:admin"})
		assert.False(t, listed(turnedDown), "后来又被批准：先前的驳回不再作数")

		// 批准的是另一次调用（参数不同）：解除不了驳回
		turnedDown = suspendCall(third, SourcePlanner, `{"id":82}`)
		decideLater(turnedDown.ID, ApprovalDecision{By: "user:admin", Note: "不做"})
		other := suspendCall(fourth, SourceUser, `{"id":820}`)
		decideLater(other.ID, ApprovalDecision{Approve: true, By: "user:admin"})
		assert.True(t, listed(turnedDown), "批准的是另一次调用：驳回照旧作数")

		// 反过来：批准之后同一次调用又被驳回，以最后一次为准
		approved := suspendCall(fifth, SourceUser, `{"id":83}`)
		decideLater(approved.ID, ApprovalDecision{Approve: true, By: "user:admin"})
		assert.False(t, listed(approved), "批准不是驳回")
		overruled := suspendCall(sixth, SourcePlanner, `{"id":83}`)
		decideLater(overruled.ID, ApprovalDecision{By: "user:admin", Note: "改主意了"})
		assert.True(t, listed(overruled), "后来的驳回作数")

		// 两个决定并发：先后以生效的先后为准，不以事务开始的先后。先开始的事务迟迟不写，
		// 后开始的事务先落下批准，它再落下驳回——这次驳回是人的最新决定，作数。
		const (
			seventh = "6c2f6a9e-2222-4222-8222-000000000017"
			eighth  = "6c2f6a9e-2222-4222-8222-000000000018"
		)
		slowpoke := suspendCall(seventh, SourcePlanner, `{"id":84}`)
		quick := suspendCall(eighth, SourceUser, `{"id":84}`)
		held, err := pool.Begin(ctx)
		require.NoError(t, err)
		decideLater(quick.ID, ApprovalDecision{Approve: true, By: "user:admin"})
		_, err = DecideApprovalTx(ctx, held, taskID, slowpoke.ID, ApprovalDecision{By: "user:admin", Note: "改主意了"})
		require.NoError(t, err)
		require.NoError(t, held.Commit(ctx))
		assert.True(t, listed(slowpoke), "后生效的驳回是人的最新决定，作数")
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
		var cleared bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT checkpoint IS NULL FROM approval WHERE id = $1`, req.ID).Scan(&cleared))
		assert.True(t, cleared, "收回后检查点清空：不会再有人从它续跑")
		_, err = decide(req.ID, ApprovalDecision{Approve: true})
		assert.ErrorIs(t, err, approval.ErrSettled)
	})

	t.Run("读出之后审批被别人落定：决定改不到那一行，按已处理报", func(t *testing.T) {
		const id = "6c2f6a9e-2222-4222-8222-000000000030"
		action(id, SourcePlanner)
		req := suspend(id)
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			// 这个事务已经读出审批、还没落决定
			cur, err := readApproval(ctx, tx, taskID, req.ID)
			if err != nil {
				return err
			}
			// 另一个事务先把决定落下并提交了
			if _, err := decide(req.ID, ApprovalDecision{Approve: true, By: "user:admin"}); err != nil {
				return err
			}
			_, err = markDecided(ctx, tx, cur, approval.StatusRejected, ApprovalDecision{By: "user:admin", Note: "改主意了"})
			return err
		})
		assert.ErrorIs(t, err, approval.ErrSettled, "审批已不在待批准：那一次更新改不到任何一行")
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

	t.Run("拿锁的顺序与收回一致：先节点行、再审批行，两边撞上不会互相等死锁", func(t *testing.T) {
		const id = "6c2f6a9e-2222-4222-8222-000000000009"
		action(id, SourcePlanner)
		req := suspend(id)

		// 收回路径进行到一半：规划者改了这个节点，节点行还在它手里（触发器还没去改审批）
		planner, err := pool.Begin(ctx)
		require.NoError(t, err)
		defer planner.Rollback(ctx)
		_, err = planner.Exec(ctx, `SELECT 1 FROM exploration_node WHERE id = $1 FOR UPDATE`, id)
		require.NoError(t, err)

		// 人的决定同时在另一个事务里落：卡在节点行的锁上
		decided := make(chan error, 1)
		go func() {
			tx, err := pool.Begin(ctx)
			if err != nil {
				decided <- err
				return
			}
			_, err = DecideApprovalTx(ctx, tx, taskID, req.ID, ApprovalDecision{Approve: true, By: "user:admin"})
			decided <- errors.Join(err, tx.Rollback(ctx))
		}()
		waitForLockWait(t, ctx)

		// 收回路径接着去改审批行：拿得到——决定方先等的是节点行，还没碰审批行。若决定方先锁审批行，
		// 这里会被挡住，而决定方又在等它手里的节点行：互相等，数据库只能中止一方
		var one int
		require.NoError(t, planner.QueryRow(ctx, `SELECT 1 FROM approval WHERE id = $1 FOR UPDATE NOWAIT`, req.ID).Scan(&one),
			"人的决定此时不该持有审批行的锁")

		// 收回路径放手（这个事务什么都没改）：决定接着落下。决定方的事务在 goroutine 里回滚了（只为
		// 验证它拿得到锁），这里把审批落定，不给后面的用例留待批准的申请
		require.NoError(t, planner.Rollback(ctx))
		require.NoError(t, <-decided)
		_, err = decide(req.ID, ApprovalDecision{Approve: true, By: "user:admin"})
		require.NoError(t, err)
	})

	t.Run("节点带着它最近一次的审批", func(t *testing.T) {
		const (
			id   = "6c2f6a9e-2222-4222-8222-000000000010"
			bare = "6c2f6a9e-2222-4222-8222-000000000020"
		)
		action(bare, SourcePlanner)
		action(id, SourcePlanner)
		first := suspend(id)
		_, err := decide(first.ID, ApprovalDecision{By: "user:admin", Note: "先不做"})
		require.NoError(t, err)
		ok, err := store.ClaimAction(ctx, taskID, id, "run-next")
		require.NoError(t, err)
		require.True(t, ok)
		second, err := store.SuspendForApproval(ctx, taskID, id, "run-next", approval.Draft{
			Rule: rule, Reason: "换个做法再做一次", Call: &approval.Call{Tool: "echo", Arguments: json.RawMessage(`{"id":8}`)},
		})
		require.NoError(t, err)

		byNode, err := store.NodeApprovals(ctx, taskID)
		require.NoError(t, err)
		require.Contains(t, byNode, id)
		assert.Equal(t, second.ID, byNode[id].ID, "节点上记的是最近一次申请")
		assert.Equal(t, approval.StatusPending, byNode[id].Status)
		assert.Equal(t, "echo", byNode[id].Call.Tool)
		assert.NotContains(t, byNode, bare, "没申请过审批的节点不在结果里")
		_, err = decide(second.ID, ApprovalDecision{Approve: true, By: "user:admin"})
		require.NoError(t, err)
	})

	t.Run("收件箱与计数只列进行中任务里要人批准的审批", func(t *testing.T) {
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
