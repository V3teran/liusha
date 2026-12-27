package planner

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/registry"
)

type knowledgeSearchStub struct {
	stubTool
	hits   []corpus.Hit
	result registry.ToolResult
	err    error
}

func (s *knowledgeSearchStub) Execute(ctx context.Context, _ json.RawMessage) (registry.ToolResult, error) {
	corpus.ReportSearchHits(ctx, s.hits)
	return s.result, s.err
}

func draftWithID(id string) explorationgraph.ActionDraft {
	return explorationgraph.ActionDraft{Node: explorationgraph.Node{ID: id, Kind: core.KindAction}}
}

func TestPlanTools_RecordsTheKnowledgeSeenInSearchResults(t *testing.T) {
	at := time.Unix(1700000000, 123000).UTC()
	entry := corpus.Entry{Seq: 12, Title: "版本 [K9]", Content: "第一行\n## [K99] 只是正文", Source: corpus.SourceExpert, UpdatedAt: at}
	search := &knowledgeSearchStub{stubTool: stubTool{name: "corpus_search"}, hits: []corpus.Hit{{Entry: entry}},
		result: registry.ToolResult{Output: "## [K12] 版本 [K9]\n来源：人工编写\n" + entry.Content}}
	e := NewEngine(nil, zerolog.Nop()).WithExtraTools([]registry.Tool{registry.New().WrapTool(search)})
	tools := e.planTools(nil, []string{"corpus_search"}, 0)
	require.Len(t, tools, 1)
	run := func() {
		t.Helper()
		out, err := tools[0].Execute(t.Context(), json.RawMessage(`{"query":" 年报 "}`))
		require.NoError(t, err)
		assert.Equal(t, search.result, out, "工具文本与审计输出不变")
	}
	run()
	run()
	assert.Equal(t, []string{"年报"}, e.knowledgeQueries)
	proposals := []ActionProposal{{Knowledge: []string{"K12", "K9", "K99"}}}
	drafts := []explorationgraph.ActionDraft{draftWithID("a")}
	first := e.adoptionsOf(proposals, drafts)
	want := &corpus.CitationSnapshot{Title: entry.Title, Content: entry.Content, Source: entry.Source, UpdatedAt: at}
	assert.Equal(t, []Adoption{{ActionID: "a", EntryCode: "K12", Snapshot: want}, {ActionID: "a", EntryCode: "K9"}, {ActionID: "a", EntryCode: "K99"}}, first, "编号识别不变，但标题和正文里提到的编号没有命中快照")
	search.hits[0].Entry.Content = "新正文"
	search.result.Output = "## [K12] 版本 [K9]\n来源：人工编写\n新正文"
	run()
	run()
	assert.Equal(t, []Adoption{{ActionID: "a", EntryCode: "K12"}, {ActionID: "a", EntryCode: "K9"}, {ActionID: "a", EntryCode: "K99"}}, e.adoptionsOf(proposals, drafts), "同一编号见过多个版本，不能猜")
	assert.Equal(t, want, first[0].Snapshot, "后续检索不影响先前的动作")
}

func TestPlanTools_NoSnapshotWithoutSuccessfulHits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result registry.ToolResult
		err    error
		noHits bool
	}{
		{name: "只有文本", result: registry.ToolResult{Output: "## [K1] 标题"}, noHits: true},
		{name: "工具错误", result: registry.ToolResult{Output: "## [K1] 标题", Error: "检索失败"}},
		{name: "调用失败", result: registry.ToolResult{Output: "## [K1] 标题"}, err: assert.AnError},
		{name: "未交回文本"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &knowledgeSearchStub{stubTool: stubTool{name: "corpus_search"}, result: tc.result, err: tc.err}
			if !tc.noHits {
				stub.hits = []corpus.Hit{{Entry: corpus.Entry{Seq: 1}}}
			}
			e := NewEngine(nil, zerolog.Nop()).WithExtraTools([]registry.Tool{stub})
			out, err := e.planTools(nil, []string{"corpus_search"}, 0)[0].Execute(t.Context(), json.RawMessage(`{"query":"年报"}`))
			assert.Equal(t, tc.result, out)
			assert.ErrorIs(t, err, tc.err)
			assert.Empty(t, e.knowledgeSnapshots)
		})
	}
}

func TestPlanTools_ConcurrentSearchRecords(t *testing.T) {
	stub := &knowledgeSearchStub{stubTool: stubTool{name: "corpus_search"},
		result: registry.ToolResult{Output: "## [K12] 年报"}, hits: []corpus.Hit{{Entry: corpus.Entry{Seq: 12, Title: "年报", Content: "统计口径", Source: corpus.SourceAgent, UpdatedAt: time.Now()}}}}
	e := NewEngine(nil, zerolog.Nop()).WithExtraTools([]registry.Tool{stub})
	tool := e.planTools(nil, []string{"corpus_search"}, 0)[0]
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			_, _ = tool.Execute(t.Context(), json.RawMessage(`{"query":"年报"}`))
			_ = e.adoptionsOf([]ActionProposal{{Knowledge: []string{"K12"}}}, []explorationgraph.ActionDraft{draftWithID("a")})
		})
	}
	wg.Wait()
	assert.Equal(t, []string{"年报"}, e.knowledgeQueries)
	require.NotNil(t, e.knowledgeSnapshots["K12"])
	assert.Equal(t, "统计口径", e.knowledgeSnapshots["K12"].Content)
}

// 动作声明的知识只认本次运行检索到的编号：没检索到的、不是知识编号的、随手写的都不记。
func TestAdoptionsOf_OnlyKnowledgeSeenInThisRun(t *testing.T) {
	e := NewEngine(nil, zerolog.Nop())
	e.searchedKnowledge = map[string]bool{"K12": true, "K3": true}
	proposals := []ActionProposal{
		{Instruction: "照 K12 做", Knowledge: []string{"K12"}},
		{Instruction: "两条都用上", Knowledge: []string{" k3 ", "K12"}},
		{Instruction: "写法规范成 K…", Knowledge: []string{"K12", "k3"}},
		{Instruction: "没检索到的、不是编号的、重复的", Knowledge: []string{"K999", "H1", "12", "K0", "K12", "K12"}},
		{Instruction: "不声明"},
	}
	drafts := []explorationgraph.ActionDraft{draftWithID("a1"), draftWithID("a2"), draftWithID("a3"), draftWithID("a4"), draftWithID("a5")}

	got := e.adoptionsOf(proposals, drafts)

	assert.Equal(t, []Adoption{
		{ActionID: "a1", EntryCode: "K12"},
		{ActionID: "a2", EntryCode: "K3"},
		{ActionID: "a2", EntryCode: "K12"},
		{ActionID: "a3", EntryCode: "K12"},
		{ActionID: "a3", EntryCode: "K3"},
		{ActionID: "a4", EntryCode: "K12"},
	}, got, "同一个动作对同一条知识只记一次，不分大小写与首尾空白；混在无效写法里的有效编号照样记")

	// 提案多于草稿（后几个没通过校验）：多出的提案没有动作可记
	e.searchedKnowledge = map[string]bool{"K12": true}
	got = e.adoptionsOf([]ActionProposal{{Knowledge: []string{"K12"}}, {Knowledge: []string{"K12"}}}, drafts[:1])
	assert.Equal(t, []Adoption{{ActionID: "a1", EntryCode: "K12"}}, got)
}

// 落图的动作用到了哪条知识就记哪条：没落图的动作（被当作重复拦下的）不记；记不上只记日志，不影响动作。
func TestRecordAdoptions_OnlyForLandedActions(t *testing.T) {
	var recorded [][3]string
	var snapshots []*corpus.CitationSnapshot
	version := &corpus.CitationSnapshot{Title: "检索原文"}
	failing := false
	a := &Agent{taskID: "task-1", logger: zerolog.Nop(), recordAdoption: func(_ context.Context, taskID, actionID, code string, snapshot *corpus.CitationSnapshot) error {
		snapshots = append(snapshots, snapshot)
		recorded = append(recorded, [3]string{taskID, actionID, code})
		if failing {
			return assert.AnError
		}
		return nil
	}}

	a.recordAdoptions(context.Background(), []string{"a1", "a2"}, []Adoption{
		{ActionID: "a1", EntryCode: "K12", Snapshot: version},
		{ActionID: "a2", EntryCode: "K3"},
		{ActionID: "a3", EntryCode: "K12"},
	})

	assert.Equal(t, [][3]string{{"task-1", "a1", "K12"}, {"task-1", "a2", "K3"}}, recorded)

	assert.Equal(t, []*corpus.CitationSnapshot{version, nil}, snapshots)

	// 一条记不上，其余照记
	recorded = nil
	failing = true
	a.recordAdoptions(context.Background(), []string{"a1", "a2"}, []Adoption{{ActionID: "a1", EntryCode: "K12"}, {ActionID: "a2", EntryCode: "K3"}})
	assert.Len(t, recorded, 2)

	// 没有装配知识库：不记
	recorded = nil
	(&Agent{taskID: "task-1", logger: zerolog.Nop()}).recordAdoptions(context.Background(), []string{"a1"}, []Adoption{{ActionID: "a1", EntryCode: "K12"}})
	assert.Empty(t, recorded)
}

// 提案上的 knowledge 是可选字段：不写与写成空一样。
func TestParseActions_KnowledgeIsOptional(t *testing.T) {
	var p struct {
		Actions []ActionProposal `json:"actions"`
	}
	require.NoError(t, json.Unmarshal([]byte(`{"actions":[{"instruction":"甲"},{"instruction":"乙","knowledge":[]},{"instruction":"丙","knowledge":["K12"]}]}`), &p))
	require.Len(t, p.Actions, 3)
	assert.Empty(t, p.Actions[0].Knowledge)
	assert.Empty(t, p.Actions[1].Knowledge)
	assert.True(t, slices.Equal([]string{"K12"}, p.Actions[2].Knowledge))
}
