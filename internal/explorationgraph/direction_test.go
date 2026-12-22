package explorationgraph

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/core"
)

// seedWithEdges 建节点并连同它的边一起落图，失败即刻终止测试。
func seedWithEdges(t *testing.T, store *Store, n Node, edges ...Edge) {
	t.Helper()
	if n.TaskID == "" {
		n.TaskID = revTask
	}
	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now()
	}
	for i := range edges {
		edges[i].TaskID = revTask
		if edges[i].CreatedAt.IsZero() {
			edges[i].CreatedAt = time.Now()
		}
	}
	require.NoError(t, store.CreateNodeWithEdges(context.Background(), n, edges), "建节点 %s", n.ID)
}

func generates(src, dst string) Edge { return Edge{SrcID: src, Rel: RelGenerates, DstID: dst} }

func endedAction(id string, state State, at time.Time) Node {
	s := state
	return Node{ID: id, Kind: core.KindAction, State: &s, SourceType: SourcePlanner,
		Content: []byte(`{"instruction":"做"}`), CreatedAt: at, UpdatedAt: at}
}

func directionIDs(dirs []Direction) []string {
	ids := make([]string, 0, len(dirs))
	for _, d := range dirs {
		ids = append(ids, d.ID)
	}
	return ids
}

// 方向的处境全部由图推导：名下动作与在办数、待深挖线索与待验证假设（归产出它的动作所属的
// 方向）、坐实的结果、最近一次进展；已关闭的带着类别与理由。
func TestDirections_SituationIsDerivedFromTheGraph(t *testing.T) {
	store := revisionFixture(t)
	ctx := context.Background()
	settled := time.Now().Add(-30 * time.Minute)

	seedWithEdges(t, store, endedAction("a1", StateCompleted, settled), generates("d1", "a1"))
	seedWithEdges(t, store, endedAction("a2", StateRunning, settled), generates("d1", "a2"))
	seedWithEdges(t, store, endedAction("a3", StateOpen, settled), generates("root", "a3"))
	seedWithEdges(t, store, endedAction("a4", StateAborted, settled), generates("d2", "a4"))
	pending, verifying, confirmed := VerificationPending, VerificationVerifying, VerificationConfirmed
	seedWithEdges(t, store, Node{ID: "f1", Kind: core.KindObservation, SourceType: SourceExecutor,
		Content: []byte(`{"statement":"后台还有 8 个模块没看","category":"access"}`),
		Lead:    &LeadSpec{Next: "逐个模块走一遍", Question: "是否同样可利用", Potential: "每多一个模块多一条主张"}}, generates("a1", "f1"))
	seedWithEdges(t, store, Node{ID: "h1", Kind: core.KindObservation, SourceType: SourceExecutor, VerificationStatus: &pending}, generates("a2", "h1"))
	seedWithEdges(t, store, Node{ID: "h3", Kind: core.KindObservation, SourceType: SourceExecutor, VerificationStatus: &verifying}, generates("a1", "h3"))
	seedWithEdges(t, store, Node{ID: "h2", Kind: core.KindObservation, SourceType: SourceExecutor, VerificationStatus: &confirmed}, generates("a1", "h2"))

	all, err := store.Directions(ctx, revTask)
	require.NoError(t, err)
	require.Len(t, all, 3, "根目标不是方向；关闭的也在其中")
	byID := map[string]Direction{}
	for _, d := range all {
		byID[d.ID] = d
	}

	d1 := byID["d1"]
	assert.True(t, d1.Open())
	assert.Equal(t, 2, d1.Actions)
	assert.Equal(t, 1, d1.InFlight)
	assert.Equal(t, 1, d1.OpenLeads, "线索归产出它的动作所属的方向")
	assert.Equal(t, 2, d1.PendingHypotheses, "待验证与验证中都还在复现门里")
	assert.Equal(t, 1, d1.Results)
	require.NotNil(t, d1.LastProgress)
	assert.WithinDuration(t, settled, *d1.LastProgress, time.Second)

	assert.Equal(t, Direction{Node: byID["d2"].Node, Actions: 1}, byID["d2"], "被收回的动作不算进展")

	done := byID["d-done"]
	assert.False(t, done.Open())
	assert.Equal(t, &DirectionClosure{Kind: DirectionReached, Reason: "已有坐实的结果", Results: []string{"r1"}}, done.Closure)

	open, err := store.OpenDirections(ctx, revTask)
	require.NoError(t, err)
	assert.Equal(t, []string{"d1", "d2"}, directionIDs(open))
	closedDirs, err := store.ClosedDirections(ctx, revTask)
	require.NoError(t, err)
	assert.Equal(t, []string{"d-done"}, directionIDs(closedDirs))
}

func TestDirections_NoneWithoutDerivedObjectives(t *testing.T) {
	store := NewMemoryStore()
	seedNode(t, store, rootObjective("root"))

	dirs, err := store.Directions(context.Background(), revTask)
	require.NoError(t, err)
	assert.Empty(t, dirs)
}

// 关闭类别投影成目标节点的终态；已无必要与放弃同落 aborted，靠关闭批注区分。只有已无必要
// 限于收尾。
func TestDirectionClosureKind_MapsToObjectiveStates(t *testing.T) {
	assert.Equal(t, StateCompleted, DirectionReached.State())
	assert.Equal(t, StateExhausted, DirectionExhausted.State())
	assert.Equal(t, StateAborted, DirectionAbandoned.State())
	assert.Equal(t, StateAborted, DirectionMoot.State())
	assert.True(t, DirectionExhausted.Valid())
	assert.True(t, DirectionMoot.Valid())
	assert.False(t, DirectionClosureKind("made_up").Valid())
	assert.Equal(t, State(""), DirectionClosureKind("made_up").State())
	assert.True(t, DirectionMoot.WrapUpOnly())
	assert.False(t, DirectionAbandoned.WrapUpOnly())
}

// 方向开不开只看规划者的关闭批注：节点状态不再是开关的依据——任务结束时不替方向下结论。
func TestDirections_OpenUnlessThePlannerClosedIt(t *testing.T) {
	store := NewMemoryStore()
	seedNode(t, store, rootObjective("root"))
	seedNode(t, store, derivedObjective("legacy-state-only", StateExhausted))
	seedNode(t, store, closedDirection("closed", DirectionClosure{Kind: DirectionMoot, Reason: "目标已有答案"}))

	open, err := store.OpenDirections(context.Background(), revTask)
	require.NoError(t, err)
	assert.Equal(t, []string{"legacy-state-only"}, directionIDs(open), "没有关闭批注的方向仍开着")
	closed, err := store.ClosedDirections(context.Background(), revTask)
	require.NoError(t, err)
	require.Len(t, closed, 1)
	assert.Equal(t, DirectionMoot, closed[0].Closure.Kind)
}

// 路线宽度按实际执行的动作算：在办动作分属几条路线、最近了结的动作分属几条路线、
// 只有一条路线走了多久（从最近一次别的路线收尾算起）。
func TestBreadth_CountsLinesByExecutedActions(t *testing.T) {
	store := revisionFixture(t)
	t0 := time.Now().Add(-2 * time.Hour)
	seedWithEdges(t, store, endedAction("a1", StateCompleted, t0.Add(10*time.Minute)), generates("d1", "a1"))
	seedWithEdges(t, store, endedAction("a2", StateCompleted, t0.Add(20*time.Minute)), generates("d1", "a2"))
	seedWithEdges(t, store, endedAction("a3", StateCompleted, t0.Add(25*time.Minute)), generates("root", "a3"))
	seedWithEdges(t, store, endedAction("a4", StateCompleted, t0.Add(40*time.Minute)), generates("d1", "a4"))
	seedWithEdges(t, store, endedAction("a5", StateRunning, t0.Add(45*time.Minute)), generates("d1", "a5"))

	b, err := store.Breadth(context.Background(), revTask, t0.Add(50*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, 1, b.Lines, "只有 d1 下有在办动作")
	assert.Equal(t, 2, b.RecentLines, "最近了结的动作分属 d1 与根目标")
	assert.Equal(t, 25*time.Minute, b.SingleLineFor.Truncate(time.Minute), "自别的路线（a3）收尾起只剩 d1")

	// 最近 10 个已了结动作分属 3 条路线时，RecentLines 必须如实算出 3（不能在遇到第一条不同路线时提前 break 封顶为 2）。
	seedWithEdges(t, store, endedAction("a6", StateCompleted, t0.Add(15*time.Minute)), generates("d2", "a6"))
	b, err = store.Breadth(context.Background(), revTask, t0.Add(50*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, 3, b.RecentLines, "最近了结的动作分属 d1、d2 与根目标三条路线")
	assert.Equal(t, 25*time.Minute, b.SingleLineFor.Truncate(time.Minute), "单线时长仍自最近一次别的路线（a3）收尾算起")
}

// 从来只有一条路线时，单线的时长从它名下最早的那个动作排出算起；没有已了结的动作就没有时长。
func TestBreadth_SingleLineSinceTheFirstAction(t *testing.T) {
	store := revisionFixture(t)
	t0 := time.Now().Add(-2 * time.Hour)

	b, err := store.Breadth(context.Background(), revTask, t0.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, Breadth{}, b)

	seedWithEdges(t, store, endedAction("a1", StateCompleted, t0.Add(10*time.Minute)), generates("d1", "a1"))
	seedWithEdges(t, store, endedAction("a2", StateFailed, t0.Add(30*time.Minute)), generates("d1", "a2"))
	seedWithEdges(t, store, endedAction("a3", StateAborted, t0.Add(40*time.Minute)), generates("root", "a3"))

	b, err = store.Breadth(context.Background(), revTask, t0.Add(50*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, 1, b.RecentLines, "被收回的动作不占了结的名额")
	assert.Equal(t, 40*time.Minute, b.SingleLineFor.Truncate(time.Minute))
}

func closing(id string, kind DirectionClosureKind, reason string) DirectionClosing {
	return DirectionClosing{DirectionID: id, Kind: kind, Reason: reason}
}

// 关闭方向落成类别投影的终态，类别与理由批注在方向上，报告里列出；其余字段不动。
func TestRevisePlan_ClosesDirectionWithKindAndReason(t *testing.T) {
	store := revisionFixture(t)
	ctx := context.Background()

	report, err := store.RevisePlan(ctx, revTask, PlanRevision{Basis: basisOf(t, store), ClosedDirections: []DirectionClosing{
		closing("d1", DirectionExhausted, " 名下能做的都做了 "),
		closing("d1", DirectionAbandoned, "同一次修订里的第二次关闭不生效"),
	}})
	require.NoError(t, err)

	assert.Equal(t, []string{"d1"}, report.ClosedDirections)
	assert.Empty(t, report.Rejected)
	d1, err := store.GetNode(ctx, "d1")
	require.NoError(t, err)
	assert.Equal(t, StateExhausted, *d1.State)
	assert.Equal(t, &DirectionClosure{Kind: DirectionExhausted, Reason: "名下能做的都做了"}, d1.DirectionClosed)
	assert.Equal(t, SourcePlanner, d1.SourceType, "身份字段不丢")
	assert.Equal(t, StateOpen, nodeState(t, store, "d2"), "别的地方不动")
}

// 达成要有坐实的结果作证：引用存在的结果才成立，结果随关闭记下；不引用或只引用不存在的被剔除。
func TestRevisePlan_ReachedDirectionCitesConfirmedResults(t *testing.T) {
	store := revisionFixture(t)
	ctx := context.Background()

	report, err := store.RevisePlan(ctx, revTask, PlanRevision{Basis: basisOf(t, store), ClosedDirections: []DirectionClosing{
		{DirectionID: "d1", Kind: DirectionReached, Reason: "已回答", Results: []string{"r1", "ghost"}},
		{DirectionID: "d2", Kind: DirectionReached, Reason: "没有引用结果"},
	}})
	require.NoError(t, err)

	assert.Equal(t, []string{"d1"}, report.ClosedDirections)
	d1, err := store.GetNode(ctx, "d1")
	require.NoError(t, err)
	assert.Equal(t, []string{"r1"}, d1.DirectionClosed.Results)
	assert.Contains(t, report.Rejected, RejectedReference{FieldCloseDirections, "ghost", "不是本任务的结果"})
	assert.Contains(t, report.Rejected, RejectedReference{FieldCloseDirections, "d2", "达成须引用本任务已坐实的结果"})
	assert.Equal(t, StateOpen, nodeState(t, store, "d2"))
}

// 已无必要是对整个任务的结论：只有收尾的修订能判，继续探索时被剔除。
func TestRevisePlan_MootIsWrapUpOnly(t *testing.T) {
	store := revisionFixture(t)
	ctx := context.Background()

	report, err := store.RevisePlan(ctx, revTask, PlanRevision{Basis: basisOf(t, store),
		ClosedDirections: []DirectionClosing{closing("d1", DirectionMoot, "目标已有答案")},
		AddedActions:     []ActionDraft{actionDraft("a1", nil)},
	})
	require.NoError(t, err)
	assert.Empty(t, report.ClosedDirections)
	assert.Contains(t, report.Rejected, RejectedReference{FieldCloseDirections, "d1", "已无必要只在收尾时可判"})

	report, err = store.RevisePlan(ctx, revTask, PlanRevision{Basis: basisOf(t, store), WrapUp: true, WrapUpReason: "收尾",
		ClosedDirections: []DirectionClosing{closing("d1", DirectionMoot, "目标已有答案")},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"d1"}, report.ClosedDirections)
	assert.Equal(t, StateAborted, nodeState(t, store, "d1"))
}

// 关闭的引用不成立只剔除那一条并如实报告，修订的其余部分照常落图：不是进行中的方向
// （根目标、别的类型的节点、不存在的、已关闭的）、类别不对、没写理由。
func TestRevisePlan_RejectsInvalidDirectionClosings(t *testing.T) {
	store := revisionFixture(t)
	ctx := context.Background()

	report, err := store.RevisePlan(ctx, revTask, PlanRevision{Basis: basisOf(t, store),
		ClosedDirections: []DirectionClosing{
			closing("root", DirectionReached, "根目标不是方向"),
			closing("r1", DirectionReached, "结果不是方向"),
			closing("ghost", DirectionReached, "不存在"),
			closing("d-done", DirectionReached, "已经关了"),
			closing("d1", DirectionClosureKind("made_up"), "类别不对"),
			closing("d2", DirectionReached, "  "),
		},
		AddedActions: []ActionDraft{actionDraft("a1", nil)},
	})
	require.NoError(t, err)

	assert.Equal(t, []string{"a1"}, report.AddedActions, "剔除不拖垮修订")
	assert.Empty(t, report.ClosedDirections)
	reasons := make([]string, 0, len(report.Rejected))
	for _, r := range report.Rejected {
		assert.Equal(t, FieldCloseDirections, r.Field)
		reasons = append(reasons, r.ID+"："+r.Reason)
	}
	assert.Equal(t, []string{
		"root：不是本任务进行中的方向",
		"r1：不是本任务进行中的方向",
		"ghost：不是本任务进行中的方向",
		"d-done：不是本任务进行中的方向",
		"d1：不是方向的关闭类别",
		"d2：缺少关闭的理由",
	}, reasons)
	assert.Equal(t, StateOpen, nodeState(t, store, "d1"))
	assert.Equal(t, StateOpen, nodeState(t, store, "d2"))
}

// 关闭方向连带收回它名下还没做完的规划动作：待执行与执行中的都落已中止并记下原因；已结束的、
// 经人审过的与别的方向下的不动。
func TestRevisePlan_ClosingADirectionWithdrawsItsUnfinishedActions(t *testing.T) {
	store := revisionFixture(t)
	ctx := context.Background()
	now := time.Now()
	seedWithEdges(t, store, endedAction("queued", StateOpen, now), generates("d1", "queued"))
	seedWithEdges(t, store, endedAction("running", StateRunning, now), generates("d1", "running"))
	reviewed := endedAction("reviewed", StateRunning, now)
	reviewed.Metadata = []byte(`{"approval_id":"ap-1"}`)
	seedWithEdges(t, store, reviewed, generates("d1", "reviewed"))
	seedWithEdges(t, store, endedAction("done", StateCompleted, now), generates("d1", "done"))
	seedWithEdges(t, store, endedAction("elsewhere", StateOpen, now), generates("d2", "elsewhere"))

	report, err := store.RevisePlan(ctx, revTask, PlanRevision{Basis: basisOf(t, store),
		ClosedDirections: []DirectionClosing{closing("d1", DirectionAbandoned, "超出任务目标")},
	})
	require.NoError(t, err)

	assert.ElementsMatch(t, []string{"queued", "running"}, report.WithdrawnActions)
	assert.Equal(t, StateAborted, nodeState(t, store, "queued"))
	assert.Equal(t, StateAborted, nodeState(t, store, "running"))
	queued, err := store.GetNode(ctx, "queued")
	require.NoError(t, err)
	assert.Equal(t, "所属方向已关闭：超出任务目标", *queued.StateReason)
	assert.Equal(t, StateCompleted, nodeState(t, store, "done"))
	assert.Equal(t, StateRunning, nodeState(t, store, "reviewed"), "经人审过的动作照常做完")
	assert.Equal(t, StateOpen, nodeState(t, store, "elsewhere"), "别的方向下的动作不动")

	_, err = store.RevisePlan(ctx, revTask, PlanRevision{Basis: basisOf(t, store), AddedActions: []ActionDraft{actionDraft("a1", nil)}})
	require.NoError(t, err)
	assert.Equal(t, StateOpen, nodeState(t, store, "elsewhere"), "不关闭方向的修订不收回任何动作")
}

// 关闭先于排动作：同一次修订里刚关闭的方向挂不上新动作，动作改挂根目标并报告。
func TestRevisePlan_ActionCannotHangOnADirectionClosedByTheSameRevision(t *testing.T) {
	store := revisionFixture(t)
	action := actionDraft("a1", nil)
	action.ObjectiveID = "d1"

	report, err := store.RevisePlan(context.Background(), revTask, PlanRevision{Basis: basisOf(t, store),
		ClosedDirections: []DirectionClosing{closing("d1", DirectionAbandoned, "超出任务目标")},
		AddedActions:     []ActionDraft{action},
	})
	require.NoError(t, err)

	assert.Equal(t, []string{"d1"}, report.ClosedDirections)
	assert.True(t, edgesOf(t, store, RelGenerates)[[2]string{"root", "a1"}])
	require.Len(t, report.Rejected, 1)
	assert.Equal(t, RejectedReference{FieldDirection, "d1", "方向已结束（aborted）"}, report.Rejected[0])
}

// racingStore 在第一次读快照之后、应用之前，替别的修订把方向关掉：本修订按旧快照构造的
// 条件状态迁移落空，按新快照重做——那条关闭按失效剔除，修订的其余部分照常落图。
type racingStore struct {
	core.GraphStore
	reads int
	hook  func()
}

func (r *racingStore) ListNodes(ctx context.Context, q core.GraphNodeQuery) ([]*core.GraphNode, error) {
	r.reads++
	if r.reads == 2 { // 第 1 次读的是目标快照；这次读结果时并发修订先落了
		r.hook()
	}
	return r.GraphStore.ListNodes(ctx, q)
}

func TestRevisePlan_RacedClosingIsRedoneOnTheFreshSnapshot(t *testing.T) {
	store := revisionFixture(t)
	inner := &racingStore{GraphStore: store.graphStore}
	inner.hook = func() {
		require.NoError(t, inner.ApplyChangeSet(context.Background(), core.GraphChangeSet{
			Transitions: []core.GraphStateTransition{{TaskID: revTask, NodeID: "d1", From: "open", To: "exhausted"}},
			Annotations: []core.GraphNodeAnnotation{{TaskID: revTask, NodeID: "d1", Once: true,
				Metadata: map[string]interface{}{metaDirectionClosed: map[string]interface{}{"kind": "exhausted", "reason": "先到"}}}},
		}))
	}
	store.graphStore = inner

	report, err := store.RevisePlan(context.Background(), revTask, PlanRevision{Basis: basisOf(t, store),
		ClosedDirections: []DirectionClosing{closing("d1", DirectionAbandoned, "按旧快照要关")},
		AddedActions:     []ActionDraft{actionDraft("a1", nil)},
	})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, inner.reads, 3, "按新快照重做过")

	assert.Equal(t, []string{"a1"}, report.AddedActions)
	assert.Empty(t, report.ClosedDirections)
	require.Len(t, report.Rejected, 1)
	assert.Equal(t, "不是本任务进行中的方向", report.Rejected[0].Reason)
	d1, err := store.GetNode(context.Background(), "d1")
	require.NoError(t, err)
	assert.Equal(t, StateExhausted, *d1.State, "先到的那次关闭为准")
}
