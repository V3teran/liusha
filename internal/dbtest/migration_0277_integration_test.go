//go:build integration

package dbtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0277 uint = 277

// 迁移 0277：LLM 调用类别新增 canceled——存量里因取消落成 error 的（错误正文以 context canceled
// 收尾）一并改正；非取消的 error 不动。
func TestMigration0277_CanceledKindReplacesFalseFailures(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0277)
	assignment := SeedAssignment(t, pool)
	var taskID string
	if err := pool.QueryRow(ctx, `INSERT INTO task (assignment_id, goal) VALUES ($1, 'x') RETURNING id`, assignment).Scan(&taskID); err != nil {
		t.Fatal(err)
	}

	seed := func(kind, message string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO llm_invocation
			(task_id, provider, model, role, error_kind, error_message)
			VALUES ($1, 'p', 'm', 'planner', $2, $3)`,
			taskID, kind, message)
		require.NoError(t, err)
	}
	seed("error", "LLM 调用失败: context canceled")
	seed("error", "LLM 调用失败: 连接被拒绝")
	seed("rate_limited", "上游限流")
	seed("", "")

	MigrateTo(t, pool, migration0277)

	count := func(kind string) int {
		var n int
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT count(*) FROM llm_invocation WHERE error_kind = $1`, kind).Scan(&n))
		return n
	}
	assert.Equal(t, 1, count("canceled"), "取消的改判为 canceled")
	assert.Equal(t, 1, count("error"), "真故障仍是 error")
	assert.Equal(t, 1, count("rate_limited"))
	assert.Equal(t, 1, count(""), "成功的不动")

	// 新约束接受 canceled。
	_, err := pool.Exec(ctx, `INSERT INTO llm_invocation
		(task_id, provider, model, role, error_kind, error_message)
		VALUES ($1, 'p', 'm', 'planner', 'canceled', 'context canceled')`, taskID)
	require.NoError(t, err)
}
