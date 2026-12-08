// Package search 是公开网络上的检索：向部署方接入的搜索服务发一次查询，取回结果列表。检索的
// 对象分两种（Target）：网页（web_search）与代码托管平台上的代码（code_search）。
//
// 搜索服务按协议接入（与模型接入同一个原则：协议名取「厂商 + 接口名」）。每种协议知道自己
// 怎么发请求、怎么读结果、怎么报故障——故障分得清「没有结果」「暂时不可用」「接入有误」，
// 交给模型的说法因此各不相同（见 Failure）。同一种对象可以按顺序接入多个服务：排在前面的
// 暂时不可用或接入有误时，同一次检索自动换下一个（见 Chain）。一次检索取回一批结果，在进程
// 内缓存一阵，翻页从缓存里取、不再请求服务（见 Pages）。
package search

import (
	"errors"
	"net/url"
	"slices"
	"strings"
)

// Target 是检索的对象：一个协议只检索一种对象，检索链按对象分开装配。
type Target string

const (
	// TargetWeb 是公开网页：结果是标题、地址、摘要。
	TargetWeb Target = "web"
	// TargetCode 是代码托管平台上的代码：结果是仓库与文件路径、命中的代码片段、原文地址。
	TargetCode Target = "code"
)

// Protocol 是搜索服务的协议。
type Protocol string

// 支持的协议。新增一种：在这里加常量与 protocols 条目、实现它的请求与解析（Service.fetch 的
// 分派），再加一个迁移放宽 search_service 的 CHECK（store 的集成测试按 Protocols 逐个核对）。
const (
	// ProtocolTavily：面向智能体的检索接口（POST JSON，Bearer 密钥）。
	ProtocolTavily Protocol = "tavily_search"
	// ProtocolBocha：博查网页搜索接口（POST JSON，Bearer 密钥）。
	ProtocolBocha Protocol = "bocha_web_search"
	// ProtocolSearXNG：自建的开源元搜索实例的 JSON 输出（GET；不要密钥，实例前面加了鉴权时可带）。
	ProtocolSearXNG Protocol = "searxng_search"
	// ProtocolSogou：搜狗网页搜索的结果页（GET，不要密钥；从结果页读出标题、真实地址与摘要）。
	ProtocolSogou Protocol = "sogou_web_search"
	// Protocol360：360 搜索的结果页（GET，不要密钥）。
	Protocol360 Protocol = "360_web_search"
	// ProtocolDuckDuckGo：DuckDuckGo 不依赖脚本的 HTML 结果页（POST 表单，不要密钥）。
	ProtocolDuckDuckGo Protocol = "duckduckgo_html_search"
	// ProtocolGitHubCode：GitHub 的代码搜索接口（GET JSON，Bearer 令牌；不带令牌不能用）。
	ProtocolGitHubCode Protocol = "github_code_search"
)

// ProtocolSpec 是一种协议的接入要点：页面据此渲染表单，保存据此校验。
type ProtocolSpec struct {
	Protocol        Protocol `json:"protocol"`
	Target          Target   `json:"target"`
	Label           string   `json:"label"`            // 页面上的名称
	DefaultEndpoint string   `json:"default_endpoint"` // 服务地址的缺省值；空 = 必须填写（自建的实例没有公共地址）
	KeyRequired     bool     `json:"key_required"`
	// Scraped：读的是给人看的结果页而不是接口。没有用量约定，页面改版或被识别为自动请求时会读不出
	// 结果——读不出时按暂时不可用处理，自动换下一个服务。
	Scraped bool `json:"scraped"`
}

// protocols 是全部协议的接入要点，顺序即页面上的列出顺序。
var protocols = []ProtocolSpec{
	{ProtocolTavily, TargetWeb, "Tavily", "https://api.tavily.com/search", true, false},
	{ProtocolBocha, TargetWeb, "博查", "https://api.bocha.cn/v1/web-search", true, false},
	{ProtocolSearXNG, TargetWeb, "SearXNG", "", false, false},
	{ProtocolSogou, TargetWeb, "搜狗", "https://www.sogou.com/web", false, true},
	{Protocol360, TargetWeb, "360 搜索", "https://www.so.com/s", false, true},
	{ProtocolDuckDuckGo, TargetWeb, "DuckDuckGo", "https://html.duckduckgo.com/html/", false, true},
	{ProtocolGitHubCode, TargetCode, "GitHub 代码", "https://api.github.com/search/code", true, false},
}

// Protocols 返回全部协议的接入要点（副本）。
func Protocols() []ProtocolSpec { return slices.Clone(protocols) }

// Spec 取一种协议的接入要点；未知协议 ok=false。
func (p Protocol) Spec() (ProtocolSpec, bool) {
	for _, s := range protocols {
		if s.Protocol == p {
			return s, true
		}
	}
	return ProtocolSpec{}, false
}

// Label 是协议在页面与报错里的名称（未知协议原样返回）。
func (p Protocol) Label() string {
	if s, ok := p.Spec(); ok {
		return s.Label
	}
	return string(p)
}

// Target 是协议检索的对象（未知协议为空）。
func (p Protocol) Target() Target {
	s, _ := p.Spec()
	return s.Target
}

// ErrUnknownProtocol 是协议不在 Protocols 之内。
var ErrUnknownProtocol = errors.New("不支持的搜索服务协议")

// Config 是一个搜索服务的接入配置（密钥另由调用方处理，这里只看有没有）。
type Config struct {
	Protocol Protocol
	Endpoint string
	Proxy    string // 代理地址；空 = 直连（按进程的环境变量代理）
	HasKey   bool
}

// Validate 校验一个搜索服务的接入配置：协议已知、地址是带主机的 http(s) 地址（空地址落协议的
// 缺省值，没有缺省值的必须填）、代理（填了的话）是 http(s) 或 socks5 代理、需要密钥的协议有
// 密钥。返回落定后的配置。
func Validate(c Config) (Config, error) {
	spec, ok := c.Protocol.Spec()
	if !ok {
		return Config{}, ErrUnknownProtocol
	}
	c.Endpoint, c.Proxy = strings.TrimSpace(c.Endpoint), strings.TrimSpace(c.Proxy)
	if c.Endpoint == "" {
		c.Endpoint = spec.DefaultEndpoint
	}
	if c.Endpoint == "" {
		return Config{}, errors.New(spec.Label + " 没有公共地址：填写自建实例的搜索地址（如 http://127.0.0.1:8888/search）")
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Config{}, errors.New("服务地址须为 http:// 或 https:// 开头的完整地址")
	}
	if u.User != nil {
		return Config{}, errors.New("服务地址里不要写账号密码：密钥填在密钥一栏")
	}
	if c.Proxy != "" {
		if err := validProxy(c.Proxy); err != nil {
			return Config{}, err
		}
	}
	if spec.KeyRequired && !c.HasKey {
		return Config{}, errors.New(spec.Label + " 需要密钥")
	}
	return c, nil
}

// validProxy 校验代理地址：http(s) 或 socks5(h) 协议、带主机与端口、不带账号密码（代理地址明文
// 存放与回显，账号密码不能写在这里）。
func validProxy(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Port() == "" {
		return errors.New("代理地址须为完整地址，如 http://127.0.0.1:7890 或 socks5://127.0.0.1:1080")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return errors.New("代理只支持 http、https 与 socks5")
	}
	if u.User != nil {
		return errors.New("代理地址里不要写账号密码：用不需要认证的本机代理")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return errors.New("代理地址只写协议、主机与端口")
	}
	return nil
}
