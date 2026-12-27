package worker

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// RedisOpt 把 go-redis 连接选项换算为任务队列连接选项：同一实例同一库，超时与池一致。
func TestRedisOpt(t *testing.T) {
	o := &redis.Options{
		Network: "tcp", Addr: "127.0.0.1:6379", Username: "u", Password: "p", DB: 3,
		DialTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 3 * time.Second,
	}
	got := RedisOpt(o)
	assert.Equal(t, "tcp", got.Network)
	assert.Equal(t, "127.0.0.1:6379", got.Addr)
	assert.Equal(t, "u", got.Username)
	assert.Equal(t, "p", got.Password)
	assert.Equal(t, 3, got.DB)
	assert.Equal(t, time.Second, got.DialTimeout)
	assert.Equal(t, 2*time.Second, got.ReadTimeout)
}

// EnqueueRespond 按「哪条消息、哪个成员」幂等：同一成员对同一条消息只入队一次，重复投递
// 照常成功；缺会话、任务、成员或消息序号的请求拒收。
func TestEnqueueRespond(t *testing.T) {
	c, mr := newTestClient(t)
	ctx := t.Context()
	r := RespondRequest{ConversationID: "c1", TaskID: "t1", Member: "executor", ReplyTo: 7}

	require.NoError(t, c.EnqueueRespond(ctx, r))
	require.NoError(t, c.EnqueueRespond(ctx, r), "重复投递同一回应应幂等成功")

	insp := asynq.NewInspector(asynq.RedisClientOpt{Addr: mr.Addr()})
	t.Cleanup(func() { _ = insp.Close() })
	tasks, err := insp.ListPendingTasks(QueueRespond)
	require.NoError(t, err)
	require.Len(t, tasks, 1, "幂等：队列里恰好一条")
	var got RespondRequest
	require.NoError(t, json.Unmarshal(tasks[0].Payload, &got))
	assert.Equal(t, r, got)

	// 同一成员回应另一条消息是新的回应（序号不同）。
	other := r
	other.ReplyTo = 8
	require.NoError(t, c.EnqueueRespond(ctx, other))
	tasks, err = insp.ListPendingTasks(QueueRespond)
	require.NoError(t, err)
	assert.Len(t, tasks, 2)

	// 必填校验：缺会话、成员或序号都拒收。
	for name, bad := range map[string]RespondRequest{
		"缺会话":   {TaskID: "t1", Member: "executor", ReplyTo: 7},
		"缺成员":   {ConversationID: "c1", TaskID: "t1", ReplyTo: 7},
		"序号非正":  {ConversationID: "c1", TaskID: "t1", Member: "executor", ReplyTo: 0},
		"缺任务编号": {ConversationID: "c1", Member: "executor", ReplyTo: 7},
	} {
		require.Error(t, c.EnqueueRespond(ctx, bad), "%s 应拒收", name)
	}
}

// 回应经 AsynqMux 分发到注册的处理函数；载荷残缺按 SkipRetry 拒绝（不重试）。
func TestMux_RespondDispatch(t *testing.T) {
	m := NewMux()
	var got RespondRequest
	m.HandleRespond(func(_ context.Context, r RespondRequest) error {
		got = r
		return nil
	})
	mux := m.AsynqMux()

	body, err := json.Marshal(RespondRequest{ConversationID: "c1", TaskID: "t1", Member: "monitor", ReplyTo: 3})
	require.NoError(t, err)
	require.NoError(t, mux.ProcessTask(t.Context(), asynq.NewTask(TaskTypeRespond, body)))
	assert.Equal(t, "monitor", got.Member)
	assert.EqualValues(t, 3, got.ReplyTo)

	// 载荷残缺：缺成员（或序号非正）不是可重试的失败。
	bad, err := json.Marshal(RespondRequest{ConversationID: "c1", ReplyTo: 3})
	require.NoError(t, err)
	err = mux.ProcessTask(t.Context(), asynq.NewTask(TaskTypeRespond, bad))
	require.ErrorIs(t, err, asynq.SkipRetry)
}

// Runners 列出在线的 runner 实例：起一个 asynq server，稍候清单里应出现它（并发数如实上报）。
func TestRunners(t *testing.T) {
	c, mr := newTestClient(t)
	srv := asynq.NewServer(asynq.RedisClientOpt{Addr: mr.Addr()}, asynq.Config{Concurrency: 7})
	mux := NewMux().AsynqMux()
	go func() { _ = srv.Run(mux) }()
	t.Cleanup(srv.Shutdown)

	deadline := time.Now().Add(5 * time.Second)
	var runners []Runner
	var err error
	for time.Now().Before(deadline) {
		runners, err = c.Runners()
		require.NoError(t, err)
		if len(runners) > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	require.Len(t, runners, 1, "在线 runner 应出现在清单里")
	assert.Equal(t, 7, runners[0].Concurrency)
	assert.Equal(t, RunnerStatusActive, runners[0].Status)
}
