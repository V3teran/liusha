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
	graph := explorationgraph.NewMemoryStore()
	if _, err := graph.CreateNode(context.Background(), explorationgraph.Node{
		ID: "node-source", TaskID: "asg-1", Kind: core.KindObservation, Content: json.RawMessage(`{"statement":"s"}`),
		VerificationStatus: pendingStatus(),
	}); err != nil {
		t.Fatal(err)
	}
	a := NewAgent(AgentConfig{AgentRunID: "run-1", TaskID: "asg-1", Gate: gate, EventBus: b, Graph: graph, Logger: zerolog.New(io.Discard)})
	if err := verifyClaimed(a, "node-source", baseClaim()); err != nil {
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
	a := NewAgent(AgentConfig{AgentRunID: "run-1", TaskID: "t1", EventBus: b, Graph: g, Logger: zerolog.New(io.Discard)})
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
	g := explorationgraph.NewMemoryStore()
	gate := gateWith(g, fakeReplayer{res: Result{Evidence: json.RawMessage(`{"assert_passed":true}`)}}, &fakeClaimSink{}).
		WithJudge(stubJudge{verdict: VerdictConfirmed})
	b := bus.New(context.Background())
	a := NewAgent(AgentConfig{AgentRunID: "run-1", TaskID: "t-tr", Gate: gate, EventBus: b, Graph: g, Logger: zerolog.New(io.Discard)})
	for _, id := range []string{"obs-1", "obs-2"} {
		if _, err := g.CreateNode(context.Background(), explorationgraph.Node{ID: id, TaskID: "t-tr", Kind: core.KindObservation,
			Content: json.RawMessage(`{"statement":"same"}`), VerificationStatus: pendingStatus()}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(id string) Claim { c := baseClaim(); c.TaskID, c.NodeID = "t-tr", id; return c }
	if err := verifyClaimed(a, "obs-1", claim("obs-1")); err != nil {
		t.Fatal(err)
	}
	results, err := g.ListResults(context.Background(), "t-tr")
	if err != nil || len(results) != 1 {
		t.Fatalf("首次坐实应建一条结果: %v %+v", err, results)
	}
	resultID := results[0].ID
	sub := b.SubscribeTask("t-tr")
	if err := verifyClaimed(a, "obs-2", claim("obs-2")); err != nil {
		t.Fatal(err)
	}
	v, ok, err := g.LatestVerificationOf(context.Background(), "t-tr", "obs-2", explorationgraph.VerificationConfirmed)
	if err != nil || !ok {
		t.Fatalf("沿用应留一条审计: %v %v", ok, err)
	}
	var ev map[string]any
	_ = json.Unmarshal(v.Evidence, &ev)
	if ev["adopted_from"] != "obs-1" || ev["duplicate_of"] != resultID {
		t.Fatalf("审计应追溯到沿用的依据: %s", v.Evidence)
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

// 不可沿用的结论（证据没拿到）不写验证键：同一「假设+配方」再次进门照常重验，
// 一次限流或宕机不会永久判死真实的主张。
func TestAgent_NotReproducibleIsNotAdopted(t *testing.T) {
	g := explorationgraph.NewMemoryStore()
	judged := 0
	gate := gateWith(g, fakeReplayer{res: Result{Evidence: json.RawMessage(`{"assert_passed":true}`)}}, &fakeClaimSink{}).
		WithJudge(judgeFunc(func(context.Context, JudgeInput) (Verdict, error) {
			judged++
			return Verdict{Verdict: VerdictRefuted, RefuteReason: explorationgraph.RefuteNotReproducible, Reasoning: "目标限流"}, nil
		}))
	a := NewAgent(AgentConfig{AgentRunID: "run-1", TaskID: "t-nr", Gate: gate, EventBus: bus.New(context.Background()), Graph: g, Logger: zerolog.New(io.Discard)})
	for _, id := range []string{"obs-1", "obs-2"} {
		if _, err := g.CreateNode(context.Background(), explorationgraph.Node{ID: id, TaskID: "t-nr", Kind: core.KindObservation,
			Content: json.RawMessage(`{"statement":"same"}`), VerificationStatus: pendingStatus()}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(id string) Claim { c := baseClaim(); c.TaskID, c.NodeID = "t-nr", id; return c }
	for _, id := range []string{"obs-1", "obs-2"} {
		if err := verifyClaimed(a, id, claim(id)); err != nil {
			t.Fatal(err)
		}
	}
	if judged != 2 {
		t.Fatalf("证据没拿到的证伪不得沿用，应重新判定: judged=%d", judged)
	}
	n, err := g.GetNode(context.Background(), "obs-1")
	if err != nil {
		t.Fatal(err)
	}
	if n.ClaimHash != "" {
		t.Fatalf("不可沿用的结论不应写验证键: %q", n.ClaimHash)
	}
}

// 沿用的来源是一条折叠为既有结果佐证的假设（它自己没建结果）：结果取它审计里的 duplicate_of，
// 坐实事件照样指向那条结果。
func TestAgent_AdoptFromFoldedHypothesisPointsToExistingResult(t *testing.T) {
	g := explorationgraph.NewMemoryStore()
	fp := json.RawMessage(`{"class":"weak_config","target":"GET http://t.local:8080/admin/","point":"name"}`)
	gate := gateWith(g, fakeReplayer{res: Result{Evidence: json.RawMessage(`{"assert_passed":true}`)}}, &fakeClaimSink{}).
		WithJudge(stubJudge{verdict: VerdictConfirmed, fingerprint: fp})
	b := bus.New(context.Background())
	a := NewAgent(AgentConfig{AgentRunID: "run-1", TaskID: "t-fold", Gate: gate, EventBus: b, Graph: g, Logger: zerolog.New(io.Discard)})
	statements := map[string]string{"obs-a": "首次的说法", "obs-b": "换个说法", "obs-c": "换个说法"}
	for _, id := range []string{"obs-a", "obs-b", "obs-c"} {
		if _, err := g.CreateNode(context.Background(), explorationgraph.Node{ID: id, TaskID: "t-fold", Kind: core.KindObservation,
			Content: json.RawMessage(`{"statement":"` + statements[id] + `"}`), VerificationStatus: pendingStatus()}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(id string) Claim {
		c := baseClaim()
		c.TaskID, c.NodeID = "t-fold", id
		c.Content = json.RawMessage(`{"statement":"` + statements[id] + `"}`)
		return c
	}
	for _, id := range []string{"obs-a", "obs-b"} {
		if err := verifyClaimed(a, id, claim(id)); err != nil {
			t.Fatal(err)
		}
	}
	results, err := g.ListResults(context.Background(), "t-fold")
	if err != nil || len(results) != 1 {
		t.Fatalf("同指纹只应有一条结果: %v %+v", err, results)
	}
	sub := b.SubscribeTask("t-fold")
	if err := verifyClaimed(a, "obs-c", claim("obs-c")); err != nil {
		t.Fatal(err)
	}
	v, ok, err := g.LatestVerificationOf(context.Background(), "t-fold", "obs-c", explorationgraph.VerificationConfirmed)
	if err != nil || !ok {
		t.Fatalf("obs-c 应沿用并留审计: %v %v", ok, err)
	}
	var ev map[string]any
	_ = json.Unmarshal(v.Evidence, &ev)
	if ev["adopted_from"] != "obs-b" || ev["duplicate_of"] != results[0].ID {
		t.Fatalf("沿用折叠假设的结论应指向既有结果: %s", v.Evidence)
	}
	select {
	case e := <-sub.Events():
		if e.Type != bus.EventVerificationPassed || e.Payload["node_id"] != results[0].ID {
			t.Fatalf("坐实事件应指向既有结果: %+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("应发坐实事件")
	}
}
