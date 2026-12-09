//go:build integration

package dbtest

import (
	"context"
	"testing"
)

const migration0286 uint = 286

// 迁移 0286：时间线上任务结束的节点改记任务的结束原因，不再记认知循环的停止原因。完成节点按原
// 停止原因分规划收敛与动作预算用尽；终止节点按各写者的正文与说明分人停止、中断次数达上限与运行
// 超时；停止原因一律去掉。同一批节点上的推理步数（steps）改称轮数（rounds），其余字段不动。
func TestMigration0286_TaskStatusEnding(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0286)
	var conv string
	if err := pool.QueryRow(ctx, `INSERT INTO conversation (title) VALUES ('c') RETURNING id`).Scan(&conv); err != nil {
		t.Fatal(err)
	}
	seed := func(content, meta string) int64 {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO message (conversation_id, role, kind, content, metadata)
			VALUES ($1, 'assistant', 'event', $2, $3::jsonb) RETURNING seq`, conv, content, meta).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	converged := seed("任务完成", `{"kind":"task_status","status":"completed","steps":5,"findings":2,"stop_reason":"task_converged"}`)
	budget := seed("任务完成", `{"kind":"task_status","status":"completed","stop_reason":"action_budget_reached"}`)
	stopped := seed("任务已停止", `{"kind":"task_status","status":"aborted"}`)
	retries := seed("任务已终止", `{"kind":"task_status","status":"aborted","reason":"runner 连续中断 4 次，已停止自动恢复"}`)
	timeout := seed("任务已终止", `{"kind":"task_status","status":"aborted","steps":3,"stop_reason":"context_cancelled"}`)
	failed := seed("任务执行失败", `{"kind":"task_status","status":"failed","reason":"boom"}`)

	MigrateTo(t, pool, migration0286)

	for id, want := range map[int64][2]string{
		converged: {"converged", "false"}, budget: {"budget", "false"}, stopped: {"stopped", "false"},
		retries: {"retries", "false"}, timeout: {"timeout", "false"}, failed: {"", "false"},
	} {
		var ending, hasStop string
		if err := pool.QueryRow(ctx, `SELECT coalesce(metadata->>'ending',''), (metadata ? 'stop_reason')::text
			FROM message WHERE seq = $1`, id).Scan(&ending, &hasStop); err != nil {
			t.Fatal(err)
		}
		if [2]string{ending, hasStop} != want {
			t.Errorf("节点 %d：结束原因 = %q、仍带停止原因 = %s，期望 %v", id, ending, hasStop, want)
		}
	}
	// 步数改称轮数：带的节点换名字，没带的不添
	for id, want := range map[int64]int{converged: 5, timeout: 3, stopped: 0, failed: 0} {
		var rounds int
		var hasSteps bool
		if err := pool.QueryRow(ctx, `SELECT coalesce((metadata->>'rounds')::int, 0), metadata ? 'steps'
			FROM message WHERE seq = $1`, id).Scan(&rounds, &hasSteps); err != nil {
			t.Fatal(err)
		}
		if rounds != want || hasSteps {
			t.Errorf("节点 %d：轮数 = %d、仍带步数字段 = %t，期望 %d、false", id, rounds, hasSteps, want)
		}
	}
	var findings int
	if err := pool.QueryRow(ctx, `SELECT (metadata->>'findings')::int FROM message WHERE seq = $1`, converged).Scan(&findings); err != nil || findings != 2 {
		t.Errorf("其余字段应保留：findings = %d（%v）", findings, err)
	}
}
