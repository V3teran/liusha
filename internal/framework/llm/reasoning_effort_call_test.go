package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	openai "github.com/sashabaranov/go-openai"
)

// capture 记下上游收到的请求体，并按给定的正文应答；sse 为真时以事件流应答——三种协议的流式
// 路径都走真实的 SDK 解码。
func capture(t *testing.T, body string, sse bool) (*httptest.Server, func() map[string]any) {
	t.Helper()
	var raw []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		if sse {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() map[string]any {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
}

const chatCompletionsStreamDone = `data: {"id":"c1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}

data: [DONE]

`

// responsesStreamDone 是 Responses 流式最短的一条完整应答：建流、收尾。收尾事件带整份应答
// （事件流的一行里不能有换行）。
var responsesStreamDone = `event: response.created
data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}

event: response.completed
data: {"type":"response.completed","response":` + strings.ReplaceAll(responsesOK, "\n", " ") + `}

`

// 调用另选的思考深度：三种协议、流式与非流式都以下发的这次为准；没另选时是成员的缺省；
// 不在档位表里的取值报错，不发到上游去碰。
func TestReasoningEffort_PerCall(t *testing.T) {
	ctx := context.Background()
	msgs := []Message{{Role: RoleUser, Content: "ping"}}

	cases := []struct {
		name   string
		build  func(srv *httptest.Server) (Generator, error) // 成员的缺省思考深度是 low
		plain  string                                        // 非流式调用的应答
		stream string                                        // 流式调用的应答
		effort func(body map[string]any) string
	}{
		{
			name: "Chat Completions",
			build: func(srv *httptest.Server) (Generator, error) {
				cfg := openai.DefaultConfig("test")
				cfg.BaseURL = srv.URL + "/v1"
				return NewOpenAIChatCompletions(ctx, "p", OpenAIChatCompletionsConfig{
					Model: "m", ReasoningEffort: ReasoningEffortLow,
					Limit: NewClientPool().OutputLimitFor(srv.URL, "test", "m", 4096),
				}, openai.NewClientWithConfig(cfg))
			},
			plain:  openAIOK,
			stream: chatCompletionsStreamDone,
			effort: func(body map[string]any) string { s, _ := body["reasoning_effort"].(string); return s },
		},
		{
			name: "Responses",
			build: func(srv *httptest.Server) (Generator, error) {
				return responsesGen(t, srv, ReasoningEffortLow, false), nil
			},
			plain:  responsesOK,
			stream: responsesStreamDone,
			effort: func(body map[string]any) string {
				r, _ := body["reasoning"].(map[string]any)
				s, _ := r["effort"].(string)
				return s
			},
		},
		{
			name: "Anthropic Messages",
			build: func(srv *httptest.Server) (Generator, error) {
				client := anthropic.NewClient(option.WithAPIKey("test"), option.WithBaseURL(srv.URL))
				return NewAnthropicMessages(ctx, "p", AnthropicMessagesConfig{
					Model: "m", ReasoningEffort: ReasoningEffortLow,
					Limit: NewClientPool().OutputLimitFor(srv.URL, "test", "m", 4096),
				}, &client)
			},
			plain:  anthropicSSE, // 这个协议的非流式接口也是流式再聚合
			stream: anthropicSSE,
			effort: func(body map[string]any) string {
				o, _ := body["output_config"].(map[string]any)
				s, _ := o["effort"].(string)
				return s
			},
		},
	}

	call := map[string]func(gen Generator, opts GenerateOptions) error{
		"非流式": func(gen Generator, opts GenerateOptions) error {
			_, err := gen.(OptionsGenerator).GenerateWithOptions(ctx, msgs, nil, opts)
			return err
		},
		"流式": func(gen Generator, opts GenerateOptions) error {
			ch, err := gen.(StreamChatGenerator).StreamChat(ctx, msgs, nil, opts)
			if err != nil {
				return err
			}
			_, err = CollectStream(ctx, ch, nil, nil)
			return err
		},
	}

	for _, c := range cases {
		for _, mode := range []string{"非流式", "流式"} {
			t.Run(c.name+"/"+mode, func(t *testing.T) {
				reply, sse := c.plain, c.name == "Anthropic Messages"
				if mode == "流式" {
					reply, sse = c.stream, true
				}
				run := func(opts GenerateOptions) (string, error) {
					srv, body := capture(t, reply, sse)
					gen, err := c.build(srv)
					if err != nil {
						t.Fatal(err)
					}
					err = call[mode](gen, opts)
					return c.effort(body()), err
				}
				if got, err := run(GenerateOptions{ReasoningEffort: ReasoningEffortMax}); err != nil || got != "max" {
					t.Errorf("另选 max：应下发 max，实际 %q（错误 %v）", got, err)
				}
				if got, err := run(GenerateOptions{}); err != nil || got != "low" {
					t.Errorf("没另选：应下发成员的缺省 low，实际 %q（错误 %v）", got, err)
				}
				if got, err := run(GenerateOptions{ReasoningEffort: "none"}); err == nil || !strings.Contains(err.Error(), "思考深度") {
					t.Errorf("非法档位应报错，实际下发 %q、错误 %v", got, err)
				}
			})
		}
	}
}
