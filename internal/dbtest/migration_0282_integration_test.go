//go:build integration

package dbtest

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const migration0282 uint = 282

// 迁移 0282：工具调用的输出按内容只存一份——同样的输出多次交回时，多个调用指向 tool_output
// 里的同一行；不同内容各占一行。调用上的 digest 就是内容的 SHA-256。
func TestMigration0282_ToolOutputDeduplicatedByContent(t *testing.T) {
	ctx := t.Context()
	pool := NewPgPoolBefore(t, migration0282)
	SeedAssignment(t, pool)
	taskID := uuid.NewString()
	SeedTask(t, pool, taskID)
	var runID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO agent_run (task_id, status)
		VALUES ($1, 'completed') RETURNING id`, taskID).Scan(&runID))

	seed := func(output string) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO tool_invocation
			(agent_run_id, tool_name, args, output, task_id)
			VALUES ($3, 'command_run', '{}', $1, $2)`,
			output, taskID, runID)
		require.NoError(t, err)
	}
	seed("同样的输出")
	seed("同样的输出")
	seed("另一份输出")

	MigrateTo(t, pool, migration0282)

	var dedup, total int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM tool_output`).Scan(&dedup))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(DISTINCT output_digest) FROM tool_invocation`).Scan(&total))
	assert.Equal(t, 2, dedup, "两份不同内容各占一行")
	assert.Equal(t, 2, total, "调用的 digest 与内容一致")

	// digest 就是内容的 SHA-256。
	var got string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT encode(digest, 'hex') FROM tool_output WHERE content = '同样的输出'`).Scan(&got))
	sum := sha256.Sum256([]byte("同样的输出"))
	assert.Equal(t, hex.EncodeToString(sum[:]), got)

	// 调用上的 digest 指向正确的行。
	var content string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT DISTINCT o.content FROM tool_invocation i JOIN tool_output o ON o.digest = i.output_digest
		 WHERE o.content = '另一份输出'`).Scan(&content))
	assert.Equal(t, "另一份输出", content)
}
