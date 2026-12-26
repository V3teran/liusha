package retrievalstatus

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return New(rdb)
}

// TestFailGetRecover 锁定降级记录的语义：Fail 写入带原因与时间（读取可见），
// Recover 清除（幂等），无记录时 ok=false。
func TestFailGetRecover(t *testing.T) {
	ctx := t.Context()
	st := newStore(t)

	if _, ok, err := st.Get(ctx); err != nil || ok {
		t.Fatalf("无记录时 ok 应为 false: ok=%v err=%v", ok, err)
	}

	if err := st.Fail(ctx, "402 上游欠费"); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := st.Get(ctx)
	if err != nil || !ok {
		t.Fatalf("失败后应可读回: ok=%v err=%v", ok, err)
	}
	if rec.Reason != "402 上游欠费" || time.Since(rec.At) > time.Minute {
		t.Fatalf("记录内容错误: %+v", rec)
	}

	if err := st.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.Get(ctx); ok {
		t.Fatal("清除后应无记录")
	}
	// 幂等：再清一次也不报错
	if err := st.Recover(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestFailRefreshesTTL 锁定「持续失败期间记录不过期」：两次 Fail 后 TTL 被刷新到满额。
func TestFailRefreshesTTL(t *testing.T) {
	ctx := t.Context()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	st := New(rdb)

	if err := st.Fail(ctx, "第一次"); err != nil {
		t.Fatal(err)
	}
	mr.FastForward(TTL - time.Minute) // 快进到即将过期
	if _, ok, _ := st.Get(ctx); !ok {
		t.Fatal("记录应仍在")
	}
	if err := st.Fail(ctx, "第二次"); err != nil {
		t.Fatal(err)
	}
	mr.FastForward(TTL - time.Minute) // 再快进同等时长：若 TTL 被刷新应仍在
	rec, ok, _ := st.Get(ctx)
	if !ok || rec.Reason != "第二次" {
		t.Fatalf("持续失败应刷新 TTL: ok=%v rec=%+v", ok, rec)
	}
}

// Sink 是检索状态的上报口（corpus 的语义检索成败经它写降级记录）：Degraded 写入、Healthy 清除。
func TestSink_ReportsDegradedAndHealthy(t *testing.T) {
	ctx := t.Context()
	st := newStore(t)
	sink := NewSink(st.rdb, zerolog.Nop())

	sink.Degraded(ctx, "语义调用超时")
	rec, ok, err := st.Get(ctx)
	require.NoError(t, err)
	require.True(t, ok, "降级写入可见")
	assert.Equal(t, "语义调用超时", rec.Reason)

	sink.Healthy(ctx)
	_, ok, _ = st.Get(ctx)
	assert.False(t, ok, "恢复后记录清除")

	// 幂等：恢复后再 Healthy 不报错。
	sink.Healthy(ctx)
}
