package planner

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// 规划提案转成动作草稿：优先级与复杂度只进节点层，所属方向与因果引用随草稿交给落图（分别
// 落成 generates 边与 triggers 边），内容只留动作本身——类型、指令与规划理由。
func TestConvertProposals_ContentHoldsOnlyTheAction(t *testing.T) {
	ctx := context.Background()
	store := explorationgraph.NewMemoryStore()
	resultID := "11111111-2222-4333-8444-555555555555"
	_, err := store.CreateNode(ctx, explorationgraph.Node{ID: resultID, TaskID: "t1", Kind: core.KindResult,
		Content: []byte(`{"statement":"r"}`)})
	require.NoError(t, err)

	e := NewEngine(nil, zerolog.Nop())
	drafts := e.convertProposals(ctx, store, "t1", []ActionProposal{
		{
			Instruction: "复测 /search", Complexity: "complex", Urgent: true,
			Reasoning: "反射点已坐实", TriggeredBy: []string{resultID, "phantom"},
		},
		{Instruction: "另一步", Complexity: "simple", Reasoning: "铺开"},
	}, []string{"d-one"})

	require.Len(t, drafts, 2)
	d := drafts[0]
	assert.Empty(t, d.Node.Priority, "规划者排出的动作不带优先级")
	assert.True(t, d.Node.Urgent, "加急落在动作上")
	assert.False(t, drafts[1].Node.Urgent)
	assert.Equal(t, "d-one", d.ObjectiveID, "所属方向随草稿交给落图")
	assert.Empty(t, drafts[1].ObjectiveID, "没解析出所属方向的挂在任务目标下")
	require.NotNil(t, d.Node.Complexity)
	assert.Equal(t, explorationgraph.ComplexityComplex, *d.Node.Complexity)
	assert.Equal(t, []string{resultID}, d.TriggeredBy, "幻影引用剔除")

	var content map[string]any
	require.NoError(t, json.Unmarshal(d.Node.Content, &content))
	assert.Equal(t, map[string]any{"instruction": "复测 /search", "reasoning": "反射点已坐实"}, content)
}

// 时间线叙述：有动作时列动作；新立的方向一行、关闭的方向与线索每条一行；留待的不写（图上
// 没有变化）；只有处置、没有动作时不再写「派发 0 个动作」；什么都没有就是等待；单线路线带着
// 规划者的说明；收尾不说成任务收敛（在途工作落定后才收敛）。
func TestPlanningNarrative(t *testing.T) {
	base := "继续执行，本轮派发 1 个动作：\n1. 深挖参数甲"
	if got := planningNarrative(PlanningResponse{ShouldContinue: true, Actions: []ActionProposal{{Instruction: "深挖参数甲"}}}, directionPlan{}, factCorrections{}); got != base {
		t.Fatalf("只有动作时得:\n%s", got)
	}
	if got := planningNarrative(PlanningResponse{ShouldContinue: true, Actions: []ActionProposal{{Instruction: "先续会话", Urgent: true}}}, directionPlan{}, factCorrections{}); got != "继续执行，本轮派发 1 个动作：\n1. 先续会话（加急）" {
		t.Fatalf("加急的动作在叙述里标出来，得:\n%s", got)
	}
	if got := planningNarrative(PlanningResponse{ShouldContinue: true}, directionPlan{}, factCorrections{}); got != "等待在途工作落定，本轮不派发新动作。" {
		t.Fatalf("没有动作也没有处置就是等待，得:\n%s", got)
	}
	if got := planningNarrative(PlanningResponse{ShouldContinue: true, Leads: []LeadDecisionProposal{{ID: "L1", Decision: "leave"}},
		Directions: []DirectionDecisionProposal{{ID: "D1", Decision: "leave"}}}, directionPlan{}, factCorrections{}); got != "等待在途工作落定，本轮不派发新动作。" {
		t.Fatalf("只留待与没有处置是同一局面，得:\n%s", got)
	}

	leads := []LeadDecisionProposal{
		{ID: "L3", Decision: "close", Kind: "out_of_scope", Reason: "范围外"},
		{ID: "L4", Decision: "close", Kind: "blocked", Reason: "需要管理员凭据"},
	}
	directions := []DirectionDecisionProposal{{ID: "D2", Decision: "close", Kind: "exhausted", Reason: "能做的都做了"}}
	rest := "关闭的方向（已走到头）：能做的都做了\n关闭的线索（超出任务目标）：范围外\n关闭的线索（受阻）：需要管理员凭据"
	if got := planningNarrative(PlanningResponse{ShouldContinue: true, Actions: []ActionProposal{{Instruction: "深挖参数甲"}}, Leads: leads, Directions: directions}, directionPlan{}, factCorrections{}); got != base+"\n"+rest {
		t.Fatalf("有动作与处置时得:\n%s\n期望:\n%s", got, base+"\n"+rest)
	}
	if got := planningNarrative(PlanningResponse{ShouldContinue: true, Leads: leads, Directions: directions}, directionPlan{}, factCorrections{}); got != rest {
		t.Fatalf("只有处置时不写派发 0 个动作，得:\n%s", got)
	}
	founded := directionPlan{objectives: []explorationgraph.ObjectiveDraft{
		newDirectionDraft("t1", "打访问控制", "", nil), newDirectionDraft("t1", "换一个入口", "", nil),
	}}
	want := "新立的方向：打访问控制；换一个入口\n" + rest
	if got := planningNarrative(PlanningResponse{ShouldContinue: true, Leads: leads, Directions: directions,
		NewDirections: []DirectionProposal{{Description: "与既有方向重复、被拦下的"}}}, founded, factCorrections{}); got != want {
		t.Fatalf("新立的方向取交代核对后成立的那几条，得:\n%s", got)
	}
	single := "继续执行，本轮派发 2 个动作：\n1. 甲\n2. 乙\n本轮只有一条路线在走：开局先摸清对象面"
	if got := planningNarrative(PlanningResponse{ShouldContinue: true, Actions: []ActionProposal{{Instruction: "甲"}, {Instruction: "乙"}},
		SingleLineReason: " 开局先摸清对象面 "}, directionPlan{singleLine: true}, factCorrections{}); got != single {
		t.Fatalf("单线路线带着说明，得:\n%s", got)
	}
	if got := planningNarrative(PlanningResponse{ShouldContinue: true, Actions: []ActionProposal{{Instruction: "甲"}, {Instruction: "乙"}}}, directionPlan{singleLine: true}, factCorrections{}); got != "继续执行，本轮派发 2 个动作：\n1. 甲\n2. 乙\n本轮只有一条路线在走，规划者没有说明为什么不留另一条路。" {
		t.Fatalf("追问后仍没有说明时如实写出来，得:\n%s", got)
	}
	if got := planningNarrative(PlanningResponse{}, directionPlan{}, factCorrections{}); got != "提议收尾：不再派发新动作，开着的线索与方向逐条关闭；经复核后落定，在途工作落定后任务收敛。" {
		t.Fatalf("收尾时得:\n%s", got)
	}
}
