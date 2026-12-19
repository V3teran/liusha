package distill

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/corpus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// fakeLedger 是采用回执的内存假实现：记下每次落定收到的结局。
type fakeLedger struct {
	adoptions []corpus.Adoption
	settled   []map[string]corpus.AdoptionOutcome
	err       error
}

func (f *fakeLedger) AdoptionsOfTask(context.Context, string) ([]corpus.Adoption, error) {
	return f.adoptions, f.err
}

func (f *fakeLedger) SettleAdoptions(_ context.Context, _ string, outcomes map[string]corpus.AdoptionOutcome) error {
	f.settled = append(f.settled, outcomes)
	return nil
}

func adoption(actionID string, settled bool) corpus.Adoption {
	a := corpus.Adoption{EntrySeq: 12, EntryTitle: "显眼位置的串先当诱饵", TaskID: "t", ActionID: actionID,
		Instruction: "照 K12 的做法：" + actionID, Outcome: corpus.AdoptionUnresolved, AdoptedAt: time.Unix(1700000000, 0)}
	if settled {
		at := time.Unix(1700000100, 0)
		a.Outcome, a.SettledAt = corpus.AdoptionFailed, &at
	}
	return a
}

// adoptionGraph 造一个任务的动作：做成的、失败的、白做的、被人否决的、还在途的，各有一条采用；
// 另有一个早就落定过的（不再改写）和一个没被采用过的。
func adoptionGraph(t *testing.T) *explorationgraph.Store {
	t.Helper()
	ctx := context.Background()
	g := explorationgraph.NewMemoryStore()
	state := func(s explorationgraph.State) *explorationgraph.State { return &s }
	for _, n := range []explorationgraph.Node{
		{ID: "a-yield", Kind: core.KindAction, State: state(explorationgraph.StateCompleted)},
		{ID: "a-fail", Kind: core.KindAction, State: state(explorationgraph.StateFailed)},
		{ID: "a-empty", Kind: core.KindAction, State: state(explorationgraph.StateCompleted)},
		{ID: "a-vetoed", Kind: core.KindAction, State: state(explorationgraph.StateOpen)},
		{ID: "a-running", Kind: core.KindAction, State: state(explorationgraph.StateRunning)},
		{ID: "a-settled", Kind: core.KindAction, State: state(explorationgraph.StateCompleted)},
		{ID: "a-unadopted", Kind: core.KindAction, State: state(explorationgraph.StateCompleted)},
		{ID: "o-1", Kind: core.KindObservation, Content: json.RawMessage(`{"category":"entity","statement":"发现登录页"}`)},
		{ID: "o-2", Kind: core.KindObservation, Content: json.RawMessage(`{"category":"entity","statement":"发现后台"}`)},
		{ID: "o-3", Kind: core.KindObservation, Content: json.RawMessage(`{"category":"entity","statement":"发现接口"}`)},
	} {
		n.TaskID = "t"
		if n.Content == nil {
			n.Content = json.RawMessage(`{"instruction":"` + n.ID[2:] + `"}`)
		}
		var edges []explorationgraph.Edge
		switch n.ID { // a-yield、a-settled、a-unadopted 做完且有产出；a-empty 做完没有任何产出
		case "o-1":
			edges = append(edges, explorationgraph.Edge{TaskID: "t", SrcID: "a-yield", Rel: explorationgraph.RelGenerates, DstID: n.ID})
		case "o-2":
			edges = append(edges, explorationgraph.Edge{TaskID: "t", SrcID: "a-settled", Rel: explorationgraph.RelGenerates, DstID: n.ID})
		case "o-3":
			edges = append(edges, explorationgraph.Edge{TaskID: "t", SrcID: "a-unadopted", Rel: explorationgraph.RelGenerates, DstID: n.ID})
		}
		require.NoError(t, g.CreateNodeWithEdges(ctx, n, edges))
	}
	ok, err := g.RejectAction(ctx, "t", "a-vetoed", explorationgraph.SourceUser, explorationgraph.RejectStep, "这一步不用做")
	require.NoError(t, err)
	require.True(t, ok)
	return g
}

// 照它做的动作做完且有产出的采用落成「做成」，付出过代价的落成「没做成」；被人否决的、还在途的
// 没有可判的结局，保持未了；已经落定的不再改写；没被采用的动作不在其中。
func TestSettleAdoptions_OutcomesFollowTheActions(t *testing.T) {
	ledger := &fakeLedger{adoptions: []corpus.Adoption{
		adoption("a-yield", false), adoption("a-fail", false), adoption("a-empty", false),
		adoption("a-vetoed", false), adoption("a-running", false), adoption("a-settled", true),
	}}
	s := &Service{graph: adoptionGraph(t), adoptions: ledger, logger: zerolog.Nop()}

	require.NoError(t, s.SettleAdoptions(context.Background(), "t"))

	require.Len(t, ledger.settled, 1)
	assert.Equal(t, map[string]corpus.AdoptionOutcome{
		"a-yield": corpus.AdoptionSucceeded,
		"a-fail":  corpus.AdoptionFailed,
		"a-empty": corpus.AdoptionFailed,
	}, ledger.settled[0])
}

// 没有未了的采用就不写；没有装配知识库时什么都不做；读不到采用记录是错误（调用方记日志）。
func TestSettleAdoptions_NothingToDo(t *testing.T) {
	ctx := context.Background()
	ledger := &fakeLedger{adoptions: []corpus.Adoption{adoption("a-fail", true)}}
	require.NoError(t, (&Service{graph: adoptionGraph(t), adoptions: ledger, logger: zerolog.Nop()}).SettleAdoptions(ctx, "t"))
	assert.Empty(t, ledger.settled, "都已落定：不写")

	var none *fakeLedger
	require.NoError(t, (&Service{graph: explorationgraph.NewMemoryStore(), logger: zerolog.Nop()}).SettleAdoptions(ctx, "t"))
	assert.Nil(t, none)

	ledger = &fakeLedger{err: errors.New("库连不上")}
	err := (&Service{graph: explorationgraph.NewMemoryStore(), adoptions: ledger, logger: zerolog.Nop()}).SettleAdoptions(ctx, "t")
	require.ErrorIs(t, err, ledger.err)
	assert.Contains(t, err.Error(), "读取采用记录")
}

// 材料列出本任务采用过的知识与它的结局：照它做却没做成的排在弯路里，做成的排在有产出的动作之后；
// 没做完、被人否决的没检验到它，不写。没有装配知识库时没有这一桶。
func TestCollect_ListsAdoptedKnowledgeWithItsOutcome(t *testing.T) {
	ledger := &fakeLedger{adoptions: []corpus.Adoption{
		adoption("a-yield", false), adoption("a-fail", false), adoption("a-empty", false),
		adoption("a-vetoed", false), adoption("a-running", false), adoption("a-settled", true),
	}}
	s := &Service{graph: adoptionGraph(t), adoptions: ledger, logger: zerolog.Nop()}

	ms, err := s.collect(context.Background(), "t")
	require.NoError(t, err)
	got := strings.Join(texts(ms), "\n")

	assert.Contains(t, got, "|true|采用的知识 K12「显眼位置的串先当诱饵」：没做成（照它做的动作：照 K12 的做法：a-fail）")
	assert.Contains(t, got, "|true|采用的知识 K12「显眼位置的串先当诱饵」：没做成（照它做的动作：照 K12 的做法：a-empty）",
		"做完却没有任何产出同样是没做成")
	assert.Contains(t, got, "|false|采用的知识 K12「显眼位置的串先当诱饵」：做成（照它做的动作：照 K12 的做法：a-settled）",
		"材料按图上当下的结局写（与落定同一套归类），不读回执里存着的结局")
	assert.Contains(t, got, "|false|采用的知识 K12「显眼位置的串先当诱饵」：做成（照它做的动作：照 K12 的做法：a-yield）")
	for _, absent := range []string{"a-vetoed", "a-running"} {
		assert.NotContains(t, got, absent)
	}

	none := &Service{graph: adoptionGraph(t), logger: zerolog.Nop()}
	ms, err = none.collect(context.Background(), "t")
	require.NoError(t, err)
	assert.NotContains(t, strings.Join(texts(ms), "\n"), "采用的知识")
}

func TestAdoptionText_OnlyVerdictsThatTestTheKnowledge(t *testing.T) {
	a := adoption("a", false)
	assert.Equal(t, "采用的知识 K12「显眼位置的串先当诱饵」：做成（照它做的动作：照 K12 的做法：a）", adoptionText(a, standingYielded))
	assert.Equal(t, "采用的知识 K12「显眼位置的串先当诱饵」：没做成（照它做的动作：照 K12 的做法：a）", adoptionText(a, standingFailed))
	assert.Empty(t, adoptionText(a, standingRefused))
	assert.Empty(t, adoptionText(a, standingUnsettled))
	assert.Empty(t, adoptionText(a, 0), "动作不在图上（没有归类）")
}
