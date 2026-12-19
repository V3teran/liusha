package planner

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/V3teran/liusha/internal/evaluator"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/textx"
)

// buildTeamRosterSection 构建多智能体分工名册：四角色的展示名 + 调度摘要。
// 调度摘要来自各 agent.description（前端「智能体」页可编辑）。名册为空时不渲染该节。
func buildTeamRosterSection(roster []AgentBrief) string {
	if len(roster) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## 多智能体分工\n")
	for _, a := range roster {
		if a.Description == "" {
			fmt.Fprintf(&sb, "- %s（%s）\n", a.Code, a.Name)
			continue
		}
		fmt.Fprintf(&sb, "- %s（%s）：%s\n", a.Code, a.Name, a.Description)
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildObjectiveSection 构建任务目标部分：根目标即任务目标本体；进行中的方向逐条列出，带短号
// 与由图推导的处境——每轮逐条交代，动作声明所属方向时引用短号，新方向的编号接着往下编。
func buildObjectiveSection(ctx *PlanningContext) string {
	var sb strings.Builder
	sb.WriteString("## 任务目标\n")
	if ctx.Objective != "" {
		sb.WriteString(ctx.Objective)
	} else {
		sb.WriteString("（未指定明确目标）")
	}
	if note := ctx.objectionNote(ctx.RootID); note != "" {
		sb.WriteString("\n（" + note + "）")
	}
	sb.WriteString("\n\n")

	sb.WriteString("### 进行中的方向\n")
	fmt.Fprintf(&sb, "（%s）\n", directionNumberingNote(len(ctx.Directions)))
	now := ctx.now()
	for i, d := range ctx.Directions {
		fmt.Fprintf(&sb, "- [%s] %s", ordinal(directionPrefix, i), objectiveDescription(d.Node))
		status := directionStatus(d, now)
		if note := ctx.objectionNote(d.ID); note != "" {
			status += "；" + note
		}
		writeParenthesized(&sb, status)
		sb.WriteString("\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

// directionNumberingNote 告诉模型新方向的编号从哪里起：接着进行中的方向往下编。
func directionNumberingNote(live int) string {
	if live == 0 {
		return "目前没有进行中的方向；要提出新方向时从 D1 起编号"
	}
	return fmt.Sprintf("本轮每个方向都要交代；要提出新方向时，编号从 %s 起接着编", ordinal(directionPrefix, live))
}

// directionStatus 陈述一个方向由图上推导的处境，各项之间用「；」分开。
func directionStatus(d explorationgraph.Direction, now time.Time) string {
	parts := make([]string, 0, 6)
	parts = append(parts, agePhrase(d.CreatedAt, now, "提出"))
	if d.Actions == 0 {
		parts = append(parts, "名下还没有动作")
	} else {
		parts = append(parts, fmt.Sprintf("名下动作 %d（在办 %d）", d.Actions, d.InFlight))
	}
	if d.OpenLeads > 0 {
		parts = append(parts, fmt.Sprintf("待深挖线索 %d", d.OpenLeads))
	}
	if d.PendingHypotheses > 0 {
		parts = append(parts, fmt.Sprintf("待验证假设 %d", d.PendingHypotheses))
	}
	if d.Results > 0 {
		parts = append(parts, fmt.Sprintf("已坐实结果 %d", d.Results))
	}
	if d.LastProgress != nil {
		parts = append(parts, "最近进展 "+ago(*d.LastProgress, now))
	}
	return strings.Join(parts, "；")
}

// buildReplanSection 构建重规划理由部分：本轮是被请求的重规划（监察者纠偏、任务目标
// 调整等），理由逐条列出。常规规划返回空串。
func buildReplanSection(reasons []string) string {
	if len(reasons) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## 本轮是重规划，理由\n")
	for _, r := range reasons {
		fmt.Fprintf(&sb, "- %s\n", r)
	}
	sb.WriteString("\n")
	return sb.String()
}

// actionBudgetLine 是动作预算在摘要与进展评估里的同一句话：只在设了上限时才有（0 = 不限）。used
// 是执行过的动作数（口径同动作预算的判定，见 explorationgraph.TaskStats.ExecutedActions）。
func actionBudgetLine(used, limit int) string {
	if limit <= 0 {
		return ""
	}
	return fmt.Sprintf("- 动作预算: 已用 %d / 上限 %d\n", used, limit)
}

// buildStatisticsSection 构建统计信息部分。跟进线索的动作是深挖（利用），不追线索的动作
// 是铺开对象面（探索）：两者各有多少、各有多少在办，如实摆出来；在办的动作分属几条路线
// 也一并摆出来——路线不到两条就是本轮要交代的事。设了动作预算时写出已用与上限：规划者据它
// 决定何时收口（用尽后系统不再派发新动作，见章程）。
func buildStatisticsSection(ctx *PlanningContext) string {
	var sb strings.Builder
	sb.WriteString("## 当前探索统计\n")
	fmt.Fprintf(&sb, "- 已完成动作: %d\n", len(ctx.CompletedActions))
	fmt.Fprintf(&sb, "- 进行中动作: %d\n", len(ctx.PendingActions))
	fmt.Fprintf(&sb, "- 已坐实结果: %d\n", len(ctx.Results))
	sb.WriteString(actionBudgetLine(ctx.Stats.ExecutedActions, ctx.ActionBudget))
	if len(ctx.PendingActions) > 0 {
		lines := make(map[string]bool)
		for _, action := range ctx.PendingActions {
			lines[ctx.lineOf(action.ID, "")] = true
		}
		fmt.Fprintf(&sb, "- 在办动作分属的路线: %d 条\n", len(lines))
	}
	following, exploring := 0, 0
	followingInFlight, exploringInFlight := 0, 0
	count := func(action explorationgraph.Node) {
		if ctx.claiming[action.ID] {
			following++
		} else {
			exploring++
		}
	}
	for _, group := range [][]explorationgraph.Node{ctx.CompletedActions, ctx.ExhaustedActions, ctx.FailedActions, ctx.AbortedActions, ctx.RejectedActions} {
		for _, action := range group {
			count(action)
		}
	}
	for _, action := range ctx.PendingActions {
		count(action)
		if ctx.claiming[action.ID] {
			followingInFlight++
		} else {
			exploringInFlight++
		}
	}
	fmt.Fprintf(&sb, "- 跟进线索的动作（深挖）: %d（在办 %d）\n", following, followingInFlight)
	fmt.Fprintf(&sb, "- 不追线索的动作（铺开对象面）: %d（在办 %d）\n", exploring, exploringInFlight)
	sb.WriteString("\n")
	return sb.String()
}

// ── 渲染预算 ─────────────────────────────────────────────────────────
// 规划 prompt 是 planner ReAct 的首条输入，其体量必须有界：探索图只增不减，
// 长任务下全量渲染会无界增长直至撞上长度校验哨兵弄死整轮规划。预算分两层：各段
// 自己的名额（终态动作与已关闭的线索只逐条渲染尾部，对象清单类事实合计留最新的
// 若干条，见 buildFactsSection）之外，整份摘要另有总预算（fitPrompt）——装不下时
// 所有背景段按实际占用一起等比收紧，包括这里全量渲染的三类事实。待深挖的线索、
// 在办的工作与已确认发现是规划的直接输入，不参与折叠。确定性渲染，无 LLM 参与、
// 不可能失败；折叠处以显式文字留痕（不静默）。

const (
	// actionFoldLimit 是终态动作（completed/failed/aborted）逐条渲染的上限。
	actionFoldLimit = 30
	// closedLeadFoldLimit 是已关闭的线索逐条渲染的上限。
	closedLeadFoldLimit = 30
	// closedDirectionFoldLimit 是已关闭的方向逐条渲染的上限。
	closedDirectionFoldLimit = 30
	// inventoryRenderLimit 是对象清单类事实（entity / note）合计逐条渲染的上限，只留
	// 最新的这些；其余三类不占这个名额，全量渲染（见 buildFactsSection）。
	inventoryRenderLimit = 60
	// prompt 内嵌文本的钳长（rune）。
	actionClampRunes  = 300
	resultClampRunes  = 600
	factClampRunes    = 400
	reasonClampRunes  = 200
	historyClampRunes = 600
	// leadPartClampRunes 是线索三样（下一步、要弄清、能换来什么）各自的钳长（rune）。
	leadPartClampRunes = 120
)

// foldTail 把按时间先后排列的序列拆成「逐条渲染的尾部」与被折叠的更早条数。
func foldTail[T any](items []T, limit int) (shown []T, foldedTotal int) {
	if len(items) <= limit {
		return items, 0
	}
	cut := len(items) - limit
	return items[cut:], cut
}

// foldTerminalActions 把终态动作序列拆成「逐条渲染的尾部」与被折叠的更早条数。
func foldTerminalActions(actions []explorationgraph.Node) (shown []explorationgraph.Node, foldedTotal int) {
	return foldTail(actions, actionFoldLimit)
}

// foldLine 渲染折叠计数行。
func foldLine(label string, total int) string {
	if total == 0 {
		return ""
	}
	return fmt.Sprintf("- （更早的 %d 条%s已折叠）\n", total, label)
}

// actionTag 是动作行的状态标记，用户指派的动作附上来源（规划者据此知道哪些是用户直接要求的）。
func actionTag(state string, n explorationgraph.Node) string {
	if n.SourceType == explorationgraph.SourceUser {
		return "[" + state + "·用户指派]"
	}
	return "[" + state + "]"
}

// actionInstruction 读动作指令并钳长。
func actionInstruction(n explorationgraph.Node) string {
	var a struct {
		Instruction string `json:"instruction"`
	}
	if err := json.Unmarshal(n.Content, &a); err != nil {
		return "（解析失败）"
	}
	return textx.TruncateRunes(a.Instruction, actionClampRunes, "…（截断）")
}

// buildCompletedActionsSection 构建已完成工作部分（尾部逐条 + 更早折叠）。
func buildCompletedActionsSection(actions []explorationgraph.Node) string {
	var sb strings.Builder
	sb.WriteString("## 已完成的工作\n")
	if len(actions) == 0 {
		sb.WriteString("（尚未完成任何操作）\n\n")
		return sb.String()
	}
	shown, total := foldTerminalActions(actions)
	sb.WriteString(foldLine("已完成动作", total))
	for _, action := range shown {
		fmt.Fprintf(&sb, "- %s [ID: %s] %s\n", actionTag("完成", action), action.ID, actionInstruction(action))
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildPendingActionsSection 构建进行中工作部分（规划的直接输入，全量逐条）。
func buildPendingActionsSection(ctx *PlanningContext) string {
	if len(ctx.PendingActions) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("## 进行中的工作\n")
	for _, action := range ctx.PendingActions {
		state := "进行中"
		if action.State != nil && *action.State == explorationgraph.StateAwaitingApproval {
			state = "等人批准"
		}
		fmt.Fprintf(&sb, "- %s", actionTag(state, action))
		fmt.Fprintf(&sb, " [ID: %s] %s\n", action.ID, actionInstruction(action))
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildExhaustedActionsSection 构建没做完的动作：迭代预算耗尽时还有产出但没收敛——它们既不是
// 完成也不是失败，看不见它们，规划者会把没做完的当成做完了。尾部逐条 + 更早折叠。
func buildExhaustedActionsSection(actions []explorationgraph.Node) string {
	if len(actions) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## 没做完的动作（迭代预算耗尽：有产出但没推进到结论）\n")
	shown, total := foldTerminalActions(actions)
	sb.WriteString(foldLine("没做完的动作", total))
	for _, action := range shown {
		fmt.Fprintf(&sb, "- %s [ID: %s] %s\n", actionTag("没做完", action), action.ID, actionInstruction(action))
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildFailedActionsSection 构建失败尝试部分（尾部逐条 + 更早折叠）。
func buildFailedActionsSection(actions []explorationgraph.Node) string {
	if len(actions) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("## 失败的尝试\n")
	shown, total := foldTerminalActions(actions)
	sb.WriteString(foldLine("失败动作", total))
	for _, action := range shown {
		fmt.Fprintf(&sb, "- %s [ID: %s] %s（原因：%s）\n", actionTag("失败", action), action.ID, actionInstruction(action), stateReason(action, "未知原因"))
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildRejectedActionsSection 构建已否决部分：监察者或用户判定不该做的动作，连同否决方
// 与原因呈现，规划者据此不再派等效方向（否则否决的反馈回路断一半）。尾部逐条 + 更早折叠。
func buildRejectedActionsSection(actions []explorationgraph.Node) string {
	if len(actions) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("## 已否决的动作（监察者或用户判定这一步不该做）\n")
	shown, total := foldTerminalActions(actions)
	sb.WriteString(foldLine("已否决动作", total))
	for _, action := range shown {
		fmt.Fprintf(&sb, "- [已否决·%s] [ID: %s] %s（理由：%s）\n",
			rejecterLabel(action.RejectedBy()), action.ID, actionInstruction(action), stateReason(action, "未注明"))
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildAbortedActionsSection 构建已中止部分：任务收口或目标调整时没做完就被收回的动作。
// 中止不含对错判断——与当前目标相关的可以重新提出。尾部逐条 + 更早折叠。
func buildAbortedActionsSection(actions []explorationgraph.Node) string {
	if len(actions) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("## 已中止的动作（未执行完即被收回，不含对错判断）\n")
	shown, total := foldTerminalActions(actions)
	sb.WriteString(foldLine("已中止动作", total))
	for _, action := range shown {
		fmt.Fprintf(&sb, "- %s [ID: %s] %s（原因：%s）\n", actionTag("已中止", action), action.ID, actionInstruction(action), stateReason(action, "未注明"))
	}
	sb.WriteString("\n")
	return sb.String()
}

// rejecterLabel 是否决方的中文称谓（用户的否决是权威决定，规划者需要分辨）。
func rejecterLabel(by explorationgraph.SourceType) string {
	switch by {
	case explorationgraph.SourceUser:
		return "用户"
	case explorationgraph.SourceMonitor:
		return "监察者"
	default:
		return "未知"
	}
}

// stateReason 返回动作的状态原因（缺失时用 fallback）。
func stateReason(action explorationgraph.Node, fallback string) string {
	if action.StateReason != nil && *action.StateReason != "" {
		return *action.StateReason
	}
	return fallback
}

// buildResultsSection 构建已确认发现部分：按陈述去重（同义重复的判定
// 不重复占视野），逐条钳长。
func buildResultsSection(results []explorationgraph.Node) string {
	if len(results) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("## 已坐实的结果\n")
	seen := make(map[string]bool, len(results))
	for _, result := range results {
		var r struct {
			Statement string `json:"statement"`
		}
		if err := json.Unmarshal(result.Content, &r); err != nil {
			fmt.Fprintf(&sb, "- (解析失败: %v)\n", err)
			continue
		}
		if seen[r.Statement] {
			continue
		}
		seen[r.Statement] = true
		// ID 必须展示：新动作的 triggered_by 因果声明引用它（发现滋生动作）。
		fmt.Fprintf(&sb, "- [%s] %s\n", result.ID, textx.TruncateRunes(r.Statement, resultClampRunes, "…（截断）"))
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildOpenLeadsSection 构建待深挖的线索：执行者已探通、尚未推进到结论的路径，单列在
// 事实之前，带短号供动作认领。每条依次是它依据的事实、由图上推导的处境（挂了多久、几次
// 跟进而没做完、几次被否决）、执行者留下的三样——下一步做什么、走完要弄清什么、走通了能
// 换来什么。三样放在行尾：摘要极端超预算时从行尾缩写，线索的身份与处境留得住。同一陈述
// 的线索并成一行、短号都列出（没有哪条线索是看不见的）。
func buildOpenLeadsSection(ctx *PlanningContext) string {
	if len(ctx.OpenLeads) == 0 {
		return ""
	}
	now := ctx.now()

	var sb strings.Builder
	sb.WriteString("## 待深挖的线索（执行者已探通、尚未推进到结论）\n")
	emitted := make(map[string]bool, len(ctx.OpenLeads))
	for _, lead := range ctx.OpenLeads {
		if emitted[lead.Statement] {
			continue
		}
		emitted[lead.Statement] = true

		handles := make([]string, 0, 1)
		statuses := make([]string, 0, 1)
		for j, sibling := range ctx.OpenLeads {
			if sibling.Statement != lead.Statement {
				continue
			}
			handles = append(handles, ordinal(leadPrefix, j))
			statuses = append(statuses, ctx.leadStatus(sibling, now))
		}
		fmt.Fprintf(&sb, "- [%s] %s", strings.Join(handles, "、"), textx.TruncateRunes(lead.Statement, factClampRunes, "…（截断）"))
		// 一行上各条线索处境相同时只写一遍，否则逐条标出短号。
		if first := statuses[0]; slices.IndexFunc(statuses, func(s string) bool { return s != first }) < 0 {
			writeParenthesized(&sb, first)
		} else {
			for k, status := range statuses {
				if k > 0 {
					sb.WriteString("；")
				} else {
					sb.WriteString("（")
				}
				fmt.Fprintf(&sb, "%s：%s", handles[k], status)
			}
			sb.WriteString("）")
		}
		writeLeadSpec(&sb, lead)
		sb.WriteString("\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

// writeLeadSpec 在一条线索后面写执行者留下的三样；线索成为结构化字段之前落图的没有这三样，
// 什么都不写。
func writeLeadSpec(sb *strings.Builder, lead OpenLead) {
	if lead.Next == "" && lead.Question == "" && lead.Potential == "" {
		return
	}
	clamp := func(text string) string { return textx.TruncateRunes(text, leadPartClampRunes, "…（截断）") }
	sb.WriteString(" → ")
	switch {
	case lead.Next != "" && lead.Question != "" && lead.Potential != "":
		fmt.Fprintf(sb, "下一步：%s；弄清：%s；换来：%s", clamp(lead.Next), clamp(lead.Question), clamp(lead.Potential))
	default:
		// 不该出现（写入时三样齐备才成线索）；如实列出有的，缺的不编
		if lead.Next != "" {
			fmt.Fprintf(sb, "下一步：%s", clamp(lead.Next))
		}
		if lead.Question != "" {
			fmt.Fprintf(sb, "弄清：%s", clamp(lead.Question))
		}
		if lead.Potential != "" {
			fmt.Fprintf(sb, "换来：%s", clamp(lead.Potential))
		}
	}
}

// writeParenthesized 写一段括注；段为空就不写括号。
func writeParenthesized(sb *strings.Builder, text string) {
	if text != "" {
		sb.WriteString("（" + text + "）")
	}
}

// now 是读取图面的时刻；没有记下时取当前时间。
func (c *PlanningContext) now() time.Time {
	if c.Now.IsZero() {
		return time.Now()
	}
	return c.Now
}

// leadStatus 陈述一条待深挖线索由图上推导的处境，各项之间用「；」分开；没有的不写。
func (ctx *PlanningContext) leadStatus(lead OpenLead, now time.Time) string {
	parts := make([]string, 0, 6)
	parts = append(parts, agePhrase(lead.CreatedAt, now, "挂"))
	if lead.Truncated > 0 {
		parts = append(parts, fmt.Sprintf("没做完 %d 次", lead.Truncated))
	}
	if lead.TruncationStreak >= 2 {
		parts = append(parts, fmt.Sprintf("连续没做完 %d 次", lead.TruncationStreak))
	}
	if lead.Faults > 0 {
		parts = append(parts, fmt.Sprintf("执行故障 %d 次", lead.Faults))
	}
	if lead.Progressed > 0 {
		parts = append(parts, fmt.Sprintf("跟进过 %d 次、推进了但没到结论", lead.Progressed))
	}
	if lead.Vetoes > 0 {
		parts = append(parts, fmt.Sprintf("被否决 %d 次：%s", lead.Vetoes,
			textx.TruncateRunes(lead.LastVetoReason, reasonClampRunes, "…（截断）")))
	}
	if note := ctx.objectionNote(lead.ID); note != "" {
		parts = append(parts, note)
	}
	return strings.Join(parts, "；")
}

// objectionNote 陈述复核方对收尾（id 是根目标）、一条线索或一个方向的异议；没有时为空串。看过
// 回应仍不同意的写明：再提出时带着这条异议落定，不再复核。
func (ctx *PlanningContext) objectionNote(id string) string {
	o, ok := ctx.Objections[id]
	if !ok || id == "" {
		return ""
	}
	what := "关闭"
	if id == ctx.RootID {
		what = "收尾"
	}
	reason := textx.TruncateRunes(o.Reason, reasonClampRunes, "…（截断）")
	if o.Answered {
		return "监察者看过你的回应仍不同意" + what + "：" + reason + "（再" + what + "时带着这条异议落定）"
	}
	return "监察者不同意" + what + "：" + reason
}

// agePhrase 说出一道线索或一个方向自出现以来过了多久（「已挂不到 1 分钟」「已提出 1 小时 20 分钟」）。
func agePhrase(from, now time.Time, verb string) string {
	if now.Sub(from) < time.Minute {
		return "已" + verb + "不到 1 分钟"
	}
	return "已" + verb + " " + span(now.Sub(from))
}

// ago 说出一个时刻距今多久（「3 分钟前」）。
func ago(at, now time.Time) string {
	return span(now.Sub(at)) + "前"
}

// span 把一段时长说成「不到 1 分钟」「12 分钟」「1 小时 20 分钟」；负值按不到 1 分钟。
func span(d time.Duration) string {
	minutes := int(d.Minutes())
	switch {
	case minutes < 1:
		return "不到 1 分钟"
	case minutes < 60:
		return fmt.Sprintf("%d 分钟", minutes)
	default:
		return fmt.Sprintf("%d 小时 %d 分钟", minutes/60, minutes%60)
	}
}

// buildClosedDirectionsSection 构建已关闭的方向，带着类别与原因：规划者据此不再重提同一条
// 路线——路真的还值得走，可以另立一个说得清为什么的方向。它们只增不减，尾部逐条渲染、
// 更早的折叠成计数行（与已关闭的线索同一口径）。
func buildClosedDirectionsSection(directions []explorationgraph.Direction) string {
	if len(directions) == 0 {
		return ""
	}
	shown, folded := foldTail(directions, closedDirectionFoldLimit)
	var sb strings.Builder
	sb.WriteString("## 已关闭的方向\n")
	sb.WriteString(foldLine("已关闭的方向", folded))
	for _, d := range shown {
		line, reason := directionClosureLabel(d.Closure.Kind), d.Closure.Reason
		if reason != "" {
			line += "：" + textx.TruncateRunes(reason, reasonClampRunes, "…（截断）")
		}
		fmt.Fprintf(&sb, "- %s（%s）\n", textx.TruncateRunes(objectiveDescription(d.Node), factClampRunes, "…（截断）"), line)
	}
	sb.WriteString("\n")
	return sb.String()
}

// objectiveDescription 返回目标描述（缺失时回落为 ID）。
func objectiveDescription(obj explorationgraph.Node) string {
	if goal := obj.Goal(); goal != "" {
		return goal
	}
	return obj.ID
}

// buildClosedLeadsSection 构建已关闭的线索，带着关闭原因：规划者据此不再推进它们——路真的
// 还通，会有新的线索重新出现。它们只增不减，尾部逐条渲染、更早的折叠成计数行（与终态
// 动作同一口径）。
func buildClosedLeadsSection(leads []ClosedLead) string {
	if len(leads) == 0 {
		return ""
	}
	shown, folded := foldTail(leads, closedLeadFoldLimit)
	var sb strings.Builder
	sb.WriteString("## 已关闭的线索\n")
	sb.WriteString(foldLine("已关闭的线索", folded))
	for _, lead := range shown {
		line := closureLabel(lead.Kind)
		if lead.Reason != "" {
			line += "：" + textx.TruncateRunes(lead.Reason, reasonClampRunes, "…（截断）")
		}
		fmt.Fprintf(&sb, "- %s（%s）\n", textx.TruncateRunes(lead.Statement, factClampRunes, "…（截断）"), line)
	}
	sb.WriteString("\n")
	return sb.String()
}

// inventoryFactCategories 是对象清单类的事实类别：说明「有什么」，侦查期产出最多。
// 写指令时逐字要用的是另外三类（怎么进入 / 怎么连接 / 怎么反应）。
var inventoryFactCategories = []explorationgraph.ObservationCategory{
	explorationgraph.CategoryEntity,
	explorationgraph.CategoryNote,
}

// buildFactsSection 构建已确认事实部分——规划基底。每条带短号（F…），更正事实时按短号引用。
// 事实由产出它的动作背书（写入即成立），怎样利用由章程说明；执行者报告「与前提不符」的，
// 把那条前提的文字标在行上——是哪条事实要更正，由规划者对照认定。
func buildFactsSection(ctx *PlanningContext) string {
	if len(ctx.Facts) == 0 && ctx.FactsFolded == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## 已确认的事实\n")
	if ctx.FactsFolded > 0 {
		fmt.Fprintf(&sb, "- （另有 %d 条较早的对象类事实未逐条列出，需要时用 graph_read 深挖）\n", ctx.FactsFolded)
	}
	if len(ctx.Facts) == 0 {
		sb.WriteString("\n")
		return sb.String()
	}
	lastCategory := explorationgraph.ObservationCategory("")
	for i, fact := range ctx.Facts {
		if category := factCategory(fact); category != lastCategory {
			fmt.Fprintf(&sb, "### %s\n", factCategoryHeadings[category])
			lastCategory = category
		}
		fmt.Fprintf(&sb, "- [%s] %s", ordinal(factPrefix, i), textx.TruncateRunes(fact.Statement(), factClampRunes, "…（截断）"))
		// 与前提不符的标记放在行尾：摘要极端超预算时从行尾缩写，短号与陈述留得住。
		if note := fact.OverturnedNote(); note != "" {
			fmt.Fprintf(&sb, "（%s）", note)
		}
		sb.WriteString("\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildCorrectedFactsSection 构建已被更正的事实：旧陈述不再成立，带着更正它的事实与理由。规划者
// 据此不再依据旧陈述——取而代之的那条仍在「已确认的事实」里。它们只增不减，尾部逐条渲染、
// 更早的折叠成计数行（与已关闭的线索同一口径）。
func buildCorrectedFactsSection(facts []CorrectedFact) string {
	if len(facts) == 0 {
		return ""
	}
	shown, folded := foldTail(facts, closedLeadFoldLimit)
	var sb strings.Builder
	sb.WriteString("## 已被更正的事实（旧陈述不再成立，不要再作依据）\n")
	sb.WriteString(foldLine("已被更正的事实", folded))
	for _, fact := range shown {
		fmt.Fprintf(&sb, "- %s（已被更正：%s", textx.TruncateRunes(fact.Statement, factClampRunes, "…（截断）"),
			textx.TruncateRunes(fact.By, factClampRunes, "…（截断）"))
		if reason := strings.TrimSpace(fact.Reason); reason != "" {
			fmt.Fprintf(&sb, "；理由：%s", textx.TruncateRunes(reason, reasonClampRunes, "…（截断）"))
		}
		sb.WriteString("）\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

// factCategory 返回事实在规划提示里的类别：归不了已知类别的记入「其他」。
func factCategory(fact explorationgraph.Node) explorationgraph.ObservationCategory {
	if _, known := factCategoryHeadings[fact.Category()]; !known {
		return explorationgraph.CategoryNote
	}
	return fact.Category()
}

// indexFacts 从任务的全部事实里挑出摘要逐条列出的那些：按陈述全文去重（同文只留最新的一条），
// 对象清单类合计只留最新的 inventoryRenderLimit 条，再按类别分组、组内近者在前——短号按这个
// 顺序编（第 i 个是 F{i+1}）。返回列出的那些与被折叠的条数。
//
// 去重按陈述全文：陈述完全相同的事实说的是同一件事；只按截断后的文本去重，会把开头相同、
// 后半不同的两条事实错并成一条，被并掉的那条就此从规划者眼前消失。
//
// 逐条渲染的名额只分给对象清单类：它们说明「有什么」，侦查期产出最多，更早的折叠成计数行、
// 细节经 graph_read 按需读。另外三类（怎么进入 / 怎么连接 / 怎么反应）不占这个名额，全量渲染。
func indexFacts(all []explorationgraph.Node) (listed []explorationgraph.Node, folded int) {
	if len(all) == 0 {
		return nil, 0
	}
	// 新旧按创建时刻定，不依赖传入的顺序；自最新向回收纳，同文只留最新的一条。
	ordered := slices.Clone(all)
	slices.SortStableFunc(ordered, func(a, b explorationgraph.Node) int { return a.CreatedAt.Compare(b.CreatedAt) })
	dedup := make([]explorationgraph.Node, 0, len(ordered))
	seen := make(map[string]bool, len(ordered))
	for i := len(ordered) - 1; i >= 0; i-- {
		statement := ordered[i].Statement()
		if statement == "" || seen[statement] {
			continue
		}
		seen[statement] = true
		dedup = append(dedup, ordered[i])
	}

	// 对象清单类的名额在 dedup 上取：它是跨类别的新旧序，两个类别合起来留最新的。分桶之后再取
	// 就只剩桶内先后，一类会把另一类更近的挤掉。dedup 新的在前，转成时间序才能截尾部。
	inventory := make([]explorationgraph.Node, 0, len(dedup))
	for i := len(dedup) - 1; i >= 0; i-- {
		if slices.Contains(inventoryFactCategories, factCategory(dedup[i])) {
			inventory = append(inventory, dedup[i])
		}
	}
	shown, inventoryFolded := foldTail(inventory, inventoryRenderLimit)
	kept := make(map[string]bool, len(shown))
	for _, fact := range shown {
		kept[fact.ID] = true
	}

	// 按类别分桶（桶内近者在前）；被折叠的对象清单类事实不再逐条渲染。
	listed = make([]explorationgraph.Node, 0, len(dedup))
	for _, category := range explorationgraph.FactCategories {
		for _, fact := range dedup {
			if factCategory(fact) == category && (kept[fact.ID] || !slices.Contains(inventoryFactCategories, category)) {
				listed = append(listed, fact)
			}
		}
	}
	return listed, inventoryFolded
}

// factCategoryHeadings 是事实各类别在规划提示里的标题（与 FactCategories 一一对应）。
var factCategoryHeadings = map[explorationgraph.ObservationCategory]string{
	explorationgraph.CategoryEntity:    "有什么（对象与属性）",
	explorationgraph.CategoryAccess:    "怎么进入（入口、认证与凭据）",
	explorationgraph.CategoryStructure: "怎么连接（关系与布局）",
	explorationgraph.CategoryBehavior:  "怎么反应（处理机制与限制）",
	explorationgraph.CategoryNote:      "其他",
}

// refuteReasonHint 陈述反驳原因的含义：证据没拿到（配方或上下文问题）与证据到了但主张不
// 成立是两回事，规划者据此决定换配方再试还是放弃方向（处置写在章程里）。原因字面量与
// evaluator 包的 refute_reason 常量一致（metadata JSON 契约）。
func refuteReasonHint(reason string) string {
	switch reason {
	case evaluator.RefuteNotReproducible:
		return "（not_reproducible：没取得主张成立的证据——复现不出、证据不足或受外部干扰，主张未被否定）"
	case evaluator.RefuteInvalidRecipe:
		return "（invalid_recipe：配方损坏——配方形状不对，复现无从进行，主张连同配方没有成立）"
	case evaluator.RefuteAssertNotDiscriminative:
		return "（assert_not_discriminative：断言无鉴别力——它在正常情况下也会成立，配方构不成证据）"
	case evaluator.RefuteClaimInvalid:
		return "（claim_invalid：证据已取得，但不支持主张）"
	default:
		return "（经复现门判定不成立）"
	}
}

// inconclusiveReasonHint 陈述无定论的原因：主张没有被检验，既不是真也不是假——评估环节没跑通的
// 可以原方向重新报告；验证要做的一步被人驳回的不行（处置写在章程里）。原因字面量与节点 metadata
// 的 inconclusive_reason 一致。
func inconclusiveReasonHint(reason string) string {
	switch reason {
	case evaluator.InconclusiveJudgeUnavailable:
		return "（judge_unavailable：评估环节没跑通）"
	case explorationgraph.InconclusiveNotApproved:
		return "（not_approved：人驳回了验证要做的一步）"
	default:
		return "（没有被检验）"
	}
}

// buildInconclusiveHypothesesSection 构建无定论假设部分：主张没被检验就出圈（含原因与人的理由）。
func buildInconclusiveHypothesesSection(hypotheses []InconclusiveHypothesis) string {
	if len(hypotheses) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## 无定论的假设（主张没有被检验，既不是真也不是假）\n")
	seen := make(map[string]bool, len(hypotheses))
	for _, h := range hypotheses {
		st := textx.TruncateRunes(h.Statement, historyClampRunes, "…（截断）")
		if seen[st] {
			continue
		}
		seen[st] = true
		fmt.Fprintf(&sb, "- %s %s", st, inconclusiveReasonHint(h.Reason))
		if detail := strings.TrimSpace(h.Detail); detail != "" {
			sb.WriteString("；说明：" + textx.TruncateRunes(detail, historyClampRunes, "…（截断）"))
		}
		sb.WriteString("\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildPendingHypothesesSection 构建待验证假设部分：已上报、正在复现门里验证的主张陈述
// （按陈述去重）。怎样对待它们由章程说明。
func buildPendingHypothesesSection(statements []string) string {
	if len(statements) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## 待验证的假设（复现门验证中）\n")
	seen := make(map[string]bool, len(statements))
	for _, s := range statements {
		st := textx.TruncateRunes(s, historyClampRunes, "…（截断）")
		if seen[st] {
			continue
		}
		seen[st] = true
		fmt.Fprintf(&sb, "- %s\n", st)
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildRefutedHypothesesSection 构建已证伪假设部分（含反驳原因分类与评估者的理由）
func buildRefutedHypothesesSection(hypotheses []RefutedHypothesis) string {
	if len(hypotheses) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("## 已被证伪的假设（复现门判定）\n")
	seen := make(map[string]bool, len(hypotheses))
	for _, h := range hypotheses {
		st := textx.TruncateRunes(h.Statement, historyClampRunes, "…（截断）")
		if seen[st] {
			continue
		}
		seen[st] = true
		fmt.Fprintf(&sb, "- %s %s", st, refuteReasonHint(h.Reason))
		if detail := strings.TrimSpace(h.Detail); detail != "" {
			sb.WriteString("；评估说明：" + textx.TruncateRunes(detail, historyClampRunes, "…（截断）"))
		}
		sb.WriteString("\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

// buildKnowledgeQueriesSection 列出本次运行已发出的知识库查询（每轮规划看不到前几轮的检索）。
func buildKnowledgeQueriesSection(queries []string) string {
	if len(queries) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## 本次运行已检索过的知识库查询\n")
	for _, q := range queries {
		fmt.Fprintf(&sb, "- %s\n", textx.TruncateRunes(q, historyClampRunes, "…（截断）"))
	}
	sb.WriteString("\n")
	return sb.String()
}
