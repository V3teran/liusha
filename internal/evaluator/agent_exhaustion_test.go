package evaluator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/bus"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/framework/llm"
)

// TestClaimFromHypothesis_TolerantOfMalformedRepro 锁定双路径契约一致：
// repro 归一化失败（如 steps 配方缺 assert）时轮询路径保留原始配方继续派发，
// 而不是整条丢弃——此前该假设永远待验证：每 5s 重解析重告警（实测同一
// 节点连告 39 次），且规划者的未落定判定（TaskStats.Outstanding）始终报告有待验证的假设、阻塞任务收敛。
func TestClaimFromHypothesis_TolerantOfMalformedRepro(t *testing.T) {
	a := NewAgent(AgentConfig{Logger: zerolog.New(io.Discard)})

	raw := json.RawMessage(`{"kind":"steps","recipe":{"steps":"1. 登录 2. 提交 payload 3. 断言回显"}}`) // 缺 assert
	obs := explorationgraph.Node{
		ID:      "obs-bad-repro",
		TaskID:  "t1",
		Kind:    core.KindObservation,
		Content: appendJSONField(t, `{"statement":"S 存在存储型 XSS"}`, "repro", raw),
	}

	att, err := a.claimFromHypothesis(obs)
	if err != nil {
		t.Fatalf("归一化失败不应整条丢弃（由复现门终局）: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(att.Repro, &got); err != nil {
		t.Fatalf("原始配方应原样保留: %v", err)
	}
	if got["kind"] != "steps" {
		t.Fatalf("配方内容不应被改写: %s", att.Repro)
	}
}

// TestClaimFromHypothesis_OmitsEmptyOptionalFields 验证 impact / suggestion 按场景选填：
// 省略时结果节点的 content 不落空串键，有值时原样保留。
func TestClaimFromHypothesis_OmitsEmptyOptionalFields(t *testing.T) {
	a := NewAgent(AgentConfig{Logger: zerolog.New(io.Discard)})
	repro := json.RawMessage(`{"kind":"steps","recipe":{"steps":"1. 读取 /flag"},"assert":{"description":"出现 flag"}}`)

	att, err := a.claimFromHypothesis(explorationgraph.Node{
		ID:      "obs-ctf",
		TaskID:  "t1",
		Kind:    core.KindObservation,
		Content: appendJSONField(t, `{"statement":"通过路径穿越读取 /flag，获取 flag{demo}"}`, "repro", repro),
	})
	if err != nil {
		t.Fatalf("claimFromHypothesis: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(att.Content, &payload); err != nil {
		t.Fatalf("解析 content: %v", err)
	}
	if payload["statement"] != "通过路径穿越读取 /flag，获取 flag{demo}" {
		t.Fatalf("statement = %v", payload["statement"])
	}
	if _, has := payload["impact"]; has {
		t.Fatalf("空 impact 不应写入空键: %s", att.Content)
	}
	if _, has := payload["suggestion"]; has {
		t.Fatalf("空 suggestion 不应写入空键: %s", att.Content)
	}
}

// TestRecordVerifyFailure_SplitsJudgeFromRecipe 锁定耗尽出圈的语义
// 分流：评估者侧失败（ErrJudgeUnavailable——LLM 调用/输出解析反复
// 失败）落无定论（judge_unavailable：主张没被检验），复现通道认定的配方缺陷
// （ErrInvalidRecipe）才证伪为 invalid_recipe，其余复放失败证伪为 not_reproducible。
// 混标会把机器重放全过、主张为真的方向误判成配方作废（实测真漏洞因此出圈）。
func TestRecordVerifyFailure_SplitsJudgeFromRecipe(t *testing.T) {
	cases := []struct {
		name       string
		cause      error
		wantStatus explorationgraph.VerificationStatus
		wantReason string
	}{
		{
			name:       "评估者不可用 → 无定论 judge_unavailable",
			cause:      fmt.Errorf("%w: verifier: LLM 判定失败: judge: 解析判定失败: unexpected end of JSON input", ErrJudgeUnavailable),
			wantStatus: explorationgraph.VerificationInconclusive,
			wantReason: explorationgraph.InconclusiveJudgeUnavailable,
		},
		{
			name:       "配方确定性缺陷 → invalid_recipe",
			cause:      fmt.Errorf("verifier: 复现执行失败: %w: 解析配方信封失败: json: cannot unmarshal array", ErrInvalidRecipe),
			wantReason: explorationgraph.RefuteInvalidRecipe,
		},
		{
			// 目标不可达（重放没拿到响应）：计入上限、耗尽按复放失败出圈。曾被当作 LLM
			// provider 瞬时故障无限豁免——目标宕机时假设永远待验证，任务不收敛且持续打目标。
			name: "重放未到达目标（EOF） → not_reproducible",
			cause: fmt.Errorf("promote: verifier: 复现执行失败: http 复现: 基线重放失败: %w",
				fmt.Errorf("%w: %w", ErrTargetUnreachable, io.EOF)),
			wantReason: explorationgraph.RefuteNotReproducible,
		},
		{
			name: "重放超时（目标挂起） → not_reproducible",
			cause: fmt.Errorf("http 复现: 重发失败: %w",
				fmt.Errorf("%w: Get \"http://t/\": context deadline exceeded (Client.Timeout exceeded while awaiting headers)", ErrTargetUnreachable)),
			wantReason: explorationgraph.RefuteNotReproducible,
		},
		{
			// 未被认定为配方缺陷的复放失败（如提取器未命中）不是 invalid_recipe：配方本身
			// 可执行，只是这几次没复现出来。
			name:       "普通复放失败（非配方非判定） → not_reproducible",
			cause:      errors.New("promote: 复现执行失败: extractor \"token\": 正则无捕获组命中"),
			wantReason: explorationgraph.RefuteNotReproducible,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			memGraph := explorationgraph.NewMemoryStore()
			b := bus.New(context.Background())
			a := NewAgent(AgentConfig{
				AgentRunID: "run-1",
				TaskID:     "t1", EventBus: b, Graph: memGraph,
				Logger: zerolog.New(io.Discard),
			})
			pending := explorationgraph.VerificationPending
			obs := explorationgraph.Node{
				ID: "obs-x", TaskID: "t1", Kind: core.KindObservation,
				Content:            json.RawMessage(`{"statement":"S","repro":{"kind":"steps","recipe":{"steps":"s"},"assert":{"description":"d"}}}`),
				VerificationStatus: &pending,
			}
			if _, err := memGraph.CreateNode(context.Background(), obs); err != nil {
				t.Fatalf("建观察失败: %v", err)
			}

			attempt := Claim{TaskID: "t1", NodeID: "obs-x", Repro: obs.Content}
			for i := 0; i < maxVerifyAttempts; i++ {
				// 每次重试都重新认领：失败后假设交还待验证，下一轮轮询再领（失败次数以「仍由本轮认领」为前提才记）
				ok, err := memGraph.ClaimHypothesis(context.Background(), "t1", "obs-x", "run-1")
				if err != nil {
					t.Fatalf("第 %d 次认领假设失败: %v", i, err)
				}
				if !ok {
					break // 已经出圈（确定性缺陷一次就落定），此后没有可记的失败
				}
				a.recordVerifyFailure(context.Background(), "obs-x", attempt, tc.cause)
			}

			node, err := memGraph.GetNode(context.Background(), "obs-x")
			if err != nil {
				t.Fatalf("读回节点失败: %v", err)
			}
			want := tc.wantStatus
			if want == "" {
				want = explorationgraph.VerificationRefuted
			}
			reason := node.RefuteReason()
			if want == explorationgraph.VerificationInconclusive {
				reason = node.InconclusiveReason()
			}
			if !node.HasVerificationStatus(want) || reason != tc.wantReason {
				t.Fatalf("status=%v reason=%q, 期望 %s / %q", *node.VerificationStatus, reason, want, tc.wantReason)
			}
		})
	}
}

// appendJSONField 把字段拼进 JSON 对象载荷（测试构造用，不做完整校验）。
func appendJSONField(t *testing.T, obj string, key string, val json.RawMessage) json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(obj), &m); err != nil {
		t.Fatalf("构造载荷失败: %v", err)
	}
	m[key] = val
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("构造载荷失败: %v", err)
	}
	return b
}

// 编译期锁定：哨兵错误必须可被 errors.Is 从 executeLLMJudge 的包装链穿透。
func TestErrJudgeUnavailableWrapping(t *testing.T) {
	wrapped := fmt.Errorf("outer: %w", fmt.Errorf("%w: inner detail", ErrJudgeUnavailable))
	if !errors.Is(wrapped, ErrJudgeUnavailable) {
		t.Fatal("包装链必须保留哨兵可辨识性")
	}
}

// 模型配置错误：不计入单条假设的重试阶梯（否则每条假设都被误标 judge_unavailable
// 出圈），而是上报为 evaluator 致命错误，由 Run 返回终结任务。
func TestRecordVerifyFailure_ConfigErrorIsFatalNotPerHypothesis(t *testing.T) {
	a := NewAgent(AgentConfig{Logger: zerolog.New(io.Discard)})
	cfgErr := fmt.Errorf("%w: verifier: LLM 判定失败: %w", ErrJudgeUnavailable, &llm.HTTPError{Code: 401})
	a.recordVerifyFailure(context.Background(), "obs-1", Claim{}, cfgErr)

	// 进程内不再有 verifyAttempts 字段（次数已移到节点 metadata）；
	// 只核对致命错误确实被上报
	select {
	case err := <-a.fatal:
		if !errors.Is(err, cfgErr) {
			t.Fatalf("致命通道应携带配置错误，得 %v", err)
		}
	default:
		t.Fatal("配置错误应上报到致命通道")
	}
}

// TestRecordVerifyFailure_CanceledReplayNotCounted：任务停止时在途重放因取消失败，
// 不是目标不可达，不得计入上限把假设标成复放失败出圈。
func TestRecordVerifyFailure_CanceledReplayNotCounted(t *testing.T) {
	memGraph := explorationgraph.NewMemoryStore()
	a := NewAgent(AgentConfig{AgentRunID: "run-1", TaskID: "t1", EventBus: bus.New(context.Background()), Graph: memGraph, Logger: zerolog.New(io.Discard)})
	pending := explorationgraph.VerificationPending
	obs := explorationgraph.Node{ID: "obs-c", TaskID: "t1", Kind: core.KindObservation, Content: json.RawMessage(`{"statement":"S"}`), VerificationStatus: &pending}
	if _, err := memGraph.CreateNode(context.Background(), obs); err != nil {
		t.Fatalf("建观察失败: %v", err)
	}
	cause := fmt.Errorf("http 复现: 重发失败: %w", fmt.Errorf("%w: %w", ErrTargetUnreachable, context.Canceled))
	for i := 0; i < maxVerifyAttempts+1; i++ {
		ok, err := memGraph.ClaimHypothesis(context.Background(), "t1", "obs-c", "run-1")
		if err != nil {
			t.Fatalf("第 %d 次认领假设失败: %v", i, err)
		}
		if !ok {
			t.Fatal("上一轮没有交还：取消不计失败，假设应回到待验证")
		}
		a.recordVerifyFailure(context.Background(), "obs-c", Claim{TaskID: "t1", NodeID: "obs-c"}, cause)
	}
	node, err := memGraph.GetNode(context.Background(), "obs-c")
	if err != nil {
		t.Fatalf("读回节点失败: %v", err)
	}
	if len(node.Metadata) > 0 && string(node.Metadata) != "null" && string(node.Metadata) != "{}" {
		var m map[string]any
		_ = json.Unmarshal(node.Metadata, &m)
		if m["refute_reason"] != nil {
			t.Fatalf("取消不应计入上限，得 metadata=%s", node.Metadata)
		}
	}
}
