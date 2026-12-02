package runtime

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/V3teran/liusha/internal/framework/llm"
)

func callSig(name, args string) ToolCallSignature {
	return ToolCallSignature{Name: name, ArgsKey: canonicalArgs(json.RawMessage(args))}
}

// 连续调用同一个主力工具但参数不同，属于正常深挖，绝不应被判成死循环。
func TestLoopDetectionMiddleware_SameToolDifferentArgsIsNotALoop(t *testing.T) {
	m := NewLoopDetectionMiddleware(4, 6)
	calls := make([]ToolCallSignature, 0, 20)
	for i := 0; i < 20; i++ {
		calls = append(calls, callSig("http_request", `{"url":"http://host/item/`+string(rune('a'+i))+`"}`))
	}

	signal, err := m.AfterIteration(context.Background(), &IterationState{
		Iteration:       20,
		RecentToolCalls: calls,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if signal != nil && signal.ShouldStop {
		t.Fatalf("同一工具传不同参数不应触发循环检测: %+v", signal)
	}
}

// 同一工具同一参数（哪怕 JSON 键序和空白不同）在滑动窗口内重复达阈值即终止，包含 A→B→A→B 交替空转。
func TestLoopDetectionMiddleware_SameToolAndArgsRepeatsTriggersStop(t *testing.T) {
	m := NewLoopDetectionMiddleware(4, 6)
	state := &IterationState{
		Iteration: 7,
		RecentToolCalls: []ToolCallSignature{
			callSig("http_request", `{"url":"http://host/a","method":"GET"}`),
			callSig("command_run", `{"cmd":"echo 1"}`),
			callSig("http_request", `{ "method": "GET", "url": "http://host/a" }`),
			callSig("command_run", `{"cmd":"echo 2"}`),
			callSig("http_request", `{"url":"http://host/a","method":"GET"}`),
			callSig("command_run", `{"cmd":"echo 3"}`),
			callSig("http_request", `{"method":"GET","url":"http://host/a"}`),
		},
	}

	signal, err := m.AfterIteration(context.Background(), state)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if signal == nil || !signal.ShouldStop {
		t.Fatal("交替重复同一工具同一参数达阈值应触发停止")
	}
	if signal.Reason != StopReasonToolLoop {
		t.Fatalf("expected reason %s, got %s", StopReasonToolLoop, signal.Reason)
	}
}

// 中文思考（无空格）高度重复时能被正确识别；语义不同的中文思考不会误报。
func TestLoopDetectionMiddleware_ChineseThoughtSimilarity(t *testing.T) {
	m := NewLoopDetectionMiddleware(4, 4)

	repeating := &IterationState{
		Iteration: 4,
		RecentThoughts: []string{
			"目标页面返回了空响应，我再试一次同一个参数看有没有变化。",
			"目标页面返回了空响应，我再试一次同一个参数看有没有变化！",
			"目标页面返回了空响应，再试一次同一个参数看有没有变化。",
			"目标页面返回了空响应，我再试一次同一个参数看有没有变化",
		},
	}
	signal, err := m.AfterIteration(context.Background(), repeating)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if signal == nil || !signal.ShouldStop || signal.Reason != StopReasonThoughtLoop {
		t.Fatalf("高度重复的中文思考应触发思维循环，得 %+v", signal)
	}

	varied := &IterationState{
		Iteration: 4,
		RecentThoughts: []string{
			"第一步先读取配置文件确认连接参数和入口位置。",
			"配置文件指出管理后台在单独端口，接下来核对鉴权方式。",
			"管理后台要求携带特定请求头，先发对照请求观察响应差异。",
			"对照请求和验证请求差异明显，整理可复现配方并提交主张。",
		},
	}
	signal, err = m.AfterIteration(context.Background(), varied)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if signal != nil && signal.ShouldStop {
		t.Fatalf("正常推进的中文思考不应误报思维循环: %+v", signal)
	}

	// 简短过渡语（不足 minThoughtRunes）配合不同工具调用不误报思维循环。
	shortFillers := &IterationState{
		Iteration:      4,
		RecentThoughts: []string{"继续测试", "继续测试", "继续测试", "继续测试"},
	}
	signal, err = m.AfterIteration(context.Background(), shortFillers)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if signal != nil && signal.ShouldStop {
		t.Fatalf("简短过渡语不应误报思维循环: %+v", signal)
	}
}

// buildIterationState 按时间正序（旧 → 新）收集调用指纹与思考，并在正文为空时取扩展思考。
func TestBuildIterationState_ChronologicalAndThinkingFallback(t *testing.T) {
	r := &reactRuntime{}
	result := &ReActResult{
		Trace: []*IterationTrace{
			{
				Iteration: 1,
				Thinking:  "第一轮扩展思考",
				Actions:   []*Action{{ToolCall: llm.ToolCall{Name: "t1", Arguments: json.RawMessage(`{"b":2,"a":1}`)}}},
			},
			{
				Iteration: 2,
				Thought:   "第二轮正文思考",
				Thinking:  "第二轮扩展思考",
				Actions:   []*Action{{ToolCall: llm.ToolCall{Name: "t2", Arguments: json.RawMessage(`{"x":1}`)}}},
			},
		},
	}
	current := &IterationTrace{
		Iteration: 3,
		Thinking:  "第三轮扩展思考",
		Actions:   []*Action{{ToolCall: llm.ToolCall{Name: "t3", Arguments: json.RawMessage(`{}`)}}},
	}

	state := r.buildIterationState(3, result, current)
	if len(state.RecentToolCalls) != 3 {
		t.Fatalf("expected 3 tool calls, got %d", len(state.RecentToolCalls))
	}
	if state.RecentToolCalls[0].Name != "t1" || state.RecentToolCalls[0].ArgsKey != `{"a":1,"b":2}` {
		t.Fatalf("首条应为规范化后的 t1，得 %+v", state.RecentToolCalls[0])
	}
	if state.RecentToolCalls[2].Name != "t3" {
		t.Fatalf("末条应为当前迭代 t3，得 %+v", state.RecentToolCalls[2])
	}
	wantThoughts := []string{"第一轮扩展思考", "第二轮正文思考", "第三轮扩展思考"}
	if len(state.RecentThoughts) != len(wantThoughts) {
		t.Fatalf("expected %d thoughts, got %v", len(wantThoughts), state.RecentThoughts)
	}
	for i, w := range wantThoughts {
		if state.RecentThoughts[i] != w {
			t.Fatalf("thought[%d] = %q, want %q", i, state.RecentThoughts[i], w)
		}
	}
}

func TestMiddlewareChain(t *testing.T) {
	chain := NewMiddlewareChain(NewLoopDetectionMiddleware(3, 5))
	sig := callSig("tool_a", `{"k":"v"}`)
	signal, err := chain.AfterIteration(context.Background(), &IterationState{
		Iteration:       3,
		RecentToolCalls: []ToolCallSignature{sig, sig, sig},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if signal == nil || !signal.ShouldStop || signal.Reason != StopReasonToolLoop {
		t.Fatalf("expected tool_loop from chain, got %+v", signal)
	}
}
