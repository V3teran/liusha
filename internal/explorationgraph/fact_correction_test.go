package explorationgraph

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/framework/core"
)

// factAt 建一条事实观察，创建时间在 leadBase 之后 offset（更正只认创建先后）。
func factAt(id, statement string, offset time.Duration) Node {
	n := observation(id, "access", statement)
	n.CreatedAt = leadBase.Add(offset)
	return n
}

// resultAt 建一条已坐实的结果，创建时间在 leadBase 之后 offset。
func resultAt(id, statement string, offset time.Duration) Node {
	n := Node{ID: id, TaskID: revTask, Kind: core.KindResult, SourceType: SourceEvaluator,
		Content: []byte(`{"statement":"` + statement + `"}`), CreatedAt: leadBase.Add(offset)}
	return n
}

// correction 批注一条已被更正的事实。
func withCorrection(n Node, by string, reason string, at time.Time) Node {
	n.FactCorrected = &FactCorrection{ByObservationID: by, Reason: reason, At: at}
	return n
}

// 更正的校验与展开：成立的条件（事实存在、未更正、有陈述；更正者更晚、陈述不同、不是假设、
// 未被更正；理由必填），同陈述的更早事实一起更正，同批只更正一次。
func TestResolveCorrections_RulesAndExpansion(t *testing.T) {
	hypothesis := observation("hyp", "hypothesis", "待验证的主张")
	hypothesis.CreatedAt = leadBase.Add(9 * time.Second)
	results := []Node{resultAt("res", "管理会话已失效", 8*time.Second)}
	facts := []Node{
		factAt("old", "admin 可以登录", time.Second),
		factAt("dup", "admin 可以登录", 2*time.Second), // 同一陈述的另一次报告
		factAt("later", "admin 已被禁用", 5*time.Second),
		factAt("fresh", "登录入口已关闭", 6*time.Second),
		withCorrection(factAt("done", "旧入口开着", 3*time.Second), "later", "已被关闭", leadBase.Add(6*time.Second)),
		withCorrection(factAt("void", "过期作废的依据", 4*time.Second), "later", "已被关闭", leadBase.Add(6*time.Second)),
		observation("blank", "access", ""),
	}
	d := func(fact, by, reason string) FactCorrectionDraft {
		return FactCorrectionDraft{FactID: fact, ByObservationID: by, Reason: reason}
	}
	type want struct {
		facts []string // 各条成立更正将落到的事实，按草案先后依次排开
		by    []string // 各条成立更正的更正者
	}
	for _, c := range []struct {
		name    string
		drafts  []FactCorrectionDraft
		want    want
		rejects map[string]string
	}{
		{name: "成立", drafts: []FactCorrectionDraft{d("old", "later", " 账户已被禁用 ")},
			want: want{facts: []string{"old", "dup"}, by: []string{"later"}}},
		{name: "更正者是已坐实的结果", drafts: []FactCorrectionDraft{d("old", "res", "会话失效")},
			want: want{facts: []string{"old", "dup"}, by: []string{"res"}}},
		{name: "被更正的不是事实", drafts: []FactCorrectionDraft{d("hyp", "later", "x"), d("nope", "later", "x"), d("res", "later", "x")},
			rejects: map[string]string{"hyp": "不是本任务的事实", "nope": "不是本任务的事实", "res": "不是本任务的事实"}},
		{name: "已被更正的不再更正", drafts: []FactCorrectionDraft{d("done", "later", "x")},
			rejects: map[string]string{"done": "这条事实已被更正"}},
		{name: "没有陈述无从更正", drafts: []FactCorrectionDraft{d("blank", "later", "x")},
			rejects: map[string]string{"blank": "事实没有陈述，无从更正"}},
		{name: "理由必填", drafts: []FactCorrectionDraft{d("old", "later", "   ")},
			rejects: map[string]string{"old": "缺少更正的理由"}},
		{name: "待验证的假设不能作更正者", drafts: []FactCorrectionDraft{d("old", "hyp", "x"), d("old", "nope", "x")},
			rejects: map[string]string{"hyp": "更正者不是本任务的事实或结果（待验证的假设不能作为更正的依据）",
				"nope": "更正者不是本任务的事实或结果（待验证的假设不能作为更正的依据）"}},
		{name: "更正者本身已被更正", drafts: []FactCorrectionDraft{d("old", "done", "x")},
			rejects: map[string]string{"done": "更正者本身已被更正"}},
		{name: "同样的陈述不构成更正", drafts: []FactCorrectionDraft{d("old", "dup", "x")},
			rejects: map[string]string{"dup": "更正者与被更正的事实陈述相同：同样的陈述不构成更正"}},
		{name: "更正者须比被更正者更晚", drafts: []FactCorrectionDraft{d("later", "old", "x"), d("fresh", "dup", "x")},
			rejects: map[string]string{"later": "更正者不比这条事实更晚（或同陈述的事实已在本批被更正）",
				"fresh": "更正者不比这条事实更晚（或同陈述的事实已在本批被更正）"}},
		{name: "同一条事实一批只更正一次", drafts: []FactCorrectionDraft{d("old", "later", "x"), d("dup", "later", "y")},
			want:    want{facts: []string{"old", "dup"}, by: []string{"later"}},
			rejects: map[string]string{"dup": "更正者不比这条事实更晚（或同陈述的事实已在本批被更正）"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			resolved, rejected := ResolveCorrections(facts, results, c.drafts)
			require.Len(t, resolved, len(c.want.by), "成立的更正：%+v", resolved)
			next := 0
			for i, r := range resolved {
				ids := make([]string, 0, len(r.Facts))
				for _, f := range r.Facts {
					ids = append(ids, f.ID)
				}
				assert.Equal(t, c.want.facts[next:next+len(ids)], ids, "按陈述展开到更早的每一条，创建序")
				next += len(ids)
				assert.Equal(t, c.want.by[i], r.By.ID)
			}
			require.Len(t, rejected, len(c.rejects), "被剔除的引用：%+v", rejected)
			for _, r := range rejected {
				assert.Equal(t, FieldCorrections, r.Field)
				assert.Equal(t, c.rejects[r.ID], r.Reason, r.ID)
			}
		})
	}
}

// 修订落更正：批注落在被更正的事实与同陈述的更早事实上，旧值不删不改；它上面的线索按「前提已
// 证伪」关闭，同一修订里对它的认领被剔除；再更正一次不成立。
func TestRevisePlan_CorrectsFactsAndClosesLeads(t *testing.T) {
	ctx := context.Background()
	store := revisionFixture(t)
	lead := factAt("stale", "admin 可以登录", time.Second)
	lead.Lead = &LeadSpec{Next: "用它登录后台", Question: "后台有哪些模块", Potential: "一条主张"}
	seedNode(t, store, lead)
	seedNode(t, store, factAt("stale-again", "admin 可以登录", 2*time.Second))
	seedNode(t, store, factAt("fresh", "admin 已被禁用", 5*time.Second))
	seedNode(t, store, factAt("unrelated", "目标为 nginx", 3*time.Second))
	seedLead(t, store, "other")

	before, err := store.Surface(ctx, revTask, GoalBasis{ObjectiveID: "root", Version: 1})
	require.NoError(t, err)

	report, err := store.RevisePlan(ctx, revTask, PlanRevision{
		Basis:       basisOf(t, store),
		Corrections: []FactCorrectionDraft{{FactID: "stale", ByObservationID: "fresh", Reason: " 账户已被禁用 "}},
		AddedActions: []ActionDraft{
			{Node: plannedAction("act-chases", StateOpen), Pursues: []string{"stale"}},
			{Node: plannedAction("act-other", StateOpen), Pursues: []string{"other"}},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"stale", "stale-again"}, report.CorrectedFacts, "同陈述的更早事实一起更正")
	require.Len(t, report.Rejected, 1)
	assert.Equal(t, RejectedReference{Field: FieldPursues, ID: "stale",
		Reason: "同一修订已更正这条线索依据的事实：线索随之关闭，不能再认领"}, report.Rejected[0])
	assert.Equal(t, []string{"other"}, report.ClaimedLeads)

	for _, id := range []string{"stale", "stale-again"} {
		n, err := store.GetNode(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, n.FactCorrected, id)
		assert.Equal(t, FactCorrection{ByObservationID: "fresh", Reason: "账户已被禁用", At: n.FactCorrected.At}, *n.FactCorrected, "理由去首尾空白")
		assert.False(t, n.FactCorrected.At.Before(time.Now().Add(-time.Minute)), "批注记的是本次修订的时刻")
		assert.Equal(t, "admin 可以登录", n.Statement(), "旧值不删不改")
		assert.True(t, n.IsCorrected())
		assert.Equal(t, "已被更正：账户已被禁用；更正者 [fresh]", n.CorrectionNote())
	}
	unrelated, err := store.GetNode(ctx, "unrelated")
	require.NoError(t, err)
	assert.Nil(t, unrelated.FactCorrected, "别的陈述的事实不受影响")

	open, err := store.OpenLeads(ctx, revTask)
	require.NoError(t, err)
	assert.Empty(t, open, "被更正事实上的线索不再待深挖；另一条由本次修订的动作跟进")
	closed, err := store.ClosedLeads(ctx, revTask)
	require.NoError(t, err)
	require.Len(t, closed, 1)
	assert.Equal(t, ClosurePremiseRefuted, closed[0].Closure.Kind)
	assert.Equal(t, "依据的事实已被更正：账户已被禁用", closed[0].Closure.Reason)

	after, err := store.Surface(ctx, revTask, GoalBasis{ObjectiveID: "root", Version: 1})
	require.NoError(t, err)
	assert.Equal(t, 2, after.Corrected, "图面记下被更正的事实")
	assert.True(t, after.HasNewEvidence(before), "更正落图即有了新依据：此前得出的收尾结论不再直接成立")

	st, err := store.Settlement(ctx, revTask)
	require.NoError(t, err)
	assert.Equal(t, 1, st.ClosedLeads[string(ClosurePremiseRefuted)], "结算里它是已关闭的线索")

	again, err := store.RevisePlan(ctx, revTask, PlanRevision{
		Basis:       basisOf(t, store),
		Corrections: []FactCorrectionDraft{{FactID: "stale", ByObservationID: "fresh", Reason: "再来一次"}},
	})
	require.NoError(t, err)
	assert.Empty(t, again.CorrectedFacts)
	require.Len(t, again.Rejected, 1)
	assert.Equal(t, "这条事实已被更正", again.Rejected[0].Reason, "批注是一次性的")
}

// 线索随事实的更正关闭，与跟进的结局按先后结算：更正之前已有结论的，结论照旧；更正之后才
// 了结的跟进不改写它；没有跟进的直接关闭。
func TestDeriveLeads_CorrectionSettlesByTiming(t *testing.T) {
	at := leadBase.Add(10 * time.Minute)
	corrected := func(id string) Node {
		n := factLead(id)
		return withCorrection(n, "fresh", "账户已被禁用", at)
	}
	claim := observation("claim", "hypothesis", "后台可越权")
	concludedBefore := endedAt(plannedAction("early", StateCompleted), 9*time.Minute)
	concludedAfter := endedAt(plannedAction("late", StateCompleted), 11*time.Minute)

	cases := []struct {
		name    string
		actions []Node
		edges   []Edge
		kind    LeadClosureKind
	}{
		{name: "没有跟进", kind: ClosurePremiseRefuted},
		{name: "更正之前已有结论", actions: []Node{concludedBefore},
			edges: append(generatedBy("early", claim), pursuitEdge("early", "lead")), kind: ClosureConcluded},
		{name: "更正之后才了结", actions: []Node{concludedAfter},
			edges: append(generatedBy("late", claim), pursuitEdge("late", "lead")), kind: ClosurePremiseRefuted},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			leads := deriveLeads([]Node{corrected("lead"), claim}, c.actions, c.edges)
			require.Len(t, leads, 1)
			require.NotNil(t, leads[0].Closure)
			assert.Equal(t, c.kind, leads[0].Closure.Kind)
			if c.kind == ClosurePremiseRefuted {
				assert.Equal(t, "依据的事实已被更正：账户已被禁用", leads[0].Closure.Reason)
			}
		})
	}
}

// 批注经存储往返：落库再读出仍是同一个更正；执行者报告的前提文字与清单里的说法各取各的。
func TestFactCorrection_PersistsAndReads(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	n := factAt("f", "管理会话已失效", time.Second)
	n.Content, _ = json.Marshal(map[string]string{"category": "access", "statement": "管理会话已失效",
		"premise_overturned": " admin 会话可以一直用 "})
	n = withCorrection(n, "by", "会话过期", leadBase)
	seedNode(t, store, n)

	got, err := store.GetNode(ctx, "f")
	require.NoError(t, err)
	require.NotNil(t, got.FactCorrected)
	// 时刻比的是那一瞬间，不拿整个结构体硬比：存取一轮之后回来的时间，时区标记可能与原来不同
	// （环境时区是 UTC 时必不同——序列化成 Z，读回来是 UTC，不是本地时区），逐字段相等会判成不等。
	assert.Equal(t, FactCorrection{ByObservationID: "by", Reason: "会话过期", At: got.FactCorrected.At}, *got.FactCorrected)
	assert.True(t, leadBase.Equal(got.FactCorrected.At), "更正时刻应是 %v，得到 %v", leadBase, got.FactCorrected.At)
	assert.Equal(t, " admin 会话可以一直用 ", got.PremiseOverturned(), "内容里的前提文字原样保留")
	assert.Equal(t, "执行者报告：与前提「admin 会话可以一直用」不符", got.OverturnedNote())

	seedNode(t, store, factAt("p", "目标为 nginx", time.Second))
	plain, err := store.GetNode(ctx, "p")
	require.NoError(t, err)
	assert.False(t, plain.IsCorrected())
	assert.Empty(t, plain.CorrectionNote())
	assert.Empty(t, plain.OverturnedNote())
	assert.Empty(t, plain.PremiseOverturned())
}

// 图面计被更正的事实。
func TestSurface_CountsCorrectedFacts(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()
	seedNode(t, store, rootObjective("root"))
	seedNode(t, store, factAt("f1", "旧事实", time.Second))
	seedNode(t, store, withCorrection(factAt("f2", "更早的旧事实", 0), "f1", "x", leadBase))

	got, err := store.Surface(ctx, revTask, GoalBasis{ObjectiveID: "root", Version: 3})
	require.NoError(t, err)
	assert.Equal(t, 1, got.Corrected)
}
