// Package llmtest 提供进程内的假模型服务：一个 OpenAI Chat Completions 协议的 HTTP 服务，按
// 顺序回放给定的回复。给需要真实 Router、又不想依赖外部模型服务的测试用——路由的各档位都
// 指向它，请求照常经过重试、审计包装与协议适配。
package llmtest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// Reply 是假服务的一次回复：一段正文，或若干工具调用。
type Reply struct {
	Content   string
	ToolCalls []Call
}

// Call 是回复里的一个工具调用。
type Call struct {
	ID        string
	Name      string
	Arguments string // JSON 原文
}

// Text 是一段正文回复。
func Text(content string) Reply { return Reply{Content: content} }

// Calls 是一次工具调用回复；调用按给出的顺序，ID 缺省时按序号补。
func Calls(calls ...Call) Reply {
	for i := range calls {
		if calls[i].ID == "" {
			calls[i].ID = fmt.Sprintf("call-%d", i+1)
		}
	}
	return Reply{ToolCalls: calls}
}

// Server 是假模型服务。并发安全。
type Server struct {
	replies []Reply
	status  int // 非 200 时每个请求都回这个状态码（见 Fail）

	mu       sync.Mutex
	served   int
	requests []Request

	httptest *httptest.Server
}

// Request 是假服务收到的一次调用的可读形式：模型与消息。
type Request struct {
	Model    string        `json:"model"`
	Messages []llm.Message `json:"messages"`
}

// New 起一个假模型服务：三个档位都路由到它，回复按 replies 的顺序给；用完之后或 replies 为空时，
// 之后的请求回 500。
func New(t testing.TB, replies ...Reply) *Server {
	s := &Server{replies: replies, status: http.StatusOK}
	s.httptest = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req Request
		_ = json.Unmarshal(body, &req)

		s.mu.Lock()
		s.requests = append(s.requests, req)
		i := s.served
		if i < len(s.replies) {
			s.served++
		}
		status := s.status
		s.mu.Unlock()

		if status != http.StatusOK || i >= len(s.replies) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"fake model has no reply"}}`))
			return
		}
		out, _ := json.Marshal(openAIResponse(s.replies[i]))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	}))
	t.Cleanup(s.httptest.Close)
	return s
}

// openAIResponse 把一次回复排成 Chat Completions 协议的响应体。
func openAIResponse(r Reply) map[string]any {
	finish := "stop"
	var calls []map[string]any
	for _, c := range r.ToolCalls {
		calls = append(calls, map[string]any{
			"id": c.ID, "type": "function",
			"function": map[string]any{"name": c.Name, "arguments": c.Arguments},
		})
	}
	if len(calls) > 0 {
		finish = "tool_calls"
	}
	message := map[string]any{"role": "assistant", "content": r.Content}
	if calls != nil {
		message["tool_calls"] = calls
	}
	return map[string]any{
		"id": "fake",
		"choices": []map[string]any{{
			"index": 0, "message": message, "finish_reason": finish,
		}},
		"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
	}
}

// Fail 让之后的请求都回 status（模拟上游故障）；status 为 0 恢复正常回放。
func (s *Server) Fail(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

// Router 返回三个档位都指向本服务的 Router：不重试、不限在途数。
func (s *Server) Router() *llm.Router {
	store := routerStore{spec: llm.ProviderSpec{
		Code: "fake", Type: llm.ProviderTypeOpenAIChatCompletions, BaseURL: s.httptest.URL, Model: "fake-model", APIKey: "fake-key",
		MaxTokens: 4096,
	}}
	return llm.NewRouterWithOpts(store, llm.RetryOptions{}, 0)
}

// Requests 返回到目前收到的调用。
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// routerStore 把三个档位都解析到同一个 provider。
type routerStore struct{ spec llm.ProviderSpec }

func (s routerStore) GetRouting(context.Context) (llm.RoutingSpec, error) {
	return llm.RoutingSpec{Roles: map[string]string{
		string(llm.ComplexitySimple): s.spec.Code, string(llm.ComplexityMedium): s.spec.Code, string(llm.ComplexityComplex): s.spec.Code,
	}}, nil
}

func (s routerStore) GetProviderSpec(context.Context, string) (llm.ProviderSpec, error) {
	return s.spec, nil
}
