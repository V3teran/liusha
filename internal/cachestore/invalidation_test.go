package cachestore

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// newTestCache 起一个 miniredis 支撑的共享缓存（不依赖真 Redis）。
func newTestCache(t *testing.T) *Cache {
	t.Helper()
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("miniredis.Run: %v", err)
	}
	t.Cleanup(mr.Close)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return New(rdb, 0)
}

// OnInvalidate 注册的回调应在 Subscribe 收到失效消息、清完键后被触发，并拿到失效键列表。
func TestOnInvalidate_HookFiredWithKeys(t *testing.T) {
	c := newTestCache(t)

	fired := make(chan []string, 4)
	c.OnInvalidate(func(_ context.Context, keys []string) { fired <- keys })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// 订阅生效时的同步会清掉订阅之前回填的条目：先放一个哨兵键，等它被清掉——此后预热的条目
	// 只会被失效消息清掉。
	const sentinel = "settingstore:sentinel"
	c.Fill(ctx, "v", []string{sentinel})
	go func() { _ = c.Subscribe(ctx) }()
	select {
	case keys := <-fired:
		if len(keys) != 1 || keys[0] != sentinel {
			t.Fatalf("订阅生效时应清掉哨兵键，得 %v", keys)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("订阅生效后未同步 L1")
	}

	// 订阅已生效：预热 L1，验证失效后被清。
	c.Fill(ctx, "v", []string{"settingstore:proxy_filter"})
	if !c.L1Has("settingstore:proxy_filter") {
		t.Fatal("Fill 后 L1 应命中")
	}

	if err := c.Invalidate(ctx, "settingstore:proxy_filter"); err != nil {
		t.Fatalf("Invalidate: %v", err)
	}

	select {
	case keys := <-fired:
		if len(keys) != 1 || keys[0] != "settingstore:proxy_filter" {
			t.Fatalf("回调收到的键列表错: %#v", keys)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("2s 内未触发 OnInvalidate 回调")
	}
	if c.L1Has("settingstore:proxy_filter") {
		t.Fatal("失效后 L1 仍命中——evict 未生效")
	}
}

// 多个回调按注册序全部触发。
func TestOnInvalidate_MultipleHooks(t *testing.T) {
	c := newTestCache(t)

	var wg sync.WaitGroup
	wg.Add(2)
	c.OnInvalidate(func(_ context.Context, _ []string) { wg.Done() })
	c.OnInvalidate(func(_ context.Context, _ []string) { wg.Done() })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = c.Subscribe(ctx) }()
	waitSubscribed(t, c)

	if err := c.Invalidate(ctx, "settingstore:compaction"); err != nil {
		t.Fatalf("Invalidate: %v", err)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("2s 内两个回调未全部触发")
	}
}

// waitSubscribed 轮询直到 miniredis 记录到订阅者，避免广播先于 Subscribe 就绪而丢失。
func waitSubscribed(t *testing.T, c *Cache) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if n, err := c.rdb.PubSubNumSub(context.Background(), c.channel).Result(); err == nil {
			if cnt, ok := n[c.channel]; ok && cnt >= 1 {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("订阅者未在 2s 内就绪")
}
