package retrievalstatus

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 记录被改坏（不是合法 JSON）时读不出来要报错：降级状态宁可报错重试，也不假装健康。
func TestGet_CorruptRecordIsAnError(t *testing.T) {
	ctx := t.Context()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	st := New(rdb)

	require.NoError(t, rdb.Set(ctx, key, "{不是JSON", 0).Err())
	_, ok, err := st.Get(ctx)
	require.Error(t, err, "坏记录应报错")
	assert.False(t, ok, "读不出记录时不得当作健康")
	assert.Contains(t, err.Error(), "解析检索降级记录")
}

// Redis 故障时 Fail / Recover / Get 原样交回错误，不假装成功。
func TestStore_RedisFailureSurfacesAsErrors(t *testing.T) {
	ctx := t.Context()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	st := New(rdb)

	mr.SetError("模拟 Redis 故障")
	require.Error(t, st.Fail(ctx, "上游报错"), "写失败应报错")
	require.Error(t, st.Recover(ctx), "清除失败应报错")
	_, _, err := st.Get(ctx)
	require.Error(t, err, "读失败应报错")
}

// Sink 在 Redis 故障时不阻塞检索本身：Degraded 失败只记日志不 panic；Healthy 清除失败把状态拨
// 回去（下轮成功调用重试清除），故障恢复后的第一次 Healthy 真正清掉记录。
func TestSink_RedisFailureKeepsRetryPending(t *testing.T) {
	ctx := t.Context()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	sink := NewSink(rdb, zerolog.Nop())

	require.NoError(t, sink.store.Fail(ctx, "上游欠费"), "先写一份降级记录")
	mr.SetError("模拟 Redis 故障")
	sink.Degraded(ctx, "再次失败") // 写失败：记日志，不影响调用方
	sink.Healthy(ctx)          // 清除失败：状态拨回去，保持「待清除」

	mr.SetError("")
	_, ok, err := sink.store.Get(ctx)
	require.NoError(t, err)
	assert.True(t, ok, "清除失败时记录应还在")
	sink.Healthy(ctx) // 故障恢复后的第一次成功调用重试清除
	_, ok, err = sink.store.Get(ctx)
	require.NoError(t, err)
	assert.False(t, ok, "重试应清掉记录")
}
