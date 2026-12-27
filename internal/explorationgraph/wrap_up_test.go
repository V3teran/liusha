package explorationgraph

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/core"
)

func actionNode(id string, source SourceType, state State) Node {
	return Node{ID: id, Kind: core.KindAction, State: stateOf(state),
		SourceType: source, Content: []byte(`{"instruction":"` + id + `"}`)}
}

// wrapUpFixture: 根目标 root、方向 d1；规划者的 p-open（待执行）、p-running（执行中）、p-done
// （已完成）、p-reviewed（经人审过、正从断点续跑）；用户指派的 u-running（执行中）；一条待深挖
// 的线索 lead。
func wrapUpFixture(t *testing.T) *Store {
	t.Helper()
	store := NewMemoryStore()
	seedNode(t, store, rootObjective("root"))
	seedNode(t, store, derivedObjective("d1", StateOpen))
	seedNode(t, store, actionNode("p-open", SourcePlanner, StateOpen))
	seedNode(t, store, actionNode("p-running", SourcePlanner, StateRunning))
	seedNode(t, store, actionNode("p-done", SourcePlanner, StateCompleted))
	reviewed := actionNode("p-reviewed", SourcePlanner, StateRunning)
	reviewed.Metadata = []byte(`{"approval_id":"ap-1"}`)
	seedNode(t, store, reviewed)
	seedNode(t, store, actionNode("u-running", SourceUser, StateRunning))
	seedNode(t, store, Node{ID: "lead", Kind: core.KindObservation, SourceType: SourceExecutor,
		Content: []byte(`{"statement":"还有一条路","category":"access"}`),
		Lead:    &LeadSpec{Next: "走", Question: "通不通", Potential: "多一条主张"}})
	return store
}

// 收尾在一次修订里落定：规划者自己排出、还没做完的动作收回为已中止并记下原因，线索与方向按
// 交代关闭；已结束的、用户指派的与经人审过的动作不动——人介入过的工作不由规划者单方面丢掉。
func TestRevisePlan_WrapUpWithdrawsAndSettlesTogether(t *testing.T) {
	store := wrapUpFixture(t)
	ctx := t.Context()

	report, err := store.RevisePlan(ctx, revTask, PlanRevision{Basis: basisOf(t, store), WrapUp: true, WrapUpReason: "规划者收尾",
		ClosedDirections: []DirectionClosing{closing("d1", DirectionMoot, "目标已有答案")},
		ClosedLeads:      []LeadClosing{{LeadID: "lead", Kind: ClosureMoot, Reason: "目标已有答案"}},
	})
	require.NoError(t, err)

	assert.ElementsMatch(t, []string{"p-open", "p-running"}, report.WithdrawnActions)
	assert.Equal(t, []string{"d1"}, report.ClosedDirections)
	assert.Equal(t, []string{"lead"}, report.ClosedLeads)
	assert.Equal(t, StateAborted, nodeState(t, store, "p-open"))
	assert.Equal(t, StateAborted, nodeState(t, store, "p-running"))
	assert.Equal(t, StateCompleted, nodeState(t, store, "p-done"))
	assert.Equal(t, StateRunning, nodeState(t, store, "u-running"), "用户指派的动作照常做完")
	assert.Equal(t, StateRunning, nodeState(t, store, "p-reviewed"), "经人审过的动作照常做完")

	n, err := store.GetNode(ctx, "p-running")
	require.NoError(t, err)
	assert.Equal(t, "规划者收尾", *n.StateReason)
	assert.Equal(t, SourcePlanner, n.SourceType, "批注不得抹掉身份字段")
}

// 收尾的结论针对它所依据的目标：规划期间目标被改写，什么都不落。
func TestRevisePlan_WrapUpDiscardedWhenGoalChanged(t *testing.T) {
	store := wrapUpFixture(t)
	basis := basisOf(t, store)
	rewriteGoal(t, store, "新目标")

	_, err := store.RevisePlan(t.Context(), revTask, PlanRevision{Basis: basis, WrapUp: true, WrapUpReason: "收尾"})
	require.ErrorIs(t, err, ErrGoalChanged)
	assert.Equal(t, StateOpen, nodeState(t, store, "p-open"))
}

// 收尾不能再立方向、排动作：那是继续探索。
func TestRevisePlan_WrapUpCannotAddWork(t *testing.T) {
	store := wrapUpFixture(t)
	_, err := store.RevisePlan(t.Context(), revTask, PlanRevision{Basis: basisOf(t, store), WrapUp: true,
		AddedActions: []ActionDraft{actionDraft("a1", nil)}})
	require.Error(t, err)
}

// 已无必要的线索关闭只在收尾时成立。
func TestRevisePlan_MootLeadIsWrapUpOnly(t *testing.T) {
	store := wrapUpFixture(t)
	report, err := store.RevisePlan(t.Context(), revTask, PlanRevision{Basis: basisOf(t, store),
		ClosedLeads: []LeadClosing{{LeadID: "lead", Kind: ClosureMoot, Reason: "目标已有答案"}}})
	require.NoError(t, err)
	assert.Empty(t, report.ClosedLeads)
	assert.Contains(t, report.Rejected, RejectedReference{FieldLeads, "lead", "已无必要只在收尾时可判"})
}

// 统计把等规划者交代的线索与方向算进「还剩什么」：没有别的角色在推进时，它们只能由规划者交代。
func TestStats_OutstandingCoversLeadsAndDirections(t *testing.T) {
	store := NewMemoryStore()
	seedNode(t, store, rootObjective("root"))
	seedNode(t, store, derivedObjective("d1", StateOpen))
	seedNode(t, store, Node{ID: "lead", Kind: core.KindObservation, SourceType: SourceExecutor,
		Content: []byte(`{"statement":"还有一条路","category":"access"}`),
		Lead:    &LeadSpec{Next: "走", Question: "通不通", Potential: "多一条主张"}})

	st, err := store.Stats(t.Context(), revTask)
	require.NoError(t, err)
	assert.Equal(t, 1, st.PendingLeads)
	assert.Equal(t, 1, st.IdleDirections)
	assert.Equal(t, "待深挖的线索", st.Outstanding())
	assert.True(t, st.AwaitsPlanner())

	awaiting := actionNode("waiting", SourcePlanner, StateAwaitingApproval)
	seedNode(t, store, awaiting)
	st, err = store.Stats(t.Context(), revTask)
	require.NoError(t, err)
	assert.False(t, st.OnlyAwaitingApproval(), "还有线索与方向没交代时不停驻：那是规划者现在就能做的事")
	assert.True(t, st.AwaitsPlanner())
}

// 结算如实列出各类事项的结局与还没交代的事。
func TestSettlement_CountsOutcomesAndListsOutstanding(t *testing.T) {
	store := wrapUpFixture(t)
	seedNode(t, store, closedDirection("d-done", DirectionClosure{Kind: DirectionExhausted, Reason: "走到头"}))
	seedNode(t, store, closedDirection("d-moot", DirectionClosure{Kind: DirectionMoot, Reason: "目标已有答案", Objection: "目标要查全"}))
	confirmed, verifying := VerificationConfirmed, VerificationVerifying
	seedNode(t, store, Node{ID: "h1", Kind: core.KindObservation, SourceType: SourceExecutor, VerificationStatus: &confirmed,
		Content: []byte(`{"statement":"成立","category":"hypothesis"}`)})
	seedNode(t, store, Node{ID: "h2", Kind: core.KindObservation, SourceType: SourceExecutor, VerificationStatus: &verifying,
		Content: []byte(`{"statement":"判定中","category":"hypothesis"}`)})

	st, err := store.Settlement(t.Context(), revTask)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"exhausted": 1, "moot": 1}, st.ClosedDirections)
	assert.Equal(t, []SettlementItem{{ID: "d-moot", Statement: "派生", Kind: "moot", Reason: "目标已有答案", Objection: "目标要查全"}}, st.Disputed,
		"坚持关闭的条目带着异议单列")
	assert.Equal(t, map[string]int{"confirmed": 1}, st.SettledHypotheses, "验证中的不算已落定")
	assert.Equal(t, []SettlementItem{{ID: "h2", Statement: "判定中"}}, st.Outstanding.Hypotheses, "评估者正在判定的假设是没做完的事")
	assert.Equal(t, []SettlementItem{{ID: "d1", Statement: "派生"}}, st.Outstanding.Directions)
	assert.Equal(t, []SettlementItem{{ID: "lead", Statement: "还有一条路"}}, st.Outstanding.Leads)
	assert.Len(t, st.Outstanding.Actions, 4, "待执行、执行中与经人审过、用户指派的执行中动作")
	assert.Equal(t, 7, st.Outstanding.Count())
}

// 结局判定的四个方法（Outstanding/Advancing/AwaitsPlanner/OnlyAwaitingApproval）是运行协调器
// 裁定收敛与停驻的依据：表驱动钉住每个方法的正反两态与边界（等人批准的不算推进、还有线索或
// 方向没交代时不停驻）。
func TestStats_RulingPredicates(t *testing.T) {
	base := TaskStats{}
	cases := []struct {
		name          string
		st            TaskStats
		adv           bool
		awaitsPlanner bool
		onlyApproval  bool
		outstanding   string
	}{
		{"空图：无在途、不推进、不等人", base, false, false, false, ""},
		{"有待执行动作：在推进，结算写动作", TaskStats{OpenActions: 1}, true, false, false, "在途、待执行或待批准的动作"},
		{"执行中的动作：在推进", TaskStats{RunningActions: 2}, true, false, false, "在途、待执行或待批准的动作"},
		{"待验证假设：在推进", TaskStats{PendingHypotheses: 1}, true, false, false, "待验证或待批准的假设"},
		{"只有待批准的动作：不推进，停驻，结算写动作", TaskStats{AwaitingActions: 1}, false, false, true, "在途、待执行或待批准的动作"},
		{"待批准动作 + 待验证假设：不停驻（假设还在复现门里推进）", TaskStats{AwaitingActions: 1, PendingHypotheses: 1}, true, false, false, "在途、待执行或待批准的动作"},
		{"只有待批准的假设：停驻", TaskStats{AwaitingHypotheses: 3}, false, false, true, "待验证或待批准的假设"},
		{"有待深挖线索且没人推进：等规划者", TaskStats{PendingLeads: 1}, false, true, false, "待深挖的线索"},
		{"有线索但动作在推进：不等规划者", TaskStats{PendingLeads: 1, OpenActions: 1}, true, false, false, "在途、待执行或待批准的动作"},
		{"只有空闲方向：等规划者", TaskStats{IdleDirections: 1}, false, true, false, "没有交代的方向"},
		{"待批准 + 线索没交代：不停驻（那是规划者现在就能做的事）", TaskStats{AwaitingActions: 1, PendingLeads: 1}, false, true, false, "在途、待执行或待批准的动作"},
		{"待批准 + 空闲方向没交代：不停驻", TaskStats{AwaitingHypotheses: 1, IdleDirections: 1}, false, true, false, "待验证或待批准的假设"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.adv, tc.st.Advancing())
			assert.Equal(t, tc.awaitsPlanner, tc.st.AwaitsPlanner())
			assert.Equal(t, tc.onlyApproval, tc.st.OnlyAwaitingApproval())
			assert.Equal(t, tc.outstanding, tc.st.Outstanding())
		})
	}
}
