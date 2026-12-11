package planner

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// 提案全被过滤（空指令 / 与既有动作重复）时没有可落的动作：这与「没有提案」是同一局面，走
// 无动作处理（收敛判定），否则图静止而 planner 每次唤醒都再付费规划一遍。已中止的动作（任务
// 收口或目标调整时被撤回）没有做完，也不含对错判断：按当前目标重提同一指令不算重复；已否决的
// 要拦。
func TestEngineAdmitActions_FiltersRepeatsAndBlanks(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	done, aborted, rejected := explorationgraph.StateCompleted, explorationgraph.StateAborted, explorationgraph.StateRejected
	for i, n := range []struct {
		state       *explorationgraph.State
		instruction string
	}{{&done, "探测登录接口"}, {&aborted, "重试被撤回的"}, {&rejected, "爆破后台口令"}} {
		node := revisionNode(fmt.Sprintf("a%d", i), core.KindAction, explorationgraph.SourcePlanner, n.state, time.Second)
		node.Content = []byte(`{"instruction":"` + n.instruction + `"}`)
		_, err := store.CreateNode(context.Background(), node)
		require.NoError(t, err)
	}
	_, err := store.CreateNode(context.Background(), revisionNode("root", core.KindObjective, explorationgraph.SourceUser, openState(), 0))
	require.NoError(t, err)
	planCtx, err := (&Engine{}).gatherContext(context.Background(), store, revisionTask)
	require.NoError(t, err)

	resp := &PlanningResponse{ShouldContinue: true, Actions: []ActionProposal{
		{Instruction: " 探测登录接口 "}, {Instruction: "  "}, {Instruction: "重试被撤回的"},
		{Instruction: "爆破后台口令"}, {Instruction: "新的一步"}, {Instruction: "新的一步"},
	}}
	followUpEngine().admitActions(resp, planCtx)
	kept := make([]string, 0, len(resp.Actions))
	for _, a := range resp.Actions {
		kept = append(kept, a.Instruction)
	}
	assert.Equal(t, []string{"重试被撤回的", "新的一步"}, kept)
	assert.Len(t, planCtx.Duplicates, 4)
}

// 没有可落的内容（提案全被过滤）就走无动作处理：图上什么都不剩即收敛。
func TestApplyOutcome_NothingToLandGoesToConvergence(t *testing.T) {
	store := rootOnlyStore(t)
	converged := 0
	a := &Agent{taskID: revisionTask, graph: store, eventBus: &fakeEventBus{}, logger: zerolog.Nop(),
		onConverged: func(string, explorationgraph.GoalBasis) { converged++ }}
	require.NoError(t, a.applyOutcome(context.Background(), basisOf(t, store), mustSurface(t, a), PlanOutcome{}, "planning"))
	assert.Equal(t, 1, converged)
}

// leadGraph 建一个带根目标与两条待深挖线索（lead-1、lead-2）的图。
func leadGraph(t *testing.T) (*explorationgraph.Store, context.Context) {
	store := explorationgraph.NewMemoryStore()
	for _, n := range []explorationgraph.Node{
		revisionNode("root", core.KindObjective, explorationgraph.SourceUser, openState(), 0),
		planFactLead("lead-1", 1), planFactLead("lead-2", 2),
	} {
		_, err := store.CreateNode(context.Background(), n)
		require.NoError(t, err)
	}
	return store, context.Background()
}

// planFactLead 建一条带线索的事实观察。
func planFactLead(id string, offset time.Duration) explorationgraph.Node {
	n := contextObservation(id, "access", "探通了一条路 "+id, nil, "", offset)
	n.Lead = &explorationgraph.LeadSpec{Next: "顺着它再走一步", Question: "结论是什么", Potential: "一条可坐实的主张"}
	return n
}

func openLeadIDs(t *testing.T, store *explorationgraph.Store, ctx context.Context) []string {
	leads, err := store.OpenLeads(ctx, revisionTask)
	require.NoError(t, err)
	ids := make([]string, 0, len(leads))
	for _, lead := range leads {
		ids = append(ids, lead.ID)
	}
	return ids
}

// 认领线索的动作落图后带一条 pursues 边，被认领的线索退出待深挖清单，其余的仍在。
func TestApplyOutcome_PursuingActionClaimsLead(t *testing.T) {
	store, ctx := leadGraph(t)
	a := &Agent{taskID: revisionTask, graph: store, eventBus: &fakeEventBus{}, logger: zerolog.Nop(),
		onConverged: func(string, explorationgraph.GoalBasis) {}}

	action := planAction("p1", "沿线索一深挖")
	action.Pursues = []string{"lead-1"}
	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), PlanOutcome{
		Actions: []explorationgraph.ActionDraft{action},
	}, "planning"))

	pursued, err := store.PursuedLeads(ctx, revisionTask, "p1")
	require.NoError(t, err)
	require.Len(t, pursued, 1)
	assert.Equal(t, "lead-1", pursued[0].ID, "认领落成 pursues 边")
	assert.Equal(t, []string{"lead-2"}, openLeadIDs(t, store, ctx), "被认领的线索退出待深挖清单")
	assert.Nil(t, a.conclusion, "排了新动作，此前的结论作废")
}

// 只关闭线索、不排新动作的一轮也是图面的变化：「等待」结论作废，不走收敛判定——否则
// 剩下的待深挖线索没人处理，任务会在这里收敛。
func TestApplyOutcome_ClosingLeadsIsAGraphChange(t *testing.T) {
	store, ctx := leadGraph(t)
	converged := 0
	a := &Agent{taskID: revisionTask, graph: store, eventBus: &fakeEventBus{}, logger: zerolog.Nop(),
		onConverged: func(string, explorationgraph.GoalBasis) { converged++ }}

	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), PlanOutcome{
		ClosedLeads: []explorationgraph.LeadClosing{{LeadID: "lead-1", Kind: explorationgraph.ClosureOutOfScope, Reason: "超出任务目标"}},
	}, "planning"))

	lead, err := store.GetNode(ctx, "lead-1")
	require.NoError(t, err)
	require.NotNil(t, lead.LeadClosed, "关闭的类别与理由落在线索上")
	assert.Equal(t, explorationgraph.ClosureOutOfScope, lead.LeadClosed.Kind)
	assert.Equal(t, "超出任务目标", lead.LeadClosed.Reason)
	assert.Equal(t, []string{"lead-2"}, openLeadIDs(t, store, ctx))
	assert.Nil(t, a.conclusion, "图面有变化，等待结论不作数")
	assert.Equal(t, 0, converged, "不因这一轮没有新动作就走收敛判定")
}

// 图上只剩没交代的线索、没有别的角色在推进：不能收敛，也不能复用旧结论——清掉结论，下一轮重新
// 规划（收尾收回的动作在跟进的线索就是这样重新开着的）。
func TestHandleNoActions_LeadsAwaitThePlanner(t *testing.T) {
	store, ctx := leadGraph(t)
	converged, parked := 0, 0
	a := &Agent{taskID: revisionTask, graph: store, eventBus: &fakeEventBus{}, logger: zerolog.Nop(),
		onConverged: func(string, explorationgraph.GoalBasis) { converged++ },
		onParked:    func(string) { parked++ }}
	a.conclusion = &conclusion{stop: true, view: mustSurface(t, a)}
	waiting := revisionNode("waiting", core.KindAction, explorationgraph.SourcePlanner, stateRef(explorationgraph.StateAwaitingApproval), time.Second)
	_, err := store.CreateNode(ctx, waiting)
	require.NoError(t, err)

	require.NoError(t, a.handleNoActions(ctx, basisOf(t, store), "planning"))
	assert.Zero(t, converged)
	assert.Zero(t, parked, "还有线索没交代时不停驻：那是规划者现在就能做的事")
	assert.Nil(t, a.conclusion, "旧结论作废，下一轮重新规划")
}

// goalShiftingPlanner 在第一次规划期间改写任务目标，模拟用户在 LLM 调用期间调整目标；之后
// 各次按 plans 依次给出提案。
type goalShiftingPlanner struct {
	store     *explorationgraph.Store
	plans     [][]explorationgraph.ActionDraft
	planCalls int
}

func (p *goalShiftingPlanner) Plan(ctx context.Context, _ *explorationgraph.Store, taskID string, _ PlanRequest) (PlanOutcome, error) {
	p.planCalls++
	if p.planCalls == 1 {
		if err := p.shiftGoal(ctx, taskID); err != nil {
			return PlanOutcome{}, err
		}
	}
	if p.planCalls > len(p.plans) {
		return PlanOutcome{}, nil
	}
	return PlanOutcome{Actions: p.plans[p.planCalls-1]}, nil
}

// shiftGoal 改写根目标的描述（生产路径经 task.Store.SetGoal 与任务行同事务写入）。
func (p *goalShiftingPlanner) shiftGoal(ctx context.Context, taskID string) error {
	root, _, err := p.store.RootObjectiveOf(ctx, taskID)
	if err != nil {
		return err
	}
	return p.store.UpdateNodeContent(ctx, root.ID, explorationgraph.MustJSON(map[string]string{"description": "调整后的目标"}))
}

func rootOnlyStore(t *testing.T) *explorationgraph.Store {
	t.Helper()
	store := explorationgraph.NewMemoryStore()
	_, err := store.CreateNode(context.Background(), revisionNode("root", core.KindObjective, explorationgraph.SourceUser, openState(), 0))
	require.NoError(t, err)
	return store
}

// 规划期间目标被改写：按旧目标得出的整批提案作废，立即按新目标重新规划。
func TestPlanActions_GoalChangedDuringPlanningDiscardsTheBatch(t *testing.T) {
	store := rootOnlyStore(t)
	planner := &goalShiftingPlanner{store: store, plans: [][]explorationgraph.ActionDraft{
		{planAction("p-old", "按旧目标探测")},
		{planAction("p-new", "按新目标探测")},
	}}
	a := &Agent{taskID: revisionTask, graph: store, planner: planner, eventBus: &fakeEventBus{}, logger: zerolog.Nop(),
		onConverged: func(string, explorationgraph.GoalBasis) { t.Fatal("有新动作时不应收敛") }}
	ctx := context.Background()

	require.NoError(t, a.planActions(ctx))

	assert.Equal(t, 2, planner.planCalls, "目标变化后立即重新规划")
	open, err := store.ListOpenActions(ctx, revisionTask)
	require.NoError(t, err)
	require.Len(t, open, 1)
	assert.Equal(t, "p-new", open[0].ID, "按旧目标的提案整批不落")
}

// 规划期间目标被改写、而旧目标下的规划给不出新方向：不能据此收敛（会把新目标直接
// 结束），而是按新目标重新规划；收敛携带它所依据的目标。
func TestPlanActions_GoalChangedBeforeConvergenceReplans(t *testing.T) {
	store := rootOnlyStore(t)
	planner := &goalShiftingPlanner{store: store}
	var converged []explorationgraph.GoalBasis
	a := &Agent{taskID: revisionTask, graph: store, planner: planner, eventBus: &fakeEventBus{}, logger: zerolog.Nop(),
		onConverged: func(_ string, basis explorationgraph.GoalBasis) { converged = append(converged, basis) }}
	ctx := context.Background()

	require.NoError(t, a.planActions(ctx))

	assert.Equal(t, 2, planner.planCalls)
	current, err := store.GoalBasis(ctx, revisionTask)
	require.NoError(t, err)
	assert.Equal(t, []explorationgraph.GoalBasis{current}, converged, "只按新目标的规划宣告收敛")
}

// basisOf 读取任务当前的目标依据。
func basisOf(t *testing.T, store *explorationgraph.Store) explorationgraph.GoalBasis {
	t.Helper()
	basis, err := store.GoalBasis(context.Background(), revisionTask)
	require.NoError(t, err)
	return basis
}

// 带着所见图面的重规划请求，在处理时图面已有实质进展（目标改写、新的派生目标、新结果）
// 即作废：判断的前提已经变了（实测：监察者基于「1/2 已坐实」的图面请求重规划，三分钟后
// 才被处理，那时两个结果都已坐实）。新增的动作不使请求作废——原地打转时动作照样增长，
// 那正是请求要纠正的局面。不带图面的请求（目标调整）无条件有效。
func TestLiveReplanReasons_DropsRequestsWhosePremiseChanged(t *testing.T) {
	a, store := revisionAgent(t)
	ctx := context.Background()
	basis := basisOf(t, store)
	seen, err := store.Surface(ctx, revisionTask, basis)
	require.NoError(t, err)

	_, err = store.CreateNode(ctx, revisionNode("a-new", core.KindAction, explorationgraph.SourcePlanner, openState(), 5*time.Second))
	require.NoError(t, err)
	assert.Equal(t, []string{"原地打转"},
		a.liveReplanReasons(ctx, []replanRequest{{reason: "原地打转", seen: &seen}}),
		"只多了动作：请求仍成立")

	_, err = store.CreateNode(ctx, revisionNode("r-new", core.KindResult, explorationgraph.SourceEvaluator, nil, 6*time.Second))
	require.NoError(t, err)
	assert.Equal(t, []string{"目标已调整"}, a.liveReplanReasons(ctx, []replanRequest{
		{reason: "收益递减", seen: &seen},
		{reason: "目标已调整"},
	}), "出现新结果：基于旧图面的请求作废，无条件请求保留")
}
