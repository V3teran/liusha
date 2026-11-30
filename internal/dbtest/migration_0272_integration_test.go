//go:build integration

package dbtest

import (
	"context"
	"testing"
	"time"
)

const migration0272 uint = 272

// 迁移 0272：run 有了只增不减的序号。存量按建行先后回填（与插入顺序无关），之后新建的 run 接着
// 存量往上走；序号由数据库给出，写入方不能自己指定。
func TestMigration0272_AgentRunSeq(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0272)

	assignment := SeedAssignment(t, pool)
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	// 插入顺序故意与建行先后不同：回填按 created_at，不按物理顺序。
	offsets := []time.Duration{2 * time.Minute, 0, time.Minute}
	ids := make([]string, len(offsets))
	for i, off := range offsets {
		var taskID string
		if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal) VALUES ($1, 'test') RETURNING id`, assignment).Scan(&taskID); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO agent_run (task_id, status, created_at) VALUES ($1, 'completed', $2) RETURNING id`,
			taskID, base.Add(off)).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
	}

	MigrateTo(t, pool, migration0272)

	seqOf := func(id string) int64 {
		t.Helper()
		var seq int64
		if err := pool.QueryRow(ctx, `SELECT seq FROM agent_run WHERE id = $1`, id).Scan(&seq); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	// 建行先后：ids[1]（+0）< ids[2]（+1m）< ids[0]（+2m）
	if got := []int64{seqOf(ids[1]), seqOf(ids[2]), seqOf(ids[0])}; got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("存量应按建行先后回填为 1、2、3，得到 %v", got)
	}

	var taskID, fresh string
	if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal) VALUES ($1, 'test') RETURNING id`, assignment).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO agent_run (task_id) VALUES ($1) RETURNING id`, taskID).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	if got := seqOf(fresh); got != 4 {
		t.Fatalf("新建的 run 应接着存量往上走（4），得到 %d", got)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO agent_run (task_id, status, seq) VALUES ($1, 'completed', 100)`, taskID); err == nil {
		t.Fatal("序号由数据库给出，写入方不能自己指定")
	}
}

// 空表迁移：序号从 1 开始。
func TestMigration0272_AgentRunSeqOnEmptyTable(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0272)
	MigrateTo(t, pool, migration0272)

	assignment := SeedAssignment(t, pool)
	var taskID string
	if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal) VALUES ($1, 'test') RETURNING id`, assignment).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	var seq int64
	if err := pool.QueryRow(ctx, `INSERT INTO agent_run (task_id) VALUES ($1) RETURNING seq`, taskID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if seq != 1 {
		t.Fatalf("空表迁移后第一条 run 的序号应为 1，得到 %d", seq)
	}
}
