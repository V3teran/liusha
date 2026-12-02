//go:build integration

package dbtest

import (
	"context"
	"strings"
	"testing"
)

const migration0273 uint = 273

// 迁移 0273：结果的分析水位退役。结果节点上的 analyzed 键清掉，其余元数据（来源、指纹）
// 原样保留；列注释不再列它。
func TestMigration0273_RetireResultAnalysis(t *testing.T) {
	ctx := context.Background()
	pool := NewPgPoolBefore(t, migration0273)
	const task = "33333333-3333-4444-8333-333333333373"
	SeedTask(t, pool, task)
	const (
		analyzedID = "33333333-0000-4000-8000-000000000071"
		plainID    = "33333333-0000-4000-8000-000000000072"
	)
	for id, metadata := range map[string]string{
		analyzedID: `{"source_type":"evaluator","analyzed":true,"claim_fingerprint":"class|target|point"}`,
		plainID:    `{"source_type":"evaluator","analyzed":false}`,
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO exploration_node (id, task_id, kind, content, metadata) VALUES ($1, $2, 'result', '{}', $3)`,
			id, task, metadata); err != nil {
			t.Fatal(err)
		}
	}

	MigrateTo(t, pool, migration0273)

	for id, want := range map[string]string{
		analyzedID: `{"source_type":"evaluator","claim_fingerprint":"class|target|point"}`,
		plainID:    `{"source_type":"evaluator"}`,
	} {
		var same bool
		if err := pool.QueryRow(ctx, `SELECT metadata = $2::jsonb FROM exploration_node WHERE id = $1`, id, want).Scan(&same); err != nil {
			t.Fatal(err)
		}
		if !same {
			t.Fatalf("节点 %s 的元数据应为 %s（只去掉 analyzed）", id, want)
		}
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM exploration_node WHERE metadata ? 'analyzed'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("analyzed 键应全部清掉，还剩 %d 个", left)
	}

	var comment string
	if err := pool.QueryRow(ctx, `SELECT col_description('public.exploration_node'::regclass,
		(SELECT attnum FROM pg_attribute WHERE attrelid = 'public.exploration_node'::regclass AND attname = 'metadata'))`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(comment, "analyzed") {
		t.Fatalf("列注释不应再列分析水位：%s", comment)
	}
}
