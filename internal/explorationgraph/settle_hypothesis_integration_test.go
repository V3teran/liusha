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
		ClaimedBy:       claimingRun,
	}
}

// claimingRun 是这些测试里认领假设的那一轮 run。
const claimingRun = "run-1"

// claimHypothesis 让 claimingRun 认领一条待验证的假设（pending→verifying）：生产路径里评估者总是
// 先认领再落定，落定以「仍由它认领」为前置。
func claimHypothesis(t *testing.T, store *Store, taskID, hypID, run string) {
	t.Helper()
	ok, err := store.ClaimHypothesis(context.Background(), taskID, hypID, run)
	require.NoError(t, err)
	require.True(t, ok, "认领假设 %s", hypID)
}

func keyedResult(taskID, key string) *Node {
	meta, _ := json.Marshal(map[string]string{"claim_fingerprint": key})
	return &Node{ID: uuid.NewString(), TaskID: taskID, Kind: core.KindResult, SourceType: SourceEvaluator,
		Content: []byte(`{"statement":"s"}`), Metadata: meta, CreatedAt: time.Now(), UpdatedAt: time.Now()}
}

// 审计、结果节点与溯源边、假设标记一同落定。落定以「仍验证中、且仍由认领它的 run 持有」为前置：
// 还在待验证的不属于任何一轮、由别的 run 认领的不归本轮、已落定的不能再落——都整体作废（不留审计、
// 不建结果）；没写认领者是编程错误。
func TestSettleHypothesis_AtomicAndGuardedByClaimant(t *testing.T) {
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	hyp := seedHypothesis(t, store, taskID)
	counted := func(what string) {
		t.Helper()
		results, err := store.ListResults(ctx, taskID)
		require.NoError(t, err)
		assert.Empty(t, results, what+"不得建结果")
		vers, err := store.ListVerificationsByTask(ctx, taskID, 10)
		require.NoError(t, err)
		assert.Empty(t, vers, what+"不得留审计")
	}

	require.ErrorIs(t, store.SettleHypothesis(ctx, settlement(taskID, hyp, VerificationConfirmed, keyedResult(taskID, "k0"))),
		ErrHypothesisSettled, "还没被认领的假设：不属于任何一轮")
	counted("落空的第一回")
	claimHypothesis(t, store, taskID, hyp, claimingRun)

	byAnother := settlement(taskID, hyp, VerificationConfirmed, keyedResult(taskID, "k0"))
	byAnother.ClaimedBy = "run-2"
	require.ErrorIs(t, store.SettleHypothesis(ctx, byAnother), ErrHypothesisSettled, "由 run-1 认领：run-2 落不上")
	counted("别的 run 的落定")

	anonymous := settlement(taskID, hyp, VerificationConfirmed, keyedResult(taskID, "k0"))
	anonymous.ClaimedBy = ""
	require.Error(t, store.SettleHypothesis(ctx, anonymous), "没写认领者")
	counted("没写认领者的落定")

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
		claimHypothesis(t, store, taskID, hyps[i], claimingRun)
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
	claimHypothesis(t, store, taskID, settledHyp, claimingRun)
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

// 被回收的旧 run 迟到的结论落空：新 run 开始时假设被交还、由它重新认领之后，旧 run 的落定与
// 交还都以「仍由本 run 认领」为前置——后继 run 正在验证的假设不被盖掉，失败次数也不被别人改写。
func TestSettleHypothesis_StaleRunLosesToSuccessor(t *testing.T) {
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	hyp := seedHypothesis(t, store, taskID)
	claimHypothesis(t, store, taskID, hyp, "run-old")

	released, err := store.ReleaseVerifyingHypotheses(ctx, taskID)
	require.NoError(t, err)
	require.Equal(t, 1, released)
	claimHypothesis(t, store, taskID, hyp, "run-new")

	stale := settlement(taskID, hyp, VerificationRefuted, nil)
	stale.ClaimedBy = "run-old"
	require.ErrorIs(t, store.SettleHypothesis(ctx, stale), ErrHypothesisSettled, "旧 run 迟到的结论落空")
	ok, err := store.ReleaseHypothesisAfterFailure(ctx, taskID, hyp, "run-old", 3)
	require.NoError(t, err)
	assert.False(t, ok, "旧 run 交还不了后继 run 认领的假设")
	node, err := store.GetNode(ctx, hyp)
	require.NoError(t, err)
	require.NotNil(t, node.VerificationStatus)
	assert.Equal(t, VerificationVerifying, *node.VerificationStatus, "后继 run 的验证不受打扰")
	assert.Equal(t, "run-new", node.VerifyClaimedBy)

	fresh := settlement(taskID, hyp, VerificationConfirmed, keyedResult(taskID, "k-new"))
	fresh.ClaimedBy = "run-new"
	require.NoError(t, store.SettleHypothesis(ctx, fresh))
	vers, err := store.ListVerificationsByTask(ctx, taskID, 10)
	require.NoError(t, err)
	require.Len(t, vers, 1, "只有后继 run 的结论留下审计")
	assert.Equal(t, VerificationConfirmed, vers[0].Outcome)
}

// 交还假设的两种写法：不计失败的交还不碰节点上累计的失败次数，记一次失败的交还把次数写成新的
// 累计值。此前交还一律写次数、不计失败的按 0 写——一条已经失败过两次的假设，遇到一次模型服务
// 限流就从头再数，上限形同虚设。
func TestReleaseHypothesis_CountWrittenOnlyWhenRecordingFailure(t *testing.T) {
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	hyp := seedHypothesis(t, store, taskID)

	backToPending := func(wantAttempts int) {
		t.Helper()
		node, err := store.GetNode(ctx, hyp)
		require.NoError(t, err)
		require.NotNil(t, node.VerificationStatus)
		assert.Equal(t, VerificationPending, *node.VerificationStatus, "交还之后回到待验证")
		assert.Empty(t, node.VerifyClaimedBy, "交还之后不再有认领者")
		assert.Equal(t, wantAttempts, node.VerifyAttempts)
	}

	claimHypothesis(t, store, taskID, hyp, claimingRun)
	ok, err := store.ReleaseHypothesis(ctx, taskID, hyp, claimingRun)
	require.NoError(t, err)
	require.True(t, ok)
	backToPending(0)

	claimHypothesis(t, store, taskID, hyp, claimingRun)
	ok, err = store.ReleaseHypothesisAfterFailure(ctx, taskID, hyp, claimingRun, 1)
	require.NoError(t, err)
	require.True(t, ok)
	backToPending(1)

	// 不计失败的交还（验证被取消、模型服务限流……）：已累计的一次留着
	claimHypothesis(t, store, taskID, hyp, claimingRun)
	ok, err = store.ReleaseHypothesis(ctx, taskID, hyp, claimingRun)
	require.NoError(t, err)
	require.True(t, ok)
	backToPending(1)

	// 旧 run 迟到的计数落不到后继 run 认领的假设上
	claimHypothesis(t, store, taskID, hyp, claimingRun)
	released, err := store.ReleaseVerifyingHypotheses(ctx, taskID)
	require.NoError(t, err)
	require.Equal(t, 1, released)
	claimHypothesis(t, store, taskID, hyp, "run-new")
	ok, err = store.ReleaseHypothesisAfterFailure(ctx, taskID, hyp, "run-old", 2)
	require.NoError(t, err)
	assert.False(t, ok)
	node, err := store.GetNode(ctx, hyp)
	require.NoError(t, err)
	require.NotNil(t, node.VerificationStatus)
	assert.Equal(t, VerificationVerifying, *node.VerificationStatus)
	assert.Equal(t, 1, node.VerifyAttempts, "后继 run 认领的假设，次数不被旧 run 改写")
}

// 认领之后没落定也没交还的假设按 run 列得出（评估者每轮轮询据此自愈）：交还之后不再列出，
// 别的 run 认领的不在本 run 的清单里。
func TestClaimedHypotheses_Postgres(t *testing.T) {
	ctx := context.Background()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	mine, theirs := seedHypothesis(t, store, taskID), seedHypothesis(t, store, taskID)
	claimHypothesis(t, store, taskID, mine, "run-1")
	claimHypothesis(t, store, taskID, theirs, "run-2")

	claimed, err := store.ClaimedHypotheses(ctx, taskID, "run-1", 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1, "待验证的不算，别的 run 认领的不算")
	assert.Equal(t, mine, claimed[0].ID)
	assert.Equal(t, "run-1", claimed[0].VerifyClaimedBy)

	ok, err := store.ReleaseHypothesis(ctx, taskID, mine, "run-1")
	require.NoError(t, err)
	require.True(t, ok)

	claimed, err = store.ClaimedHypotheses(ctx, taskID, "run-1", 10)
	require.NoError(t, err)
	assert.Empty(t, claimed, "交还之后不再由本 run 认领")
	claimed, err = store.ClaimedHypotheses(ctx, taskID, "run-2", 10)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	assert.Equal(t, theirs, claimed[0].ID)
}
