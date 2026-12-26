package runtime

import (
	"context"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// completeForced 执行收尾的 LLM 调用，输出没写完时自适应重试。
//
// 收尾调用的输入是整轮消息历史（含全部思考块），扩展思考对新预算的消耗随
// 历史长度增长——固定预算下「思考吃满、正文被截断」是确定性失败，同预算
// 重试没有意义。这里按 2× 逐次放大输出预算，并在重试间注入纠偏指令、如实说明
// 上一次为什么没写完。三次都没写完时返回最后一次响应与错误（响应的正文可能为空）；调用失败时
// 返回零值响应与错误。
//
// 预算只有一个上界：provider 配置的单次最大输出（Router 标在 provider 上，llm.OutputLimitOf）。
// 调用方给了更小的预算（如判定的 1500）从它起、翻倍放大到这个上界；没给就按它——收尾不该
// 比常规调用更容易被截断。两者都没有（没经 Router 的 provider，如测试替身）就不设预算，
// 走模型配置。运行时不另设固定封顶：缺省只有一个出处，不在这里再放一个数。
func (r *reactRuntime) completeForced(
	ctx context.Context,
	config *ReActConfig,
	result *ReActResult,
	ask string,
) (llm.Response, error) {
	// 出站请求统一受预算治理：收尾调用前同样过修改链并写回（与 callLLM 的
	// 检查点语义同源）——历史以收敛基座进入收尾，重试注入的纠偏消息不会在
	// 未治理的历史上连续叠加（强制收尾是唯一绕过 callLLM 的出站点，不能成为
	// 预算治理的旁路）。
	if config.MessageModifierChain != nil {
		converged, err := config.MessageModifierChain.Apply(ctx, result.MessageHistory)
		if err != nil {
			return llm.Response{}, fmt.Errorf("message modifier chain failed: %w", err)
		}
		result.MessageHistory = converged
	}

	limit := llm.OutputLimitOf(config.LLMProvider)
	budget, ceiling := limit, max(limit, config.MaxTokens)
	if config.MaxTokens > 0 {
		budget = config.MaxTokens
	}
	const (
		emptyDraft     = "正文为空——生成被截断"
		truncatedDraft = "达到输出上限被截断，没有写完，请精简说明文字"
	)
	incomplete := emptyDraft // 上一版没写完的原因，写在重试请求的开头
	var last llm.Response
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			budget = min(budget*2, ceiling)
			result.AddUserMessage("（上一条输出" + incomplete + "。" + ask + "，不要输出思考过程）")
		}
		request := llm.Request{
			Messages:  result.MessageHistory,
			MaxTokens: budget,
		}
		if config.Temperature > 0 {
			t := config.Temperature
			request.Temperature = &t
		}
		resp, err := config.LLMProvider.Complete(ctx, request)
		if err != nil {
			return llm.Response{}, fmt.Errorf("forced output LLM call failed: %w", err)
		}
		result.Usage = result.Usage.Add(resp.Usage)
		check := forcedOutputCheck(config, resp)
		if strings.TrimSpace(resp.Content) != "" && check != OutputFailed {
			result.OutputCheck = check
			return resp, nil
		}
		if strings.TrimSpace(resp.Content) != "" {
			incomplete = truncatedDraft
		}
		last = resp
	}
	if strings.TrimSpace(last.Content) != "" {
		result.OutputCheck = OutputFailed
	}
	return last, fmt.Errorf("forced output 连续 3 次没有写完（输出预算 %d）", budget)
}

// 收尾只对被截断的非空输出做检查。未检查的重述稿不继承上一版的结论。
func forcedOutputCheck(config *ReActConfig, resp llm.Response) OutputCheckResult {
	if config.OutputCheck == nil || !llm.HitOutputLimit(resp.FinishReason) || strings.TrimSpace(resp.Content) == "" {
		return ""
	}
	if config.OutputCheck(resp.Content) != nil {
		return OutputFailed
	}
	return OutputPassed
}

// appendForcedResult 把强制收尾得到的正文落进消息历史（思考块随行，供多轮
// tool_use 规范回传）。
func appendForcedResult(result *ReActResult, resp llm.Response) {
	result.AddAssistantMessage(resp.Content, nil, resp.Thinking)
	result.FinalThinking = thinkingText(resp.Thinking)
}

// forceFinalAnswer 请模型再交一次终稿：why 说明为什么要（终稿没通过验收，或迭代已达上限；
// 为空时不说明），写在请求的开头。配了输出格式就按契约要——重申契约，模型交回的观察、判定、规划才取得
// 出来；没配就只要一份总结。得到的正文落进消息历史并成为终稿。
func (r *reactRuntime) forceFinalAnswer(
	ctx context.Context,
	config *ReActConfig,
	result *ReActResult,
	why string,
) error {
	var ask, retryWith string
	if config.wantsOutputFormat() {
		ask = config.OutputFormatPrompt
		if ask == "" {
			ask = "你刚才完成了任务，请按照以下格式输出："
		}
		if config.OutputFormatSchema != "" {
			ask += "\n\n" + config.OutputFormatSchema
		}
		ask += "\n\n要求：\n1. 必须是有效的JSON格式\n2. 基于你刚才执行的所有操作输出\n3. 不要再调用工具，立即输出JSON\n\n现在请输出："
		retryWith = "立即输出符合格式要求的 JSON"
	} else {
		ask = `请基于当前已收集的所有观察和执行结果，输出一个最终总结。

要求：
1. 使用 Final Answer: 开头标记最终答案
2. 总结你已经完成的工作和发现的关键信息
3. 如果任务未完全完成，说明原因和已完成的部分
4. 不要再调用任何工具

请立即输出最终总结。`
		retryWith = "输出最终总结"
	}
	// 收尾原因由 why 如实陈述——谎报「已达最大迭代次数」会污染下游推理：monitor 曾在
	// 总结里复述该假前提并据此给出交接建议。
	if why != "" {
		ask = why + "\n\n" + ask
	}
	result.AddUserMessage(ask)

	resp, err := r.completeForced(ctx, config, result, retryWith)
	if strings.TrimSpace(resp.Content) != "" {
		// 没写完的最后一份草稿也留下成为终稿：调用方按各自的解析兜底处理，不退回到更早
		// 那一版没通过验收的
		appendForcedResult(result, resp)
	}
	if err != nil {
		return fmt.Errorf("force final answer failed: %w", err)
	}
	return nil
}
