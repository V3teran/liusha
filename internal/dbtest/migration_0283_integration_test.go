//go:build integration

package dbtest

import (
	"context"
	"testing"
)

const (
	migration0283 uint = 283
	migration0284 uint = 284
)

// 迁移 0283：每个结束的任务都有结束原因。存量按时间线上的停止原因与原来的终止原因推断：完成的
// 任务时间线上记过动作预算用尽的是 budget，其余完成的是 converged；终止的按原因文字推断，推断
// 不出的算 failed。进行中的为空；库约束保证状态与结束原因一致。
func TestMigration0283_TaskEnding(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0283)
	assignment := SeedAssignment(t, pool)
	seed := func(status, reason string) string {
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal, status, abort_reason) VALUES ($1, 'g', $2, $3) RETURNING id`,
			assignment, status, reason).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	active := seed("active", "")
	converged := seed("completed", "")
	budget := seed("completed", "")
	stopped := seed("aborted", "用户手动停止")
	timeout := seed("aborted", "任务运行超时（context_cancelled）")
	retries := seed("aborted", "runner 连续中断 4 次，已停止自动恢复")
	failed := seed("aborted", "执行失败: boom")
	if _, err := pool.Exec(ctx, `
		WITH c AS (INSERT INTO conversation (title, task_id) VALUES ('c', $1) RETURNING id)
		INSERT INTO message (conversation_id, role, kind, metadata)
		SELECT c.id, 'assistant', 'event', '{"kind":"task_status","status":"completed","stop_reason":"action_budget_reached"}' FROM c`, budget); err != nil {
		t.Fatal(err)
	}

	MigrateTo(t, pool, migration0283)

	for id, want := range map[string]string{active: "", converged: "converged", budget: "budget", stopped: "stopped",
		timeout: "timeout", retries: "retries", failed: "failed"} {
		var ending, note string
		if err := pool.QueryRow(ctx, `SELECT ending, ending_note FROM task WHERE id = $1`, id).Scan(&ending, &note); err != nil {
			t.Fatal(err)
		}
		if ending != want {
			t.Errorf("任务 %s 的结束原因 = %q，期望 %q", id, ending, want)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE task SET status = 'completed' WHERE id = $1`, active); err == nil {
		t.Error("结束却没有结束原因应被库约束拒绝")
	}
	if _, err := pool.Exec(ctx, `UPDATE task SET status = 'completed', ending = 'stopped' WHERE id = $1`, active); err == nil {
		t.Error("completed 配 stopped 应被库约束拒绝")
	}
}

// 迁移 0284：规划者关闭过的方向补上关闭批注（类别按终态读回，理由取 state_reason）；任务结束时
// 被系统改写的方向（终态而没有理由）回到 open——那不是谁交代过的结论。
func TestMigration0284_DirectionClosure(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0284)
	assignment := SeedAssignment(t, pool)
	var taskID string
	if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal, status, ending) VALUES ($1, 'g', 'completed', 'converged') RETURNING id`,
		assignment).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	seed := func(state, reason string) string {
		var id string
		meta := `{"source_type":"planner"}`
		if reason != "" {
			meta = `{"source_type":"planner","state_reason":"` + reason + `"}`
		}
		if err := pool.QueryRow(ctx, `INSERT INTO exploration_node (id, task_id, kind, state, metadata, content)
			VALUES (gen_random_uuid(), $1, 'objective', $2, $3::jsonb, '{"description":"d"}') RETURNING id`,
			taskID, state, meta).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	reached := seed("completed", "已坐实")
	exhausted := seed("exhausted", "做完了")
	abandoned := seed("aborted", "超出目标")
	rewritten := seed("exhausted", "")
	open := seed("open", "")

	MigrateTo(t, pool, migration0284)

	read := func(id string) (state, kind, reason string) {
		if err := pool.QueryRow(ctx, `SELECT state, coalesce(metadata->'direction_closed'->>'kind',''),
			coalesce(metadata->'direction_closed'->>'reason','') FROM exploration_node WHERE id = $1`, id).Scan(&state, &kind, &reason); err != nil {
			t.Fatal(err)
		}
		return
	}
	for id, want := range map[string][3]string{
		reached:   {"completed", "reached", "已坐实"},
		exhausted: {"exhausted", "exhausted", "做完了"},
		abandoned: {"aborted", "abandoned", "超出目标"},
		rewritten: {"open", "", ""},
		open:      {"open", "", ""},
	} {
		state, kind, reason := read(id)
		if [3]string{state, kind, reason} != want {
			t.Errorf("方向 %s = %v，期望 %v", id, [3]string{state, kind, reason}, want)
		}
	}
}
