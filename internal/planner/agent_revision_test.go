package planner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

const revisionTask = "task-revision"

func revisionNode(id string, kind core.NodeKind, source explorationgraph.SourceType, state *explorationgraph.State, offset time.Duration) explorationgraph.Node {
	return explorationgraph.Node{
		ID: id, TaskID: revisionTask, Kind: kind, State: state, SourceType: source,
		Content:   []byte(`{"description":"` + id + `","statement":"` + id + `"}`),
		CreatedAt: time.Unix(1700000000, 0).Add(offset),
	}
}

func openState() *explorationgraph.State {
	s := explorationgraph.StateOpen
	return &s
}

// closedDirectionNode 是规划者已关闭的方向：终态与关闭批注一同落下。
func closedDirectionNode(id string, closure explorationgraph.DirectionClosure, offset time.Duration) explorationgraph.Node {
	state := closure.Kind.State()
	n := revisionNode(id, core.KindObjective, explorationgraph.SourcePlanner, &state, offset)
	n.DirectionClosed = &closure
	return n
}

// revisionAgent 构造带内存图的 agent：根目标 root、进行中的方向 d1/d2、结果 r1。
func revisionAgent(t *testing.T) (*Agent, *explorationgraph.Store) {
	t.Helper()
	store := explorationgraph.NewMemoryStore()
	for _, n := range []explorationgraph.Node{
		revisionNode("root", core.KindObjective, explorationgraph.SourceUser, openState(), 0),
		revisionNode("d1", core.KindObjective, explorationgraph.SourcePlanner, openState(), time.Second),
		revisionNode("d2", core.KindObjective, explorationgraph.SourcePlanner, openState(), 2*time.Second),
		revisionNode("r1", core.KindResult, explorationgraph.SourceEvaluator, nil, 3*time.Second),
	} {
		_, err := store.CreateNode(context.Background(), n)
		require.NoError(t, err)
	}
	return &Agent{
		taskID:   revisionTask,
		graph:    store,
		planner:  &scriptedPlanner{},
		eventBus: &fakeEventBus{},
		logger:   zerolog.Nop(),
	}, store
}

func stateIn(t *testing.T, store *explorationgraph.Store, id string) explorationgraph.State {
	t.Helper()
	n, err := store.GetNode(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, n.State)
	return *n.State
}

func edgesIn(t *testing.T, store *explorationgraph.Store) [][3]string {
	t.Helper()
	edges, err := store.ListEdgesByTask(context.Background(), revisionTask)
	require.NoError(t, err)
	out := make([][3]string, 0, len(edges))
	for _, e := range edges {
		out = append(out, [3]string{e.SrcID, string(e.Rel), e.DstID})
	}
	return out
}

// 规划者的视野：根目标、进行中的方向（带处境与短号）与已关闭的方向（带类别与理由）分列；
// 新方向的编号从进行中的方向之后接着编。
func TestGatherContext_SplitsOpenAndClosedDirections(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	for _, n := range []explorationgraph.Node{
		revisionNode("root", core.KindObjective, explorationgraph.SourceUser, openState(), 0),
		revisionNode("live", core.KindObjective, explorationgraph.SourcePlanner, openState(), time.Second),
		closedDirectionNode("done", explorationgraph.DirectionClosure{Kind: explorationgraph.DirectionExhausted, Reason: "名下能做的都做了"}, 2*time.Second),
	} {
		_, err := store.CreateNode(context.Background(), n)
		require.NoError(t, err)
	}
	action := revisionNode("a1", core.KindAction, explorationgraph.SourcePlanner, openState(), 3*time.Second)
	require.NoError(t, store.CreateNodeWithEdges(context.Background(), action,
		[]explorationgraph.Edge{{TaskID: revisionTask, SrcID: "live", Rel: explorationgraph.RelGenerates, DstID: "a1", CreatedAt: time.Now()}}))

	planCtx, err := (&Engine{}).gatherContext(context.Background(), store, revisionTask)
	require.NoError(t, err)

	assert.Equal(t, "root", planCtx.RootID)
	require.Len(t, planCtx.Directions, 1)
	assert.Equal(t, "live", planCtx.Directions[0].ID)
	assert.Equal(t, 1, planCtx.Directions[0].Actions)
	assert.Equal(t, 1, planCtx.Directions[0].InFlight)
	require.Len(t, planCtx.ClosedDirections, 1)
	assert.Equal(t, &explorationgraph.DirectionClosure{Kind: explorationgraph.DirectionExhausted, Reason: "名下能做的都做了"},
		planCtx.ClosedDirections[0].Closure)
	assert.Equal(t, "live", planCtx.owner["a1"])

	section := buildObjectiveSection(planCtx)
	assert.Contains(t, section, "### 进行中的方向\n（本轮每个方向都要交代；要提出新方向时，编号从 D2 起接着编）\n- [D1] live（")
	assert.False(t, strings.Contains(section, "done"), "已关闭的方向另列一节：%s", section)
	closed := buildClosedDirectionsSection(planCtx.ClosedDirections)
	assert.Contains(t, closed, "## 已关闭的方向\n- done（已走到头：名下能做的都做了）")
}

// 复核方的异议标在对应的方向与线索旁：它是条目的处境，每轮都看得见；看过回应仍不同意的写明。
func TestPlanningPrompt_MarksObjectionsOnTheirItems(t *testing.T) {
	now := time.Unix(1700000100, 0)
	ctx := &PlanningContext{
		Now:        now,
		Directions: []explorationgraph.Direction{{Node: explorationgraph.Node{ID: "d1", CreatedAt: now}}, {Node: explorationgraph.Node{ID: "d2", CreatedAt: now}}},
		OpenLeads:  []OpenLead{{ID: "l1", Statement: "上传目录可写", CreatedAt: now}},
		Objections: map[string]Objection{"d2": {Reason: "名下还没有动作"}, "l1": {Reason: "目标要查全", Answered: true}},
	}
	section := buildObjectiveSection(ctx)
	assert.Contains(t, section, "- [D1] d1（已提出不到 1 分钟；名下还没有动作）\n")
	assert.Contains(t, section, "- [D2] d2（已提出不到 1 分钟；名下还没有动作；监察者不同意关闭：名下还没有动作）\n")
	assert.Contains(t, buildOpenLeadsSection(ctx),
		"- [L1] 上传目录可写（已挂不到 1 分钟；监察者看过你的回应仍不同意关闭：目标要查全（再关闭时带着这条异议落定））\n")
}

// 没有进行中的方向时也列这一节，并写明新方向从 D1 起编号。
func TestBuildObjectiveSection_NoDirections(t *testing.T) {
	section := buildObjectiveSection(&PlanningContext{Objective: "摸清目标"})
	assert.Contains(t, section, "## 任务目标\n摸清目标\n\n### 进行中的方向\n（目前没有进行中的方向；要提出新方向时从 D1 起编号）\n")
	assert.Empty(t, buildClosedDirectionsSection(nil))
}

// 一次常规规划的结论整体落图：新方向带着催生它的结果、动作挂在它下、走完的方向关闭并收回
// 名下没做完的动作——同一个修订里要么全落、要么都不落。
func TestApplyOutcome_DirectionsLandWithActionsInOneRevision(t *testing.T) {
	a, store := revisionAgent(t)
	ctx := context.Background()
	queued := revisionNode("stale", core.KindAction, explorationgraph.SourcePlanner, openState(), 4*time.Second)
	require.NoError(t, store.CreateNodeWithEdges(ctx, queued,
		[]explorationgraph.Edge{{TaskID: revisionTask, SrcID: "d1", Rel: explorationgraph.RelGenerates, DstID: "stale", CreatedAt: time.Now()}}))
	fresh := newDirectionDraft(revisionTask, "换一个入口", "结果打开了新的面", []string{"r1"})
	action := planAction("p1", "沿新方向探测")
	action.ObjectiveID = fresh.Node.ID
	var converged bool
	a.onConverged = func(string, explorationgraph.GoalBasis) { converged = true }

	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), PlanOutcome{
		AddedObjectives:  []explorationgraph.ObjectiveDraft{fresh},
		ClosedDirections: []explorationgraph.DirectionClosing{{DirectionID: "d1", Kind: explorationgraph.DirectionReached, Reason: "已有坐实的结果", Results: []string{"r1"}}},
		Actions:          []explorationgraph.ActionDraft{action},
	}, "planning"))

	assert.Equal(t, explorationgraph.StateOpen, stateIn(t, store, fresh.Node.ID))
	assert.Equal(t, explorationgraph.StateCompleted, stateIn(t, store, "d1"), "关闭落成类别的终态")
	assert.Equal(t, explorationgraph.StateAborted, stateIn(t, store, "stale"), "已关闭方向名下没做完的动作被收回")
	assert.Equal(t, explorationgraph.StateOpen, stateIn(t, store, "d2"), "别处不动")
	assert.Contains(t, edgesIn(t, store), [3]string{"r1", string(explorationgraph.RelTriggers), fresh.Node.ID}, "新方向由催生它的结果滋生")
	assert.Contains(t, edgesIn(t, store), [3]string{fresh.Node.ID, string(explorationgraph.RelGenerates), "p1"}, "动作挂在新方向下")
	assert.False(t, converged)
	assert.Nil(t, a.conclusion, "图面有变化，此前的结论作废")
}

// 只关闭方向、不排新动作的一轮也是图面的变化：「等待」结论作废，不走收敛判定。
func TestApplyOutcome_ClosingADirectionIsAGraphChange(t *testing.T) {
	a, store := revisionAgent(t)
	converged := 0
	a.onConverged = func(string, explorationgraph.GoalBasis) { converged++ }

	require.NoError(t, a.applyOutcome(context.Background(), basisOf(t, store), mustSurface(t, a), PlanOutcome{
		ClosedDirections: []explorationgraph.DirectionClosing{{DirectionID: "d2", Kind: explorationgraph.DirectionAbandoned, Reason: "超出任务目标"}},
	}, "planning"))

	assert.Equal(t, explorationgraph.StateAborted, stateIn(t, store, "d2"))
	assert.Nil(t, a.conclusion)
	assert.Zero(t, converged)
}

// 收敛判定的唯一口径（TaskStats.Outstanding）：待验证的假设、非终态动作与没交代的方向阻止
// 收敛，常规规划与 monitor 强制重规划两条路径一致；坐实的结果不是未完结工作。
func TestHandleNoActions_OutstandingBlocksConvergence(t *testing.T) {
	pending := explorationgraph.VerificationPending
	closeDirections := func(t *testing.T, store *explorationgraph.Store) {
		_, err := store.RevisePlan(context.Background(), revisionTask, explorationgraph.PlanRevision{Basis: basisOf(t, store),
			ClosedDirections: []explorationgraph.DirectionClosing{
				{DirectionID: "d1", Kind: explorationgraph.DirectionExhausted, Reason: "走到头"},
				{DirectionID: "d2", Kind: explorationgraph.DirectionAbandoned, Reason: "放弃"},
			}})
		require.NoError(t, err)
	}
	cases := []struct {
		name    string
		seed    func(t *testing.T, store *explorationgraph.Store)
		blocked bool
	}{
		{"方向没交代", func(*testing.T, *explorationgraph.Store) {}, true},
		{"只有结果", closeDirections, false},
		{"待验证假设", func(t *testing.T, store *explorationgraph.Store) {
			closeDirections(t, store)
			obs := revisionNode("o1", core.KindObservation, explorationgraph.SourceExecutor, nil, 5*time.Second)
			obs.VerificationStatus = &pending
			_, err := store.CreateNode(context.Background(), obs)
			require.NoError(t, err)
		}, true},
		{"在途动作", func(t *testing.T, store *explorationgraph.Store) {
			closeDirections(t, store)
			_, err := store.CreateNode(context.Background(), revisionNode("a1", core.KindAction, explorationgraph.SourcePlanner, openState(), 5*time.Second))
			require.NoError(t, err)
		}, true},
	}
	for _, tc := range cases {
		for _, trigger := range []string{"planning", "forced replan"} {
			t.Run(tc.name+"/"+trigger, func(t *testing.T) {
				a, store := revisionAgent(t)
				converged := 0
				a.onConverged = func(string, explorationgraph.GoalBasis) { converged++ }
				tc.seed(t, store)

				require.NoError(t, a.handleNoActions(context.Background(), basisOf(t, store), trigger))

				assert.Equal(t, !tc.blocked, converged == 1)
			})
		}
	}
}

// 规划期间图上长出了规划者没见过的进展（新观察、新线索、新坐实的结果）：这一轮「等待」
// 或「收尾」不据此判收敛，下一轮按新图面重判；图面没有变化时照常收敛。
func TestApplyOutcome_ProgressUnseenByThePlannerHoldsConvergence(t *testing.T) {
	a, store := revisionAgent(t)
	ctx := context.Background()
	basis, view, err := a.planningBasis(ctx)
	require.NoError(t, err)
	converged := 0
	a.onConverged = func(string, explorationgraph.GoalBasis) { converged++ }

	// 1. 规划期间出现普通新观察：等待结论不判收敛，下一轮按新图面重规划
	_, err = store.CreateNode(ctx, explorationgraph.Node{
		ID: "f-unseen", TaskID: revisionTask, Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
		Content: []byte(`{"category":"behavior","statement":"规划期间落图的新事实"}`),
	})
	require.NoError(t, err)
	require.NoError(t, a.applyOutcome(ctx, basis, view, PlanOutcome{}, "planning"))
	assert.Zero(t, converged, "规划期间有新观察落图，等待结论不能据此收敛")
	require.NotNil(t, a.conclusion)
	assert.False(t, a.conclusion.holds(mustSurface(t, a)), "等待的结论对新图面不成立：下一轮重新规划")

	// 2. 规划期间出现新线索：即便规划者输出了 Stop，也不收回动作、不收敛
	viewBeforeStop := mustSurface(t, a)
	_, err = store.CreateNode(ctx, explorationgraph.Node{
		ID: "l-unseen", TaskID: revisionTask, Kind: core.KindObservation, SourceType: explorationgraph.SourceExecutor,
		Content: []byte(`{"category":"access","statement":"规划期间落图的新线索"}`),
		Lead:    &explorationgraph.LeadSpec{Next: "探测", Question: "是否可达", Potential: "高价值入口"},
	})
	require.NoError(t, err)
	_, err = store.CreateNode(ctx, revisionNode("a-live", core.KindAction, explorationgraph.SourcePlanner, openState(), 7*time.Second))
	require.NoError(t, err)
	ok, err := store.ClaimAction(ctx, revisionTask, "a-live", "run-1")
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, a.applyOutcome(ctx, basis, viewBeforeStop, PlanOutcome{WrapUp: true}, "planning"))
	assert.Zero(t, converged, "规划期间出现新线索，收尾不落定")
	assert.Equal(t, explorationgraph.StateRunning, stateIn(t, store, "a-live"), "收尾未落定，不收回在途动作")
	assert.False(t, a.conclusion.holds(mustSurface(t, a)), "新线索使停探结论失效：下一轮按新图面重判")

	// 在途动作完结后按最新图面再判一次：新线索与两个方向还没交代，不收敛
	ok, err = store.FinishAction(ctx, revisionTask, "a-live", "run-1", explorationgraph.StateCompleted, "")
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, a.applyOutcome(ctx, basis, mustSurface(t, a), PlanOutcome{}, "planning"))
	assert.Zero(t, converged, "线索与方向还没交代，不收敛")

	// 交代掉它们之后，图上什么都不剩即收敛
	require.NoError(t, a.applyOutcome(ctx, basis, mustSurface(t, a), PlanOutcome{
		ClosedLeads: []explorationgraph.LeadClosing{{LeadID: "l-unseen", Kind: explorationgraph.ClosureNotWorth, Reason: "不值得"}},
		ClosedDirections: []explorationgraph.DirectionClosing{
			{DirectionID: "d1", Kind: explorationgraph.DirectionExhausted, Reason: "走到头"},
			{DirectionID: "d2", Kind: explorationgraph.DirectionAbandoned, Reason: "放弃"},
		},
	}, "planning"))
	require.NoError(t, a.applyOutcome(ctx, basis, mustSurface(t, a), PlanOutcome{}, "planning"))
	assert.Equal(t, 1, converged, "按新图面再判一次，什么都不剩即收敛")
}

// 动作预算已用尽时，规划者跳过新一轮规划，等在途工作落定后由完成检测器收尾。
func TestPlanRound_SkipsWhenActionBudgetReached(t *testing.T) {
	a, store := revisionAgent(t)
	ctx := context.Background()
	_, err := store.CreateNode(ctx, revisionNode("a1", core.KindAction, explorationgraph.SourcePlanner, openState(), 5*time.Second))
	require.NoError(t, err)
	ok, err := store.ClaimAction(ctx, revisionTask, "a1", "run-1")
	require.NoError(t, err)
	require.True(t, ok)

	calls := 0
	a.actionBudget = 1
	a.planner = &countingBudgetPlanner{onPlan: func() { calls++ }}
	require.NoError(t, a.planRound(ctx))
	require.NoError(t, a.forcePlanActions(ctx, []string{"路线收窄"}))
	assert.Zero(t, calls, "动作预算已达上限，常规规划与强制重规划都不应再调用规划器")
}

type countingBudgetPlanner struct{ onPlan func() }

func (p *countingBudgetPlanner) Plan(context.Context, *explorationgraph.Store, string, PlanRequest) (PlanOutcome, error) {
	p.onPlan()
	return PlanOutcome{}, nil
}

func mustSurface(t *testing.T, a *Agent) explorationgraph.Surface {
	t.Helper()
	_, view, err := a.planningBasis(context.Background())
	require.NoError(t, err)
	return view
}

func planAction(id, instruction string) explorationgraph.ActionDraft {
	n := revisionNode(id, core.KindAction, explorationgraph.SourcePlanner, openState(), 10*time.Second)
	n.Content = []byte(`{"instruction":"` + instruction + `"}`)
	return explorationgraph.ActionDraft{Node: n}
}

// 规划入口与人工注入同一口径：没声明方向的动作挂根目标（重复与空指令在规划时已剔除，见
// TestEngineAdmitActions_FiltersRepeatsAndBlanks）。
func TestApplyPlan_HangsOnRoot(t *testing.T) {
	a, store := revisionAgent(t)
	ctx := context.Background()

	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), PlanOutcome{Actions: []explorationgraph.ActionDraft{
		planAction("p1", "探测登录接口"),
	}}, "planning"))

	actions, err := store.ListNodesByKind(ctx, revisionTask, core.KindAction)
	require.NoError(t, err)
	require.Len(t, actions, 1)
	assert.Equal(t, "p1", actions[0].ID)
	assert.Equal(t, [][3]string{{"root", string(explorationgraph.RelGenerates), "p1"}}, edgesIn(t, store))
}

// 没有根目标就没有规划依据：不调用规划器，也不落孤立动作。
func TestPlanActions_RequiresRootObjective(t *testing.T) {
	store := explorationgraph.NewMemoryStore()
	planner := &goalShiftingPlanner{store: store, plans: [][]explorationgraph.ActionDraft{{planAction("p1", "x")}}}
	a := &Agent{taskID: revisionTask, graph: store, planner: planner, eventBus: &fakeEventBus{}, logger: zerolog.Nop()}

	require.Error(t, a.planActions(context.Background()))
	assert.Zero(t, planner.planCalls)
	actions, err := store.ListNodesByKind(context.Background(), revisionTask, core.KindAction)
	require.NoError(t, err)
	assert.Empty(t, actions, "无根目标不落孤立动作")
}
