package ingestor

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newLoggingAggregator 起一个把日志写进缓冲的聚合器：既测行为，也断言「失败要可见」的告警
// 真的发了——这些 best-effort 写失败不阻断主流程，唯一留下的痕迹就是这条日志。
func newLoggingAggregator(t *testing.T, batchSize int, window time.Duration) (*aggregator, *miniredis.Miniredis, *syncBuffer) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	buf := &syncBuffer{}
	return newAggregator(rdb, batchSize, window, zerolog.New(buf)), mr, buf
}

// Redis 不可用时 observe 的失败要上抛：调用方（handleExternalSnap）据此知道窗口没记上，
// 不能当作「未触发」悄悄吞掉。
func TestAggregator_ObserveFailsWhenRedisDown(t *testing.T) {
	agg, mr, _ := newLoggingAggregator(t, 3, 10*time.Second)
	mr.Close()

	_, err := agg.observe(t.Context(), "down.example.com")
	require.Error(t, err)
}

// 首条键缺失而计数还在（TTL 边界）：超时判定按注释的约定退化成「从当前起算」——首条时间取
// 当下，窗口不会立刻误判超时。
func TestAggregator_Observe_FallsBackToNowWhenFirstStampMissing(t *testing.T) {
	agg, mr, _ := newLoggingAggregator(t, 100, 10*time.Second)
	const host = "stale.example.com"
	_, err := mr.Incr(agg.countKey(host), 2) // 计数已在，首条键没了（已被清 / TTL 过期）
	require.NoError(t, err)

	w, err := agg.observe(t.Context(), host)
	require.NoError(t, err)
	assert.EqualValues(t, 3, w.Count)
	assert.False(t, w.Triggered, "首条时间退化成当下，窗口不应误判超时")
	assert.GreaterOrEqual(t, w.FirstMs, time.Now().Add(-time.Minute).UnixMilli(), "首条时间应退化为当下")
}

// 活跃集登记失败（键类型冲突）不阻断观察，但告警要可见：静默 host 会因此失去超时补偿，
// 不留痕的话尾批永远不下发且没人知道为什么。
func TestAggregator_ObserveWarnsWhenActiveSetUnwritable(t *testing.T) {
	agg, mr, buf := newLoggingAggregator(t, 100, 10*time.Second)
	// 把活跃集占成 string：对它 SAdd 会 WRONGTYPE。
	require.NoError(t, mr.Set(agg.hostsKey(), "occupied"))

	w, err := agg.observe(t.Context(), "reg.example.com")
	require.NoError(t, err)
	assert.EqualValues(t, 1, w.Count)
	assert.Contains(t, buf.String(), "agg 活跃集登记失败", "登记失败要告警留痕")
}

// Redis 不可用时抢锁失败要以错误上抛：调用方分得清「别的实例先占了」（幂等跳过）与
// 「Redis 挂了」（这轮窗口没人建任务）。
func TestAggregator_ClaimFailsWhenRedisDown(t *testing.T) {
	agg, mr, _ := newLoggingAggregator(t, 3, 10*time.Second)
	mr.Close()

	won, err := agg.claimAndReset(t.Context(), "down.example.com")
	require.Error(t, err)
	assert.False(t, won)
}

// 抢到锁但从活跃集移除失败（键类型冲突）：窗口照常清零、照常返回赢，告警要可见——
// sweep 的孤儿剔除兜得住残留，但不能悄悄失败。
func TestAggregator_ClaimWarnsWhenActiveSetRemoveFails(t *testing.T) {
	agg, mr, buf := newLoggingAggregator(t, 3, 10*time.Second)
	const host = "srem.example.com"
	_, err := agg.observe(t.Context(), host)
	require.NoError(t, err)
	// 把活跃集换成 string：对它 SRem 会 WRONGTYPE。
	mr.Del(agg.hostsKey())
	require.NoError(t, mr.Set(agg.hostsKey(), "occupied"))

	won, err := agg.claimAndReset(t.Context(), host)
	require.NoError(t, err)
	assert.True(t, won, "锁抢到了就该赢，活跃集移除失败只降级")
	assert.False(t, mr.Exists(agg.countKey(host)), "窗口计数应清零")
	assert.Contains(t, buf.String(), "agg 活跃集移除失败", "移除失败要告警留痕")
}

// Redis 不可用时为积压重开窗口失败要上抛：调用方只告警不重试，但失败不能装成功。
func TestAggregator_ReopenFailsWhenRedisDown(t *testing.T) {
	agg, mr, _ := newLoggingAggregator(t, 3, 10*time.Second)
	mr.Close()

	require.Error(t, agg.reopen(t.Context(), "down.example.com", 2))
}

// Redis 不可用时超时扫描失败要上抛，调用方（sweepOnce）下轮重试。
func TestAggregator_SweepFailsWhenRedisDown(t *testing.T) {
	agg, mr, _ := newLoggingAggregator(t, 3, 10*time.Second)
	mr.Close()

	_, err := agg.sweepExpired(t.Context())
	require.Error(t, err)
}
