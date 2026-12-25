package planner

import (
	"context"
	"errors"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
)

// scriptedReviewer 按次序给出复核结论（超出脚本即重复最后一条），记下收到的审看。
type scriptedReviewer struct {
	verdicts []map[string]string
	err      error
	reviews  []ClosingReview
}

func (r *scriptedReviewer) ReviewClosings(_ context.Context, review ClosingReview) (map[string]string, error) {
	r.reviews = append(r.reviews, review)
	if r.err != nil {
		return nil, r.err
	}
	if len(r.verdicts) == 0 {
		return nil, nil
	}
	return r.verdicts[min(len(r.reviews), len(r.verdicts))-1], nil
}

// wrapUpOutcome 是关闭 d1、d2 两个方向的收尾结论。
func wrapUpOutcome() PlanOutcome {
	return PlanOutcome{WrapUp: true, Reasoning: "目标已有答案", ClosedDirections: []explorationgraph.DirectionClosing{
		{DirectionID: "d1", Kind: explorationgraph.DirectionMoot, Reason: "目标已有答案"},
		{DirectionID: "d2", Kind: explorationgraph.DirectionAbandoned, Reason: "价值不够"},
	}}
}

// closeD2 是常规规划里关闭 d2 的结论。
func closeD2() PlanOutcome {
	return PlanOutcome{ClosedDirections: []explorationgraph.DirectionClosing{
		{DirectionID: "d2", Kind: explorationgraph.DirectionAbandoned, Reason: "价值不够，名下的探测都落空了"},
	}}
}

func closureOf(t *testing.T, store *explorationgraph.Store, id string) *explorationgraph.DirectionClosure {
	t.Helper()
	n, err := store.GetNode(context.Background(), id)
	require.NoError(t, err)
	return n.DirectionClosed
}

// 第一次审看就有异议：收尾什么都不落，异议标在被点名的条目上，下一轮规划看得见；结论作废，
// 下一轮立刻重新规划。
func TestClosingReview_FirstObjectionBlocksTheWrapUp(t *testing.T) {
	a, store := revisionAgent(t)
	reviewer := &scriptedReviewer{verdicts: []map[string]string{{"d2": "名下还没有动作，谈不上价值不够"}}}
	a.reviewer = reviewer
	converged := 0
	a.onIdle = convergesWith(store, &converged)

	require.NoError(t, a.applyOutcome(context.Background(), basisOf(t, store), mustSurface(t, a), wrapUpOutcome(), "planning"))

	assert.Equal(t, explorationgraph.StateOpen, stateIn(t, store, "d1"), "被挡下时什么都不落")
	assert.Equal(t, explorationgraph.StateOpen, stateIn(t, store, "d2"))
	assert.Zero(t, converged)
	assert.Nil(t, a.conclusion)
	require.Len(t, reviewer.reviews, 1)
	review := reviewer.reviews[0]
	assert.True(t, review.WrapUp)
	assert.Equal(t, &ClosingItem{ID: "root", Statement: "root", Reason: "目标已有答案"}, review.Task, "收尾本身也交审")
	assert.Equal(t, []ClosingItem{
		{ID: "d1", Statement: "d1", Kind: "moot", Reason: "目标已有答案"},
		{ID: "d2", Statement: "d2", Kind: "abandoned", Reason: "价值不够"},
	}, review.Directions)
	assert.Equal(t, map[string]Objection{"d2": {Reason: "名下还没有动作，谈不上价值不够"}}, a.reviews.objections())
}

// 都通过：关闭与收回同一次修订落定，什么都不剩即收敛；通过的关闭不带异议。
func TestClosingReview_ApprovedWrapUpLands(t *testing.T) {
	a, store := revisionAgent(t)
	a.reviewer = &scriptedReviewer{}
	converged := 0
	a.onIdle = convergesWith(store, &converged)

	require.NoError(t, a.applyOutcome(context.Background(), basisOf(t, store), mustSurface(t, a), wrapUpOutcome(), "planning"))

	assert.Equal(t, explorationgraph.StateAborted, stateIn(t, store, "d1"))
	assert.Equal(t, 1, converged)
	assert.Empty(t, closureOf(t, store, "d2").Objection)
}

// 规划者再次关闭被异议的条目，是它的回应：这一条带着上次的异议再交审一次，第一次通过了的
// 不再审。被说服即干净落定。
func TestClosingReview_PersuadedByTheResponse(t *testing.T) {
	a, store := revisionAgent(t)
	reviewer := &scriptedReviewer{verdicts: []map[string]string{{"d2": "名下还没有动作"}, {}}}
	a.reviewer = reviewer
	a.onIdle = func(Idle) {}
	ctx := context.Background()

	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), wrapUpOutcome(), "planning"))
	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), wrapUpOutcome(), "planning"))

	require.Len(t, reviewer.reviews, 2)
	assert.Equal(t, []ClosingItem{{ID: "d2", Statement: "d2", Kind: "abandoned", Reason: "价值不够", Objection: "名下还没有动作"}},
		reviewer.reviews[1].Directions, "只有回应交审，第一次通过的 d1 不再审")
	assert.True(t, reviewer.reviews[1].WrapUp)
	assert.Nil(t, reviewer.reviews[1].Task, "第一次通过的收尾本身不再审")
	assert.Empty(t, closureOf(t, store, "d2").Objection, "被说服：干净落定")
	assert.Empty(t, a.reviews.objections(), "落图之后结论结清")
}

// 看过回应仍不同意：回应的审看不挡落图，关闭带着最新的异议落定，交给人看。
func TestClosingReview_UnpersuadedClosingCarriesTheObjection(t *testing.T) {
	a, store := revisionAgent(t)
	reviewer := &scriptedReviewer{verdicts: []map[string]string{{"d2": "名下还没有动作"}, {"d2": "回应没有回答：名下仍一个动作都没有"}}}
	a.reviewer = reviewer
	converged := 0
	a.onIdle = convergesWith(store, &converged)
	ctx := context.Background()

	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), wrapUpOutcome(), "planning"))
	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), wrapUpOutcome(), "planning"))

	assert.Equal(t, 1, converged, "回应的审看不挡收尾")
	assert.Equal(t, "回应没有回答：名下仍一个动作都没有", closureOf(t, store, "d2").Objection)
	assert.Empty(t, closureOf(t, store, "d1").Objection, "没被异议过的条目不带异议")
}

// 同一次审看里既有第一次的异议（挡下收尾）又有回应（不挡）：回应的结论照样记下——下一次收尾时
// 它不再交审，带着结论落定。
func TestClosingReview_ResponseVerdictSurvivesABlockedWrapUp(t *testing.T) {
	a, store := revisionAgent(t)
	a.reviews.observe(basisOf(t, store))
	a.reviews.record("d2", verdict{objection: "名下还没有动作"})
	reviewer := &scriptedReviewer{verdicts: []map[string]string{{"d1": "目标没有答案", "d2": "仍不同意"}, {}}}
	a.reviewer = reviewer
	a.onIdle = func(Idle) {}
	ctx := context.Background()

	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), wrapUpOutcome(), "planning"))
	assert.Equal(t, explorationgraph.StateOpen, stateIn(t, store, "d2"), "d1 的第一次异议挡下了收尾")
	assert.Equal(t, map[string]Objection{"d1": {Reason: "目标没有答案"}, "d2": {Reason: "仍不同意", Answered: true}}, a.reviews.objections())

	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), wrapUpOutcome(), "planning"))
	require.Len(t, reviewer.reviews, 2)
	require.Len(t, reviewer.reviews[1].Directions, 1, "再次收尾时只有 d1 的回应交审")
	assert.Equal(t, "d1", reviewer.reviews[1].Directions[0].ID)
	assert.Equal(t, "仍不同意", closureOf(t, store, "d2").Objection)
}

// 规划者推进了被异议的方向（在它名下排了动作）：异议得到回应、撤掉，之后再关闭时从头审。
func TestClosingReview_AdvancingAnswersTheObjection(t *testing.T) {
	a, store := revisionAgent(t)
	reviewer := &scriptedReviewer{}
	a.reviewer = reviewer
	a.onIdle = func(Idle) {}
	a.reviews.observe(basisOf(t, store))
	a.reviews.record("d2", verdict{objection: "名下还没有动作"})
	ctx := context.Background()

	probe := planAction("p1", "沿 d2 做一次探测")
	probe.ObjectiveID = "d2"
	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), PlanOutcome{Actions: []explorationgraph.ActionDraft{probe}}, "planning"))
	assert.Empty(t, a.reviews.objections(), "推进即回应")
	assert.Empty(t, reviewer.reviews, "排动作不交审")

	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), wrapUpOutcome(), "planning"))
	require.Len(t, reviewer.reviews, 1)
	assert.Equal(t, "", reviewer.reviews[0].Directions[1].Objection, "推进过的条目再关闭时从头审")
}

// 常规规划里关闭被异议的条目也是回应：交审一次（不挡落图），结论随关闭落定；常规规划里没被
// 异议过的关闭不交审。
func TestClosingReview_ResponseInAPlainRound(t *testing.T) {
	a, store := revisionAgent(t)
	reviewer := &scriptedReviewer{verdicts: []map[string]string{{"d2": "仍不同意"}}}
	a.reviewer = reviewer
	ctx := context.Background()

	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), closeD2(), "planning"))
	assert.Empty(t, reviewer.reviews, "没被异议过的关闭不交审")
	assert.Empty(t, closureOf(t, store, "d2").Objection)

	a2, store2 := revisionAgent(t)
	a2.reviewer = reviewer
	a2.reviews.observe(basisOf(t, store2))
	a2.reviews.record("d2", verdict{objection: "名下还没有动作"})
	require.NoError(t, a2.applyOutcome(ctx, basisOf(t, store2), mustSurface(t, a2), closeD2(), "planning"))
	require.Len(t, reviewer.reviews, 1)
	assert.False(t, reviewer.reviews[0].WrapUp)
	assert.Equal(t, "仍不同意", closureOf(t, store2, "d2").Objection)
}

// 收尾本身被退回（图上什么都没开着，也照样交审）：收尾不落，异议标在任务目标上；规划者推进了任务
// （排了新动作）异议撤掉，之后再收尾时收尾本身从头审。
func TestClosingReview_WrapUpItselfCanBeObjected(t *testing.T) {
	a, store := revisionAgent(t)
	reviewer := &scriptedReviewer{verdicts: []map[string]string{{"root": "目标要的版本还没坐实，/version 还没探测"}, {}}}
	a.reviewer = reviewer
	converged := 0
	a.onIdle = convergesWith(store, &converged)
	ctx := context.Background()

	bare := PlanOutcome{WrapUp: true, Reasoning: "找到了产品名"}
	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), bare, "planning"))
	assert.Zero(t, converged, "收尾本身被退回：不落")
	require.Len(t, reviewer.reviews, 1)
	assert.Equal(t, "root", reviewer.reviews[0].Task.ID)
	assert.Equal(t, map[string]Objection{"root": {Reason: "目标要的版本还没坐实，/version 还没探测"}}, a.reviews.objections())

	probe := planAction("p1", "匿名 GET /version")
	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), PlanOutcome{Actions: []explorationgraph.ActionDraft{probe}}, "planning"))
	assert.Empty(t, a.reviews.objections(), "为任务排了新动作即回应了对收尾的异议")
}

// 收尾落定后收敛：结束说明是规划者的收尾理由；看过回应仍不同意收尾时，连同监察者的异议。
func TestClosingReview_ConvergenceNoteCarriesTheReasoning(t *testing.T) {
	a, store := revisionAgent(t)
	a.reviewer = &scriptedReviewer{verdicts: []map[string]string{{"root": "还有路"}, {"root": "回应没回答"}}}
	var notes, objections []string
	a.onIdle = func(r Idle) {
		notes = append(notes, r.Note)
		require.NotNil(t, r.WrapUpObjection)
		objections = append(objections, *r.WrapUpObjection)
	}
	ctx := context.Background()

	outcome := wrapUpOutcome()
	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), outcome, "planning"))
	require.NoError(t, a.applyOutcome(ctx, basisOf(t, store), mustSurface(t, a), outcome, "planning"))
	assert.Equal(t, []string{"目标已有答案"}, notes)
	assert.Equal(t, []string{"回应没回答"}, objections)
	root, ok, err := store.RootObjectiveOf(ctx, revisionTask)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "目标已有答案（监察者不同意收尾：回应没回答）", root.WrapUpNote)

	// 目标改写后直接报告无事可做，不得沿用前一版目标的复核结论。
	require.NoError(t, (&goalShiftingPlanner{store: store}).shiftGoal(ctx, revisionTask))
	var current Idle
	a.onIdle = func(r Idle) { current = r }
	basis := basisOf(t, store)
	require.NoError(t, a.handleNoActions(ctx, basis, "planning"))
	assert.Equal(t, Idle{Basis: basis}, current)
}

func TestReviewLedger_WrapUpObjection(t *testing.T) {
	var ledger reviewLedger
	ledger.observe(explorationgraph.GoalBasis{ObjectiveID: "root", Version: 1})
	assert.Nil(t, ledger.wrapUpObjection())
	ledger.record("root", verdict{objection: "等回应"})
	assert.Nil(t, ledger.wrapUpObjection())
	ledger.record("root", verdict{final: true})
	got := ledger.wrapUpObjection()
	require.NotNil(t, got)
	assert.Empty(t, *got)
}

// 目标被改写：结论针对的是旧目标下的关闭，清空。
func TestReviewLedger_ResetsOnGoalChange(t *testing.T) {
	var l reviewLedger
	l.observe(explorationgraph.GoalBasis{ObjectiveID: "root", Version: 1})
	l.record("d1", verdict{objection: "x"})
	l.observe(explorationgraph.GoalBasis{ObjectiveID: "root", Version: 1})
	assert.Len(t, l.objections(), 1)
	l.observe(explorationgraph.GoalBasis{ObjectiveID: "root", Version: 2})
	assert.Empty(t, l.objections())
}

// 复核出错就是这一轮规划失败：什么都不落，由失败处置冷却后重来。
func TestWrapUp_ReviewErrorIsAPlanningFailure(t *testing.T) {
	a, store := revisionAgent(t)
	a.reviewer = &scriptedReviewer{err: errors.New("复核调用失败")}
	a.logger = zerolog.Nop()

	err := a.applyOutcome(context.Background(), basisOf(t, store), mustSurface(t, a), wrapUpOutcome(), "planning")
	require.Error(t, err)
	assert.Equal(t, explorationgraph.StateOpen, stateIn(t, store, "d1"))
}
