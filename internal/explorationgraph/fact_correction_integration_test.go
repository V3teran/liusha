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

// 库版：更正批注经规划修订落在事实观察上、读得回来，线索随之关闭；列约束只容完整的批注落在
// 事实观察上——假设、动作上写不进去，缺更正者、理由或时刻的也写不进去。
func TestFactCorrectionPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过集成测试")
	}
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)

	rootID, factID, byID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	open := StateOpen
	_, err := store.CreateNode(ctx, Node{ID: rootID, TaskID: taskID, Kind: core.KindObjective, State: &open, SourceType: SourceUser,
		Content: []byte(`{"description":"根"}`), CreatedAt: time.Now()})
	require.NoError(t, err)
	stale := Node{ID: factID, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
		Content: []byte(`{"category":"access","statement":"admin 可以登录"}`), CreatedAt: time.Now().Add(-time.Minute),
		Lead: &LeadSpec{Next: "登录后台", Question: "有哪些模块", Potential: "一条主张"}}
	_, err = store.CreateNode(ctx, stale)
	require.NoError(t, err)
	_, err = store.CreateNode(ctx, Node{ID: byID, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
		Content: []byte(`{"category":"access","statement":"admin 已被禁用"}`), CreatedAt: time.Now()})
	require.NoError(t, err)

	basis, err := store.GoalBasis(ctx, taskID)
	require.NoError(t, err)
	report, err := store.RevisePlan(ctx, taskID, PlanRevision{
		Basis:       basis,
		Corrections: []FactCorrectionDraft{{FactID: factID, ByObservationID: byID, Reason: "账户已被禁用"}},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{factID}, report.CorrectedFacts)
	assert.Empty(t, report.Rejected)

	got, err := store.GetNode(ctx, factID)
	require.NoError(t, err)
	require.NotNil(t, got.FactCorrected)
	assert.Equal(t, FactCorrection{ByObservationID: byID, Reason: "账户已被禁用", At: got.FactCorrected.At}, *got.FactCorrected)
	assert.Equal(t, "admin 已被禁用", statementOf(mustGet(t, store, byID)), "更正者原样留在图上")

	open2, err := store.OpenLeads(ctx, taskID)
	require.NoError(t, err)
	assert.Empty(t, open2, "被更正事实上的线索不再待深挖")
	closed, err := store.ClosedLeads(ctx, taskID)
	require.NoError(t, err)
	require.Len(t, closed, 1)
	assert.Equal(t, ClosurePremiseRefuted, closed[0].Closure.Kind)

	// 约束：批注只落在事实观察上，且必须是带更正者、理由、时刻的对象。
	pending := VerificationPending
	for name, node := range map[string]Node{
		"假设观察": {ID: uuid.NewString(), TaskID: taskID, Kind: core.KindObservation, VerificationStatus: &pending,
			SourceType: SourceExecutor, Content: []byte(`{"category":"hypothesis","statement":"主张"}`), CreatedAt: time.Now(),
			FactCorrected: &FactCorrection{ByObservationID: byID, Reason: "x", At: time.Now()}},
		"动作": {ID: uuid.NewString(), TaskID: taskID, Kind: core.KindAction, State: &open, SourceType: SourcePlanner,
			Content: []byte(`{"instruction":"做"}`), CreatedAt: time.Now(),
			FactCorrected: &FactCorrection{ByObservationID: byID, Reason: "x", At: time.Now()}},
	} {
		_, err := store.CreateNode(ctx, node)
		require.Error(t, err, "%s 上写不进更正批注", name)
	}
	plainID := uuid.NewString()
	_, err = store.CreateNode(ctx, Node{ID: plainID, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
		Content: []byte(`{"category":"entity","statement":"一条事实"}`), CreatedAt: time.Now()})
	require.NoError(t, err)
	for name, value := range map[string]any{
		"缺理由":  map[string]any{"by_observation": byID, "at": time.Now()},
		"缺更正者": map[string]any{"reason": "x", "at": time.Now()},
		"不是对象": "不对",
	} {
		err := store.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{
			{TaskID: taskID, NodeID: plainID, Metadata: map[string]interface{}{metaFactCorrected: value}},
		}})
		require.Error(t, err, "%s的批注写不进去", name)
	}
	plain, err := store.GetNode(ctx, plainID)
	require.NoError(t, err)
	assert.Nil(t, plain.FactCorrected, "被拒的批注一点都没落")
}

func mustGet(t *testing.T, store *Store, id string) Node {
	t.Helper()
	n, err := store.GetNode(context.Background(), id)
	require.NoError(t, err)
	return *n
}
