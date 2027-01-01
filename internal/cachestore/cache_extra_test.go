package cachestore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 回填与诊断的边界：不可序列化的值不回填（值照常返回）、本地代际推进后在途回填落空、
// DropL1 只清本层（模拟本进程冷启但共享层仍热）、Redis 不可用或调用方已取消时失效照常完成。

func TestFillGuarded_UnserializableValueStillReturned(t *testing.T) {
	c := newTestCache(t)
	ctx := t.Context()

	// 值带 channel（json 编不开）：回填放弃，但读照常把它交给调用方
	got, err := ReadThrough[any](ctx, c, "k",
		func(any) []string { return []string{"k"} },
		func(context.Context) (any, error) { return make(chan int), nil })
	require.NoError(t, err)
	_, ok := got.(chan int)
	assert.True(t, ok, "不可序列化的值原样返回")
}

func TestFillL1_GenerationAdvancedDropsLateFill(t *testing.T) {
	c := newTestCache(t)
	gen := c.gen.Load()
	c.fillL1(gen+1, []byte(`"迟到"`), []string{"k"})
	assert.False(t, c.L1Has("k"), "代际已推进：迟到的回填落空")
	c.fillL1(gen, []byte(`"当下"`), []string{"k"})
	assert.True(t, c.L1Has("k"), "代际一致照常回填")
}

func TestDropL1_ClearsLocalOnly(t *testing.T) {
	c := newTestCache(t)
	ctx := t.Context()
	v, err := ReadThrough(ctx, c, "k",
		func(string) []string { return []string{"k"} },
		func(context.Context) (string, error) { return "v", nil })
	require.NoError(t, err)
	assert.Equal(t, "v", v)
	assert.True(t, c.L1Has("k"), "首次读回填了 L1")

	// 本进程冷启（L1 清空）但共享层仍热：再读直接从 L2 命中，不回源
	c.DropL1("k")
	assert.False(t, c.L1Has("k"))
	hit, err := ReadThrough(ctx, c, "k",
		func(string) []string { return []string{"k"} },
		func(context.Context) (string, error) { return "", errors.New("L2 仍热时不应回源") })
	require.NoError(t, err)
	assert.Equal(t, "v", hit)
	assert.True(t, c.L1Has("k"), "L2 命中后回填 L1")
}

// 共享层暂不可读时仍可回源并命中本地快照；恢复后，失效通知应让下一次读重新取值。
func TestReadThrough_RedisUnavailableThenRecovered(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { require.NoError(t, rdb.Close()) })
	c := New(rdb, 0)
	ctx := t.Context()
	loads := 0
	read := func() int {
		t.Helper()
		v, err := ReadThrough(ctx, c, staleKey, func(int) []string { return []string{staleKey} },
			func(context.Context) (int, error) { loads++; return loads, nil })
		require.NoError(t, err)
		return v
	}

	mr.SetError("ERR 暂不可用")
	require.Equal(t, 1, read())
	require.Equal(t, 1, read(), "共享层故障期间不重复回源")
	require.False(t, mr.Exists(c.l2Key(staleKey)))
	mr.SetError("")
	c.Invalidate(ctx, staleKey)
	require.Equal(t, 2, read())
	c.DropL1(staleKey)
	require.Equal(t, 2, read(), "共享层已恢复，冷读应命中最新回填")
	require.Equal(t, 2, loads)
}

func TestPublish_EmptyKeysNoop(t *testing.T) {
	c := newTestCache(t)
	assert.NoError(t, c.publish(t.Context(), nil), "空批次不发起广播")
}

// Redis 不可用：失效是写路径的收尾，事实源已经写成——它不返回错误、不挂住，调用的写照常成功。
// 广播失败只记日志；别的进程最多晚 l1TTL 看到新值。
func TestInvalidate_RedisDownDoesNotFailOrHang(t *testing.T) {
	c := newTestCache(t)
	readWithLoad(t, c, "旧值", nil) // 先让本进程缓存这个键
	require.True(t, c.L1Has(staleKey))
	_ = c.rdb.Close()
	done := make(chan struct{})
	go func() {
		c.Invalidate(t.Context(), staleKey)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Redis 宕机时失效不应挂住")
	}
	assert.False(t, c.L1Has(staleKey), "本进程的 L1 不依赖 Redis，照常清掉")
}

// 调用方的 ctx 已经取消（客户端在写完事实源的那一刻断开）：失效是这次写的收尾，不随之作废——
// 否则本进程的键没清、下一次读仍是旧值。
func TestInvalidate_SurvivesCanceledCallerContext(t *testing.T) {
	c := newTestCache(t)
	readWithLoad(t, c, "旧值", nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.Invalidate(ctx, staleKey)
	assert.False(t, c.L1Has(staleKey), "调用方已取消也要清掉本进程的键")
	n, err := c.rdb.Exists(t.Context(), c.l2Key(staleKey)).Result()
	require.NoError(t, err)
	assert.Zero(t, n, "L2 也照常清掉")
}
