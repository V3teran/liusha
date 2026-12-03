package websearch

import (
	"net/url"
	"strings"
)

// DefaultLimit / MaxLimit 是一次检索至多取回的条数：没给 limit 时用前者，给了也不超过后者。
// 结果只用来挑出值得读全文的几页，列表再长也读不完。
const (
	DefaultLimit = 8
	MaxLimit     = 20
)

// MaxSnippetRunes 是单条摘要至多保留的字符数：摘要只用来判断值不值得读全文。
const MaxSnippetRunes = 500

// Result 是一条检索结果。
type Result struct {
	Title     string // 网页标题
	URL       string // 网页地址
	Snippet   string // 内容摘要（服务给出的片段）
	Published string // 发布时间（服务给出的原文；没有就空）
}

// rawResult 是协议解析出的一条结果，整理（collect）之前的样子。
type rawResult struct {
	title, url, snippet, published string
}

// collect 把服务给出的结果整理成要交出去的列表：按服务给出的顺序至多 limit 条，去掉没有地址、
// 地址点不开（不是带主机的 http(s)）与重复地址的条目，标题与摘要各折成一行、摘要截到上限。
func collect(raw []rawResult, limit int) []Result {
	limit = clampLimit(limit)
	out := make([]Result, 0, min(len(raw), limit))
	seen := make(map[string]bool, len(raw))
	for _, r := range raw {
		u := strings.TrimSpace(r.url)
		if u == "" || seen[u] || !absoluteURL(u) {
			continue
		}
		seen[u] = true
		out = append(out, Result{
			Title:     oneLine(r.title),
			URL:       u,
			Snippet:   clip(oneLine(r.snippet), MaxSnippetRunes),
			Published: oneLine(r.published),
		})
		if len(out) == limit {
			break
		}
	}
	return out
}

// clampLimit 落定条数：没给（<= 0）用默认，超过上限按上限。
func clampLimit(limit int) int {
	if limit <= 0 {
		return DefaultLimit
	}
	return min(limit, MaxLimit)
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
