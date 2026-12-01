package worker

import (
	"context"
	"testing"
	"time"

	"github.com/hibiken/asynq"
)

// 经验沉淀入独立队列，按任务幂等：同一任务的沉淀还在队列里时再投递不报错、也不重复入队。
func TestClient_EnqueueDistill_IdempotentPerTask(t *testing.T) {
	c, mr := newTestClient(t)
	ctx := context.Background()

	if err := c.EnqueueDistill(ctx, "task-1", time.Minute); err != nil {
		t.Fatalf("first enqueue err = %v", err)
	}
	if err := c.EnqueueDistill(ctx, "task-1", time.Minute); err != nil {
		t.Fatalf("重复投递同一任务的沉淀应视为已在队列: %v", err)
	}
	insp := asynq.NewInspector(asynq.RedisClientOpt{Addr: mr.Addr()})
	defer func() { _ = insp.Close() }()
	info, err := insp.GetTaskInfo(QueueDistill, distillTaskID("task-1"))
	if err != nil {
		t.Fatalf("沉淀任务应在 %s 队列: %v", QueueDistill, err)
	}
	if info.Type != TaskTypeDistill || info.MaxRetry != distillMaxRetry {
		t.Fatalf("type=%s maxRetry=%d", info.Type, info.MaxRetry)
	}
	if err := c.EnqueueDistill(ctx, "", time.Minute); err == nil {
		t.Fatal("空任务 ID 应报错")
	}
}

// 沉淀任务由 HandleDistill 注册的处理函数消费，拿到任务 ID。
func TestMux_DistillRoutesTaskID(t *testing.T) {
	mux := NewMux()
	got := make(chan string, 1)
	mux.HandleDistill(func(_ context.Context, taskID string) error {
		got <- taskID
		return nil
	})
	task := asynq.NewTask(TaskTypeDistill, []byte(`{"task_id":"task-9"}`))
	if err := mux.AsynqMux().ProcessTask(context.Background(), task); err != nil {
		t.Fatalf("ProcessTask err = %v", err)
	}
	if id := <-got; id != "task-9" {
		t.Fatalf("taskID = %q", id)
	}
}

// 重试耗尽归档的沉淀仍占着这个任务的 ID：任务续接后再次收敛时，投递若把 ID 冲突当成
// 「已在队列」，返回成功却没有任何处理器会消费它——这次收敛的经验就此丢失。归档的旧条目
// 让位给新投递。
func TestClient_EnqueueDistill_ReplacesArchived(t *testing.T) {
	c, mr := newTestClient(t)
	ctx := context.Background()
	if err := c.EnqueueDistill(ctx, "task-2", time.Minute); err != nil {
		t.Fatal(err)
	}
	insp := asynq.NewInspector(asynq.RedisClientOpt{Addr: mr.Addr()})
	defer func() { _ = insp.Close() }()
	if err := insp.ArchiveTask(QueueDistill, distillTaskID("task-2")); err != nil {
		t.Fatalf("归档: %v", err)
	}

	if err := c.EnqueueDistill(ctx, "task-2", time.Minute); err != nil {
		t.Fatal(err)
	}
	info, err := insp.GetTaskInfo(QueueDistill, distillTaskID("task-2"))
	if err != nil {
		t.Fatal(err)
	}
	if info.State != asynq.TaskStatePending {
		t.Fatalf("再次投递后应在排队，得 %v", info.State)
	}
}
