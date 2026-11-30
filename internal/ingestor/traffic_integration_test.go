//go:build integration

package ingestor

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/traffic"
	"github.com/V3teran/liusha/internal/worker"
)

// newTestTraffic 起一次性 Postgres（dbtest）+ miniredis（聚合窗口与 asynq enqueue），
// 组一份贴近生产装配、只含 spawnProxyTask 所需依赖的 Traffic。
func newTestTraffic(t *testing.T, batchSize int) (*Traffic, *miniredis.Miniredis) {
	t.Helper()
	pool := dbtest.NewPgPool(t)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	enq := worker.NewClient(asynq.RedisClientOpt{Addr: mr.Addr()})
	t.Cleanup(func() { _ = enq.Close() })
	return &Traffic{
		rdb:         rdb,
		assignments: assignment.NewStore(pool),
		tasks:       task.NewStore(pool),
		agg:         newAggregator(rdb, batchSize, 10*time.Second, zerolog.Nop()),
		proxyStore:  traffic.NewProxyStore(pool),
		agentRuns:   agentrun.NewStore(pool),
		enq:         enq,
		logger:      zerolog.Nop(),
	}, mr
}

// seedProxyTraffic 落 n 条某 host 的代理流量（未被任何 task 认领）。
func seedProxyTraffic(t *testing.T, tr *Traffic, host string, n int) {
	t.Helper()
	for range n {
		if _, err := tr.proxyStore.Append(context.Background(), traffic.ProxyTraffic{
			Host: host, Method: "GET", URL: "http://" + host + "/", Path: "/", StatusCode: 200,
		}); err != nil {
			t.Fatalf("append proxy_traffic: %v", err)
		}
	}
}

// 抢锁时窗口已清零：锁存续期间积压超过一批时，领完一批的剩余行没有任何窗口能触发，尾批永远
// 不下发。spawnProxyTask 领满一批后发现仍有剩余，要按剩余量重开该主机的窗口。
func TestSpawnProxyTask_ReopensWindowForBacklog(t *testing.T) {
	const host = "backlog.example.com"
	tr, mr := newTestTraffic(t, 3)
	ctx := context.Background()
	seedProxyTraffic(t, tr, host, 5)

	if won, err := tr.agg.claimAndReset(ctx, host); err != nil || !won {
		t.Fatalf("claimAndReset: won=%v err=%v", won, err)
	}
	tr.spawnProxyTask(ctx, host)

	remaining, err := tr.proxyStore.CountUnconsumedByHost(ctx, host, 100)
	if err != nil {
		t.Fatalf("count unconsumed: %v", err)
	}
	if remaining != 2 {
		t.Fatalf("领满一批 3 条后应剩 2 条，得 %d", remaining)
	}
	if got, err := mr.Get(tr.agg.countKey(host)); err != nil || got != "2" {
		t.Fatalf("应按剩余量 2 重开窗口，计数=%q err=%v", got, err)
	}
	if !mr.Exists(tr.agg.firstKey(host)) {
		t.Fatal("重开的窗口应有首条时间，超时补偿才找得到它")
	}
	if ok, _ := mr.SIsMember(tr.agg.hostsKey(), host); !ok {
		t.Fatal("重开的窗口应登记进活跃集")
	}
}

// 恰好领满一批且没有剩余：不重开窗口——否则超时补偿会再建一个领不到流量的空任务。
func TestSpawnProxyTask_NoReopenWhenBatchDrainsHost(t *testing.T) {
	const host = "exact.example.com"
	tr, mr := newTestTraffic(t, 3)
	ctx := context.Background()
	seedProxyTraffic(t, tr, host, 3)

	if won, err := tr.agg.claimAndReset(ctx, host); err != nil || !won {
		t.Fatalf("claimAndReset: won=%v err=%v", won, err)
	}
	tr.spawnProxyTask(ctx, host)

	remaining, err := tr.proxyStore.CountUnconsumedByHost(ctx, host, 100)
	if err != nil {
		t.Fatalf("count unconsumed: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("恰好一批应全部领走，剩 %d", remaining)
	}
	if mr.Exists(tr.agg.countKey(host)) || mr.Exists(tr.agg.firstKey(host)) {
		t.Fatal("没有剩余时不应重开窗口")
	}
	if ok, _ := mr.SIsMember(tr.agg.hostsKey(), host); ok {
		t.Fatal("没有剩余时不应登记进活跃集")
	}
}
