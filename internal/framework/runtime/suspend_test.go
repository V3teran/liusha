package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/registry"
)

// suspendingTool 要求挂起本次运行，挂起的内容是它收到的参数。
type suspendingTool struct{ calls int }

func (t *suspendingTool) Name() string            { return "ask_human" }
func (t *suspendingTool) ShortDesc() string       { return "等外部输入" }
func (t *suspendingTool) Desc() string            { return "等外部输入" }
func (t *suspendingTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *suspendingTool) Timeout() time.Duration  { return 0 }
func (t *suspendingTool) Execute(_ context.Context, args json.RawMessage) (registry.ToolResult, error) {
	t.calls++
	return registry.ToolResult{Output: "已提交", Suspend: args}, nil
}

// fixedTool 每次交同一段结果。
type fixedTool struct {
	name   string
	output string
}

func (t *fixedTool) Name() string            { return t.name }
func (t *fixedTool) ShortDesc() string       { return t.name }
func (t *fixedTool) Desc() string            { return t.name }
func (t *fixedTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *fixedTool) Timeout() time.Duration  { return 0 }
func (t *fixedTool) Execute(context.Context, json.RawMessage) (registry.ToolResult, error) {
	return registry.ToolResult{Output: t.output}, nil
}

// sequenceTool 每次调用交出 outputs 里的下一段：一步里的几个调用按先后各得各的结果。
type sequenceTool struct {
	name    string
	outputs []string
	calls   int
}

func (t *sequenceTool) Name() string            { return t.name }
func (t *sequenceTool) ShortDesc() string       { return t.name }
func (t *sequenceTool) Desc() string            { return t.name }
func (t *sequenceTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *sequenceTool) Timeout() time.Duration  { return 0 }
func (t *sequenceTool) Execute(context.Context, json.RawMessage) (registry.ToolResult, error) {
	out := t.outputs[min(t.calls, len(t.outputs)-1)]
	t.calls++
	return registry.ToolResult{Output: out}, nil
}

// failingTool 执行即返回 Go 错误。
type failingTool struct{ name string }

func (t *failingTool) Name() string            { return t.name }
func (t *failingTool) ShortDesc() string       { return t.name }
func (t *failingTool) Desc() string            { return t.name }
func (t *failingTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *failingTool) Timeout() time.Duration  { return 0 }
func (t *failingTool) Execute(context.Context, json.RawMessage) (registry.ToolResult, error) {
	return registry.ToolResult{}, errors.New("连接被拒")
}

// slowTool 等到叫停才返回，超时很短。
type slowTool struct{ name string }

func (t *slowTool) Name() string            { return t.name }
func (t *slowTool) ShortDesc() string       { return t.name }
func (t *slowTool) Desc() string            { return t.name }
func (t *slowTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *slowTool) Timeout() time.Duration  { return 20 * time.Millisecond }
func (t *slowTool) Execute(ctx context.Context, _ json.RawMessage) (registry.ToolResult, error) {
	<-ctx.Done()
	return registry.ToolResult{}, ctx.Err()
}

// stepCalls 造一步的调用：名字为 ask 的调用发给 ask_human，其余发给 probe。
func stepCalls(ids ...string) []llm.ToolCall {
	out := make([]llm.ToolCall, 0, len(ids))
	for _, id := range ids {
		name := "probe"
		if id == "ask" {
			name = "ask_human"
		}
		out = append(out, llm.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(`{}`)})
	}
	return out
}

func finalOnly() *recordingProvider {
	return &recordingProvider{mockLLMProvider: mockLLMProvider{responses: []llm.Response{{Content: planJSON}}}}
}

func stepThenFinal(calls []llm.ToolCall) *recordingProvider {
	return &recordingProvider{mockLLMProvider: mockLLMProvider{responses: []llm.Response{{ToolCalls: calls}, {Content: planJSON}}}}
}

// 工具要求挂起：同一步的其余调用照常执行，循环结束但不请模型收尾；历史停在挂起的那个调用上、
// 缺它的结果。同一步里第二个挂起不生效，如实告知模型。
func TestRun_ToolSuspendsTheRun(t *testing.T) {
	toolCalls := stepCalls("c1", "c2", "c3")
	toolCalls[0].Name, toolCalls[0].Arguments = "ask_human", json.RawMessage(`{"q":1}`)
	toolCalls[2].Name, toolCalls[2].Arguments = "ask_human", json.RawMessage(`{"q":2}`)
	provider := stepThenFinal(toolCalls)
	react := NewReActRuntime()
	asker := &suspendingTool{}
	require.NoError(t, react.RegisterTool(asker))
	require.NoError(t, react.RegisterTool(&fixedTool{name: "probe", output: "ok"}))

	result, err := react.Run(context.Background(), structuredConfig(provider))
	require.NoError(t, err)
	assert.Equal(t, ReActStatusSuspended, result.Status)
	require.NotNil(t, result.Suspension)
	assert.Equal(t, "ask_human", result.Suspension.ToolName)
	assert.Equal(t, "c1", result.Suspension.ToolCallID)
	assert.JSONEq(t, `{"q":1}`, string(result.Suspension.Payload))
	assert.NotEmpty(t, result.Suspension.Checkpoint, "检查点随挂起交出")
	assert.Empty(t, result.FinalAnswer, "挂起没有终稿")
	assert.Len(t, provider.requests, 1, "挂起之后不再调用模型（不收尾）")
	assert.Equal(t, 2, asker.calls)

	tail := result.MessageHistory[len(result.MessageHistory)-2:]
	assert.Equal(t, llm.RoleTool, tail[0].Role)
	assert.Equal(t, "c2", tail[0].ToolCallID, "同一步的其余调用照常执行")
	assert.Equal(t, "c3", tail[1].ToolCallID)
	assert.Contains(t, tail[1].Content, "一次只能挂起一个")
	for _, m := range result.MessageHistory {
		assert.NotEqual(t, "c1", m.ToolCallID, "挂起的调用不写结果，接着跑时外部输入补在它上")
	}
}

// 中止优先于挂起：外部已经叫停，不再等外部输入，也就不交检查点。
func TestRun_AbortWinsOverSuspension(t *testing.T) {
	provider := stepThenFinal(stepCalls("ask", "ask"))
	react := NewReActRuntime()
	require.NoError(t, react.RegisterTool(&suspendingTool{}))
	config := structuredConfig(provider)
	checks := 0
	config.AbortCheck = func() bool { checks++; return checks > 1 }

	result, err := react.Run(context.Background(), config)
	require.NoError(t, err)
	assert.NotEqual(t, ReActStatusSuspended, result.Status)
	assert.Nil(t, result.Suspension)
}

// 检查点存下来再读回，是挂起时的对话：不含系统提示，末尾缺挂起的那个调用的结果。
func TestSuspension_CheckpointRoundTrips(t *testing.T) {
	react := NewReActRuntime()
	require.NoError(t, react.RegisterTool(&suspendingTool{}))
	require.NoError(t, react.RegisterTool(&fixedTool{name: "probe", output: "ok"}))

	result, err := react.Run(context.Background(), structuredConfig(stepThenFinal(stepCalls("ask", "c2"))))
	require.NoError(t, err)
	require.NotNil(t, result.Suspension)

	stored, err := json.Marshal(string(result.Suspension.Checkpoint)) // 当作存进了一行文本
	require.NoError(t, err)
	var back string
	require.NoError(t, json.Unmarshal(stored, &back))

	cp, err := decodeCheckpoint(json.RawMessage(back))
	require.NoError(t, err)
	require.Len(t, cp.History, 3)
	assert.Equal(t, "ask", cp.ToolCallID)
	assert.Equal(t, 1, cp.step, "挂起的那一步是最后一条助手消息")
	assert.Equal(t, 0, cp.slot)
	assert.Equal(t, "规划", cp.History[0].Content, "目标在对话里")
	assert.Equal(t, "c2", cp.History[2].ToolCallID)
	for _, m := range cp.History {
		assert.NotEqual(t, llm.RoleSystem, m.Role, "系统提示不进检查点")
	}
}

// 接着跑补出来的历史与没挂起过的一次运行一步不差：外部输入补在挂起的那个调用上，系统提示换成
// 这一次的；那一步的结果合计超出一步的限额时，挂起前写的几条与补进来的一条一起收进限额。
func TestRun_ResumeMatchesUninterruptedRun(t *testing.T) {
	const answer = "外部输入"
	cases := map[string]struct {
		step     []llm.ToolCall
		probes   []string
		answer   string
		window   int
		refitted bool
	}{
		"普通的一步": {step: stepCalls("ask", "c2"), probes: []string{"ok"}, answer: answer},
		"结果合计超限额的一步": {
			step:     stepCalls("ask", "c2", "c3", "c4", "c5"),
			probes:   []string{strings.Repeat("甲", 63), strings.Repeat("乙", 63), strings.Repeat("丙", 63), strings.Repeat("丁", 63)},
			answer:   strings.Repeat("戊", 63),
			window:   200,
			refitted: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// 走法一：挂起，再接着跑
			gated := NewReActRuntime()
			require.NoError(t, gated.RegisterTool(&suspendingTool{}))
			require.NoError(t, gated.RegisterTool(&sequenceTool{name: "probe", outputs: tc.probes}))
			first := structuredConfig(stepThenFinal(tc.step))
			first.SystemPrompt = "旧章程"
			first.ToolOutputWindowBytes = tc.window
			susp, err := gated.Run(context.Background(), first)
			require.NoError(t, err)
			require.Equal(t, ReActStatusSuspended, susp.Status)

			resumed := finalOnly()
			second := structuredConfig(resumed)
			second.SystemPrompt = "新章程"
			second.ToolOutputWindowBytes = tc.window
			second.Objective = ""
			second.Resume = &Resume{Checkpoint: susp.Suspension.Checkpoint, Result: tc.answer}
			again, err := gated.Run(context.Background(), second)
			require.NoError(t, err)
			assert.Equal(t, ReActStatusSuccess, again.Status)

			// 走法二：同样的调用一次做完，等外部输入的工具直接给出外部输入
			plain := NewReActRuntime()
			require.NoError(t, plain.RegisterTool(&fixedTool{name: "ask_human", output: tc.answer}))
			require.NoError(t, plain.RegisterTool(&sequenceTool{name: "probe", outputs: tc.probes}))
			third := structuredConfig(stepThenFinal(tc.step))
			third.SystemPrompt = "新章程"
			third.ToolOutputWindowBytes = tc.window
			whole, err := plain.Run(context.Background(), third)
			require.NoError(t, err)

			require.Equal(t, whole.MessageHistory, again.MessageHistory, "接着跑的历史与没挂起过的一步不差")
			assert.Equal(t, whole.FinalAnswer, again.FinalAnswer)
			assert.Equal(t, "新章程", resumed.requests[0].Messages[0].Content, "系统提示换成这一次的")

			// 那一步（挂起的调用在前，其余在后）的结果紧跟它的调用
			step := resumed.requests[0].Messages[2:]
			require.NotEmpty(t, step)
			total := 0
			for _, m := range step[1:] {
				require.Equal(t, llm.RoleTool, m.Role)
				total += len(m.Content)
			}
			if tc.refitted {
				assert.LessOrEqual(t, total, stepOutputWindows*tc.window, "五条结果一起收进一步的限额")
				for _, m := range step[1:] {
					assert.Contains(t, m.Content, "中间省略")
				}
			} else {
				assert.Equal(t, tc.answer, step[1].Content)
			}
		})
	}
}

// 挂起的调用不在一步的开头：它的结果排回调用先后的位置上，不是缀在最后。
func TestRun_ResumePlacesResultInCallOrder(t *testing.T) {
	react := NewReActRuntime()
	require.NoError(t, react.RegisterTool(&suspendingTool{}))
	require.NoError(t, react.RegisterTool(&fixedTool{name: "probe", output: "ok"}))
	susp, err := react.Run(context.Background(), structuredConfig(stepThenFinal(stepCalls("c1", "ask", "c3"))))
	require.NoError(t, err)

	resumed := finalOnly()
	config := structuredConfig(resumed)
	config.Objective = ""
	config.Resume = &Resume{Checkpoint: susp.Suspension.Checkpoint, Result: "外部输入"}
	_, err = react.Run(context.Background(), config)
	require.NoError(t, err)

	sent := resumed.requests[0].Messages
	require.Len(t, sent, 6)
	var order []string
	for _, m := range sent[3:] {
		require.Equal(t, llm.RoleTool, m.Role, "那一步的结果紧跟它的调用")
		order = append(order, m.ToolCallID)
	}
	assert.Equal(t, []string{"c1", "ask", "c3"}, order)
	assert.Equal(t, "外部输入", sent[4].Content)
}

// 配置或检查点不对：一次模型调用都不发。
func TestRun_ResumeRejectsBadInput(t *testing.T) {
	react := NewReActRuntime()
	require.NoError(t, react.RegisterTool(&suspendingTool{}))
	susp, err := react.Run(context.Background(), structuredConfig(stepThenFinal(stepCalls("ask"))))
	require.NoError(t, err)
	good := susp.Suspension.Checkpoint

	answered, err := decodeCheckpoint(good)
	require.NoError(t, err)
	answered.History = append(answered.History, llm.Message{Role: llm.RoleTool, ToolCallID: "ask", Content: "先到了"})
	answeredRaw, err := json.Marshal(answered)
	require.NoError(t, err)
	foreign, err := json.Marshal(checkpoint{Version: checkpointVersion + 1, ToolCallID: "ask", History: answered.History[:2]})
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		mutate   func(*ReActConfig)
		contains string
	}{
		"又给了目标":      {func(c *ReActConfig) { c.Objective = "再来一遍" }, "不再给目标"},
		"又给了沿用的历史":   {func(c *ReActConfig) { c.InitialHistory = []llm.Message{{Role: llm.RoleUser, Content: "x"}} }, "InitialHistory"},
		"没有外部输入":     {func(c *ReActConfig) { c.Resume.Result = "  " }, "外部输入"},
		"检查点不是 JSON": {func(c *ReActConfig) { c.Resume.Checkpoint = json.RawMessage(`{`) }, "检查点"},
		"检查点为空":      {func(c *ReActConfig) { c.Resume.Checkpoint = nil }, "检查点"},
		"别的格式版本":     {func(c *ReActConfig) { c.Resume.Checkpoint = foreign }, "格式版本"},
		"挂起的调用已有结果":  {func(c *ReActConfig) { c.Resume.Checkpoint = answeredRaw }, "已经有结果"},
		"末尾不是挂起的那一步": {func(c *ReActConfig) {
			c.Resume.Checkpoint = json.RawMessage(`{"v":1,"tool_call_id":"ask","history":[{"role":"user","content":"x"}]}`)
		}, "不是挂起的那一步"},
	} {
		provider := finalOnly()
		config := structuredConfig(provider)
		config.Objective = ""
		config.Resume = &Resume{Checkpoint: good, Result: "外部输入"}
		tc.mutate(config)
		result, err := react.Run(context.Background(), config)
		require.Errorf(t, err, name)
		assert.Containsf(t, err.Error(), tc.contains, name)
		if result != nil { // 配置就不对时没有结果可交；检查点读不出时交回出错的运行
			assert.Equalf(t, ReActStatusError, result.Status, name)
		}
		assert.Emptyf(t, provider.requests, "%s：不对就不开始", name)
	}
}

// 循环之外执行一次调用：口径与循环内相同。工具自己没执行成不是错误，照循环内的写法作为结果
// 交回；工具没注册、要求挂起、运行已被叫停才是错误。
func TestReActRuntime_ExecuteTool(t *testing.T) {
	react := NewReActRuntime()
	require.NoError(t, react.RegisterTool(&fixedTool{name: "probe", output: "原样输出"}))
	require.NoError(t, react.RegisterTool(&suspendingTool{}))
	require.NoError(t, react.RegisterTool(&mockTool{name: "refused", handler: func(json.RawMessage) (any, error) { return nil, errors.New("目标不可达") }}))
	require.NoError(t, react.RegisterTool(&failingTool{name: "broken"}))
	require.NoError(t, react.RegisterTool(&slowTool{name: "slow"}))

	out, err := react.ExecuteTool(context.Background(), llm.ToolCall{Name: "probe", Arguments: json.RawMessage(`{}`)})
	require.NoError(t, err)
	assert.Equal(t, "原样输出", out)

	out, err = react.ExecuteTool(context.Background(), llm.ToolCall{Name: "refused"})
	require.NoError(t, err)
	assert.Equal(t, "目标不可达", out, "工具报的错原样交回，与循环内相同")

	out, err = react.ExecuteTool(context.Background(), llm.ToolCall{Name: "broken"})
	require.NoError(t, err)
	assert.Equal(t, "工具执行失败: 连接被拒", out)

	out, err = react.ExecuteTool(context.Background(), llm.ToolCall{Name: "slow"})
	require.NoError(t, err)
	assert.Equal(t, "工具执行失败: 工具 slow 执行超时（20ms）", out)

	_, err = react.ExecuteTool(context.Background(), llm.ToolCall{Name: "nope"})
	assert.ErrorContains(t, err, "未注册")

	_, err = react.ExecuteTool(context.Background(), llm.ToolCall{Name: "ask_human", Arguments: json.RawMessage(`{"q":1}`)})
	assert.ErrorContains(t, err, "挂起")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	counting := &sequenceTool{name: "counting", outputs: []string{"x"}}
	require.NoError(t, react.RegisterTool(counting))
	_, err = react.ExecuteTool(ctx, llm.ToolCall{Name: "counting"})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, counting.calls, "运行已被叫停，工具不启动")
}

// 沿用一段对话：系统提示排在最前、只认配置里给的那一份，沿用的历史里带的被忽略。
func TestRun_InitialHistoryFollowsSystemPrompt(t *testing.T) {
	provider := finalOnly()
	config := structuredConfig(provider)
	config.SystemPrompt = "这一次的章程"
	config.InitialHistory = []llm.Message{
		{Role: llm.RoleSystem, Content: "上一次的章程"},
		{Role: llm.RoleUser, Content: "问题"},
		{Role: llm.RoleAssistant, Content: "回答"},
	}
	config.Objective = "追问"

	_, err := NewReActRuntime().Run(context.Background(), config)
	require.NoError(t, err)
	sent := provider.requests[0].Messages
	require.Len(t, sent, 4)
	assert.Equal(t, "这一次的章程", sent[0].Content)
	assert.Equal(t, llm.RoleUser, sent[1].Role)
	assert.Equal(t, "回答", sent[2].Content)
	assert.Equal(t, "追问", sent[3].Content)
}
