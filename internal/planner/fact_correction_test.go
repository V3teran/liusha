package planner

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strings"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

var factBase = time.Unix(1700000000, 0)

// seeded 造一个带根目标的内存图，再写入给定节点。
func seeded(t *testing.T, nodes ...explorationgraph.Node) (*explorationgraph.Store, context.Context) {
	t.Helper()
	store := explorationgraph.NewMemoryStore()
	ctx := context.Background()
	all := append([]explorationgraph.Node{revisionNode("root", core.KindObjective, explorationgraph.SourceUser, openState(), 0)}, nodes...)
	for _, n := range all {
		_, err := store.CreateNode(ctx, n)
		require.NoError(t, err)
	}
	return store, ctx
}

// seededFact 造一条事实观察：创建时间在 base 之后 offset，带类别与陈述。
func seededFact(id, category, statement string, offset time.Duration) explorationgraph.Node {
	content, _ := json.Marshal(map[string]string{"category": category, "statement": statement})
	return explorationgraph.Node{
		ID: id, TaskID: revisionTask, Kind: core.KindObservation, Content: content,
		SourceType: explorationgraph.SourceExecutor, CreatedAt: factBase.Add(offset),
	}
}

// leadFact 造一条开着线索的事实观察。
func leadFact(id, category, statement string, offset time.Duration) explorationgraph.Node {
	n := seededFact(id, category, statement, offset)
	n.Lead = &explorationgraph.LeadSpec{Next: "顺着它再走一步", Question: "结论是什么", Potential: "一条可坐实的主张"}
	return n
}

func factIDs(nodes []explorationgraph.Node) []string {
	var ids []string
	for _, n := range nodes {
		ids = append(ids, n.ID)
	}
	return ids
}

// 摘要里列出的事实带短号：按类别分组、组内近者在前，短号顺着这个顺序从 F1 连续编下去；同一
// 陈述只列最新的一条，对象清单类里挤掉的不占短号。
func TestIndexFacts_ListedWithContiguousHandles(t *testing.T) {
	all := []explorationgraph.Node{
		seededFact("e-old", "entity", "目标为 nginx", 1*time.Second),
		seededFact("a-old", "access", "登录接口 /login", 2*time.Second),
		seededFact("e-new", "entity", "存在 /admin 页面", 3*time.Second),
		seededFact("b", "behavior", "搜索参数原样回显", 4*time.Second),
		seededFact("a-dup", "access", "登录接口 /login", 5*time.Second), // 同一陈述的又一次报告
		seededFact("a-new", "access", "表单认证带 CSRF 令牌", 6*time.Second),
		seededFact("weird", "made-up", "归不了类别的事实", 200*time.Second),
		seededFact("blank", "entity", "", 8*time.Second),
	}
	// 对象清单类（有什么 / 其他，归不了类别的也记入其他）合计只留最新的 inventoryRenderLimit 条：
	// 这里有两条实体、一条归不了类别的与 58 条杂记，共 61 条——最早的 e-old 被挤出名额、折叠。
	notes := inventoryRenderLimit - 2
	for i := 0; i < notes; i++ {
		all = append(all, seededFact(fmt.Sprintf("n%d", i), "note", fmt.Sprintf("杂记 %d", i), time.Duration(100+i)*time.Second))
	}
	listed, folded := indexFacts(all)
	ids := factIDs(listed)
	require.Len(t, ids, inventoryRenderLimit+3, "名额内的 60 条，加上不占名额的三条（怎么进入两条、怎么反应一条）")
	assert.Equal(t, 1, folded, "只有最早的那条实体被挤出名额")
	assert.Equal(t, []string{"e-new", "a-new", "a-dup", "b", "weird", fmt.Sprintf("n%d", notes-1)}, ids[:6],
		"有什么 → 怎么进入（近者在前，同文只列最新）→ 怎么反应 → 其他（归不了类别的记入其他，组内近者在前）")
	assert.Equal(t, "n0", ids[len(ids)-1], "其他这一组以最早的杂记收尾")

	ctx := &PlanningContext{Facts: listed, FactsFolded: folded}
	section := buildFactsSection(ctx)
	assert.Contains(t, section, "- （另有 1 条较早的对象类事实未逐条列出")
	assert.Contains(t, section, "### 有什么（对象与属性）\n- [F1] 存在 /admin 页面\n")
	assert.Contains(t, section, "### 怎么进入（入口、认证与凭据）\n- [F2] 表单认证带 CSRF 令牌\n- [F3] 登录接口 /login\n",
		"组内近者在前，同文只列最新的一条")
	assert.Contains(t, section, "### 怎么反应（处理机制与限制）\n- [F4] 搜索参数原样回显\n")
	assert.Contains(t, section, "### 其他\n- [F5] 归不了类别的事实\n")
	assert.Contains(t, section, "- [F6] 杂记 57\n", "组内近者在前")
	assert.Contains(t, section, fmt.Sprintf("- [F%d] 杂记 0\n", len(ids)), "短号顺着列出的顺序连续编到最后一条")
	assert.NotContains(t, section, "怎么连接", "没有该类别的事实就不出现该类别标题")
	assert.NotContains(t, section, "目标为 nginx", "被挤出名额的不逐条列")
}

// 执行者报告「与前提不符」的事实行上标出那条前提；没有报告的照常。
func TestBuildFactsSection_MarksTheOverturnedPremise(t *testing.T) {
	overturned := seededFact("o", "access", "带原会话请求管理接口返回 401", time.Second)
	overturned.Content, _ = json.Marshal(map[string]string{
		"category": "access", "statement": "带原会话请求管理接口返回 401", "premise_overturned": "管理员会话可以一直用",
	})
	ctx := &PlanningContext{Facts: []explorationgraph.Node{seededFact("p", "entity", "目标为 nginx", 0), overturned}}
	section := buildFactsSection(ctx)
	assert.Contains(t, section, "- [F1] 目标为 nginx\n")
	assert.Contains(t, section, "- [F2] 带原会话请求管理接口返回 401（执行者报告：与前提「管理员会话可以一直用」不符）\n")

	assert.Empty(t, buildFactsSection(&PlanningContext{}), "没有事实也没有折叠就不出这一段")
}

// 已被更正的事实另列一段：旧陈述、更正它的事实与理由；尾部逐条渲染，更早的折叠。
func TestBuildCorrectedFactsSection(t *testing.T) {
	assert.Empty(t, buildCorrectedFactsSection(nil), "没有被更正的事实就不出这一段")
	facts := make([]CorrectedFact, 0, closedLeadFoldLimit+2)
	for i := 0; i < closedLeadFoldLimit+2; i++ {
		facts = append(facts, CorrectedFact{Statement: "旧陈述", By: "更正者", Reason: "理由"})
	}
	section := buildCorrectedFactsSection(facts)
	assert.Contains(t, section, "## 已被更正的事实（旧陈述不再成立，不要再作依据）\n- （更早的 2 条已被更正的事实已折叠）\n")
	assert.Contains(t, section, "- 旧陈述（已被更正：更正者；理由：理由）\n")
	section = buildCorrectedFactsSection([]CorrectedFact{{Statement: "旧", By: "新", Reason: "  "}})
	assert.Contains(t, section, "- 旧（已被更正：新）\n", "没有理由就不写理由")
}

// 被更正的事实退出规划的基底、带着更正者另列；更正者是事实或已坐实的结果都认得出陈述。
func TestGatherContext_CorrectedFactsLeaveTheBase(t *testing.T) {
	byFact := seededFact("fresh", "access", "admin 已被禁用", 2*time.Second)
	byResult := revisionNode("r1", core.KindResult, explorationgraph.SourceEvaluator, nil, 3*time.Second)
	byResult.Content = []byte(`{"statement":"管理入口需要二次验证"}`)
	stale := seededFact("stale", "access", "admin 可以登录", time.Second)
	stale.FactCorrected = &explorationgraph.FactCorrection{ByObservationID: "fresh", Reason: "账户已被禁用", At: time.Now()}
	older := seededFact("older", "access", "登录入口开着", 0)
	older.FactCorrected = &explorationgraph.FactCorrection{ByObservationID: "r1", Reason: "需要二次验证", At: time.Now()}
	store, ctx := seeded(t, stale, byFact, byResult, older)

	planCtx, err := (&Engine{}).gatherContext(ctx, store, revisionTask)
	require.NoError(t, err)
	assert.Equal(t, []string{"fresh"}, factIDs(planCtx.Facts), "只剩仍作依据的事实")
	assert.Equal(t, []CorrectedFact{
		{Statement: "登录入口开着", By: "管理入口需要二次验证", Reason: "需要二次验证"},
		{Statement: "admin 可以登录", By: "admin 已被禁用", Reason: "账户已被禁用"},
	}, planCtx.CorrectedFacts, "按创建序列出，更正者的陈述跟着")

	prompt := (&Engine{}).buildPlanningPrompt(planCtx)
	assert.Contains(t, prompt, "## 已被更正的事实")
	assert.Contains(t, prompt, "- admin 可以登录（已被更正：admin 已被禁用；理由：账户已被禁用）")
	assert.NotContains(t, prompt, "admin 可以登录\n", "被更正的不再当事实列出")
}

// correctionFixture 造一张图——旧事实「admin 可以登录」（F1）上开着一条线索（L1），「admin 已被
// 禁用」（F2）是更晚的事实，另有一条线索（F3 / L2）与一条更晚的结果 r1——读出规划上下文，并解析
// 模型给的更正 proposals。摘要里的事实按类别分组：怎么进入（F1）→ 怎么反应（F2）→ 其他（F3）。
func correctionFixture(t *testing.T, proposals []FactCorrectionProposal) (*explorationgraph.Store, *PlanningContext, factCorrections) {
	t.Helper()
	result := revisionNode("r1", core.KindResult, explorationgraph.SourceEvaluator, nil, 6*time.Second)
	result.Content = []byte(`{"statement":"管理入口需要二次验证"}`)
	store, ctx := seeded(t,
		leadFact("lead-stale", "access", "admin 可以登录", time.Second),
		leadFact("lead-other", "note", "另一条线索", 2*time.Second),
		seededFact("fresh", "behavior", "admin 已被禁用", 5*time.Second),
		result,
	)
	planCtx, err := (&Engine{}).gatherContext(ctx, store, revisionTask)
	require.NoError(t, err)
	require.Equal(t, []string{"lead-stale", "lead-other"}, openLeadIDs(t, store, ctx), "L1 是旧事实上的线索，L2 是另一条")
	require.Equal(t, []string{"lead-stale", "fresh", "lead-other"}, factIDs(planCtx.Facts))
	corrections := followUpEngine().resolveCorrections(ctx, store, revisionTask, planCtx, &PlanningResponse{Corrections: proposals})
	planCtx.corrections = corrections
	return store, planCtx, corrections
}

// 更正里的引用解析到图上：事实短号、节点编号（已坐实的结果按编号引用）都认，短号不分大小写；
// 不成立的逐条剔除，成立的留着，并记下它将落到的事实。
func TestResolveCorrections_ResolvesHandlesAndDropsTheInvalid(t *testing.T) {
	_, _, corrections := correctionFixture(t, []FactCorrectionProposal{
		{Fact: "f1", By: " F2 ", Reason: " 账户已被禁用 "},
		{Fact: "F1", By: " r1 ", Reason: "同一条事实换一个更正者"},
		{Fact: "F9", By: "F2", Reason: "短号越界"},
		{Fact: "F2", By: "F1", Reason: "更正者更早"},
		{Fact: "F1", By: "不存在的节点", Reason: "更正者不存在"},
		{Fact: "F1", By: "F2", Reason: "   "},
	})
	// 同一条事实一批只更正一次：第一条成立，第二条（换了更正者）按已在本批被更正剔除
	require.Len(t, corrections.resolved, 1)
	assert.Equal(t, []string{"lead-stale"}, factIDs(corrections.resolved[0].Facts))
	assert.Equal(t, "fresh", corrections.resolved[0].By.ID)
	assert.Equal(t, []explorationgraph.FactCorrectionDraft{{FactID: "lead-stale", ByObservationID: "fresh", Reason: "账户已被禁用"}}, corrections.drafts,
		"落图的是解析到图上、去过首尾空白的草案")
	assert.True(t, corrections.closes("lead-stale"))
	assert.False(t, corrections.closes("lead-other"))
	assert.False(t, corrections.empty())

	// 更正者可以是已坐实的结果
	_, _, byResult := correctionFixture(t, []FactCorrectionProposal{{Fact: "F1", By: "r1", Reason: "需要二次验证"}})
	require.Len(t, byResult.resolved, 1)
	assert.Equal(t, "r1", byResult.resolved[0].By.ID)
	assert.True(t, byResult.closes("lead-stale"))

	_, _, none := correctionFixture(t, []FactCorrectionProposal{{Fact: "F9", By: "F2", Reason: "全都不成立"}})
	assert.True(t, none.empty(), "没有成立的更正即空")
}

// 依据的事实本轮被更正的线索随更正关闭，不必再交代：没提到不是缺口；再认领或处置它是重复交代；
// 其余线索照常要求交代。
func TestAccountLeads_CorrectedLeadNeedsNoAccounting(t *testing.T) {
	_, planCtx, _ := correctionFixture(t, []FactCorrectionProposal{{Fact: "F1", By: "F2", Reason: "账户已被禁用"}})

	plan := accountLeads(planCtx, &PlanningResponse{})
	require.Len(t, plan.problems, 1, "只有另一条线索要交代")
	assert.Equal(t, planningProblem{"L2", "还没有交代"}, plan.problems[0])
	assert.Empty(t, plan.closings)

	plan = accountLeads(planCtx, &PlanningResponse{Actions: []ActionProposal{{Instruction: "顺着旧线索走", Pursues: []string{"L1"}}}})
	assert.Equal(t, []planningProblem{
		{"L1", "依据的事实本轮已被更正，线索随之关闭：去掉对它的认领与处置"},
		{"L2", "还没有交代"},
	}, plan.problems)
	assert.Empty(t, plan.claims, "被更正的线索不落认领")

	for _, decision := range []LeadDecisionProposal{
		{ID: "L1", Decision: "close", Kind: "out_of_scope", Reason: "多余的关闭"},
		{ID: "L1", Decision: "leave"},
	} {
		plan = accountLeads(planCtx, &PlanningResponse{Leads: []LeadDecisionProposal{
			decision,
			{ID: "L2", Decision: "leave"},
		}})
		require.Len(t, plan.problems, 1, "%+v", decision)
		assert.Equal(t, planningProblem{"L1", "依据的事实本轮已被更正，线索随之关闭：去掉对它的认领与处置"}, plan.problems[0])
		assert.Empty(t, plan.closings)
		assert.Equal(t, 1, plan.left)
	}
}

// 只更正事实、不排动作的一轮也是图面的变化：图上没有别的角色在推进时不算空转——更正落图，下一轮
// 按新图面重新规划；收尾时随更正关闭的线索不必再关闭。
func TestAccountRound_CorrectionAloneIsAGraphChange(t *testing.T) {
	_, planCtx, _ := correctionFixture(t, []FactCorrectionProposal{{Fact: "F1", By: "F2", Reason: "账户已被禁用"}})

	_, _, problems := accountRound(revisionTask, planCtx, &PlanningResponse{ShouldContinue: true,
		Leads: []LeadDecisionProposal{{ID: "L2", Decision: "leave"}}})
	assert.Empty(t, problems, "更正是会改变图面的写入：留下另一条线索不算空转")

	_, _, problems = accountRound(revisionTask, planCtx, &PlanningResponse{ShouldContinue: false,
		Leads: []LeadDecisionProposal{{ID: "L2", Decision: "close", Kind: "moot", Reason: "目标已有答案"}}})
	assert.Empty(t, problems, "收尾时随更正关闭的线索不必再关闭")
}

// 时间线叙述写出成立的更正；只有更正的一轮不写成「等待」。
func TestPlanningNarrative_StatesTheCorrections(t *testing.T) {
	_, _, corrections := correctionFixture(t, []FactCorrectionProposal{{Fact: "F1", By: "F2", Reason: "账户已被禁用"}})
	got := planningNarrative(PlanningResponse{ShouldContinue: true}, directionPlan{}, corrections)
	assert.Equal(t, "更正的事实「admin 可以登录」不再成立（依据：admin 已被禁用）", got)
	got = planningNarrative(PlanningResponse{}, directionPlan{}, corrections)
	assert.True(t, strings.HasPrefix(got, "提议收尾："), got)
	assert.Contains(t, got, "更正的事实「admin 可以登录」不再成立（依据：admin 已被禁用）")
	got = planningNarrative(PlanningResponse{ShouldContinue: true}, directionPlan{}, factCorrections{})
	assert.Equal(t, "等待在途工作落定，本轮不派发新动作。", got)
}

// 更正随常规规划落图：批注落在事实上、它上面的线索关闭；这一轮算图面的变化，不走收敛判定。
func TestApplyOutcome_CorrectionIsAGraphChange(t *testing.T) {
	store, _, corrections := correctionFixture(t, []FactCorrectionProposal{{Fact: "F1", By: "F2", Reason: "账户已被禁用"}})
	converged := 0
	a := &Agent{taskID: revisionTask, graph: store, eventBus: &fakeEventBus{}, logger: zerolog.Nop(),
		onIdle: convergesWith(store, &converged)}

	require.NoError(t, a.applyOutcome(context.Background(), basisOf(t, store), mustSurface(t, a), PlanOutcome{
		Corrections: corrections.drafts,
	}, "planning"))

	stale, err := store.GetNode(context.Background(), "lead-stale")
	require.NoError(t, err)
	require.NotNil(t, stale.FactCorrected, "更正批注落在事实上")
	assert.Equal(t, "账户已被禁用", stale.FactCorrected.Reason)
	assert.Equal(t, []string{"lead-other"}, openLeadIDs(t, store, context.Background()), "线索随更正关闭")
	assert.Nil(t, a.conclusion, "图面有变化，等待结论不作数")
	assert.Equal(t, 0, converged, "不因这一轮没有新动作就走收敛判定")
}
