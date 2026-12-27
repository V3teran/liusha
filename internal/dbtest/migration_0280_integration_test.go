//go:build integration

package dbtest

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0280 uint = 280

// 迁移 0280：预览列改名成完整输出列；带省略标记的，标称省略的字节数记进 output_truncated_bytes，
// 不冒充完整；干净的输出 0。
func TestMigration0280_OutputPreviewBecomesFullOutput(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0280)
	SeedAssignment(t, pool)
	taskID := uuid.NewString()
	SeedTask(t, pool, taskID)
	var runID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO agent_run (task_id, status)
		VALUES ($1, 'completed') RETURNING id`, taskID).Scan(&runID))

	seed := func(output string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO tool_invocation
			(agent_run_id, tool_name, args, output_preview, task_id)
			VALUES ($3, 'command_run', '{}', $1, $2)`, output, taskID, runID)
		require.NoError(t, err)
	}
	seed("完整的一小段输出")
	seed(`{"title":"通告","body":"前段……（中间省略 50000 字节）……后段"}`)

	MigrateTo(t, pool, migration0280)

	var clean string
	var cleanTruncated int64
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT output, output_truncated_bytes FROM tool_invocation WHERE output LIKE '完整的%'`).
		Scan(&clean, &cleanTruncated))
	assert.Equal(t, "完整的一小段输出", clean)
	assert.Zero(t, cleanTruncated)

	var truncated int64
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT output_truncated_bytes FROM tool_invocation WHERE output LIKE '%中间省略%'`).Scan(&truncated))
	assert.EqualValues(t, 50000, truncated, "标称省略的字节数如实入账")
}
