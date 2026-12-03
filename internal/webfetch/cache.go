package webfetch

import (
	"container/list"
	"sync"
	"time"
)

// 取回的网页缓存一段时间：长网页分段读时每段都要同一份全文，重新取回不但慢，页面若在两段之间
// 变了，续读的位置也就对不上了。
const (
	cacheTTL     = 15 * time.Minute
	cacheEntries = 32
)

type cacheEntry struct {
	key  string
	page Page
	at   time.Time
}

// cache 是按最近使用淘汰、带有效期的网页缓存。
type cache struct {
	mu    sync.Mutex
	order *list.List // 最近使用的在前
	items map[string]*list.Element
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
		c.order.Remove(el)
		delete(c.items, key)
		return Page{}, false
	}
	c.order.MoveToFront(el)
	return e.page, true
}

func (c *cache) put(key string, p Page) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.order.Remove(el)
	}
	c.items[key] = c.order.PushFront(&cacheEntry{key: key, page: p, at: c.now()})
	for c.order.Len() > cacheEntries {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.items, oldest.Value.(*cacheEntry).key)
	}
}
