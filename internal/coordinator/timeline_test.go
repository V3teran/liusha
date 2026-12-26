package coordinator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
)

// fakeTimelineWriter 记录时间线落库调用（工具过程事件）。
type fakeTimelineWriter struct {
	mu    sync.Mutex
	metas []json.RawMessage
}

func (f *fakeTimelineWriter) AppendMessage(_ context.Context, _ string, _ conversation.Role, _ conversation.Kind, _ string, meta json.RawMessage) (conversation.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.metas = append(f.metas, meta)
	return conversation.Message{Seq: 1, Metadata: meta}, nil
}

// fakeTimelinePub 记录 SSE 广播。
type fakeTimelinePub struct {
	mu       sync.Mutex
	payloads int
}

func (f *fakeTimelinePub) PublishMessage(_ context.Context, _ string, _ any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.payloads++
	return nil
}

// echoTool 是最简工具替身。
type echoTool struct{}

func (echoTool) Name() string            { return "http_request" }
func (echoTool) ShortDesc() string       { return "探测" }
func (echoTool) Desc() string            { return "发 HTTP 请求" }
func (echoTool) Schema() json.RawMessage { return json.RawMessage(`{}`) }
func (echoTool) Timeout() time.Duration  { return time.Second }
func (echoTool) Execute(_ context.Context, args json.RawMessage) (registry.ToolResult, error) {
	return registry.ToolResult{Output: "观测原文：" + string(args)}, nil
}

// deadlineAwareWriter 模拟真实的存储：ctx 已经结束（超时、取消）时写入立即失败。
type deadlineAwareWriter struct {
	fakeTimelineWriter
}

func (f *deadlineAwareWriter) AppendMessage(ctx context.Context, conversationID string, role conversation.Role, kind conversation.Kind, content string, meta json.RawMessage) (conversation.Message, error) {
	if err := ctx.Err(); err != nil {
		return conversation.Message{}, err
	}
	return f.fakeTimelineWriter.AppendMessage(ctx, conversationID, role, kind, content, meta)
}

// expireTool 模拟一次超时的工具调用：执行中它的 ctx 到期，随后带着结果返回。
type expireTool struct{ cancel context.CancelFunc }

func (t *expireTool) Name() string            { return "corpus_search" }
func (t *expireTool) ShortDesc() string       { return "检索" }
func (t *expireTool) Desc() string            { return "检索知识库" }
func (t *expireTool) Schema() json.RawMessage { return json.RawMessage(`{}`) }
func (t *expireTool) Timeout() time.Duration  { return time.Second }
func (t *expireTool) Execute(ctx context.Context, _ json.RawMessage) (registry.ToolResult, error) {
	t.cancel()
	<-ctx.Done()
	return registry.ToolResult{Error: "检索超时"}, nil
}

// 工具调用超时之后，它的结果事件照样落库并广播：时间线是观测面，自己的写入有自己的时限，不随
// 被观测调用的截止时间作废。此前发事件用的是工具调用的 ctx——凡是超时的调用（实测：向量化接口
// 超时时的 corpus_search），它的结果事件必然丢失，而超时恰恰是最该留下过程的一类。
func TestToolTimelineInterceptor_ResultEventOutlivesToolDeadline(t *testing.T) {
	w, pub := &deadlineAwareWriter{}, &fakeTimelinePub{}
	e := newToolTimelineEvents(w, pub, zerolog.Nop())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tool := &expireTool{cancel: cancel}

	_, err := e.interceptor("conv-1")(ctx, tool, json.RawMessage(`{}`), func(ctx context.Context, t registry.Tool, args []byte) (registry.ToolResult, error) {
		return t.Execute(ctx, args)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(w.metas) != 2 || pub.payloads != 2 {
		t.Fatalf("调用与结果两条事件都应落库并广播: metas=%d payloads=%d", len(w.metas), pub.payloads)
	}
	var last struct {
		Kind string `json:"kind"`
		Err  string `json:"err"`
	}
	if json.Unmarshal(w.metas[1], &last) != nil || last.Kind != "tool_result" || last.Err != "检索超时" {
		t.Fatalf("结果事件应带着错误落库: %s", w.metas[1])
	}
}

// 审批卡片记在审批的申请方名下：执行者的调用被拦下的审批归执行者，评估者验证要做的调用被拦下
// 的审批归评估者——时间线按智能体分道，归属写错了卡片就落到别人的道上。
func TestApprovalEvent_FollowsRequester(t *testing.T) {
	for requester, want := range map[approval.Requester]string{
		approval.RequestedByExecutor:  "executor",
		approval.RequestedByEvaluator: "evaluator",
	} {
		meta := approvalEvent(approval.Request{ID: "ap-1", NodeID: "n-1", RequestedBy: requester, RuleCode: "H1", RuleName: "写操作"})
		if meta["kind"] != "approval" || meta["approval_id"] != "ap-1" || meta["requested_by"] != want || meta["agent_name"] != want ||
			meta["node_id"] != "n-1" || meta["rule_code"] != "H1" || meta["rule_name"] != "写操作" {
			t.Fatalf("申请方 %s 的审批卡片：%v", requester, meta)
		}
	}
}

// 让运行挂起的调用（须人批准）没有执行：结果事件带上 suspended，与真正执行过的调用分得开。
func TestToolTimelineInterceptor_MarksSuspended(t *testing.T) {
	w, pub := &fakeTimelineWriter{}, &fakeTimelinePub{}
	interceptor := newToolTimelineEvents(w, pub, zerolog.Nop()).interceptor("conv-1")
	ctx := WithAgent(t.Context(), "executor")

	suspend := registry.ExecuteFunc(func(_ context.Context, _ registry.Tool, _ []byte) (registry.ToolResult, error) {
		return registry.ToolResult{Output: "等人决定", Suspend: json.RawMessage(`{"rule":{}}`)}, nil
	})
	if _, err := interceptor(ctx, echoTool{}, []byte(`{}`), suspend); err != nil {
		t.Fatal(err)
	}
	plain := registry.ExecuteFunc(func(_ context.Context, _ registry.Tool, _ []byte) (registry.ToolResult, error) {
		return registry.ToolResult{Output: "ok"}, nil
	})
	if _, err := interceptor(ctx, echoTool{}, []byte(`{}`), plain); err != nil {
		t.Fatal(err)
	}
	if len(w.metas) != 4 {
		t.Fatalf("两次调用各两条事件, got %d", len(w.metas))
	}
	var suspended, executed struct {
		Kind      string `json:"kind"`
		Suspended bool   `json:"suspended"`
	}
	if json.Unmarshal(w.metas[1], &suspended) != nil || suspended.Kind != "tool_result" || !suspended.Suspended {
		t.Fatalf("挂起的调用结果事件应带 suspended: %s", w.metas[1])
	}
	if json.Unmarshal(w.metas[3], &executed) != nil || executed.Suspended {
		t.Fatalf("执行过的调用不带 suspended: %s", w.metas[3])
	}
}

// 一次工具调用产生两条事件：tool_call（执行前，携带 args）→ tool_result
// （执行后，携带 result/duration/err）；agent 归属取自 ctx，两条事件均广播 SSE。
func TestToolTimelineInterceptor_EmitsCallAndResult(t *testing.T) {
	w, pub := &fakeTimelineWriter{}, &fakeTimelinePub{}
	interceptor := newToolTimelineEvents(w, pub, zerolog.Nop()).interceptor("conv-1")

	next := registry.ExecuteFunc(func(_ context.Context, _ registry.Tool, _ []byte) (registry.ToolResult, error) {
		return registry.ToolResult{Output: "观测原文"}, nil
	})
	ctx := WithAgent(t.Context(), "executor")
	res, err := interceptor(ctx, echoTool{}, []byte(`{"url":"http://example.com"}`), next)
	if err != nil || res.Output != "观测原文" {
		t.Fatalf("拦截器应透传执行结果: res=%+v err=%v", res, err)
	}

	if len(w.metas) != 2 {
		t.Fatalf("应落 tool_call + tool_result 两条事件, got %d", len(w.metas))
	}
	var call struct {
		Kind      string `json:"kind"`
		AgentName string `json:"agent_name"`
		ToolName  string `json:"tool_name"`
		Args      string `json:"args"`
	}
	if err := json.Unmarshal(w.metas[0], &call); err != nil {
		t.Fatalf("tool_call 解析: %v", err)
	}
	if call.Kind != "tool_call" || call.AgentName != "executor" || call.ToolName != "http_request" {
		t.Fatalf("tool_call = %+v", call)
	}
	if call.Args != `{"url":"http://example.com"}` {
		t.Fatalf("args = %q", call.Args)
	}

	var result struct {
		Kind       string `json:"kind"`
		AgentName  string `json:"agent_name"`
		ToolName   string `json:"tool_name"`
		Result     string `json:"result"`
		DurationMs int64  `json:"duration_ms"`
		Err        string `json:"err"`
	}
	if err := json.Unmarshal(w.metas[1], &result); err != nil {
		t.Fatalf("tool_result 解析: %v", err)
	}
	if result.Kind != "tool_result" || result.AgentName != "executor" || result.ToolName != "http_request" {
		t.Fatalf("tool_result = %+v", result)
	}
	if result.Result != "观测原文" || result.Err != "" || result.DurationMs < 0 {
		t.Fatalf("tool_result 内容 = %+v", result)
	}
	if pub.payloads != 2 {
		t.Fatalf("两条事件都应广播 SSE, got %d", pub.payloads)
	}
}

// 工具失败：err 内联进 tool_result（时间线红卡数据源），错误不吞不改性。
func TestToolTimelineInterceptor_ErrorInlined(t *testing.T) {
	w, pub := &fakeTimelineWriter{}, &fakeTimelinePub{}
	interceptor := newToolTimelineEvents(w, pub, zerolog.Nop()).interceptor("conv-1")

	next := registry.ExecuteFunc(func(_ context.Context, _ registry.Tool, _ []byte) (registry.ToolResult, error) {
		return registry.ToolResult{Output: "", Error: "连接超时"}, nil
	})
	if _, err := interceptor(t.Context(), echoTool{}, []byte(`{}`), next); err != nil {
		t.Fatalf("错误经 ToolResult.Error 表达, err=%v", err)
	}

	var result struct {
		Err string `json:"err"`
	}
	if err := json.Unmarshal(w.metas[1], &result); err != nil {
		t.Fatalf("解析: %v", err)
	}
	if result.Err != "连接超时" {
		t.Fatalf("err 应内联 = %q", result.Err)
	}
}

// 无会话（后台扫描）或依赖缺位：直通零事件。
func TestToolTimelineInterceptor_PassThroughWithoutConversation(t *testing.T) {
	w, pub := &fakeTimelineWriter{}, &fakeTimelinePub{}
	next := registry.ExecuteFunc(func(_ context.Context, _ registry.Tool, _ []byte) (registry.ToolResult, error) {
		return registry.ToolResult{Output: "x"}, nil
	})

	// 空 conversationID：直通。
	ic := newToolTimelineEvents(w, pub, zerolog.Nop()).interceptor("")
	if _, err := ic(t.Context(), echoTool{}, []byte(`{}`), next); err != nil {
		t.Fatalf("直通失败: %v", err)
	}
	if len(w.metas) != 0 {
		t.Fatalf("无会话不应产生事件, got %d", len(w.metas))
	}

	// 依赖缺位（无落库通道）：同样直通。
	if _, err := newToolTimelineEvents(nil, pub, zerolog.Nop()).interceptor("conv-1")(t.Context(), echoTool{}, []byte(`{}`), next); err != nil {
		t.Fatalf("依赖缺位直通失败: %v", err)
	}
	if pub.payloads != 0 {
		t.Fatalf("依赖缺位不应广播, got %d", pub.payloads)
	}
}

// 时间线事件字段过长时留开头与结尾、中间写明省略多少：结尾必须保住——命令结果的退出码与完整
// 输出的文件路径都在末尾。
func TestWindowEventRunes(t *testing.T) {
	if windowEventRunes("短文本") != "短文本" {
		t.Fatalf("短文本不应截断")
	}
	head := strings.Repeat("头", toolEventHeadRunes)
	middle := strings.Repeat("中", 500)
	tail := strings.Repeat("尾", toolEventTailRunes)
	got := windowEventRunes(head + middle + tail)
	want := head + fmt.Sprintf("…（中间省略 %d 字）…", len([]rune(middle))) + tail
	if got != want {
		t.Fatalf("应留开头 %d 字、结尾 %d 字并在中间写明省略 %d 字，实际开头 %q", toolEventHeadRunes, toolEventTailRunes, len([]rune(middle)), got[:24])
	}
	if n := len([]rune(got)); n > maxToolEventRunes+40 {
		t.Fatalf("总长 %d 超出窗口太多", n)
	}
}

// 工具过程事件带 ctx 所在轮的标识：与这一轮的终稿（reasoning 消息）同一个 round_id，
// 时间线据它把事件归到那一轮名下。不在轮里（没有 BeginRound 的调用方）不写这个键。
func TestToolTimelineInterceptor_CarriesRoundID(t *testing.T) {
	w := &fakeTimelineWriter{}
	interceptor := newToolTimelineEvents(w, &fakeTimelinePub{}, zerolog.Nop()).interceptor("conv-1")
	next := registry.ExecuteFunc(func(_ context.Context, _ registry.Tool, _ []byte) (registry.ToolResult, error) {
		return registry.ToolResult{Output: "观测原文"}, nil
	})

	ctx := reasoning.BeginRound(WithAgent(t.Context(), "executor"))
	if _, err := interceptor(ctx, echoTool{}, []byte(`{}`), next); err != nil {
		t.Fatal(err)
	}
	if _, err := interceptor(t.Context(), echoTool{}, []byte(`{}`), next); err != nil {
		t.Fatal(err)
	}

	want := reasoning.RoundID(ctx)
	if want == "" {
		t.Fatal("前置：ctx 应在一轮里")
	}
	for i, meta := range w.metas[:2] {
		var ev struct {
			RoundID string `json:"round_id"`
		}
		if err := json.Unmarshal(meta, &ev); err != nil {
			t.Fatalf("事件 %d 解析: %v", i, err)
		}
		if ev.RoundID != want {
			t.Fatalf("事件 %d 应带本轮标识 %q, got %q", i, want, ev.RoundID)
		}
	}
	var outside map[string]any
	if err := json.Unmarshal(w.metas[2], &outside); err != nil {
		t.Fatalf("事件解析: %v", err)
	}
	if _, ok := outside["round_id"]; ok {
		t.Fatalf("不在轮里的事件不应带标识, got %v", outside)
	}
}

// 工具过程事件带调起它的那一步的标识：与那一步的思考（step 消息）同一个 step_id，时间线据它把
// 「想了什么 → 为此调了哪些工具」排在一起。不在任何一步里的调用不写这个键。
func TestToolTimelineInterceptor_CarriesStepID(t *testing.T) {
	w := &fakeTimelineWriter{}
	interceptor := newToolTimelineEvents(w, &fakeTimelinePub{}, zerolog.Nop()).interceptor("conv-1")
	next := registry.ExecuteFunc(func(_ context.Context, _ registry.Tool, _ []byte) (registry.ToolResult, error) {
		return registry.ToolResult{Output: "观测原文"}, nil
	})
	round := reasoning.BeginRound(WithAgent(t.Context(), "executor"))
	if _, err := interceptor(runtime.WithStepID(round, "step-1"), echoTool{}, []byte(`{}`), next); err != nil {
		t.Fatal(err)
	}
	if _, err := interceptor(round, echoTool{}, []byte(`{}`), next); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"step-1", "step-1", ""} {
		var ev map[string]any
		if err := json.Unmarshal(w.metas[i], &ev); err != nil {
			t.Fatalf("事件 %d 解析: %v", i, err)
		}
		got, has := ev["step_id"]
		switch {
		case want == "" && has:
			t.Fatalf("不在任何一步里的事件不应带步标识, got %v", ev)
		case want != "" && got != want:
			t.Fatalf("事件 %d 应带步标识 %q, got %v", i, want, got)
		}
	}
}

// Emit 是对外的事件出口：发现卡等非工具事件与工具事件共用同一落库与广播通道；
// 会话为空或依赖缺位时 no-op。
func TestTimelineEvents_Emit(t *testing.T) {
	w, pub := &fakeTimelineWriter{}, &fakeTimelinePub{}
	e := newToolTimelineEvents(w, pub, zerolog.Nop())

	e.Emit(t.Context(), "conv-1", map[string]any{"kind": "finding_card", "title": "SQL 注入"})
	if got := len(w.metas); got != 1 {
		t.Fatalf("应落库 1 条事件，实际 %d", got)
	}
	if pub.payloads != 1 {
		t.Fatalf("应广播 1 次，实际 %d", pub.payloads)
	}
	var meta map[string]any
	if err := json.Unmarshal(w.metas[0], &meta); err != nil {
		t.Fatal(err)
	}
	if meta["kind"] != "finding_card" || meta["title"] != "SQL 注入" {
		t.Fatalf("元数据不符: %v", meta)
	}

	// 没有会话：不发。
	before := len(w.metas)
	e.Emit(t.Context(), "", map[string]any{"kind": "finding_card"})
	if len(w.metas) != before {
		t.Fatal("空会话不应产生事件")
	}

	// 依赖缺位：整体 no-op，不 panic。
	empty := newToolTimelineEvents(nil, nil, zerolog.Nop())
	empty.Emit(t.Context(), "conv-1", map[string]any{"kind": "x"})
}

// EmitTimelineEvent 是给外部交付管道的包级出口：同一个落库时限与广播通道。
func TestEmitTimelineEvent(t *testing.T) {
	w, pub := &fakeTimelineWriter{}, &fakeTimelinePub{}

	EmitTimelineEvent(t.Context(), nil, nil, zerolog.Nop(), "conv-1", map[string]any{"kind": "x"})
	if len(w.metas) != 0 || pub.payloads != 0 {
		t.Fatal("依赖为 nil 时 no-op")
	}

	EmitTimelineEvent(t.Context(), nil, nil, zerolog.Nop(), "", map[string]any{"kind": "x"})
	EmitTimelineEvent(t.Context(), w, pub, zerolog.Nop(), "", map[string]any{"kind": "x"})
	if len(w.metas) != 0 {
		t.Fatal("空会话 no-op")
	}

	EmitTimelineEvent(t.Context(), w, pub, zerolog.Nop(), "conv-1", map[string]any{"kind": "observation_card"})
	if len(w.metas) != 1 || pub.payloads != 1 {
		t.Fatalf("应落库并广播各 1 次，实际 %d/%d", len(w.metas), pub.payloads)
	}
}

// approvalCard 在系统发起审批之后往时间线放审批卡片：卡片记在申请方名下；无会话或依赖
// 缺位时没有卡片出口（nil，调用方照常继续）。
func TestApprovalCard(t *testing.T) {
	req := approval.Request{ID: "apr-1", RequestedBy: "executor", NodeID: "act-1", RuleCode: "H1", RuleName: "高危操作"}

	// 无会话 / 依赖缺位：nil。
	var empty Deps
	if empty.approvalCard("") != nil {
		t.Fatal("空会话不应有卡片出口")
	}
	if empty.approvalCard("conv-1") != nil {
		t.Fatal("依赖缺位不应有卡片出口")
	}

	w, pub := &fakeTimelineWriter{}, &fakeTimelinePub{}
	card := approvalCardWith(newToolTimelineEvents(w, pub, zerolog.Nop()), "conv-1")
	require.NotNil(t, card)
	card(t.Context(), req)

	require.Len(t, w.metas, 1, "审批卡片应落库")
	var meta map[string]any
	require.NoError(t, json.Unmarshal(w.metas[0], &meta))
	if meta["agent_name"] != "executor" {
		t.Fatalf("卡片应记在申请方名下: %v", meta)
	}
	if pub.payloads != 1 {
		t.Fatalf("卡片应广播，实际 %d 次", pub.payloads)
	}
}
