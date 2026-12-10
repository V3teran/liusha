//go:build integration

package dbtest

import (
	"context"
	"testing"
)

const migration0288 uint = 288

// 迁移 0288：人停止任务的审计动作 task.abort 改称 task.stop（与控制接口的 stop、结束原因 stopped
// 同名），存量记录同迁移改写；别的动作不动。
func TestMigration0288_AuditTaskStop(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0288)
	seed := func(action string) int64 {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO audit_log (actor, action, target_kind, target_id)
			VALUES ('user:admin', $1, 'task', 't') RETURNING id`, action).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	stop := seed("task.abort")
	pause := seed("task.pause")

	MigrateTo(t, pool, migration0288)

	for id, want := range map[int64]string{stop: "task.stop", pause: "task.pause"} {
		var action string
		if err := pool.QueryRow(ctx, `SELECT action FROM audit_log WHERE id = $1`, id).Scan(&action); err != nil {
			t.Fatal(err)
		}
		if action != want {
			t.Errorf("记录 %d：动作 = %q，期望 %q", id, action, want)
		}
	}
}
