//go:build integration

package dbtest

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMigration0308_TaskEndings(t *testing.T) {
	const version = 308
	ctx := t.Context()
	pool := NewPgPoolBefore(t, version)
	_, err := pool.Exec(ctx, `INSERT INTO task (assignment_id, sandbox, goal, status, ending, ending_note, ended_at)
		VALUES ($1, 'main', '进行中', 'active', '', '', NULL),
		       ($1, 'main', '旧任务', 'completed', 'converged', '原说明（监察者不同意收尾：旧文案）', now())`, SeedAssignment(t, pool))
	require.NoError(t, err)
	for _, step := range []string{"升级", "回退再升级"} {
		t.Run(step, func(t *testing.T) {
			MigrateTo(t, pool, version)
			var count int
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM task_ending`).Scan(&count))
			require.Equal(t, 1, count)
			var exact bool
			require.NoError(t, pool.QueryRow(ctx, `SELECT e.status=t.status AND e.ending=t.ending AND e.ended_at=t.ended_at
				AND e.ending_note=t.ending_note AND e.outstanding IS NULL AND e.disputed IS NULL AND e.wrap_up_objection IS NULL
				FROM task_ending e JOIN task t ON t.id=e.task_id`).Scan(&exact))
			require.True(t, exact)
			MigrateTo(t, pool, version-1)
		})
	}
}
