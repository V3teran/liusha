//go:build integration

// Package llmtest 给要经过真实模型路由的测试一个可编排的假模型：路由照真实的成员选择、缓存与
// 包装来构造，发出去的调用交给脚本逐次应答，不出网。
//
// 用法：m := llmtest.New(); m.Reply("action"); router := m.Router(t)。脚本按调用先后消费，
// 用完之后的调用一律报 ErrScriptExhausted——测试里的调用次数因此是断言的一部分。
package llmtest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// ErrScriptExhausted 表示脚本里的应答已经用完，又有一次调用发到了假模型。
var ErrScriptExhausted = errors.New("llmtest: 脚本已用完，没有下一步应答")

// Call 是发到假模型的一次调用：当时的消息历史与可调用的工具。
type Call struct {
	Messages []llm.Message
	Tools    []llm.ToolSchema
}

// LastUser 是这次调用里最后一条用户消息的正文（多数调用要断言的就是交给模型的那句话）。
func (c Call) LastUser() string {
	for i := len(c.Messages) - 1; i >= 0; i-- {
		if c.Messages[i].Role == llm.RoleUser {
			return c.Messages[i].Content
		}
	}
	return ""
}

// HasTool 报告这次调用有没有给模型某个工具。
func (c Call) HasTool(name string) bool {
	return slices.ContainsFunc(c.Tools, func(t llm.ToolSchema) bool { return t.Name == name })
}

// Step 是脚本里的一次应答：看着调用给出这次的输出。
type Step func(Call) (llm.Response, error)

// Model 是假模型：按脚本应答，记下每一次调用。并发安全。
type Model struct {
	mu     sync.Mutex
	script []Step
	calls  []Call
}

// New 建一个空脚本的假模型。
func New() *Model { return &Model{} }

// Then 往脚本末尾追加一次应答。
func (m *Model) Then(step Step) *Model {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.script = append(m.script, step)
	return m
}

// Reply 追加一次纯文本应答（模型自然停下）。
func (m *Model) Reply(content string) *Model {
	return m.Then(func(Call) (llm.Response, error) {
		return llm.Response{Content: content, FinishReason: "stop"}, nil
	})
}

// Fail 追加一次失败的应答。
func (m *Model) Fail(err error) *Model {
	return m.Then(func(Call) (llm.Response, error) { return llm.Response{}, err })
}

// Calls 迄今为止收到的调用，按先后。
func (m *Model) Calls() []Call {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

// Router 构造一个模型路由：每个角色都落到这个假模型。
func (m *Model) Router(t testing.TB) *llm.Router {
	t.Helper()
	r := llm.NewRouterWithOpts(fakeStore{}, llm.RetryOptions{})
	r.SetProviderWrapper(func(llm.Provider) llm.Provider { return m })
	return r
}

func (m *Model) answer(call Call) (llm.Response, error) {
	m.mu.Lock()
	m.calls = append(m.calls, Call{Messages: slices.Clone(call.Messages), Tools: slices.Clone(call.Tools)})
	if len(m.script) == 0 {
		m.mu.Unlock()
		return llm.Response{}, ErrScriptExhausted
	}
	step := m.script[0]
	m.script = m.script[1:]
	m.mu.Unlock()
	return step(call)
}

// Complete 满足 llm.Provider。
func (m *Model) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	return m.answer(Call{Messages: req.Messages, Tools: req.Tools})
}

// Stream 满足 llm.Provider：应答一次性算出，再按文本增量、工具调用、收尾三段发出去——运行时
// 走的是流式路径，与真实模型相同。
func (m *Model) Stream(ctx context.Context, req llm.Request) (<-chan llm.StreamEvent, error) {
	resp, err := m.answer(Call{Messages: req.Messages, Tools: req.Tools})
	if err != nil {
		return nil, err
	}
	out := make(chan llm.StreamEvent, len(resp.ToolCalls)+2)
	go func() {
		defer close(out)
		if ctx.Err() != nil {
			return
		}
		if resp.Content != "" {
			out <- llm.StreamEvent{Kind: llm.StreamText, Content: resp.Content}
		}
		for i := range resp.ToolCalls {
			call := resp.ToolCalls[i]
			out <- llm.StreamEvent{Kind: llm.StreamToolCall, Tool: &call}
		}
		out <- llm.StreamEvent{Kind: llm.StreamDone, Usage: &resp.Usage, FinishReason: resp.FinishReason}
	}()
	return out, nil
}

// ModelID 满足 llm.Provider。
func (m *Model) ModelID() string { return "llmtest" }

// ProviderID 满足 llm.Provider。
func (m *Model) ProviderID() string { return "llmtest" }

// fakeStore 是路由要的配置查询：只有一个成员，构造得出的真实客户端从不被调用（被假模型包在外面）。
type fakeStore struct{}

func (fakeStore) Pools(context.Context) (map[llm.CallRole][]llm.PoolMember, error) {
	return map[llm.CallRole][]llm.PoolMember{
		llm.CallDefault: {{Code: "llmtest", Tier: 1, Enabled: true, HasKey: true, ContextWindow: 200000}},
	}, nil
}

func (fakeStore) GetProviderSpec(context.Context, string) (llm.ProviderSpec, error) {
	return llm.ProviderSpec{
		Code: "llmtest", Type: llm.ProviderTypeOpenAIChatCompletions, BaseURL: "http://127.0.0.1:9/v1",
		Model: "llmtest", APIKey: "llmtest", MaxTokens: 8192, ContextWindow: 200000,
	}, nil
}
