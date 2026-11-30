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
