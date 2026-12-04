package websearch

import (
	"context"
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

// Chain 是按顺序接入的一组搜索服务：一次检索从第一个开始，没能完成（暂时不可用、接入有误、
// 没接受这次的查询）就换下一个，第一个完成检索的服务给出结果。「没有结果」是完成了的检索，
// 不换服务——它是一个回答。
type Chain struct {
	services []Service
	health   *Health
}

// NewChain 构造检索链；services 按优先顺序排列，至少一个。
func NewChain(services []Service, health *Health) *Chain {
	return &Chain{services: services, health: health}
}

// Budget 是整次检索的时限：每个服务一个尝试时限，再留一点收尾的余量。
func (c *Chain) Budget() time.Duration {
	return time.Duration(len(c.services))*AttemptTimeout + 5*time.Second
}

// Search 检索一次。顺序：不在冷却期的服务按排列顺序先试，冷却中的排到最后兜底（全都在冷却期
// 时也照样试一遍，不因为过期的判断让检索整个不可用）。全部没能完成时返回 *Exhausted；ctx
// 被取消或到期时原样交回它的错误。
func (c *Chain) Search(ctx context.Context, query string, limit int) ([]Result, error) {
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
		res, err := s.Search(actx, query, limit)
		cancel()
		if err == nil {
			c.health.succeeded(s)
			return res, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		f, ok := err.(*Failure)
		if !ok { // 尝试时限到期：对整次检索而言是这个服务太慢
			f = unavailable("请求超时")
		}
		c.health.failed(s, f)
		attempts = append(attempts, Attempt{Service: s.Name(), Failure: f})
	}
	return nil, &Exhausted{Attempts: attempts}
}
