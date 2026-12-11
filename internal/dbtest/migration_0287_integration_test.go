//go:build integration

package dbtest

import (
	"context"
	"testing"
)

const migration0287 uint = 287

// 迁移 0287：超时结束的任务，结束说明里的机器码（0.20 的「context_cancelled」、此前的「任务运行
// 超时（context_cancelled）」）改写成人话；别的结束原因与已经是人话的说明不动。
func TestMigration0287_TaskTimeoutNote(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0287)
	assignment := SeedAssignment(t, pool)
	seed := func(status, ending, note string) string {
		var id string
		if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal, status, ending, ending_note)
			VALUES ($1, 'g', $2, $3, $4) RETURNING id`, assignment, status, ending, note).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const human = "运行时长达到上限（配置项 runner.agent_run_timeout_seconds）"
	code := seed("aborted", "timeout", "context_cancelled")
	older := seed("aborted", "timeout", "任务运行超时（context_cancelled）")
	stopped := seed("aborted", "stopped", "用户手动停止")
	failed := seed("aborted", "failed", "context_cancelled")

	MigrateTo(t, pool, migration0287)

	for id, want := range map[string]string{code: human, older: human, stopped: "用户手动停止", failed: "context_cancelled"} {
		var note string
		if err := pool.QueryRow(ctx, `SELECT ending_note FROM task WHERE id = $1`, id).Scan(&note); err != nil {
			t.Fatal(err)
		}
		if note != want {
			t.Errorf("任务 %s：结束说明 = %q，期望 %q", id, note, want)
		}
	}
}
