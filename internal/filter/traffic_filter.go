package filter

import (
	"net/http"

	"github.com/V3teran/liusha/internal/config"
)

// TrafficFilter 责任链门面：构造时一次性根据 ProxyConfig 装好链；运行时不可变。
//
// 链本身不可变，构建一次即复用（热改时整条换入新链），避免每条流量重建链造成的
// 开销与不一致风险。
type TrafficFilter struct {
	chain *Chain
}

// NewTrafficFilter 按给定 ProxyConfig 一次性组装责任链。
//
//	链顺序（任一拒绝即终止）：
//	  Method → Protocol → Host(白+黑) → Suffix → ContentType → StatusCode
//
// 消息体大小不在链上：大的交换照样采集，消息体按采集上限截断，截断处随快照记下（见 proxy 的
// bodyCapture）。曾经声明长度超限的整笔交换都不采，而分块传输的同样大小只截前一段——同一件事
// 两种结局，大上传因此整笔不入库。
func NewTrafficFilter(cfg config.ProxyConfig) *TrafficFilter {
	chain := NewChain()
	if len(cfg.ExcludeMethods) > 0 {
		chain.Add(NewMethodFilter(cfg.ExcludeMethods))
	}
	// 协议升级黑名单：名单为空即不按 Upgrade 过滤（出厂名单 [websocket] 由配置模板给出）。
	if len(cfg.ExcludeUpgradeProtocols) > 0 {
		chain.Add(NewProtocolFilter(cfg.ExcludeUpgradeProtocols))
	}
	chain.Add(NewHostFilter(cfg.AllowHosts, cfg.ExcludeHosts))
	if len(cfg.ExcludeSuffixes) > 0 {
		chain.Add(NewSuffixFilter(cfg.ExcludeSuffixes))
	}
	if len(cfg.ExcludeContentTypes) > 0 {
		chain.Add(NewContentTypeFilter(cfg.ExcludeContentTypes))
	}
	if len(cfg.ExcludeStatusCodes) > 0 {
		chain.Add(NewStatusCodeFilter(cfg.ExcludeStatusCodes))
	}

	return &TrafficFilter{chain: chain}
}

// ShouldProcess 统一入口：true=保留，false+reason=丢弃。
func (f *TrafficFilter) ShouldProcess(req *http.Request, resp *http.Response) (bool, string) {
	return f.chain.ShouldProcess(req, resp)
}
