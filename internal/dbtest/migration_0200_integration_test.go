//go:build integration

package dbtest

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0200 uint = 200

// 迁移 0200：复现配方断言键 body_absent → body_not_contains（两键语义相同，改名后读路径不再
// 需要别名）。探索节点 content、验证原语与 finding.repro 三处都改写。
func TestMigration0200_AssertBodyNotContains(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0200)
	assignment := SeedAssignment(t, pool)
	var taskID string
	if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, brief) VALUES ($1, 'x') RETURNING id`, assignment).Scan(&taskID); err != nil {
		t.Fatal(err)
	}

	seed := func(table, col string, content string) {
		t.Helper()
		var q string
		switch table {
		case "exploration_node":
			q = `INSERT INTO exploration_node (id, task_id, kind, content, version) VALUES (gen_random_uuid(), $1, 'observation', $2::jsonb, 1)`
		case "exploration_verification":
			q = `INSERT INTO exploration_verification (id, task_id, node_id, outcome, primitives, created_at)
				VALUES (gen_random_uuid(), $1, gen_random_uuid(), 'refuted', $2::jsonb, now())`
		}
		if _, err := pool.Exec(ctx, q, taskID, content); err != nil {
			t.Fatalf("seed %s: %v", table, err)
		}
	}

	old := `{"assert":{"body_absent":"错误页"},"steps":"x"}`
	seed("exploration_node", "content", old)
	seed("exploration_verification", "primitives", old)
	// 没有旧键的行不动。
	seed("exploration_node", "content", `{"assert":{"status":"200"}}`)

	MigrateTo(t, pool, migration0200)

	for _, tc := range []struct{ table, col string }{
		{"exploration_node", "content"}, {"exploration_verification", "primitives"},
	} {
		q := "SELECT " + tc.col + "::text FROM " + tc.table + " WHERE " + tc.col + "::text LIKE '%body_not_contains%' LIMIT 1"
		var raw json.RawMessage
		if err := pool.QueryRow(ctx, q).Scan(&raw); err != nil {
			t.Fatalf("读 %s: %v", tc.table, err)
		}
		var body struct {
			Assert map[string]string `json:"assert"`
		}
		require.NoError(t, json.Unmarshal(raw, &body))
		assert.Equal(t, "错误页", body.Assert["body_not_contains"], tc.table+" 的断言键应改写")
		_, has := body.Assert["body_absent"]
		assert.False(t, has, tc.table+" 的旧键不应保留")
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM exploration_node WHERE content::text LIKE '%body_absent%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("旧键应全部改写，剩 %d 行", n)
	}
}
