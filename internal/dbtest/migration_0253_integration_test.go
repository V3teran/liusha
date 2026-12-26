//go:build integration

package dbtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0253 uint = 253

// 迁移 0253：LLM 调用的错误类别收敛为封闭词表——词表之外的取值归入 error，此后加 CHECK 约束。
func TestMigration0253_ErrorKindVocabulary(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0253)
	assignment := SeedAssignment(t, pool)
	var taskID string
	if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal) VALUES ($1, 'x') RETURNING id`, assignment).Scan(&taskID); err != nil {
		t.Fatal(err)
	}

	seed := func(kind string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO llm_invocation
			(task_id, provider, model, role, error_kind)
			VALUES ($1, 'p', 'm', 'planner', $2)`,
			taskID, kind)
		require.NoError(t, err, "seed kind=%q", kind)
	}
	seed("")
	seed("rate_limited")
	seed("weird_kind")

	MigrateTo(t, pool, migration0253)

	var kept, normalized int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM llm_invocation WHERE error_kind = 'rate_limited'`).Scan(&kept))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM llm_invocation WHERE error_kind = 'error'`).Scan(&normalized))
	assert.Equal(t, 1, kept, "词表内的取值不动")
	assert.Equal(t, 1, normalized, "词表外的取值归入 error")

	// 新约束：词表之外写不进去。
	_, err := pool.Exec(ctx, `INSERT INTO llm_invocation
		(task_id, agent_run_id, provider, model, role, in_tokens, out_tokens, cached_tokens, latency_ms,
		 error_kind, error_message, created_at)
		VALUES ($1, NULL, 'p', 'm', 'planner', 0, 0, 0, 0, 'weird', '', now())`, taskID)
	assert.Error(t, err, "词表之外的类别应被 CHECK 拒绝")
}

func nullIfEmpty(s string) string {
	return s
}
