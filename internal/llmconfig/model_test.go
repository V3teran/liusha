package llmconfig

import (
	"errors"
	"strings"
	"testing"

	fwllm "github.com/V3teran/liusha/internal/framework/llm"
)

func validParams() ProviderParams {
	return ProviderParams{
		Code: "p", DisplayName: "主力", Type: ProviderTypeAnthropicMessages, BaseURL: "https://api.example.com",
		DefaultModel: "m", ContextWindow: 128000, MaxTokens: 8192,
		AuthScheme: AuthXAPIKey, OutputLimitParam: OutputLimitMaxTokens,
	}
}

func TestProviderParamsValidate(t *testing.T) {
	cases := []struct {
		name  string
		mod   func(*ProviderParams)
		valid bool
	}{
		{"合法", func(*ProviderParams) {}, true},
		{"合法思考深度", func(p *ProviderParams) { p.ReasoningEffort = string(fwllm.ReasoningEffortHigh) }, true},
		{"思考深度不在档位表里", func(p *ProviderParams) { p.ReasoningEffort = "xhigh" }, false},
		{"思考深度在 Chat Completions 下同样合法", func(p *ProviderParams) {
			p.Type = ProviderTypeOpenAIChatCompletions
			p.ReasoningEffort = string(fwllm.ReasoningEffortMax)
		}, true},
		{"非法协议", func(p *ProviderParams) { p.Type = "foo" }, false},
		{"Base URL 无协议", func(p *ProviderParams) { p.BaseURL = "api.example.com" }, false},
		{"Base URL 非 http", func(p *ProviderParams) { p.BaseURL = "ftp://x" }, false},
		{"Base URL 无主机", func(p *ProviderParams) { p.BaseURL = "https://" }, false},
		{"Base URL 带账号密码", func(p *ProviderParams) { p.BaseURL = "https://user:pass@api.example.com" }, false},
		{"Base URL 只带用户名", func(p *ProviderParams) { p.BaseURL = "https://sk-secret@api.example.com" }, false},
		{"显示名称空白", func(p *ProviderParams) { p.DisplayName = "  " }, false},
		{"默认模型空白", func(p *ProviderParams) { p.DefaultModel = "  " }, false},
		{"上下文窗口为 0", func(p *ProviderParams) { p.ContextWindow = 0 }, false},
		{"max_tokens 为负", func(p *ProviderParams) { p.MaxTokens = -1 }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := validParams()
			tc.mod(&p)
			err := p.Validate()
			if tc.valid && err != nil {
				t.Fatalf("应合法: %v", err)
			}
			if !tc.valid && !errors.Is(err, ErrInvalid) {
				t.Fatalf("应返回 ErrInvalid，got %v", err)
			}
		})
	}
}

func TestProviderHasKey(t *testing.T) {
	cases := []struct {
		name string
		p    Provider
		want bool
	}{
		{"已加密落库", Provider{EncryptedAPIKey: []byte("x")}, true},
		{"未设置密钥", Provider{}, false},
	}
	for _, tc := range cases {
		if got := tc.p.HasKey(); got != tc.want {
			t.Fatalf("%s: want %v, got %v", tc.name, tc.want, got)
		}
	}
}

// 地址归一只由协议规则推出：去尾斜杠、去误粘的操作路径；Anthropic 再去末尾 /v1。
func TestNormalizeBaseURL(t *testing.T) {
	cases := []struct {
		protocol, in, want string
	}{
		{ProviderTypeOpenAIChatCompletions, " https://api.example.com/v1/ ", "https://api.example.com/v1"},
		{ProviderTypeOpenAIChatCompletions, "https://api.example.com/v1/chat/completions", "https://api.example.com/v1"},
		{ProviderTypeOpenAIChatCompletions, "https://api.example.com/v1/models", "https://api.example.com/v1"},
		{ProviderTypeOpenAIChatCompletions, "https://relay.example.com", "https://relay.example.com"},
		{ProviderTypeOpenAIChatCompletions, "https://api.example.com/anthropic", "https://api.example.com/anthropic"},
		{ProviderTypeAnthropicMessages, "https://api.example.com/anthropic/v1/messages", "https://api.example.com/anthropic"},
		{ProviderTypeAnthropicMessages, "https://api.example.com/v1", "https://api.example.com"},
		{ProviderTypeAnthropicMessages, "https://api.example.com/anthropic/", "https://api.example.com/anthropic"},
		{ProviderTypeAnthropicMessages, "not a url", "not a url"},
	}
	for _, tc := range cases {
		if got := NormalizeBaseURL(tc.protocol, tc.in); got != tc.want {
			t.Fatalf("%s %q: want %q, got %q", tc.protocol, tc.in, tc.want, got)
		}
	}
}

// 归一填充请求画像缺省值：鉴权方式取协议标准方式；anthropic 的输出上限字段恒为 max_tokens。
func TestProviderParamsNormalize(t *testing.T) {
	o := ProviderParams{Type: ProviderTypeOpenAIChatCompletions, BaseURL: "https://x/v1/", DefaultModel: " m "}
	o.Normalize()
	if o.AuthScheme != AuthBearer || o.OutputLimitParam != OutputLimitMaxTokens || o.BaseURL != "https://x/v1" || o.DefaultModel != "m" {
		t.Fatalf("openai 缺省归一错误: %+v", o)
	}
	a := ProviderParams{Type: ProviderTypeAnthropicMessages, BaseURL: "https://x/v1", OutputLimitParam: OutputLimitMaxCompletionTokens}
	a.Normalize()
	if a.AuthScheme != AuthXAPIKey || a.OutputLimitParam != OutputLimitMaxTokens || a.BaseURL != "https://x" {
		t.Fatalf("anthropic 缺省归一错误: %+v", a)
	}
	kept := ProviderParams{Type: ProviderTypeAnthropicMessages, BaseURL: "https://x", AuthScheme: AuthBearer}
	kept.Normalize()
	if kept.AuthScheme != AuthBearer {
		t.Fatal("已记录的鉴权方式不应被缺省值覆盖")
	}
	bad := validParams()
	bad.AuthScheme = "basic"
	if err := bad.Validate(); err == nil {
		t.Fatal("非法鉴权方式应被拒")
	}
}

// 上下文窗口与单次最大输出没填（0）时，归一落成缺省——缺省只有一个出处，落库的行不再有
// 「未设置」；已填的值原样保留。
func TestProviderParamsNormalize_FillsLimitDefaults(t *testing.T) {
	p := ProviderParams{Type: ProviderTypeAnthropicMessages, BaseURL: "https://x", DisplayName: "n", DefaultModel: "m"}
	p.Normalize()
	if p.MaxTokens != DefaultMaxTokens || p.ContextWindow != DefaultContextWindow {
		t.Fatalf("没填的上限应落成缺省 %d / %d，实际 %d / %d", DefaultMaxTokens, DefaultContextWindow, p.MaxTokens, p.ContextWindow)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("落成缺省后应合法: %v", err)
	}
	kept := ProviderParams{Type: ProviderTypeAnthropicMessages, BaseURL: "https://x", MaxTokens: 4096, ContextWindow: 200000}
	kept.Normalize()
	if kept.MaxTokens != 4096 || kept.ContextWindow != 200000 {
		t.Fatalf("已填的值不应被缺省覆盖: %+v", kept)
	}
}

// 缺省取当前旗舰模型的官方上限：上下文 1M、单次输出 128K。它们只是上限，不多花钱；
// 上限小于它的模型，上游拒绝输出上限时运行期自动下调（见 framework/llm）。
func TestLimitDefaults(t *testing.T) {
	if DefaultContextWindow != 1048576 || DefaultMaxTokens != 131072 {
		t.Fatalf("缺省应为 1048576 / 131072，实际 %d / %d", DefaultContextWindow, DefaultMaxTokens)
	}
}

// 档位表由低到高四档；空串是「没设置」，不是一档。
func TestReasoningEfforts(t *testing.T) {
	want := []fwllm.ReasoningEffort{fwllm.ReasoningEffortLow, fwllm.ReasoningEffortMedium, fwllm.ReasoningEffortHigh, fwllm.ReasoningEffortMax}
	if len(fwllm.ReasoningEfforts) != len(want) {
		t.Fatalf("档位应为 %v，实际 %v", want, fwllm.ReasoningEfforts)
	}
	for i, e := range fwllm.ReasoningEfforts {
		if e != want[i] {
			t.Fatalf("档位应为 %v，实际 %v", want, fwllm.ReasoningEfforts)
		}
	}
	for effort, valid := range map[string]bool{"": true, "low": true, "max": true, "none": false, "xhigh": false} {
		if err := ReasoningEffortError(effort); (err == nil) != valid {
			t.Errorf("ReasoningEffortError(%q) = %v，合法应为 %v", effort, err, valid)
		}
	}
}

// OpenAI Responses 协议：输出上限字段随协议落定为 max_output_tokens，别的写法被拒；
// 地址归一去掉误粘的 /responses。
func TestProviderParams_ResponsesProtocol(t *testing.T) {
	p := ProviderParams{Type: ProviderTypeOpenAIResponses, BaseURL: "https://x/v1/responses", DisplayName: "n", DefaultModel: "m"}
	p.Normalize()
	if p.OutputLimitParam != OutputLimitMaxOutputTokens {
		t.Fatalf("Responses 的输出上限字段应落定为 max_output_tokens，实际 %q", p.OutputLimitParam)
	}
	if p.BaseURL != "https://x/v1" {
		t.Fatalf("误粘的 /responses 应去掉，实际 %q", p.BaseURL)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("应合法: %v", err)
	}
	for _, typ := range ProviderTypes {
		q := p
		q.Type = typ
		q.Normalize()
		if err := q.Validate(); err != nil {
			t.Errorf("%s：归一后应合法，实际 %v", typ, err)
		}
	}
	wrong := p
	wrong.OutputLimitParam = OutputLimitMaxTokens
	if err := wrong.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Responses 不接受 max_tokens，应被拒，实际 %v", err)
	}
	// 换了协议、留着他协议的字段：归一按新协议落回它认的值（Chat Completions 认的两个之一之外按 max_tokens）
	switched := p
	switched.Type, switched.OutputLimitParam = ProviderTypeOpenAIChatCompletions, OutputLimitMaxOutputTokens
	switched.Normalize()
	if switched.OutputLimitParam != OutputLimitMaxTokens {
		t.Fatalf("换成 Chat Completions 后输出上限字段应落回 max_tokens，实际 %q", switched.OutputLimitParam)
	}
	if ProtocolLabel(ProviderTypeOpenAIResponses) != "OpenAI Responses" {
		t.Fatalf("展示名应为 OpenAI Responses，实际 %q", ProtocolLabel(ProviderTypeOpenAIResponses))
	}
}

// 已存的密钥只发给同源的地址：协议、主机、端口都相同才算，端口没写按协议的缺省补；路径与查询串
// 不比；解析不出地址的按不同源处理。
func TestSameOrigin(t *testing.T) {
	cases := []struct {
		name, a, b string
		want       bool
	}{
		{"同一个地址", "https://api.example.com/v1", "https://api.example.com/v1", true},
		{"路径不同", "https://api.example.com/v1", "https://api.example.com/v1/chat/completions", true},
		{"查询串不同", "https://api.example.com/v1", "https://api.example.com/v1?x=1", true},
		{"主机不分大小写", "https://API.Example.com/v1", "https://api.example.com/v1", true},
		{"缺省端口与显式端口相同", "https://api.example.com/v1", "https://api.example.com:443/v1", true},
		{"http 的缺省端口", "http://127.0.0.1:80/v1", "http://127.0.0.1/v1", true},
		{"换了主机", "https://api.example.com/v1", "https://evil.example.com/v1", false},
		{"换了端口", "https://api.example.com/v1", "https://api.example.com:8443/v1", false},
		{"换了协议", "https://api.example.com/v1", "http://api.example.com/v1", false},
		{"一边解析不出", "https://api.example.com/v1", "", false},
		{"都不是地址", "sk-secret", "sk-secret", false},
		{"IPv6 同源", "http://[::1]:8080/v1", "http://[::1]:8080/other", true},
	}
	for _, tc := range cases {
		if got := SameOrigin(tc.a, tc.b); got != tc.want {
			t.Errorf("SameOrigin(%q, %q) = %v，应为 %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// Origin 只留协议、主机与端口：地址里写了账号密码也不带出来（它要拼进给操作者看的报错）。
func TestOrigin(t *testing.T) {
	cases := map[string]string{
		"https://api.example.com/v1?x=1":          "https://api.example.com",
		"https://user:pass@api.example.com/v1":    "https://api.example.com",
		"https://API.Example.com:8443/v1":         "https://api.example.com:8443",
		"http://127.0.0.1:8888/search":            "http://127.0.0.1:8888",
		"http://[::1]:8080/v1":                    "http://[::1]:8080",
		"http://[2001:db8::1]/v1":                 "http://[2001:db8::1]",
		"":                                        "",
		"sk-secret":                               "",
		"https://user:pass@sk-secret.example.com": "https://sk-secret.example.com",
	}
	for raw, want := range cases {
		if got := Origin(raw); got != want {
			t.Errorf("Origin(%q) = %q，应为 %q", raw, got, want)
		}
	}
}

// StoredKeyError 只在同源时放行：路径怎么改不算换服务。不同源回 ErrInvalid（接口层按它收敛为
// 400），文案带上已存的地址——只有协议、主机、端口，不带账号密码、路径与查询串。
func TestStoredKeyError(t *testing.T) {
	same := [][2]string{
		{"https://api.example.com/v1", "https://api.example.com/v1"},
		{"https://api.example.com/v1", "https://API.example.com:443"},
		{"https://api.example.com/v1", "https://api.example.com/v2/chat/completions"},
		{"http://127.0.0.1:8888/search", "http://127.0.0.1:8888/other?x=1"},
	}
	for _, pair := range same {
		if err := StoredKeyError(pair[0], pair[1]); err != nil {
			t.Errorf("StoredKeyError(%q, %q) 同源应放行，得 %v", pair[0], pair[1], err)
		}
	}
	different := [][2]string{
		{"https://api.example.com/v1", "https://relay.example.com/v1"},
		{"https://api.example.com/v1", "https://api.example.com.evil.example/v1"},
		{"https://api.example.com/v1", "http://api.example.com/v1"},
		{"https://api.example.com/v1", "https://api.example.com:8443/v1"},
		{"https://api.example.com/v1", ""},
		{"", "https://api.example.com/v1"},
	}
	for _, pair := range different {
		err := StoredKeyError(pair[0], pair[1])
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "已存的密钥只属于它原来那家服务") {
			t.Errorf("StoredKeyError(%q, %q) 不同源应回 ErrInvalid 并说明原因，得 %v", pair[0], pair[1], err)
		}
	}
	err := StoredKeyError("https://user:pass@API.example.com:8443/v1?key=sk-in-url", "https://relay.example.com/v1")
	if !strings.Contains(err.Error(), "（https://api.example.com:8443）") {
		t.Errorf("文案应带上已存的地址，得 %q", err)
	}
	for _, part := range []string{"user", "pass", "sk-in-url", "/v1"} {
		if strings.Contains(err.Error(), part) {
			t.Errorf("文案不应带出已存地址里的 %q：%q", part, err)
		}
	}
	if err := StoredKeyError("", "https://api.example.com/v1"); strings.Contains(err.Error(), "（") {
		t.Errorf("已存的地址解析不出时只给前半句，得 %q", err)
	}
}
