// Package websearch 是公开网页的检索：向部署方接入的搜索服务发一次查询，取回网页结果列表。
//
// 搜索服务按协议接入（与模型接入同一个原则：协议名取「厂商 + 接口名」）。每种协议知道自己
// 怎么发请求、怎么读结果、怎么报故障——故障分得清「没有结果」「暂时不可用」「接入有误」，
// 交给模型的说法因此各不相同（见 Failure）。部署方可以按顺序接入多个服务：排在前面的
// 暂时不可用或接入有误时，同一次检索自动换下一个（见 Chain）。
package websearch

import (
	"errors"
	"net/url"
	"slices"
)

// Protocol 是搜索服务的协议。
type Protocol string

// 支持的协议。新增一种：在这里加常量与 protocols 条目、实现它的请求与解析（search 的分派），
// 再加一个迁移放宽 web_search_service 的 CHECK（store 的集成测试按 Protocols 逐个核对）。
const (
	// ProtocolTavily：面向智能体的检索接口（POST JSON，Bearer 密钥）。
	ProtocolTavily Protocol = "tavily_search"
	// ProtocolBocha：博查网页搜索接口（POST JSON，Bearer 密钥）。
	ProtocolBocha Protocol = "bocha_web_search"
	// ProtocolSearXNG：自建的开源元搜索实例的 JSON 输出（GET；不要密钥，实例前面加了鉴权时可带）。
	ProtocolSearXNG Protocol = "searxng_search"
)

// ProtocolSpec 是一种协议的接入要点：页面据此渲染表单，保存据此校验。
type ProtocolSpec struct {
	Protocol        Protocol `json:"protocol"`
	Label           string   `json:"label"`            // 页面上的名称
	DefaultEndpoint string   `json:"default_endpoint"` // 服务地址的缺省值；空 = 必须填写（自建的实例没有公共地址）
	KeyRequired     bool     `json:"key_required"`
}

// protocols 是全部协议的接入要点，顺序即页面上的列出顺序。
var protocols = []ProtocolSpec{
	{ProtocolTavily, "Tavily", "https://api.tavily.com/search", true},
	{ProtocolBocha, "博查", "https://api.bochaai.com/v1/web-search", true},
	{ProtocolSearXNG, "SearXNG", "", false},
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

// ErrUnknownProtocol 是协议不在 Protocols 之内。
var ErrUnknownProtocol = errors.New("不支持的搜索服务协议")

// Validate 校验一个搜索服务的接入配置：协议已知、地址是带主机的 http(s) 地址（空地址落协议的
// 缺省值，没有缺省值的必须填）、需要密钥的协议有密钥。返回落定后的地址。
func Validate(p Protocol, endpoint string, hasKey bool) (string, error) {
	spec, ok := p.Spec()
	if !ok {
		return "", ErrUnknownProtocol
	}
	if endpoint == "" {
		endpoint = spec.DefaultEndpoint
	}
	if endpoint == "" {
		return "", errors.New(spec.Label + " 没有公共地址：填写自建实例的搜索地址（如 http://127.0.0.1:8888/search）")
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("服务地址须为 http:// 或 https:// 开头的完整地址")
	}
	if u.User != nil {
		return "", errors.New("服务地址里不要写账号密码：密钥填在密钥一栏")
	}
	if spec.KeyRequired && !hasKey {
		return "", errors.New(spec.Label + " 需要密钥")
	}
	return endpoint, nil
}
