//go:build integration

package runner

import (
	"context"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/coordinator"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/sandbox"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/worker"
)

// recordingQueue 记下投递的 run。
type recordingQueue struct {
	mu   sync.Mutex
	runs []string
}

func (q *recordingQueue) Enqueue(_ context.Context, _ worker.TaskRole, p worker.Payload) (string, string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.runs = append(q.runs, p.AgentRunID)
	return "", "", nil
}

func (q *recordingQueue) enqueued() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.runs...)
}

// 收敛之后依据作废（目标被改写、又有了待执行动作）：任务保持进行中，收尾当场交接下一轮，
// 不等运行恢复器巡检；暂停中的任务不交接，等用户继续。
func TestStaleConvergence_HandsOverNextRun(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	tasks := task.NewStore(pool)
	runs := agentrun.NewStore(pool)
	queue := &recordingQueue{}
	h := &Handler{AgentRuns: runs, Tasks: tasks, Sandboxes: fixedSandbox(&recordingSandbox{}), Creds: &reclaimRecorder{}, RunQueue: queue, Logger: zerolog.Nop()}
	// 收敛依据的是改写之前的目标版本：落 completed 时依据作废
	graph := explorationgraph.NewStore(pool)
	h.runLoop = func(ctx context.Context, _ zerolog.Logger, tk task.Task, _ string, _ int64, _, _ string, _ sandbox.Client, _ sandbox.Inventory) (coordinator.Ruling, error) {
		basis, err := graph.GoalBasis(ctx, tk.ID)
		if err != nil {
			return coordinator.Ruling{}, err
		}
		basis.Version++
		return coordinator.Ruling{RulingKind: coordinator.RulingConverged, GoalBasis: basis}, nil
	}
	startedRun := func(t *testing.T) (task.Task, string) {
		t.Helper()
		tk, err := tasks.Create(ctx, task.NewParams{AssignmentID: dbtest.SeedAssignment(t, pool), Sandbox: "main", Goal: "扫描 http://a.test"})
		require.NoError(t, err)
		runID, err := runs.Create(ctx, agentrun.NewParams{TaskID: tk.ID})
		require.NoError(t, err)
		require.NoError(t, runs.SetRunning(ctx, runID, "runner-test"))
		return tk, runID
	}

	tk, runID := startedRun(t)
	require.NoError(t, h.executeTask(ctx, worker.Payload{AgentRunID: runID, TaskID: tk.ID}, tk, 1, zerolog.Nop()))

	row, err := tasks.GetByID(ctx, tk.ID)
	require.NoError(t, err)
	assert.Equal(t, task.StatusActive, row.Status, "收敛作废，任务保持进行中")
	next, err := runs.LiveByTask(ctx, tk.ID)
	require.NoError(t, err)
	require.NotNil(t, next, "当场交接了下一轮")
	assert.NotEqual(t, runID, next.ID)
	assert.Equal(t, []string{next.ID}, queue.enqueued(), "下一轮已投递")

	// 暂停中的任务：不交接，等用户继续
	tk, runID = startedRun(t)
	_, err = pool.Exec(ctx, `UPDATE task SET paused = true WHERE id = $1`, tk.ID)
	require.NoError(t, err)
	require.NoError(t, h.executeTask(ctx, worker.Payload{AgentRunID: runID, TaskID: tk.ID}, tk, 1, zerolog.Nop()))
	live, err := runs.LiveByTask(ctx, tk.ID)
	require.NoError(t, err)
	assert.Nil(t, live, "暂停中的任务不交接")
	assert.Len(t, queue.enqueued(), 1)
}
