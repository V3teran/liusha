package llmtest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// 多数用例逐个协议跑一遍：假模型的每种线上形态都得经它自己的适配器回读，回得来才算数。
var protocols = []string{
	llm.ProviderTypeOpenAIChatCompletions,
	llm.ProviderTypeOpenAIResponses,
	llm.ProviderTypeAnthropicMessages,
}

// dialect 是一种协议对同一个事实的叫法与规矩。脚本按调用方看到的词给，适配器交回的是它那套。
type dialect struct {
	stop  string // 模型自然停下
	limit string // 输出达到上限被截断
	tool  string // 以工具调用结束
	// streamOnly：适配器只有流式这一条链路，非流式也走流式再聚合——请求恒为流式。
	streamOnly bool
	// thinkingBack 是历史里的 assistant 消息怎样把上一轮的思考回传给模型。
	thinkingBack string
}

const (
	thinkingBackDropped = "不回传"   // 适配器不读也不回传思考
	thinkingBackAsText  = "原文与签名" // 思考块原样回传
	thinkingBackAsItem  = "推理项原文" // 只回传待回传的推理项
)

var dialects = map[string]dialect{
	llm.ProviderTypeOpenAIChatCompletions: {stop: "stop", limit: "length", tool: "tool_calls", thinkingBack: thinkingBackDropped},
	llm.ProviderTypeOpenAIResponses:       {stop: "completed", limit: "max_output_tokens", tool: "completed", thinkingBack: thinkingBackAsItem},
	llm.ProviderTypeAnthropicMessages:     {stop: "end_turn", limit: "max_tokens", tool: "tool_use", streamOnly: true, thinkingBack: thinkingBackAsText},
}

func dialectOf(t *testing.T, protocol string) dialect {
	t.Helper()
	d, ok := dialects[protocol]
	require.True(t, ok, "没有登记 %s 的叫法", protocol)
	return d
}

// modes 是一次调用的两种走法：非流式与流式（带讲述者时生产走的就是后者）。
var modes = []struct {
	name   string
	stream bool
}{{name: "非流式", stream: false}, {name: "流式", stream: true}}

// delivered 是一次调用经真实适配器得到的全部东西：聚合后的应答、流式途中交出的增量、错误。
type delivered struct {
	resp     llm.Response
	text     []string
	thinking []string
	err      error
}

func (d delivered) textJoined() string     { return strings.Join(d.text, "") }
func (d delivered) thinkingJoined() string { return strings.Join(d.thinking, "") }

// invoke 经路由替 role 发一次调用。路由由调用方持有：账号级的状态（额度窗口、熔断）挂在它上面。
func invoke(t *testing.T, router *llm.Router, role llm.CallRole, stream bool, req llm.Request) delivered {
	t.Helper()
	p, err := router.For(t.Context(), role)
	require.NoError(t, err, "路由应当选得出成员")
	if !stream {
		resp, err := p.Complete(t.Context(), req)
		return delivered{resp: resp, err: err}
	}
	ch, err := p.Stream(t.Context(), req)
	if err != nil {
		return delivered{err: err}
	}
	var d delivered
	d.resp, d.err = llm.CollectStream(t.Context(), ch,
		func(s string) { d.text = append(d.text, s) },
		func(s string) { d.thinking = append(d.thinking, s) },
	)
	return d
}

func ptr[T any](v T) *T { return &v }

func ping() llm.Request {
	return llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "在吗"}}}
}

// reasoningItemJSON 是假模型给出的推理项在线上的样子。
const reasoningItemJSON = `{"type":"reasoning","id":"rs_llmtest","encrypted_content":"llmtest-encrypted-reasoning","summary":[],"status":"completed"}`

// ─── 应答 ──────────────────────────────────────────────────────────────────────

func TestReplyArrivesIntactOnEveryProtocolAndBothPaths(t *testing.T) {
	const answer = "结论：一切正常。"
	for _, protocol := range protocols {
		d := dialectOf(t, protocol)
		for _, mode := range modes {
			t.Run(protocol+"/"+mode.name, func(t *testing.T) {
				m := New(WithProtocol(protocol)).Reply(answer)
				got := invoke(t, m.Router(t), llm.CallExecutor, mode.stream, ping())
				require.NoError(t, got.err)
				assert.Equal(t, answer, got.resp.Content)
				assert.Equal(t, d.stop, got.resp.FinishReason)
				assert.Nil(t, got.resp.Thinking)
				assert.Equal(t, llm.Usage{InTokens: 1, OutTokens: 1}, got.resp.Usage, "脚本没给用量时补一个定值")

				calls := m.Calls()
				require.Len(t, calls, 1)
				assert.Equal(t, llm.CallExecutor, calls[0].Role)
				assert.Equal(t, modelName, calls[0].Model)
				assert.Equal(t, mode.stream || d.streamOnly, calls[0].Stream)
				assert.Equal(t, []llm.Message{{Role: llm.RoleUser, Content: "在吗"}}, calls[0].Messages)
				if mode.stream {
					// 正文分片发出：聚合方得把多帧拼回原文
					assert.Equal(t, answer, got.textJoined())
					assert.Len(t, got.text, streamPieces)
				}
			})
		}
	}
}

func TestToolCallArrivesIntactOnEveryProtocolAndBothPaths(t *testing.T) {
	for _, protocol := range protocols {
		d := dialectOf(t, protocol)
		for _, mode := range modes {
			t.Run(protocol+"/"+mode.name, func(t *testing.T) {
				m := New(WithProtocol(protocol)).ToolCall("lookup", `{"key":"a","n":1}`)
				got := invoke(t, m.Router(t), llm.CallExecutor, mode.stream, ping())
				require.NoError(t, got.err)
				assert.Empty(t, got.resp.Content)
				assert.Equal(t, d.tool, got.resp.FinishReason)
				require.Len(t, got.resp.ToolCalls, 1)
				assert.Equal(t, "call-1", got.resp.ToolCalls[0].ID, "脚本没给调用编号时按位置补")
				assert.Equal(t, "lookup", got.resp.ToolCalls[0].Name)
				assert.JSONEq(t, `{"key":"a","n":1}`, string(got.resp.ToolCalls[0].Arguments))
			})
		}
	}
}

func TestTruncatedReplyIsRecognizedAsOutputLimit(t *testing.T) {
	for _, protocol := range protocols {
		d := dialectOf(t, protocol)
		for _, mode := range modes {
			t.Run(protocol+"/"+mode.name, func(t *testing.T) {
				m := New(WithProtocol(protocol)).Truncated(`{"status":"ok","observations":[{"a":1`)
				got := invoke(t, m.Router(t), llm.CallExecutor, mode.stream, ping())
				require.NoError(t, got.err)
				assert.Equal(t, d.limit, got.resp.FinishReason)
				assert.True(t, llm.HitOutputLimit(got.resp.FinishReason), "调用方据此识别输出被上限截断")
				assert.Equal(t, `{"status":"ok","observations":[{"a":1`, got.resp.Content, "截断的正文原样留下") //nolint:testifylint // 截断的文本不是合法 JSON，逐字比较
			})
		}
	}
}

func TestNaturalStopIsNotMistakenForTruncation(t *testing.T) {
	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			m := New(WithProtocol(protocol)).Reply("好")
			got := invoke(t, m.Router(t), llm.CallPlanner, false, ping())
			require.NoError(t, got.err)
			assert.False(t, llm.HitOutputLimit(got.resp.FinishReason))
		})
	}
}

func TestThinkingFollowsTheProtocol(t *testing.T) {
	for _, protocol := range protocols {
		d := dialectOf(t, protocol)
		t.Run(protocol, func(t *testing.T) {
			m := New(WithProtocol(protocol)).Then(func(Call) (llm.Response, error) {
				return llm.Response{
					Content: "答", FinishReason: "stop",
					Thinking: &llm.ThinkingBlock{Text: "先想一想"},
				}, nil
			})
			got := invoke(t, m.Router(t), llm.CallAssistant, true, ping())
			require.NoError(t, got.err)
			assert.Equal(t, "答", got.textJoined())
			switch d.thinkingBack {
			case thinkingBackDropped:
				assert.Empty(t, got.thinking)
				assert.Nil(t, got.resp.Thinking)
			case thinkingBackAsText:
				assert.Equal(t, "先想一想", got.thinkingJoined(), "思考增量逐片交给讲述者")
				require.NotNil(t, got.resp.Thinking)
				assert.Equal(t, "先想一想", got.resp.Thinking.Text)
				assert.Equal(t, signature, got.resp.Thinking.Signature, "签名在收尾事件里给全")
			case thinkingBackAsItem:
				assert.Equal(t, "先想一想", got.thinkingJoined(), "推理原文以增量交给讲述者")
				require.NotNil(t, got.resp.Thinking)
				assert.Equal(t, "先想一想", got.resp.Thinking.Text, "增量聚合出思考原文")
				assert.JSONEq(t, reasoningItemJSON, string(got.resp.Thinking.ReasoningItem), "待回传的推理项原文在收尾事件里给全")
			}
		})
	}
}

// ─── 请求 ──────────────────────────────────────────────────────────────────────

func TestHistoryReachesTheModelAsTheAdapterEncodedIt(t *testing.T) {
	// earlier 是上一轮带回来的推理项原文：Responses 要求把它随其后的调用项一起传回。
	earlier := json.RawMessage(`{"type":"reasoning","id":"rs_earlier","encrypted_content":"enc"}`)
	// carried 是 assistant 消息上带着的思考——各协议回传的东西不同。
	carried := map[string]*llm.ThinkingBlock{
		llm.ProviderTypeOpenAIChatCompletions: {Text: "想一想", Signature: signature},
		llm.ProviderTypeOpenAIResponses:       {ReasoningItem: earlier},
		llm.ProviderTypeAnthropicMessages:     {Text: "想一想", Signature: signature},
	}
	for _, protocol := range protocols {
		d := dialectOf(t, protocol)
		t.Run(protocol, func(t *testing.T) {
			history := []llm.Message{
				{Role: llm.RoleSystem, Content: "你是测试里的模型"},
				{Role: llm.RoleUser, Content: "查一下"},
				{Role: llm.RoleAssistant, Content: "我来查", Thinking: carried[protocol],
					ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "lookup", Arguments: json.RawMessage(`{"key":"a"}`)}}},
				{Role: llm.RoleTool, ToolCallID: "call-1", Content: "查到了"},
				{Role: llm.RoleUser, Content: "继续"},
			}
			m := New(WithProtocol(protocol)).Reply("好")
			got := invoke(t, m.Router(t), llm.CallExecutor, true, llm.Request{Messages: history})
			require.NoError(t, got.err)

			calls := m.Calls()
			require.Len(t, calls, 1)
			seen := calls[0].Messages
			require.Len(t, seen, len(history), "每条内部消息在线上仍是可辨的一条")

			// 系统提示、用户消息、工具结果：三个协议都是原样送达。
			assert.Equal(t, history[0], seen[0])
			assert.Equal(t, history[1], seen[1])
			assert.Equal(t, history[4], seen[4])
			assert.Equal(t, history[3].Content, seen[3].Content)
			assert.Equal(t, history[3].ToolCallID, seen[3].ToolCallID)
			assert.Equal(t, llm.RoleTool, seen[3].Role)

			// assistant 那一轮：正文与工具调用原样，思考按协议的规矩回传。
			assert.Equal(t, history[2].Content, seen[2].Content)
			assert.Equal(t, history[2].ToolCalls, seen[2].ToolCalls)
			switch d.thinkingBack {
			case thinkingBackDropped:
				assert.Nil(t, seen[2].Thinking, "这个协议的适配器不读也不回传思考")
			case thinkingBackAsText:
				// 规范要求：开着思考的多轮工具调用，assistant 消息须原样回传思考块（含签名）。
				assert.Equal(t, &llm.ThinkingBlock{Text: "想一想", Signature: signature}, seen[2].Thinking)
			case thinkingBackAsItem:
				// 规范要求：推理项须随其后的调用项一起传回，否则请求被拒。
				require.NotNil(t, seen[2].Thinking)
				assert.Empty(t, seen[2].Thinking.Text, "回传的是原文，不是解出来的思考")
				assert.Equal(t, earlier, seen[2].Thinking.ReasoningItem)
			}
		})
	}
}

func TestToolsAndCallOptionsReachTheModel(t *testing.T) {
	tools := []llm.ToolSchema{
		{Name: "lookup", Description: "查一个键", Parameters: json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}`)},
		{Name: "ping", Parameters: json.RawMessage(`{"type":"object","properties":{}}`)},
	}
	for _, protocol := range protocols {
		d := dialectOf(t, protocol)
		t.Run(protocol, func(t *testing.T) {
			m := New(WithProtocol(protocol)).Reply("好").Reply("好")
			router := m.Router(t)
			// 不带思考深度：三个协议都把温度发出去。
			got := invoke(t, router, llm.CallExecutor, false, llm.Request{
				Messages: ping().Messages, Tools: tools, Temperature: ptr(0.3), MaxTokens: 1234,
			})
			require.NoError(t, got.err)
			seen := m.Calls()[0]
			require.Len(t, seen.Tools, 2)
			assert.Equal(t, "lookup", seen.Tools[0].Name)
			assert.Equal(t, "查一个键", seen.Tools[0].Description)
			assert.JSONEq(t, `{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}`, string(seen.Tools[0].Parameters))
			assert.Equal(t, "ping", seen.Tools[1].Name)
			assert.Equal(t, 1234, seen.MaxTokens, "调用给的输出预算盖过成员的配置")
			require.NotNil(t, seen.Temperature)
			assert.InDelta(t, 0.3, *seen.Temperature, 1e-6)

			// 带思考深度：三处都下发；Anthropic 开着思考时不再下发温度（该模式下模型只接受默认值）。
			got = invoke(t, router, llm.CallAssistant, false, llm.Request{
				Messages: ping().Messages, Temperature: ptr(0.7), ReasoningEffort: llm.ReasoningEffortHigh,
			})
			require.NoError(t, got.err)
			seen = m.Calls()[1]
			assert.Equal(t, llm.ReasoningEffortHigh, seen.ReasoningEffort)
			if d.streamOnly {
				assert.Nil(t, seen.Temperature)
			} else {
				require.NotNil(t, seen.Temperature)
				assert.InDelta(t, 0.7, *seen.Temperature, 1e-6)
			}
			assert.Equal(t, maxTokens, seen.MaxTokens, "调用没给预算时按成员配置的单次最大输出")
		})
	}
}

func TestImagesFollowTheProtocol(t *testing.T) {
	image := llm.ContentPart{Type: "image_url", ImageURL: &llm.ImageContent{MediaType: "image/png", Base64Data: "AAAA"}}
	shot := []llm.Message{{Role: llm.RoleUser, ContentParts: []llm.ContentPart{{Type: "text", Text: "看图"}, image}}}
	const placeholder = "[Image removed - model doesn't support vision]"

	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			m := New(WithProtocol(protocol), WithVision()).Reply("看到了")
			got := invoke(t, m.Router(t), llm.CallExecutor, false, llm.Request{Messages: shot})
			require.NoError(t, got.err)
			seen := m.Calls()[0].Messages
			require.Len(t, seen, 1)
			assert.Equal(t, shot[0].ContentParts, seen[0].ContentParts, "支持视觉：文本与图片都原样到达")

			// 没开视觉：OpenAI 两种协议的适配器把图片换成占位文本，模型知道这里有图但看不到；
			// Anthropic 的模型都看得见图，适配器没有这个开关，图片照发。
			m = New(WithProtocol(protocol)).Reply("看不到")
			got = invoke(t, m.Router(t), llm.CallExecutor, false, llm.Request{Messages: shot})
			require.NoError(t, got.err)
			seen = m.Calls()[0].Messages
			require.Len(t, seen, 1)
			if protocol == llm.ProviderTypeAnthropicMessages {
				assert.Equal(t, shot[0].ContentParts, seen[0].ContentParts)
				return
			}
			assert.Equal(t, "看图\n"+placeholder, seen[0].Content)
			assert.Nil(t, seen[0].ContentParts)
		})
	}
}

func TestScreenshotInToolResultIsPlacedWhereTheProtocolAllows(t *testing.T) {
	image := llm.ContentPart{Type: "image_url", ImageURL: &llm.ImageContent{MediaType: "image/jpeg", Base64Data: "BBBB"}}
	history := []llm.Message{
		{Role: llm.RoleUser, Content: "打开首页"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "call-1", Name: "browser_open", Arguments: json.RawMessage(`{}`)}}},
		{Role: llm.RoleTool, ToolCallID: "call-1", ContentParts: []llm.ContentPart{{Type: "text", Text: "首页"}, image}},
	}
	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			m := New(WithProtocol(protocol), WithVision()).Reply("看到了")
			got := invoke(t, m.Router(t), llm.CallExecutor, false, llm.Request{Messages: history})
			require.NoError(t, got.err)
			seen := m.Calls()[0].Messages

			tool := seen[2]
			require.Equal(t, llm.RoleTool, tool.Role)
			assert.Equal(t, "call-1", tool.ToolCallID)
			if protocol == llm.ProviderTypeOpenAIChatCompletions {
				// 这个协议的工具结果只能是一段文本：图挪进紧随其后的一条用户消息。
				assert.Equal(t, "首页", tool.Content)
				assert.Nil(t, tool.ContentParts)
				require.Len(t, seen, 4)
				assert.Equal(t, llm.RoleUser, seen[3].Role)
				require.Len(t, seen[3].ContentParts, 2)
				assert.Equal(t, "（上一步工具返回的截图）", seen[3].ContentParts[0].Text)
				assert.Equal(t, image, seen[3].ContentParts[1])
				return
			}
			assert.Equal(t, history[2].ContentParts, tool.ContentParts, "这个协议的工具结果可以带图")
			assert.Len(t, seen, 3)
		})
	}
}

func TestRoleTellsWhoTheCallWasFor(t *testing.T) {
	m := New(WithRoles(llm.CallExecutor)).Reply("好").Reply("好")
	router := m.Router(t)
	invoke(t, router, llm.CallExecutor, false, ping())
	invoke(t, router, llm.CallPlanner, false, ping())
	calls := m.Calls()
	require.Len(t, calls, 2)
	assert.Equal(t, llm.CallExecutor, calls[0].Role)
	assert.Equal(t, llm.CallDefault, calls[1].Role, "没单独配池的角色落缺省池")
}

func TestScriptIsConsumedInOrderAndRunningOutIsAnError(t *testing.T) {
	m := New().Reply("第一次").ToolCall("lookup", `{}`)
	router := m.Router(t)
	got := invoke(t, router, llm.CallExecutor, false, ping())
	require.NoError(t, got.err)
	assert.Equal(t, "第一次", got.resp.Content)

	got = invoke(t, router, llm.CallExecutor, true, ping())
	require.NoError(t, got.err)
	require.Len(t, got.resp.ToolCalls, 1)

	// 脚本用完：多出来的调用是测试与实现不符，回 500 让它当场失败。
	got = invoke(t, router, llm.CallExecutor, false, ping())
	require.Error(t, got.err)
	assert.Equal(t, 1, m.Exhausted())
	assert.Len(t, m.Calls(), 3, "没应答的调用同样记下")
}

// ─── 故障 ──────────────────────────────────────────────────────────────────────

func TestTransientFaultsAreRetriedThenRecover(t *testing.T) {
	quickRetry := WithRetry(llm.RetryOptions{
		MaxRetries429: 1, Backoff429: []time.Duration{time.Millisecond},
		MaxRetries5xx: 1, Backoff5xx: []time.Duration{time.Millisecond},
	})
	cases := []struct {
		name   string
		fault  error
		reason string
	}{
		{name: "限流", fault: RateLimited(0), reason: "上游没有告知恢复时间，按退避表重试"},
		{name: "过载", fault: Overloaded(), reason: "服务端瞬时故障"},
		{name: "内部错误", fault: ServerError(http.StatusInternalServerError), reason: "服务端瞬时故障"},
	}
	for _, protocol := range protocols {
		for _, tc := range cases {
			t.Run(protocol+"/"+tc.name, func(t *testing.T) {
				m := New(WithProtocol(protocol)).Fail(tc.fault).Reply("恢复了")
				got := invoke(t, m.Router(t, quickRetry), llm.CallExecutor, true, ping())
				require.NoError(t, got.err, tc.reason)
				assert.Equal(t, "恢复了", got.resp.Content)
				assert.Len(t, m.Calls(), 2, "失败一次、重试一次")
			})
		}
	}
}

func TestRateLimitWithRetryAfterIsHandedToTheCaller(t *testing.T) {
	m := New().Fail(RateLimited(30 * time.Second)).Reply("不该到这里")
	got := invoke(t, m.Router(t), llm.CallExecutor, false, ping())
	require.Error(t, got.err)
	wait, ok := llm.RetryAfter(got.err, time.Now())
	assert.True(t, ok, "上游告知的恢复时间随错误交给调用方")
	assert.Greater(t, wait, 29*time.Second)
	assert.LessOrEqual(t, wait, 30*time.Second)
	assert.Len(t, m.Calls(), 1, "没配重试就只发一次")
}

func TestQuotaWindowStopsFurtherRequests(t *testing.T) {
	m := New().Fail(RateLimited(2 * time.Minute)).Reply("不该到这里")
	// 窗口内的等待交给外层循环（对话侧的口径），调用层立即交还。
	router := m.Router(t)
	router.FailFast()

	got := invoke(t, router, llm.CallExecutor, false, ping())
	require.Error(t, got.err)
	assert.Contains(t, got.err.Error(), "额度窗口")

	// 上游说两分钟后才恢复：超出瞬时限流的范围，登记成额度窗口，之后的调用不再发出。
	got = invoke(t, router, llm.CallExecutor, false, ping())
	require.Error(t, got.err)
	assert.Contains(t, got.err.Error(), "额度窗口")
	assert.Len(t, m.Calls(), 1, "窗口内的调用被登记挡下，没有发往上游")
}

func TestUnauthorizedIsAConfigErrorAndNotRetried(t *testing.T) {
	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			m := New(WithProtocol(protocol)).Fail(Unauthorized()).Reply("不该到这里")
			got := invoke(t, m.Router(t, WithRetry(llm.RetryOptions{MaxRetries5xx: 3})), llm.CallExecutor, true, ping())
			require.Error(t, got.err)
			assert.True(t, llm.IsConfigError(got.err), "密钥错了，重试多少次都一样：%v", got.err)
			assert.False(t, llm.IsTransient(got.err))
			assert.Len(t, m.Calls(), 1)
		})
	}
}

func TestHangEndsWhenTheCallerGivesUp(t *testing.T) {
	m := New().Fail(Hang()).Reply("不该到这里")
	router := m.Router(t)
	p, err := router.For(t.Context(), llm.CallExecutor)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err = p.Complete(ctx, ping())
	require.Error(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded, "调用方在自己的超时里放弃：%v", err)
	assert.Len(t, m.Calls(), 1)
}

func TestCutStreamIsATransientFailureAfterPartialText(t *testing.T) {
	const partial = "写到一半连接就断了"
	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			m := New(WithProtocol(protocol)).Cut(partial).Reply("重来一次成功")
			got := invoke(t, m.Router(t), llm.CallExecutor, true, ping())
			require.Error(t, got.err)
			assert.True(t, llm.IsTransient(got.err), "没走完的流是瞬时故障，调用方（如运行时）据此改走非流式重来：%v", got.err)
			assert.True(t, strings.HasPrefix(partial, got.textJoined()), "断开之前的增量已经交出：%q", got.textJoined())
			assert.NotEmpty(t, got.text, "至少交出了第一片")
			assert.Empty(t, got.resp.FinishReason, "没有结束原因的流不得当成完整应答")
		})
	}
}

// ─── 服务本身 ──────────────────────────────────────────────────────────────────

func TestRequestsWithoutTheConfiguredCredentialAreRejected(t *testing.T) {
	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			m := New(WithProtocol(protocol)).Reply("好")
			server := httptest.NewServer(m.Handler())
			defer server.Close()

			cases := map[string]http.Header{
				"不带凭据":   {},
				"带别人的凭据": headerOf(protocol, "不是这一把"),
				// 密钥是对的，却用另一种方式携带：出站凭据只认协议标准的那一种。
				"换一种携带方式": otherSchemeOf(protocol, defaultKey),
			}
			for name, headers := range cases {
				req, err := http.NewRequest(http.MethodPost, server.URL+"/planner"+endpointOf(protocol), strings.NewReader(`{"model":"x"}`))
				require.NoError(t, err)
				for k, vs := range headers {
					for _, v := range vs {
						req.Header.Add(k, v)
					}
				}
				resp, err := server.Client().Do(req)
				require.NoError(t, err)
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s：%s", name, body)
			}
			assert.Empty(t, m.Calls(), "凭据不对的请求不进脚本")
		})
	}
}

// headerOf 按协议的标准鉴权方式写一把凭据头；otherSchemeOf 用另一种方式写。
func headerOf(protocol, key string) http.Header {
	h := http.Header{}
	if llm.DefaultAuthScheme(protocol) == llm.AuthXAPIKey {
		h.Set("X-Api-Key", key)
	} else {
		h.Set("Authorization", "Bearer "+key)
	}
	return h
}

func otherSchemeOf(protocol, key string) http.Header {
	if llm.DefaultAuthScheme(protocol) == llm.AuthXAPIKey {
		return http.Header{"Authorization": {"Bearer " + key}}
	}
	return http.Header{"X-Api-Key": {key}}
}

// endpointOf 是这种协议的对话端点路径（接在角色名之后）。
func endpointOf(protocol string) string {
	m := &Model{protocol: protocol}
	return "/" + m.endpoint()
}

func TestWrongEndpointIsRejectedWithTheExpectedOne(t *testing.T) {
	m := New().Reply("好")
	server := httptest.NewServer(m.Handler())
	defer server.Close()

	req, err := http.NewRequest(http.MethodPost, server.URL+"/planner/v1/messages", strings.NewReader(`{}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+defaultKey)
	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, string(body), "/角色名/chat/completions")
}

func TestPiecesSplitOnRuneBoundaries(t *testing.T) {
	assert.Nil(t, pieces("", 3))
	assert.Equal(t, []string{"ab"}, pieces("ab", 5))
	assert.Equal(t, []string{"一二三", "四五"}, pieces("一二三四五", 2), "至多切成 n 片，切在字的边界上")
}

func TestCallHelpersReadWhatTheModelWasGiven(t *testing.T) {
	m := New().Reply("好")
	req := llm.Request{Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "第一句"},
		{Role: llm.RoleAssistant, Content: "好"},
		{Role: llm.RoleUser, Content: "第二句"},
	}, Tools: []llm.ToolSchema{{Name: "lookup"}}}
	invoke(t, m.Router(t), llm.CallExecutor, false, req)
	calls := m.Calls()
	require.Len(t, calls, 1)
	assert.Equal(t, "第二句", calls[0].LastUser())
	assert.True(t, calls[0].HasTool("lookup"))
	assert.False(t, calls[0].HasTool("ping"))

	assert.Empty(t, Call{}.LastUser(), "没有用户消息时是空串")
}

// ─── 脚本的线上形态 ────────────────────────────────────────────────────────────

func TestScriptInWireFormDrivesTheModel(t *testing.T) {
	m := New()
	require.NoError(t, m.LoadScript([]StepSpec{
		{Kind: StepReply, Content: "第一次"},
		{Kind: StepToolCall, Name: "lookup", Arguments: `{"key":"a"}`},
		{Kind: StepTruncated, Content: `{"a":`},
		{Kind: StepFail, Fault: FaultOverloaded},
	}))
	router := m.Router(t)
	got := invoke(t, router, llm.CallExecutor, false, ping())
	require.NoError(t, got.err)
	assert.Equal(t, "第一次", got.resp.Content)

	got = invoke(t, router, llm.CallExecutor, true, ping())
	require.NoError(t, got.err)
	require.Len(t, got.resp.ToolCalls, 1)
	assert.Equal(t, "lookup", got.resp.ToolCalls[0].Name)
	assert.JSONEq(t, `{"key":"a"}`, string(got.resp.ToolCalls[0].Arguments))

	got = invoke(t, router, llm.CallExecutor, false, ping())
	require.NoError(t, got.err)
	assert.True(t, llm.HitOutputLimit(got.resp.FinishReason))

	got = invoke(t, router, llm.CallExecutor, false, ping())
	require.Error(t, got.err)
	assert.True(t, llm.IsTransient(got.err))

	snap := m.Snapshot()
	assert.Len(t, snap.Calls, 4)
	assert.Zero(t, snap.Exhausted)

	// 有一步不合法就一份都不换：换脚本失败之后，原来的脚本（已用完）原样留着。
	for _, bad := range [][]StepSpec{
		{{Kind: StepReply, Content: "不会生效"}, {Kind: "magic"}},
		{{Kind: StepFail}},
		{{Kind: StepFail, Fault: "meteor"}},
	} {
		require.Error(t, m.LoadScript(bad), "%v", bad)
	}
	invoke(t, router, llm.CallExecutor, false, ping())
	assert.Equal(t, 1, m.Exhausted(), "换脚本失败没有偷偷换上一半")

	m.Reset()
	assert.Empty(t, m.Calls())
	assert.Zero(t, m.Exhausted())
}

func TestCutOnANonStreamingCallSaysSo(t *testing.T) {
	for _, protocol := range []string{llm.ProviderTypeOpenAIChatCompletions, llm.ProviderTypeOpenAIResponses} {
		t.Run(protocol, func(t *testing.T) {
			m := New(WithProtocol(protocol)).Cut("半截")
			got := invoke(t, m.Router(t), llm.CallExecutor, false, ping())
			require.Error(t, got.err)
			assert.Contains(t, got.err.Error(), "没有走流式", "要看的就是流式路径，调用没走它要当场说明")
			assert.Zero(t, m.Exhausted())
		})
	}
}

// ─── 进程内形态 ────────────────────────────────────────────────────────────────

// 进程内的 Provider 与 HTTP 服务共用脚本与记录，应答的聚合结果与经协议回读的相同，故障换成
// 调用方看得到的错误。
func TestInProcessProviderServesTheSameScript(t *testing.T) {
	m := New().Reply("第一次").ToolCalls(
		llm.ToolCall{ID: "call-9", Name: "echo", Arguments: json.RawMessage(`{"id":7}`)},
		llm.ToolCall{ID: "call-10", Name: "echo", Arguments: json.RawMessage(`{"id":8}`)},
	).Truncated("半截")
	p := m.Provider(llm.CallExecutor)

	resp, err := p.Complete(t.Context(), ping())
	require.NoError(t, err)
	assert.Equal(t, "第一次", resp.Content)
	assert.Equal(t, "stop", resp.FinishReason)

	resp, err = collect(t, p, true)
	require.NoError(t, err)
	require.Len(t, resp.ToolCalls, 2, "工具调用聚合后整份交出")
	assert.Equal(t, "call-9", resp.ToolCalls[0].ID)
	assert.Equal(t, "call-10", resp.ToolCalls[1].ID)
	assert.Equal(t, "tool_calls", resp.FinishReason)

	resp, err = p.Complete(t.Context(), ping())
	require.NoError(t, err)
	assert.True(t, llm.HitOutputLimit(resp.FinishReason))

	_, err = p.Complete(t.Context(), ping())
	require.ErrorIs(t, err, errExhausted, "脚本用完：之后的调用报错")

	calls := m.Calls()
	require.Len(t, calls, 4)
	assert.Equal(t, llm.CallExecutor, calls[0].Role)
}

// collect 经进程内 Provider 发一次调用，按 stream 选流式或非流式，流式时记下增量。
func collect(t *testing.T, p llm.Provider, stream bool) (llm.Response, error) {
	t.Helper()
	if !stream {
		return p.Complete(t.Context(), ping())
	}
	ch, err := p.Stream(t.Context(), ping())
	if err != nil {
		return llm.Response{}, err
	}
	return llm.CollectStream(t.Context(), ch, nil, nil)
}

func TestInProcessProviderStreamsInPieces(t *testing.T) {
	m := New().Then(func(Call) (llm.Response, error) {
		return llm.Response{Content: "答", Thinking: &llm.ThinkingBlock{Text: "想一想"}, FinishReason: "stop"}, nil
	})
	ch, err := m.Provider(llm.CallExecutor).Stream(t.Context(), ping())
	require.NoError(t, err)
	var text, thinking []string
	resp, err := llm.CollectStream(t.Context(), ch,
		func(s string) { text = append(text, s) },
		func(s string) { thinking = append(thinking, s) },
	)
	require.NoError(t, err)
	assert.Equal(t, []string{"答"}, text)
	assert.Equal(t, []string{"想一想"}, thinking)
	assert.Equal(t, "想一想", resp.Thinking.Text)
	assert.Equal(t, signature, resp.Thinking.Signature)
	assert.True(t, m.Calls()[0].Stream)
}

func TestInProcessProviderTurnsFaultsIntoErrorsTheCallerSees(t *testing.T) {
	t.Run("限流带着恢复时刻", func(t *testing.T) {
		p := New().Fail(RateLimited(30 * time.Second)).Provider(llm.CallExecutor)
		_, err := p.Complete(t.Context(), ping())
		require.Error(t, err)
		wait, ok := llm.RetryAfter(err, time.Now())
		assert.True(t, ok)
		assert.Greater(t, wait, 29*time.Second)
	})
	t.Run("鉴权被拒是配置错误", func(t *testing.T) {
		p := New().Fail(Unauthorized()).Provider(llm.CallExecutor)
		_, err := p.Complete(t.Context(), ping())
		assert.True(t, llm.IsConfigError(err), "%v", err)
	})
	t.Run("过载是瞬时故障", func(t *testing.T) {
		p := New().Fail(Overloaded()).Provider(llm.CallExecutor)
		_, err := p.Stream(t.Context(), ping())
		assert.True(t, llm.IsTransient(err), "%v", err)
	})
	t.Run("不应答等到调用方放弃", func(t *testing.T) {
		p := New().Fail(Hang()).Provider(llm.CallExecutor)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		_, err := p.Complete(ctx, ping())
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})
	t.Run("中途断开的流没有收尾帧", func(t *testing.T) {
		p := New().Cut("写了一半就断了").Provider(llm.CallExecutor)
		var got []string
		ch, err := p.Stream(t.Context(), ping())
		require.NoError(t, err)
		_, err = llm.CollectStream(t.Context(), ch, func(s string) { got = append(got, s) }, nil)
		require.ErrorIs(t, err, llm.ErrStreamTruncated)
		assert.Equal(t, "写了一", strings.Join(got, ""), "断开之前交出了第一片")

		_, err = New().Cut("写了一半就断了").Provider(llm.CallExecutor).Complete(t.Context(), ping())
		assert.ErrorIs(t, err, errNotStreamed, "非流式调用演不了中途断开")
	})
}

// 测试自己给成员配地址时不带角色名：请求照样进得来，角色记为空。
func TestBaseURLWithoutARoleStillServes(t *testing.T) {
	m := New().Reply("好")
	base := m.Server(t).URL
	router := llm.NewRouterWithOpts(bareStore{base: base}, llm.RetryOptions{})
	got := invoke(t, router, llm.CallExecutor, false, ping())
	require.NoError(t, got.err)
	assert.Equal(t, "好", got.resp.Content)
	calls := m.Calls()
	require.Len(t, calls, 1)
	assert.Empty(t, calls[0].Role)
}

// bareStore 把每个角色都配到同一个地址，地址不带角色名。
type bareStore struct{ base string }

func (s bareStore) Pools(context.Context) (map[llm.CallRole][]llm.PoolMember, error) {
	member := llm.PoolMember{Code: "bare", Tier: 1, Enabled: true, HasKey: true}
	out := make(map[llm.CallRole][]llm.PoolMember, len(llm.CallRoles)+1)
	for _, role := range append(slices.Clone(llm.CallRoles), llm.CallDefault) {
		out[role] = []llm.PoolMember{member}
	}
	return out, nil
}

func (s bareStore) GetProviderSpec(context.Context, string) (llm.ProviderSpec, error) {
	return llm.ProviderSpec{
		Code: "bare", Type: llm.ProviderTypeOpenAIChatCompletions, BaseURL: s.base,
		Model: modelName, APIKey: defaultKey, MaxTokens: maxTokens, ContextWindow: contextWindow,
	}, nil
}

// 角色脚本只从自己的队列取步、不消耗全局脚本；角色脚本用完后该角色的调用落到「用完」，
// 不再消耗别人的脚本——端到端多角色并发的编排口径（LoadScriptForRole）。
func TestLoadScriptForRole(t *testing.T) {
	m := New()
	if err := m.LoadScriptForRole("planner", []StepSpec{
		{Kind: StepReply, Content: `{"should_continue":true}`},
		{Kind: StepReply, Content: `{"should_continue":false}`},
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.LoadScript([]StepSpec{{Kind: StepReply, Content: "全局兜底"}}); err != nil {
		t.Fatal(err)
	}

	// planner 的两次调用走角色脚本
	for i, want := range []string{`{"should_continue":true}`, `{"should_continue":false}`} {
		resp, err := m.Provider(llm.CallPlanner).Complete(t.Context(), llm.Request{})
		if err != nil {
			t.Fatalf("planner #%d: %v", i+1, err)
		}
		if resp.Content != want {
			t.Fatalf("planner #%d = %q, want %q", i+1, resp.Content, want)
		}
	}

	// 角色脚本用完：planner 的第三次调用报「用完」，全局脚本不被消耗
	if _, err := m.Provider(llm.CallPlanner).Complete(t.Context(), llm.Request{}); err == nil {
		t.Fatal("角色脚本用完后应报错")
	}

	// executor 没配角色脚本：走全局兜底
	resp, err := m.Provider(llm.CallExecutor).Complete(t.Context(), llm.Request{})
	if err != nil {
		t.Fatalf("executor: %v", err)
	}
	if resp.Content != "全局兜底" {
		t.Fatalf("executor 应走全局脚本，得 %q", resp.Content)
	}

	// 全局脚本未被 planner 的调用消耗：executor 用完后再来一次，第二条是「用完」错误
	if _, err := m.Provider(llm.CallExecutor).Complete(t.Context(), llm.Request{}); err == nil {
		t.Fatal("全局脚本只有一步，第二次应报错")
	}
}

func TestResetClearsRoleScripts(t *testing.T) {
	m := New()
	if err := m.LoadScriptForRole("planner", []StepSpec{{Kind: StepReply, Content: "角色步"}}); err != nil {
		t.Fatal(err)
	}
	if err := m.LoadScript([]StepSpec{{Kind: StepReply, Content: "全局步"}}); err != nil {
		t.Fatal(err)
	}

	m.Reset()

	// Reset 清空全部脚本（含角色脚本）：之后的调用报「用完」，不悄悄回落到别处
	if _, err := m.Provider(llm.CallPlanner).Complete(t.Context(), llm.Request{}); err == nil || !strings.Contains(err.Error(), "脚本已用完") {
		t.Fatalf("Reset 后应报脚本用完，得 %v", err)
	}
}

func TestLoadScriptForRoleRejectsInvalidStep(t *testing.T) {
	m := New()
	if err := m.LoadScriptForRole("planner", []StepSpec{{Kind: "不存在的步"}}); err == nil {
		t.Fatal("不合法的步应报错")
	}
	// 报错时不落任何脚本：planner 走全局兜底
	if err := m.LoadScript([]StepSpec{{Kind: StepReply, Content: "全局"}}); err != nil {
		t.Fatal(err)
	}
	resp, err := m.Provider(llm.CallPlanner).Complete(t.Context(), llm.Request{})
	if err != nil {
		t.Fatalf("planner: %v", err)
	}
	if resp.Content != "全局" {
		t.Fatalf("应走全局脚本，得 %q", resp.Content)
	}
}
