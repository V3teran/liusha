package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/monitor/metrics"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/textx"
)

// 态势视图的体量钳制：保留全部非终态动作与最近若干条终态动作，单条文本钳长——避免长任务把
// 工具输出窗口撑爆，把排在后面的方向、线索与路线宽度切掉。
const (
	surveyMaxTerminalActions = 80
	surveyInstructionRunes   = 240
	surveyReasonRunes        = 160
	surveyStatementRunes     = 300
)

// ============================================
// TaskSurveyTool - 获取任务全局状态
// ============================================

// TaskSurveyTool 把探索图全局态势（根目标、动作、结果、假设、在途动作、速率）喂给 LLM。
type TaskSurveyTool struct {
	registry.BaseTool
	graph            *explorationgraph.Store
	taskID           string
	metricsCollector *metrics.Collector
}

// NewTaskSurveyTool 构造全局态势工具。
func NewTaskSurveyTool(graph *explorationgraph.Store, taskID string, metricsCollector *metrics.Collector) *TaskSurveyTool {
	t := &TaskSurveyTool{
		graph:            graph,
		taskID:           taskID,
		metricsCollector: metricsCollector,
	}
	t.SetTimeout(constants.ToolTimeoutLong)
	return t
}

// Name 实现工具接口。
func (t *TaskSurveyTool) Name() string {
	return "task_survey"
}

// ShortDesc 实现工具接口。
func (t *TaskSurveyTool) ShortDesc() string {
	return "获取任务全局状态"
}

// Desc 实现工具接口。
func (t *TaskSurveyTool) Desc() string {
	return "获取任务的全局态势：根目标、全部动作、已坐实的结果、全部假设（含验证状态与反驳原因）、在途动作、进行中与已关闭的方向、路线的宽度（在办动作分属几条路线、只有一条路线走了多久）与速率指标"
}

// Schema 实现工具接口。
func (t *TaskSurveyTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {},
		"required": []
	}`)
}

// Execute 实现工具接口：读探索图汇总全局态势。
func (t *TaskSurveyTool) Execute(ctx context.Context, _ json.RawMessage) (registry.ToolResult, error) {
	// 读取所有 Actions
	allActions, err := t.graph.ListAllActions(ctx, t.taskID)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("list actions: %v", err)}, nil
	}

	// 读取所有坐实发现（kind=result）
	findings, err := t.graph.ListResults(ctx, t.taskID)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("list results: %v", err)}, nil
	}

	observations, err := t.graph.ListNodesByKind(ctx, t.taskID, core.KindObservation)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("list observations: %v", err)}, nil
	}

	// 待深挖的线索由图结构推导（见 explorationgraph 的 lead.go）。线索堆积着没人追、
	// 追了总做不完，是可直接观测的功能障碍。
	openLeads, err := t.graph.OpenLeads(ctx, t.taskID)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("list open leads: %v", err)}, nil
	}

	// 方向与路线的宽度同样由图推导（见 explorationgraph 的 direction.go）：在办的动作压在
	// 一条路线上走了多久，是可以直接算出来的事实，不必让决策者从动作的指令里读。
	directions, err := t.graph.Directions(ctx, t.taskID)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("list directions: %v", err)}, nil
	}
	breadth, err := t.graph.Breadth(ctx, t.taskID, time.Now())
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("read breadth: %v", err)}, nil
	}

	// 根目标（任务本身）
	root, ok, err := t.graph.RootObjectiveOf(ctx, t.taskID)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("get objective: %v", err)}, nil
	}
	if !ok {
		return registry.ToolResult{Error: "任务还没有根目标"}, nil
	}

	// 本轮所见的图面：决策据它发出，重规划请求带上它（见 seenSurface）
	surface, err := t.graph.Surface(ctx, t.taskID, explorationgraph.GoalBasis{ObjectiveID: root.ID, Version: root.Version})
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("read surface: %v", err)}, nil
	}

	rates, err := t.metricsCollector.Snapshot(ctx)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("read metrics: %v", err)}, nil
	}

	// 读取动作归属方向所需的边（只取派生方向 → 动作的 generates 边）
	edges, err := t.graph.ListEdgesByTask(ctx, t.taskID)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("list edges: %v", err)}, nil
	}
	now := time.Now()
	actions, omitted := actionViews(allActions, actionDirectionOwners(directions, edges))

	// 构建紧凑状态快照（在途动作的指令供判断重复与偏离；卡死由执行者看门狗处理）
	state := GlobalState{
		Objective:      ObjectiveView{ID: root.ID, Goal: root.Goal()},
		ActionsTotal:   len(allActions),
		ActionsOmitted: omitted,
		Actions:        actions,
		Results:        resultViews(findings),
		Hypotheses:     hypothesisViews(observations),
		OpenLeads:      openLeadViews(openLeads, now),
		Directions:     directionViews(directions, now),
		Breadth:        BreadthView{Lines: breadth.Lines, RecentLines: breadth.RecentLines, SingleLineMinutes: minutes(breadth.SingleLineFor)},
		RunningActions: t.runningActionViews(allActions),
		Metrics:        rates,
	}

	// 序列化为 JSON
	stateJSON, err := json.Marshal(state)
	if err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("marshal state: %v", err)}, nil
	}
	recordSeen(ctx, surface)

	return registry.ToolResult{Output: string(stateJSON)}, nil
}

// actionDirectionOwners 建立「动作 ID → 所属方向 ID」映射（只记挂在派生方向下的动作）。
func actionDirectionOwners(directions []explorationgraph.Direction, edges []explorationgraph.Edge) map[string]string {
	dirSet := make(map[string]bool, len(directions))
	for _, d := range directions {
		dirSet[d.ID] = true
	}
	owners := make(map[string]string)
	for _, e := range edges {
		if e.Rel == explorationgraph.RelGenerates && dirSet[e.SrcID] {
			owners[e.DstID] = e.SrcID
		}
	}
	return owners
}

// actionViews 把动作列表收成紧凑视图：保留全部非终态动作（open/running）与最近
// surveyMaxTerminalActions 条终态动作，按创建时间先后排列，返回视图与被省略的较早终态数。
func actionViews(actions []explorationgraph.Node, owners map[string]string) ([]ActionView, int) {
	sorted := slices.Clone(actions)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].CreatedAt.Before(sorted[j].CreatedAt) })

	var active, terminal []explorationgraph.Node
	for _, a := range sorted {
		if a.State != nil && !a.State.IsTerminal() {
			active = append(active, a)
		} else {
			terminal = append(terminal, a)
		}
	}
	omitted := 0
	if len(terminal) > surveyMaxTerminalActions {
		omitted = len(terminal) - surveyMaxTerminalActions
		terminal = terminal[omitted:]
	}

	kept := make([]explorationgraph.Node, 0, len(active)+len(terminal))
	kept = append(kept, terminal...)
	kept = append(kept, active...)
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].CreatedAt.Before(kept[j].CreatedAt) })

	views := make([]ActionView, 0, len(kept))
	for _, a := range kept {
		var c struct {
			Instruction string `json:"instruction"`
		}
		_ = json.Unmarshal(a.Content, &c)
		var st explorationgraph.State
		if a.State != nil {
			st = *a.State
		}
		reason := ""
		if a.StateReason != nil {
			reason = textx.TruncateRunes(*a.StateReason, surveyReasonRunes, "…")
		}
		views = append(views, ActionView{
			ID:          a.ID,
			State:       st,
			SourceType:  a.SourceType,
			DirectionID: owners[a.ID],
			Urgent:      a.Urgent,
			Instruction: textx.TruncateRunes(c.Instruction, surveyInstructionRunes, "…"),
			StateReason: reason,
			CreatedAt:   a.CreatedAt,
		})
	}
	return views, omitted
}

// resultViews 把坐实结果收成紧凑视图，按创建时间先后排列。
func resultViews(results []explorationgraph.Node) []ResultView {
	views := make([]ResultView, 0, len(results))
	for _, r := range results {
		var c struct {
			Statement string `json:"statement"`
		}
		if json.Unmarshal(r.Content, &c) != nil {
			continue
		}
		views = append(views, ResultView{
			ID:        r.ID,
			Priority:  r.Priority,
			Statement: textx.TruncateRunes(c.Statement, surveyStatementRunes, "…"),
			CreatedAt: r.CreatedAt,
		})
	}
	sort.SliceStable(views, func(i, j int) bool { return views[i].CreatedAt.Before(views[j].CreatedAt) })
	return views
}

// hypothesisViews 从观察中抽取假设的监察视图，按提交先后排列。
func hypothesisViews(observations []explorationgraph.Node) []HypothesisView {
	views := []HypothesisView{}
	for i := range observations {
		obs := &observations[i]
		if !obs.IsHypothesis() {
			continue
		}
		var c struct {
			Statement string `json:"statement"`
		}
		if err := json.Unmarshal(obs.Content, &c); err != nil {
			continue // content 由 MustJSON 写入，解析失败=节点损坏，不进视图
		}
		views = append(views, HypothesisView{
			ID:                 obs.ID,
			Statement:          textx.TruncateRunes(c.Statement, surveyStatementRunes, "…"),
			VerificationStatus: *obs.VerificationStatus,
			RefuteReason:       obs.RefuteReason(),
			InconclusiveReason: obs.InconclusiveReason(),
			CreatedAt:          obs.CreatedAt,
		})
	}
	sort.SliceStable(views, func(i, j int) bool { return views[i].CreatedAt.Before(views[j].CreatedAt) })
	return views
}

// openLeadViews 把待深挖的线索（由 Store.OpenLeads 推导）映射成监察视图，保持入参的
// 创建先后序：显式算好挂了多久，不让决策者做时间戳算术。入参已是筛选后的线索，这里
// 不再判定处境。
func openLeadViews(leads []explorationgraph.Lead, now time.Time) []OpenLead {
	views := []OpenLead{}
	for i := range leads {
		statement := leads[i].Statement()
		if statement == "" {
			continue
		}
		mins := now.Sub(leads[i].CreatedAt).Minutes()
		if mins < 0 {
			mins = 0
		}
		views = append(views, OpenLead{
			ID: leads[i].ID, Statement: textx.TruncateRunes(statement, surveyStatementRunes, "…"), AgeMinutes: math.Round(mins*10) / 10,
			Truncated: leads[i].Truncated, TruncationStreak: leads[i].TruncationStreak,
			Faults: leads[i].Faults, Progressed: leads[i].Progressed,
			Vetoes: leads[i].Vetoes, LastVetoReason: textx.TruncateRunes(leads[i].LastVetoReason, surveyReasonRunes, "…"),
		})
	}
	return views
}

// directionViews 把方向（由 Store.Directions 推导）映射成监察视图，保持入参的创建先后序：
// 进行中的带着处境，已关闭的带着类别与理由。入参已是推导好的处境，这里不再判定。
func directionViews(directions []explorationgraph.Direction, now time.Time) []DirectionView {
	views := []DirectionView{}
	for i := range directions {
		d := &directions[i]
		v := DirectionView{
			ID: d.ID, Description: objectiveDescription(d.Node), Open: d.Open(),
			Actions: d.Actions, InFlight: d.InFlight, OpenLeads: d.OpenLeads, Results: d.Results,
		}
		if mins := minutes(now.Sub(d.CreatedAt)); d.Open() && mins >= 0 {
			v.AgeMinutes = mins
		}
		if d.LastProgress != nil {
			v.LastProgressAgoMinutes = minutes(now.Sub(*d.LastProgress))
		}
		if d.Closure != nil {
			v.ClosureKind, v.ClosureReason = string(d.Closure.Kind), d.Closure.Reason
		}
		views = append(views, v)
	}
	return views
}

// minutes 把一段时长说成保留一位小数的分钟数（负值按 0）。
func minutes(d time.Duration) float64 {
	if d < 0 {
		d = 0
	}
	return math.Round(d.Minutes()*10) / 10
}

// objectiveDescription 返回方向的描述（缺失时回落为 ID）。
func objectiveDescription(node explorationgraph.Node) string {
	if goal := node.Goal(); goal != "" {
		return goal
	}
	return node.ID
}

// runningActionViews 从动作列表抽取 running 态的监察视图（指令供判断重复与偏离）。
// 不带已运行时长：卡死由执行者看门狗处理，监察者不按时长判断；时长曾是监察者结束动作的
// 决策变量，那项职责移交看门狗后，这份数据只会诱导它按时长否决长时间深挖的动作。
func (t *TaskSurveyTool) runningActionViews(actions []explorationgraph.Node) []RunningActionView {
	var views []RunningActionView
	for _, a := range actions {
		if a.State == nil || *a.State != explorationgraph.StateRunning {
			continue
		}
		var c struct {
			Instruction string `json:"instruction"`
		}
		if err := json.Unmarshal(a.Content, &c); err != nil {
			continue // content 由 MustJSON 写入，解析失败=节点损坏，不进运行中视图
		}
		views = append(views, RunningActionView{ID: a.ID, Instruction: c.Instruction})
	}
	return views
}

// ============================================
// DecisionPublishTool - 发布监察决策
// ============================================

// Replanner 接收监察者的重规划请求（规划者实现）。seen 是监察者作出判断时所见的图面，
// 规划者处理时图面已有实质进展的请求作废。
type Replanner interface {
	RequestReplan(reason string, seen *explorationgraph.Surface)
}

// 监察决策类型：工具 schema 是决策名的唯一出处，章程只用文字描述何时干预。
const (
	// DecisionRejectAction 否决一个待执行或执行中的动作（落图 → rejected）。
	DecisionRejectAction = "reject_action"
	// DecisionRequestReplan 请求规划者带着理由重新规划（进程内直达，不落图）。
	DecisionRequestReplan = "request_replan"
)

// 决策针对的功能障碍（工具 schema 的 problem 取值，与章程的干预场景一一对应）。决策必须
// 指明其中一类：没有功能障碍的判断（「运转正常、无需干预」）表达不成一次决策。
const (
	ProblemDuplicate          = "duplicate"           // 与已完成或已失败的动作做同一件事
	ProblemDirectionRefuted   = "direction_refuted"   // 所在方向的主张已被判定不成立，或已被新结果覆盖
	ProblemOffGoal            = "off_goal"            // 对象不在任务目标范围内
	ProblemStalled            = "stalled"             // 动作不少却长时间没有新结果
	ProblemGoalSatisfied      = "goal_satisfied"      // 目标要求的成果已坐实，探索仍在继续
	ProblemDiminishingReturns = "diminishing_returns" // 动作大量累积而结果寥寥
	ProblemLeadsNeglected     = "leads_neglected"     // 线索挂着没人跟进，动作都去了新的对象面
	ProblemNarrowed           = "narrowed"            // 路线收窄：在办与最近结束的动作都压在一条路线上，持续较久
	ProblemViolatesConstraint = "violates_constraint" // 动作的做法违反了一条约束
)

// problemLabels 是问题类别交给规划者时的说法（写在否决原因与重规划理由的开头）。
var problemLabels = map[string]string{
	ProblemDuplicate:          "重复",
	ProblemDirectionRefuted:   "方向已作废",
	ProblemOffGoal:            "偏离目标",
	ProblemStalled:            "探索停滞",
	ProblemGoalSatisfied:      "目标已满足",
	ProblemDiminishingReturns: "收益递减",
	ProblemLeadsNeglected:     "线索被搁置",
	ProblemNarrowed:           "路线收窄",
	ProblemViolatesConstraint: "违反约束",
}

// decisionProblems 是每种决策可针对的问题类别。
var decisionProblems = map[string][]string{
	DecisionRejectAction:  {ProblemDuplicate, ProblemDirectionRefuted, ProblemOffGoal, ProblemViolatesConstraint},
	DecisionRequestReplan: {ProblemStalled, ProblemGoalSatisfied, ProblemDiminishingReturns, ProblemOffGoal, ProblemLeadsNeglected, ProblemNarrowed},
}

// DecisionPublishTool 是 monitor 的决策出口：否决落探索图状态，重规划请求直接交给
// 规划者（控制信号不走可丢的事件总线，也不是图上的事实）。
type DecisionPublishTool struct {
	registry.BaseTool
	graph       *explorationgraph.Store
	replanner   Replanner
	taskID      string
	constraints constraint.Source // 核对「违反约束」引用的约束真实存在（nil = 没有约束）
}

// NewDecisionPublishTool 构造决策发布工具。
func NewDecisionPublishTool(graph *explorationgraph.Store, replanner Replanner, taskID string, constraints constraint.Source) *DecisionPublishTool {
	t := &DecisionPublishTool{
		graph:       graph,
		replanner:   replanner,
		taskID:      taskID,
		constraints: constraints,
	}
	t.SetTimeout(constants.ToolTimeoutMedium)
	return t
}

// Name 实现工具接口。
func (t *DecisionPublishTool) Name() string {
	return "decision_publish"
}

// ShortDesc 实现工具接口。
func (t *DecisionPublishTool) ShortDesc() string {
	return "发布监察决策"
}

// Desc 实现工具接口。
func (t *DecisionPublishTool) Desc() string {
	return "发布监察决策：否决一个动作（reject_action），或请求规划者重新规划（request_replan）"
}

// Schema 实现工具接口。
func (t *DecisionPublishTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"type": {
				"type": "string",
				"description": "reject_action：否决一个待执行或执行中的动作（执行中的立即中断，规划者不再提出等效动作；用户指派的动作不可否决）。request_replan：请求规划者按 reason 重新规划。没有功能障碍时不发决策。",
				"enum": ["reject_action", "request_replan"]
			},
			"problem": {
				"type": "string",
				"description": "决策针对的功能障碍。reject_action 可取 duplicate（与已完成或已失败的动作做同一件事；只否决这一步，它跟进的线索带着否决理由重新待深挖）、direction_refuted（所在方向的主张已被判定不成立，或已被新结果覆盖）、off_goal（对象不在任务目标范围内）——这两类评判的是这条线本身，被否决的动作所跟进的线索随之关闭；violates_constraint（动作的做法违反了一条约束，须在 constraint 里写明是哪一条；只否决这一步）；request_replan 可取 stalled（动作不少却长时间没有新结果）、goal_satisfied（目标要求的成果已坐实，探索仍在继续）、diminishing_returns（动作大量累积而结果寥寥）、off_goal（用户指派的动作偏离目标，只能在重规划里指出）、leads_neglected（线索挂着没人跟进，动作都去了新的对象面）、narrowed（路线收窄：在办与最近结束的动作都压在一条路线上，持续较久，别的路线没人走）",
				"enum": ["duplicate", "direction_refuted", "off_goal", "violates_constraint", "stalled", "goal_satisfied", "diminishing_returns", "leads_neglected", "narrowed"]
			},
			"evidence_ids": {
				"type": "array",
				"items": {"type": "string"},
				"description": "支撑判断的节点 ID（动作、假设、结果），至少一个，取自本轮 task_survey 的态势。填完整编号，或编号开头至少 8 位"
			},
			"action_id": {
				"type": "string",
				"description": "被否决动作的 ID（reject_action 必填）。填完整编号，或编号开头至少 8 位"
			},
			"constraint": {
				"type": "string",
				"description": "problem 为 violates_constraint 时必填：被违反的约束编号（约束清单里的 C 编号，或「批次约束」）"
			},
			"reason": {
				"type": "string",
				"description": "决策理由：否决时写明为何这一步不该做（规划者据此避开等效方向），重规划时写明要修正什么"
			}
		},
		"required": ["type", "problem", "evidence_ids", "reason"]
	}`)
}

// Execute 实现工具接口：校验决策有据可依后，否决落探索图状态，重规划请求直达规划者。
func (t *DecisionPublishTool) Execute(ctx context.Context, args json.RawMessage) (registry.ToolResult, error) {
	var decision Decision
	if err := json.Unmarshal(args, &decision); err != nil {
		return registry.ToolResult{Error: fmt.Sprintf("invalid arguments: %v", err)}, nil
	}
	seen := lastSeen(ctx)
	if msg := t.validate(ctx, &decision, seen); msg != "" {
		return registry.ToolResult{Error: msg}, nil
	}

	switch decision.Type {
	case DecisionRejectAction:
		if msg := t.rejectAction(ctx, &decision); msg != "" {
			return registry.ToolResult{Error: msg}, nil
		}
	case DecisionRequestReplan:
		t.replanner.RequestReplan(decision.statement(), seen)
	}

	result := map[string]interface{}{
		"type":    decision.Type,
		"reason":  decision.Reason,
		"applied": true,
	}
	if decision.ActionID != "" {
		result["action_id"] = decision.ActionID
	}
	resultJSON, _ := json.Marshal(result)
	return registry.ToolResult{Output: string(resultJSON)}, nil
}

// rejectAction 落一次否决，返回给模型的拒绝说明（空 = 已生效）。用户指派的动作是人的
// 明确意图，监察者无权否决——只有用户能否决它。被否决的动作按完整编号解析并写回决策
// （见 validate）。
func (t *DecisionPublishTool) rejectAction(ctx context.Context, decision *Decision) string {
	ref := decision.ActionID
	node, err := t.graph.NodeByRef(ctx, t.taskID, ref)
	if err != nil {
		if errors.Is(err, explorationgraph.ErrNodeNotInTask) || errors.Is(err, explorationgraph.ErrNodeRefAmbiguous) {
			return fmt.Sprintf("reject_action 拒绝：%s 不是本任务的动作", ref)
		}
		return fmt.Sprintf("reject_action 失败：%v", err)
	}
	if node.Kind != core.KindAction {
		return fmt.Sprintf("reject_action 拒绝：%s 不是本任务的动作", ref)
	}
	decision.ActionID = node.ID
	if node.SourceType == explorationgraph.SourceUser {
		return fmt.Sprintf("reject_action 拒绝：动作 %s 是用户指派的，只有用户能否决", decision.ActionID)
	}
	if node.State != nil && *node.State == explorationgraph.StateAwaitingApproval {
		return fmt.Sprintf("reject_action 拒绝：动作 %s 正在等人批准，由人决定", decision.ActionID)
	}
	if node.Reviewed() {
		return fmt.Sprintf("reject_action 拒绝：动作 %s 经人审过、正从断点继续，只有用户能否决", decision.ActionID)
	}
	// 否决不可逆（规划者不得重提等效动作，部分类别还关闭线索），只能依据仍然成立的目标：
	// 读过态势之后目标被改写，按旧目标得出的判断作废。
	basis, err := t.graph.GoalBasis(ctx, t.taskID)
	if err != nil {
		return fmt.Sprintf("reject_action 失败: %v", err)
	}
	if seen := lastSeen(ctx); seen == nil || seen.Goal != basis.Version {
		return "reject_action 拒绝：本轮态势读取之后任务目标已变化，先重新调用 task_survey，按新目标判断"
	}
	ok, err := t.graph.RejectAction(ctx, t.taskID, decision.ActionID, explorationgraph.SourceMonitor,
		rejectionScope(decision.Problem), decision.statement())
	if err != nil {
		return fmt.Sprintf("reject_action 失败: %v", err)
	}
	if !ok {
		return fmt.Sprintf("reject_action 拒绝：动作 %s 已结束，只有待执行或执行中的动作可否决", decision.ActionID)
	}
	return ""
}

// rejectionScope 是一类问题所对应的否决范围：偏离目标与方向作废评判的是这条线本身，
// 被否决的动作所跟进的线索随之关闭；重复只评判这一步，线索带着否决理由重新待深挖。
func rejectionScope(problem string) explorationgraph.RejectScope {
	switch problem {
	case ProblemOffGoal, ProblemDirectionRefuted:
		return explorationgraph.RejectLead
	default:
		return explorationgraph.RejectStep
	}
}

// validate 校验决策有据可依，返回给模型的拒绝说明（空 = 可以生效）：本轮看过全局态势、
// 指明了这种决策可针对的问题类别、引用了本任务里真实存在的证据节点。模型引用节点时常只写编号的
// 开头（见 explorationgraph.NodeByRef）：解析得出节点的证据，编号在这里换成完整编号——它要写进
// 否决理由与重规划请求。
func (t *DecisionPublishTool) validate(ctx context.Context, d *Decision, seen *explorationgraph.Surface) string {
	problems, ok := decisionProblems[d.Type]
	if !ok {
		return "type must be reject_action or request_replan"
	}
	if d.Type == DecisionRejectAction && d.ActionID == "" {
		return "action_id is required for reject_action"
	}
	if seen == nil {
		return "发布决策前先调用 task_survey 查看本轮态势：决策要基于亲见的状态"
	}
	if !slices.Contains(problems, d.Problem) {
		return fmt.Sprintf("problem 必须是 %s 可针对的功能障碍之一：%s；没有功能障碍时不发决策", d.Type, strings.Join(problems, " / "))
	}
	if len(d.EvidenceIDs) == 0 {
		return "evidence_ids 至少引用一个支撑判断的节点 ID"
	}
	if d.Problem == ProblemViolatesConstraint {
		if msg := t.citeConstraint(ctx, d.Constraint); msg != "" {
			return msg
		}
	}
	for i, id := range d.EvidenceIDs {
		node, err := t.graph.NodeByRef(ctx, t.taskID, id)
		if err != nil {
			return "evidence_ids 中：" + explorationgraph.NodeRefMessage(id, err)
		}
		d.EvidenceIDs[i] = node.ID
	}
	return ""
}

// citeConstraint 核对「违反约束」引用的约束此刻生效，返回给模型的拒绝说明（空 = 成立）。
func (t *DecisionPublishTool) citeConstraint(ctx context.Context, code string) string {
	block := ""
	if t.constraints != nil {
		b, err := t.constraints(ctx)
		if err != nil {
			return fmt.Sprintf("读取约束失败，稍后再判：%v", err)
		}
		block = b
	}
	if !constraint.CitedIn(block, code) {
		return fmt.Sprintf("constraint 必须是约束清单里的一条（C 编号或「%s」），%q 不是", constraint.BatchCode, code)
	}
	return ""
}

// statement 是决策交给规划者的完整说法：问题类别、理由（违反约束时带上约束编号）与证据。
func (d Decision) statement() string {
	reason := d.Reason
	if d.Problem == ProblemViolatesConstraint && d.Constraint != "" {
		reason = d.Constraint + "：" + reason
	}
	return fmt.Sprintf("%s：%s（证据：%s）", problemLabels[d.Problem], reason, strings.Join(d.EvidenceIDs, "、"))
}
