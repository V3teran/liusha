package cachestore

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

const staleKey = "settingstore:override:runtime"

// readWithLoad 经 ReadThrough 读 staleKey，load 返回 src 并在返回前执行 during（模拟慢读期间发生的事）。
func readWithLoad(t *testing.T, c *Cache, src string, during func()) string {
	t.Helper()
	v, err := ReadThrough(context.Background(), c, staleKey,
		func(string) []string { return []string{staleKey} },
		func(context.Context) (string, error) {
			if during != nil {
				during()
			}
			return src, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// 读方从事实源读到旧值的同时写方提交并失效（本进程）：迟到的回填不得把旧值写回缓存——
// L1 没有其它驱逐手段，旧值会一直留到下一次失效。
func TestReadThrough_LateFillAfterLocalInvalidateIsDropped(t *testing.T) {
	c := newTestCache(t)
	ctx := context.Background()

	got := readWithLoad(t, c, "旧值", func() {
		if err := c.Invalidate(ctx, staleKey); err != nil {
			t.Fatal(err)
		}
	})
	if got != "旧值" {
		t.Fatalf("本次读仍返回读到的值，得 %q", got)
	}
	if c.L1Has(staleKey) {
		t.Fatal("失效之后的迟到回填不应进入 L1")
	}
	if n, _ := c.rdb.Exists(ctx, c.l2Key(staleKey)).Result(); n != 0 {
		t.Fatal("失效之后的迟到回填不应进入 L2")
	}
	if got := readWithLoad(t, c, "新值", nil); got != "新值" {
		t.Fatalf("下一次读应回源取新值，得 %q", got)
	}
}

// 跨进程：另一进程在本进程慢读期间写库并失效（删 L2、广播），本进程还没收到广播就回填——
// L2 是各进程共享的，旧值写进去其它进程都会读到它，直到 TTL。
func TestReadThrough_LateFillAfterRemoteInvalidateIsDropped(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	reader, writer := New(rdb, 0), New(rdb, 0)
	ctx := context.Background()

	readWithLoad(t, reader, "旧值", func() {
		if err := writer.Invalidate(ctx, staleKey); err != nil {
			t.Fatal(err)
		}
	})
	if n, _ := rdb.Exists(ctx, reader.l2Key(staleKey)).Result(); n != 0 {
		t.Fatal("别的进程失效之后，迟到的回填不应写进共享的 L2")
	}
	if reader.L1Has(staleKey) {
		t.Fatal("别的进程失效之后，迟到的回填不应进入 L1")
	}
}

// L1 条目有界过期：失效消息丢了（订阅断线期间的广播收不到），旧值也不能一直沿用。
func TestReadThrough_L1EntriesExpire(t *testing.T) {
	c := newTestCache(t)
	now := time.Now()
	c.l1.now = func() time.Time { return now }

	readWithLoad(t, c, "旧值", nil)
	_ = c.rdb.Del(context.Background(), c.l2Key(staleKey)).Err() // 只看 L1 的行为
	if got := readWithLoad(t, c, "不应回源", nil); got != "旧值" {
		t.Fatalf("有效期内应命中 L1，得 %q", got)
	}
	now = now.Add(l1TTL + time.Second)
	if got := readWithLoad(t, c, "新值", nil); got != "新值" {
		t.Fatalf("L1 过期后应回源，得 %q", got)
	}
}

// 订阅断线重连期间的失效广播收不到：重连后清掉本进程 L1 里的全部条目，并把这些键交给失效回调
// （过滤链、模型实例这类运行期状态只靠回调重建，漏一条广播就一直沿用旧配置）。
func TestSubscribe_ResubscribeDropsL1AndFiresHooks(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	c := New(rdb, 0)
	fired := make(chan []string, 4)
	c.OnInvalidate(func(_ context.Context, keys []string) { fired <- keys })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = c.Subscribe(ctx) }()
	waitSubscribed(t, c)
	c.Fill(ctx, "v", []string{staleKey})

	// 断线：期间的失效广播丢失，随后客户端自动重连并重新订阅
	mr.Close()
	if err := mr.Restart(); err != nil {
		t.Fatal(err)
	}
	select {
	case keys := <-fired:
		if len(keys) != 1 || keys[0] != staleKey {
			t.Fatalf("重连后应把 L1 里的键交给回调，得 %v", keys)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("重连后未触发失效回调")
	}
	if c.L1Has(staleKey) {
		t.Fatal("重连后 L1 应清空")
	}
}

// 订阅生效之前的失效广播同样收不到（进程刚启动时订阅还在建立）：首次订阅生效也清掉本进程 L1 里的
// 条目并交给失效回调，不能只在重连之后才同步。
func TestSubscribe_FirstSubscriptionDropsL1AndFiresHooks(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	c := New(rdb, 0)
	fired := make(chan []string, 4)
	c.OnInvalidate(func(_ context.Context, keys []string) { fired <- keys })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Fill(ctx, "v", []string{staleKey}) // 订阅建立之前就回填了

	go func() { _ = c.Subscribe(ctx) }()
	select {
	case keys := <-fired:
		if len(keys) != 1 || keys[0] != staleKey {
			t.Fatalf("订阅生效后应把 L1 里的键交给回调，得 %v", keys)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("订阅生效后未触发失效回调")
	}
	if c.L1Has(staleKey) {
		t.Fatal("订阅生效后 L1 应清空")
	}
}
