//go:build integration

package agentrun

import (
	"errors"
	"testing"
	"time"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/task"
)

// setup 启动一次性 Postgres，建一个代理捕获 task 作为外键归属，返回 (Store, taskID)。
func setup(t *testing.T) (*Store, string) {
	t.Helper()
	pool := dbtest.NewPgPool(t)
	ts := task.NewStore(pool)
	tk, err := ts.Create(t.Context(), task.NewParams{
		Sandbox:      "main",
		AssignmentID: dbtest.SeedAssignment(t, pool),
		Goal:         "test agent run",
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	return NewStore(pool), tk.ID
}

// TestStore_CreateThenComplete 验证：pending → running → completed 完整生命周期。
func TestStore_CreateThenComplete(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)

	id, err := s.Create(ctx, NewParams{TaskID: taskID})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := s.GetByID(ctx, id)
	if err != nil {
		t.Fatalf("get pending: %v", err)
	}
	if got.Status != StatusPending {
		t.Fatalf("初始 status 应为 pending, got %s", got.Status)
	}
	if got.TaskID != taskID {
		t.Fatalf("TaskID 应回填, got %q want %q", got.TaskID, taskID)
	}
	if got.Process != "" {
		t.Fatalf("还没被领取的 run 没有执行者, got %q", got.Process)
	}

	if err := s.SetRunning(ctx, id, "runner-test"); err != nil {
		t.Fatalf("set running: %v", err)
	}
	// 领取时记下执行者（进程的日志标识）：多副本部署里从任务找到它的日志
	if live, err := s.LiveByTask(ctx, taskID); err != nil || live == nil || live.Process != "runner-test" {
		t.Fatalf("领取后应记下执行者: %+v err=%v", live, err)
	}
	if err := s.SetCompleted(ctx, id); err != nil {
		t.Fatalf("set done: %v", err)
	}

	got, err = s.GetByID(ctx, id)
	if err != nil {
		t.Fatalf("get done: %v", err)
	}
	if got.Status != StatusCompleted {
		t.Fatalf("最终 status 应为 completed, got %s", got.Status)
	}
}

// TestStore_SetError 验证：error 终态可达（运行恢复器按它计重投次数）。
func TestStore_SetError(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)
	id, err := s.Create(ctx, NewParams{TaskID: taskID})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunning(ctx, id, "runner-test"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetError(ctx, id); err != nil {
		t.Fatalf("set error: %v", err)
	}
	got, _ := s.GetByID(ctx, id)
	if got.Status != StatusError {
		t.Fatalf("status=%s, want error", got.Status)
	}
}

// TestStore_SetAborted 验证：aborted 终态可达。
func TestStore_SetAborted(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)
	id, err := s.Create(ctx, NewParams{TaskID: taskID})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetAborted(ctx, id); err != nil {
		t.Fatalf("set aborted: %v", err)
	}
	got, _ := s.GetByID(ctx, id)
	if got.Status != StatusAborted {
		t.Fatalf("status=%s, want aborted", got.Status)
	}
}

// TestStore_TerminalIsSticky 验证：done/error/aborted 终态后再 SetRunning 应该报错。
func TestStore_TerminalIsSticky(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)
	id, err := s.Create(ctx, NewParams{TaskID: taskID})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCompleted(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunning(ctx, id, "runner-test"); err == nil {
		t.Fatalf("终态后 SetRunning 应失败")
	}
}

// TestStore_ListByTask 验证：ListByTask 取回 task 下所有 agent run。
// 同任务可有任意多个 run，但同时至多一个存活（部分唯一索引）——顺序创建、
// 每个先落终态再建下一个。
func TestStore_ListByTask(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)

	for i := 0; i < 3; i++ {
		id, err := s.Create(ctx, NewParams{TaskID: taskID})
		if err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
		if err := s.SetAborted(ctx, id); err != nil {
			t.Fatalf("seed %d abort: %v", i, err)
		}
	}

	runs, err := s.ListByTask(ctx, taskID, 100)
	if err != nil {
		t.Fatalf("list by task: %v", err)
	}
	if len(runs) != 3 {
		t.Fatalf("应读回 3 行，得到 %d", len(runs))
	}
	for _, r := range runs {
		if r.TaskID != taskID {
			t.Fatalf("run.TaskID=%q, want %q", r.TaskID, taskID)
		}
	}
}

// TestCreate_OneLiveRunPerTask 验证不变式（部分唯一索引 agent_run_one_live_
// per_task）：同任务同时至多一个 pending/running run。agent run 有四个并发
// 生产者（下发展开/会话续接/暂停后继续/运行恢复器重投），「先查后建」的纪律
// 挡不住跨进程竞态——双存活 run 即双认知循环并发（双倍 LLM 账单 + 探索图
// 双写），违例写入由数据库直接拒绝、以哨兵 ErrLiveRunExists 上抛。
func TestCreate_OneLiveRunPerTask(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)

	runID, err := s.Create(ctx, NewParams{TaskID: taskID})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	// pending 存活期间：第二个存活 run 被拒。
	if _, err := s.Create(ctx, NewParams{TaskID: taskID}); !errors.Is(err, ErrLiveRunExists) {
		t.Fatalf("pending 期间再建应返回 ErrLiveRunExists: %v", err)
	}

	// 推进到 running：仍是存活态，同样被拒。
	if err := s.SetRunning(ctx, runID, "runner-test"); err != nil {
		t.Fatalf("set running: %v", err)
	}
	if _, err := s.Create(ctx, NewParams{TaskID: taskID}); !errors.Is(err, ErrLiveRunExists) {
		t.Fatalf("running 期间再建应返回 ErrLiveRunExists: %v", err)
	}

	// 终止后槽位释放：可再建（暂停继续/恢复重投依赖此语义）。
	if err := s.SetAborted(ctx, runID); err != nil {
		t.Fatalf("set aborted: %v", err)
	}
	if _, err := s.Create(ctx, NewParams{TaskID: taskID}); err != nil {
		t.Fatalf("终态后应可再建: %v", err)
	}
}

// 存活心跳从开跑起算（排队可能排了很久，建行时刻不代表存活），续约只认 running：与 run 收尾
// 并发时不把已经结束的 run 写成刚活过。
func TestStore_Heartbeat(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPool(t)
	ts := task.NewStore(pool)
	tk, err := ts.Create(ctx, task.NewParams{Sandbox: "main", AssignmentID: dbtest.SeedAssignment(t, pool), Goal: "test agent run"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	s := NewStore(pool)
	id, err := s.Create(ctx, NewParams{TaskID: tk.ID})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	lastBeat := func() time.Time {
		t.Helper()
		var at time.Time
		if err := pool.QueryRow(ctx, `SELECT heartbeat_at FROM agent_run WHERE id = $1`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	age := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE agent_run SET heartbeat_at = now() - interval '1 hour' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}

	age() // 排了一小时才被领取
	if err := s.SetRunning(ctx, id, "runner-test"); err != nil {
		t.Fatal(err)
	}
	if time.Since(lastBeat()) > time.Minute {
		t.Fatal("开跑时应把心跳重置为当下")
	}

	age()
	if err := s.Heartbeat(ctx, id); err != nil {
		t.Fatal(err)
	}
	if time.Since(lastBeat()) > time.Minute {
		t.Fatal("续约应把心跳写到当下")
	}

	if err := s.SetCompleted(ctx, id); err != nil {
		t.Fatal(err)
	}
	age()
	if err := s.Heartbeat(ctx, id); err != nil {
		t.Fatal(err)
	}
	if time.Since(lastBeat()) < 30*time.Minute {
		t.Fatal("已结束的 run 不应被续约写成刚活过")
	}
}

// 回收以「心跳仍过期」为前置：运行恢复器扫描到过期心跳之后、回收之前，run 若刚续约
// （长操作结束、新调用开始），回收必须落空——否则一个活着的 run 会被判停摆、任务被重投，
// 新旧两轮同时在一个任务上跑。
func TestStore_ReclaimStale(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)
	id, err := s.Create(ctx, NewParams{TaskID: taskID})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetRunning(ctx, id, "runner-test"); err != nil {
		t.Fatal(err)
	}

	// 心跳新鲜（扫描之后刚续约）：不回收
	ok, err := s.ReclaimStale(ctx, id, StatusError, time.Minute)
	if err != nil || ok {
		t.Fatalf("心跳新鲜的 run 不应被回收，得 ok=%v err=%v", ok, err)
	}
	if got, _ := s.GetByID(ctx, id); got.Status != StatusRunning {
		t.Fatalf("应仍为 running，得 %s", got.Status)
	}

	// 心跳过期：回收
	if _, err := s.pool.Exec(ctx, `UPDATE agent_run SET heartbeat_at = now() - interval '10 minutes' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	ok, err = s.ReclaimStale(ctx, id, StatusError, time.Minute)
	if err != nil || !ok {
		t.Fatalf("心跳过期的 run 应被回收，得 ok=%v err=%v", ok, err)
	}
	if got, _ := s.GetByID(ctx, id); got.Status != StatusError {
		t.Fatalf("应落 error，得 %s", got.Status)
	}

	// 已落定的 run：不再回收
	ok, err = s.ReclaimStale(ctx, id, StatusAborted, time.Minute)
	if err != nil || ok {
		t.Fatalf("已落定的 run 不应再被回收，得 ok=%v err=%v", ok, err)
	}
}

// AbortPending 只认 pending（与 handler 领取互斥）：pending → aborted 返回 true；已被领取
// （running）或已是终态的不动、返回 false。每个任务至多一个存活 run，两个 run 分属两个任务。
func TestStore_AbortPending(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)
	pool := s.pool
	tk2 := task.NewStore(pool)
	otherTaskRow, err := tk2.Create(ctx, task.NewParams{Sandbox: "main", AssignmentID: dbtest.SeedAssignment(t, pool), Goal: "另一个任务"})
	if err != nil {
		t.Fatalf("create task2: %v", err)
	}

	pending, err := s.Create(ctx, NewParams{TaskID: taskID})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	running, err := s.Create(ctx, NewParams{TaskID: otherTaskRow.ID})
	if err != nil {
		t.Fatalf("create 2: %v", err)
	}
	if err := s.SetRunning(ctx, running, "runner-test"); err != nil {
		t.Fatalf("set running: %v", err)
	}

	// pending 被回收为 aborted。
	moved, err := s.AbortPending(ctx, pending)
	if err != nil {
		t.Fatalf("abort pending: %v", err)
	}
	if !moved {
		t.Fatal("pending 应被置为 aborted")
	}
	if got, _ := s.GetByID(ctx, pending); got.Status != StatusAborted {
		t.Fatalf("状态应落 aborted, got %s", got.Status)
	}

	// 已被领取的运行不受影响（CAS 只认 pending）。
	moved, err = s.AbortPending(ctx, running)
	if err != nil {
		t.Fatalf("abort running: %v", err)
	}
	if moved {
		t.Fatal("running 不应被 AbortPending 动")
	}
	if got, _ := s.GetByID(ctx, running); got.Status != StatusRunning {
		t.Fatalf("running 应保持, got %s", got.Status)
	}

	// 已是终态的不动。
	moved, err = s.AbortPending(ctx, pending)
	if err != nil {
		t.Fatalf("abort aborted: %v", err)
	}
	if moved {
		t.Fatal("已 aborted 的不应再迁移")
	}
}

// LatestByTask 取任务最近一条 run（按 created_at 倒序）；从未跑过的任务返回 ErrNoRun，
// 与查询失败区分开。
func TestStore_LatestByTask(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)

	if _, err := s.LatestByTask(ctx, taskID); !errors.Is(err, ErrNoRun) {
		t.Fatalf("从未跑过应返回 ErrNoRun, got %v", err)
	}

	first, err := s.Create(ctx, NewParams{TaskID: taskID})
	if err != nil {
		t.Fatalf("create 1: %v", err)
	}
	// 每任务至多一个存活 run：第一条落终态后才建第二条。
	if err := s.SetAborted(ctx, first); err != nil {
		t.Fatalf("abort first: %v", err)
	}
	second, err := s.Create(ctx, NewParams{TaskID: taskID})
	if err != nil {
		t.Fatalf("create 2: %v", err)
	}
	// 同毫秒创建时 created_at 可能相同：把第二条往后拨，保证「最近」有明确指向。
	if _, err := s.pool.Exec(ctx, `UPDATE agent_run SET created_at = created_at + INTERVAL '1 second' WHERE id=$1`, second); err != nil {
		t.Fatalf("bump created_at: %v", err)
	}

	latest, err := s.LatestByTask(ctx, taskID)
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	if latest.ID != second || latest.ID == first {
		t.Fatalf("应取最近一条 %s, got %s", second, latest.ID)
	}
}
