package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	openai "github.com/sashabaranov/go-openai"
)

// protocolCase 是一种协议经 Provider 桥接调用的搭法与上游应答。调用侧的可选参数能不能到上游，
// 要在这一层验：智能体的调用全经它。build 的 thinking 为真时成员的缺省思考深度是 low。
type protocolCase struct {
	name       string
	build      func(t *testing.T, srv *httptest.Server, thinking bool) Generator
	plain      string // 非流式调用的应答
	stream     string // 流式调用的应答
	plainIsSSE bool   // 非流式调用的应答也是事件流（协议的非流式接口由流式聚合而来）
}

func protocolCases(t *testing.T) []protocolCase {
	t.Helper()
	return []protocolCase{
		{
			name: "Chat Completions",
			build: func(t *testing.T, srv *httptest.Server, _ bool) Generator {
				t.Helper()
				cfg := openai.DefaultConfig("test")
				cfg.BaseURL = srv.URL + "/v1"
				gen, err := NewOpenAIChatCompletions(t.Context(), "p", OpenAIChatCompletionsConfig{
					Model: "m", Limit: NewClientPool().OutputLimitFor(srv.URL, "test", "m", 4096),
				}, openai.NewClientWithConfig(cfg))
				if err != nil {
					t.Fatal(err)
				}
				return gen
			},
			plain:  openAIOK,
			stream: chatCompletionsStreamDone,
		},
		{
			name: "Responses",
			build: func(t *testing.T, srv *httptest.Server, _ bool) Generator {
				t.Helper()
				return responsesGen(t, srv, "", false)
			},
			plain:  responsesOK,
			stream: responsesStreamDone,
		},
		{
			name: "Anthropic Messages",
			build: func(t *testing.T, srv *httptest.Server, thinking bool) Generator {
				t.Helper()
				client := anthropic.NewClient(option.WithAPIKey("test"), option.WithBaseURL(srv.URL))
				effort := ReasoningEffort("")
				if thinking {
					effort = ReasoningEffortLow
				}
				gen, err := NewAnthropicMessages(t.Context(), "p", AnthropicMessagesConfig{
					Model: "m", ReasoningEffort: effort,
					Limit: NewClientPool().OutputLimitFor(srv.URL, "test", "m", 4096),
				}, &client)
				if err != nil {
					t.Fatal(err)
				}
				return gen
			},
			plain:      anthropicSSE, // 这个协议的非流式接口也是流式再聚合
			stream:     anthropicSSE,
			plainIsSSE: true,
		},
	}
}

// callProvider 经 Provider 桥接调一次：非流式走 Complete，流式走 Stream 并读完事件流。
func callProvider(mode string, p Provider, req Request) error {
	ctx := context.Background()
	if mode == "流式" {
		ch, err := p.Stream(ctx, req)
		if err != nil {
			return err
		}
		_, err = CollectStream(ctx, ch, nil, nil)
		return err
	}
	_, err := p.Complete(ctx, req)
	return err
}

// 采样温度按调用下发：三种协议、流式与非流式同一口径，都经 Provider 桥接——带讲述者的智能体
// 调用全走流式，温度曾在桥接处与两个协议的流式分支上被丢掉。没给温度就不下发；Anthropic
// 开着思考不下发（该模式下最新的模型只接受默认温度）。
func TestTemperature_PerCall(t *testing.T) {
	msgs := []Message{{Role: RoleUser, Content: "ping"}}
	for _, c := range protocolCases(t) {
		variants := []bool{false} // 没开思考
		if c.name == "Anthropic Messages" {
			variants = append(variants, true)
		}
		for _, mode := range []string{"非流式", "流式"} {
			for _, thinking := range variants {
				name := c.name + "/" + mode
				if c.name == "Anthropic Messages" {
					name += "/" + map[bool]string{false: "没开思考", true: "开着思考"}[thinking]
				}
				t.Run(name, func(t *testing.T) {
					reply, sse := c.plain, c.plainIsSSE
					if mode == "流式" {
						reply, sse = c.stream, true
					}
					// 调一次，交出上游收到的 temperature（给没给、给了多少）。
					upstream := func(req Request) (any, bool, error) {
						srv, body := capture(t, reply, sse)
						err := callProvider(mode, NewProvider(c.build(t, srv, thinking)), req)
						v, ok := body()["temperature"]
						return v, ok, err
					}
					got, ok, err := upstream(Request{Messages: msgs, Temperature: ptr(0.7)})
					if err != nil {
						t.Fatal(err)
					}
					if suppressed := c.name == "Anthropic Messages" && thinking; ok == suppressed {
						if suppressed {
							t.Fatalf("开着思考的 Anthropic 不应下发温度，上游收到了 %v", got)
						}
						t.Fatal("给了温度 0.7，上游没收到 temperature")
					}
					if ok && got != 0.7 {
						t.Errorf("上游应收到 0.7，实际 %v", got)
					}
					if got, ok, err := upstream(Request{Messages: msgs}); err != nil || ok {
						t.Errorf("没给温度：上游不应收到 temperature，实际 %v（存在 %v），错误 %v", got, ok, err)
					}
				})
			}
		}
	}
}

const temperatureRejectedMsg = "Unsupported parameter: 'temperature' is not supported with this model. Only the default (1) value is supported."

// temperatureGate 模拟只接受默认温度的上游：请求里带了 temperature 就回 400 点名它，其余按协议
// 应答（流式请求给事件流）。记下收到的每个请求体。
type temperatureGate struct {
	protocol string
	mu       sync.Mutex
	bodies   []map[string]any
}

func (g *temperatureGate) handler(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	g.mu.Lock()
	g.bodies = append(g.bodies, body)
	g.mu.Unlock()
	if _, ok := body["temperature"]; ok {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":` + jsonString(temperatureRejectedMsg) + `,"type":"invalid_request_error"}}`))
		return
	}
	responses := g.protocol == "Responses"
	if body["stream"] == true {
		w.Header().Set("Content-Type", "text/event-stream")
		if responses {
			_, _ = w.Write([]byte(responsesStreamDone))
		} else {
			_, _ = w.Write([]byte(chatCompletionsStreamDone))
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if responses {
		_, _ = w.Write([]byte(responsesOK))
	} else {
		_, _ = w.Write([]byte(openAIOK))
	}
}

func (g *temperatureGate) requests() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]any(nil), g.bodies...)
}

// 上游不接受自定义温度（推理模型只接受默认值）：按明确拒绝省略温度重发一次，结论留在生成器
// 里，流式与非流式都这样。此前只有 Chat Completions 的非流式路径会带着温度去撞这一下，Responses
// 两条路径都是直接失败。Anthropic 不在其列——它开着思考就不下发温度，没有这一步。
func TestTemperature_OmittedWhenRejected(t *testing.T) {
	msgs := []Message{{Role: RoleUser, Content: "ping"}}
	for _, c := range protocolCases(t) {
		if c.name == "Anthropic Messages" {
			continue
		}
		for _, mode := range []string{"非流式", "流式"} {
			t.Run(c.name+"/"+mode, func(t *testing.T) {
				gate := &temperatureGate{protocol: c.name}
				srv := httptest.NewServer(http.HandlerFunc(gate.handler))
				t.Cleanup(srv.Close)
				p := NewProvider(c.build(t, srv, false))
				req := Request{Messages: msgs, Temperature: ptr(0.7)}

				if err := callProvider(mode, p, req); err != nil {
					t.Fatalf("省略温度重发后应成功: %v", err)
				}
				if err := callProvider(mode, p, req); err != nil {
					t.Fatalf("学到结论后应直接成功: %v", err)
				}
				bodies := gate.requests()
				if len(bodies) != 3 {
					t.Fatalf("首次 1 拒 + 1 重发，第二次直接成功，共 3 次请求；实际 %d", len(bodies))
				}
				if bodies[0]["temperature"] != 0.7 {
					t.Errorf("第一次应带着温度去发，实际 %v", bodies[0]["temperature"])
				}
				for i, b := range bodies[1:] {
					if _, has := b["temperature"]; has {
						t.Errorf("第 %d 次请求不应再带 temperature", i+2)
					}
				}
			})
		}
	}
}

// 与温度无关的 400 不触发改写重发，原样交给上层。
func TestResponses_UnrelatedBadRequestNotRetried(t *testing.T) {
	for _, mode := range []string{"非流式", "流式"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Invalid 'input[0]': field required","type":"invalid_request_error"}}`))
			}))
			t.Cleanup(srv.Close)
			req := Request{Messages: []Message{{Role: RoleUser, Content: "ping"}}, Temperature: ptr(0.7)}
			err := callProvider(mode, NewProvider(responsesGen(t, srv, "", false)), req)
			if err == nil || !strings.Contains(err.Error(), "field required") {
				t.Fatalf("应原样返回上游错误，实际 %v", err)
			}
			if n := calls.Load(); n != 1 {
				t.Fatalf("无关 400 不应重发，实际 %d 次", n)
			}
		})
	}
}
