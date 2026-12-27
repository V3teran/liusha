//go:build integration

package dbtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0300 uint = 300

// 迁移 0300：模型池顺位按角色合上空档——先后不变，从 1 起连续。
func TestMigration0300_PoolTierCompaction(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0300)

	seedProvider := func(code string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO llm_provider
			(code, type, base_url, default_model, supports_vision, context_window, display_name, auth_scheme)
			VALUES ($1, 'openai_chat_completions', 'https://svc.example.com', 'm1', false, 131072, $1, 'bearer')`, code)
		require.NoError(t, err, "seed %s", code)
	}
	// executor: 1,3,7；planner: 2,5——各自合上空档后是 1,2,3 与 1,2。
	seedProvider("a")
	seedProvider("b")
	seedProvider("c")
	seedProvider("d")
	seedProvider("e")
	seedTier := func(role, code string, tier int) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO llm_pool_member (role, provider_code, tier)
			VALUES ($1, $2, $3)`, role, code, tier)
		require.NoError(t, err)
	}
	seedTier("executor", "a", 1)
	seedTier("executor", "b", 3)
	seedTier("executor", "c", 7)
	seedTier("planner", "d", 2)
	seedTier("planner", "e", 5)

	MigrateTo(t, pool, migration0300)

	read := func(role string) []int {
		t.Helper()
		rows, err := pool.Query(ctx,
			`SELECT tier FROM llm_pool_member WHERE role=$1 ORDER BY tier`, role)
		require.NoError(t, err)
		defer rows.Close()
		var out []int
		for rows.Next() {
			var n int
			require.NoError(t, rows.Scan(&n))
			out = append(out, n)
		}
		require.NoError(t, rows.Err())
		return out
	}
	assert.Equal(t, []int{1, 2, 3}, read("executor"), "顺位合上空档、从 1 起连续")
	assert.Equal(t, []int{1, 2}, read("planner"), "角色之间各自编号")
}
