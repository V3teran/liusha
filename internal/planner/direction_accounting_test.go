package planner

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

const accountingTask = "task-accounting"

func liveDirection(id, description string) explorationgraph.Direction {
	open := explorationgraph.StateOpen
	return explorationgraph.Direction{Node: explorationgraph.Node{ID: id, TaskID: accountingTask, Kind: core.KindObjective,
		State: &open, SourceType: explorationgraph.SourcePlanner, Content: []byte(`{"description":"` + description + `"}`)}}
}

func closedDirection(id, description string, kind explorationgraph.DirectionClosureKind, reason string) explorationgraph.Direction {
	d := liveDirection(id, description)
	state := kind.State()
	d.State, d.Closure = &state, &explorationgraph.DirectionClosure{Kind: kind, Reason: reason}
	return d
}

// directionAccountingContext 建一份规划上下文：两个进行中的方向、一个已关闭的方向，任务目标
// 是「摸清目标」。
func directionAccountingContext() *PlanningContext {
	return &PlanningContext{
		Objective:        "摸清目标",
		RootID:           "root",
		Directions:       []explorationgraph.Direction{liveDirection("d1", "打访问控制"), liveDirection("d2", "打命令注入")},
		ClosedDirections: []explorationgraph.Direction{closedDirection("d9", "打文件包含", explorationgraph.DirectionExhausted, "能做的都做了")},
		Results:          []explorationgraph.Node{{ID: "r1", Kind: core.KindResult}},
	}
}

// 每个进行中的方向恰交代一次：被本轮动作的 direction 引用（推进），或在 directions 里有一条
// 成立的处置。全部成立时没有问题，结果直接可落图。
func TestAccountDirections_EveryDirectionAccountedOnce(t *testing.T) {
	plan := accountDirections(accountingTask, directionAccountingContext(), &PlanningResponse{
		Actions: []ActionProposal{
			{Instruction: "越权读订单", Direction: "D1"},
			{Instruction: "越权改资料", Direction: " d1 "},
			{Instruction: "摸对象面"},
		},
		Directions: []DirectionDecisionProposal{{ID: "D2", Decision: "close", Kind: "reached", Reason: "命令注入已坐实", Results: []string{"r1", "ghost"}}},
	})

	assert.Empty(t, plan.describe())
	assert.Equal(t, []string{"d1", "d1", ""}, plan.owners, "一个方向可以挂多个动作；没声明的挂在任务目标下")
	assert.Equal(t, []explorationgraph.DirectionClosing{{DirectionID: "d2", Kind: explorationgraph.DirectionReached, Reason: "命令注入已坐实", Results: []string{"r1"}}},
		plan.closings, "达成带着它引用的已坐实结果，不存在的引用剔除")
	assert.Zero(t, plan.left)
	assert.False(t, plan.singleLine)
}

// 留待只计数、不产生任何落图的内容；模型写的短号、类别与处置不分大小写、忽略首尾空白。
func TestAccountDirections_LeaveOnlyCounts(t *testing.T) {
	plan := accountDirections(accountingTask, directionAccountingContext(), &PlanningResponse{Directions: []DirectionDecisionProposal{
		{ID: "D1", Decision: " LEAVE "},
		{ID: " d2 ", Decision: "leave"},
	}})
	assert.Empty(t, plan.describe())
	assert.Equal(t, 2, plan.left)
	assert.Empty(t, plan.closings)
	assert.Empty(t, plan.objectives)

	plan = accountDirections(accountingTask, directionAccountingContext(), &PlanningResponse{Directions: []DirectionDecisionProposal{
		{ID: " D1 ", Decision: " Close ", Kind: " Abandoned ", Reason: " 超出任务目标 "},
		{ID: "D2", Decision: "leave"},
	}})
	require.Len(t, plan.closings, 1)
	assert.Equal(t, explorationgraph.DirectionAbandoned, plan.closings[0].Kind)
	assert.Equal(t, "超出任务目标", plan.closings[0].Reason)
}

// 输出里一条都没提到的方向按输入里的短号报；提到了但交代不成立的只报那一条。
func TestAccountDirections_ReportsDirectionsNobodyMentioned(t *testing.T) {
	plan := accountDirections(accountingTask, directionAccountingContext(), &PlanningResponse{})
	assert.Equal(t, []string{"D1：还没有交代", "D2：还没有交代"}, plan.describe())

	plan = accountDirections(accountingTask, directionAccountingContext(), &PlanningResponse{Directions: []DirectionDecisionProposal{
		{ID: "D1", Decision: "close", Kind: "made_up", Reason: "x"},
		{ID: "D2", Decision: "leave"},
	}})
	assert.Equal(t, []string{"D1：close 的 kind 不在契约列出的类别里"}, plan.describe())
}

// 交代不成立的原样列出，成立的部分不受影响：不是进行中的方向的编号、类别不对、没写理由、
// decision 不在契约里、被本轮动作推进的同时又关闭、重复处置。
func TestAccountDirections_ReportsInvalidDispositions(t *testing.T) {
	plan := accountDirections(accountingTask, directionAccountingContext(), &PlanningResponse{
		Actions: []ActionProposal{{Instruction: "越权读订单", Direction: "D1"}},
		Directions: []DirectionDecisionProposal{
			{ID: "D1", Decision: "close", Kind: "exhausted", Reason: "既推进又关闭"},
			{ID: "D2", Decision: "close", Kind: "parked", Reason: "x"},
			{ID: "D2", Decision: "close", Kind: "reached", Reason: "  "},
			{ID: "D2", Decision: "close", Kind: "reached", Reason: "没有引用结果"},
			{ID: "D2", Decision: "park"},
			{ID: "D2", Decision: "leave"},
			{ID: "D2", Decision: "leave"},
			{ID: "D9", Decision: "leave"},
			{ID: "L1", Decision: "leave"},
		},
	})
	assert.Equal(t, []string{
		"D1：既被本轮动作推进又被关闭：去掉其一",
		"D2：close 的 kind 不在契约列出的类别里",
		"D2：close 缺少 reason",
		"D2：reached 要在 results 里引用「已坐实的结果」里的ID：说不出哪个结果回答了它，就不是达成",
		"D2：decision 只能是 close 或 leave",
		"D2：被重复交代：一个方向本轮只处置一次",
		"D9：不是「进行中的方向」里的编号",
		"L1：不是「进行中的方向」里的编号",
	}, plan.describe())
	assert.Equal(t, []string{"d1"}, plan.owners, "成立的那次推进保留")
	assert.Equal(t, 1, plan.left, "重复的留待不重复计数")
	assert.Empty(t, plan.closings)
}

// 新方向按描述字面去重（与进行中的、已关闭的方向和任务目标重复的都不登记），编号接着进行中
// 的方向往下编，同一份输出里的动作就能引用它；引用没登记的新方向按引用不成立处理。
func TestAccountDirections_NewDirectionsContinueTheNumbering(t *testing.T) {
	resp := &PlanningResponse{
		NewDirections: []DirectionProposal{
			{Description: " 打文件上传 ", Reasoning: "上传点没碰过", TriggeredBy: []string{"r1"}},
			{Description: "打访问控制"}, // 与进行中的方向重复
			{Description: "打文件包含"}, // 与已关闭的方向重复
			{Description: "摸清目标"},  // 与任务目标重复
			{Description: "  "},
			{Description: "打文件上传"}, // 本批内重复
			{Description: "换一个入口", Reasoning: "结果打开了新的面"},
		},
		Directions: []DirectionDecisionProposal{{ID: "D1", Decision: "leave"}, {ID: "D2", Decision: "leave"}},
		Actions: []ActionProposal{
			{Instruction: "传 webshell", Direction: "D3"},
			{Instruction: "测另一入口", Direction: "D9"},
			{Instruction: "引用被去重的新方向", Direction: "D4"},
			{Instruction: "引用没登记的新方向", Direction: "D5"},
			{Instruction: "写的不是编号", Direction: "打文件上传"},
		},
	}
	plan := accountDirections(accountingTask, directionAccountingContext(), resp)

	assert.Equal(t, []string{
		"D4：不是「进行中的方向」里的编号，也不是 new_directions 里接着编的新方向（描述为空或与既有方向重复的新方向不算）",
		"D5：不是「进行中的方向」里的编号，也不是 new_directions 里接着编的新方向（描述为空或与既有方向重复的新方向不算）",
		"打文件上传：不是「进行中的方向」里的编号，也不是 new_directions 里接着编的新方向（描述为空或与既有方向重复的新方向不算）",
	}, plan.describe())
	require.Len(t, plan.objectives, 2, "只登记两条：打文件上传、换一个入口")
	upload, entry := plan.objectives[0], plan.objectives[1]
	assert.Equal(t, []string{upload.Node.ID, entry.Node.ID, "", "", ""}, plan.owners,
		"编号按模型自己写的数组位置：D3 是第一条成立的新方向，D9 是第二条（中间被去重的不占号）")

	assert.Equal(t, explorationgraph.StateOpen, *upload.Node.State)
	assert.Equal(t, explorationgraph.SourcePlanner, upload.Node.SourceType)
	assert.Equal(t, core.KindObjective, upload.Node.Kind)
	assert.Equal(t, accountingTask, upload.Node.TaskID)
	assert.Equal(t, "打文件上传", upload.Node.Goal())
	assert.Equal(t, []string{"r1"}, upload.TriggeredBy, "催生它的结果随方向落图")
	var content map[string]string
	require.NoError(t, json.Unmarshal(upload.Node.Content, &content), "新方向的内容是 JSON")
	assert.Equal(t, map[string]string{"description": "打文件上传", "reasoning": "上传点没碰过"}, content)
}

// 在走的路线按动作算：新排的动作不少于一个、在办加新排不少于两个却都落在同一条路线上时，
// 要有一句说明；分属两条路线、或合计不到两个动作时不要求。
func TestAccountDirections_SingleLineNeedsAReason(t *testing.T) {
	planCtx := directionAccountingContext()
	twoUnderRoot := func(reason string) *PlanningResponse {
		return &PlanningResponse{Actions: []ActionProposal{{Instruction: "甲"}, {Instruction: "乙"}}, SingleLineReason: reason}
	}

	plan := accountDirections(accountingTask, planCtx, twoUnderRoot(""))
	require.Len(t, plan.problems, 3)
	assert.Equal(t, "single_line_reason：本轮在办与新排的动作都在同一条路线上：写明为什么不留另一条路", plan.problems[2].handle+"："+plan.problems[2].message)
	assert.True(t, plan.singleLine)
	assert.Empty(t, plan.reason)

	plan = accountDirections(accountingTask, planCtx, twoUnderRoot(" 开局先摸清对象面 "))
	assert.Equal(t, []string{"D1：还没有交代", "D2：还没有交代"}, plan.describe(), "写了说明就只剩方向没交代")
	assert.True(t, plan.singleLine)
	assert.Equal(t, "开局先摸清对象面", plan.reason)

	plan = accountDirections(accountingTask, planCtx, &PlanningResponse{Actions: []ActionProposal{
		{Instruction: "甲", Direction: "D1"}, {Instruction: "乙"},
	}, Directions: []DirectionDecisionProposal{{ID: "D2", Decision: "leave"}}})
	assert.False(t, plan.singleLine, "D1 与任务目标是两条路线")

	plan = accountDirections(accountingTask, planCtx, &PlanningResponse{Actions: []ActionProposal{{Instruction: "甲"}},
		Directions: []DirectionDecisionProposal{{ID: "D1", Decision: "leave"}, {ID: "D2", Decision: "leave"}}})
	assert.False(t, plan.singleLine, "合计只有一个动作谈不上路线收窄")

	// 在办的动作也算：一个在 D1 下在办，新排的一个挂在任务目标下——两条路线；都挂在任务目标下——一条。
	inFlight := explorationgraph.StateOpen
	planCtx.PendingActions = []explorationgraph.Node{
		{ID: "running", Kind: core.KindAction, State: &inFlight, SourceType: explorationgraph.SourcePlanner},
	}
	planCtx.owner = map[string]string{}
	plan = accountDirections(accountingTask, planCtx, &PlanningResponse{Actions: []ActionProposal{{Instruction: "乙"}},
		Directions: []DirectionDecisionProposal{{ID: "D1", Decision: "leave"}, {ID: "D2", Decision: "leave"}}})
	assert.True(t, plan.singleLine, "在办与新排都在任务目标下")
	planCtx.owner = map[string]string{"running": "d2"}
	plan = accountDirections(accountingTask, planCtx, &PlanningResponse{Actions: []ActionProposal{{Instruction: "乙"}},
		Directions: []DirectionDecisionProposal{{ID: "D1", Decision: "leave"}, {ID: "D2", Decision: "leave"}}})
	assert.False(t, plan.singleLine, "在办的在 D2 下、新排在任务目标下")

	// 本轮不排动作就不要求：没有新排的动作，收窄不是这一轮造成的。
	plan = accountDirections(accountingTask, planCtx, &PlanningResponse{Directions: []DirectionDecisionProposal{
		{ID: "D1", Decision: "leave"}, {ID: "D2", Decision: "leave"},
	}})
	assert.False(t, plan.singleLine)
}

// 方向的处境在规划输入里逐项陈述；时长按「不到 1 分钟 / N 分钟 / N 小时 M 分钟」说。
func TestDirectionStatus_StatesTheSituation(t *testing.T) {
	now := time.Unix(1700000000, 0)
	at := func(d time.Duration) time.Time { return now.Add(-d) }
	progress := at(3 * time.Minute)

	fresh := liveDirection("d1", "打访问控制")
	fresh.CreatedAt = at(40 * time.Second)
	assert.Equal(t, "已提出不到 1 分钟；名下还没有动作", directionStatus(fresh, now))

	busy := liveDirection("d2", "打命令注入")
	busy.CreatedAt, busy.LastProgress = at(95*time.Minute), &progress
	busy.Actions, busy.InFlight, busy.OpenLeads, busy.PendingHypotheses, busy.Results = 7, 2, 1, 3, 1
	assert.Equal(t, "已提出 1 小时 35 分钟；名下动作 7（在办 2）；待深挖线索 1；待验证假设 3；已坐实结果 1；最近进展 3 分钟前",
		directionStatus(busy, now))

	assert.Equal(t, "已挂 12 分钟", agePhrase(at(12*time.Minute), now, "挂"))
}
