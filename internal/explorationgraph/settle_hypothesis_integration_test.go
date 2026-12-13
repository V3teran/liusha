//go:build integration

package explorationgraph

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/core"
)

func seedHypothesis(t *testing.T, store *Store, taskID string) string {
	t.Helper()
	pending := VerificationPending
	id := uuid.NewString()
	_, err := store.CreateNode(context.Background(), Node{
		ID: id, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
		Content: []byte(`{"category":"hypothesis","statement":"s"}`), VerificationStatus: &pending,
	})
	require.NoError(t, err)
	return id
}

func settlement(taskID, hypID string, status VerificationStatus, result *Node) HypothesisSettlement {
	return HypothesisSettlement{
		Verification: Verification{ID: uuid.NewString(), TaskID: taskID, NodeID: hypID, Repro: []byte(`{}`),
			Outcome: status, Evidence: []byte(`{}`), CreatedAt: time.Now()},
		Mark:            map[string]interface{}{metaVerification: string(status)},
		Result:          result,
		ResultUniqueKey: "claim_fingerprint",
	}
}

func keyedResult(taskID, key string) *Node {
	meta, _ := json.Marshal(map[string]string{"claim_fingerprint": key})
	return &Node{ID: uuid.NewString(), TaskID: taskID, Kind: core.KindResult, SourceType: SourceEvaluator,
		Content: []byte(`{"statement":"s"}`), Metadata: meta, CreatedAt: time.Now(), UpdatedAt: time.Now()}
}

// 审计、结果节点与溯源边、假设标记一同落定；假设已落定之后，另一轮的结论整体作废（不留审计、
// 不建结果）。
func TestSettleHypothesis_AtomicAndGuardedByPending(t *testing.T) {
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	hyp := seedHypothesis(t, store, taskID)

	require.NoError(t, store.SettleHypothesis(ctx, settlement(taskID, hyp, VerificationConfirmed, keyedResult(taskID, "k1"))))

	err := store.SettleHypothesis(ctx, settlement(taskID, hyp, VerificationRefuted, keyedResult(taskID, "k2")))
	require.ErrorIs(t, err, ErrHypothesisSettled)

	node, err := store.GetNode(ctx, hyp)
	require.NoError(t, err)
	require.NotNil(t, node.VerificationStatus)
	assert.Equal(t, VerificationConfirmed, *node.VerificationStatus)
	results, err := store.ListResults(ctx, taskID)
	require.NoError(t, err)
	assert.Len(t, results, 1, "作废的一轮不得建结果")
	vers, err := store.ListVerificationsByTask(ctx, taskID, 10)
	require.NoError(t, err)
	assert.Len(t, vers, 1, "作废的一轮不得留审计")
	_, err = store.ConfirmingVerification(ctx, results[0].ID)
	assert.NoError(t, err, "结果追溯得到坐实它的验证")
}

// 两条假设并行坐实同一主张（同一唯一键）：只有一轮建出结果，另一轮得到既有结果的 ID。
func TestSettleHypothesis_ConcurrentSameKeyYieldsOneResult(t *testing.T) {
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)

	const n = 6
	hyps := make([]string, n)
	for i := range hyps {
		hyps[i] = seedHypothesis(t, store, taskID)
	}
	var wg sync.WaitGroup
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = store.SettleHypothesis(ctx, settlement(taskID, hyps[i], VerificationConfirmed, keyedResult(taskID, "same")))
		}(i)
	}
	close(start)
	wg.Wait()

	results, err := store.ListResults(ctx, taskID)
	require.NoError(t, err)
	require.Len(t, results, 1)
	won := 0
	for _, err := range errs {
		var exists *ResultExistsError
		switch {
		case err == nil:
			won++
		case errors.As(err, &exists):
			assert.Equal(t, results[0].ID, exists.ID)
		default:
			t.Fatalf("意外错误: %v", err)
		}
	}
	assert.Equal(t, 1, won)
}

// 持有前提下的写入：动作仍由本 run 认领时落定；被收回并由别的 run 重新认领后整体落空。
func TestCreateNodeWhileHeld_GuardedByClaim(t *testing.T) {
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	actionID := uuid.NewString()
	open := StateOpen
	_, err := store.CreateNode(ctx, Node{ID: actionID, TaskID: taskID, Kind: core.KindAction, State: &open,
		SourceType: SourcePlanner, Content: []byte(`{"instruction":"i"}`)})
	require.NoError(t, err)
	ok, err := store.ClaimAction(ctx, taskID, actionID, "run-a")
	require.NoError(t, err)
	require.True(t, ok)

	obs := func() (Node, []Edge) {
		id := uuid.NewString()
		return Node{ID: id, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
				Content: []byte(`{"category":"note","statement":"s"}`)},
			[]Edge{{TaskID: taskID, SrcID: actionID, Rel: RelGenerates, DstID: id}}
	}
	n, e := obs()
	require.NoError(t, store.CreateNodeWhileHeld(ctx, n, e, actionID, "run-a"))

	_, err = store.ReleaseAction(ctx, taskID, actionID, "run-a")
	require.NoError(t, err)
	_, err = store.ClaimAction(ctx, taskID, actionID, "run-b")
	require.NoError(t, err)
	n, e = obs()
	require.ErrorIs(t, store.CreateNodeWhileHeld(ctx, n, e, actionID, "run-a"), ErrActionNotHeld)
	_, err = store.GetNode(ctx, n.ID)
	assert.Error(t, err, "落空的写入不得留下节点")
}

// 验证键随结论落在假设上：按键查得到已落定的那条（在途的同键假设不算），结果沿 generates 边找得到，
// 最近一次同结论的审计取得到——评估者跨 run 沿用既有结论靠的就是这三样。
func TestSettleHypothesis_ClaimHashLookup(t *testing.T) {
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)

	settledHyp := seedHypothesis(t, store, taskID)
	st := settlement(taskID, settledHyp, VerificationConfirmed, keyedResult(taskID, "k-hash"))
	st.Mark[metaClaimHash] = "h1"
	require.NoError(t, store.SettleHypothesis(ctx, st))

	found, err := store.FindSettledByClaimHash(ctx, taskID, "h1")
	require.NoError(t, err)
	require.NotNil(t, found)
	assert.Equal(t, settledHyp, found.ID)
	assert.Equal(t, "h1", found.ClaimHash)

	none, err := store.FindSettledByClaimHash(ctx, taskID, "h-other")
	require.NoError(t, err)
	assert.Nil(t, none)

	result, err := store.GeneratedResultOf(ctx, taskID, settledHyp)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, st.Result.ID, result.ID)

	v, ok, err := store.LatestVerificationOf(ctx, taskID, settledHyp, VerificationConfirmed)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, st.Verification.ID, v.ID)
	_, ok, err = store.LatestVerificationOf(ctx, taskID, settledHyp, VerificationRefuted)
	require.NoError(t, err)
	assert.False(t, ok)
}
