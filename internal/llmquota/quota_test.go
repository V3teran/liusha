package llmquota

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// newTestQuota 起一个 miniredis，返回账本与共享的 Redis 客户端（可再造第二个账本模拟另一个进程）。
func newTestQuota(t *testing.T) (*Quota, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return New(rdb, NewLocal(), zerolog.Nop()), rdb
}

// holding 返回一个预算宽裕的 ctx（跨进程账本要等远端租约）。
func holding(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// 两个「进程」共用同一个账户：一方占满名额，另一方的调用发不出去。这是这份账本存在的唯一理由
// ——各进程各算各的时，账号上在途的请求会是上限的两倍。
func TestQuota_CountedAcrossProcesses(t *testing.T) {
	a, rdb := newTestQuota(t)
	b := New(rdb, NewLocal(), zerolog.Nop()) // 第二个进程
	ctx := holding(t)
	const account = "acct-1"

	release, err := a.Acquire(ctx, account, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	release2, err := a.Acquire(ctx, account, 2, false)
	if err != nil {
		t.Fatal(err)
	}

	// 另一个进程抢同一个账户的第三个名额：满了
	if _, err := b.Acquire(ctx, account, 2, false); !errors.Is(err, llm.ErrInflightBusy) {
		t.Fatalf("跨进程算满后应报名额已满，得 %v", err)
	}

	// 还掉一个，另一个进程立刻抢得到
	release()
	got, err := b.Acquire(ctx, account, 2, false)
	if err != nil {
		t.Fatalf("归还之后另一个进程应抢得到，得 %v", err)
	}
	got()
	release2()

	// 都还掉之后 Redis 里没有残留（本进程两个、另一进程一个都清了）
	if n := a.Load(context.Background(), account); n != 0 {
		t.Fatalf("全都归还后占用应为 0，得 %d", n)
	}
}

// 上限 0 = 不限：不进 Redis、不排队。
func TestQuota_UnlimitedSkipsLedger(t *testing.T) {
	q, _ := newTestQuota(t)
	ctx := holding(t)
	for range 10 {
		release, err := q.Acquire(ctx, "acct", 0, false)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
}

// 进程被硬杀、名额没人归还时，租约到期自己失效：别的进程不必等人来还。
func TestQuota_LeaseExpires(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	q := New(rdb, NewLocal(), zerolog.Nop())
	const account = "acct"

	// 直接登记一条已经到期的租约（模拟上一个进程的遗留），再抢名额
	if err := rdb.ZAdd(context.Background(), leaseKey(account),
		redis.Z{Score: float64(time.Now().Add(-time.Minute).UnixMilli()), Member: "dead-process-1"}).Err(); err != nil {
		t.Fatal(err)
	}
	release, err := q.Acquire(holding(t), account, 1, false)
	if err != nil {
		t.Fatalf("过期的租约应被清掉，名额可用，得 %v", err)
	}
	release()
}

// 抢不到时不占本进程的位子：交了本地名额再交还错误，进程内不会漏一个名额。
func TestQuota_BusyReleasesLocalSlot(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	a := New(rdb, NewLocal(), zerolog.Nop())
	b := New(rdb, NewLocal(), zerolog.Nop())
	const account = "acct"

	hold, err := a.Acquire(holding(t), account, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()

	// b 的本地上限也是 1：先是本地排到位，再去 Redis 发现满了——本地那一位子要还回来
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := b.Acquire(ctx, account, 1, false); !errors.Is(err, llm.ErrInflightBusy) {
		t.Fatalf("应报名额已满，得 %v", err)
	}
	if n := b.local.Load(context.Background(), account); n != 0 {
		t.Fatalf("抢不到远端名额时本地位子要归还，占用 %d", n)
	}
}

// Redis 不可用：退回本进程计数，调用照常发得出去——账本是保护措施，不该因 Redis 抖动把模型
// 调用全打停。
func TestQuota_FallsBackWhenRedisDown(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	q := New(rdb, NewLocal(), zerolog.Nop())
	const account = "acct"

	mr.Close() // Redis 挂了
	ctx := holding(t)
	release, err := q.Acquire(ctx, account, 2, false)
	if err != nil {
		t.Fatalf("Redis 不可用时应退回本进程计数，得 %v", err)
	}
	// 本地那层仍然限流：第二个可以、第三个不行
	release2, err := q.Acquire(ctx, account, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Acquire(ctx, account, 2, false); !errors.Is(err, llm.ErrInflightBusy) {
		t.Fatalf("退回本地计数后仍受本进程上限约束，得 %v", err)
	}
	release2()
	release()

	// 读占用也退回本进程的数字，不报错
	if n := q.Load(context.Background(), account); n != 0 {
		t.Fatalf("占用应为 0，得 %d", n)
	}
}

// FailFast（对话侧）：名额满了不排队，立刻交还。
func TestQuota_FailFastDoesNotQueue(t *testing.T) {
	q, _ := newTestQuota(t)
	q.FailFast()
	const account = "acct"

	hold, err := q.Acquire(holding(t), account, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := q.Acquire(ctx, account, 1, false); !errors.Is(err, llm.ErrInflightBusy) {
		t.Fatalf("应立刻交还名额已满，得 %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("FailFast 不应排队，等了 %v", d)
	}
}

// 并发下不超卖：20 个协程抢上限 3 的名额，任何时刻在 Redis 里的有效租约不超过 3。
func TestQuota_NoOversellUnderConcurrency(t *testing.T) {
	q, rdb := newTestQuota(t)
	const account, limit = "acct", 3

	var mu sync.Mutex
	maxSeen := 0
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			n, err := rdb.ZCard(context.Background(), leaseKey(account)).Result()
			if err == nil && int(n) > maxSeen {
				mu.Lock()
				maxSeen = int(n)
				mu.Unlock()
			}
		}
	}()

	ctx := holding(t)
	var running sync.WaitGroup
	for range 20 {
		running.Add(1)
		go func() {
			defer running.Done()
			release, err := q.Acquire(ctx, account, limit, false)
			if err != nil {
				return // 抢不到就算了（这里只核对不超卖）
			}
			time.Sleep(20 * time.Millisecond)
			release()
		}()
	}
	running.Wait()
	close(stop)
	wg.Wait()

	if maxSeen > limit {
		t.Fatalf("同时在 Redis 里的租约最多 %d 个，账本超卖了（上限 %d）", maxSeen, limit)
	}
}

// Redis 恢复之后跨进程计数跟着回来：降级只是「此刻退回本进程」，不是永久降级——抢名额那条路
// 每次调用都会试一次 Redis，一次成功的往返就解除降级状态。
func TestQuota_RecoversWhenRedisReturns(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	a := New(rdb, NewLocal(), zerolog.Nop())
	b := New(rdb, NewLocal(), zerolog.Nop())
	const account = "acct"

	mr.Close()
	degradedRelease, err := a.Acquire(holding(t), account, 1, false)
	if err != nil {
		t.Fatalf("Redis 不可用时应退回本进程计数，得 %v", err)
	}
	if !a.isDegraded() {
		t.Fatal("Redis 不可用之后应记成降级")
	}
	degradedRelease() // 那次调用结束了，名额归还

	if err := mr.Restart(); err != nil { // 同一个端口重新监听
		t.Skipf("miniredis 重启失败（端口已被占用）：%v", err)
	}
	got, err := a.Acquire(holding(t), account, 1, false)
	if err != nil {
		t.Fatalf("Redis 恢复之后应抢得到名额，得 %v", err)
	}
	defer got()
	if a.isDegraded() {
		t.Fatal("一次成功的 Redis 往返之后降级状态应解除")
	}
	// 真的在跨进程计数：另一个进程此时抢不到（a 占着唯一的名额）
	if _, err := b.Acquire(holding(t), account, 1, false); !errors.Is(err, llm.ErrInflightBusy) {
		t.Fatalf("恢复之后应按 Redis 里的占用算满，得 %v", err)
	}
}

// 调用方中途放弃（任务被停、规划被取消）：如实交还 ctx 的错误，不当成 Redis 不可用——否则
// 一次取消会被记成「账本降级」，还把名额交回给一个已经结束的调用。
func TestQuota_CancelIsNotDegraded(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	a := New(rdb, NewLocal(), zerolog.Nop())
	b := New(rdb, NewLocal(), zerolog.Nop())
	const account = "acct"

	hold, err := a.Acquire(holding(t), account, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	_, err = b.Acquire(ctx, account, 1, false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("取消应原样交还 ctx 的错误，得 %v", err)
	}
	b.mu.Lock()
	degraded := b.degraded
	b.mu.Unlock()
	if degraded {
		t.Fatal("调用方取消不是账本不可用，不该记为降级")
	}
}

// 排队预算用完、调用方的 ctx 仍然有效：报名额已满（而不是 Redis 出错、也不是超时错误）。
func TestQuota_BudgetExhaustedIsBusy(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	a := New(rdb, NewLocal(), zerolog.Nop())
	b := New(rdb, NewLocal(), zerolog.Nop())
	const account = "acct"

	hold, err := a.Acquire(holding(t), account, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()

	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	if _, err := b.Acquire(ctx, account, 1, false); !errors.Is(err, llm.ErrInflightBusy) {
		t.Fatalf("预算用完应报名额已满，得 %v", err)
	}
}

// 租约的有效期跟着调用截止时间走；没给截止时间时按内置上限。
func TestLeaseExpiry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if got := leaseExpiry(ctx); got <= 2*time.Minute || got > 2*time.Minute+leaseMargin*2 {
		t.Fatalf("有效期应覆盖到截止时刻再加余量，得 %v", got)
	}
	if got := leaseExpiry(context.Background()); got != leaseMax {
		t.Fatalf("没有截止时间时按内置上限，得 %v", got)
	}
	// 很短截止时间的调用：有效期至少留一个余量，不能在请求跑到一半时就过期
	short, cancelShort := context.WithTimeout(context.Background(), time.Second)
	defer cancelShort()
	if got := leaseExpiry(short); got < leaseMargin {
		t.Fatalf("短调用也应给足余量，得 %v", got)
	}
}

// 租约标识不撞：同一进程内自增，跨进程靠主机 + PID + 随机前缀。
func TestLeaseIDsUnique(t *testing.T) {
	q, _ := newTestQuota(t)
	seen := map[string]bool{}
	for range 100 {
		id := q.nextLease()
		if seen[id] {
			t.Fatalf("租约标识重复：%s", id)
		}
		seen[id] = true
	}
	if procID == "" || procID == strconv.Itoa(0) {
		t.Fatal("进程标识为空")
	}
}

// 租约的到期时刻按调用方给的 ctx 算：正在跑的请求（几分钟的预算）不能被别的进程在它跑完之前
// 当成已释放。这里核对登记进 Redis 的到期分数确实在未来几分钟，而不是「一次 Redis 往返」那么短。
func TestQuota_LeaseFollowsCallDeadline(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	q := New(rdb, NewLocal(), zerolog.Nop())
	const account = "acct"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	release, err := q.Acquire(ctx, account, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	scores, err := rdb.ZRangeWithScores(context.Background(), leaseKey(account), 0, -1).Result()
	if err != nil {
		t.Fatal(err)
	}
	if len(scores) != 1 {
		t.Fatalf("应有一条租约，得 %d", len(scores))
	}
	expiry := time.UnixMilli(int64(scores[0].Score))
	if time.Until(expiry) < 4*time.Minute {
		t.Fatalf("租约应覆盖到调用截止时刻（约 5 分钟后），实际 %v 后到期", time.Until(expiry))
	}
}
