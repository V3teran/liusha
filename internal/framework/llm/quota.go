package llm

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// inflightWaitMax 是调用方没有给出截止时间时，一次调用为在途名额最多排队这么久。
// 运行期的调用都带截止时间，那时按预算算（见 waitWithin）；这里只是兜底。
const inflightWaitMax = time.Minute

// ErrInflightBusy 表示这次调用拿不到账户的在途名额、没有请求发出。它不是上游的响应，
// 是本地的节流：上游没有拒绝任何请求，只是没有名额可发。
var ErrInflightBusy = errors.New("账户在途名额已满")

// AccountQuota 是一个账户在途名额的账本：占一个名额、归还一个名额，另外能读出此刻占了多少
// （选择成员时估算负载）。默认实现是进程内的（inflight），单实例部署就是它；多副本部署换成
// 跨进程的（Redis 计数 + 进程内排队，见 internal/llmquota），Redis 故障时退回进程内。
//
// limit 由调用方每次带进来（账号的在途上限，0 = 不限），而账号由服务地址 + 密钥命名：同一账号上
// 的多行共用一份名额，带进来的上限也必须是同一个数——业务侧按账号取各行声明的较小者（见
// llmstore 的 effectiveConcurrency），否则同一账号的两行会按两个不同的上限放行。账户才是上游
// 真正在限的那个单位。
type AccountQuota interface {
	// Acquire 为一次即将发出的请求占一个名额，返回归还函数（重复调用只归还一次）。
	// 排不到时返回包装了 ErrInflightBusy 的错误；调用方的 ctx 已经结束则原样交还它的错误。
	// 两种情况都没有名额被占。
	Acquire(ctx context.Context, account string, limit int, priority bool) (func(), error)
	// Load 返回该账户此刻占用的名额数，选择成员时估算负载用。读不到（跨进程账本不可用）时
	// 按本进程的数字算。
	Load(ctx context.Context, account string) int
	// FailFast 改为名额满了不排队、立即交还（见 Router.FailFast）。装配期一次性设置。
	FailFast()
}

// 编译期确认：进程内的账本就是默认的 AccountQuota。
var _ AccountQuota = (*inflight)(nil)

// Acquire 实现 AccountQuota。
func (i *inflight) Acquire(ctx context.Context, account string, limit int, priority bool) (func(), error) {
	return i.AcquireWithin(ctx, account, limit, priority, i.waitWithin(ctx))
}

// Load 实现 AccountQuota。
func (i *inflight) Load(_ context.Context, account string) int { return i.load(account) }

// FailFast 实现 AccountQuota。
func (i *inflight) FailFast() {
	i.mu.Lock()
	i.failFast = true
	i.mu.Unlock()
}

// ProcessQuota 是进程内的名额账本，多一层给跨进程账本用的能力：按调用方给的预算排队（跨进程
// 账本要把「这次调用能等的时间」分给本地排队与抢远端名额两段）。*inflight 满足它。
type ProcessQuota interface {
	AccountQuota
	// AcquireWithin 与 Acquire 同口径，排队上限由调用方给出（0 = 不排队）。
	AcquireWithin(ctx context.Context, account string, limit int, priority bool, wait time.Duration) (func(), error)
}

// NewProcessQuota 返回一个进程内的名额账本（单实例部署用；也可当作跨进程账本里的本地一层）。
func NewProcessQuota() ProcessQuota { return newInflight() }

// inflight 限制各账户同时在途的请求数。限流与在途请求数强相关：实测同一账户在途
// 4 个以内时限流比例接近零，5 个起陡增，6 个时过半——限流不随任务数走，随在途数走，
// 所以上限设在账户上，而不是设在任务或 agent 上。由 Router 持有、进程内共享，按
// 额度归属识别账户（与 cooldown 同一口径）：同一账户的各 provider、各任务、各 agent
// 共用一份名额。
//
// 上限的数值来自 provider 行（那一行的 concurrency），由调用方每次带进来。同一个账户上的
// 两行声明了不同的值时，带进来的必须已经合并成同一个数（业务侧取各行声明的较小者）：账本只
// 认「这个名字的这个上限」，它不替业务侧做取舍。
//
// 名额只在一个请求真实在途期间被占用：退避、等待额度窗口、等待名额都不占。一次
// 调用里没有嵌套的调用，不存在「占着名额等别的名额」。
type inflight struct {
	mu       sync.Mutex
	maxWait  time.Duration // 没有截止时间的调用的排队上限
	accounts map[string]*accountInflight
	// failFast 为真时名额满了不排队、立即交还（见 Router.FailFast）。装配期一次性设置。
	failFast bool
}

func newInflight() *inflight {
	return &inflight{maxWait: inflightWaitMax, accounts: make(map[string]*accountInflight)}
}

// accountInflight 是一个账户当前占用的名额与排队的调用。排队的调用分两条队列，各按
// 先来先得；名额空出时先给优先的调用，没有才轮到普通的（见 Request.Priority）。
type accountInflight struct {
	active   int
	priority list.List // *inflightWaiter
	ordinary list.List // *inflightWaiter
}

// inflightWaiter 是一个排队中的调用。queue 指向它所在的那条队列；被放行或撤出后为 nil。
type inflightWaiter struct {
	granted chan struct{}
	queue   *list.List
	elem    *list.Element
}

// acquire 为一次即将发出的请求占一个名额，排队上限按调用方的预算算（见 waitWithin）。
func (i *inflight) acquire(ctx context.Context, account string, limit int, priority bool) (func(), error) {
	return i.AcquireWithin(ctx, account, limit, priority, i.waitWithin(ctx))
}

// AcquireWithin 与 Acquire 同口径，排队上限由调用方给出：跨进程账本要把「排队预算」分给
// 本地一层与远端租约，总等待不能超过一次调用该等的那个量（预算的一半，见 waitWithin）。
// priority 为真时排在普通调用之前。
func (i *inflight) AcquireWithin(ctx context.Context, account string, limit int, priority bool, wait time.Duration) (func(), error) {
	if limit <= 0 {
		return func() {}, nil
	}

	i.mu.Lock()
	// 预算已经用尽的调用发不出去，也不该去占名额。如实交还调用方的错误：预算用尽是
	// 调用方的事，调用方据此处置（如规划者据此放大下一轮预算）；报成「名额已满」会让
	// 同一个原因因这一刻有没有空位而得到两种错误。
	if err := ctx.Err(); err != nil {
		i.mu.Unlock()
		return nil, err
	}
	s := i.accounts[account]
	if s == nil {
		s = &accountInflight{}
		i.accounts[account] = s
	}
	// 有空位就直接发：预算只约束排队，不约束本来就不需要等的请求。
	if s.active < limit {
		s.active++
		i.mu.Unlock()
		return i.releaser(account), nil
	}
	if !i.failFast {
		wait = min(wait, i.maxWait)
	}
	if i.failFast || wait <= 0 {
		i.forgetIfIdle(account, s)
		i.mu.Unlock()
		return nil, i.busy(limit)
	}
	w := &inflightWaiter{granted: make(chan struct{})}
	w.queue = &s.ordinary
	if priority {
		w.queue = &s.priority
	}
	w.elem = w.queue.PushBack(w)
	i.mu.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-w.granted:
	case <-ctx.Done():
		return i.giveUp(account, w, ctx.Err())
	case <-timer.C:
		return i.giveUp(account, w, i.busy(limit))
	}
	return i.releaser(account), nil
}

// load 返回一个账户当前占用的名额数（选择成员时估算负载用）。
func (i *inflight) load(account string) int {
	i.mu.Lock()
	defer i.mu.Unlock()
	if s := i.accounts[account]; s != nil {
		return s.active
	}
	return 0
}

// waitWithin 是本次调用最多排队多久：有截止时间就用剩余预算的一半。排队值得等——
// 等满再放弃要付双重代价：调用方交还动作后从头重做，而且重新排队就丢掉了先来后到的
// 位置；所以尽量等到，只留另一半预算给请求本身（实测单次请求的中位耗时 15 秒、
// p99 156 秒，缺省单步看门狗 300 秒时留给请求的 150 秒覆盖 98.8%）。没有截止时间
// 的调用没有预算可分，按内置上限。
func (i *inflight) waitWithin(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		return time.Until(deadline) / 2
	}
	return i.maxWait
}

// giveUp 是排队未果的收尾，交还 cause。放弃可能与放行同时发生：仍在队列里就撤出；
// 已被放行则名额已在它名下、撤不出来——如实返回它的归还函数，交由调用方归还。
func (i *inflight) giveUp(account string, w *inflightWaiter, cause error) (func(), error) {
	i.mu.Lock()
	if w.elem != nil {
		s := i.accounts[account]
		w.queue.Remove(w.elem)
		w.elem, w.queue = nil, nil
		i.forgetIfIdle(account, s)
		i.mu.Unlock()
		return nil, cause
	}
	i.mu.Unlock()
	return i.releaser(account), nil
}

// release 归还一个名额：有人在排队就把名额直接转给下一位（先优先、后普通，不经过
// 空闲），否则记为空出。
func (i *inflight) release(account string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.accounts[account]
	front := s.priority.Front()
	if front == nil {
		front = s.ordinary.Front()
	}
	if front != nil {
		w := front.Value.(*inflightWaiter)
		w.queue.Remove(front)
		w.elem, w.queue = nil, nil
		close(w.granted)
		return
	}
	s.active--
	i.forgetIfIdle(account, s)
}

// queued 返回 account 上正在排队的调用数（优先与普通合计）。调用方持锁。
func (s *accountInflight) queued() int { return s.priority.Len() + s.ordinary.Len() }

// forgetIfIdle 清掉既没占用也没排队的账户条目。调用方持锁。
func (i *inflight) forgetIfIdle(account string, s *accountInflight) {
	if s.active == 0 && s.queued() == 0 {
		delete(i.accounts, account)
	}
}

// releaser 返回只归还一次的归还函数。
func (i *inflight) releaser(account string) func() {
	var once sync.Once
	return func() { once.Do(func() { i.release(account) }) }
}

// busy 是拿不到名额时交还的错误。对话侧不等待、也走这里，所以不说「排过了队」。
func (i *inflight) busy(limit int) error {
	return fmt.Errorf("%w（上限 %d）：本次调用没有发出，同一账号的并发上限在「模型」页该 provider 行上", ErrInflightBusy, limit)
}
