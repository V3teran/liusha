// Package llmquota 是账户在途名额的跨进程账本：多副本部署（多个 runner、api 与 runner 同时
// 调用同一个账户）时，各进程在途的请求数合起来受同一份上限约束。
//
// 为什么要在 Redis 里数：上游限流看的是账号，不是进程。每个进程各算各的时，两个 runner 各按
// 「上限 4」发 4 个，账号上就是 8 个在途——实测 5 个起限流陡增、6 个时过半，账面上的上限形同
// 不存在。所以名额登记在 Redis，各进程共享。
//
// 排队仍在本地：Redis 里只放「谁占着、几时到期」，排队用的是进程内的队列（先来后到、优先调用
// 插队、按调用预算放弃）。跨进程的先进先出要另一套登记与清扫，换来的只是公平性——名额先占先得
// 本来就公平，各进程轮流抢到而已。
//
// 租约按调用截止时间过期：占一个名额时在账户的租约表里登记一条带到期时刻的记录。进程被硬杀、
// 崩溃时它的名额没人归还，租约到时自动失效，不会永久占掉账户的额度。到期时刻取这次调用最晚能
// 跑到的时刻加一档余量——短于请求会让正在跑的请求被别的进程当成已释放。
//
// Redis 故障时退回本进程计数：账本是保护措施，不该因为 Redis 抖动就把所有模型调用打停；退回
// 本地计数最坏是各进程各算各的，也就是没有这份跨进程账本时的样子。
package llmquota

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/framework/llm"
)

// leaseKeyPrefix 是账户租约表的 Redis 键前缀：一个账户一张 ZSET（成员 = 一次占用的标识，
// 分数 = 到期时刻的 Unix 毫秒）。
const leaseKeyPrefix = "liusha:llm:quota:"

// leaseMax 是一次租约的最长有效期：调用方没给截止时间时用它兜底（对话侧不排队、探测类调用）。
const leaseMax = 10 * time.Minute

// queueMax 是调用方没给截止时间时，为名额排队的最长时长（与进程内账本的兜底同一个量级）。
const queueMax = time.Minute

// leaseMargin 是租约相对调用截止时间的余量：请求到点上会被调用方中止，归还名额可能晚一拍。
const leaseMargin = 30 * time.Second

// remoteTimeout 是单次 Redis 操作的上限：Redis 慢的时候宁可退回本进程计数，也不让每个模型
// 调用都卡在这一步上。
const remoteTimeout = 2 * time.Second

// retryEvery 是远端名额满时的重抢间隔。
const retryEvery = 100 * time.Millisecond

// Local 是进程内的那一层名额账本（*llm.inflight 满足）：平时做本进程内的排队，Redis 不可用时
// 当作全部的账本。
type Local = llm.ProcessQuota

// Quota 是跨进程的账户在途名额账本。
type Quota struct {
	rdb      *redis.Client
	local    Local
	log      zerolog.Logger
	failFast bool

	mu       sync.Mutex
	leaseSeq uint64
	degraded bool // 「Redis 不可用，已退回本进程计数」的状态，只在变化时记日志
}

// 编译期确认：跨进程账本也是框架要的那一种。
var _ llm.AccountQuota = (*Quota)(nil)

// NewLocal 返回进程内的那一层（供 New 使用）。
func NewLocal() Local { return llm.NewProcessQuota() }

// New 构造跨进程账本。rdb 为 nil 时它就是纯本进程的账本（单实例部署不必接 Redis）。
func New(rdb *redis.Client, local Local, logger zerolog.Logger) *Quota {
	return &Quota{rdb: rdb, local: local, log: logger.With().Str("component", "llmquota").Logger()}
}

// FailFast 实现 llm.AccountQuota。
func (q *Quota) FailFast() {
	q.mu.Lock()
	q.failFast = true
	q.mu.Unlock()
	q.local.FailFast()
}

// leaseKey 是一个账户的租约表键。账户标识是额度归属的哈希（见 llm 的 quotaIdentity），
// 原样拼进键即可。
func leaseKey(account string) string { return leaseKeyPrefix + account }

// Acquire 实现 llm.AccountQuota。
func (q *Quota) Acquire(ctx context.Context, account string, limit int, priority bool) (func(), error) {
	if limit <= 0 {
		return func() {}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	wait := q.queueBudget(ctx)
	// 第一步：在本进程排一个位子。进程内已经排满时连 Redis 都不必问——本地一层挡在这里，
	// Redis 的压力与单实例部署时一样。本地这一层按「本进程的上限」放行（远端才是全局的闸），
	// 排队预算给一半，另一半留给抢远端名额。
	localStart := time.Now()
	localRelease, err := q.local.AcquireWithin(ctx, account, limit, priority, wait/2)
	if err != nil {
		return nil, err
	}
	lease, ok, err := q.takeRemote(ctx, account, limit, max(wait-time.Since(localStart), 0))
	if err != nil {
		// 调用方的 ctx 已经结束：如实交还它的错误，不把这当成 Redis 不可用（否则会把一次
		// 取消报成「降级」并交还一个名额，让调用方拿着死 ctx 去发请求）。
		if ctx.Err() != nil {
			localRelease()
			return nil, ctx.Err()
		}
		// Redis 不可用：只按本进程计数（localRelease 已经占住本进程的一个位子）
		q.noteDegraded(err)
		return localRelease, nil
	}
	if !ok {
		localRelease()
		// 预算恰好在调用方放弃的那一刻用完：如实交还调用方的错误
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, busy(limit)
	}
	// 两层的名额成对归还：先还远端（别的进程在等），再还本地。
	var once sync.Once
	return func() {
		once.Do(func() {
			q.releaseRemote(account, lease)
			localRelease()
		})
	}, nil
}

// Load 实现 llm.AccountQuota：读 Redis 里该账户的有效占用。读不到时按本进程的数字算。
//
// 已知账本不可用时直接给本进程的数字，不再每次去撞一个连不上的 Redis：选择成员每调用一轮
// 都会问一遍这里的数，一次 2 秒的超时会把每一次选成员都拖慢。降级状态在第一次成功的 Redis
// 往返时解除（抢名额那条路每次调用都会试一次，见 tryTake）。
func (q *Quota) Load(ctx context.Context, account string) int {
	if q.rdb == nil {
		return q.local.Load(ctx, account)
	}
	if q.isDegraded() {
		return q.local.Load(ctx, account)
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	n, err := q.rdb.ZCount(ctx, leaseKey(account), fmt.Sprint(time.Now().UnixMilli()), "+inf").Result()
	if err != nil {
		q.noteDegraded(err)
		return q.local.Load(ctx, account)
	}
	q.noteHealthy()
	return int(n)
}

// isDegraded 报告账本是否已知不可用（Redis 连不上）。
func (q *Quota) isDegraded() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.degraded
}

// queueBudget 是这次调用最多为名额等多久：有截止时间就用剩余预算的一半（另一半留给请求本身，
// 见 llm 的 waitWithin），没有则按内置上限。
func (q *Quota) queueBudget(ctx context.Context) time.Duration {
	q.mu.Lock()
	failFast := q.failFast
	q.mu.Unlock()
	if failFast {
		return 0
	}
	if deadline, ok := ctx.Deadline(); ok {
		return time.Until(deadline) / 2
	}
	return queueMax
}

// takeRemote 抢一个远端名额（带重试）：抢到返回租约标识，名额满时在预算内重试，预算用完返回
// ok=false。err 非 nil 表示 Redis 不可用，或调用方的 ctx 已经结束（原样交还）。
func (q *Quota) takeRemote(ctx context.Context, account string, limit int, wait time.Duration) (string, bool, error) {
	lease := q.nextLease()
	// 租约的到期时刻按调用方给的 ctx 算（这次请求最晚能跑到什么时候），不能取下面那个只包住
	// 抢名额这一段的短预算——那样租约会在一两分钟后过期，正在跑的请求被别的进程当成已释放。
	expiry := time.Now().Add(leaseExpiry(ctx)).UnixMilli()
	caller := ctx
	if wait > 0 {
		// 整段抢名额共用一个预算：Redis 慢的时候最多耗掉这一份，不会每次重试各等一个往返。
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	}
	for {
		taken, err := q.tryTake(ctx, account, limit, lease, expiry)
		if err != nil {
			// 这一轮的时间花光了（排队预算到点）：名额没抢到，不是账本不可用
			if ctx.Err() != nil {
				if caller.Err() != nil {
					return "", false, caller.Err()
				}
				return "", false, nil
			}
			// Redis 本身出错（连不上、报错）：交给调用方退回本进程计数
			return "", false, err
		}
		if taken {
			return lease, true, nil
		}
		// 不排队（对话侧 FailFast、或预算已经耗在本地排队上）：只试一次就交还
		if wait <= 0 {
			return "", false, nil
		}
		timer := time.NewTimer(retryEvery)
		select {
		case <-ctx.Done():
			timer.Stop()
			if caller.Err() != nil {
				return "", false, caller.Err()
			}
			return "", false, nil
		case <-timer.C:
		}
	}
}

// tryTake 一次抢名额：清理过期租约、数有效租约、没到上限才登记。整个判定在一个 Lua 脚本里做
// （原子的读-判-写）：先读后写在多进程下会超卖。
//
//	KEYS[1] 租约表；ARGV[1] 现在（毫秒）、ARGV[2] 上限、ARGV[3] 本次租约、ARGV[4] 到期时刻（毫秒）
//
// 返回 1 表示占到了。
const takeScript = `
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', ARGV[1])
if redis.call('ZCARD', KEYS[1]) < tonumber(ARGV[2]) then
  redis.call('ZADD', KEYS[1], ARGV[4], ARGV[3])
  return 1
end
return 0
`

func (q *Quota) tryTake(ctx context.Context, account string, limit int, lease string, expiry int64) (bool, error) {
	if q.rdb == nil {
		return true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	res, err := q.rdb.Eval(ctx, takeScript, []string{leaseKey(account)},
		time.Now().UnixMilli(), limit, lease, expiry).Int()
	if err != nil && !errors.Is(err, redis.Nil) {
		return false, err
	}
	// 这一次 Redis 往返成功了，账本可用：降级状态据此解除。放在这里而不是「抢到了」那一支——
	// 名额满（这个账户同时段被占满）也说明 Redis 是活的，不该一直当成账本不可用。
	q.noteHealthy()
	return res == 1, nil
}

// releaseScript 归还一次占用的租约，表空了就连表一起删（账户停用之后不留空键）。
//
//	KEYS[1] 租约表；ARGV[1] 本次租约
const releaseScript = `
redis.call('ZREM', KEYS[1], ARGV[1])
if redis.call('ZCARD', KEYS[1]) == 0 then
  redis.call('DEL', KEYS[1])
end
return 1
`

// releaseRemote 删掉这次占用的租约。尽力而为：删不掉时租约到期自己消失（最多多占一个额度
// 窗口，不会永久占住）。
func (q *Quota) releaseRemote(account, lease string) {
	if q.rdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteTimeout)
	defer cancel()
	if err := q.rdb.Eval(ctx, releaseScript, []string{leaseKey(account)}, lease).Err(); err != nil {
		q.log.Debug().Err(err).Str("account", shortAccount(account)).Msg("归还跨进程名额失败（租约到期后自动失效）")
	}
}

// leaseExpiry 是这次租约的有效期：到调用截止时刻再加一档余量，最长 leaseMax。
func leaseExpiry(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		if d := time.Until(deadline) + leaseMargin; d < leaseMax {
			return max(d, leaseMargin)
		}
	}
	return leaseMax
}

// nextLease 返回一个进程内唯一的租约标识。带上进程标识与自增序号：同一账户的多个进程各自登记，
// 不能相撞（相撞会让一方提前释放另一方的名额）。
func (q *Quota) nextLease() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.leaseSeq++
	return fmt.Sprintf("%s-%d", procID, q.leaseSeq)
}

// procID 是本进程的租约标识前缀（启动时定下，同一台机器上跑过多个实例也不会撞）。
var procID = newProcID()

// noteDegraded 记录「Redis 不可用」：只在状态变化时告警，避免每个调用都刷一条。
func (q *Quota) noteDegraded(err error) {
	q.mu.Lock()
	first := !q.degraded
	q.degraded = true
	q.mu.Unlock()
	if first {
		q.log.Warn().Err(err).Msg("账户名额账本不可用（Redis），退回本进程计数")
	}
}

// noteHealthy 记录「Redis 又好了」。
func (q *Quota) noteHealthy() {
	q.mu.Lock()
	was := q.degraded
	q.degraded = false
	q.mu.Unlock()
	if was {
		q.log.Info().Msg("账户名额账本恢复（Redis）")
	}
}

// busy 是拿不到名额时交还的错误（与进程内账本同一个哨兵，调用方与审计的分类不变）。
func busy(limit int) error {
	return fmt.Errorf("%w（上限 %d）：本次调用没有发出，同一账号的并发上限在「模型」页该 provider 行上", llm.ErrInflightBusy, limit)
}

// shortAccount 是账户标识的短形式（日志里不打印完整的哈希）。
func shortAccount(account string) string {
	if len(account) <= 8 {
		return account
	}
	return account[:8]
}
