package worker

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
)

// 启动 miniredis 并构造一个 Client，测试结束自动 Close。
func newTestClient(t *testing.T) (*Client, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	c := NewClient(asynq.RedisClientOpt{Addr: mr.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	return c, mr
}

func TestRole_Queue(t *testing.T) {
	if got := RoleAgent.Queue(); got != QueueAgent {
		t.Fatalf("RoleAgent.Queue() = %q, want %q", got, QueueAgent)
	}
}

func TestClient_Enqueue_RoutesQueue(t *testing.T) {
	c, _ := newTestClient(t)

	id, q, err := c.Enqueue(
		context.Background(),
		RoleAgent,
		Payload{AgentRunID: "task-1", TaskID: "task-1", TaskRole: RoleAgent},
	)
	if err != nil {
		t.Fatalf("Enqueue err = %v", err)
	}
	if id == "" {
		t.Fatalf("expected non-empty task id")
	}
	if q != QueueAgent {
		t.Fatalf("queue = %q, want %q", q, QueueAgent)
	}
}

// 同 AgentRunID 第二次 Enqueue 必须报错（asynq 默认行为：ErrTaskIDConflict）。
func TestClient_Enqueue_Idempotent(t *testing.T) {
	c, _ := newTestClient(t)
	ctx := context.Background()
	p := Payload{AgentRunID: "dup-1", TaskID: "task-1", TaskRole: RoleAgent}

	if _, _, err := c.Enqueue(ctx, RoleAgent, p); err != nil {
		t.Fatalf("first enqueue err = %v", err)
	}
	_, _, err := c.Enqueue(ctx, RoleAgent, p)
	if err == nil {
		t.Fatalf("expected error on duplicate AgentRunID, got nil")
	}
	if !errors.Is(err, asynq.ErrTaskIDConflict) {
		t.Fatalf("expected ErrTaskIDConflict, got %v", err)
	}
}

func TestMux_Register_AndAsynqMux(t *testing.T) {
	m := NewMux()
	called := false
	m.Register(RoleAgent, func(_ context.Context, _ Payload) error {
		called = true
		return nil
	})

	mux := m.AsynqMux()
	if mux == nil {
		t.Fatalf("AsynqMux() returned nil")
	}

	// 直接调用 ServeMux.ProcessTask 验证路由 + 反序列化。
	payloadBytes, err := json.Marshal(Payload{AgentRunID: "t1", TaskRole: RoleAgent})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	task := asynq.NewTask(TaskTypeRun, payloadBytes)
	if err := mux.ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("ProcessTask err = %v", err)
	}
	if !called {
		t.Fatalf("main handler should have been called")
	}
}

// 未注册的 role 应返回 SkipRetry，避免无限重试。
func TestMux_UnknownRole_SkipsRetry(t *testing.T) {
	m := NewMux()
	mux := m.AsynqMux()

	payloadBytes, _ := json.Marshal(Payload{AgentRunID: "t1", TaskRole: TaskRole("nonexistent")})
	task := asynq.NewTask(TaskTypeRun, payloadBytes)

	err := mux.ProcessTask(context.Background(), task)
	if err == nil {
		t.Fatalf("expected SkipRetry error, got nil")
	}
	if !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("expected SkipRetry, got %v", err)
	}
}

// 端到端：Enqueue → asynq.Server 处理 → handler 收到 Payload。
func TestEndToEnd_EnqueueAndProcess(t *testing.T) {
	c, mr := newTestClient(t)
	ctx := context.Background()

	var (
		mu       sync.Mutex
		received Payload
		done     = make(chan struct{}, 1)
	)

	m := NewMux()
	m.Register(RoleAgent, func(_ context.Context, p Payload) error {
		mu.Lock()
		received = p
		mu.Unlock()
		select {
		case done <- struct{}{}:
		default:
		}
		return nil
	})

	srv := asynq.NewServer(
		asynq.RedisClientOpt{Addr: mr.Addr()},
		asynq.Config{
			Concurrency: 1,
			Queues:      map[string]int{QueueAgent: 5},
			Logger:      discardLogger{},
		},
	)
	go func() { _ = srv.Run(m.AsynqMux()) }()
	t.Cleanup(srv.Shutdown)

	want := Payload{AgentRunID: "e2e-1", TaskID: "task-e2e", TaskRole: RoleAgent}
	if _, _, err := c.Enqueue(ctx, RoleAgent, want); err != nil {
		t.Fatalf("Enqueue err = %v", err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for handler")
	}

	mu.Lock()
	got := received
	mu.Unlock()
	if got.AgentRunID != want.AgentRunID || got.TaskRole != want.TaskRole {
		t.Fatalf("received payload = %+v, want %+v", got, want)
	}
}

// 静默 asynq 内部日志，避免污染测试输出。
type discardLogger struct{}

func (discardLogger) Debug(_ ...interface{}) {}
func (discardLogger) Info(_ ...interface{})  {}
func (discardLogger) Warn(_ ...interface{})  {}
func (discardLogger) Error(_ ...interface{}) {}
func (discardLogger) Fatal(_ ...interface{}) {}

// 每个 run 入队都不重试、且没有 30 分钟的任务时限：asynq 未设时限时缺省 30 分钟就取消
// 处理函数，曾让运行恢复器重投的 run、代理捕获的任务跑满 30 分钟即被终止（只有首次下发
// 设了时限）。run 的墙钟上限只由处理函数按 runner.agent_run_timeout_seconds 执行。
func TestClient_Enqueue_RunHasNoRetryAndNoQueueDeadline(t *testing.T) {
	c, mr := newTestClient(t)
	id, q, err := c.Enqueue(context.Background(), RoleAgent, Payload{AgentRunID: "run-x", TaskID: "task-x"})
	if err != nil {
		t.Fatal(err)
	}
	insp := asynq.NewInspector(asynq.RedisClientOpt{Addr: mr.Addr()})
	t.Cleanup(func() { _ = insp.Close() })
	info, err := insp.GetTaskInfo(q, id)
	if err != nil {
		t.Fatal(err)
	}
	if info.MaxRetry != 0 {
		t.Errorf("run 不应重试，MaxRetry=%d", info.MaxRetry)
	}
	if info.Timeout < 24*time.Hour {
		t.Errorf("队列层不应给 run 设短时限（asynq 缺省 30 分钟），得 %v", info.Timeout)
	}
}

// RunQueued 区分「队列层还会执行」与「再也不会被执行」：运行恢复器据此回收孤儿 pending run——
// 入队后 Redis 数据丢失、或处理中进程被硬杀后任务被归档（不重试），run 行会永远停在 pending。
func TestClient_RunQueued(t *testing.T) {
	c, mr := newTestClient(t)
	if _, _, err := c.Enqueue(context.Background(), RoleAgent, Payload{AgentRunID: "run-q", TaskID: "task-q"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Enqueue(context.Background(), RoleAgent, Payload{AgentRunID: "run-archived", TaskID: "task-q"}); err != nil {
		t.Fatal(err)
	}
	insp := asynq.NewInspector(asynq.RedisClientOpt{Addr: mr.Addr()})
	t.Cleanup(func() { _ = insp.Close() })
	if err := insp.ArchiveTask(RoleAgent.Queue(), "run-archived"); err != nil {
		t.Fatal(err)
	}

	cases := map[string]bool{"run-q": true, "run-archived": false, "run-missing": false}
	for id, want := range cases {
		got, err := c.RunQueued(id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if got != want {
			t.Errorf("RunQueued(%s) = %v，应为 %v", id, got, want)
		}
	}

	mr.Close()
	if _, err := c.RunQueued("run-q"); err == nil {
		t.Error("Redis 不可达时应返回错误，不得当作「不在队列」——否则运行恢复器会误收正常排队的 run")
	}
}
