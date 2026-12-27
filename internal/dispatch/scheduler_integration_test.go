//go:build integration

package dispatch

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/cronschedule"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/worker"
)

// newTestScheduler 起一次性 Postgres（dbtest）+ miniredis（asynq enqueue），
// 组一份贴近生产装配的 Scheduler；返回 pool 供测试直接改 next_run_at 模拟"已到点"。
func newTestScheduler(t *testing.T) (*Scheduler, *pgxpool.Pool) {
	t.Helper()
	pool := dbtest.NewPgPool(t)
	mr := miniredis.RunT(t)
	enq := worker.NewClient(asynq.RedisClientOpt{Addr: mr.Addr()})
	t.Cleanup(func() { _ = enq.Close() })

	assignments := assignment.NewStore(pool)
	tasks := task.NewStore(pool)
	agentRuns := agentrun.NewStore(pool)
	conversations := conversation.NewStore(pool)
	r := &Scheduler{
		Schedules:     cronschedule.NewStore(pool),
		Assignments:   assignments,
		Tasks:         tasks,
		AgentRuns:     agentRuns,
		Enq:           enq,
		Conversations: conversations,
		// Dispatcher 与 Scheduler 共用同一 conversation store：brief 条目展开时
		// expandItem 要把任务链到会话（生产装配同源，见 api 组件）。
		Dispatcher: &Service{
			Assignments:   assignments,
			Tasks:         tasks,
			AgentRuns:     agentRuns,
			Conversations: conversations,
			Enq:           enq,
			Publisher:     convstream.NewPublisher(redis.NewClient(&redis.Options{Addr: mr.Addr()})),
			// 沙盒池只给出名字：建任务时从中挑一台钉上（这里只有一台，任务都落在它上面）
			Sandboxes: []string{"main"},
		},
		Logger: zerolog.Nop(),
	}
	return r, pool
}

// forceDue 把模板的 next_run_at 回拨到过去，模拟"已到点"（不等真实 cron 周期）。
func forceDue(t *testing.T, pool *pgxpool.Pool, scheduleID string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(),
		"UPDATE cron_schedule SET next_run_at=$1 WHERE id=$2", time.Now().Add(-time.Minute), scheduleID); err != nil {
		t.Fatalf("回拨 next_run_at: %v", err)
	}
}

// TestFireDue_BriefItem_ExpandsTaskAndAgent 验证定时下发核心场景：brief 条目的定时模板到点 →
// 克隆 assignment → 展开 task + agent run + enqueue，且 next_run_at 推进到未来。
func TestFireDue_BriefItem_ExpandsTaskAndAgent(t *testing.T) {
	r, pool := newTestScheduler(t)
	ctx := t.Context()

	items := []cronschedule.Item{{Brief: "夜间复扫 http://target.com"}}
	sched, err := r.Schedules.Create(ctx, cronschedule.NewParams{
		CronExpr: "* * * * *", Items: items, Title: "nightly", Constraints: "只在工作时间操作",
	})
	if err != nil {
		t.Fatalf("create schedule: %v", err)
	}
	forceDue(t, pool, sched.ID)

	r.fireDue(ctx)

	got, err := r.Schedules.GetByID(ctx, sched.ID)
	if err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if got.LastRunAt == nil {
		t.Fatal("触发后 last_run_at 应已回写")
	}
	if got.NextRunAt == nil || !got.NextRunAt.After(time.Now()) {
		t.Fatalf("触发后 next_run_at 应推进到未来，got %v", got.NextRunAt)
	}

	tasks, err := r.Tasks.ListFiltered(ctx, task.ListFilter{Limit: 10})
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	var found *task.Summary
	for i := range tasks {
		if tasks[i].Goal == items[0].Brief {
			found = &tasks[i]
		}
	}
	if found == nil {
		t.Fatalf("应展开出目标=%q 的 task，got %+v", items[0].Brief, tasks)
	}
	if found.AssignmentID == "" {
		t.Fatal("展开的 task 应挂到克隆出的 assignment 上")
	}
	asg, err := r.Assignments.GetByID(ctx, found.AssignmentID)
	if err != nil {
		t.Fatalf("get cloned assignment: %v", err)
	}
	if asg.ScheduleID == nil || *asg.ScheduleID != sched.ID {
		t.Fatalf("克隆的 assignment 应回指模板 id，got %+v", asg.ScheduleID)
	}
	// 定时模板的条目是用户编写的目标描述：克隆批次的来源是人工下发（direct），
	// 与任务表、对话列表、漏洞筛选读到的是同一个真实值。
	if asg.Source != assignment.SourceDirect {
		t.Fatalf("定时克隆的 assignment 来源应为 direct，got %q", asg.Source)
	}
	if found.Source != string(assignment.SourceDirect) {
		t.Fatalf("任务列表应直接读出 direct 来源，got %q", found.Source)
	}
	// 模板的批次约束随触发复制进新批次：这一批的任务从第一次推理起就带着它
	if asg.Constraints != "只在工作时间操作" {
		t.Fatalf("克隆的 assignment 应带上模板的批次约束，got %q", asg.Constraints)
	}

	runs, err := r.AgentRuns.ListByTask(ctx, found.ID, 10)
	if err != nil {
		t.Fatalf("list executor runs: %v", err)
	}
	if len(runs) != 1 {
		t.Fatalf("应建出 1 条 run，got %+v", runs)
	}

}

// TestFireDue_DisabledSchedule_NotFired 验证：停用的模板即使到点也不触发。
func TestFireDue_DisabledSchedule_NotFired(t *testing.T) {
	r, pool := newTestScheduler(t)
	ctx := t.Context()

	items := []cronschedule.Item{{Brief: "should not fire"}}
	sched, err := r.Schedules.Create(ctx, cronschedule.NewParams{
		CronExpr: "* * * * *", Items: items, Title: "disabled",
	})
	if err != nil {
		t.Fatalf("create schedule: %v", err)
	}
	if _, err := r.Schedules.SetEnabled(ctx, sched.ID, false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	forceDue(t, pool, sched.ID)

	r.fireDue(ctx)

	tasks, err := r.Tasks.ListFiltered(ctx, task.ListFilter{Limit: 10})
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	for _, tk := range tasks {
		if tk.Goal == items[0].Brief {
			t.Fatalf("停用的模板不应展开出 task: %+v", tk)
		}
	}
}

// 先认领、再展开：MarkFired 的乐观锁是多副本防重复触发的唯一判据，排在克隆批次之后等于
// 没有——两个副本都已建好批次、入了队，只是只有一个改得动 next_run_at。另一个副本先改写
// 了 next_run_at（这里直接模拟），本副本不得再克隆出任何东西。
func TestFireOne_ClaimsBeforeExpanding(t *testing.T) {
	r, pool := newTestScheduler(t)
	ctx := t.Context()
	sched, err := r.Schedules.Create(ctx, cronschedule.NewParams{
		CronExpr: "* * * * *", Items: []cronschedule.Item{{Brief: "夜间复扫 http://dup.test"}}, Title: "dup",
	})
	if err != nil {
		t.Fatal(err)
	}
	forceDue(t, pool, sched.ID)
	due, err := r.Schedules.ListDue(ctx, time.Now())
	if err != nil || len(due) != 1 {
		t.Fatalf("应有 1 个到点模板: %v %d", err, len(due))
	}
	// 另一副本抢先触发：next_run_at 已被改写
	forceDue(t, pool, sched.ID)

	if err := r.fireOne(ctx, due[0]); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM assignment WHERE schedule_id = $1`, sched.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("没认领到的触发不应克隆批次，得 %d 个", n)
	}
}

// 读出到点模板之后被停用：认领以「仍启用」为前置，停用之后不再触发。
func TestFireOne_DisabledAfterListingNotFired(t *testing.T) {
	r, pool := newTestScheduler(t)
	ctx := t.Context()
	sched, err := r.Schedules.Create(ctx, cronschedule.NewParams{
		CronExpr: "* * * * *", Items: []cronschedule.Item{{Brief: "夜间复扫 http://off.test"}}, Title: "off",
	})
	if err != nil {
		t.Fatal(err)
	}
	forceDue(t, pool, sched.ID)
	due, err := r.Schedules.ListDue(ctx, time.Now())
	if err != nil || len(due) != 1 {
		t.Fatalf("应有 1 个到点模板: %v %d", err, len(due))
	}
	if _, err := pool.Exec(ctx, `UPDATE cron_schedule SET enabled = false WHERE id = $1`, sched.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.fireOne(ctx, due[0]); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM assignment WHERE schedule_id = $1`, sched.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("停用之后不应触发，得 %d 个批次", n)
	}
}

// 定时展开的任务与立即下发同一口径落「任务已下发」边界：时间线的任务边界、推理轮数的统计
// 都按它取（缺了它，轮数统计退回到整个对话）。
func TestFireDue_WritesDispatchedBoundary(t *testing.T) {
	r, pool := newTestScheduler(t)
	ctx := t.Context()
	sched, err := r.Schedules.Create(ctx, cronschedule.NewParams{
		CronExpr: "* * * * *", Items: []cronschedule.Item{{Brief: "夜间复扫 http://edge.test"}}, Title: "edge",
	})
	if err != nil {
		t.Fatal(err)
	}
	forceDue(t, pool, sched.ID)
	r.fireDue(ctx)

	var n int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM message m
		JOIN conversation c ON c.id = m.conversation_id
		JOIN task t ON t.id = c.task_id
		JOIN assignment a ON a.id = t.assignment_id
		WHERE a.schedule_id = $1 AND m.metadata->>'status' = $2`, sched.ID, conversation.TaskStatusDispatched).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("定时展开的任务应落 1 个下发边界，得 %d", n)
	}
}

// TestRun_FiresDueOnShutdown 验证停机兜尾：ctx 取消前再扫一轮到点模板——关停瞬间刚好到点、
// 没赶上 30 秒轮询的模板不因关停错过（与流量攒批超时补偿的关停扫尾同一语义）。
func TestRun_FiresDueOnShutdown(t *testing.T) {
	r, pool := newTestScheduler(t)
	items := []cronschedule.Item{{Brief: "关停前的最后一班"}}
	sched, err := r.Schedules.Create(t.Context(), cronschedule.NewParams{
		CronExpr: "* * * * *", Items: items, Title: "shutdown",
	})
	if err != nil {
		t.Fatalf("create schedule: %v", err)
	}
	forceDue(t, pool, sched.ID)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	cancel() // 不等 30 秒轮询：只有停机兜尾会处理到点模板
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("取消后 Run 未退出")
	}

	got, err := r.Schedules.GetByID(t.Context(), sched.ID)
	if err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if got.LastRunAt == nil {
		t.Fatal("停机兜尾应触发到点模板（last_run_at 已回写）")
	}
}
