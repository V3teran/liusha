package llm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// sentMessages 数上游收到几条消息（Anthropic 的 system 在顶层，不进 messages）。
func sentMessages(protocol string, body map[string]any) int {
	key := "messages"
	if protocol == "Responses" {
		key = "input"
	}
	items, _ := body[key].([]any)
	return len(items)
}

// 适配器不改写历史：消息序列的形状由运行时保证，发送前既不预校验、也不截断。曾经有一段预校验，
// 校验不过就只留最近 40 条消息——任务目标（第一条 user 消息）会从请求里悄悄消失。这里给一段按
// 旧规则「不合规」的长历史（首条非 system 是 assistant），三种协议、流式与非流式都应原样发全。
func TestHistory_SentAsGiven(t *testing.T) {
	const n = 60 // 远超旧截断保留的 40 条
	msgs := []Message{{Role: RoleSystem, Content: "章程"}}
	for i := range n {
		role := RoleAssistant
		if i%2 == 1 {
			role = RoleUser
		}
		msgs = append(msgs, Message{Role: role, Content: "m"})
	}
	for _, c := range protocolCases(t) {
		for _, mode := range []string{"非流式", "流式"} {
			t.Run(c.name+"/"+mode, func(t *testing.T) {
				reply, sse := c.plain, c.plainIsSSE
				if mode == "流式" {
					reply, sse = c.stream, true
				}
				srv, body := capture(t, reply, sse)
				if err := callProvider(mode, NewProvider(c.build(t, srv, false)), Request{Messages: msgs}); err != nil {
					t.Fatalf("适配器不预校验，这段历史应照常发出: %v", err)
				}
				want := len(msgs)
				if c.name == "Anthropic Messages" {
					want-- // system 在顶层
				}
				if got := sentMessages(c.name, body()); got != want {
					t.Errorf("历史应原样发全（%d 条），上游收到 %d 条", want, got)
				}
			})
		}
	}
}

// 请求被上游拒绝时，流式与非流式的错误带同一份上下文（消息数、工具数、形状摘要）：适配器不再
// 预校验，排障要靠它看得出序列长什么样，且仍认得出状态码。
func TestChatCompletions_ErrorCarriesShape(t *testing.T) {
	gate := &fieldGate{rejects: map[string]string{"messages": "messages 参数非法"}}
	gen := compatGen(t, gate, OutputLimitMaxTokens)
	msgs := []Message{
		{Role: RoleSystem, Content: "章程"},
		{Role: RoleUser, Content: "看图"},
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c1", Name: "probe", Arguments: json.RawMessage(`{}`)}}},
		{Role: RoleTool, ToolCallID: "c1", Content: "结果"},
	}
	tools := []ToolSchema{{Name: "probe", Description: "探测", Parameters: json.RawMessage(`{"type":"object"}`)}}
	calls := map[string]func() error{
		"非流式": func() error {
			_, err := gen.(OptionsGenerator).GenerateWithOptions(context.Background(), msgs, tools, GenerateOptions{})
			return err
		},
		"流式": func() error {
			_, err := gen.(StreamChatGenerator).StreamChat(context.Background(), msgs, tools, GenerateOptions{})
			return err
		},
	}
	for mode, call := range calls {
		t.Run(mode, func(t *testing.T) {
			err := call()
			if err == nil {
				t.Fatal("上游回了 400，应报错")
			}
			for _, want := range []string{"openai chat completions", "msg_count=4", "tool_count=1", "shape=sys,user,a(1),t", "messages 参数非法"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("错误里应包含 %q，实际 %v", want, err)
				}
			}
			var he *HTTPError
			if !errors.As(err, &he) || he.Code != 400 {
				t.Errorf("应仍按 HTTPError 认得出状态码 400，实际 %v", err)
			}
		})
	}
}
