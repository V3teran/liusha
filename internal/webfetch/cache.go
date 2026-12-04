package webfetch

import (
	"container/list"
	"sync"
	"time"
)

// 取回的网页缓存一段时间：长网页分段读时每段都要同一份全文，重新取回不但慢，页面若在两段之间
// 变了，续读的位置也就对不上了。缓存在 runner 进程里常驻，条数与总字节都封顶：一页正文最长
// MaxTextRunes 个字符（几 MB），只按条数封顶时最坏能占上百 MB。
const (
	cacheTTL      = 15 * time.Minute
	cacheEntries  = 32
	cacheMaxBytes = 32 << 20
)

type cacheEntry struct {
	key  string
	page Page
	size int
	at   time.Time
}

// cache 是按最近使用淘汰、带有效期的网页缓存。
type cache struct {
	mu    sync.Mutex
	order *list.List // 最近使用的在前
	items map[string]*list.Element
	bytes int
	now   func() time.Time
}

func newCache() *cache {
	return &cache{order: list.New(), items: map[string]*list.Element{}, now: time.Now}
}

func (c *cache) get(key string) (Page, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return Page{}, false
	}
	e := el.Value.(*cacheEntry)
	if c.now().Sub(e.at) > cacheTTL {
		c.remove(el)
		return Page{}, false
	}
	c.order.MoveToFront(el)
	return e.page, true
}

func (c *cache) put(key string, p Page) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.remove(el)
	}
	e := &cacheEntry{key: key, page: p, size: len(p.Text) + len(p.Title) + len(p.URL), at: c.now()}
	c.items[key] = c.order.PushFront(e)
	c.bytes += e.size
	// 最近放进来的这一页总留着（续读要用它），淘汰从最久没用的开始
	for c.order.Len() > 1 && (c.order.Len() > cacheEntries || c.bytes > cacheMaxBytes) {
		c.remove(c.order.Back())
	}
}

func (c *cache) remove(el *list.Element) {
	e := el.Value.(*cacheEntry)
	c.order.Remove(el)
	delete(c.items, e.key)
	c.bytes -= e.size
}
