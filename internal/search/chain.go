package search

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// AttemptTimeout 是同一次检索里给一个服务的时限：一个服务连不上时，不能把整次检索的时间
// 都耗在它身上，后面的服务还要轮到。调用方按服务个数给出整次检索的时限（见 Chain.Budget）。
const AttemptTimeout = 10 * time.Second

// 冷却：一个服务没能完成检索后，之后的检索先跳过它一段时间，排在它后面的服务直接顶上——
// 否则服务连不上时，每一次检索都要先白等它一个时限。
const (
	unavailableCooldown   = time.Minute      // 暂时不可用：过一会儿再试
	misconfiguredCooldown = 10 * time.Minute // 接入有误：要等部署方处理，改了配置即解除（冷却按配置版本记）
	minRetryAfter         = 5 * time.Second  // 服务告知的恢复时长落在这个区间里
	maxRetryAfter         = 2 * time.Minute
)

// Health 记着各搜索服务的冷却期，进程内共享：每轮运行按当时的配置重建 Chain，冷却跨运行沿用。
type Health struct {
	mu    sync.Mutex
	until map[string]time.Time
	now   func() time.Time
}

// NewHealth 构造冷却登记。
func NewHealth() *Health {
	return &Health{until: map[string]time.Time{}, now: time.Now}
}

func (h *Health) cooling(s Service) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now().Before(h.until[s.healthKey()])
}

// failed 登记一次没能完成的检索。查询没被接受不冷却：服务本身没毛病。
func (h *Health) failed(s Service, f *Failure) {
	if f.Kind == QueryRefused {
		return
	}
	d := unavailableCooldown
	switch {
	case f.Kind == Misconfigured:
		d = misconfiguredCooldown
	case f.RetryAfter > 0:
		d = min(max(f.RetryAfter, minRetryAfter), maxRetryAfter)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.until[s.healthKey()] = h.now().Add(d)
}

func (h *Health) succeeded(s Service) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.until, s.healthKey())
}

// Chain 是检索同一种对象、按顺序接入的一组搜索服务：一次检索从第一个开始，没能完成（暂时不可用、
// 接入有误、没接受这次的查询）就换下一个，第一个完成检索的服务给出结果。「没有结果」是完成了的
// 检索，不换服务——它是一个回答。取回的一批结果进缓存，翻页与重复的检索从缓存里取。
type Chain struct {
	target   Target
	services []Service
	health   *Health
	pages    *Pages
}

// NewChain 构造检索链；services 按优先顺序排列，至少一个，都检索 target。
func NewChain(target Target, services []Service, health *Health, pages *Pages) *Chain {
	return &Chain{target: target, services: services, health: health, pages: pages}
}

// Budget 是整次检索的时限：每个服务一个尝试时限，再留一点收尾的余量。
func (c *Chain) Budget() time.Duration {
	return time.Duration(len(c.services))*AttemptTimeout + 5*time.Second
}

// ErrPageOutOfRange 是要的页超出了取回的那一批。
type ErrPageOutOfRange struct {
	Page, Pages int
}

func (e *ErrPageOutOfRange) Error() string {
	return fmt.Sprintf("第 %d 页超出了取回的结果（共 %d 页）", e.Page, e.Pages)
}

// Search 检索一次，交回第 page 页（从 1 起）。同一个查询取回过的一批在缓存期内直接用，不再请求
// 服务。顺序：不在冷却期的服务按排列顺序先试，冷却中的排到最后兜底（全都在冷却期时也照样试一遍，
// 不因为过期的判断让检索整个不可用）。全部没能完成时返回 *Exhausted；页超出这一批返回
// *ErrPageOutOfRange；ctx 被取消或到期时原样交回它的错误。
func (c *Chain) Search(ctx context.Context, query string, page int) (Page, error) {
	if page < 1 {
		page = 1
	}
	batch, cached := c.pages.get(c.target, query)
	if !cached {
		var err error
		if batch, err = c.fetch(ctx, query); err != nil {
			return Page{}, err
		}
		c.pages.put(c.target, query, batch)
	}
	p, ok := slicePage(batch, page)
	if !ok {
		return Page{}, &ErrPageOutOfRange{Page: page, Pages: PageCount(len(batch.Results))}
	}
	p.Cached = cached
	return p, nil
}

// fetch 按顺序请求服务，取回一批结果。
func (c *Chain) fetch(ctx context.Context, query string) (Batch, error) {
	ordered := make([]Service, 0, len(c.services))
	var cooling []Service
	for _, s := range c.services {
		if c.health.cooling(s) {
			cooling = append(cooling, s)
			continue
		}
		ordered = append(ordered, s)
	}
	ordered = append(ordered, cooling...)

	var attempts []Attempt
	for _, s := range ordered {
		actx, cancel := context.WithTimeout(ctx, AttemptTimeout)
		batch, err := s.Search(actx, query)
		cancel()
		if err == nil {
			c.health.succeeded(s)
			return batch, nil
		}
		if ctx.Err() != nil {
			return Batch{}, ctx.Err()
		}
		var f *Failure
		if !errors.As(err, &f) { // 尝试时限到期：对整次检索而言是这个服务太慢
			f = unavailable("请求超时")
		}
		c.health.failed(s, f)
		attempts = append(attempts, Attempt{Service: s.Name(), Failure: f})
	}
	return Batch{}, &Exhausted{Attempts: attempts}
}
