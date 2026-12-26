package explorationgraph

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/registry"
)

// testDraft 是一次被拦下的 echo 调用：参数 args，比中规则的操作即这次调用本身。
func testDraft(args string, checkpoint json.RawMessage) approval.Draft {
	return approval.Draft{
		Suspension: approval.Suspension{
			Rule:       approval.Rule{ID: "rule-1", Code: "H1", Name: "写操作"},
			Reason:     "比中 H1「写操作」：echo 的每一次操作",
			Call:       approval.Call{Tool: "echo", Arguments: json.RawMessage(args)},
			Operations: []registry.Operation{{Tool: "echo", Fields: map[string]string{"args": args}}},
		},
		Checkpoint: checkpoint,
	}
}

func hypothesisNode(id string) Node {
	pending := VerificationPending
	return Node{ID: id, Kind: core.KindObservation, SourceType: SourceExecutor, VerificationStatus: &pending,
		Content: []byte(`{"category":"hypothesis","statement":"主张","repro":{}}`)}
}

// 内存后端取走决定的前置与 PG 同一口径：只有持有动作（running 且认领者是它）的 run 取得到，每个
// 决定至多取走一次——用内存后端的测试据此也测得出「决定被别的 run 取走」这类错。
func TestTakeDecision_MemoryRequiresHoldingTheAction(t *testing.T) {
	store := NewMemoryStore()
	ctx := t.Context()
	seedNode(t, store, actionNode("a1", SourcePlanner, StateOpen))

	ok, err := store.ClaimAction(ctx, revTask, "a1", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	req, err := store.SuspendAction(ctx, revTask, "a1", "run-1", testDraft(`{"id":7}`, json.RawMessage(`{"v":1}`)))
	require.NoError(t, err)
	assert.Equal(t, approval.RequestedByExecutor, req.RequestedBy)
	assert.Equal(t, "H1", req.RuleCode)
	n, err := store.GetNode(ctx, "a1")
	require.NoError(t, err)
	assert.Equal(t, StateAwaitingApproval, *n.State)
	assert.Equal(t, req.ID, n.ApprovalID())

	_, err = store.SuspendAction(ctx, revTask, "a1", "run-1", testDraft(`{"id":7}`, nil))
	require.ErrorIs(t, err, ErrActionNotHeld, "已不由本 run 持有的动作不能再挂起")

	require.NoError(t, store.DecideApprovalInMemory(ctx, req.ID, approval.Decision{Approve: true, By: "user:admin", Note: "只改这一条"}))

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

// 审批须带比中规则的操作：人决定的就是它们，没有操作的审批无从作数。
func TestSuspendAction_RequiresOperations(t *testing.T) {
	store := NewMemoryStore()
	ctx := t.Context()
	seedNode(t, store, actionNode("a1", SourcePlanner, StateOpen))
	ok, err := store.ClaimAction(ctx, revTask, "a1", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	d := testDraft(`{}`, nil)
	d.Operations = nil
	_, err = store.SuspendAction(ctx, revTask, "a1", "run-1", d)
	require.Error(t, err)
	n, err := store.GetNode(ctx, "a1")
	require.NoError(t, err)
	assert.Equal(t, StateRunning, *n.State, "什么都不写")
}

// 评估者的验证被拦下：假设转为待批准；批准回到待验证，评估者取走决定（不看 run）；驳回落为无定论。
func TestSuspendVerification_Memory(t *testing.T) {
	store := NewMemoryStore()
	ctx := t.Context()
	seedNode(t, store, hypothesisNode("h1"))
	seedNode(t, store, hypothesisNode("h2"))

	// 挂起以「仍由本轮认领」为前提：还在待验证的不属于任何一轮，由别的 run 认领的也不归本轮——都不写
	_, err := store.SuspendVerification(ctx, revTask, "h1", "run-1", testDraft(`{"id":1}`, json.RawMessage(`{"v":2}`)))
	require.ErrorIs(t, err, ErrHypothesisSettled, "还没被认领的假设不能挂起")
	ok, err := store.ClaimHypothesis(ctx, revTask, "h1", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	_, err = store.SuspendVerification(ctx, revTask, "h1", "run-2", testDraft(`{"id":1}`, json.RawMessage(`{"v":2}`)))
	require.ErrorIs(t, err, ErrHypothesisSettled, "不由本轮认领：挂不起")
	n, err := store.GetNode(ctx, "h1")
	require.NoError(t, err)
	assert.True(t, n.HasVerificationStatus(VerificationVerifying), "别的 run 挂起失败，什么都不写")

	req, err := store.SuspendVerification(ctx, revTask, "h1", "run-1", testDraft(`{"id":1}`, json.RawMessage(`{"v":2}`)))
	require.NoError(t, err)
	assert.Equal(t, approval.RequestedByEvaluator, req.RequestedBy)
	n, err = store.GetNode(ctx, "h1")
	require.NoError(t, err)
	assert.True(t, n.HasVerificationStatus(VerificationAwaitingApproval))
	assert.Equal(t, req.ID, n.ApprovalID())

	_, err = store.SuspendVerification(ctx, revTask, "h1", "run-1", testDraft(`{"id":1}`, nil))
	require.ErrorIs(t, err, ErrHypothesisSettled, "已挂起的假设不能再挂起")

	res, err := store.TakeDecision(ctx, revTask, "h1", "")
	require.NoError(t, err)
	assert.Nil(t, res, "人还没决定、假设不在待验证：取不到")

	require.NoError(t, store.DecideApprovalInMemory(ctx, req.ID, approval.Decision{Approve: true, By: "user:admin"}))
	n, err = store.GetNode(ctx, "h1")
	require.NoError(t, err)
	assert.True(t, n.HasVerificationStatus(VerificationPending), "批准：回到待验证")
	res, err = store.TakeDecision(ctx, revTask, "h1", "any-run")
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, approval.StatusApproved, res.Approval.Status)
	assert.JSONEq(t, `{"v":2}`, string(res.Checkpoint))

	ok, err = store.ClaimHypothesis(ctx, revTask, "h2", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	rej, err := store.SuspendVerification(ctx, revTask, "h2", "run-1", testDraft(`{"id":2}`, nil))
	require.NoError(t, err)
	require.NoError(t, store.DecideApprovalInMemory(ctx, rej.ID, approval.Decision{By: "user:admin", Note: "不允许"}))
	n, err = store.GetNode(ctx, "h2")
	require.NoError(t, err)
	assert.True(t, n.HasVerificationStatus(VerificationInconclusive), "驳回：主张没被检验，不是被证伪")
	assert.Equal(t, InconclusiveNotApproved, n.InconclusiveReason())
	assert.Equal(t, "不允许", n.InconclusiveDetail())

	all, err := store.TaskApprovals(ctx, revTask)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, []string{req.ID, rej.ID}, []string{all[0].ID, all[1].ID}, "按建立的先后")
	byNode, err := store.NodeApprovals(ctx, revTask)
	require.NoError(t, err)
	assert.Equal(t, rej.ID, byNode["h2"].ID)
	got, err := store.Approval(ctx, rej.ID)
	require.NoError(t, err)
	assert.Equal(t, approval.StatusRejected, got.Status)
	_, err = store.Approval(ctx, "nope")
	assert.ErrorIs(t, err, approval.ErrNotFound)
}

// 评估者领取后（pending→verifying）才取走人批准的决定：取得到、断点随之交出、至多一次。
// 生产路径正是这个顺序——批准把假设放回 pending，评估者认领成 verifying 后从断点续跑。
func TestTakeDecision_AcceptsVerifyingHypothesis(t *testing.T) {
	store := NewMemoryStore()
	ctx := t.Context()
	seedNode(t, store, hypothesisNode("h3"))

	ok, err := store.ClaimHypothesis(ctx, revTask, "h3", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	req, err := store.SuspendVerification(ctx, revTask, "h3", "run-1", testDraft(`{"id":3}`, json.RawMessage(`{"v":3}`)))
	require.NoError(t, err)
	require.NoError(t, store.DecideApprovalInMemory(ctx, req.ID, approval.Decision{Approve: true, By: "user:admin"}))

	ok, err = store.ClaimHypothesis(ctx, revTask, "h3", "run-1")
	require.NoError(t, err)
	require.True(t, ok)

	res, err := store.TakeDecision(ctx, revTask, "h3", "run-1")
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, req.ID, res.Approval.ID)
	assert.JSONEq(t, `{"v":3}`, string(res.Checkpoint))

	again, err := store.TakeDecision(ctx, revTask, "h3", "run-1")
	require.NoError(t, err)
	assert.Nil(t, again, "每个决定至多取走一次")
}

// 任务的审批按建立的先后：先后不靠时刻——时钟粒度粗的平台上连续建立的两条审批时刻相同，按时刻
// 排先后就不确定。
func TestTaskApprovals_MemoryKeepsCreationOrderWhenClockTies(t *testing.T) {
	store := NewMemoryStore()
	l := &store.memApprovals
	at := time.Now()
	const n = 20
	for i := range n {
		l.put(approval.Request{ID: fmt.Sprintf("a%02d", i), TaskID: "task", NodeID: "node", CreatedAt: at}, nil)
	}
	l.put(approval.Request{ID: "other", TaskID: "another-task", NodeID: "node", CreatedAt: at}, nil)

	got, err := store.TaskApprovals(t.Context(), "task")
	require.NoError(t, err)
	require.Len(t, got, n)
	for i, r := range got {
		assert.Equal(t, fmt.Sprintf("a%02d", i), r.ID)
	}
}

// 人对一个操作的决定在本任务里作数：随一次决定，同样操作的别的待批准审批一并落定——有一个操作
// 最近被驳回即驳回，全都批准过即批准，还有人没决定过的操作就留着等人。
func TestSettledTogether(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	op := func(s string) registry.Operation {
		return registry.Operation{Tool: "command_run", Fields: map[string]string{"command": s}}
	}
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }
	pending := func(id string, ops ...registry.Operation) approval.Request {
		return approval.Request{ID: id, Status: approval.StatusPending, Operations: ops}
	}
	approve := approval.Request{ID: "d", Status: approval.StatusApproved, DecidedAt: at(time.Hour), Operations: []registry.Operation{op("a")}}
	reject := approval.Request{ID: "d", Status: approval.StatusRejected, DecidedAt: at(time.Hour), Operations: []registry.Operation{op("a")}}
	history := []approval.Request{
		{ID: "h1", Status: approval.StatusApproved, DecidedAt: at(0), Operations: []registry.Operation{op("b")}},
		{ID: "h2", Status: approval.StatusRejected, DecidedAt: at(0), Operations: []registry.Operation{op("c")}},
	}
	cases := []struct {
		name     string
		decided  approval.Request
		pending  []approval.Request
		expected map[string]bool
	}{
		{"同一个操作随批准一并批准", approve, []approval.Request{pending("p1", op("a"))}, map[string]bool{"p1": true}},
		{"同一个操作随驳回一并驳回", reject, []approval.Request{pending("p1", op("a"))}, map[string]bool{"p1": false}},
		{"别的操作不动", approve, []approval.Request{pending("p1", op("x"))}, map[string]bool{}},
		{"几个操作都批准过：批准", approve, []approval.Request{pending("p1", op("a"), op("b"))}, map[string]bool{"p1": true}},
		{"还有人没决定过的操作：留着", approve, []approval.Request{pending("p1", op("a"), op("x"))}, map[string]bool{}},
		{"有一个最近被驳回：驳回", approve, []approval.Request{pending("p1", op("a"), op("c"))}, map[string]bool{"p1": false}},
		{"这一次本身与非待批准的不算", approve, []approval.Request{
			pending("d", op("a")),
			{ID: "w", Status: approval.StatusWithdrawn, Operations: []registry.Operation{op("a")}},
		}, map[string]bool{}},
		{"这一次的决定比历史新：批准覆盖先前的驳回", approval.Request{
			ID: "d", Status: approval.StatusApproved, DecidedAt: at(time.Hour), Operations: []registry.Operation{op("c")},
		}, []approval.Request{pending("p1", op("c"))}, map[string]bool{"p1": true}},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.expected, SettledTogether(tc.decided, history, tc.pending), tc.name)
	}
}

// 内存后端的审批与 PG 同样把关（DecideApprovalTx 与触发器 trg_expl_node_withdraw_approval）：
// 节点离开待批准，它上面待批准的审批读出来就是已收回；已收回的、已决定过的再决定按已处理报，
// 节点不动。不这样的话，用内存后端的测试能批准一条生产里早已收回的审批，测的是走不到的状态。
func TestDecideApprovalInMemory_GuardsLikePostgres(t *testing.T) {
	store := NewMemoryStore()
	ctx := t.Context()
	seedNode(t, store, actionNode("a1", SourcePlanner, StateOpen))
	ok, err := store.ClaimAction(ctx, revTask, "a1", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	req, err := store.SuspendAction(ctx, revTask, "a1", "run-1", testDraft(`{"id":1}`, json.RawMessage(`{"v":1}`)))
	require.NoError(t, err)

	require.NoError(t, store.DecideApprovalInMemory(ctx, req.ID, approval.Decision{Approve: true}))
	err = store.DecideApprovalInMemory(ctx, req.ID, approval.Decision{Approve: false, Note: "反悔"})
	require.ErrorIs(t, err, approval.ErrSettled, "决定过的不能再决定")
	got, err := store.Approval(ctx, req.ID)
	require.NoError(t, err)
	assert.Equal(t, approval.StatusApproved, got.Status, "第二次决定没有改动审批")

	// 再挂起一次，节点经别的路径离开待批准（收回）：审批读出来是已收回，决定被拒，节点不动
	ok, err = store.ClaimAction(ctx, revTask, "a1", "run-2")
	require.NoError(t, err)
	require.True(t, ok)
	second, err := store.SuspendAction(ctx, revTask, "a1", "run-2", testDraft(`{"id":2}`, json.RawMessage(`{"v":2}`)))
	require.NoError(t, err)
	require.NoError(t, store.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{Transitions: []core.GraphStateTransition{{
		TaskID: revTask, NodeID: "a1", From: string(StateAwaitingApproval), To: string(StateAborted),
	}}}))
	got, err = store.Approval(ctx, second.ID)
	require.NoError(t, err)
	assert.Equal(t, approval.StatusWithdrawn, got.Status, "节点离开待批准，审批随之收回")
	err = store.DecideApprovalInMemory(ctx, second.ID, approval.Decision{Approve: true})
	require.ErrorIs(t, err, approval.ErrSettled, "已收回的不能再批准")
	n, err := store.GetNode(ctx, "a1")
	require.NoError(t, err)
	assert.Equal(t, StateAborted, *n.State, "被拒的决定不动节点")
}

// 待批准的动作不得被规划者单方面收回（收尾与关闭方向都走这个判定）：审批在等人的决定，
// 规划者收尾把它收回等于悄悄取消一次「要先问人」的操作。人已决定过的（Reviewed）同样收不得；
// 只有规划者排出、与审批无牵连的动作才收得回。
func TestWithdrawableByPlanner(t *testing.T) {
	awaiting := StateAwaitingApproval
	running := StateRunning
	open := StateOpen

	plannerNode := func(state *State, approvalID string) Node {
		n := Node{ID: "a1", Kind: core.KindAction, SourceType: SourcePlanner, State: state,
			Content: []byte(`{"instruction":"echo"}`)}
		if approvalID != "" {
			n.Metadata = []byte(`{"` + metaApprovalID + `":"` + approvalID + `"}`)
		}
		return n
	}

	// 待批准：人已介入（审批在等决定），收不得。
	awaitingNode := plannerNode(&awaiting, "ap-1")
	assert.False(t, awaitingNode.WithdrawableByPlanner())
	// 人已决定过（批准后回到运行中/待执行）：收不得。
	decided1 := plannerNode(&running, "ap-1")
	assert.False(t, decided1.WithdrawableByPlanner())
	decided2 := plannerNode(&open, "ap-1")
	assert.False(t, decided2.WithdrawableByPlanner())
	// 终态不进收回的范围（收尾只迭代未做完的状态），谓词不在此赘判。
	// 规划者排出、与审批无牵连：收得回。
	free1 := plannerNode(&running, "")
	assert.True(t, free1.WithdrawableByPlanner())
	free2 := plannerNode(&open, "")
	assert.True(t, free2.WithdrawableByPlanner())
	// 用户指派的收不得。
	userNode := plannerNode(&running, "")
	userNode.SourceType = SourceUser
	assert.False(t, userNode.WithdrawableByPlanner())
}
