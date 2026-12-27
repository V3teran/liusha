//go:build integration

package explorationgraph

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/core"
)

// 验证审计链在 PostgreSQL 后端的往返：落档、按任务读（时间倒序、限额）、按节点取最近一次
// 结论、补交付追溯坐实结果的那次验证。
func TestVerificationAudit_PostgresRoundTrip(t *testing.T) {
	ctx := t.Context()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)

	hyp := uuid.NewString()
	_, err := store.CreateNode(ctx, Node{ID: hyp, TaskID: taskID, Kind: core.KindObservation,
		SourceType: SourceExecutor, Content: []byte(`{"category":"hypothesis","statement":"主张"}`)})
	require.NoError(t, err)

	// 落两档审计：先证伪、后坐实（坐实的更晚）。
	_, err = store.RecordVerification(ctx, Verification{
		ID: uuid.NewString(), TaskID: taskID, NodeID: hyp,
		Repro: json.RawMessage(`{"kind":"steps"}`), Outcome: VerificationRefuted,
		Evidence: json.RawMessage(`{"note":"对照"}`), DurationMs: 120, CreatedAt: time.Now().Add(-time.Minute),
	})
	require.NoError(t, err)
	confirmedID := uuid.NewString()
	confirmedAt := time.Now()
	_, err = store.RecordVerification(ctx, Verification{
		ID: confirmedID, TaskID: taskID, NodeID: hyp,
		Repro: json.RawMessage(`{"kind":"steps"}`), Outcome: VerificationConfirmed,
		Evidence: json.RawMessage(`{"note":"命中"}`), DurationMs: 340, CreatedAt: confirmedAt,
	})
	require.NoError(t, err)

	// 入参护栏：缺编号、缺归属、缺节点都不落档。
	_, err = store.RecordVerification(ctx, Verification{TaskID: taskID, NodeID: hyp, Outcome: VerificationConfirmed, CreatedAt: time.Now()})
	require.Error(t, err, "缺编号不落档")
	_, err = store.RecordVerification(ctx, Verification{ID: uuid.NewString(), Outcome: VerificationConfirmed, CreatedAt: time.Now()})
	require.Error(t, err, "缺归属不落档")

	// 按任务读：时间倒序（坐实的在前）；限额生效。
	rows, err := store.ListVerificationsByTask(ctx, taskID, 10)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, VerificationConfirmed, rows[0].Outcome)
	assert.Equal(t, confirmedID, rows[0].ID)
	rows, err = store.ListVerificationsByTask(ctx, taskID, 1)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	// 空任务的守卫先于读取。
	_, err = store.ListVerificationsByTask(ctx, "", 0)
	require.Error(t, err)

	// 按节点取最近一次坐实：就是后落的那条；换一个结论取不到。
	v, ok, err := store.LatestVerificationOf(ctx, taskID, hyp, VerificationConfirmed)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, confirmedID, v.ID)
	_, ok, err = store.LatestVerificationOf(ctx, taskID, hyp, VerificationInconclusive)
	require.NoError(t, err)
	assert.False(t, ok, "没有该结论的审计时如实说没有")

	// 补交付追溯：结果 ←generates— 假设，取结果建立之前最近一次坐实验证。
	result := uuid.NewString()
	require.NoError(t, store.CreateNodeWithEdges(ctx, Node{ID: result, TaskID: taskID, Kind: core.KindResult,
		SourceType: SourceExecutor, Content: []byte(`{"statement":"主张坐实"}`), CreatedAt: confirmedAt.Add(time.Second)},
		[]Edge{{TaskID: taskID, SrcID: hyp, Rel: RelGenerates, DstID: result, CreatedAt: confirmedAt.Add(time.Second)}}))
	v, err = store.ConfirmingVerification(ctx, result)
	require.NoError(t, err)
	assert.Equal(t, confirmedID, v.ID)
}

// 元数据合并走池后端的 SQL 路径：浅合并生效，目标不存在报错。
func TestUpdateNodeMetadata_PostgresPath(t *testing.T) {
	ctx := t.Context()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)

	id := uuid.NewString()
	_, err := store.CreateNode(ctx, Node{ID: id, TaskID: taskID, Kind: core.KindAction,
		SourceType: SourcePlanner, Content: []byte(`{"instruction":"x"}`)})
	require.NoError(t, err)
	require.NoError(t, store.UpdateNodeMetadata(ctx, id, []byte(`{"added":"新键"}`)))
	n, err := store.GetNode(ctx, id)
	require.NoError(t, err)
	assert.Contains(t, string(n.Metadata), `"added":"新键"`, "合并的新键在")

	require.Error(t, store.UpdateNodeMetadata(ctx, uuid.NewString(), []byte(`{"k":1}`)), "目标不存在报错")
}

// 根目标的写入护栏：任务没有根目标时改写失败（应恰有一个根目标）。
func TestWriteRootGoal_RequiresExistingRoot(t *testing.T) {
	ctx := t.Context()
	pool := setupTestDB(t)
	defer pool.Close()
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)

	require.Error(t, WriteRootGoal(ctx, pool, taskID, "新目标"), "没有根目标可改写")
}

// 图随任务状态收口：completed 把没结束的动作落 aborted 并记原因，重开把根目标放回 open
// （真实库上跑 Execer 路径）。
func TestSyncWithTask_PostgresPath(t *testing.T) {
	ctx := t.Context()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)

	open := StateOpen
	root := uuid.NewString()
	_, err := store.CreateNode(ctx, Node{ID: root, TaskID: taskID, Kind: core.KindObjective,
		SourceType: SourceUser, State: &open, Content: []byte(`{"description":"任务目标"}`)})
	require.NoError(t, err)
	action := uuid.NewString()
	_, err = store.CreateNode(ctx, Node{ID: action, TaskID: taskID, Kind: core.KindAction,
		SourceType: SourcePlanner, State: &open, Content: []byte(`{"instruction":"没做完的动作"}`)})
	require.NoError(t, err)

	require.NoError(t, SyncWithTask(ctx, pool, []string{taskID}, TaskCompleted))
	root1, err := store.GetNode(ctx, root)
	require.NoError(t, err)
	require.NotNil(t, root1.State)
	assert.Equal(t, core.NodeStateCompleted, *root1.State, "根目标随任务收口")
	done, err := store.GetNode(ctx, action)
	require.NoError(t, err)
	assert.Equal(t, StateAborted, *done.State, "未结束的动作落 aborted")
	require.NotNil(t, done.StateReason)
	assert.Contains(t, *done.StateReason, "任务已完成", "收口原因记进状态原因")

	require.NoError(t, SyncWithTask(ctx, pool, []string{taskID}, TaskActive))
	root2, err := store.GetNode(ctx, root)
	require.NoError(t, err)
	require.NotNil(t, root2.State)
	assert.Equal(t, StateOpen, *root2.State, "重开把根目标放回 open")
	done2, err := store.GetNode(ctx, action)
	require.NoError(t, err)
	assert.Equal(t, StateAborted, *done2.State, "已收口的动作不再动")

	basis, err := store.GoalBasis(ctx, taskID)
	require.NoError(t, err)
	holds, err := ConvergenceHolds(ctx, pool, taskID, basis)
	require.NoError(t, err)
	assert.True(t, holds, "依据未变、没有在途动作时收敛成立")
}
