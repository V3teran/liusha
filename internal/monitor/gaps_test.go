package monitor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/monitor/metrics"
)

// emptyRouterStore 是没有配任何模型池的路由存储：For 返回配置错误。
type emptyRouterStore struct{}

func (emptyRouterStore) Pools(context.Context) (map[llm.CallRole][]llm.PoolMember, error) {
	return map[llm.CallRole][]llm.PoolMember{}, nil
}

func (emptyRouterStore) GetProviderSpec(context.Context, string) (llm.ProviderSpec, error) {
	return llm.ProviderSpec{}, errors.New("不该被问到：池是空的")
}

// 图上有在途动作、模型没配好：首次评估的模型配置错误终止监察循环（Run 带错退出），
// 不能带病空转。
func TestRun_FirstEvaluationConfigErrorStopsRun(t *testing.T) {
	a := &Agent{
		taskID: "t1", graph: newGraphWithActions(t), interval: time.Hour,
		logger: zerolog.Nop(), reviewCh: make(chan struct{}, 1),
		charter: "监察章程",
		router:  llm.NewRouterWithOpts(emptyRouterStore{}, llm.RetryOptions{}),
	}
	err := a.Run(t.Context())
	require.Error(t, err)
	assert.True(t, llm.IsConfigError(err), "缺模型配置按配置错误交回: %v", err)
}

// 两个监察工具的自述齐备（工具目录与日志要用）。
func TestMonitorTools_SelfDescription(t *testing.T) {
	graph := newGraphWithActions(t)
	survey := NewTaskSurveyTool(graph, "t1", metrics.NewCollector(graph, "t1"))
	assert.NotEmpty(t, survey.Name())
	assert.NotEmpty(t, survey.ShortDesc())
	assert.NotEmpty(t, survey.Desc())
	assert.NotEmpty(t, survey.Schema())

	decision := NewDecisionPublishTool(graph, &replanRecorder{}, "t1", nil)
	assert.NotEmpty(t, decision.Name())
	assert.NotEmpty(t, decision.ShortDesc())
	assert.NotEmpty(t, decision.Desc())
	assert.NotEmpty(t, decision.Schema())
}

// 上下文里没有本轮图面时如实回答没有（决策工具据它判断「态势读取之后目标是否变过」）。
func TestLastSeen_NilWhenNeverObserved(t *testing.T) {
	assert.Nil(t, lastSeen(t.Context()))
}

// 决策的参数不是 JSON：给模型可改写的报错，不崩。
func TestDecisionPublish_RejectsUnparsableArguments(t *testing.T) {
	graph := newGraphWithActions(t)
	tool := NewDecisionPublishTool(graph, &replanRecorder{}, "t1", nil)
	out, err := tool.Execute(observedCtx(t, graph, "t1"), []byte(`{坏`))
	require.NoError(t, err)
	assert.Contains(t, out.Error, "invalid arguments")
}

// 视图函数跳过内容损坏与不在状态里的节点：结果视图跳过解析不开的，运行中视图只列
// 执行中的动作；负时长按 0 说，没有描述的方向回落为编号。
func TestViews_SkipBrokenContentAndNonRunningActions(t *testing.T) {
	assert.Empty(t, resultViews([]explorationgraph.Node{{ID: "r-bad", Content: []byte(`不是 JSON`)}}),
		"解析不开的结果不进视图")

	completed := explorationgraph.StateCompleted
	running := explorationgraph.StateRunning
	tool := &TaskSurveyTool{}
	views := tool.runningActionViews([]explorationgraph.Node{
		{ID: "a-run", State: &running, Content: []byte(`{"instruction":"进行中"}`)},
		{ID: "a-done", State: &completed, Content: []byte(`{"instruction":"已完成"}`)},
		{ID: "a-bad", State: &running, Content: []byte(`不是 JSON`)},
		{ID: "a-nil", Content: []byte(`{"instruction":"无状态"}`)},
	})
	require.Len(t, views, 1)
	assert.Equal(t, "a-run", views[0].ID, "只列执行中的动作，坏内容与无状态的不进")

	assert.InDelta(t, 0.0, minutes(-time.Minute), 0, "负时长按 0")
	assert.Equal(t, "fallback-id", objectiveDescription(explorationgraph.Node{ID: "fallback-id"}),
		"没有描述的方向回落为编号")
}

// 已经落定的动作不再可否决：如实告诉监察者「已结束，只有待执行或执行中的动作可否决」。
func TestDecisionPublish_RejectActionRefusesSettledAction(t *testing.T) {
	graph := newGraphWithActions(t) // 夹具里已有已完成的 a-done
	tool := NewDecisionPublishTool(graph, &replanRecorder{}, "t1", nil)
	out, err := tool.Execute(observedCtx(t, graph, "t1"), decisionArgs(t, Decision{
		Type: DecisionRejectAction, ActionID: "a-done", Problem: ProblemDuplicate,
		EvidenceIDs: []string{"a-done"}, Reason: "重复扫描",
	}))
	require.NoError(t, err)
	assert.Contains(t, out.Error, "已结束")
}

// 约束清单读不出来时如实说「稍后再判」，不把读不出当成「没有约束」放行。
func TestDecisionPublish_ConstraintSourceFailureDefers(t *testing.T) {
	graph := newGraphWithActions(t)
	tool := NewDecisionPublishTool(graph, &replanRecorder{}, "t1", func(context.Context) (string, error) {
		return "", errors.New("约束源不可用")
	})
	out, err := tool.Execute(observedCtx(t, graph, "t1"), decisionArgs(t, Decision{
		Type: DecisionRejectAction, ActionID: "a-open", Problem: ProblemViolatesConstraint,
		Constraint: "C3", EvidenceIDs: []string{"a-open"}, Reason: "这一步会删数据",
	}))
	require.NoError(t, err)
	assert.Contains(t, out.Error, "读取约束失败")
	// 动作没有被否决。
	node, err := graph.GetNode(t.Context(), "a-open")
	require.NoError(t, err)
	assert.Equal(t, explorationgraph.StateOpen, *node.State)
}
