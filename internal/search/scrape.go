package search

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

// 读结果页的协议（Scraped）：向搜索引擎给人看的结果页发一次请求，从页面结构里读出标题、真实
// 地址与摘要。结果页里的链接多是引擎自己的跳转地址（经它跳转才到达真实网页，跟随它会被引擎
// 识别为自动请求），真实地址另写在页面的属性里，读的就是它。
//
// 读不出结果时分两种：页面里有引擎「没有结果」的标记，是没有结果；没有标记，是页面被拦截
// （被识别为自动请求，给的是验证页）或改版了——按暂时不可用，同一次检索换下一个服务。

// browserUA 是读结果页时用的 User-Agent：引擎按它给出完整的桌面结果页。
const browserUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// unreadable 是结果页里读不出结果、也没有「没有结果」的标记。
func unreadable(s Service) *Failure {
	return unavailable(s.Name() + " 的结果页里读不出结果（可能被识别为自动请求，或页面改版了）")
}

// fetchPage 取回结果页并解析，另交回最终地址（跟随同处的重定向之后）。
func (s Service) fetchPage(ctx context.Context, r request) (*html.Node, *url.URL, error) {
	r.accept = "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8"
	r.limit = maxPageBytes
	if r.header == nil {
		r.header = map[string]string{}
	}
	r.header["User-Agent"] = browserUA
	data, final, err := s.exchangeResp(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, nil, unreadable(s)
	}
	return doc, final, nil
}

// ─── 搜狗 ────────────────────────────────────────────────────────────────

// searchSogou 读搜狗的结果页。一条结果是一个 vrwrap 块（标题在其中的 h3 里），真实地址写在 r-sech
// 元素的 data-url 上——随版式不同，它在块里面或紧随块之后；标题链接是搜狗的跳转地址（/link?url=…）
// 时以 data-url 为准。
// 被识别为自动请求时搜狗把请求转到 /antispider/。
func (s Service) searchSogou(ctx context.Context, query string) ([]rawResult, error) {
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return nil, misconfigured("服务地址无效")
	}
	q := u.Query()
	q.Set("query", query)
	u.RawQuery = q.Encode()
	doc, final, err := s.fetchPage(ctx, request{method: http.MethodGet, url: u.String(),
		header: map[string]string{"Accept-Language": "zh-CN,zh;q=0.9,en;q=0.8"}})
	if err != nil {
		return nil, err
	}
	if strings.Contains(final.Path, "antispider") {
		return nil, unavailable("搜狗把这次请求识别为自动请求，给了验证页")
	}
	var (
		out     []rawResult
		pending *rawResult
	)
	flush := func() {
		if pending != nil && pending.url != "" {
			out = append(out, *pending)
		}
		pending = nil
	}
	walk(doc, func(n *html.Node) bool {
		switch {
		case hasClass(n, "vrwrap"):
			flush()
			h3 := find(n, func(c *html.Node) bool { return c.Data == "h3" })
			if h3 == nil {
				return false
			}
			r := rawResult{title: text(h3), snippet: textExcept(n, h3)}
			if a := find(h3, func(c *html.Node) bool { return c.Data == "a" }); a != nil {
				if href := attr(a, "href"); absoluteURL(href) && !isHost(href, "sogou.com") {
					r.url = href
				}
			}
			pending = &r
			// 有的版式把 r-sech 放在块里面，有的放在块后面：先在块里找
			if inner := find(n, isSogouTarget); inner != nil {
				pending.url = attr(inner, "data-url")
				flush()
			}
			return false // 块里的内容已读完
		case pending != nil && isSogouTarget(n):
			pending.url = attr(n, "data-url")
			flush()
			return false
		}
		return true
	})
	flush()
	if len(out) == 0 {
		return nil, unreadable(s) // 搜狗对没有结果的查询也给相近的结果，读不出就是没读成
	}
	return out, nil
}

// isSogouTarget 报告元素是不是写着一条结果真实地址的 r-sech 元素。
func isSogouTarget(n *html.Node) bool {
	return hasClassPrefix(n, "r-sech") && absoluteURL(attr(n, "data-url"))
}

// ─── 360 搜索 ────────────────────────────────────────────────────────────

// search360 读 360 搜索的结果页。一条结果是一个 res-list 列表项：标题是 h3 里的链接，真实地址在
// 这个链接的 data-mdurl 上（链接本身是 360 的跳转地址），摘要是 res-desc。没有结果的页面带着
// id 为 no-result 的元素。
func (s Service) search360(ctx context.Context, query string) ([]rawResult, error) {
	u, err := url.Parse(s.Endpoint)
	if err != nil {
		return nil, misconfigured("服务地址无效")
	}
	q := u.Query()
	q.Set("q", query)
	u.RawQuery = q.Encode()
	doc, _, err := s.fetchPage(ctx, request{method: http.MethodGet, url: u.String(),
		header: map[string]string{"Accept-Language": "zh-CN,zh;q=0.9,en;q=0.8"}})
	if err != nil {
		return nil, err
	}
	var out []rawResult
	walk(doc, func(n *html.Node) bool {
		if n.Data != "li" || !hasClass(n, "res-list") {
			return true
		}
		h3 := find(n, func(c *html.Node) bool { return c.Data == "h3" })
		if h3 == nil {
			return false
		}
		a := find(h3, func(c *html.Node) bool { return c.Data == "a" })
		if a == nil {
			return false
		}
		link := attr(a, "data-mdurl")
		if !absoluteURL(link) {
			if href := attr(a, "href"); absoluteURL(href) && !isHost(href, "so.com") {
				link = href
			}
		}
		snippet := ""
		if desc := find(n, func(c *html.Node) bool { return hasClass(c, "res-desc") }); desc != nil {
			snippet = text(desc)
		} else {
			snippet = textExcept(n, h3)
		}
		out = append(out, rawResult{title: text(h3), url: link, snippet: snippet})
		return false
	})
	if len(out) == 0 {
		if find(doc, func(c *html.Node) bool { return attr(c, "id") == "no-result" }) != nil {
			return nil, nil // 没有结果
		}
		return nil, unreadable(s)
	}
	return out, nil
}

// ─── DuckDuckGo ──────────────────────────────────────────────────────────

// searchDuckDuckGo 读 DuckDuckGo 不依赖脚本的 HTML 结果页（POST 表单）。一条结果是一个 result
// 块：标题链接 result__a、摘要 result__snippet；链接偶尔是它的跳转地址（/l/?uddg=<真实地址>），
// 解出真实地址。被识别为自动请求时它回 202 与验证页。没有结果的页面带着 no-results 块。
func (s Service) searchDuckDuckGo(ctx context.Context, query string) ([]rawResult, error) {
	doc, _, err := s.fetchPage(ctx, request{
		method: http.MethodPost, url: s.Endpoint,
		form:   url.Values{"q": {query}, "b": {""}, "kl": {"wt-wt"}},
		header: map[string]string{"Referer": "https://html.duckduckgo.com/", "Accept-Language": "en-US,en;q=0.9"},
		onStatus: func(resp *http.Response) *Failure {
			if resp.StatusCode == http.StatusAccepted {
				return unavailable("DuckDuckGo 把这次请求识别为自动请求（HTTP 202）")
			}
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	var out []rawResult
	walk(doc, func(n *html.Node) bool {
		if !hasClass(n, "result") {
			return true
		}
		if hasClass(n, "result--ad") {
			return false // 广告
		}
		a := find(n, func(c *html.Node) bool { return c.Data == "a" && hasClass(c, "result__a") })
		if a == nil {
			return false
		}
		snippet := ""
		if sn := find(n, func(c *html.Node) bool { return hasClass(c, "result__snippet") }); sn != nil {
			snippet = text(sn)
		}
		out = append(out, rawResult{title: text(a), url: duckDuckGoTarget(attr(a, "href")), snippet: snippet})
		return false
	})
	if len(out) == 0 {
		if find(doc, func(c *html.Node) bool { return hasClass(c, "no-results") }) != nil {
			return nil, nil
		}
		return nil, unreadable(s)
	}
	return out, nil
}

// duckDuckGoTarget 解出 DuckDuckGo 跳转地址（//duckduckgo.com/l/?uddg=<真实地址>）里的真实地址；
// 不是跳转地址原样返回。
func duckDuckGoTarget(href string) string {
	u, err := url.Parse(href)
	if err != nil {
		return href
	}
	if strings.HasSuffix(strings.ToLower(u.Hostname()), "duckduckgo.com") && strings.HasPrefix(u.Path, "/l/") {
		if t := u.Query().Get("uddg"); t != "" {
			return t
		}
	}
	return href
}

// ─── 页面结构 ────────────────────────────────────────────────────────────

// walk 按文档顺序访问元素；visit 返回 false 时不进入这个元素的子节点。
func walk(n *html.Node, visit func(*html.Node) bool) {
	if n.Type == html.ElementNode && !visit(n) {
		return
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walk(c, visit)
	}
}

// find 返回 n 之下（不含 n）第一个满足 match 的元素；没有返回 nil。
func find(n *html.Node, match func(*html.Node) bool) *html.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && match(c) {
			return c
		}
		if f := find(c, match); f != nil {
			return f
		}
	}
	return nil
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

func hasClassPrefix(n *html.Node, prefix string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

// text 是 n 之下的可见文字（跳过脚本与样式），连续空白折成一个空格。
func text(n *html.Node) string { return textExcept(n, nil) }

// textExcept 同 text，但跳过 skip 这棵子树。行内元素（高亮关键词的 em、b……）之间不加空白——
// 「<em>Spring4</em>Shell」是一个词；块级元素的边界才是空白。
func textExcept(n, skip *html.Node) string {
	var sb strings.Builder
	var rec func(*html.Node)
	rec = func(c *html.Node) {
		if c == skip {
			return
		}
		switch c.Type {
		case html.TextNode:
			sb.WriteString(c.Data)
			return
		case html.ElementNode:
			if c.Data == "script" || c.Data == "style" || c.Data == "noscript" {
				return
			}
		}
		block := c.Type == html.ElementNode && blockElements[c.Data]
		if block {
			sb.WriteByte(' ')
		}
		for k := c.FirstChild; k != nil; k = k.NextSibling {
			rec(k)
		}
		if block {
			sb.WriteByte(' ')
		}
	}
	rec(n)
	return oneLine(sb.String())
}

// blockElements 是文字之间要隔开的元素。
var blockElements = map[string]bool{
	"div": true, "p": true, "li": true, "ul": true, "ol": true, "br": true, "h1": true, "h2": true, "h3": true,
	"h4": true, "h5": true, "h6": true, "td": true, "th": true, "tr": true, "table": true, "section": true,
	"article": true, "header": true, "footer": true, "cite": true, "dd": true, "dt": true, "blockquote": true, "pre": true,
}

// isHost 报告地址的主机是不是 domain 或它的子域。
func isHost(raw, domain string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == domain || strings.HasSuffix(h, "."+domain)
}
