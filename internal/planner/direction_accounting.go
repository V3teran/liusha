package planner

import (
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// 方向这一本账。规划输出的每个动作都有所属的路线，每个进行中的方向本轮恰交代一次——被
// 本轮某个动作挂在它下排出（推进），或在 directions 里给一条处置（close / leave）。在走的
// 路线不到两条时还要写明原因（single_line_reason）。
//
// 路线按动作算，不按声明算：一个方向立了却不在它下面排动作，换不来一条路线。所以模型
// 没法靠多立几个方向让路线显得宽——只有把动作真的排到另一条路上才算数。

// singleLineField 是单线路线说明在契约里的字段名（追问时原样指给模型）。
const singleLineField = "single_line_reason"

// directionPlan 是规划输出里对方向的交代，解析到图上引用之后的结果。
type directionPlan struct {
	owners     []string                          // 与响应里的动作一一对应：所属的方向 ID（本次新提出的也在内）；直接为任务目标排出的为空
	objectives []explorationgraph.ObjectiveDraft // 成立的新方向
	closings   []explorationgraph.DirectionClosing
	left       int      // 明确留待本轮不推进的方向数
	moot       []string // 以「已无必要」关闭的方向的短号（只在收尾时成立，见 accountRound）
	problems   []planningProblem
	singleLine bool   // 本轮在办与新排的动作都在同一条路线上
	reason     string // 规划者给的说明；没有时为空
}

// describe 把交代上的问题列成给模型或日志看的一句话一条。
func (p directionPlan) describe() []string { return describeProblems(p.problems) }

// accountDirections 核对规划输出对方向的交代：新方向按描述去重后登记（编号接着进行中的
// 方向往下编，同一次修订里动作就能挂在它下）；每个动作的 direction 解析成所属的方向；每个
// 进行中的方向恰交代一次；在走的路线不到两条时要有说明。不成立的地方原样列出，成立的
// 部分照常保留。
func accountDirections(taskID string, planCtx *PlanningContext, resp *PlanningResponse) directionPlan {
	plan := directionPlan{owners: make([]string, len(resp.Actions))}
	pushed := plan.resolve(taskID, planCtx, resp)
	accounted, mentioned := plan.settle(planCtx, resp, pushed)
	plan.reportUnmentioned(planCtx, pushed, accounted, mentioned)
	plan.measureBreadth(planCtx, resp)
	return plan
}

// resolve 登记成立的新方向，并把每个动作的 direction 解析成所属的方向；返回进行中的方向里
// 被本轮动作推进的。
func (p *directionPlan) resolve(taskID string, planCtx *PlanningContext, resp *PlanningResponse) []bool {
	live := len(planCtx.Directions)

	// 新方向：描述为空或与既有的（进行中的、已关闭的）重复的不登记——引用它的动作按引用
	// 不成立处理。
	known := planCtx.knownDescriptions()
	admitted := make([]int, 0, len(resp.NewDirections)) // 成立的新方向在 resp.NewDirections 里的下标
	for i, proposal := range resp.NewDirections {
		description, ok := admit(known, proposal.Description)
		if !ok {
			continue
		}
		p.objectives = append(p.objectives, newDirectionDraft(taskID, description, proposal.Reasoning, proposal.TriggeredBy))
		admitted = append(admitted, i)
	}

	// 动作的所属方向：进行中的方向，或本次新提出的（编号按模型自己写的数组位置接着编）。
	pushed := make([]bool, live)
	for i, action := range resp.Actions {
		handle := strings.TrimSpace(action.Direction)
		if handle == "" {
			continue
		}
		idx, ok := ordinalIndex(directionPrefix, handle)
		switch {
		case ok && idx < live:
			p.owners[i] = planCtx.Directions[idx].ID
			pushed[idx] = true
		case ok && slices.Contains(admitted, idx-live):
			p.owners[i] = p.objectives[slices.Index(admitted, idx-live)].Node.ID
		default:
			p.problems = append(p.problems, planningProblem{canonical(directionPrefix, handle),
				"不是「进行中的方向」里的编号，也不是 new_directions 里接着编的新方向（描述为空或与既有方向重复的新方向不算）"})
		}
	}
	return pushed
}

// settle 解析 directions 里的处置：每条进行中的方向至多一条成立的处置，留待不产生任何落图的
// 内容。返回已交代过的方向，与输出里提到了的方向（交代成立与否不论）。
func (p *directionPlan) settle(planCtx *PlanningContext, resp *PlanningResponse, pushed []bool) (accounted, mentioned []bool) {
	const (
		duplicated       = "被重复交代：一个方向本轮只处置一次"
		unknownDirection = "不是「进行中的方向」里的编号"
	)
	accounted, mentioned = make([]bool, len(planCtx.Directions)), make([]bool, len(planCtx.Directions))
	for _, d := range resp.Directions {
		handle := canonical(directionPrefix, d.ID)
		idx, ok := ordinalIndex(directionPrefix, handle)
		if !ok || idx >= len(planCtx.Directions) {
			p.problems = append(p.problems, planningProblem{handle, unknownDirection})
			continue
		}
		mentioned[idx] = true
		// 先校验、后登记：交代不成立的方向不算已交代，模型给的下一个版本仍可成立。
		switch strings.ToLower(strings.TrimSpace(d.Decision)) {
		case "close":
			kind := explorationgraph.DirectionClosureKind(strings.ToLower(strings.TrimSpace(d.Kind)))
			switch {
			case !kind.Valid():
				p.problems = append(p.problems, planningProblem{handle, "close 的 kind 不在契约列出的类别里"})
			case strings.TrimSpace(d.Reason) == "":
				p.problems = append(p.problems, planningProblem{handle, "close 缺少 reason"})
			case kind == explorationgraph.DirectionReached && !planCtx.citesResults(d.Results):
				p.problems = append(p.problems, planningProblem{handle, "reached 要在 results 里引用「已坐实的结果」里的ID：说不出哪个结果回答了它，就不是达成"})
			case pushed[idx]:
				p.problems = append(p.problems, planningProblem{handle, "既被本轮动作推进又被关闭：去掉其一"})
			case accounted[idx]:
				p.problems = append(p.problems, planningProblem{handle, duplicated})
			default:
				accounted[idx] = true
				if kind.WrapUpOnly() {
					p.moot = append(p.moot, handle)
				}
				closing := explorationgraph.DirectionClosing{
					DirectionID: planCtx.Directions[idx].ID, Kind: kind, Reason: strings.TrimSpace(d.Reason),
				}
				if kind == explorationgraph.DirectionReached {
					closing.Results = planCtx.knownResults(d.Results)
				}
				p.closings = append(p.closings, closing)
			}
		case "leave":
			if accounted[idx] {
				p.problems = append(p.problems, planningProblem{handle, duplicated})
				continue
			}
			accounted[idx] = true
			if !pushed[idx] {
				p.left++
			}
		case "":
			p.problems = append(p.problems, planningProblem{handle, "还没有交代"})
		default:
			p.problems = append(p.problems, planningProblem{handle, "decision 只能是 close 或 leave"})
		}
	}
	return accounted, mentioned
}

// reportUnmentioned 把输出里一条都没提到的方向按输入里的短号报出来；推进过的与提到了的不报
// （提到了但交代不成立的只报那一条，末尾不再报一次「还没有交代」）。
func (p *directionPlan) reportUnmentioned(planCtx *PlanningContext, pushed, accounted, mentioned []bool) {
	for idx := range planCtx.Directions {
		if !pushed[idx] && !accounted[idx] && !mentioned[idx] {
			p.problems = append(p.problems, planningProblem{ordinal(directionPrefix, idx), "还没有交代"})
		}
	}
}

// measureBreadth 看在走的路线：此刻在办的动作与本轮新排的动作分属几条路线。新排的动作不少于
// 一个、合计不少于两个却都在同一条路线上时，要有一句说明——留不留另一条路由规划者判断，
// 系统只负责不让这个判断被跳过。本轮不排动作就不要求：收窄不是这一轮造成的。
func (p *directionPlan) measureBreadth(planCtx *PlanningContext, resp *PlanningResponse) {
	if len(resp.Actions) == 0 {
		return
	}
	lines := make(map[string]bool)
	work := len(planCtx.PendingActions)
	for _, action := range planCtx.PendingActions {
		lines[planCtx.lineOf(action.ID, "")] = true
	}
	for i := range resp.Actions {
		lines[planCtx.lineOf("", p.owners[i])] = true
		work++
	}
	if work < 2 || len(lines) >= 2 {
		return
	}
	p.singleLine = true
	p.reason = strings.TrimSpace(resp.SingleLineReason)
	if p.reason == "" {
		p.problems = append(p.problems, planningProblem{singleLineField, "本轮在办与新排的动作都在同一条路线上：写明为什么不留另一条路"})
	}
}

// knownResults 是 ids 里本任务已坐实的结果（去重，保持顺序）。
func (planCtx *PlanningContext) knownResults(ids []string) []string {
	known := make(map[string]bool, len(planCtx.Results))
	for _, r := range planCtx.Results {
		known[r.ID] = true
	}
	kept := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if known[id] && !slices.Contains(kept, id) {
			kept = append(kept, id)
		}
	}
	return kept
}

// citesResults 判断 ids 里有没有本任务已坐实的结果：达成的方向要由它们作证。
func (planCtx *PlanningContext) citesResults(ids []string) bool {
	return len(planCtx.knownResults(ids)) > 0
}

// knownDescriptions 是图上已有的全部方向的描述与任务目标：新方向与它们字面相同的是重复。
func (planCtx *PlanningContext) knownDescriptions() map[string]bool {
	known := make(map[string]bool, len(planCtx.Directions)+len(planCtx.ClosedDirections)+1)
	if objective := strings.TrimSpace(planCtx.Objective); objective != "" {
		known[objective] = true
	}
	for _, d := range slices.Concat(planCtx.Directions, planCtx.ClosedDirections) {
		if description := strings.TrimSpace(d.Goal()); description != "" {
			known[description] = true
		}
	}
	return known
}

// newDirectionDraft 构造规划者提出的新方向节点（open，来源 planner；目标必须有非空 state，
// DB 约束 ck_state_by_kind），连同催生它的结果。
func newDirectionDraft(taskID, description, reasoning string, triggeredBy []string) explorationgraph.ObjectiveDraft {
	open := explorationgraph.StateOpen
	now := time.Now()
	return explorationgraph.ObjectiveDraft{
		Node: explorationgraph.Node{
			ID:         uuid.New().String(),
			TaskID:     taskID,
			Kind:       core.KindObjective,
			Content:    explorationgraph.MustJSON(map[string]string{"description": description, "reasoning": reasoning}),
			State:      &open,
			SourceType: explorationgraph.SourcePlanner,
			CreatedAt:  now,
			UpdatedAt:  now,
		},
		TriggeredBy: triggeredBy,
	}
}

// directionClosureLabel 是方向关闭类别在规划输入与时间线里的说法。
func directionClosureLabel(kind explorationgraph.DirectionClosureKind) string {
	switch kind {
	case explorationgraph.DirectionReached:
		return "达成"
	case explorationgraph.DirectionExhausted:
		return "已走到头"
	case explorationgraph.DirectionAbandoned:
		return "放弃"
	case explorationgraph.DirectionMoot:
		return "已无必要"
	}
	return string(kind)
}
