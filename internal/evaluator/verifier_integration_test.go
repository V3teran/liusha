//go:build integration

package evaluator_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/V3teran/liusha/internal/dbtest"
	"github.com/V3teran/liusha/internal/evaluator"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/google/uuid"
)

// gateWith 构造带 stub 域复现通道的晋升门。
func gateWith(graph *explorationgraph.Store, r evaluator.Replayer, sink evaluator.ClaimSink) *evaluator.PromotionGate {
	return evaluator.New(graph, sink).WithReplayer("stub", r)
}

// stubReplayer 按预设结论回应复现——集成测试只评估"门 + 真 store"咬合，不测真实复现。
type stubReplayer struct{ res evaluator.Result }

func (s stubReplayer) Replay(context.Context, json.RawMessage) (evaluator.Result, error) {
	return s.res, nil
}

func (s stubReplayer) Operations(json.RawMessage) ([]registry.Operation, error) {
	return []registry.Operation{{Tool: "http_request", Fields: map[string]string{"url": "http://t.local/"}}}, nil
}

// verdictJudge 固定判定（集成测试只测 store 咬合，语义判定由单测覆盖）。
type verdictJudge struct{ verdict string }

func (j verdictJudge) Judge(context.Context, evaluator.JudgeInput) (evaluator.Verdict, error) {
	return evaluator.Verdict{Verdict: j.verdict, Reasoning: "集成测试固定判定"}, nil
}

// TestEvaluator_PromoteAgainstRealStore 用真 explorationgraph.Store 跑晋升门，证明：
//   - 坐实 → exploration_verification 落 confirmed + Result 节点晋升；
//   - 证伪 → exploration_verification 落 refuted 留档，exploration_node 不新增。
func TestEvaluator_PromoteAgainstRealStore(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	store := explorationgraph.NewStore(pool)

	const taskID = "eeeeeee1-eeee-4eee-8eee-eeeeeeeeeeee"
	dbtest.SeedTask(t, pool, taskID)
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM exploration_node WHERE task_id=$1`, taskID)
		_, _ = pool.Exec(ctx, `DELETE FROM exploration_verification WHERE task_id=$1`, taskID)
	}()

	pending := explorationgraph.VerificationPending
	mkClaim := func(loc string) evaluator.Claim {
		// 晋升门落 observation → result 溯源边 + 审计链 node_id：假设节点必须真实在图，
		// 且 ID 是合法 uuid（exploration_verification.node_id 为 uuid 列）。
		hypID := uuid.New().String()
		if _, err := store.CreateNode(ctx, explorationgraph.Node{
			ID:                 hypID,
			TaskID:             taskID,
			Kind:               core.KindObservation,
			Content:            json.RawMessage(`{"statement":"SQLi at ` + loc + `","repro":{}}`),
			VerificationStatus: &pending,
		}); err != nil {
			t.Fatalf("预建假设节点失败: %v", err)
		}
		// 评估者先认领（pending→verifying），结论只落在仍由它认领的假设上
		if ok, err := store.ClaimHypothesis(ctx, taskID, hypID, "run-1"); err != nil || !ok {
			t.Fatalf("认领假设失败: ok=%v err=%v", ok, err)
		}
		return evaluator.Claim{
			TaskID:    taskID,
			NodeID:    hypID,
			ClaimedBy: "run-1",
			Repro:     json.RawMessage(`{"kind":"stub","recipe":{"request":{"method":"GET","url":"http://` + loc + `/api?id=1","headers":{},"body":""}},"assert":{"body_contains":["leaked"]}}`),
			Content:   json.RawMessage(`{"severity":"high","host":"` + loc + `","statement":"SQLi at ` + loc + `"}`),
			Priority:  "high",
		}
	}

	// 坐实：应晋升 result 节点。
	confirmed := gateWith(store, stubReplayer{res: evaluator.Result{
		Evidence: json.RawMessage(`{"poc":"' OR 1=1--"}`), DurationMs: 88,
	}}, nil).WithJudge(verdictJudge{verdict: evaluator.VerdictConfirmed})
	node, err := confirmed.Promote(ctx, mkClaim("t.local"))
	if err != nil {
		t.Fatalf("坐实 Promote: %v", err)
	}
	if node == nil || node.Kind != core.KindResult {
		t.Fatalf("应晋升为 result 节点, got %+v", node)
	}

	// 证伪：不进图，但 exploration_verification 留 refuted 档。
	refuted := gateWith(store, stubReplayer{res: evaluator.Result{
		Evidence: json.RawMessage(`{"reason":"no repro"}`),
	}}, nil).WithJudge(verdictJudge{verdict: evaluator.VerdictRefuted})
	rNode, err := refuted.Promote(ctx, mkClaim("safe.local"))
	if err != nil {
		t.Fatalf("证伪 Promote 不应报错: %v", err)
	}
	if rNode != nil {
		t.Errorf("证伪不应进图, got %+v", rNode)
	}

	// 回读：图里只有 1 个坐实节点（证伪的没进）；verification 有 2 条（含 refuted 留档）。
	nodes, err := store.ListNodesByKind(ctx, taskID, core.KindResult)
	if err != nil {
		t.Fatalf("ListNodesByKind: %v", err)
	}
	if len(nodes) != 1 {
		t.Fatalf("图应只有 1 个坐实节点, got %d", len(nodes))
	}

	var verCount int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM exploration_verification WHERE task_id=$1`, taskID).Scan(&verCount); err != nil {
		t.Fatalf("查 verification 数: %v", err)
	}
	if verCount != 2 {
		t.Errorf("应有 2 条 verification（坐实+证伪留档）, got %d", verCount)
	}
}

// replayJudgeITest 判定前自主复放一次（模拟 RouterJudge 的 repro_replay）。
type replayJudgeITest struct{ verdict string }

func (j replayJudgeITest) Judge(_ context.Context, in evaluator.JudgeInput) (evaluator.Verdict, error) {
	_, _ = in.Replay(context.Background())
	return evaluator.Verdict{Verdict: j.verdict, Reasoning: "集成测试复放后判定"}, nil
}

// TestEvaluator_WritesOnlyResultNodes 真 store 下锁定图的写权限不变式：
// evaluator 对图的唯一写入是晋升 result 节点——confirmed 恰 1 个 result、零 observation；
// refuted 零节点。复放审计全在 exploration_verification.evidence.replays。
func TestEvaluator_WritesOnlyResultNodes(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewPgPool(t)
	store := explorationgraph.NewStore(pool)

	const taskID = "eeeeeee2-eeee-4eee-8eee-eeeeeeeeeeee"
	dbtest.SeedTask(t, pool, taskID)
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM exploration_node WHERE task_id=$1`, taskID)
		_, _ = pool.Exec(ctx, `DELETE FROM exploration_verification WHERE task_id=$1`, taskID)
	}()

	pending := explorationgraph.VerificationPending
	promote := func(verdict string) (*explorationgraph.Node, error) {
		v := gateWith(store, stubReplayer{res: evaluator.Result{
			Evidence: json.RawMessage(`{"url":"http://t.local/x"}`), DurationMs: 5,
		}}, nil).WithJudge(replayJudgeITest{verdict: verdict})

		// 晋升门会落 observation → result 溯源边：被验证的假设节点必须真实在图
		hypID := uuid.New().String()
		if _, err := store.CreateNode(ctx, explorationgraph.Node{
			ID:                 hypID,
			TaskID:             taskID,
			Kind:               core.KindObservation,
			Content:            json.RawMessage(`{"statement":"s","repro":{}}`),
			VerificationStatus: &pending,
		}); err != nil {
			return nil, err
		}
		// 评估者先认领（pending→verifying），结论只落在仍由它认领的假设上
		if ok, err := store.ClaimHypothesis(ctx, taskID, hypID, "run-1"); err != nil || !ok {
			return nil, errors.New("认领假设失败：假设已不在待验证")
		}

		return v.Promote(ctx, evaluator.Claim{
			TaskID: taskID, NodeID: hypID,
			ClaimedBy: "run-1",
			Repro:     json.RawMessage(`{"kind":"stub","recipe":{"request":{"method":"GET","url":"http://t.local/x","headers":{},"body":""}},"assert":{"body_contains":["y"]}}`),
			Content:   json.RawMessage(`{"statement":"s","severity":"high"}`),
		})
	}

	// 坐实：evaluator 恰好写 1 个 result 节点（测试预建的假设 observation 不算——那是 executor 的写权）。
	node, err := promote(evaluator.VerdictConfirmed)
	if err != nil {
		t.Fatalf("坐实 Promote: %v", err)
	}
	if node == nil || node.ID == "" {
		t.Fatal("坐实应返回晋升节点")
	}
	var kinds []string
	if err := pool.QueryRow(ctx,
		`SELECT array_agg(kind ORDER BY created_at) FROM exploration_node WHERE task_id=$1`, taskID).Scan(&kinds); err != nil {
		t.Fatalf("查节点: %v", err)
	}
	if len(kinds) != 2 || kinds[0] != "observation" || kinds[1] != "result" {
		t.Errorf("坐实后应只有假设 observation（executor 写）+ 晋升 result（evaluator 写）, got %v", kinds)
	}

	// 晋升溯源边：observation → result（generates），result 不是图孤儿。
	var edgeCount int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM exploration_edge
		WHERE task_id=$1 AND src_id = (SELECT id FROM exploration_node WHERE task_id=$1 AND kind='observation' ORDER BY created_at LIMIT 1)
		  AND dst_id = $2 AND rel='generates'`, taskID, node.ID).Scan(&edgeCount); err != nil {
		t.Fatalf("查溯源边: %v", err)
	}
	if edgeCount != 1 {
		t.Errorf("晋升应落 observation → result 的 generates 溯源边, got %d", edgeCount)
	}

	// 审计链：2 条 verification（坐实+证伪），各含 2 次重放（预跑+判定复放）。
	if _, err := promote(evaluator.VerdictRefuted); err != nil {
		t.Fatalf("证伪 Promote 不应报错: %v", err)
	}
	var refutedNodes int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM exploration_node WHERE task_id=$1`, taskID).Scan(&refutedNodes); err != nil {
		t.Fatalf("查节点数: %v", err)
	}
	if refutedNodes != 3 {
		t.Errorf("证伪不应由 evaluator 新增节点（仅新增测试预建的第二个假设）, got %d", refutedNodes)
	}
	var verCount, replayCount int
	if err := pool.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE jsonb_array_length(evidence->'replays') = 2)
		FROM exploration_verification WHERE task_id=$1`, taskID).Scan(&verCount, &replayCount); err != nil {
		t.Fatalf("查 verification: %v", err)
	}
	if verCount != 2 || replayCount != 2 {
		t.Errorf("应有 2 条 verification 且各含 2 次重放审计, got ver=%d with-2-replays=%d", verCount, replayCount)
	}
}
