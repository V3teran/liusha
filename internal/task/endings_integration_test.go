//go:build integration

package task

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/explorationgraph"
)

func TestEndingRecords_AfterSyncAndReopen(t *testing.T) {
	ctx := t.Context()
	s := NewStore(dbtest.NewPgPool(t))
	id := newActiveTask(t, s)
	ids := graphFixture(t, s.pool, id)
	history, err := s.ListEndings(ctx, id)
	require.NoError(t, err)
	require.Empty(t, history)
	_, err = s.ListEndings(ctx, uuid.NewString())
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, err = s.pool.Exec(ctx, `UPDATE exploration_node SET content='{"description":"原方向"}',
		metadata=metadata || '{"direction_closed":{"kind":"moot","reason":"已有答案","objection":"证据不全"}}'
		WHERE id=$1`, ids["derived-done"])
	require.NoError(t, err)
	first, err := s.Finish(ctx, id, FinishParams{Ending: EndingStopped, Note: "手动停止"})
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NotEmpty(t, first.ID)
	require.Equal(t, id, first.TaskID)
	require.Nil(t, first.WrapUpObjection)
	require.NotNil(t, first.Outstanding)
	require.Equal(t, 1, first.Outstanding.Count())
	require.Equal(t, ids["derived-open"], first.Outstanding.Directions[0].ID)
	require.Equal(t, []explorationgraph.SettlementItem{}, first.Outstanding.Actions, "动作应已收口")
	require.Equal(t, []explorationgraph.SettlementItem{{ID: ids["derived-done"], Statement: "原方向", Kind: "moot", Reason: "已有答案", Objection: "证据不全"}}, first.Disputed)
	row, err := s.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, row.EndedAt, &first.EndedAt)
	late, err := s.Finish(ctx, id, FinishParams{Ending: EndingTimeout})
	require.NoError(t, err)
	require.Nil(t, late)
	_, err = s.Finish(ctx, id, FinishParams{Ending: EndingBudget})
	require.ErrorIs(t, err, ErrConflict)
	require.NoError(t, reopen(s, ctx, id))
	_, err = s.pool.Exec(ctx, `DELETE FROM exploration_node WHERE task_id=$1 AND metadata->>'source_type'='planner'`, id)
	require.NoError(t, err)
	history, err = s.ListEndings(ctx, id)
	require.NoError(t, err)
	require.Equal(t, []EndingRecord{*first}, history)
	basis, err := explorationgraph.NewStore(s.pool).GoalBasis(ctx, id)
	require.NoError(t, err)
	objection := "整体仍有保留"
	second, err := s.Finish(ctx, id, FinishParams{Ending: EndingConverged, GoalBasis: basis, Note: "结束说明", WrapUpObjection: &objection})
	require.NoError(t, err)
	require.NotNil(t, second)
	require.NotEqual(t, first.ID, second.ID)
	require.NotNil(t, second.Outstanding)
	require.Zero(t, second.Outstanding.Count())
	require.Equal(t, []explorationgraph.SettlementItem{}, second.Disputed)
	require.Equal(t, &objection, second.WrapUpObjection)
	require.Equal(t, "结束说明", second.EndingNote)
	row, err = s.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, "结束说明（监察者不同意收尾：整体仍有保留）", row.EndingNote)
	late, err = s.Finish(ctx, id, FinishParams{Ending: EndingBudget})
	require.NoError(t, err)
	require.Nil(t, late)
	history, err = s.ListEndings(ctx, id)
	require.NoError(t, err)
	require.Equal(t, []EndingRecord{*second, *first}, history)
}

func TestEndingRecords_SettlementFailureStillStops(t *testing.T) {
	ctx := t.Context()
	s := NewStore(dbtest.NewPgPool(t))
	id := newActiveTask(t, s)
	// 让只读结算的 SQL 失败，验证保存点隔离了事务中止状态。
	_, err := s.pool.Exec(ctx, `ALTER TABLE exploration_edge RENAME TO unavailable_edges`)
	require.NoError(t, err)
	r, err := s.Finish(ctx, id, FinishParams{Ending: EndingStopped})
	require.NoError(t, err)
	require.NotNil(t, r)
	require.NotContains(t, r.StatusFields(), "outstanding")
	require.NotContains(t, r.StatusFields(), "disputed_count")
	var unknown bool
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT outstanding IS NULL AND disputed IS NULL FROM task_ending WHERE id=$1`, r.ID).Scan(&unknown))
	require.True(t, unknown)
	history, err := s.ListEndings(ctx, id)
	require.NoError(t, err)
	require.Equal(t, []EndingRecord{*r}, history)
}

func TestEndingRecords_InsertFailureRollsBack(t *testing.T) {
	ctx := t.Context()
	s := NewStore(dbtest.NewPgPool(t))
	id := newActiveTask(t, s)
	ids := graphFixture(t, s.pool, id)
	_, err := s.pool.Exec(ctx, `ALTER TABLE task_ending ADD CHECK(false)`)
	require.NoError(t, err)
	r, err := s.Finish(ctx, id, FinishParams{Ending: EndingBudget})
	require.Error(t, err)
	require.Nil(t, r)
	tk, err := s.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, StatusActive, tk.Status)
	assertStates(t, nodeStates(t, s.pool, ids), map[string]string{"root": "open", "action-open": "open", "action-running": "running"})
}
