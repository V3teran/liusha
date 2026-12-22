package runtime

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/registry"
)

// recordingNarrator 记下讲述者收到的增量与步。
type recordingNarrator struct {
	mu       sync.Mutex
	text     []string
	thinking []string
	steps    []Step
}

func (n *recordingNarrator) TextDelta(_ context.Context, chunk string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.text = append(n.text, chunk)
}

func (n *recordingNarrator) ThinkingDelta(_ context.Context, chunk string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.thinking = append(n.thinking, chunk)
}

func (n *recordingNarrator) Step(_ context.Context, step Step) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.steps = append(n.steps, step)
}

// stepTool 记下每次执行时 ctx 里的步标识。
type stepTool struct {
	registry.BaseTool
	mu   sync.Mutex
	seen []string
}

func (t *stepTool) Name() string            { return "probe" }
func (t *stepTool) ShortDesc() string       { return "probe" }
func (t *stepTool) Desc() string            { return "probe" }
func (t *stepTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *stepTool) Execute(ctx context.Context, _ json.RawMessage) (registry.ToolResult, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seen = append(t.seen, StepID(ctx))
	return registry.ToolResult{Output: "ok"}, nil
}

// 每一步在执行它调起的工具之前交给讲述者，带着这一步的正文与思考；这一步的工具在同一个步标识
// 下执行；各步的标识互不相同；写终稿的最后一步不经 Step 交出。
func TestRun_NarratesEachStepBeforeItsTools(t *testing.T) {
	call := func(id string) llm.ToolCall {
		return llm.ToolCall{ID: id, Name: "probe", Arguments: json.RawMessage(`{}`)}
	}
	provider := &mockLLMProvider{responses: []llm.Response{
		{Content: "先看两处", Thinking: &llm.ThinkingBlock{Text: "要确认入口"}, ToolCalls: []llm.ToolCall{call("a"), call("b")}, FinishReason: "tool_use"},
		{Content: "", ToolCalls: []llm.ToolCall{call("c")}, FinishReason: "tool_use"},
		{Content: "结论", FinishReason: "stop"},
	}}
	tool := &stepTool{}
	rt := NewReActRuntime()
	require.NoError(t, rt.RegisterTool(tool))
	narrator := &recordingNarrator{}
	cfg := defaultTestConfig()
	cfg.Objective = "看一看"
	cfg.LLMProvider = provider
	cfg.Narrator = narrator

	result, err := rt.Run(context.Background(), cfg)
	require.NoError(t, err)
	assert.Equal(t, "结论", result.FinalAnswer)

	require.Len(t, narrator.steps, 2, "两步调了工具；写终稿的一步不交")
	assert.Equal(t, "先看两处", narrator.steps[0].Text)
	assert.Equal(t, "要确认入口", narrator.steps[0].Thinking)
	assert.Empty(t, narrator.steps[1].Text, "没写正文的一步也交出：它的工具要有归属")
	assert.NotEqual(t, narrator.steps[0].ID, narrator.steps[1].ID)
	assert.Equal(t, []string{narrator.steps[0].ID, narrator.steps[0].ID, narrator.steps[1].ID}, tool.seen, "工具在它那一步的标识下执行")
}

// 不在任何一步里时没有步标识。
func TestStepID_EmptyOutsideAStep(t *testing.T) {
	assert.Empty(t, StepID(context.Background()))
}
