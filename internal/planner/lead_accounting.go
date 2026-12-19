package planner

import (
	"slices"
	"strings"

	"github.com/V3teran/liusha/internal/explorationgraph"
)

// leadIDs 把线索的短号解析成它指的线索：同一陈述的线索在输入里并成一行列出，引用其中
// 任意一个短号都指这一行上的全部线索——它们说的是同一条路。
func (c *PlanningContext) leadIDs(handle string) ([]string, bool) {
	i, ok := ordinalIndex(leadPrefix, handle)
	if !ok || i >= len(c.OpenLeads) {
		return nil, false
	}
	statement := c.OpenLeads[i].Statement
	ids := make([]string, 0, 1)
	for _, lead := range c.OpenLeads {
		if lead.Statement == statement {
			ids = append(ids, lead.ID)
		}
	}
	return ids, true
}

// leadPlan 是规划输出里对线索的交代，解析到图上引用之后的结果。
type leadPlan struct {
	claims   map[int][]string // 动作在响应里的下标 → 它认领的线索 ID
	closings []explorationgraph.LeadClosing
	left     int      // 明确留待下轮的线索条数
	moot     []string // 以「已无必要」关闭的线索的短号（只在收尾时成立，见 accountRound）
	problems []planningProblem
}

// describe 把交代上的问题列成给模型或日志看的一句话一条。
func (p leadPlan) describe() []string { return describeProblems(p.problems) }

// accountLeads 核对规划输出对每条待深挖线索的交代：每条恰一次——被本轮某个动作的 pursues
// 引用，或在 leads 里有一条成立的处置（close / leave）。规划开始之后才出现的线索例外：模型
// 这一轮没有见过它们，没提到就是留待下一轮，不算缺口（提到了但交代不成立的照常列出）。
// 依据的事实本轮被更正的线索同样例外：它随更正关闭（见 fact_correction.go），不必再交代——
// 再认领或处置它是重复交代。不成立的地方原样列出，成立的部分照常保留：一条交代不成立不让
// 其余的跟着作废。
func accountLeads(planCtx *PlanningContext, resp *PlanningResponse) leadPlan {
	plan := leadPlan{claims: map[int][]string{}}
	// accounted 是已有成立交代的线索；touched 是输出里提到过的线索（交代成立与否不论）。
	accounted := make(map[string]bool, len(planCtx.OpenLeads))
	touched := make(map[string]bool, len(planCtx.OpenLeads))
	for _, lead := range planCtx.OpenLeads {
		if planCtx.corrections.closes(lead.ID) {
			accounted[lead.ID] = true
		}
	}
	// 输出里提到了这条线索：交代不成立的已就那条交代报过，末尾不再报一次「还没有交代」。
	touch := func(ids []string) {
		for _, id := range ids {
			touched[id] = true
		}
	}
	// 登记一条成立的交代：它指的线索里已有一条被交代过就不登记，返回是否成立。
	admit := func(ids []string) bool {
		if slices.ContainsFunc(ids, func(id string) bool { return accounted[id] }) {
			return false
		}
		for _, id := range ids {
			accounted[id] = true
		}
		return true
	}
	// 依据的事实本轮被更正：线索随更正关闭，这一条交代多余的。
	correctedLead := func(ids []string) bool {
		return slices.ContainsFunc(ids, func(id string) bool { return planCtx.corrections.closes(id) })
	}
	const (
		duplicated    = "被重复交代：一条线索本轮只由一个动作跟进、只交代一次——多出的认领去掉 pursues"
		unknownLead   = "不是「待深挖的线索」里的编号"
		correctedAway = "依据的事实本轮已被更正，线索随之关闭：去掉对它的认领与处置"
	)

	for i, action := range resp.Actions {
		for _, handle := range action.Pursues {
			handle = canonical(leadPrefix, handle)
			ids, ok := planCtx.leadIDs(handle)
			if !ok {
				plan.problems = append(plan.problems, planningProblem{handle, unknownLead})
				continue
			}
			touch(ids)
			if correctedLead(ids) {
				plan.problems = append(plan.problems, planningProblem{handle, correctedAway})
				continue
			}
			if !admit(ids) {
				plan.problems = append(plan.problems, planningProblem{handle, duplicated})
				continue
			}
			plan.claims[i] = append(plan.claims[i], ids...)
		}
		// 一个动作只认领一条线索：写两个编号（不同行）必然造成其中一条被重复交代，追问报错
		// 文案只针对单条看不出这一点。要同时推进两条线索就排两个动作，各自认领各自的那条。
		if len(action.Pursues) > 1 {
			handles := make([]string, 0, len(action.Pursues))
			for _, handle := range action.Pursues {
				handles = append(handles, canonical(leadPrefix, handle))
			}
			plan.problems = append(plan.problems, planningProblem{strings.Join(handles, "、"),
				"一个动作的 pursues 只写一个编号：要同时推进这两条线索，排两个动作各自认领"})
		}
	}

	for _, d := range resp.Leads {
		handle := canonical(leadPrefix, d.ID)
		ids, ok := planCtx.leadIDs(handle)
		if !ok {
			plan.problems = append(plan.problems, planningProblem{handle, unknownLead})
			continue
		}
		touch(ids)
		if correctedLead(ids) {
			plan.problems = append(plan.problems, planningProblem{handle, correctedAway})
			continue
		}
		// 先校验、后登记：交代不成立的线索不算已交代，模型给的下一个版本仍可成立。
		switch strings.ToLower(strings.TrimSpace(d.Decision)) {
		case "close":
			kind := explorationgraph.LeadClosureKind(strings.ToLower(strings.TrimSpace(d.Kind)))
			if !kind.Declared() {
				plan.problems = append(plan.problems, planningProblem{handle, "close 的 kind 不在契约列出的类别里"})
				continue
			}
			if strings.TrimSpace(d.Reason) == "" {
				plan.problems = append(plan.problems, planningProblem{handle, "close 缺少 reason"})
				continue
			}
			if !admit(ids) {
				plan.problems = append(plan.problems, planningProblem{handle, duplicated})
				continue
			}
			if kind.WrapUpOnly() {
				plan.moot = append(plan.moot, handle)
			}
			for _, id := range ids {
				plan.closings = append(plan.closings, explorationgraph.LeadClosing{LeadID: id, Kind: kind, Reason: strings.TrimSpace(d.Reason)})
			}
		case "leave":
			if !admit(ids) {
				plan.problems = append(plan.problems, planningProblem{handle, duplicated})
				continue
			}
			plan.left += len(ids)
		case "":
			plan.problems = append(plan.problems, planningProblem{handle, "还没有交代"})
		default:
			plan.problems = append(plan.problems, planningProblem{handle, "decision 只能是 close 或 leave"})
		}
	}

	plan.problems = append(plan.problems, unmentionedLeads(planCtx, touched)...)
	return plan
}

// unmentionedLeads 报出输出里一条都没提到的线索（touched 是提到过的）：按输入里的行报，同一行上的
// 线索一起列出来。规划开始之后才出现的、与随事实更正关闭的不报：同一行上若有开轮时就在、也没被
// 更正的线索，它们照常把这一行报出来。
func unmentionedLeads(planCtx *PlanningContext, touched map[string]bool) []planningProblem {
	var out []planningProblem
	reported := make(map[string]bool, len(planCtx.OpenLeads))
	for _, lead := range planCtx.OpenLeads {
		if touched[lead.ID] || reported[lead.ID] || planCtx.lateLeads[lead.ID] || planCtx.corrections.closes(lead.ID) {
			continue
		}
		handles := make([]string, 0, 1)
		for j, sibling := range planCtx.OpenLeads {
			if sibling.Statement == lead.Statement {
				handles = append(handles, ordinal(leadPrefix, j))
				reported[sibling.ID] = true
			}
		}
		out = append(out, planningProblem{strings.Join(handles, "、"), "还没有交代"})
	}
	return out
}

// closureLabel 是线索关闭类别在规划输入与时间线里的说法。
func closureLabel(kind explorationgraph.LeadClosureKind) string {
	switch kind {
	case explorationgraph.ClosureNotWorth:
		return "价值够不上一个动作"
	case explorationgraph.ClosureOutOfScope:
		return "超出任务目标"
	case explorationgraph.ClosurePremiseRefuted:
		return "前提已证伪"
	case explorationgraph.ClosureExhausted:
		return "已走到头"
	case explorationgraph.ClosureBlocked:
		return "受阻"
	case explorationgraph.ClosureMoot:
		return "已无必要"
	case explorationgraph.ClosureConcluded:
		return "已有结论"
	case explorationgraph.ClosureDry:
		return "干涸"
	case explorationgraph.ClosureVetoed:
		return "被否决关闭"
	}
	return string(kind)
}
