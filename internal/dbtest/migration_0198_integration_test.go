//go:build integration

package dbtest

import (
	"testing"
)

const (
	migration0198 uint = 198
	migration0199 uint = 199
)

// 迁移 0198/0199：下发来源的归一。0198 把自主下发的 self 改为 direct（与对话入口同名）；
// 0199 把定时模板克隆的批次从 proxy 改回 direct（它们是用户写的目标，不是代理捕获）。
func TestMigration0198_SourceSelfBecomesDirect(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0198)
	var asg string
	if err := pool.QueryRow(ctx, `INSERT INTO assignment (source, title) VALUES ('self', 'x') RETURNING id`).Scan(&asg); err != nil {
		t.Fatal(err)
	}

	MigrateTo(t, pool, migration0198)

	var source string
	if err := pool.QueryRow(ctx, `SELECT source FROM assignment WHERE id=$1`, asg).Scan(&source); err != nil {
		t.Fatal(err)
	}
	if source != "direct" {
		t.Fatalf("self 应改为 direct，得 %q", source)
	}

	// 新约束仍允许 proxy（真实捕获来源）。
	if err := pool.QueryRow(ctx, `UPDATE assignment SET source='proxy' WHERE id=$1 RETURNING source`, asg).Scan(&source); err != nil {
		t.Fatalf("新约束应允许 proxy: %v", err)
	}
}

func TestMigration0199_ScheduledCloneBecomesDirect(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0199)
	var schedID string
	if err := pool.QueryRow(ctx, `INSERT INTO cron_schedule (title, payload, cron_expr, enabled)
		VALUES ('模板', '[]', '0 9 * * *', false) RETURNING id::text`).Scan(&schedID); err != nil {
		t.Fatal(err)
	}
	var asg string
	if err := pool.QueryRow(ctx, `INSERT INTO assignment (source, title, schedule_id) VALUES ('proxy', 'x', $1) RETURNING id`, schedID).Scan(&asg); err != nil {
		t.Fatal(err)
	}
	var manual string
	if err := pool.QueryRow(ctx, `INSERT INTO assignment (source, title) VALUES ('proxy', 'y') RETURNING id`).Scan(&manual); err != nil {
		t.Fatal(err)
	}

	MigrateTo(t, pool, migration0199)

	var source string
	if err := pool.QueryRow(ctx, `SELECT source FROM assignment WHERE id=$1`, asg).Scan(&source); err != nil {
		t.Fatal(err)
	}
	if source != "direct" {
		t.Fatalf("定时克隆的批次应是 direct，得 %q", source)
	}
	if err := pool.QueryRow(ctx, `SELECT source FROM assignment WHERE id=$1`, manual).Scan(&source); err != nil {
		t.Fatal(err)
	}
	if source != "proxy" {
		t.Fatalf("非定时的代理捕获仍是 proxy，得 %q", source)
	}
}
