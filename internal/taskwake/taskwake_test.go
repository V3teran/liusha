package taskwake

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newClient(t *testing.T) (*redis.Client, *Publisher, *Source) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb, NewPublisher(rdb), NewSource(rdb)
}

// 发与订按同一个频道名对上：接口层发了，在跑任务的那一轮收得到，内容一字不差。
func TestPublishSubscribeRoundTrip(t *testing.T) {
	_, pub, src := newClient(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events, err := src.Subscribe(ctx, "t1")
	require.NoError(t, err)

	at := time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC)
	require.NoError(t, pub.Publish(t.Context(), "t1", Event{Kind: KindReviewRequested, Reason: "请看新目标", At: at}))
	require.NoError(t, pub.Publish(t.Context(), "t1", Event{Kind: KindActionAssigned, ActionID: "a1"}))
	require.NoError(t, pub.Publish(t.Context(), "t2", Event{Kind: KindControl}), "别的任务的频道互不干扰")

	got := receive(t, events)
	assert.Equal(t, Event{Kind: KindReviewRequested, Reason: "请看新目标", At: at}, got)
	got = receive(t, events)
	assert.Equal(t, KindActionAssigned, got.Kind)
	assert.Equal(t, "a1", got.ActionID)
	assert.False(t, got.At.IsZero(), "没给时间就记发送时刻")
	assert.Equal(t, "liusha:task-wake:t1", Channel("t1"))

	cancel()
	select {
	case _, ok := <-events:
		assert.False(t, ok, "ctx 结束后通道关闭")
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 结束后订阅没有收尾")
	}
}

// 没有人订阅时发事件不报错（Redis Pub/Sub 的语义）；订阅不存在的任务也不报错；没有发布器、没有
// 任务编号时什么都不做。
func TestPublishIsBestEffort(t *testing.T) {
	_, pub, src := newClient(t)
	require.NoError(t, pub.Publish(t.Context(), "nobody", Event{Kind: KindControl}))
	var none *Publisher
	assert.NoError(t, none.Publish(t.Context(), "t1", Event{Kind: KindControl}))
	assert.NoError(t, pub.Publish(t.Context(), "", Event{Kind: KindControl}))

	events, err := src.Subscribe(t.Context(), "later")
	require.NoError(t, err)
	require.NoError(t, pub.Publish(t.Context(), "later", Event{Kind: KindGoalChanged}))
	assert.Equal(t, KindGoalChanged, receive(t, events).Kind)
}

// 订阅者读得慢时丢掉多余的事件，不卡住分发：事件只是「现在就看一眼」的提示，丢了有轮询兜底。
func TestSubscribeDropsWhenBufferFull(t *testing.T) {
	_, pub, src := newClient(t)
	events, err := src.Subscribe(t.Context(), "t1")
	require.NoError(t, err)
	const sent = subscribeBuffer + 5
	for range sent {
		require.NoError(t, pub.Publish(t.Context(), "t1", Event{Kind: KindControl}))
	}
	// 等分发把发出去的都处理完再读：读得早会让出位置，后面的又挤得进来
	time.Sleep(300 * time.Millisecond)
	assert.Len(t, events, subscribeBuffer, "没有人读时只留得下缓冲里那么多")
}

// Redis 不可用时发与订都报错，由调用方按「只靠轮询」处置。
func TestRedisDown(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	pub, src := NewPublisher(rdb), NewSource(rdb)
	_, err := src.Subscribe(t.Context(), "t1")
	require.NoError(t, err)
	mr.Close()

	err = pub.Publish(t.Context(), "t1", Event{Kind: KindControl})
	require.ErrorContains(t, err, "taskwake: 发送 task.control 失败")
	_, err = src.Subscribe(t.Context(), "t1")
	assert.ErrorContains(t, err, "订阅任务 t1 的唤醒事件失败")
}

func receive(t *testing.T, events <-chan Event) Event {
	t.Helper()
	select {
	case ev, ok := <-events:
		require.True(t, ok, "通道不应关闭")
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("没有收到唤醒事件")
		return Event{}
	}
}
