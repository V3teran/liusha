//go:build integration

package planner

import (
	"encoding/json"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/tools"
)

func TestPlanTools_CorpusSearchRetainsOnlyReturnedVersions(t *testing.T) {
	ctx := t.Context()
	kb := corpus.NewService(corpus.NewStore(dbtest.NewPgPool(t)), corpus.StaticModels(corpus.Models{}), nil, zerolog.Nop())
	entry, err := kb.Create(ctx, corpus.Draft{Title: "年度报表", Content: "按自然年统计。\n分地区汇总。", Source: corpus.SourceExpert})
	require.NoError(t, err)
	names := []string{"corpus_search"}
	built := tools.BuildTools(tools.Deps{Corpus: kb}, names)
	require.Len(t, built, 1)
	e := NewEngine(nil, zerolog.Nop()).WithExtraTools([]registry.Tool{registry.New().WrapTool(built[0])})
	tool := e.planTools(nil, names, 0)[0]
	args := json.RawMessage(`{"query":"年度报表"}`)
	plain, err := built[0].Execute(ctx, args)
	require.NoError(t, err)
	out, err := tool.Execute(ctx, args)
	require.NoError(t, err)
	require.Empty(t, out.Error)
	assert.Equal(t, plain, out, "旁路不改变交给模型的结果")
	updated := "改为按财政年度统计。"
	_, err = kb.Update(ctx, entry.ID, corpus.Patch{Content: &updated})
	require.NoError(t, err)
	refs := e.adoptionsOf([]ActionProposal{{Knowledge: []string{entry.Code()}}}, []explorationgraph.ActionDraft{draftWithID("a")})
	require.Len(t, refs, 1)
	assert.Equal(t, &corpus.CitationSnapshot{Title: entry.Title, Content: entry.Content, Source: entry.Source, UpdatedAt: entry.UpdatedAt}, refs[0].Snapshot)
}
