//go:build integration

package dispatch

import (
	"encoding/json"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/worker"
)

// 暂停与继续是人的操作，时间线上各有一条回执。「任务已继续」不看重投与否：暂停后运行还没观察到
// 暂停标记就点了继续（原地继续、不重投）的那一次同样落回执——否则时间线上最后一条停着
// 「任务已暂停」，而任务其实已经在跑（实测）。没暂停的任务再点继续什么都不落。
func TestPauseResumeWriteTimelineReceipts(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	mr := miniredis.RunT(t)
	enq := worker.NewClient(asynq.RedisClientOpt{Addr: mr.Addr()})
	t.Cleanup(func() { _ = enq.Close() })
	tasks := task.NewStore(pool)
	runs := agentrun.NewStore(pool)
	conversations := conversation.NewStore(pool)
	svc := &Service{Tasks: tasks, AgentRuns: runs, Conversations: conversations, Enq: enq,
		Publisher: convstream.NewPublisher(redis.NewClient(&redis.Options{Addr: mr.Addr()}))}

	tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "核对订单导出"})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := conversations.CreateConversation(ctx, "核对订单导出", tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	firstRun, err := runs.Create(ctx, agentrun.NewParams{TaskID: tk.ID})
	if err != nil {
		t.Fatal(err)
	}
	receipts := func() []string {
		t.Helper()
		msgs, err := conversations.ListMessages(ctx, conv.ID, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(msgs))
		for _, m := range msgs {
			if m.Metadata != nil && string(m.Metadata) != "" {
				var meta struct {
					Kind   string `json:"kind"`
					Status string `json:"status"`
				}
				if err := json.Unmarshal(m.Metadata, &meta); err != nil {
					t.Fatal(err)
				}
				if meta.Kind == "task_status" {
					out = append(out, meta.Status+":"+m.Content)
				}
			}
		}
		return out
	}

	// 运行还活着时暂停、继续：不重投，回执照落
	if err := svc.PauseTask(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.ResumeTask(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	if got := receipts(); len(got) != 2 || got[0] != "paused:任务已暂停（进度保留）" || got[1] != "resumed:任务已继续" {
		t.Fatalf("原地继续也要有「任务已继续」回执，得 %v", got)
	}
	latest, err := runs.LatestByTask(ctx, tk.ID)
	if err != nil || latest.ID != firstRun {
		t.Fatalf("运行还活着时继续不重投，得 %+v, %v", latest, err)
	}
	// 没暂停的任务再点继续：什么都不落
	if err := svc.ResumeTask(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	if got := receipts(); len(got) != 2 {
		t.Fatalf("未暂停时的继续不落回执，得 %v", got)
	}

	// 运行已经停下（暂停传导之后）时继续：重投一轮，回执照落
	if err := runs.SetAborted(ctx, firstRun); err != nil {
		t.Fatal(err)
	}
	if err := svc.PauseTask(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.ResumeTask(ctx, tk.ID); err != nil {
		t.Fatal(err)
	}
	if got := receipts(); len(got) != 4 || got[3] != "resumed:任务已继续" {
		t.Fatalf("重投的继续同样落回执，得 %v", got)
	}
	latest, err = runs.LatestByTask(ctx, tk.ID)
	if err != nil || latest.ID == firstRun || latest.Status != agentrun.StatusPending {
		t.Fatalf("运行已停下时应重投一轮，得 %+v, %v", latest, err)
	}
}
