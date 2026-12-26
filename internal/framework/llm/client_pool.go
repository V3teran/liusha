package llm

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	openai "github.com/sashabaranov/go-openai"
)

// llmHTTPClient 是 LLM 出站连接的共享 HTTP client。
//
// 超时只布在建连阶段（拨号/TLS），兜底连不上的对端；生成耗时只由业务侧的单调用
// 看门狗控制。不设 Client.Timeout：流式响应可合法运行数分钟，整体超时会掐断活流。
// 也不设响应头超时：非流式调用的响应头要等整段生成完才返回，响应头超时等于给生成
// 长度设上限，超过它的正常生成会被掐断、再被重试，重复消耗额度。
func llmHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			IdleConnTimeout:     90 * time.Second,
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 10,
			// 跟随全局开关：测试把 DefaultTransport 的 keep-alive 关掉时，这里的池子
			// 一样不留空闲连接（goroutine 泄漏检查看到的就是它们）。生产上恒为 false。
			DisableKeepAlives: defaultTransport().DisableKeepAlives,
		},
	}
}

// defaultTransport 是标准库的默认 Transport（类型恒定）；有人换成自定义 RoundTripper 时退回零值。
func defaultTransport() *http.Transport {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		return t
	}
	return &http.Transport{}
}

// credentialTransport 是出站凭据的唯一出口：清掉请求上所有凭据头（SDK 自带的、
// 以及 SDK 从环境变量 ANTHROPIC_API_KEY / ANTHROPIC_AUTH_TOKEN 自动注入的外来值），
// 再按 provider 记录的鉴权方式只写一个。两个 SDK 的鉴权行为因此完全一致且可预期——
// 出站请求不携带任何我们不控制的凭据（兼容网关普遍优先读 Authorization，外来
// 占位值会让真实密钥被无视）。
type credentialTransport struct {
	next   http.RoundTripper
	key    string
	scheme AuthScheme
}

// credentialHeaders 是会被清掉重写的凭据头。
var credentialHeaders = []string{"Authorization", "X-Api-Key", "Api-Key"}

func (t *credentialTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	for _, h := range credentialHeaders {
		r.Header.Del(h)
	}
	switch t.scheme {
	case AuthXAPIKey:
		r.Header.Set("X-Api-Key", t.key)
	default:
		r.Header.Set("Authorization", "Bearer "+t.key)
	}
	resp, err := t.next.RoundTrip(r)
	if err == nil && resp.StatusCode >= http.StatusBadRequest {
		if c := responseCaptureFrom(req.Context()); c != nil {
			c.record(resp.Header)
		}
	}
	return resp, err
}

// responseCapture 记下一次调用里最后一个错误响应的响应头。OpenAI Chat Completions 的 SDK
// 错误对象不带响应头，限流的恢复时刻（标准的 Retry-After 头）只能在传输层取：适配器在发请求
// 的 ctx 上挂一个 responseCapture，包装错误时从这里读。
type responseCapture struct {
	mu     sync.Mutex
	header http.Header
}

type responseCaptureKey struct{}

// withResponseCapture 返回挂着新 responseCapture 的 ctx。
func withResponseCapture(ctx context.Context) (context.Context, *responseCapture) {
	c := &responseCapture{}
	return context.WithValue(ctx, responseCaptureKey{}, c), c
}

func responseCaptureFrom(ctx context.Context) *responseCapture {
	c, _ := ctx.Value(responseCaptureKey{}).(*responseCapture)
	return c
}

func (c *responseCapture) record(h http.Header) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.header = h.Clone()
}

// Header 返回最后一个错误响应的响应头（没有时为 nil；对 nil 的 capture 同样安全）。
func (c *responseCapture) Header() http.Header {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.header
}

// maxRedirects 与 net/http 默认上限一致。
const maxRedirects = 10

// sameOriginRedirect 只允许同源（协议 + 主机 + 端口）重定向。credentialTransport 在每次
// 往返都写入凭据（包括跟随重定向后的请求），net/http 跨主机时去掉敏感头的保护对它无效；
// 跨源重定向因此一律拒绝——否则 provider 密钥会交给重定向目标，HTTPS→HTTP 降级同理。
func sameOriginRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("重定向超过 %d 次", maxRedirects)
	}
	from := via[0].URL
	if !sameOrigin(from, req.URL) {
		return fmt.Errorf("拒绝跨源重定向 %s → %s（请求携带 provider 密钥）；请把 Base URL 改为最终地址",
			originOf(from), originOf(req.URL))
	}
	return nil
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func originOf(u *url.URL) string { return u.Scheme + "://" + u.Host }

// credentialedHTTPClient 返回按鉴权方式改写凭据头、只跟随同源重定向的 HTTP client。
func credentialedHTTPClient(key string, scheme AuthScheme) *http.Client {
	c := llmHTTPClient()
	c.Transport = &credentialTransport{next: c.Transport, key: key, scheme: scheme}
	c.CheckRedirect = sameOriginRedirect
	return c
}

// ClientPool 按 (baseURL, key, 鉴权方式) 单例化底层 HTTP client（OpenAI compat / Anthropic），
// 让 Generator 跨 task 共享 http 连接池，修复 v1 Factory 缓存 Generator
// 导致跨 task tools 错乱的并发 bug。
type ClientPool struct {
	mu        sync.Mutex
	openai    map[string]*openai.Client
	anthropic map[string]*anthropic.Client
	http      map[string]*http.Client // 不经 SDK、直接发 HTTP 的适配器（Responses）共用的 client
	transport []*http.Client          // 池内创建的 HTTP client（Close 释放其空闲连接）
	// outputLimits 记住各账户（服务地址 + 密钥）上各模型被上游接受过的最大输出上限：配置的值
	// 被上游嫌大而拒绝时降下来重发，结论记在这里（见 OutputLimit）。
	outputLimits map[string]int
}

// NewClientPool 构造空池。
func NewClientPool() *ClientPool {
	return &ClientPool{
		openai:    make(map[string]*openai.Client),
		anthropic: make(map[string]*anthropic.Client),
		http:      make(map[string]*http.Client),
	}
}

// poolKey 是 client 的复用键。scheme 为空时按协议标准方式归一，避免同一配置两份 client。
func poolKey(baseURL, apiKey string, scheme AuthScheme) string {
	return baseURL + "|" + string(scheme) + "|" + apiKey
}

// GetOrCreateOpenAI 按 baseURL+apiKey+鉴权方式共享 OpenAI 兼容 client。
// baseURL 空字符串走 OpenAI 官方默认；scheme 空 = Bearer（协议标准）。
func (p *ClientPool) GetOrCreateOpenAI(baseURL, apiKey string, scheme AuthScheme) (*openai.Client, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("ClientPool: openai apikey 必填")
	}
	if scheme == "" {
		scheme = DefaultAuthScheme(ProviderTypeOpenAIChatCompletions)
	}
	key := poolKey(baseURL, apiKey, scheme)
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.openai[key]; ok {
		return c, nil
	}
	cfg := openai.DefaultConfig(apiKey)
	if baseURL != "" {
		cfg.BaseURL = baseURL
	}
	cfg.HTTPClient = p.newHTTPClient(apiKey, scheme)
	c := openai.NewClientWithConfig(cfg)
	p.openai[key] = c
	return c, nil
}

// GetOrCreateAnthropicMessages 按 baseURL+apiKey+鉴权方式共享 Anthropic client。
// scheme 空 = x-api-key（协议标准）。
func (p *ClientPool) GetOrCreateAnthropicMessages(baseURL, apiKey string, scheme AuthScheme) (*anthropic.Client, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("ClientPool: anthropic apikey 必填")
	}
	if scheme == "" {
		scheme = DefaultAuthScheme(ProviderTypeAnthropicMessages)
	}
	key := poolKey(baseURL, apiKey, scheme)
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.anthropic[key]; ok {
		return c, nil
	}
	opts := []option.RequestOption{
		option.WithAPIKey(apiKey), // SDK 前置校验需要；实际凭据头由 credentialTransport 统一改写
		option.WithHTTPClient(p.newHTTPClient(apiKey, scheme)),
		// 重试只在重试层做一处：SDK 自带的重试在退避期间占着在途名额，也不看额度窗口
		option.WithMaxRetries(0),
	}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	c := anthropic.NewClient(opts...)
	p.anthropic[key] = &c
	return &c, nil
}

// GetOrCreateHTTP 按 baseURL+apiKey+鉴权方式共享一个带凭据的 HTTP client，给不经 SDK、
// 直接发 HTTP 的适配器（Responses）用：出站凭据只有这一个出口，与两个 SDK client 同一套
// 传输层（清掉外来凭据头、只写记录的那一种、跨源重定向不带密钥）。
func (p *ClientPool) GetOrCreateHTTP(baseURL, apiKey string, scheme AuthScheme) (*http.Client, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("ClientPool: http apikey 必填")
	}
	if scheme == "" {
		scheme = DefaultAuthScheme(ProviderTypeOpenAIChatCompletions)
	}
	key := poolKey(baseURL, apiKey, scheme)
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.http[key]; ok {
		return c, nil
	}
	c := p.newHTTPClient(apiKey, scheme)
	p.http[key] = c
	return c, nil
}

// newHTTPClient 创建按鉴权方式改写凭据头的 HTTP client 并登记（调用方持锁）。
func (p *ClientPool) newHTTPClient(apiKey string, scheme AuthScheme) *http.Client {
	c := credentialedHTTPClient(apiKey, scheme)
	p.transport = append(p.transport, c)
	return c
}

// Close 释放池内全部 client 并关闭其空闲连接。用于生命周期有界的池（如单次 provider 实测）：
// 池里的 client 以明文密钥为复用键，用完即弃，不让临时输入的凭据驻留在进程里。
func (p *ClientPool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.transport {
		c.CloseIdleConnections()
	}
	p.openai = make(map[string]*openai.Client)
	p.anthropic = make(map[string]*anthropic.Client)
	p.transport = nil
}
