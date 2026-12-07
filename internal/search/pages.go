package search

import (
	"strings"
	"sync"
	"time"
)

// pagesTTL 是一批结果在缓存里留多久：一次检索之后接着翻页、或别的智能体搜同一个查询，都在这段
// 时间里；再久了网上的内容可能已经变了。
const pagesTTL = 15 * time.Minute

// maxCachedQueries 是缓存至多留几个查询的结果：满了先清掉过期的，仍满就整个清空（一批结果
// 只有几十 KB，留得住的上限远大于一个进程一刻钟里会发出的不同查询）。
const maxCachedQueries = 512

// Page 是一页结果。
type Page struct {
	Results []Result
	Number  int  // 第几页（从 1 起）
	HasMore bool // 这一批里还有下一页
	// Fetched 是这一批取回了多少条；Total 是服务报告的结果总数（0 = 没说）。Total 比 Fetched 多
	// 时，没取回的部分翻页也看不到——要换更准的查询。
	Fetched int
	Total   int
	Cached  bool // 这一页取自缓存（没有再请求服务）
}

// Pages 缓存每个查询取回的一批结果（按检索对象与查询分开），翻页与重复的检索从缓存里取。
// 进程内共享：每轮运行按当时的配置重建检索链，缓存跨运行沿用。并发安全。
type Pages struct {
	mu      sync.Mutex
	batches map[string]cachedBatch
	now     func() time.Time
}

type cachedBatch struct {
	batch Batch
	until time.Time
}

// NewPages 构造结果缓存。
func NewPages() *Pages {
	return &Pages{batches: map[string]cachedBatch{}, now: time.Now}
}

// pageKey 是缓存键：检索对象加查询（首尾空白去掉、连续空白折成一个——写法上只差空白的查询是
// 同一个查询）。
func pageKey(t Target, query string) string { return string(t) + "\x00" + oneLine(query) }

func (p *Pages) get(t Target, query string) (Batch, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.batches[pageKey(t, query)]
	if !ok || !p.now().Before(c.until) {
		return Batch{}, false
	}
	return c.batch, true
}

func (p *Pages) put(t Target, query string, b Batch) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if len(p.batches) >= maxCachedQueries {
		for k, c := range p.batches {
			if !now.Before(c.until) {
				delete(p.batches, k)
			}
		}
		if len(p.batches) >= maxCachedQueries {
			clear(p.batches)
		}
	}
	p.batches[pageKey(t, query)] = cachedBatch{batch: b, until: now.Add(pagesTTL)}
}

// slicePage 从一批结果里取第 n 页（n 从 1 起）。超出这一批时 ok=false；没有结果时第 1 页是空页。
func slicePage(b Batch, n int) (Page, bool) {
	start := (n - 1) * PageSize
	if n < 1 || n > PageCount(len(b.Results)) {
		return Page{}, false
	}
	end := min(start+PageSize, len(b.Results))
	return Page{
		Results: b.Results[start:end],
		Number:  n,
		HasMore: end < len(b.Results),
		Fetched: len(b.Results),
		Total:   b.Total,
	}, true
}

// PageCount 是一批 fetched 条结果分成几页（没有结果也算一页）。
func PageCount(fetched int) int {
	return max(1, (fetched+PageSize-1)/PageSize)
}

// normalizeQuery 是交给服务的查询：首尾空白去掉。
func normalizeQuery(q string) string { return strings.TrimSpace(q) }
