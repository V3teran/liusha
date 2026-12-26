package runtime

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/registry"
)

// mockLLMProvider 是测试用的 LLM 提供者
type mockLLMProvider struct {
	responses []llm.Response
	callIndex int
}

func (m *mockLLMProvider) Complete(_ context.Context, _ llm.Request) (llm.Response, error) {
	if m.callIndex >= len(m.responses) {
		return m.responses[len(m.responses)-1], nil
	}
	resp := m.responses[m.callIndex]
	m.callIndex++
	return resp, nil
}

func (m *mockLLMProvider) Stream(_ context.Context, _ llm.Request) (<-chan llm.StreamEvent, error) {
	return nil, llm.ErrStreamingUnsupported
}
func (m *mockLLMProvider) CountTokens(_ context.Context, _ llm.Request) (int, error) {
	return 0, nil
}

func (m *mockLLMProvider) ModelID() string {
	return "test-model"
}

func (m *mockLLMProvider) ProviderID() string {
	return "test-provider"
}

// mockTool 是测试用的工具（实现 registry.Tool 接口）
type mockTool struct {
	name        string
	description string
	handler     func(args json.RawMessage) (any, error)
	timeout     time.Duration
}

func (t *mockTool) Name() string {
	return t.name
}

func (t *mockTool) ShortDesc() string {
	return t.description
}

func (t *mockTool) Desc() string {
	return t.description
}

func (t *mockTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type": "object", "properties": {}}`)
}

func (t *mockTool) Execute(_ context.Context, args json.RawMessage) (registry.ToolResult, error) {
	result, err := t.handler(args)
	if err != nil {
		return registry.ToolResult{Error: err.Error()}, nil
	}
	resultJSON, _ := json.Marshal(result)
	return registry.ToolResult{Output: string(resultJSON)}, nil
}

func (t *mockTool) Timeout() time.Duration {
	if t.timeout == 0 {
		return 30 * time.Second
	}
	return t.timeout
}

// TestReActRuntime_SimpleQuestion 测试简单问答（无工具调用）
// defaultTestConfig 返回测试用默认配置（生产代码各自显式构造 ReActConfig，
// 不存在共享的"默认配置"）。
func defaultTestConfig() *ReActConfig {
	return &ReActConfig{
		MaxIterations: 10,
		Temperature:   0.7,
		MaxTokens:     4096,
	}
}

func TestReActRuntime_SimpleQuestion(t *testing.T) {
	runtime := NewReActRuntime()

	mockProvider := &mockLLMProvider{
		responses: []llm.Response{
			{
				Content:      "2 + 2 = 4",
				FinishReason: "stop",
			},
		},
	}

	config := defaultTestConfig()
	config.Objective = "计算 2 + 2"
	config.LLMProvider = mockProvider

	result, err := runtime.Run(context.Background(), config)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, ReActStatusSuccess, result.Status)
	assert.Equal(t, "2 + 2 = 4", result.FinalAnswer)
	assert.Equal(t, 1, result.Iterations)
	assert.Equal(t, 1, len(result.Trace))
}

// TestReActRuntime_ToolCalling 测试工具调用
func TestReActRuntime_ToolCalling(t *testing.T) {
	runtime := NewReActRuntime()

	// 注册计算器工具
	calculator := &mockTool{
		name:        "calculator",
		description: "执行数学计算",
		handler: func(args json.RawMessage) (any, error) {
			// 解析参数
			var params struct {
				Expression string `json:"expression"`
			}
			_ = json.Unmarshal(args, &params)

			// 简单计算
			if params.Expression == "2+2" {
				return map[string]int{"result": 4}, nil
			}
			return nil, nil
		},
	}

	err := runtime.RegisterTool(calculator)
	require.NoError(t, err)

	// 模拟 LLM 响应：第一轮调用工具，第二轮给出答案
	mockProvider := &mockLLMProvider{
		responses: []llm.Response{
			// 第一轮：LLM 决定调用计算器
			{
				Content: "我需要使用计算器来计算 2+2",
				ToolCalls: []llm.ToolCall{
					{
						ID:        "call_1",
						Name:      "calculator",
						Arguments: json.RawMessage(`{"expression": "2+2"}`),
					},
				},
				FinishReason: "tool_use",
			},
			// 第二轮：LLM 根据工具结果给出答案
			{
				Content:      "根据计算器的结果，2+2=4",
				FinishReason: "stop",
			},
		},
	}

	config := defaultTestConfig()
	config.Objective = "计算 2+2"
	config.LLMProvider = mockProvider

	result, err := runtime.Run(context.Background(), config)
	require.NoError(t, err)
	require.NotNil(t, result)

	assert.Equal(t, ReActStatusSuccess, result.Status)
	assert.Equal(t, "根据计算器的结果，2+2=4", result.FinalAnswer)
	assert.Equal(t, 2, result.Iterations)

	// 验证执行轨迹
	assert.Equal(t, 2, len(result.Trace))
	assert.Equal(t, 1, len(result.Trace[0].Actions))
	assert.Equal(t, "calculator", result.Trace[0].Actions[0].ToolCall.Name)
	assert.Equal(t, 1, len(result.Trace[0].Observations))
}

// TestReActRuntime_MaxIterations 测试最大迭代次数限制
func TestReActRuntime_MaxIterations(t *testing.T) {
	runtime := NewReActRuntime()

	// 模拟 LLM 一直调用工具（无限循环）
	mockProvider := &mockLLMProvider{
		responses: []llm.Response{
			{
				Content: "继续思考...",
				ToolCalls: []llm.ToolCall{
					{
						ID:        "call_1",
						Name:      "think",
						Arguments: json.RawMessage(`{}`),
					},
				},
				FinishReason: "tool_use",
			},
		},
	}

	// 注册一个无用的工具
	thinkTool := &mockTool{
		name:        "think",
		description: "思考",
		handler: func(_ json.RawMessage) (any, error) {
			return "thinking...", nil
		},
	}
	_ = runtime.RegisterTool(thinkTool)

	config := defaultTestConfig()
	config.Objective = "无解问题"
	config.LLMProvider = mockProvider
	config.MaxIterations = 3

	result, err := runtime.Run(context.Background(), config)
	require.NoError(t, err)

	assert.Equal(t, ReActStatusMaxIterations, result.Status)
	assert.Equal(t, 3, result.Iterations)
	assert.Equal(t, 3, len(result.Trace))
}

// TestReActRuntime_EarlyStopCondition 测试提前终止条件
func TestReActRuntime_EarlyStopCondition(t *testing.T) {
	runtime := NewReActRuntime()

	mockProvider := &mockLLMProvider{
		responses: []llm.Response{
			{
				Content:      "最终答案：42",
				FinishReason: "stop",
			},
		},
	}

	config := defaultTestConfig()
	config.Objective = "终极问题的答案"
	config.LLMProvider = mockProvider
	config.EarlyStopCondition = func(thought string) bool {
		// 包含"最终答案"时提前终止
		return len(thought) > 0 && thought[:4] == "最终答案"
	}

	result, err := runtime.Run(context.Background(), config)
	require.NoError(t, err)

	assert.Equal(t, ReActStatusSuccess, result.Status)
	assert.Equal(t, "最终答案：42", result.FinalAnswer)
	assert.Equal(t, 1, result.Iterations)
}

// TestReActRuntime_RunIsolationAndContinuation 验证 Run 的自包含语义：
// 复用同一运行时的多次 Run 互不串扰；跨 Run 延续必须显式经 InitialHistory 传入。
func TestReActRuntime_RunIsolationAndContinuation(t *testing.T) {
	runtime := NewReActRuntime()

	mockProvider := &mockLLMProvider{
		responses: []llm.Response{
			{
				Content:      "回答1",
				FinishReason: "stop",
			},
		},
	}

	config := defaultTestConfig()
	config.LLMProvider = mockProvider

	// 第一轮对话
	config.Objective = "问题1"
	result1, err := runtime.Run(context.Background(), config)
	require.NoError(t, err)
	require.NotEmpty(t, result1.MessageHistory)

	// 第二轮对话（同一运行时）：不得隐式携带第一轮历史
	mockProvider.callIndex = 0
	mockProvider.responses[0].Content = "回答2"
	config.Objective = "问题2"
	result2, err := runtime.Run(context.Background(), config)
	require.NoError(t, err)

	// 两次 Run 历史长度一致（各含 system + user + assistant）
	assert.Equal(t, len(result1.MessageHistory), len(result2.MessageHistory),
		"复用同一运行时不得隐式携带上一轮历史")

	// 显式延续：InitialHistory 携带第一轮历史
	mockProvider.callIndex = 0
	config.InitialHistory = result1.MessageHistory
	config.Objective = "追问"
	result3, err := runtime.Run(context.Background(), config)
	require.NoError(t, err)
	assert.Greater(t, len(result3.MessageHistory), len(result1.MessageHistory),
		"显式 InitialHistory 延续应包含传入的历史")
}

// 调用方取消了上下文：在途的工具调用被打断，这一轮以「已取消」收场——恰好在取消的那一刻，
// 不等慢工具做完。
func TestReActRuntime_ContextCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := NewReActRuntime()
		mockProvider := &mockLLMProvider{
			responses: []llm.Response{
				{
					Content: "思考中...",
					ToolCalls: []llm.ToolCall{
						{
							ID:        "call_1",
							Name:      "slow_tool",
							Arguments: json.RawMessage(`{}`),
						},
					},
					FinishReason: "tool_use",
				},
			},
		}
		// 一个慢工具：一直不返回，直到调用方取消
		_ = rt.RegisterTool(&interruptibleTool{&mockTool{name: "slow_tool", description: "慢工具"}})
		config := defaultTestConfig()
		config.Objective = "测试取消"
		config.LLMProvider = mockProvider
		ctx, cancel := context.WithCancel(t.Context())

		type run struct {
			result *ReActResult
			err    error
		}
		done := make(chan run, 1)
		started := time.Now()
		go func() {
			result, err := rt.Run(ctx, config)
			done <- run{result, err}
		}()
		synctest.Wait() // 模型已答、停在慢工具上
		synctest.Sleep(100 * time.Millisecond)

		cancel()
		got := <-done
		assert.Error(t, got.err)
		assert.Equal(t, ReActStatusCancelled, got.result.Status)
		assert.Equal(t, 100*time.Millisecond, time.Since(started), "不等慢工具做完")
	})
}

// interruptibleTool 等到调用方取消才返回：和真实工具一样尊重上下文。运行时在取消时不等工具
// 协程——不理上下文的工具被放弃后仍会在后台跑完，在假时钟的用例里会留下一个没结束的协程。
type interruptibleTool struct{ *mockTool }

func (t *interruptibleTool) Execute(ctx context.Context, _ json.RawMessage) (registry.ToolResult, error) {
	<-ctx.Done()
	return registry.ToolResult{}, ctx.Err()
}

// TestReActRuntime_NarratorAndIteration 测试讲述者（Narrator）收到的过程与逐轮迭代回调
func TestReActRuntime_NarratorAndIteration(t *testing.T) {
	runtime := NewReActRuntime()

	mockProvider := &mockLLMProvider{
		responses: []llm.Response{
			{
				Content: "思考：需要调用工具",
				ToolCalls: []llm.ToolCall{
					{
						ID:        "call_1",
						Name:      "test_tool",
						Arguments: json.RawMessage(`{}`),
					},
				},
				FinishReason: "tool_use",
			},
			{
				Content:      "最终答案",
				FinishReason: "stop",
			},
		},
	}

	testTool := &mockTool{
		name:        "test_tool",
		description: "测试工具",
		handler: func(_ json.RawMessage) (any, error) {
			return "tool_result", nil
		},
	}
	_ = runtime.RegisterTool(testTool)

	var iterations []int
	narrator := &recordingNarrator{}
	config := defaultTestConfig()
	config.Objective = "测试回调"
	config.LLMProvider = mockProvider
	config.Narrator = narrator
	config.OnIteration = func(iteration int, _ IterationStatus) {
		iterations = append(iterations, iteration)
	}

	result, err := runtime.Run(context.Background(), config)
	require.NoError(t, err)

	// 调了工具的那一步交给讲述者，写终稿的最后一步不交（它随结果交给调用方）
	require.Len(t, narrator.steps, 1)
	assert.NotEmpty(t, narrator.steps[0].ID)
	assert.Equal(t, 2, len(iterations))
	assert.Equal(t, ReActStatusSuccess, result.Status)
}
