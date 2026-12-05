package monitor

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

func constraintsOf(standing []constraint.Standing, batch string) constraint.Source {
	return func(context.Context) (string, error) { return constraint.Render(standing, batch), nil }
}

// 违反约束的否决必须指明是哪一条约束，且那条约束此刻生效；否决只针对这一步。
func TestDecisionPublishTool_ViolatesConstraint_CitesALiveConstraint(t *testing.T) {
	graph := newGraphWithActions(t)
	src := constraintsOf([]constraint.Standing{{Code: "C3", Body: "不得删除目标数据", Enabled: true}}, "只测 a.example")
	tool := NewDecisionPublishTool(graph, &replanRecorder{}, "t1", src)
	reject := func(code string) string {
		t.Helper()
		out, err := tool.Execute(observedCtx(t, graph, "t1"), decisionArgs(t, Decision{
			Type: DecisionRejectAction, ActionID: "a-open", Problem: ProblemViolatesConstraint,
			Constraint: code, EvidenceIDs: []string{"a-open"}, Reason: "这一步会删数据",
		}))
		require.NoError(t, err)
		return out.Error
	}

	assert.NotEmpty(t, reject(""), "没写约束编号不成立")
	assert.NotEmpty(t, reject("C9"), "不存在的约束不成立")
	require.Empty(t, reject("C3"))

	node, err := graph.GetNode(context.Background(), "a-open")
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateRejected, *node.State)
	assert.Equal(t, explorationgraph.RejectStep, node.RejectionScope(), "违反约束只否决这一步")
	assert.Equal(t, "违反约束：C3：这一步会删数据（证据：a-open）", *node.StateReason)
}

// 批次约束以「批次约束」引用；没有批次约束时这个引用不成立。
func TestDecisionPublishTool_ViolatesConstraint_BatchCode(t *testing.T) {
	for _, tc := range []struct {
		batch string
		ok    bool
	}{{"只测 a.example", true}, {"", false}} {
		graph := newGraphWithActions(t)
		tool := NewDecisionPublishTool(graph, &replanRecorder{}, "t1", constraintsOf(nil, tc.batch))
		out, err := tool.Execute(observedCtx(t, graph, "t1"), decisionArgs(t, Decision{
			Type: DecisionRejectAction, ActionID: "a-open", Problem: ProblemViolatesConstraint,
			Constraint: constraint.BatchCode, EvidenceIDs: []string{"a-open"}, Reason: "对象超出批次范围",
		}))
		require.NoError(t, err)
		assert.Equal(t, tc.ok, out.Error == "", "批次约束 %q：%s", tc.batch, out.Error)
	}
}

// 等人批准与经人审过（批准或驳回后正从断点继续）的动作由人决定，监察者不能否决；状态不得改变。
func TestDecisionPublishTool_RejectAction_SparesApprovalDecisions(t *testing.T) {
	graph := newGraphWithActions(t)
	ctx := context.Background()
	awaiting, open := explorationgraph.StateAwaitingApproval, explorationgraph.StateOpen
	for id, st := range map[string]*explorationgraph.State{"a-awaiting": &awaiting, "a-reviewed": &open} {
		_, err := graph.CreateNode(ctx, explorationgraph.Node{
			ID: id, TaskID: "t1", Kind: core.KindAction, State: st, SourceType: explorationgraph.SourcePlanner,
			Content: []byte(`{"instruction":"一步"}`), Metadata: []byte(`{"approval_id":"ap-1"}`),
		})
		require.NoError(t, err)
	}
	tool := NewDecisionPublishTool(graph, &replanRecorder{}, "t1", nil)
	for _, id := range []string{"a-awaiting", "a-reviewed"} {
		out, err := tool.Execute(observedCtx(t, graph, "t1"), decisionArgs(t, Decision{
			Type: DecisionRejectAction, ActionID: id, Problem: ProblemDuplicate, EvidenceIDs: []string{"a-done"}, Reason: "重复",
		}))
		require.NoError(t, err)
		assert.NotEmpty(t, out.Error, "%s 不应被监察者否决", id)
		node, err := graph.GetNode(ctx, id)
		require.NoError(t, err)
		assert.NotEqual(t, explorationgraph.StateRejected, *node.State)
	}
}
