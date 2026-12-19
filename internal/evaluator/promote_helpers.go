package evaluator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/core"
	"github.com/V3teran/liusha/internal/registry"
	"github.com/V3teran/liusha/internal/repro"
)

// validateClaim 验证 Claim 的必填字段
func (g *PromotionGate) validateClaim(a Claim) error {
	if a.TaskID == "" {
		return fmt.Errorf("verifier: Claim.TaskID 必填")
	}
	if a.NodeID == "" {
		return fmt.Errorf("verifier: Claim.NodeID 必填（审计链与验证标记都要指向被验证的假设节点）")
	}
	if g.judge == nil {
		return fmt.Errorf("verifier: 无 LLM 判定器，无法晋升（机器不持判定权）")
	}
	return nil
}

// replayLog 是一次验证的复放记录。复放经评估者的工具调用发起，工具运行时超时即返回、不等
// 工具协程退出：迟到的复放会在判定落定之后才完成，与审计的读取并发。记录因此加锁，并在判定
// 落定时封存（seal）——审计取那一刻的快照，之后完成的复放不再入账（判定没有看到它们）。
type replayLog struct {
	mu      sync.Mutex
	records []replayRecord
	sealed  bool
}

func (l *replayLog) add(rec replayRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sealed {
		return
	}
	l.records = append(l.records, rec)
}

// snapshot 返回当前记录的副本（不封存）：机器护栏在判定之前读，此时没有并发的复放。
func (l *replayLog) snapshot() []replayRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]replayRecord(nil), l.records...)
}

// seal 封存记录并返回快照：判定已落定，之后完成的复放不再改变审计。
func (l *replayLog) seal() []replayRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sealed = true
	return append([]replayRecord(nil), l.records...)
}

// createReplayFunction 创建重放闭包，把每次复放（含失败）记进 log。
func (g *PromotionGate) createReplayFunction(a Claim, log *replayLog) func(context.Context, string) (Result, error) {
	return func(rctx context.Context, phase string) (Result, error) {
		res, err := g.replay(rctx, a.Repro)
		rec := replayRecord{Phase: phase, DurationMs: res.DurationMs}
		if err != nil {
			rec.Error = err.Error()
		} else {
			rec.Evidence = res.Evidence
		}
		log.add(rec)
		return res, err
	}
}

// executePrerun 执行预跑阶段
func (g *PromotionGate) executePrerun(ctx context.Context, replay func(context.Context, string) (Result, error)) (Result, error) {
	res, err := replay(ctx, "prerun")
	if err != nil {
		return Result{}, fmt.Errorf("verifier: 复现执行失败: %w", err)
	}
	return res, nil
}

// checkMachineGuard 机器护栏：executor 声明的断言一条都没命中——配方声称的特征根本没出现，
// 不存在任何支持坐实的机器证据——直接 refuted、不进 judge。
//
// 命中了一部分的照常交给评估者。命中的算不算主张成立的证据（核心证据齐备、只差一条辅助谓词，
// 还是只命中了碰巧也成立的弱谓词）要对着响应判断，那是判定权的一部分：机器替评估者把这类
// 主张一律证伪，实测把文件读取、命令执行这类核心证据已经在响应里的真主张按「证据没拿到」出圈。
func (g *PromotionGate) checkMachineGuard(
	ctx context.Context,
	a Claim,
	res Result,
	replays []replayRecord,
) (*explorationgraph.Node, bool, error) {
	if !assertVerdictIn(res.Evidence).allMissed() {
		return nil, true, nil
	}
	node, err := g.refuteEarly(ctx, a, res, replays)
	return node, false, err
}

// judgeContext 是判定所处的任务情境：任务目标原文与本任务已坐实的结果。
type judgeContext struct {
	goal      string
	confirmed []ConfirmedResult
}

// executeLLMJudge 执行 LLM 判定：输入带上任务目标（什么算可交付先看它）与本任务已坐实的结果
// （评估者据它判定本次坐实是不是其中某一条的再次确认）。
func (g *PromotionGate) executeLLMJudge(
	ctx context.Context,
	a Claim,
	hyp string,
	res Result,
	replay func(context.Context, string) (Result, error),
	jc judgeContext,
) (Verdict, error) {
	ops, err := g.ReplayOperations(a.Repro)
	if err != nil {
		return Verdict{}, err
	}
	verdict, err := g.judge.Judge(ctx, JudgeInput{
		NodeID:     a.NodeID,
		Hypothesis: hyp,
		Recipe:     a.Repro,
		Evidence:   res.Evidence,
		Replay:     func(rctx context.Context) (Result, error) { return replay(rctx, "judge") },
		ReplayOps:  ops,
		Goal:       jc.goal,
		Confirmed:  jc.confirmed,
		TakeResume: a.TakeResume,
	})
	var suspended *SuspendedError
	if errors.As(err, &suspended) {
		return Verdict{}, err // 停在要先经人批准的一步上：不是判定失败，原样交回
	}
	if err != nil {
		return Verdict{}, fmt.Errorf("%w: verifier: LLM 判定失败（本次未出结论，不回退机器）: %w",
			ErrJudgeUnavailable, err)
	}
	return verdict, nil
}

// ReplayOperations 说出按这份配方做一次机器复现会对外做哪些操作：有机器复现通道的形状由通道说出，
// 没有通道的（评估者自己逐步取证）不经机器，返回空。
func (g *PromotionGate) ReplayOperations(envelope json.RawMessage) ([]registry.Operation, error) {
	var env repro.Envelope
	if err := json.Unmarshal(envelope, &env); err != nil {
		return nil, fmt.Errorf("%w: 解析配方信封失败: %w", ErrInvalidRecipe, err)
	}
	r, ok := g.replayers[env.Kind]
	if !ok {
		return nil, nil
	}
	return r.Operations(envelope)
}

// aggregateEvidence 聚合证据：最后一次成功重放的证据为主体（验证档位随审计
// 载荷落库，下游据此区分结论成色）。
func aggregateEvidence(res Result, tier, verdict string, reasoning string, replays []replayRecord) (Result, []byte) {
	final := res
	for _, rec := range replays {
		if rec.Error == "" && len(rec.Evidence) > 0 {
			final = Result{Evidence: rec.Evidence, DurationMs: rec.DurationMs}
		}
	}
	evaluation := withReplayLog(final.Evidence, tier, verdict, reasoning, replays)
	return final, evaluation
}

// hypothesisMark 是假设节点验证标记的载荷：结论与归属。
// 溯源细节（验证记录 ID/档位/时刻）以 exploration_verification 行为权威事实，
// 节点 metadata 只留结论键——mark 里不重复落指针与时间戳。
type hypothesisMark struct {
	status explorationgraph.VerificationStatus // confirmed / refuted / inconclusive
	reason string                              // 证伪或无定论的原因
	detail string                              // 评估者证伪时的理由（机器判出的证伪、无定论没有）
}

// metadata 是写到假设节点上的结论键：验证状态流转（pending → verifying → confirmed / refuted /
// inconclusive，轮询方以 pending 圈定待验证集合）；证伪附证伪原因与理由，无定论附没被检验的
// 原因——两者各用一对键，读的人从键名就知道主张检验过没有。
func (m hypothesisMark) metadata() map[string]interface{} {
	return m.metadataWithHash("")
}

// metadataWithHash 同 metadata，hash 非空时另写验证键 claim_hash：同一「陈述+配方」的假设
// 据它沿用这条结论（只给可沿用的结论写，见 reusable）。
func (m hypothesisMark) metadataWithHash(hash string) map[string]interface{} {
	mark := map[string]interface{}{"verification_status": string(m.status)}
	reasonKey, detailKey := "refute_reason", "refute_detail"
	if m.status == explorationgraph.VerificationInconclusive {
		reasonKey, detailKey = "inconclusive_reason", "inconclusive_detail"
	}
	if m.reason != "" {
		mark[reasonKey] = m.reason
	}
	if m.detail != "" {
		mark[detailKey] = m.detail
	}
	if hash != "" {
		mark["claim_hash"] = hash
	}
	return mark
}

// verifiedNode 构造坐实新主张的 result 节点（与「假设 →(generates)→ 结果」溯源边一同落定，
// 推导链 objective → action → observation → result 全程可溯）。fingerprintKey 非空时随 metadata
// 落库，作为后续语义去重的对照键；class 非空时一同落库，是交付给出主张类别的出处。
func verifiedNode(a Claim, nodeID, fingerprintKey, class string) explorationgraph.Node {
	now := time.Now()
	node := explorationgraph.Node{
		ID:         nodeID,
		TaskID:     a.TaskID,
		Kind:       core.KindResult,
		Content:    a.Content,
		Priority:   explorationgraph.Priority(a.Priority),
		SourceType: explorationgraph.SourceEvaluator,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	meta := map[string]string{}
	if fingerprintKey != "" {
		meta[claimFingerprintMetadataKey] = fingerprintKey
	}
	if class != "" {
		meta[claimClassMetadataKey] = class
	}
	if len(meta) > 0 {
		if b, err := json.Marshal(meta); err == nil {
			node.Metadata = b
		}
	}
	return node
}
