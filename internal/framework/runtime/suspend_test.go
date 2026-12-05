package runtime

import (
	"context"
	"encoding/json"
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

// 工具要求挂起：同一步的其余调用照常执行，循环结束但不请模型收尾；历史停在挂起的那个调用上、
// 缺它的结果，交给调用方补上后继续。同一步里第二个挂起不生效，如实告知模型。
func TestRun_ToolSuspendsTheRun(t *testing.T) {
	step := llm.Response{ToolCalls: []llm.ToolCall{
		{ID: "c1", Name: "ask_human", Arguments: json.RawMessage(`{"q":1}`)},
		{ID: "c2", Name: "probe", Arguments: json.RawMessage(`{}`)},
		{ID: "c3", Name: "ask_human", Arguments: json.RawMessage(`{"q":2}`)},
	}}
	provider := &recordingProvider{mockLLMProvider: mockLLMProvider{responses: []llm.Response{step, {Content: planJSON}}}}
	react := NewReActRuntime()
	asker := &suspendingTool{}
	require.NoError(t, react.RegisterTool(asker))
	require.NoError(t, react.RegisterTool(&mockTool{name: "probe", description: "探测", handler: func(json.RawMessage) (any, error) { return "ok", nil }}))

	result, err := react.Run(context.Background(), structuredConfig(provider))
	require.NoError(t, err)
	assert.Equal(t, ReActStatusSuspended, result.Status)
	require.NotNil(t, result.Suspension)
	assert.Equal(t, "c1", result.Suspension.ToolCallID)
	assert.JSONEq(t, `{"q":1}`, string(result.Suspension.Payload))
	assert.Empty(t, result.FinalAnswer, "挂起没有终稿")
	assert.Len(t, provider.requests, 1, "挂起之后不再调用模型（不收尾）")
	assert.Equal(t, 2, asker.calls)

	tail := result.MessageHistory[len(result.MessageHistory)-2:]
	assert.Equal(t, llm.RoleTool, tail[0].Role)
	assert.Equal(t, "c2", tail[0].ToolCallID, "同一步的其余调用照常执行")
	assert.Equal(t, "c3", tail[1].ToolCallID)
	assert.Contains(t, tail[1].Content, "一次只能挂起一个")
	for _, m := range result.MessageHistory {
		assert.NotEqual(t, "c1", m.ToolCallID, "挂起的调用不写结果，继续时由调用方补上")
	}
}

// 中止优先于挂起：外部已经叫停，不再等外部输入。
func TestRun_AbortWinsOverSuspension(t *testing.T) {
	step := llm.Response{ToolCalls: []llm.ToolCall{
		{ID: "c1", Name: "ask_human", Arguments: json.RawMessage(`{}`)},
		{ID: "c2", Name: "ask_human", Arguments: json.RawMessage(`{}`)},
	}}
	provider := &recordingProvider{mockLLMProvider: mockLLMProvider{responses: []llm.Response{step, {Content: planJSON}, {Content: planJSON}}}}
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
