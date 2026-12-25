//go:build integration

package corpus

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/dbtest"
)

// seedAction 插入一个最小的动作节点（采用表的外键指向它）。
func seedAction(t *testing.T, s *Store, taskID, instruction string) string {
	t.Helper()
	var id string
	require.NoError(t, s.pool.QueryRow(context.Background(), `
		INSERT INTO exploration_node (id, task_id, kind, state, content)
		VALUES (gen_random_uuid(), $1, 'action', 'running', jsonb_build_object('instruction', $2::text)) RETURNING id::text`,
		taskID, instruction).Scan(&id))
	return id
}

func adoptionCount(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	require.NoError(t, s.pool.QueryRow(context.Background(), `SELECT count(*) FROM corpus_adoption`).Scan(&n))
	return n
}

func TestAdoption_RecordSettleAndRead(t *testing.T) {
	s, store := newService(t, Models{})
	ctx := context.Background()
	task := seedTask(t, store)
	e := mustCreate(t, s, Draft{Title: "甲", Content: "乙"})
	assert.NotEqual(t, "K0", e.Code(), "条目建立时就有永久编号")

	a1 := seedAction(t, store, task, "照着甲做一遍")
	a2 := seedAction(t, store, task, "换一种做法再试")

	// 幂等：同一个动作对同一条知识只记一次
	require.NoError(t, s.Adopt(ctx, task, a1, e.Code(), nil))
	require.NoError(t, s.Adopt(ctx, task, a1, "k"+e.Code()[1:], nil))
	require.NoError(t, s.Adopt(ctx, task, a2, e.Code(), nil))
	assert.Equal(t, 2, adoptionCount(t, store))
	var unknown int
	require.NoError(t, store.pool.QueryRow(ctx, `SELECT count(*) FROM corpus_citation WHERE snapshot IS NULL AND original_seq = $1`, e.Seq).Scan(&unknown))
	assert.Equal(t, 2, unknown, "没有命中版本时应为 SQL NULL，不能从当前条目补写")
	assert.ErrorIs(t, s.Adopt(ctx, task, a1, "H1", nil), ErrInvalid, "不是知识的编号")
	assert.ErrorIs(t, s.Adopt(ctx, task, a1, "K999999", nil), ErrNotFound, "知识不存在")

	got, _, err := s.Get(ctx, e.ID)
	require.NoError(t, err)
	assert.Equal(t, AdoptionStats{}, got.Adoptions, "还没落定的采用不计入统计")

	// 读出来的是一条完整的记录：知识、任务、动作各自的标识与人读得懂的文字
	adoptions, err := s.Adoptions(ctx, e.ID)
	require.NoError(t, err)
	require.Len(t, adoptions, 2)
	var first Adoption
	for _, a := range adoptions {
		if a.ActionID == a1 {
			first = a
		}
	}
	assert.Equal(t, e.ID, first.EntryID)
	assert.Equal(t, e.Seq, first.EntrySeq)
	assert.Equal(t, e.Code(), first.EntryCode())
	assert.Equal(t, "甲", first.EntryTitle)
	assert.Equal(t, task, first.TaskID)
	assert.Equal(t, "g", first.TaskGoal)
	assert.Equal(t, "active", first.TaskStatus)
	assert.Equal(t, a1, first.ActionID)
	assert.Equal(t, "running", first.ActionStatus)
	assert.Equal(t, "照着甲做一遍", first.Instruction)
	assert.Equal(t, AdoptionUnresolved, first.Outcome)
	assert.Nil(t, first.SettledAt)
	require.Len(t, first.Citations, 1)
	assert.Equal(t, ptr(e.Code()), first.Citations[0].Code)
	assert.Nil(t, first.Citations[0].Snapshot)
	assert.True(t, first.Citations[0].AdoptedAt.Equal(first.AdoptedAt))

	mine, err := s.AdoptionsOfTask(ctx, task)
	require.NoError(t, err)
	assert.Len(t, mine, 2)

	// 落定：只改写了结的那一条，另一条照旧
	require.NoError(t, s.SettleAdoptions(ctx, task, map[string]AdoptionOutcome{a1: AdoptionSucceeded}))
	got, _, err = s.Get(ctx, e.ID)
	require.NoError(t, err)
	assert.Equal(t, AdoptionStats{Succeeded: 1}, got.Adoptions)
	adoptions, err = s.Adoptions(ctx, e.ID)
	require.NoError(t, err)
	for _, a := range adoptions {
		if a.ActionID == a1 {
			assert.Equal(t, AdoptionSucceeded, a.Outcome)
			assert.NotNil(t, a.SettledAt)
		} else {
			assert.Equal(t, AdoptionUnresolved, a.Outcome)
			assert.Nil(t, a.SettledAt)
		}
	}

	// 已落定的结局不再改写；还没了结的不会被写成「未了」
	require.NoError(t, s.SettleAdoptions(ctx, task, map[string]AdoptionOutcome{a1: AdoptionFailed, a2: AdoptionUnresolved}))
	got, _, err = s.Get(ctx, e.ID)
	require.NoError(t, err)
	assert.Equal(t, AdoptionStats{Succeeded: 1}, got.Adoptions)

	// 删除条目、删除任务：记录随之清掉（外键级联）
	_, err = s.Delete(ctx, e.ID)
	require.NoError(t, err)
	assert.Zero(t, adoptionCount(t, store))
	dbtest.AssertCountZero(t, store.pool, `SELECT count(*) FROM corpus_citation`)

	e = mustCreate(t, s, Draft{Title: "丙", Content: "丁"})
	require.NoError(t, s.Adopt(ctx, task, a1, e.Code(), nil))
	_, err = store.pool.Exec(ctx, `DELETE FROM task WHERE id = $1`, task)
	require.NoError(t, err)
	assert.Zero(t, adoptionCount(t, store))
	dbtest.AssertCountZero(t, store.pool, `SELECT count(*) FROM corpus_citation`)
}

func TestList_SortsByFailedAdoptions(t *testing.T) {
	s, store := newService(t, Models{})
	ctx := context.Background()
	// 先建的最旧：缺省按更新时间倒序是 丙、乙、甲
	a := mustCreate(t, s, Draft{Title: "甲", Content: "一次没做成"})
	b := mustCreate(t, s, Draft{Title: "乙", Content: "两次没做成"})
	c := mustCreate(t, s, Draft{Title: "丙", Content: "只做成过"})
	// 留出可分辨的更新时间间隔：建得越晚，更新时间越晚
	_, err := store.pool.Exec(ctx, `UPDATE corpus SET updated_at = updated_at + interval '3 seconds' WHERE id = $1`, c.ID)
	require.NoError(t, err)
	_, err = store.pool.Exec(ctx, `UPDATE corpus SET updated_at = updated_at + interval '2 seconds' WHERE id = $1`, b.ID)
	require.NoError(t, err)

	task := seedTask(t, store)
	adopt := func(e Entry, outcome AdoptionOutcome) {
		t.Helper()
		id := seedAction(t, store, task, "照着做的动作")
		require.NoError(t, s.Adopt(ctx, task, id, e.Code(), nil))
		require.NoError(t, s.SettleAdoptions(ctx, task, map[string]AdoptionOutcome{id: outcome}))
	}
	adopt(a, AdoptionFailed)
	adopt(b, AdoptionFailed)
	adopt(b, AdoptionFailed)
	adopt(c, AdoptionSucceeded)
	adopt(c, AdoptionSucceeded)
	adopt(c, AdoptionSucceeded)
	// 一条还没了结的采用：不参与「没做成」的排序
	pending := seedAction(t, store, task, "还在做")
	require.NoError(t, s.Adopt(ctx, task, pending, c.Code(), nil))

	page, err := s.List(ctx, ListQuery{Limit: 10})
	require.NoError(t, err)
	require.Len(t, page.Items, 3)
	titles := make([]string, 3)
	for i, e := range page.Items {
		titles[i] = e.Title
	}
	assert.Equal(t, []string{"丙", "乙", "甲"}, titles, "缺省按更新时间倒序")

	page, err = s.List(ctx, ListQuery{Sort: SortFailed, Limit: 10})
	require.NoError(t, err)
	for i, e := range page.Items {
		titles[i] = e.Title
	}
	assert.Equal(t, []string{"乙", "甲", "丙"}, titles, "没做成多的在前；做成的与没做完的不算")
	assert.Equal(t, AdoptionStats{Failed: 1}, page.Items[1].Adoptions)
	assert.Equal(t, AdoptionStats{Succeeded: 3}, page.Items[2].Adoptions)
}

func TestMerge_MovesAdoptions(t *testing.T) {
	s, store := newService(t, Models{})
	ctx := context.Background()
	t1 := seedTask(t, store)
	keep := mustCreate(t, s, Draft{Title: "甲", Content: "甲正文"})
	b := mustCreate(t, s, Draft{Title: "乙", Content: "乙正文"})
	shared := seedAction(t, store, t1, "两条都采用过的动作")
	onlyB := seedAction(t, store, t1, "只照乙做过的动作")
	require.NoError(t, s.Adopt(ctx, t1, shared, keep.Code(), nil))
	require.NoError(t, s.Adopt(ctx, t1, onlyB, b.Code(), nil))
	require.NoError(t, s.Adopt(ctx, t1, shared, b.Code(), nil))
	// 同一个动作两边都有：保留的那条还没了结，被合并的那条已落定成没做成
	require.NoError(t, s.SettleAdoptions(ctx, t1, map[string]AdoptionOutcome{onlyB: AdoptionSucceeded}))
	got, _, _ := s.Get(ctx, keep.ID)
	b2, _, _ := s.Get(ctx, b.ID)
	require.NoError(t, s.Merge(ctx, got, []Entry{b2}, "合并后", "合并后的正文", t1))

	merged, _, err := s.Get(ctx, keep.ID)
	require.NoError(t, err)
	assert.Equal(t, AdoptionStats{Failed: 0, Succeeded: 1}, merged.Adoptions)

	adoptions, err := s.Adoptions(ctx, keep.ID)
	require.NoError(t, err)
	require.Len(t, adoptions, 2, "两条各自的采用都转给了保留的条目；两边都有的动作只记一次")
	for _, a := range adoptions {
		switch a.ActionID {
		case shared:
			assert.Equal(t, "合并后", a.EntryTitle)
		case onlyB:
			assert.Equal(t, AdoptionSucceeded, a.Outcome)
		}
	}
	assert.Equal(t, 2, adoptionCount(t, store), "被合并条目的记录随之清掉")
}

func TestAdoption_OriginalCitationsSurviveChangesAndRepeatedMerges(t *testing.T) {
	s, store := newService(t, Models{})
	ctx := t.Context()
	task := seedTask(t, store)
	act := seedAction(t, store, task, "汇总")
	a := mustCreate(t, s, Draft{Title: "甲", Content: "甲初稿"})
	b := mustCreate(t, s, Draft{Title: "乙", Content: "乙初稿"})
	c := mustCreate(t, s, Draft{Title: "丙", Content: "丙初稿"})
	d := mustCreate(t, s, Draft{Title: "丁", Content: "丁初稿"})
	// 检索之后、采用之前发生改写。随后再改写、重复写入，也不能改变已有引用。
	version := &CitationSnapshot{Title: a.Title, Content: a.Content, Source: a.Source, UpdatedAt: a.UpdatedAt}
	require.NoError(t, s.Revise(ctx, a, "甲二版", "甲二稿", task))
	require.NoError(t, s.Adopt(ctx, task, act, a.Code(), version))
	a, _, err := s.Get(ctx, a.ID)
	require.NoError(t, err)
	require.NoError(t, s.Adopt(ctx, task, act, a.Code(), &CitationSnapshot{Title: a.Title, Content: a.Content, Source: a.Source, UpdatedAt: a.UpdatedAt}))
	require.NoError(t, s.SettleAdoptions(ctx, task, map[string]AdoptionOutcome{act: AdoptionSucceeded}))
	for _, other := range []Entry{b, c} {
		require.NoError(t, s.Adopt(ctx, task, act, other.Code(), &CitationSnapshot{Title: other.Title, Content: other.Content, Source: other.Source, UpdatedAt: other.UpdatedAt}))
	}
	var originals []Citation
	for _, entry := range []Entry{a, b, c} {
		rows, err := s.Adoptions(ctx, entry.ID)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Len(t, rows[0].Citations, 1)
		originals = append(originals, rows[0].Citations[0])
		assert.Equal(t, ptr(entry.Code()), rows[0].Citations[0].Code)
		assert.True(t, rows[0].AdoptedAt.Equal(rows[0].Citations[0].AdoptedAt))
	}
	require.NotNil(t, originals[0].Snapshot)
	assert.Equal(t, version.Content, originals[0].Snapshot.Content)
	assert.True(t, version.UpdatedAt.Equal(originals[0].Snapshot.UpdatedAt))
	// 同一动作在被合并的条目上既有已落定的回执，也有未落定的回执，保留的条目同样有回执。
	require.NoError(t, s.Merge(ctx, c, []Entry{b, a}, "合一", "第一版合并稿", task))
	c, _, err = s.Get(ctx, c.ID)
	require.NoError(t, err)
	require.NoError(t, s.Merge(ctx, d, []Entry{c}, "合二", "第二版合并稿", task))
	_, err = s.Update(ctx, d.ID, Patch{Title: ptr("人工修改"), Content: ptr("改写合并稿")})
	require.NoError(t, err)
	rows, err := s.Adoptions(ctx, d.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, originals, rows[0].Citations)
	assert.Equal(t, AdoptionSucceeded, rows[0].Outcome)
	assert.NotNil(t, rows[0].SettledAt)
	current, _, err := s.Get(ctx, d.ID)
	require.NoError(t, err)
	assert.Equal(t, AdoptionStats{Succeeded: 1}, current.Adoptions)
	auto, err := s.AdoptionsOfTask(ctx, task)
	require.NoError(t, err)
	require.Len(t, auto, 1)
	assert.Nil(t, auto[0].Citations, "自动经验链路不加载人工引用原文")
	assert.Equal(t, "人工修改", auto[0].EntryTitle)
	_, err = store.pool.Exec(ctx, `DELETE FROM exploration_node WHERE id=$1`, act)
	require.NoError(t, err)
	dbtest.AssertCountZero(t, store.pool, `SELECT count(*) FROM corpus_citation`)
}

func TestMigration0307_UnknownOriginalCitations(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.NewPgPoolBefore(t, 307)
	store := NewStore(pool)
	s := NewService(store, StaticModels(Models{}), nil, zerolog.Nop())
	task := seedTask(t, store)
	act := seedAction(t, store, task, "汇总")
	a := mustCreate(t, s, Draft{Title: "旧甲", Content: "旧甲正文"})
	b := mustCreate(t, s, Draft{Title: "旧乙", Content: "旧乙正文"})
	at := time.Unix(1700000000, 123000).UTC()
	_, err := pool.Exec(ctx, `INSERT INTO corpus_adoption (entry_id,task_id,action_id,created_at)
		VALUES ($1,$3,$4,$5),($2,$3,$4,$5::timestamptz + interval '1 minute')`, a.ID, b.ID, task, act, at)
	require.NoError(t, err)
	dbtest.MigrateTo(t, pool, 307)
	require.NoError(t, s.Merge(ctx, a, []Entry{b}, "现标题", "现正文", task))
	rows, err := s.Adoptions(ctx, a.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Len(t, rows[0].Citations, 2)
	for i, ref := range rows[0].Citations {
		assert.Nil(t, ref.Code)
		assert.Nil(t, ref.Snapshot)
		assert.True(t, ref.AdoptedAt.Equal(at.Add(time.Duration(i)*time.Minute)))
	}
	dbtest.MigrateTo(t, pool, 306)
	assert.Equal(t, 1, adoptionCount(t, store))
	dbtest.MigrateTo(t, pool, 307)
	rows, err = s.Adoptions(ctx, a.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Len(t, rows[0].Citations, 1)
	assert.Nil(t, rows[0].Citations[0].Code)
	assert.Nil(t, rows[0].Citations[0].Snapshot)
}
