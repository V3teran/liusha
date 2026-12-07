//go:build integration

package dbtest

import (
	"context"
	"testing"
)

const migration0275 uint = 275

// 迁移 0275 可回退、可再升级：回退拿掉约束与审批的表、列与触发器，节点状态的约束回到没有
// 「待批准」的写法；再升级照常建回来。
func TestMigration0275_DownAndUpAgain(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPool(t)
	tables := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables
			WHERE schemaname = 'public' AND tablename IN ('approval', 'approval_rule', 'standing_constraint')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := tables(); got != 3 {
		t.Fatalf("升级后应有三张表，得 %d", got)
	}

	MigrateTo(t, pool, migration0275-1)
	if got := tables(); got != 0 {
		t.Fatalf("回退后三张表都应拿掉，还剩 %d", got)
	}

	MigrateUp(t, pool)
	if got := tables(); got != 3 {
		t.Fatalf("再升级应建回三张表，得 %d", got)
	}
}
