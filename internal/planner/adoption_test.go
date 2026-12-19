package planner

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/registry"
)

// knowledgeSearchStub 是一条会返回知识编号的 corpus_search：结果按真实工具的写法排版。
type knowledgeSearchStub struct {
	stubTool
	output string
}

func (s *knowledgeSearchStub) Execute(context.Context, json.RawMessage) (registry.ToolResult, error) {
	return registry.ToolResult{Output: s.output}, nil
}

func draftWithID(id string) explorationgraph.ActionDraft {
	return explorationgraph.ActionDraft{Node: explorationgraph.Node{ID: id, Kind: core.KindAction}}
}

// 检索结果里出现过的知识编号被记下：每条结果的标题行（`## [K12] 标题`）是唯一的出处。
func TestPlanTools_RecordsTheKnowledgeSeenInSearchResults(t *testing.T) {
	search := &knowledgeSearchStub{stubTool: stubTool{name: "corpus_search"},
		output: "检索方式：语义相关度\n\n## [K12] 显眼位置的串先当诱饵\n来源：任务沉淀\n正文\n\n## [K3] 基线\n来源：人工编写\n正文"}
	e := NewEngine(nil, zerolog.Nop()).WithExtraTools([]registry.Tool{search})

	var tool registry.Tool
	for _, t := range e.planTools(nil, []string{"*"}, 0) {
		if t.Name() == "corpus_search" {
			tool = t
		}
	}
	require.NotNil(t, tool)
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"诱饵"}`))
	require.NoError(t, err)

	assert.Equal(t, search.output, out.Output, "记录不打扰检索本身：结果原样交回")
	assert.True(t, e.searchedKnowledge["K12"])
	assert.True(t, e.searchedKnowledge["K3"])
	assert.False(t, e.searchedKnowledge["K1"], "正文里没有的编号不算")
	assert.Equal(t, []string{"诱饵"}, e.knowledgeQueries, "查询文本照旧记下")
}

// 检索失败（错误交还、没有结果）时没有编号可记。
func TestPlanTools_NoKnowledgeRecordedWhenSearchFails(t *testing.T) {
	for _, stub := range []*knowledgeSearchStub{
		{stubTool: stubTool{name: "corpus_search"}, output: "检索方式：字面匹配\n\n未找到相关知识条目。"},
		{stubTool: stubTool{name: "corpus_search"}},
	} {
		e := NewEngine(nil, zerolog.Nop()).WithExtraTools([]registry.Tool{stub})
		for _, tool := range e.planTools(nil, []string{"*"}, 0) {
			if tool.Name() == "corpus_search" {
				_, _ = tool.Execute(context.Background(), json.RawMessage(`{"query":"诱饵"}`))
			}
		}
		assert.Empty(t, e.searchedKnowledge)
	}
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
	failing := false
	a := &Agent{taskID: "task-1", logger: zerolog.Nop(), recordAdoption: func(_ context.Context, taskID, actionID, code string) error {
		recorded = append(recorded, [3]string{taskID, actionID, code})
		if failing {
			return assert.AnError
		}
		return nil
	}}

	a.recordAdoptions(context.Background(), []string{"a1", "a2"}, []Adoption{
		{ActionID: "a1", EntryCode: "K12"},
		{ActionID: "a2", EntryCode: "K3"},
		{ActionID: "a3", EntryCode: "K12"},
	})

	assert.Equal(t, [][3]string{{"task-1", "a1", "K12"}, {"task-1", "a2", "K3"}}, recorded)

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
