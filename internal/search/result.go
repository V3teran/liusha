package search

import (
	"net/url"
	"strings"
)

// BatchSize 是一次检索向服务取回的条数（之后的翻页都从这一批里取）；PageSize 是一页的条数。
// 结果只用来挑出值得读全文的几条，一批再多也读不完：要更准的结果，改写查询比往后翻有用。
const (
	BatchSize = 20
	PageSize  = 10
)

// MaxSnippetRunes 是单条摘要（代码检索时是命中的片段）至多保留的字符数：摘要只用来判断值不值得
// 读全文。
const MaxSnippetRunes = 600

// Result 是一条检索结果。
type Result struct {
	Title     string // 网页标题；代码检索时是「仓库 · 文件路径」
	URL       string // 网页地址；代码检索时是文件在平台上的页面
	Snippet   string // 内容摘要（服务给出的片段）；代码检索时是命中的代码片段，保留换行
	Published string // 发布时间（服务给出的原文；没有就空）
	Raw       string // 原文地址：取回即是文件内容本身（代码检索时有；网页为空）
}

// Batch 是一次检索取回的一批结果。
type Batch struct {
	Results []Result
	// Total 是服务报告的结果总数（比这一批多时说明还有没取回的）；0 = 服务没说。
	Total int
}

// rawResult 是协议解析出的一条结果，整理（collect）之前的样子。
type rawResult struct {
	title, url, snippet, published, raw string
}

// collect 把服务给出的结果整理成要交出去的一批：按服务给出的顺序至多 BatchSize 条，去掉没有
// 地址、地址点不开（不是带主机的 http(s)）与重复地址的条目；标题折成一行，摘要截到上限——网页
// 摘要折成一行，代码片段保留换行（keepLines）。
func collect(raw []rawResult, keepLines bool) []Result {
	out := make([]Result, 0, min(len(raw), BatchSize))
	seen := make(map[string]bool, len(raw))
	for _, r := range raw {
		u := strings.TrimSpace(r.url)
		if u == "" || seen[u] || !absoluteURL(u) {
			continue
		}
		seen[u] = true
		snippet := strings.TrimSpace(r.snippet)
		if !keepLines {
			snippet = oneLine(snippet)
		}
		raw := strings.TrimSpace(r.raw)
		if raw != "" && !absoluteURL(raw) {
			raw = ""
		}
		out = append(out, Result{
			Title:     oneLine(r.title),
			URL:       u,
			Snippet:   clip(snippet, MaxSnippetRunes),
			Published: oneLine(r.published),
			Raw:       raw,
		})
		if len(out) == BatchSize {
			break
		}
	}
	return out
}

func absoluteURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// oneLine 把连续的空白折成一个空格。
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// clip 把文本截到至多 max 个字符，截了就在末尾加省略号。
func clip(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}
