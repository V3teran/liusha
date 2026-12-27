//go:build integration

package explorationgraph

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/framework/core"
)

// seedClaimAction 建一个 open 动作，created 是它的创建时刻偏移。
func seedClaimAction(t *testing.T, store *Store, taskID string, created time.Duration, mutate func(*Node)) string {
	t.Helper()
	open := StateOpen
	id := uuid.NewString()
	at := time.Now().Add(-time.Hour).Add(created)
	n := Node{ID: id, TaskID: taskID, Kind: core.KindAction, State: &open, SourceType: SourcePlanner,
		Content: []byte(`{"instruction":"x"}`), CreatedAt: at, UpdatedAt: at}
	if mutate != nil {
		mutate(&n)
	}
	_, err := store.CreateNode(t.Context(), n)
	require.NoError(t, err)
	return id
}

// 认领按派发规则排序：用户指派 → 加急 → 认领了线索的 → 其余，同档按创建先后。与内存后端的
// DispatchRank 同一规则。
func TestClaimNextAction_OrderMatchesDispatchRank(t *testing.T) {
	ctx := t.Context()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)

	plain := seedClaimAction(t, store, taskID, 0, nil)
	follower := seedClaimAction(t, store, taskID, time.Second, nil)
	lead := uuid.NewString()
	require.NoError(t, store.CreateNodeWithEdges(ctx, Node{ID: lead, TaskID: taskID, Kind: core.KindObservation, SourceType: SourceExecutor,
		Content: []byte(`{"category":"access","statement":"s"}`)},
		[]Edge{{TaskID: taskID, SrcID: follower, Rel: RelPursues, DstID: lead, CreatedAt: time.Now()}}))
	urgent := seedClaimAction(t, store, taskID, 2*time.Second, func(n *Node) { n.Urgent = true })
	user := seedClaimAction(t, store, taskID, 3*time.Second, func(n *Node) { n.SourceType = SourceUser })

	var got []string
	for range 4 {
		n, err := store.ClaimNextAction(ctx, taskID, "run-1", ClaimLimits{Width: 10})
		require.NoError(t, err)
		require.NotNil(t, n)
		assert.Equal(t, StateRunning, *n.State)
		assert.Equal(t, "run-1", n.ClaimedBy())
		got = append(got, n.ID)
	}
	assert.Equal(t, []string{user, urgent, follower, plain}, got)
	none, err := store.ClaimNextAction(ctx, taskID, "run-1", ClaimLimits{Width: 10})
	require.NoError(t, err)
	assert.Nil(t, none, "没有 open 动作")
}

// 宽度与预算按任务在事务里判定：并发的认领方合起来也不越过上限。
func TestClaimNextAction_ConcurrentClaimersRespectLimits(t *testing.T) {
	ctx := t.Context()
	pool := setupTestDB(t)
	defer pool.Close()
	store := NewStore(pool)
	taskID := uuid.NewString()
	dbtest.SeedTask(t, pool, taskID)
	for i := range 10 {
		seedClaimAction(t, store, taskID, time.Duration(i)*time.Second, nil)
	}

	// 认领失败在主协程断言：require 在协程里只终结那一个协程，错误会悄悄漏掉。
	claimAll := func(lim ClaimLimits) int {
		var mu sync.Mutex
		claimed := 0
		var claimErr error
		var wg sync.WaitGroup
		for w := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 3 {
					n, err := store.ClaimNextAction(ctx, taskID, "run-"+string(rune('a'+w)), lim)
					mu.Lock()
					if err != nil && claimErr == nil {
						claimErr = err
					}
					if n != nil {
						claimed++
					}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		require.NoError(t, claimErr)
		return claimed
	}
	assert.Equal(t, 3, claimAll(ClaimLimits{Width: 3}), "8 个认领方并发，宽度 3 只认领出 3 个")

	// 预算：已执行 3 个，预算 5，宽度放开也只能再认领 2 个
	assert.Equal(t, 2, claimAll(ClaimLimits{Width: 100, Budget: 5}))
}
