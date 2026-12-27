// Package llmtest 给要经过真实模型路由的测试一个可编排的假模型。
//
// 它是一个说真协议的 HTTP 服务：按配置讲 OpenAI Chat Completions、OpenAI Responses 或
// Anthropic Messages，请求要流式就回事件流。调用因此照常经过生产的路由、重试、协议适配——
// 测试走的是生产实际走的那条路，协议解析或流式聚合出了偏差，用它的测试会一起变红。
//
// 用法：m := llmtest.New(); m.Reply("结论"); router := m.Router(t)。脚本按调用先后消费，用完之后
// 的请求一律回 500——测试里的调用次数因此是断言的一部分。
//
// 不在测试进程里用时取 m.Handler()，自己挂到一个 HTTP 服务上。
package llmtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/framework/llm"
)

const (
	modelName = "llmtest-model"
	// defaultKey 是假模型认的密钥：路由给成员配的就是它，两处对不上就是 401。
	defaultKey    = "llmtest-key"
	contextWindow = 200000
	maxTokens     = 4096
	memberPrefix  = "llmtest-"
)

// now 是假模型给时间戳用的固定起点，让应答可逐字比较。
var now = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

// Call 是发到假模型的一次调用：当时的消息历史、可调用的工具与本次调用的可选参数。
//
// Messages 与 Tools 是从请求体解回来的线上事实：适配器为协议做的改写（空正文补空格、
// 不支持视觉时图片换成占位文本）在这里都看得见，断言的就是模型真正收到的东西。
type Call struct {
	// Role 是这次调用替哪个调用者角色发的：路由按角色选成员，成员的服务地址带着角色名。
	Role            llm.CallRole
	Model           string
	Messages        []llm.Message
	Tools           []llm.ToolSchema
	Stream          bool
	Temperature     *float64
	MaxTokens       int
	ReasoningEffort llm.ReasoningEffort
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

// Step 是脚本里的一次应答：看着调用给出这次的输出，或给出一次上游故障（见 RateLimited 等）。
//
// 应答的结束原因按调用方看到的词写：stop（自然停下）、length（输出达到上限被截断）、
// tool_calls（以工具调用结束）；假模型换成当前协议的叫法发出去，适配器再换回来。
type Step func(Call) (llm.Response, error)

// Option 配置假模型。
type Option func(*Model)

// WithProtocol 选定假模型讲的协议（取值见 llm.ProviderTypes）；不给就是 OpenAI Chat Completions。
func WithProtocol(protocol string) Option {
	return func(m *Model) { m.protocol = protocol }
}

// WithRoles 只给列出的角色各配一名成员，其余角色落缺省池；不给这个选项则每个角色（连同
// 缺省池）各一名。成员的服务地址带着角色名，脚本据 Call.Role 分得出这次调用是替谁发的。
func WithRoles(roles ...llm.CallRole) Option {
	return func(m *Model) {
		m.roles = slices.Clone(roles)
		if !slices.Contains(m.roles, llm.CallDefault) {
			m.roles = append(m.roles, llm.CallDefault)
		}
	}
}

// WithVision 让假模型按「模型支持视觉」应答：图片按协议的原生图片块下发，而不是换成占位文本。
func WithVision() Option {
	return func(m *Model) { m.vision = true }
}

// WithKey 换一把假模型认的密钥（不给就是 "llmtest-key"）：liusha 里 provider 的密钥要与它一致。
func WithKey(key string) Option {
	return func(m *Model) { m.apiKey = key }
}

// Model 是假模型：按脚本应答，记下每一次调用。并发安全。
type Model struct {
	protocol string
	roles    []llm.CallRole
	vision   bool
	apiKey   string

	mu          sync.Mutex
	script      []Step
	roleScripts map[string][]Step
	calls       []Call
	exhausted   int

	serverOnce sync.Once
	server     *httptest.Server
}

// New 建一个空脚本的假模型。
func New(opts ...Option) *Model {
	m := &Model{protocol: llm.ProviderTypeOpenAIChatCompletions, apiKey: defaultKey}
	for _, opt := range opts {
		opt(m)
	}
	// 缺省池始终有一名成员：没单独配池的角色都落到它。
	if m.roles == nil {
		m.roles = append(slices.Clone(llm.CallRoles), llm.CallDefault)
	}
	return m
}

// ─── 脚本 ──────────────────────────────────────────────────────────────────────

// fixed 是不看来调、每次给同一份应答的一步。
func fixed(resp llm.Response) Step {
	return func(Call) (llm.Response, error) { return resp, nil }
}

// Then 往脚本末尾追加一次应答。
func (m *Model) Then(step Step) *Model {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.script = append(m.script, step)
	return m
}

// Reply 追加一次纯文本应答（模型自然停下）。
func (m *Model) Reply(content string) *Model {
	return m.Then(fixed(llm.Response{Content: content, FinishReason: "stop"}))
}

// ToolCall 追加一次只含一个工具调用的应答；arguments 是 JSON 原文，调用编号按脚本位置补。
func (m *Model) ToolCall(name, arguments string) *Model {
	return m.Then(fixed(llm.Response{ToolCalls: []llm.ToolCall{{Name: name, Arguments: json.RawMessage(arguments)}}}))
}

// ToolCalls 追加一次带若干工具调用的应答：一次交全（并行调用），编号与参数都按给出的来。
func (m *Model) ToolCalls(calls ...llm.ToolCall) *Model {
	return m.Then(fixed(llm.Response{ToolCalls: slices.Clone(calls)}))
}

// Truncated 追加一次被输出上限截断的应答：正文停在 content，结束原因是「输出达到上限」。
func (m *Model) Truncated(content string) *Model {
	return m.Then(fixed(llm.Response{Content: content, FinishReason: "length"}))
}

// Cut 追加一次中途断开的流式应答：content 的一部分已经发出，连接随之中断，没有结束原因。
// 调用方没有走流式时这一步无从演起，假模型直接回 500 说明原委——要看的就是流式路径，调用
// 却没走它，是测试与实现不符。
func (m *Model) Cut(content string) *Model {
	return m.Then(func(Call) (llm.Response, error) {
		return llm.Response{Content: content}, &Fault{Cut: true}
	})
}

// Fail 追加一次上游故障：RateLimited（限流）、Overloaded（过载）、Unauthorized（鉴权被拒）、
// Hang（不应答）等。按状态码回给适配器，重试分类与额度窗口登记因此走真实的路径。
func (m *Model) Fail(err error) *Model {
	return m.Then(func(Call) (llm.Response, error) { return llm.Response{}, err })
}

// Calls 迄今为止收到的调用，按先后。
func (m *Model) Calls() []Call {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

// Exhausted 是脚本已经用完、又来了调用的次数：正常应当是 0。
func (m *Model) Exhausted() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.exhausted
}

// answer 记下这次调用并取出脚本里的下一步；脚本已用完时 ok 为假。
// 角色脚本优先：该角色配了专属脚本就只从这里取步（端到端多角色并发的编排口径）。
func (m *Model) answer(call Call) (step Step, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, call)
	if roleScript, ok := m.roleScripts[string(call.Role)]; ok {
		if len(roleScript) == 0 {
			m.exhausted++
			return nil, false
		}
		step, m.roleScripts[string(call.Role)] = roleScript[0], roleScript[1:]
		return step, true
	}
	if len(m.script) == 0 {
		m.exhausted++
		return nil, false
	}
	step, m.script = m.script[0], m.script[1:]
	return step, true
}

// ─── 服务与路由 ────────────────────────────────────────────────────────────────

// Handler 是假模型的 HTTP 处理器。
func (m *Model) Handler() http.Handler {
	return http.HandlerFunc(m.serve)
}

// Server 起假模型的 HTTP 服务（只起一次），随 t 结束关闭。一个假模型只跟一个测试：服务随第一个
// 用它的 t 结束而关闭。
func (m *Model) Server(tb testing.TB) *httptest.Server {
	tb.Helper()
	m.serverOnce.Do(func() {
		m.server = httptest.NewServer(m.Handler())
		tb.Cleanup(func() {
			// 先掐掉还挂着的连接（脚本里有 Hang 时会有），关闭才不会被一次不应答的请求拖住。
			m.server.CloseClientConnections()
			m.server.Close()
		})
	})
	return m.server
}

// url 是替 role 这个角色应答的服务地址：路由给该角色的成员配它。地址带着角色名，进来的请求
// 据它认出是替谁发的；测试自己给成员配地址时也可以不带（就是服务本身），这时角色记为空。
func (m *Model) url(role llm.CallRole) string {
	return m.server.URL + "/" + string(role)
}

// RouterOption 配置假模型交出的路由。
type RouterOption func(*routerConfig)

type routerConfig struct {
	retry llm.RetryOptions
}

// WithRetry 给路由配上重试策略（不给即各类错误都不重试）。
func WithRetry(opts llm.RetryOptions) RouterOption {
	return func(c *routerConfig) { c.retry = opts }
}

// Router 构造一个模型路由：每个角色都落到本假模型，请求经真实的协议适配器发出。
func (m *Model) Router(tb testing.TB, opts ...RouterOption) *llm.Router {
	tb.Helper()
	m.Server(tb)
	var cfg routerConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	return llm.NewRouterWithOpts(routerStore{m: m}, cfg.retry)
}

// routerStore 是路由要的配置查询：每个角色一名成员，成员的服务地址带着角色名。
type routerStore struct{ m *Model }

func (s routerStore) Pools(context.Context) (map[llm.CallRole][]llm.PoolMember, error) {
	out := make(map[llm.CallRole][]llm.PoolMember, len(s.m.roles))
	for _, role := range s.m.roles {
		out[role] = []llm.PoolMember{{Code: memberPrefix + string(role), Tier: 1, Enabled: true, HasKey: true, ContextWindow: contextWindow}}
	}
	return out, nil
}

func (s routerStore) GetProviderSpec(_ context.Context, code string) (llm.ProviderSpec, error) {
	role, ok := s.m.roleOf(code)
	if !ok {
		return llm.ProviderSpec{}, fmt.Errorf("llmtest: 没有 provider %q", code)
	}
	return llm.ProviderSpec{
		Code: code, Type: s.m.protocol, BaseURL: s.m.url(role), Model: modelName, APIKey: s.m.apiKey,
		AuthScheme: llm.DefaultAuthScheme(s.m.protocol), MaxTokens: maxTokens,
		ContextWindow: contextWindow, SupportsVision: s.m.vision,
	}, nil
}

// roleOf 由成员编号取角色名；不是本假模型的成员时 ok 为假。
func (m *Model) roleOf(code string) (llm.CallRole, bool) {
	role, ok := strings.CutPrefix(code, memberPrefix)
	if !ok || !slices.Contains(m.roles, llm.CallRole(role)) {
		return "", false
	}
	return llm.CallRole(role), true
}

// serve 处理一次调用：核对凭据、解出请求、按脚本应答。路径的第一段是角色名（见 URL）。
func (m *Model) serve(w http.ResponseWriter, r *http.Request) {
	if got, want := credentialOf(r), m.credential(); got != want {
		writeJSON(w, http.StatusUnauthorized, errorBody(m.protocol, http.StatusUnauthorized,
			fmt.Sprintf("llmtest: 凭据头不对（收到 %q，应为本假模型配的那一把）", got)))
		return
	}
	call, err := m.decode(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{"message": err.Error()}})
		return
	}
	step, ok := m.answer(call)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": map[string]any{"message": "llmtest: 脚本已用完，没有下一步应答"},
		})
		return
	}
	resp, err := step(call)
	if err != nil {
		var fault *Fault
		if errors.As(err, &fault) {
			if fault.Cut && !streams(m.protocol, call.Stream) {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]any{
					"message": "llmtest: 脚本这一步是中途断开的流，而这次调用没有走流式（运行时要配了讲述者才走流式）",
				}})
				return
			}
			fault.write(w, r, m.protocol, call.Model, resp)
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]any{"message": err.Error()}})
		return
	}
	normalize(&resp)
	if streams(m.protocol, call.Stream) {
		writeStream(w, m.protocol, call.Model, resp, false)
		return
	}
	writeResult(w, m.protocol, call.Model, resp)
}

// streams 报告这次调用是不是按流式应答：调用方要了流式，或者协议的适配器只有流式这一条链路。
func streams(protocol string, stream bool) bool {
	return stream || protocol == llm.ProviderTypeAnthropicMessages
}

// credential 是本假模型认的那一把凭据头（按协议的标准鉴权方式），credentialOf 取请求送来的那
// 一个：两把对不上就是 401——出站凭据的改写如果走了样，经假模型的每个测试都会变红。
func (m *Model) credential() string {
	if llm.DefaultAuthScheme(m.protocol) == llm.AuthXAPIKey {
		return "X-Api-Key: " + m.apiKey
	}
	return "Authorization: Bearer " + m.apiKey
}

func credentialOf(r *http.Request) string {
	if v := r.Header.Get("X-Api-Key"); v != "" {
		return "X-Api-Key: " + v
	}
	if v := r.Header.Get("Authorization"); v != "" {
		return "Authorization: " + v
	}
	return ""
}

// normalize 补齐脚本应答里留空的字段：调用编号、缺省的结束原因与用量。
func normalize(resp *llm.Response) {
	for i := range resp.ToolCalls {
		if resp.ToolCalls[i].ID == "" {
			resp.ToolCalls[i].ID = fmt.Sprintf("call-%d", i+1)
		}
		if len(resp.ToolCalls[i].Arguments) == 0 {
			resp.ToolCalls[i].Arguments = json.RawMessage("{}")
		}
	}
	if resp.FinishReason == "" {
		if len(resp.ToolCalls) > 0 {
			resp.FinishReason = "tool_calls"
		} else {
			resp.FinishReason = "stop"
		}
	}
	if resp.Usage == (llm.Usage{}) {
		resp.Usage = llm.Usage{InTokens: 1, OutTokens: 1}
	}
}

// writeJSON 写一个 JSON 响应。
func writeJSON(w http.ResponseWriter, status int, body any) {
	out, err := json.Marshal(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

// pieces 把一段正文切成至多 n 片，供流式应答逐片发出：聚合方得把多帧拼回原文。
func pieces(s string, n int) []string {
	if s == "" {
		return nil
	}
	runes := []rune(s)
	if len(runes) <= n {
		return []string{s}
	}
	size := (len(runes) + n - 1) / n
	var out []string
	for start := 0; start < len(runes); start += size {
		out = append(out, string(runes[start:min(start+size, len(runes))]))
	}
	return out
}
