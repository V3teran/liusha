package planner

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/V3teran/liusha/internal/agentbase"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	plannercontract "github.com/V3teran/liusha/internal/planner/contract"
	"github.com/V3teran/liusha/internal/textx"
)

// 规划者的两本账：线索（深度，见 lead_accounting.go）与方向（广度，见 direction_accounting.go）。
// 每一轮，清单里的每一项都要被交代一次——开了的条目每轮都占规划者的注意力，想不再为它
// 付注意力，只有推进它或关掉它两条路。交代不成立的地方原样列出，就着同一份对话追问一次。

// 短号：规划输入给进行中的方向、待深挖的线索与列出的事实编的短号（D1、L1、F1）。模型按短号
// 引用，不必照抄 UUID；短号就是它在输入清单里的序号，规划输出按同一份清单解析。
const (
	directionPrefix = "D"
	leadPrefix      = "L"
	factPrefix      = "F"
)

func ordinal(prefix string, index int) string { return fmt.Sprintf("%s%d", prefix, index+1) }

// ordinalIndex 把短号解析成清单下标。前缀不分大小写：模型写 l2 与 L2 指同一条线索。
func ordinalIndex(prefix, handle string) (int, bool) {
	handle = strings.TrimSpace(handle)
	if len(handle) <= len(prefix) || !strings.EqualFold(handle[:len(prefix)], prefix) {
		return 0, false
	}
	n, err := strconv.Atoi(handle[len(prefix):])
	if err != nil || n < 1 {
		return 0, false
	}
	return n - 1, true
}

// canonical 是模型写的短号的规范写法（前缀大写）；不是这个前缀的短号时去空白后原样交回。
func canonical(prefix, handle string) string {
	if _, ok := ordinalIndex(prefix, handle); ok {
		return strings.ToUpper(strings.TrimSpace(handle))
	}
	return strings.TrimSpace(handle)
}

// planningProblem 是一处没有得到有效交代的说明：给模型补全，或落图时记日志。
type planningProblem struct {
	handle  string // 模型用的短号或字段名（引用了不存在的短号时是它写的那个）
	message string
}

// describeProblems 把交代上的问题列成给模型或日志看的一句话一条。
func describeProblems(problems []planningProblem) []string {
	out := make([]string, 0, len(problems))
	for _, problem := range problems {
		out = append(out, problem.handle+"："+problem.message)
	}
	return out
}

// admit 判定提案文本可否落图：非空且未见过则登记并放行（动作指令与新方向的描述各用一个
// 集合）。
func admit(seen map[string]bool, text string) (string, bool) {
	text = strings.TrimSpace(text)
	if text == "" || seen[text] {
		return text, false
	}
	seen[text] = true
	return text, true
}

// accountRound 统一核对一轮规划的两本账（线索 + 方向），再按这一轮的结论核对它们的去向：
//   - 收尾（should_continue=false）：不立方向、不排动作，开轮时的每一条线索与方向都关闭——
//     收尾不能带着没交代的事落定；
//   - 继续探索：「已无必要」不成立（它是对整个任务的结论），本轮也不能空转——图上没有别的
//     角色在推进的工作、本轮又没有任何会改变图面的写入（没排动作、没立方向、没关闭线索或方向、
//     没更正事实）时，把线索或方向留待只会让同一局面再规划一轮、再留待一轮：要么推进，要么关闭，
//     要么收尾；连可留待的都没有（也没有等人批准的事）时，「继续」而不排动作就是不经复核的
//     收尾——任务会就此收敛：要么排动作，要么收尾。
func accountRound(taskID string, planCtx *PlanningContext, resp *PlanningResponse) (leadPlan, directionPlan, []planningProblem) {
	leads := accountLeads(planCtx, resp)
	directions := accountDirections(taskID, planCtx, resp)
	problems := slices.Concat(leads.problems, directions.problems)
	for _, instruction := range planCtx.Duplicates {
		problems = append(problems, planningProblem{
			handle:  "actions",
			message: "「" + textx.TruncateRunes(instruction, 80, "…") + "」与已有动作的指令相同（或为空），不落图，它对线索的认领与所属方向随之落空：线索已被做过的动作覆盖就按 exhausted 关闭并引用那个动作，否则换成真正不同的一步",
		})
	}

	if !resp.ShouldContinue {
		if len(resp.Actions) > 0 || len(resp.NewDirections) > 0 {
			problems = append(problems, planningProblem{handle: "should_continue",
				message: "收尾时不能再排动作或立新方向：要继续就把 should_continue 写成 true"})
		}
		if leads.left > 0 || directions.left > 0 {
			problems = append(problems, planningProblem{handle: "leads/directions",
				message: "收尾时每一条待深挖的线索与进行中的方向都要关闭，不能留待"})
		}
		return leads, directions, problems
	}

	for _, moot := range slices.Concat(leads.moot, directions.moot) {
		problems = append(problems, planningProblem{handle: moot,
			message: "moot（已无必要）只在收尾时成立：继续探索时按别的类别关闭，或留待"})
	}
	noGraphChange := len(resp.Actions) == 0 && len(leads.closings) == 0 &&
		len(directions.objectives) == 0 && len(directions.closings) == 0 && planCtx.corrections.empty()
	if noGraphChange && !planCtx.Stats.Advancing() {
		switch {
		case leads.left > 0 || directions.left > 0:
			problems = append(problems, planningProblem{
				handle:  "leads/directions",
				message: "图上没有在办的动作与待验证的假设，本轮也没有排新动作或关闭任何事项，不能把线索或方向留待下一轮：排动作推进、按类别关闭，或者收尾（逐条关闭）",
			})
		case planCtx.Stats.AwaitingActions+planCtx.Stats.AwaitingHypotheses == 0:
			problems = append(problems, planningProblem{
				handle:  "should_continue",
				message: "图上没有在办的工作，也没有开着的线索与方向，本轮又不排动作：要么排动作继续探索，要么把 should_continue 写成 false 收尾",
			})
		}
	}
	return leads, directions, problems
}

// completeAccounting 就没有成立的交代，接着刚才的对话追问模型一次：它看得到自己上一版的
// 输出与全部图面，补全的代价只是再生成一次。只追问一次——追问失败、补全后仍不成立，都交还
// 最后一份能解析的输出与它的问题，由调用方决定这一轮能不能落图（见 Engine.Plan）。本轮被
// 取消时原样交还错误。graph 用来按当前图面核对补全后输出里的事实更正（没有更正时不读图）。
//
// 追问补的是同一份结论，算在同一轮里，用的是这一轮剩下的步数（agent.max_iterations 管的是
// 一轮，不是一次运行）：第一次推理已经把步数用完的，不再追问，按上一版落图。
func (e *Engine) completeAccounting(
	ctx context.Context,
	provider llm.Provider,
	systemPrompt, taskID string,
	graph *explorationgraph.Store,
	first *runtime.ReActResult,
	response *PlanningResponse,
	leads leadPlan,
	directions directionPlan,
	problems []planningProblem,
	planCtx *PlanningContext,
) (*PlanningResponse, *runtime.ReActResult, leadPlan, directionPlan, []planningProblem, error) {
	steps, ok := remainingSteps(e.maxIt, first.Iterations)
	if !ok {
		e.logger.Warn().Strs("problems", describeProblems(problems)).Int("steps", first.Iterations).
			Msg("规划输出没有把线索与方向逐条交代完，这一轮的步数已用完，不再追问，按上一版规划落图")
		return response, first, leads, directions, problems, nil
	}
	e.logger.Warn().Strs("problems", describeProblems(problems)).
		Msg("规划输出没有把线索与方向逐条交代完，追问一次")

	// 追问不带工具：它要的都在刚才的对话里。接着第一轮的对话、系统提示仍是这一份，追问
	// 作为新的用户消息接在后面。
	followUp := runtime.NewReActRuntime()
	next, err := followUp.Run(ctx, &runtime.ReActConfig{
		Objective:                  accountingFollowUp(problems),
		SystemPrompt:               systemPrompt,
		LLMProvider:                provider,
		MaxIterations:              steps,
		MaxConsecutiveToolFailures: agentbase.TuningOf(constants.AgentCodePlanner).MaxToolFailures,
		Temperature:                agentbase.TuningOf(constants.AgentCodePlanner).Temperature,
		InitialHistory:             first.MessageHistory,
		Narrator:                   e.narrator, // 讲述过程（nil = 不讲述）
		MessageModifierChain:       runtime.NewCompactionChain(agentbase.ContextBudget(provider, e.contextRatio, e.logger), constants.AgentCodePlanner, e.distiller, e.compactionTimeouts),
		ToolOutputWindowBytes:      e.toolOutputWindowBytes,
		OutputFormatPrompt:         "你是规划者（Planner），需要输出下一批要执行的Action。",
		OutputFormatSchema:         plannercontract.Text,
		OutputCheck:                planningOutputCheck,
	})
	if err != nil {
		if next != nil {
			absorb(first, next)
		}
		if ctx.Err() != nil {
			// 交还首轮的结果：调用方要拿它结束时间线上的这一轮
			return response, first, leads, directions, problems, err
		}
		e.logger.Warn().Err(err).Msg("追问交代失败，按上一版规划落图")
		return response, first, leads, directions, problems, nil
	}
	absorb(first, next)
	nudged, perr := e.parsePlanningResponse(next.FinalAnswer)
	if perr != nil {
		e.logger.Warn().Err(perr).Msg("追问后的规划输出不可解析，按上一版规划落图")
		return response, first, leads, directions, problems, nil
	}
	first.FinalAnswer, first.FinalThinking = next.FinalAnswer, next.FinalThinking
	planCtx.Duplicates = nil
	e.admitActions(nudged, planCtx)
	planCtx.corrections = e.resolveCorrections(ctx, graph, taskID, planCtx, nudged)
	nextLeads, nextDirections, nextProblems := accountRound(taskID, planCtx, nudged)
	return nudged, first, nextLeads, nextDirections, nextProblems, nil
}

// remainingSteps 是一轮里还能走的步数：上限 0（不限）时仍是不限；用完了 ok 为 false。
func remainingSteps(limit, used int) (steps int, ok bool) {
	if limit <= 0 {
		return 0, true
	}
	if used >= limit {
		return 0, false
	}
	return limit - used, true
}

// accountingFollowUp 是追问的输入：交代上的问题逐条列出，并指回输出契约——格式只在契约里。
func accountingFollowUp(problems []planningProblem) string {
	var b strings.Builder
	b.WriteString("上一版规划还有没交代完的地方：待深挖的线索与进行中的方向要逐条交代（收尾时逐条关闭），在办与新排的动作都在同一条路线上时要写明原因。")
	b.WriteString("按「输出契约」重新输出完整的规划 JSON（不是只补差额）：\n")
	for _, problem := range problems {
		fmt.Fprintf(&b, "- %s：%s\n", problem.handle, problem.message)
	}
	return b.String()
}

// absorb 把追问这次运行的用量与耗时并进首轮：时间线上这一轮的用量与「等了多久」是两次
// 生成之和。
func absorb(round, extra *runtime.ReActResult) {
	round.Usage = round.Usage.Add(extra.Usage)
	round.ElapsedMs += extra.ElapsedMs
	round.Iterations += extra.Iterations
}
