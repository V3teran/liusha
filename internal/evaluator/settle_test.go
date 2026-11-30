package evaluator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
)

// raceGraph 模拟并行的另一轮验证：第一次建结果时，同一主张的结果刚被别人建出。
type raceGraph struct {
	*fakeGraphStore
	raced bool
}

func (g *raceGraph) SettleHypothesis(ctx context.Context, st explorationgraph.HypothesisSettlement) error {
	if st.Result != nil && !g.raced {
		g.raced = true
		g.nodes = append(g.nodes, existingResult("res-race", "同一主张", metadataFingerprint(st.Result.Metadata)))
		return &explorationgraph.ResultExistsError{ID: "res-race"}
	}
	return g.fakeGraphStore.SettleHypothesis(ctx, st)
}

func metadataFingerprint(meta json.RawMessage) string {
	var m map[string]string
	_ = json.Unmarshal(meta, &m)
	return m[claimFingerprintMetadataKey]
}

// 两轮验证判定时都还没有这条主张，各自要建结果：落定时晚到的一方折叠为先到者的佐证，
// 不建第二条结果。
func TestPromote_ConcurrentSameClaimFoldsIntoWinner(t *testing.T) {
	w := &raceGraph{fakeGraphStore: &fakeGraphStore{}}
	sink := &fakeClaimSink{}
	judge := stubJudge{verdict: VerdictConfirmed}
	judge.fingerprint = json.RawMessage(`{"class":"sqli","target":"GET http://t/items","point":"id"}`)
	node, err := gateWith(w, fakeReplayer{res: Result{Evidence: json.RawMessage(`{"assert_passed":true}`)}}, sink).
		WithJudge(judge).Promote(context.Background(), baseClaim())
	if err != nil {
		t.Fatalf("Promote: %v", err)
	}
	if node == nil || node.ID != "res-race" {
		t.Fatalf("应折叠到先建出的结果，得 %+v", node)
	}
	if len(w.nodes) != 1 {
		t.Fatalf("不得建第二条结果: %d", len(w.nodes))
	}
	var ev struct {
		DuplicateOf string `json:"duplicate_of"`
		Basis       string `json:"duplicate_basis"`
	}
	if len(w.verifications) != 1 || json.Unmarshal(w.verifications[0].Evidence, &ev) != nil ||
		ev.DuplicateOf != "res-race" || ev.Basis != duplicateBasisFingerprint {
		t.Fatalf("审计应记下折叠归属: %+v", w.verifications)
	}
}

// 假设已被另一轮落定：本轮的结论作废，不发事件、不当失败。
func TestAgent_SettledByAnotherRoundIsNoop(t *testing.T) {
	w := &fakeGraphStore{settleErr: explorationgraph.ErrHypothesisSettled}
	gate := gateWith(w, fakeReplayer{res: Result{Evidence: json.RawMessage(`{"assert_passed":true}`)}}, &fakeClaimSink{}).
		WithJudge(stubJudge{verdict: VerdictConfirmed})
	b := bus.New(context.Background())
	sub := b.SubscribeTask("asg-1")
	a := NewAgent(AgentConfig{TaskID: "asg-1", Gate: gate, EventBus: b, Graph: explorationgraph.NewMemoryStore(), Logger: zerolog.New(io.Discard)})
	if err := a.verifyObservation(context.Background(), "node-source", baseClaim()); err != nil {
		t.Fatalf("已被落定不是失败: %v", err)
	}
	select {
	case ev := <-sub.Events():
		t.Fatalf("不应发事件: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

// 出圈与另一轮的结论赛跑：假设已被坐实时，出圈不改写它、不发证伪事件。
func TestRecordVerifyFailure_ExhaustionDoesNotOverrideSettled(t *testing.T) {
	g := explorationgraph.NewMemoryStore()
	b := bus.New(context.Background())
	sub := b.SubscribeTask("t1")
	a := NewAgent(AgentConfig{TaskID: "t1", EventBus: b, Graph: g, Logger: zerolog.New(io.Discard)})
	confirmed := explorationgraph.VerificationConfirmed
	if _, err := g.CreateNode(context.Background(), explorationgraph.Node{ID: "obs-s", TaskID: "t1", Kind: core.KindObservation,
		Content: json.RawMessage(`{"statement":"S"}`), VerificationStatus: &confirmed}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxVerifyAttempts; i++ {
		a.recordVerifyFailure(context.Background(), "obs-s", Claim{TaskID: "t1", NodeID: "obs-s"}, errors.New("复放失败"))
	}
	n, err := g.GetNode(context.Background(), "obs-s")
	if err != nil {
		t.Fatal(err)
	}
	if !n.HasVerificationStatus(explorationgraph.VerificationConfirmed) || n.RefuteReason() != "" {
		t.Fatalf("已坐实的假设不得被出圈改写: %+v", n)
	}
	select {
	case ev := <-sub.Events():
		t.Fatalf("不应发证伪事件: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

// 沿用既有结论：审计记下沿用了哪条假设的结论与折叠到的结果，坐实事件指向那条结果。
func TestAgent_AdoptedVerdictIsTraceable(t *testing.T) {
	w := &fakeGraphStore{}
	gate := gateWith(w, fakeReplayer{res: Result{Evidence: json.RawMessage(`{"assert_passed":true}`)}}, &fakeClaimSink{}).
		WithJudge(stubJudge{verdict: VerdictConfirmed})
	g := explorationgraph.NewMemoryStore()
	b := bus.New(context.Background())
	a := NewAgent(AgentConfig{TaskID: "t-tr", Gate: gate, EventBus: b, Graph: g, Logger: zerolog.New(io.Discard)})
	for _, id := range []string{"obs-1", "obs-2"} {
		if _, err := g.CreateNode(context.Background(), explorationgraph.Node{ID: id, TaskID: "t-tr", Kind: core.KindObservation,
			Content: json.RawMessage(`{"statement":"same"}`), VerificationStatus: pendingStatus()}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(id string) Claim { c := baseClaim(); c.TaskID, c.NodeID = "t-tr", id; return c }
	if err := a.verifyObservation(context.Background(), "obs-1", claim("obs-1")); err != nil {
		t.Fatal(err)
	}
	resultID := w.nodes[0].ID
	sub := b.SubscribeTask("t-tr")
	if err := a.verifyObservation(context.Background(), "obs-2", claim("obs-2")); err != nil {
		t.Fatal(err)
	}
	vers, err := g.ListVerificationsByTask(context.Background(), "t-tr", 10)
	if err != nil || len(vers) != 1 {
		t.Fatalf("沿用应留一条审计: %v %+v", err, vers)
	}
	var ev map[string]any
	_ = json.Unmarshal(vers[0].Evidence, &ev)
	if vers[0].NodeID != "obs-2" || ev["adopted_from"] != "obs-1" || ev["duplicate_of"] != resultID {
		t.Fatalf("审计应追溯到沿用的依据: %s", vers[0].Evidence)
	}
	select {
	case e := <-sub.Events():
		if e.Type != bus.EventVerificationPassed || e.Payload["node_id"] != resultID {
			t.Fatalf("坐实事件应指向结果节点: %+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("应发坐实事件")
	}
}
