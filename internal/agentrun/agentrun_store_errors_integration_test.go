//go:build integration

package agentrun

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 非法 UUID（22P02）与不存在的外键（23503）都走「插入失败」的普通错误分支，而不是
// ErrLiveRunExists——调用方（四个并发生产者）只把唯一索引冲突当「先建者赢」，其余错误要照常上抛。
func TestStore_Create_RejectsBadTaskReference(t *testing.T) {
	ctx := t.Context()
	s, _ := setup(t)

	_, err := s.Create(ctx, NewParams{TaskID: "not-a-uuid"})
	require.Error(t, err, "非法 UUID 应报错")
	require.NotErrorIs(t, err, ErrLiveRunExists, "语法错误不是存活 run 冲突")

	_, err = s.Create(ctx, NewParams{TaskID: "00000000-0000-0000-0000-000000000001"})
	require.Error(t, err, "不存在的任务（外键悬空）应报错")
	assert.NotErrorIs(t, err, ErrLiveRunExists)
}

// 非法 ID 的状态推进照常报错，不静默成功：写不进去要让调用方知道。
func TestStore_Transitions_RejectInvalidID(t *testing.T) {
	ctx := t.Context()
	s, _ := setup(t)
	const bad = "not-a-uuid"

	require.Error(t, s.SetRunning(ctx, bad, "runner-test"))
	require.Error(t, s.Heartbeat(ctx, bad))
	require.Error(t, s.SetCompleted(ctx, bad))
	require.Error(t, s.SetError(ctx, bad))
	require.Error(t, s.SetAborted(ctx, bad))

	moved, err := s.AbortPending(ctx, bad)
	require.Error(t, err)
	assert.False(t, moved)

	moved, err = s.ReclaimStale(ctx, bad, StatusError, time.Minute)
	require.Error(t, err)
	assert.False(t, moved)
}

// 终态是粘的：error / aborted 之后任何「存活 → 终态」的推进都以 ErrNotLive 拒绝——持有这轮
// run 的一方据此知道任务已不归它，不得再替任务写结局。
func TestStore_TerminalRejectsFurtherEnding(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)

	errID, err := s.Create(ctx, NewParams{TaskID: taskID})
	require.NoError(t, err)
	require.NoError(t, s.SetError(ctx, errID))
	require.ErrorIs(t, s.SetCompleted(ctx, errID), ErrNotLive)
	require.ErrorIs(t, s.SetAborted(ctx, errID), ErrNotLive)

	// 另起一条：aborted 之后 SetError 同样拒绝。
	abID, err := s.Create(ctx, NewParams{TaskID: taskID})
	require.NoError(t, err)
	require.NoError(t, s.SetAborted(ctx, abID))
	assert.ErrorIs(t, s.SetError(ctx, abID), ErrNotLive)
}

// ReclaimStale 只认 error / aborted 两个去向：别的状态是调用方的编程错误，直接拒绝，不落库。
func TestStore_ReclaimStale_RejectsInvalidTarget(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)
	id, err := s.Create(ctx, NewParams{TaskID: taskID})
	require.NoError(t, err)

	moved, err := s.ReclaimStale(ctx, id, StatusCompleted, time.Minute)
	require.Error(t, err, "completed 不是合法回收去向")
	assert.False(t, moved)

	moved, err = s.ReclaimStale(ctx, id, StatusPending, time.Minute)
	require.Error(t, err)
	assert.False(t, moved)
}

// GetByID 读不到（合法 UUID 但没有这一行）返回包着 pgx.ErrNoRows 的错误——调用方（internal
// 流量反查）按「查不到就丢弃」处理，不能误当成功。
func TestStore_GetByID_MissingRun(t *testing.T) {
	ctx := t.Context()
	s, _ := setup(t)

	_, err := s.GetByID(ctx, "00000000-0000-0000-0000-000000000002")
	require.Error(t, err)
	assert.ErrorIs(t, err, pgx.ErrNoRows)
}

// LatestByTask 的查询失败（非法 UUID）与「从未跑过」（ErrNoRun）是两回事，不许混。
func TestStore_LatestByTask_RejectsInvalidTask(t *testing.T) {
	ctx := t.Context()
	s, _ := setup(t)

	_, err := s.LatestByTask(ctx, "not-a-uuid")
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNoRun, "语法错误不是「从未跑过」")
}

// LiveByTask 只认存活 run：任务没有存活 run（包括只剩终态 run）时返回 nil 而不是错误；
// 查询本身失败（非法 UUID）才返回错误——调用方以 nil 判断「没有可接手的 run」。
func TestStore_LiveByTask_NilWhenNoLiveRun(t *testing.T) {
	ctx := t.Context()
	s, taskID := setup(t)

	live, err := s.LiveByTask(ctx, taskID)
	require.NoError(t, err)
	assert.Nil(t, live, "没有任何 run 时应返回 nil")

	id, err := s.Create(ctx, NewParams{TaskID: taskID})
	require.NoError(t, err)
	require.NoError(t, s.SetAborted(ctx, id))

	live, err = s.LiveByTask(ctx, taskID)
	require.NoError(t, err)
	assert.Nil(t, live, "只剩终态 run 时同样返回 nil")

	_, err = s.LiveByTask(ctx, "not-a-uuid")
	require.Error(t, err)
}

// ListByTask 查询失败（非法 UUID）照常报错，不返回空清单冒充「没有 run」。
func TestStore_ListByTask_RejectsInvalidTask(t *testing.T) {
	ctx := t.Context()
	s, _ := setup(t)

	_, err := s.ListByTask(ctx, "not-a-uuid", 10)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNoRun)
}
