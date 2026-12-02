package planner

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/framework/runtime"
	plannercontract "github.com/V3teran/liusha/internal/planner/contract"
)

// 规划者的两本账：线索（深度，见 lead_accounting.go）与方向（广度，见 direction_accounting.go）。
// 每一轮，清单里的每一项都要被交代一次——开了的条目每轮都占规划者的注意力，想不再为它
// 付注意力，只有推进它或关掉它两条路。交代不成立的地方原样列出，就着同一份对话追问一次。

// 短号：规划输入给进行中的方向、待深挖的线索编的短号（D1、L1）。模型按短号引用，不必
// 照抄 UUID；短号就是它在输入清单里的序号，规划输出按同一份清单解析。
const (
	directionPrefix = "D"
	leadPrefix      = "L"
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

// accountRound 统一核对一轮规划的两本账（线索 + 方向）与空转留待守卫：
// 图上既无在办动作与待验证假设，本轮又没有任何会改变图面的写入（没排动作、没立方向、没关闭
// 线索或方向），却把线索或方向标为 leave，会令图静止并触发收敛、把留待项直接丢掉。
func accountRound(taskID string, planCtx *PlanningContext, resp *PlanningResponse) (leadPlan, directionPlan, []planningProblem) {
	leads := accountLeads(planCtx, resp)
	directions := accountDirections(taskID, planCtx, resp)
	problems := slices.Concat(leads.problems, directions.problems)

	noGraphChange := len(resp.Actions) == 0 && len(leads.closings) == 0 &&
		len(directions.objectives) == 0 && len(directions.closings) == 0
	noInFlight := len(planCtx.PendingActions) == 0 && len(planCtx.PendingHypotheses) == 0
	if noGraphChange && noInFlight && (leads.left > 0 || directions.left > 0) {
		problems = append(problems, planningProblem{
			handle:  "leads/directions",
			message: "图上没有在办动作与待验证假设，本轮也没有排新动作或关闭任何事项，不能把线索或方向留待下一轮：请排动作推进、按类别关闭，或停止探索",
		})
	}
	return leads, directions, problems
}

// completeAccounting 就没有成立的交代，接着刚才的对话追问模型一次：它看得到自己上一版的
// 输出与全部图面，补全的代价只是再生成一次。只追问一次——追问失败、补全后仍不成立，都按
// 最后一份能解析的输出落图：成立的部分照常生效，没交代的线索本轮留待、方向照常开着，
// 这一轮规划不因此作废。本轮被取消时原样交还错误。
func (e *Engine) completeAccounting(
	ctx context.Context,
	provider llm.Provider,
	systemPrompt, taskID string,
	first *runtime.ReActResult,
	response *PlanningResponse,
	leads leadPlan,
	directions directionPlan,
	problems []planningProblem,
	planCtx *PlanningContext,
) (*PlanningResponse, *runtime.ReActResult, leadPlan, directionPlan, []planningProblem, error) {
	e.logger.Warn().Strs("problems", describeProblems(problems)).
		Msg("规划输出没有把线索与方向逐条交代完，追问一次")

	var onThoughtDelta, onThinkingDelta func(string)
	if e.thoughts != nil {
		onThoughtDelta, onThinkingDelta = e.thoughts.Delta, e.thoughts.ThinkingDelta
	}
	// 追问不带工具：它要的都在刚才的对话里。ReActConfig.SystemPrompt 会排到初始历史之后，
	// 所以系统提示直接放进历史、排在最前（见 followUpHistory）。
	followUp := runtime.NewReActRuntime()
	next, err := followUp.Run(ctx, &runtime.ReActConfig{
		Objective:             accountingFollowUp(problems),
		LLMProvider:           provider,
		MaxIterations:         e.maxIt,
		InitialHistory:        followUpHistory(first.MessageHistory, systemPrompt),
		OnThoughtDelta:        onThoughtDelta,
		OnThinkingDelta:       onThinkingDelta,
		MessageModifierChain:  runtime.NewCompactionChain(e.contextBudget(ctx), "planner", e.distiller, e.compactionTimeouts),
		ToolOutputWindowBytes: e.toolOutputWindowBytes,
		OutputFormatPrompt:    "你是规划者（Planner），需要输出下一批要执行的Action。",
		OutputFormatSchema:    plannercontract.Text,
		OutputCheck:           planningOutputCheck,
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
	if !nudged.ShouldContinue {
		return nudged, first, leadPlan{}, directionPlan{}, nil, nil
	}
	nextLeads, nextDirections, nextProblems := accountRound(taskID, planCtx, nudged)
	return nudged, first, nextLeads, nextDirections, nextProblems, nil
}

// accountingFollowUp 是追问的输入：交代上的问题逐条列出，并指回输出契约——格式只在契约里。
func accountingFollowUp(problems []planningProblem) string {
	var b strings.Builder
	b.WriteString("上一版规划还有没交代完的地方：待深挖的线索与进行中的方向要逐条交代，在办与新排的动作都在同一条路线上时要写明原因。")
	b.WriteString("按「输出契约」重新输出完整的规划 JSON（不是只补差额）：\n")
	for _, problem := range problems {
		fmt.Fprintf(&b, "- %s：%s\n", problem.handle, problem.message)
	}
	return b.String()
}

// followUpHistory 是追问的初始消息历史：系统提示仍在最前（沿用第一轮实际发出去的那一份，
// 压缩过的也是它），随后是第一轮的全部往来。
func followUpHistory(history []llm.Message, systemPrompt string) []llm.Message {
	out := make([]llm.Message, 0, len(history)+1)
	for _, m := range history {
		if m.Role == llm.RoleSystem {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		out = append(out, llm.Message{Role: llm.RoleSystem, Content: systemPrompt})
	}
	for _, m := range history {
		if m.Role != llm.RoleSystem {
			out = append(out, m)
		}
	}
	return out
}

// absorb 把追问这次运行的用量与耗时并进首轮：时间线上这一轮的用量与「等了多久」是两次
// 生成之和。
func absorb(round, extra *runtime.ReActResult) {
	round.Usage = round.Usage.Add(extra.Usage)
	round.ElapsedMs += extra.ElapsedMs
	round.Iterations += extra.Iterations
}
