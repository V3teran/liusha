package runtime

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// 收尾路径（终稿没通过验收 → forceFinalAnswer）的 LLM 调用绕过 callLLM 直调
// Complete——其 usage 必须同样累进 ReActResult.Usage，否则时间线每步 chip 漏计
// （实测出现过整轮双 0 的空正文卡）。
func TestRun_ForcedOutputUsageAccumulates(t *testing.T) {
	provider := &recordingProvider{mockLLMProvider: mockLLMProvider{responses: []llm.Response{
		{
			// 迭代 1：模型自然停止，终稿是一段说明、没通过验收 → 触发收尾
			Content:  "先摸清对象面再深挖。",
			Usage:    llm.Usage{InTokens: 2802, OutTokens: 1487},
			Thinking: &llm.ThinkingBlock{Text: "长思考"},
		},
		{
			// 收尾调用：返回合格的终稿
			Content: `{"should_continue":false}`,
			Usage:   llm.Usage{InTokens: 4464, OutTokens: 2136},
		},
	}}}

	result, err := NewReActRuntime().Run(t.Context(), &ReActConfig{
		LLMProvider:        provider,
		MaxIterations:      3,
		Objective:          "hi",
		OutputFormatPrompt: "规划者",
		OutputCheck:        planCheck,
	})
	if err != nil {
		t.Fatalf("Run err: %v", err)
	}

	if got := result.Usage; got.InTokens != 2802+4464 || got.OutTokens != 1487+2136 {
		t.Fatalf("收尾调用的 usage 应累进 = %+v, want {7266 3623}", got)
	}
	if len(provider.requests) != 2 {
		t.Fatalf("应当是一次迭代加一次收尾 = 2 次调用, got %d", len(provider.requests))
	}
	if result.FinalAnswer != `{"should_continue":false}` {
		t.Fatalf("FinalAnswer = %q", result.FinalAnswer)
	}
}

// 迭代路径与收尾路径混合累计（工具迭代 + 末轮没通过验收 + 收尾）。
func TestRun_MixedIterationsAndForcedUsage(t *testing.T) {
	provider := &recordingProvider{mockLLMProvider: mockLLMProvider{responses: []llm.Response{
		{
			Content:   "先查一下",
			ToolCalls: []llm.ToolCall{{ID: "c1", Name: "probe", Arguments: json.RawMessage(`{}`)}},
			Usage:     llm.Usage{InTokens: 10, OutTokens: 4},
		},
		{
			// 末轮：自然停止但终稿没通过验收 → 收尾
			Content: "查完了。",
			Usage:   llm.Usage{InTokens: 20, OutTokens: 6},
		},
		{
			Content: `{"should_continue":true}`,
			Usage:   llm.Usage{InTokens: 30, OutTokens: 8},
		},
	}}}
	rt := NewReActRuntime()
	if err := rt.RegisterTool(&mockTool{name: "probe", description: "探测", handler: func(json.RawMessage) (any, error) {
		return "obs", nil
	}}); err != nil {
		t.Fatalf("注册工具: %v", err)
	}

	result, err := rt.Run(t.Context(), &ReActConfig{
		LLMProvider:        provider,
		MaxIterations:      5,
		Objective:          "hi",
		OutputFormatPrompt: "x",
		OutputCheck:        planCheck,
	})
	if err != nil {
		t.Fatalf("Run err: %v", err)
	}
	if got := result.Usage; got.InTokens != 60 || got.OutTokens != 18 {
		t.Fatalf("混合路径累计 = %+v, want {60 18}", got)
	}
	if len(provider.requests) != 3 {
		t.Fatalf("应当是两次迭代加一次收尾 = 3 次调用, got %d", len(provider.requests))
	}
	if result.FinalAnswer != `{"should_continue":true}` {
		t.Fatalf("FinalAnswer = %q", result.FinalAnswer)
	}
}

// 收尾三次都没写完：最后一份实际交回的草稿留在历史里成为终稿（调用方按各自的解析兜底），
// 不退回到更早那一版没通过验收的说明；收尾失败的原因记在 InternalError。
func TestRun_ForcedExhaustedKeepsLastDraft(t *testing.T) {
	truncated := func(s string) llm.Response { return llm.Response{Content: s, FinishReason: "length"} }
	provider := &recordingProvider{mockLLMProvider: mockLLMProvider{responses: []llm.Response{
		{Content: "先摸清对象面再深挖。"}, // 自然停止，没通过验收
		truncated(`{"should_continue":tr`),
		truncated(`{"should_continue":true,"act`),
		truncated(`{"should_continue":true,"actions":[{"in`),
	}}}
	result, err := NewReActRuntime().Run(t.Context(), &ReActConfig{
		LLMProvider: provider, MaxIterations: 3, Objective: "hi",
		OutputFormatPrompt: "规划者", OutputCheck: planCheck,
	})
	if err != nil {
		t.Fatalf("Run err: %v", err)
	}
	if result.FinalAnswer != `{"should_continue":true,"actions":[{"in` {
		t.Fatalf("终稿应是最后一份草稿，得 %q", result.FinalAnswer)
	}
	if result.OutputCheck != OutputFailed {
		t.Fatalf("未写完的最后一稿没有通过检查: %q", result.OutputCheck)
	}
	if result.InternalError == nil {
		t.Fatal("收尾失败的原因应记在 InternalError")
	}
}

// 空响应的止损语义：第一次空响应注入纠偏指令继续循环，连续第二次判绝症报错交调用方的
// 重试阶梯——计数在出现非空响应时清零，中间隔了一个有效响应的空响应不算「连续」。
func TestRun_ConsecutiveEmptyResponses(t *testing.T) {
	rt := NewReActRuntime()
	require.NoError(t, rt.RegisterTool(&mockTool{name: "probe", description: "探测",
		handler: func(json.RawMessage) (any, error) { return "ok", nil }}))
	provider := &recordingProvider{mockLLMProvider: mockLLMProvider{responses: []llm.Response{
		{Content: "   "}, // 第一次空响应：注入纠偏继续
		{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "probe", Arguments: json.RawMessage(`{}`)}}}, // 有效响应（调工具）清零计数
		{Content: "  \n "}, // 又一次空响应：仍只纠偏，不报错
		{Content: "结论正文"},  // 有效终稿
	}}}
	result, err := rt.Run(t.Context(), &ReActConfig{
		LLMProvider: provider, MaxIterations: 6, Objective: "hi",
		OutputFormatPrompt: "规划者", OutputCheck: planCheck,
	})
	require.NoError(t, err, "不连续的空响应各自被纠偏，最终有效终稿收场")
	assert.Equal(t, "结论正文", result.FinalAnswer)

	// 连续两次空响应：判绝症报错（不进收尾、不重试第三次）
	provider2 := &recordingProvider{mockLLMProvider: mockLLMProvider{responses: []llm.Response{
		{Content: ""}, {Content: ""}, {Content: "永远走不到"},
	}}}
	_, err = NewReActRuntime().Run(t.Context(), &ReActConfig{
		LLMProvider: provider2, MaxIterations: 6, Objective: "hi",
		OutputFormatPrompt: "规划者", OutputCheck: planCheck,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "连续 2 次空响应")
}
