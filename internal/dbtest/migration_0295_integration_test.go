//go:build integration

package dbtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0295 uint = 295

// 迁移 0295：假设的两类高频查询有专用部分索引（批量认领与交还遗留）。
func TestMigration0295_HypothesisPartialIndexes(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0295)
	MigrateTo(t, pool, migration0295)

	rows, err := pool.Query(ctx, `SELECT indexname FROM pg_indexes
		WHERE tablename='exploration_node' AND indexname IN
		('idx_expl_node_hyp_pending', 'idx_expl_node_hyp_verifying')`)
	require.NoError(t, err)
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		got[name] = true
	}
	require.NoError(t, rows.Err())
	assert.True(t, got["idx_expl_node_hyp_pending"], "批量认领的部分索引")
	assert.True(t, got["idx_expl_node_hyp_verifying"], "交还遗留的部分索引")
}
