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
	rule, err := approval.NewRuleStore(pool).Create(ctx, approval.RuleDraft{
		Name: "写操作", Description: "改动目标数据之前", Triggers: []approval.Trigger{{Tool: "echo"}}, Enabled: true,
	})
	require.NoError(t, err)
	// draft 是一次被拦下的 echo 调用（见 testDraft），记在库里的这条规则名下
	draft := func(args string, checkpoint json.RawMessage) approval.Draft {
		d := testDraft(args, checkpoint)
		d.Rule = rule
		return d
	}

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
		req, err := store.SuspendAction(ctx, taskID, id, runID, draft(`{"id":7}`, json.RawMessage(`{"tool_call_id":"c1","history":[]}`)))
		require.NoError(t, err)
		return req
	}
	// listed 报告这次审批是不是本任务仍然作数的驳回（规划者看到的「人驳回的操作」）
	listed := func(r approval.Request) bool {
		t.Helper()
		all, err := store.TaskApprovals(ctx, taskID)
		require.NoError(t, err)
		for _, got := range approval.RejectedInForce(all) {
			if got.ID == r.ID {
				return true
			}
		}
		return false
	}
	decide := func(id string, d approval.Decision) (approval.Request, error) {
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

		_, err = store.SuspendAction(ctx, taskID, id, runID, draft(`{}`, nil))
		assert.ErrorIs(t, err, ErrActionNotHeld, "已不由本 run 持有的动作不能再挂起")
		got, err := store.Approval(ctx, req.ID)
		require.NoError(t, err)
		assert.Equal(t, approval.RequestedByExecutor, got.RequestedBy)
		assert.Equal(t, rule.Code, got.RuleCode)
		assert.Equal(t, "写操作", got.RuleName)
		assert.Equal(t, draft(`{"id":7}`, nil).Operations, got.Operations, "比中规则的操作原样落库")
		assert.JSONEq(t, `{"id":7}`, string(got.Call.Arguments))

		decided, err := decide(req.ID, approval.Decision{Approve: true, By: "user:admin", Note: "只改这一条"})
		require.NoError(t, err)
		assert.Equal(t, approval.StatusApproved, decided.Status)
		assert.Equal(t, StateOpen, state(id))
		_, err = decide(req.ID, approval.Decision{Approve: true})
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
		decided, err := decide(req.ID, approval.Decision{By: "user:admin", Note: "不允许改生产数据"})
		require.NoError(t, err)
		assert.Equal(t, approval.StatusRejected, decided.Status)
		n, err := store.GetNode(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, StateOpen, *n.State, "驳回不结束动作")
		assert.True(t, n.Reviewed())
		assert.Empty(t, n.RejectedBy())

		assert.True(t, listed(decided), "驳回之后列在人驳回的操作里")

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

	t.Run("连动作一起否决：只对驳回执行者的申请成立，记在审批上，动作由执行者交回事实后以否决收尾", func(t *testing.T) {
		const id = "6c2f6a9e-2222-4222-8222-000000000004"
		action(id, SourcePlanner)
		req := suspend(id)
		_, err := decide(req.ID, approval.Decision{Approve: true, VetoAction: true, By: "user:admin"})
		assert.ErrorIs(t, err, approval.ErrVetoNotAllowed, "批准没有「连动作一起否决」")
		assert.Equal(t, StateAwaitingApproval, state(id), "被拒的决定不动节点")

		decided, err := decide(req.ID, approval.Decision{VetoAction: true, By: "user:admin", Note: "整个动作都不要做"})
		require.NoError(t, err)
		assert.True(t, decided.VetoAction)
		assert.Equal(t, StateOpen, state(id), "动作回到待执行，等执行者交回已查明的事实")
		got, err := store.Approval(ctx, req.ID)
		require.NoError(t, err)
		assert.True(t, got.VetoAction, "读出来的审批带着它")

		ok, err := store.ClaimAction(ctx, taskID, id, "run-next")
		require.NoError(t, err)
		require.True(t, ok)
		res, err := store.TakeDecision(ctx, taskID, id, "run-next")
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.True(t, res.Approval.VetoAction, "续跑时取走的决定带着它：这一轮只交回已查明的事实")
		ok, err = store.RejectHeldAction(ctx, taskID, id, "run-next", SourceUser, RejectStep, res.Approval.Note)
		require.NoError(t, err)
		require.True(t, ok, "执行者交回事实之后，动作以被人否决结束")
		n, err := store.GetNode(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, StateRejected, *n.State)
		assert.Equal(t, SourceUser, n.RejectedBy())
		assert.Equal(t, RejectStep, n.RejectionScope())
		require.NotNil(t, n.StateReason)
		assert.Equal(t, "整个动作都不要做", *n.StateReason)
		ok, err = store.RejectHeldAction(ctx, taskID, id, "run-next", SourceUser, RejectStep, "再来一次")
		require.NoError(t, err)
		assert.False(t, ok, "已结束的动作不再迁移")
	})

	t.Run("人的最新决定作数：同一个操作后来又被批准，先前的驳回不再列", func(t *testing.T) {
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
			req, err := store.SuspendAction(ctx, taskID, id, runID, draft(args, nil))
			require.NoError(t, err)
			return req
		}
		// 决定逐个落下：后一个决定在前一个生效之后才写入，决定时刻（写入时的时钟）必然更晚
		decideLater := func(id string, d approval.Decision) approval.Request {
			t.Helper()
			r, err := decide(id, d)
			require.NoError(t, err)
			return r
		}

		// 同一个操作：先驳回、后批准
		turnedDown := suspendCall(first, SourcePlanner, `{"id":81}`)
		decideLater(turnedDown.ID, approval.Decision{By: "user:admin", Note: "先不做"})
		assert.True(t, listed(turnedDown), "驳回之后列在人驳回的操作里")
		allowed := suspendCall(second, SourceUser, `{"id":81}`)
		decideLater(allowed.ID, approval.Decision{Approve: true, By: "user:admin"})
		assert.False(t, listed(turnedDown), "后来又被批准：先前的驳回不再作数")

		// 批准的是另一个操作（参数不同）：解除不了驳回
		turnedDown = suspendCall(third, SourcePlanner, `{"id":82}`)
		decideLater(turnedDown.ID, approval.Decision{By: "user:admin", Note: "不做"})
		other := suspendCall(fourth, SourceUser, `{"id":820}`)
		decideLater(other.ID, approval.Decision{Approve: true, By: "user:admin"})
		assert.True(t, listed(turnedDown), "批准的是另一个操作：驳回照旧作数")

		// 反过来：批准之后同一个操作又被驳回，以最后一次为准
		approved := suspendCall(fifth, SourceUser, `{"id":83}`)
		decideLater(approved.ID, approval.Decision{Approve: true, By: "user:admin"})
		assert.False(t, listed(approved), "批准不是驳回")
		overruled := suspendCall(sixth, SourcePlanner, `{"id":83}`)
		decideLater(overruled.ID, approval.Decision{By: "user:admin", Note: "改主意了"})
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
		decideLater(quick.ID, approval.Decision{Approve: true, By: "user:admin"})
		_, err = DecideApprovalTx(ctx, held, taskID, slowpoke.ID, approval.Decision{By: "user:admin", Note: "改主意了"})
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
		require.NotNil(t, got.Call, "读出的审批带着被拦下的调用")
		assert.Equal(t, "echo", got.Call.Tool)
		var cleared bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT checkpoint IS NULL FROM approval WHERE id = $1`, req.ID).Scan(&cleared))
		assert.True(t, cleared, "收回后检查点清空：不会再有人从它续跑")
		_, err = decide(req.ID, approval.Decision{Approve: true})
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
			if _, err := decide(req.ID, approval.Decision{Approve: true, By: "user:admin"}); err != nil {
				return err
			}
			_, err = markDecided(ctx, tx, cur, approval.StatusRejected, approval.Decision{By: "user:admin", Note: "改主意了"})
			return err
		})
		assert.ErrorIs(t, err, approval.ErrSettled, "审批已不在待批准：那一次更新改不到任何一行")
	})

	t.Run("验证被拦下：批准回到待验证、从断点继续，驳回以 not_approved 落成无定论", func(t *testing.T) {
		claim := func(nodeID, statement string) approval.Request {
			t.Helper()
			pending := VerificationPending
			_, err := store.CreateNode(ctx, Node{ID: nodeID, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
				VerificationStatus: &pending, Content: []byte(`{"category":"hypothesis","statement":"` + statement + `","repro":{}}`),
				CreatedAt: time.Now()})
			require.NoError(t, err)
			ok, err := store.ClaimHypothesis(ctx, taskID, nodeID, "run-1")
			require.NoError(t, err)
			require.True(t, ok)
			req, err := store.SuspendVerification(ctx, taskID, nodeID, "run-1", draft(`{"claim":"`+nodeID+`"}`, json.RawMessage(`{"v":1}`)))
			require.NoError(t, err)
			return req
		}
		approvedClaim, rejectedClaim := "6c2f6a9e-2222-4222-8222-000000000005", "6c2f6a9e-2222-4222-8222-000000000006"
		a := claim(approvedClaim, "获批的主张")
		b := claim(rejectedClaim, "被驳回的主张")
		st, err := store.Stats(ctx, taskID)
		require.NoError(t, err)
		assert.Equal(t, 2, st.AwaitingHypotheses)

		_, err = decide(a.ID, approval.Decision{Approve: true, By: "user:admin"})
		require.NoError(t, err)
		n, err := store.GetNode(ctx, approvedClaim)
		require.NoError(t, err)
		assert.True(t, n.HasVerificationStatus(VerificationPending))
		assert.Equal(t, a.ID, n.ApprovalID())

		_, err = decide(b.ID, approval.Decision{By: "user:admin", Note: "不允许"})
		require.NoError(t, err)
		n, err = store.GetNode(ctx, rejectedClaim)
		require.NoError(t, err)
		assert.True(t, n.HasVerificationStatus(VerificationInconclusive), "人不允许复现：主张没被检验，不是被证伪")
		assert.Equal(t, InconclusiveNotApproved, n.InconclusiveReason())
		assert.Equal(t, "不允许", n.InconclusiveDetail())
		assert.Empty(t, n.RefuteReason())
		got, err := store.Approval(ctx, a.ID)
		require.NoError(t, err)
		assert.Equal(t, approval.RequestedByEvaluator, got.RequestedBy)
		assert.Equal(t, "echo", got.Call.Tool, "审的是验证要做的那一次调用")

		// 假设回到待验证后评估者取走决定（与哪个 run 无关），断点随之交出；至多一次
		res, err := store.TakeDecision(ctx, taskID, approvedClaim, "")
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, a.ID, res.Approval.ID)
		assert.JSONEq(t, `{"v":1}`, string(res.Checkpoint))
		again, err := store.TakeDecision(ctx, taskID, approvedClaim, "")
		require.NoError(t, err)
		assert.Nil(t, again, "每个决定至多续跑一次")
		res, err = store.TakeDecision(ctx, taskID, rejectedClaim, "")
		require.NoError(t, err)
		assert.Nil(t, res, "驳回后假设已落定，不再续跑")
	})

	t.Run("验证被拦下：只能由认领它的 run 从验证中转入；还没开始的验证不带断点", func(t *testing.T) {
		const claimID = "6c2f6a9e-2222-4222-8222-000000000008"
		pending := VerificationPending
		_, err := store.CreateNode(ctx, Node{ID: claimID, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
			VerificationStatus: &pending, Content: []byte(`{"category":"hypothesis","statement":"主张","repro":{}}`),
			CreatedAt: time.Now()})
		require.NoError(t, err)

		// 还在待验证的不属于任何一轮：挂不起。认领之后只由认领它的 run 挂起
		_, err = store.SuspendVerification(ctx, taskID, claimID, "run-1", draft(`{}`, nil))
		assert.ErrorIs(t, err, ErrHypothesisSettled, "还没被认领的假设不能挂起")
		ok, err := store.ClaimHypothesis(ctx, taskID, claimID, "run-1")
		require.NoError(t, err)
		require.True(t, ok)
		_, err = store.SuspendVerification(ctx, taskID, claimID, "run-2", draft(`{}`, nil))
		assert.ErrorIs(t, err, ErrHypothesisSettled, "别的 run 认领的：挂不起")
		req, err := store.SuspendVerification(ctx, taskID, claimID, "run-1", draft(`{}`, nil))
		require.NoError(t, err)
		n, err := store.GetNode(ctx, claimID)
		require.NoError(t, err)
		assert.True(t, n.HasVerificationStatus(VerificationAwaitingApproval))
		assert.Equal(t, req.ID, n.ApprovalID())
		got, err := store.Approval(ctx, req.ID)
		require.NoError(t, err)
		assert.Equal(t, approval.RequestedByEvaluator, got.RequestedBy)

		_, err = store.SuspendVerification(ctx, taskID, claimID, "run-1", draft(`{}`, nil))
		assert.ErrorIs(t, err, ErrHypothesisSettled, "已挂起的假设不能再挂起")

		_, err = decide(req.ID, approval.Decision{Approve: true, By: "user:admin"})
		require.NoError(t, err)
		res, err := store.TakeDecision(ctx, taskID, claimID, "")
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Empty(t, res.Checkpoint, "还没开始的验证批准后从头开始")
	})

	t.Run("拿锁的顺序与收回一致：先节点行、再审批行，两边撞上不会互相等死锁", func(t *testing.T) {
		const id = "6c2f6a9e-2222-4222-8222-000000000009"
		action(id, SourcePlanner)
		req := suspend(id)

		// 收回路径进行到一半：规划者改了这个节点，节点行还在它手里（触发器还没去改审批）
		planner, err := pool.Begin(ctx)
		require.NoError(t, err)
		// 测试中途已显式回滚时这里报 ErrTxClosed，属预期；其余错误要报出来。
		defer func() {
			if err := planner.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
				t.Errorf("回滚: %v", err)
			}
		}()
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
			_, err = DecideApprovalTx(ctx, tx, taskID, req.ID, approval.Decision{Approve: true, By: "user:admin"})
			decided <- errors.Join(err, tx.Rollback(ctx))
		}()
		waitForLockWait(t, ctx)

		// 收回路径接着去改审批行：拿得到——决定方先等的是节点行，还没碰审批行。若决定方先锁审批行，
		// 这里会被挡住，而决定方又在等它手里的节点行：互相等，数据库只能中止一方
		var one int
		require.NoError(t, planner.QueryRow(ctx, `SELECT 1 FROM approval WHERE id = $1 FOR UPDATE NOWAIT`, req.ID).Scan(&one),
			"人的决定此时不该持有审批行的锁")

		// 收回路径放手（这个事务什么都没改）：决定接着落下。决定方的事务在 goroutine 里回滚了（只为
		// 验证它拿得到锁），这里把审批落定，不给后面的用例留待批准的审批
		require.NoError(t, planner.Rollback(ctx))
		require.NoError(t, <-decided)
		_, err = decide(req.ID, approval.Decision{Approve: true, By: "user:admin"})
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
		_, err := decide(first.ID, approval.Decision{By: "user:admin", Note: "先不做"})
		require.NoError(t, err)
		ok, err := store.ClaimAction(ctx, taskID, id, "run-next")
		require.NoError(t, err)
		require.True(t, ok)
		second, err := store.SuspendAction(ctx, taskID, id, "run-next", draft(`{"id":8}`, nil))
		require.NoError(t, err)

		byNode, err := store.NodeApprovals(ctx, taskID)
		require.NoError(t, err)
		require.Contains(t, byNode, id)
		assert.Equal(t, second.ID, byNode[id].ID, "节点上记的是最近一次审批")
		assert.Equal(t, approval.StatusPending, byNode[id].Status)
		assert.Equal(t, "echo", byNode[id].Call.Tool)
		assert.NotContains(t, byNode, bare, "没有审批的节点不在结果里")
		_, err = decide(second.ID, approval.Decision{Approve: true, By: "user:admin"})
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

		_, err = pool.Exec(ctx, `UPDATE task SET status = 'aborted', ending = 'stopped' WHERE id = $1`, taskID)
		require.NoError(t, err)
		n, err = inbox.CountPending(ctx)
		require.NoError(t, err)
		assert.Equal(t, 0, n, "任务结束后不再需要人处理")
	})
}
