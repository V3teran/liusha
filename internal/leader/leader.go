// Package leader 在多副本部署里选出一个进程跑单实例的后台循环。
//
// 有些活同时跑两份就会坏事：留存批删对同一批行各删一遍（浪费，且两组并发的批删互相挡行锁）、
// 运行恢复器按图面判定谁该被重投（两个判定方会互相抢着处置同一个任务）、知识库向量补齐（重复的
// 向量化调用要花同一笔钱）。它们要的是「整个部署里只有一个在跑」，而不是「每个副本各跑一份」。
//
// 选主用 PostgreSQL 的会话级咨询锁（pg_try_advisory_lock）：锁挂在一条独占的连接上，连接断了
// 服务器自动释放，不需要租约续约与租期——进程被硬杀、断网、容器重启都能正确让位。TTL 型租约
// 在进程卡住（而不是死去）时会让两个副本同时以为自己是主；而数据库本来就是这个部署的单点，
// 选主多依赖它一次不增加可用性风险。
//
// 同一角色只有一份领导权：它的单实例循环一起启、一起停。各个循环的活都按幂等设计，被打断只是
// 下一轮重做。
package leader

import (
	"context"
	"hash/fnv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
)

// 各角色的领导权锁名：同一角色的各副本竞选同一把锁，不同角色各管各的（api 拿到锁不等于
// runner 的单实例循环也在它那儿跑）。
const (
	// RunnerLoops 是 runner 的单实例后台循环（运行恢复器、各类清扫、补交付、向量补齐）。
	RunnerLoops = "runner-loops"
	// APIScheduler 是 api 的定时下发调度器。
	APIScheduler = "api-scheduler"
)

// retryEvery 是没选上时多久再试一次。
const retryEvery = 15 * time.Second

// pingEvery 是在任期间多久探一次那条连接（连接断了锁已被服务器释放）。
const pingEvery = 10 * time.Second

// Key 把用途名变成咨询锁的整数键：同一套部署里同一个名字总是同一个键，不同名字几乎不会撞上
// （FNV-1a 的 64 位空间）。
func Key(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("liusha:" + name))
	return int64(h.Sum64()) //nolint:gosec // 咨询锁的键就是任意 64 位值，不做符号区分
}

// Run 以 name 为名选主，抢到锁的进程执行 start，其余进程等着；在任者的连接断了（锁随之释放）
// 就把 start 启动的循环停掉（它的 ctx 结束）、重新竞选。ctx 取消即退出，不阻塞调用方。
//
// start 只负责启动（各循环自己起 goroutine 并监听传入的 ctx）。
func Run(ctx context.Context, pool *pgxpool.Pool, name string, logger zerolog.Logger, start func(context.Context)) {
	log := logger.With().Str("component", "leader").Str("lock", name).Logger()
	go func() {
		key := Key(name)
		for {
			if ctx.Err() != nil {
				return
			}
			if !runOnce(ctx, pool, key, log, start) {
				sleep(ctx, retryEvery)
			}
		}
	}()
}

// runOnce 竞选一次：抢到就执行 start 并以在任者的身份待到 ctx 结束或连接断掉，返回 true 表示
// 这一轮确实当过在任者。没抢到、或抢的过程出错返回 false。
func runOnce(ctx context.Context, pool *pgxpool.Pool, key int64, log zerolog.Logger, start func(context.Context)) bool {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn().Err(err).Msg("取连接失败，稍后再竞选")
		}
		return false
	}
	var got bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&got); err != nil || !got {
		conn.Release()
		if err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("竞选失败，稍后再试")
		}
		return false
	}
	// 锁挂在会话上：这条连接必须独占，不能还回池子给别的协程用。Hijack 把它从池里摘出来。
	dedicated := conn.Hijack()
	log.Info().Msg("已取得领导权，启动单实例后台循环")

	workCtx, cancel := context.WithCancel(ctx)

	// 探活：连接坏了就是失去领导权（锁已被服务器释放），本进程的循环必须停。
	lost := make(chan struct{})
	go func() {
		defer close(lost)
		ticker := time.NewTicker(pingEvery)
		defer ticker.Stop()
		for {
			select {
			case <-workCtx.Done():
				return
			case <-ticker.C:
				pingCtx, pingCancel := context.WithTimeout(workCtx, pingEvery)
				err := dedicated.Ping(pingCtx)
				pingCancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	start(workCtx)
	<-workCtx.Done()
	cancel()
	<-lost
	// 关掉这条独占连接：锁随会话结束释放，下一个在任者立刻抢得到
	closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer closeCancel()
	if err := dedicated.Close(closeCtx); err != nil && ctx.Err() == nil {
		log.Debug().Err(err).Msg("关闭独占连接失败（服务器会随连接超时释放锁）")
	}
	if ctx.Err() == nil {
		log.Warn().Msg("失去领导权，单实例后台循环已停，等待重新竞选")
	}
	return true
}

// sleep 等一会儿或直到 ctx 取消。
func sleep(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
