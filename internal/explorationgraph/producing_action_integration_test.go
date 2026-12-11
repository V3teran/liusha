//go:build integration

package explorationgraph

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/core"
)

// 库版：从观察找到产出它的动作，完整编号与编号前缀都认；别的任务的节点、不存在的前缀读不到。
func TestProducingActionPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID, otherTask := uuid.NewString(), uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	dbtest.SeedTask(t, pool, otherTask)

	open := StateOpen
	actionID, factID := uuid.NewString(), uuid.NewString()
	_, err := store.CreateNode(ctx, Node{ID: actionID, TaskID: taskID, Kind: core.KindAction, State: &open,
		SourceType: SourcePlanner, Content: []byte(`{"instruction":"读一页资料"}`), CreatedAt: time.Now()})
	require.NoError(t, err)
	fact := Node{ID: factID, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
		Content: []byte(`{"category":"entity","statement":"一页资料"}`), CreatedAt: time.Now()}
	require.NoError(t, store.CreateNodeWithEdges(ctx, fact, []Edge{{TaskID: taskID, SrcID: actionID, Rel: RelGenerates, DstID: factID}}))

	for _, ref := range []string{factID, factID[:MinNodeRefLen], actionID[:13]} {
		got, err := store.ProducingAction(ctx, taskID, ref)
		require.NoError(t, err, ref)
		require.NotNil(t, got, ref)
		assert.Equal(t, actionID, got.ID, ref)
	}
	for _, ref := range []string{factID, factID[:MinNodeRefLen]} {
		_, err := store.ProducingAction(ctx, otherTask, ref)
		assert.ErrorIs(t, err, ErrNodeNotInTask, "别的任务读不到："+ref)
	}
	_, err = store.ProducingAction(ctx, taskID, uuid.NewString())
	assert.ErrorIs(t, err, ErrNodeNotInTask, "不存在的完整编号")

	// NodeByRef：本任务里唯一的前缀解析得出节点；不是节点编号的代号（实测里模型填过 L1、审批规则的
	// 编号 H33）、太短的前缀、别的任务的前缀解析不了，也不拿它去查库——数据库对这样的编号报
	// 「不是合法的编号」，每次还记一条错误日志。
	foreign := "eeeeeeee-0000-4000-8000-000000000006"
	_, err = store.CreateNode(ctx, Node{ID: foreign, TaskID: otherTask, Kind: core.KindAction, State: &open,
		SourceType: SourcePlanner, Content: []byte(`{"instruction":"另一个任务的动作"}`), CreatedAt: time.Now()})
	require.NoError(t, err)
	got, err := store.NodeByRef(ctx, taskID, " "+factID[:MinNodeRefLen+3]+" ")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, factID, got.ID)
	for _, ref := range []string{"L1", "H33", factID[:MinNodeRefLen-1], "eeeeeeee", ""} {
		_, err := store.NodeByRef(ctx, taskID, ref)
		assert.ErrorIs(t, err, ErrNodeNotInTask, ref)
	}
}
