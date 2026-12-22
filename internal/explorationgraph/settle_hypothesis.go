package explorationgraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/db"
	"github.com/V3teran/liusha/internal/framework/core"
)

// ClaimPendingHypotheses 原子地把本任务至多 limit 条 pending 假设抢占到 verifying，
// 记下认领者 runID，返回成功认领的节点（与 GetNode 同一份完整转换）。
//
// Postgres 后端：单 UPDATE … FROM (SELECT … FOR UPDATE SKIP LOCKED) 保证同一假设只被
// 一个进程认领。内存后端（测试）退化为逐条 ClaimHypothesis。
func (s *Store) ClaimPendingHypotheses(ctx context.Context, taskID, runID string, limit int) ([]Node, error) {
	if limit <= 0 {
		return nil, nil
	}
	if s.pool == nil {
		return s.claimPendingHypothesesMem(ctx, taskID, runID, limit)
	}
	rows, err := s.pool.Query(ctx, `
		UPDATE exploration_node SET
			metadata = metadata
				|| jsonb_build_object(
					'verification_status', 'verifying',
					'verify_claimed_by',   $2::text
				),
			updated_at = now()
		FROM (
			SELECT id FROM exploration_node
			WHERE task_id = $1
			  AND kind    = 'observation'
			  AND metadata->>'verification_status' = 'pending'
			ORDER BY created_at, id
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		) sub
		WHERE exploration_node.id = sub.id
		RETURNING exploration_node.id::text
	`, taskID, runID, limit)
	if err != nil {
		return nil, fmt.Errorf("批量认领假设: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("读取认领的假设: %w", err)
	}
	// 认领已提交：节点按完整的转换重读（配方、优先级、审批编号都在 metadata 里，评估者都要用）。
	// 读失败的那一条当场交还待验证，下一轮轮询再领——留在验证中就没人验它了。
	out := make([]Node, 0, len(ids))
	var readErr error
	for _, id := range ids {
		n, err := s.GetNode(ctx, id)
		if err != nil {
			readErr = errors.Join(readErr, fmt.Errorf("读取认领的假设 %s: %w", id, err), s.unclaim(ctx, taskID, id, runID))
			continue
		}
		out = append(out, *n)
	}
	if len(out) == 0 && readErr != nil {
		return nil, readErr
	}
	return out, nil
}

// unclaim 把本 run 刚认领的一条假设交还待验证（不动累计失败次数）；已不归本 run 时什么都不做。
func (s *Store) unclaim(ctx context.Context, taskID, nodeID, runID string) error {
	err := s.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{
		Annotations: []core.GraphNodeAnnotation{{
			TaskID:   taskID,
			NodeID:   nodeID,
			Metadata: map[string]interface{}{metaVerification: string(VerificationPending), metaVerifyClaimedBy: ""},
			Guard:    map[string]string{metaVerification: string(VerificationVerifying), metaVerifyClaimedBy: runID},
		}},
	})
	if err != nil && !errors.Is(err, core.ErrGraphStateConflict) {
		return fmt.Errorf("交还假设 %s: %w", nodeID, err)
	}
	return nil
}

// claimPendingHypothesesMem 是 ClaimPendingHypotheses 的内存后端实现：逐条 CAS。
func (s *Store) claimPendingHypothesesMem(ctx context.Context, taskID, runID string, limit int) ([]Node, error) {
	hyps, err := s.ListHypotheses(ctx, taskID, VerificationPending, limit*2)
	if err != nil {
		return nil, err
	}
	var out []Node
	for _, h := range hyps {
		if len(out) >= limit {
			break
		}
		ok, err := s.ClaimHypothesis(ctx, taskID, h.ID, runID)
		if err != nil || !ok {
			continue
		}
		h.VerifyClaimedBy = runID
		vs := VerificationVerifying
		h.VerificationStatus = &vs
		out = append(out, h)
	}
	return out, nil
}

// ClaimHypothesis 由评估者从 pending → verifying（原子 CAS，以仍 pending 为前置）。
// 已被另一轮抢走返回 false；不是本任务假设返回错误。verify_claimed_by 记下认领者
// agent_run.id，新 run 开始时据此交还（ReleaseVerifyingHypotheses）。
func (s *Store) ClaimHypothesis(ctx context.Context, taskID, nodeID, runID string) (bool, error) {
	verifying := string(VerificationVerifying)
	err := s.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{
		Annotations: []core.GraphNodeAnnotation{{
			TaskID:   taskID,
			NodeID:   nodeID,
			Metadata: map[string]interface{}{metaVerification: verifying, metaVerifyClaimedBy: runID},
			Guard:    map[string]string{metaVerification: string(VerificationPending)},
		}},
	})
	if errors.Is(err, core.ErrGraphStateConflict) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("认领假设 %s: %w", nodeID, err)
	}
	return true, nil
}

// ReleaseVerifyingHypotheses 把本任务中全部 verifying 假设交还 pending。新 run 开始时调用
// （同动作的 ReclaimRunningActions）：本 run 此刻独占任务，任何 verifying 都是之前的 run 留下的
// ——崩溃或被硬杀的 run 不会再交还，交还因此不看认领者，否则这些假设永远停在验证中、无人再领
// （认领只取 pending），任务卡到运行恢复器重投上限。仍活着的旧 run 迟到的落定不破坏交还：结论照常
// 记账，新 run 的再次验证按已落定作废（ErrHypothesisSettled）。
func (s *Store) ReleaseVerifyingHypotheses(ctx context.Context, taskID string) (int, error) {
	hyps, err := s.ListHypotheses(ctx, taskID, VerificationVerifying, 500)
	if err != nil {
		return 0, fmt.Errorf("读取验证中假设: %w", err)
	}
	released := 0
	for _, h := range hyps {
		err := s.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{
			Annotations: []core.GraphNodeAnnotation{{
				TaskID:   taskID,
				NodeID:   h.ID,
				Metadata: map[string]interface{}{metaVerification: string(VerificationPending), metaVerifyClaimedBy: ""},
				Guard:    map[string]string{metaVerification: string(VerificationVerifying)},
			}},
		})
		if err != nil && !errors.Is(err, core.ErrGraphStateConflict) {
			return released, fmt.Errorf("交还假设 %s: %w", h.ID, err)
		}
		if err == nil {
			released++
		}
	}
	return released, nil
}

// ReleaseHypothesis 把单个 verifying 假设交还 pending，节点上累计的失败次数不动：不计入上限的
// 失败（验证被取消、复现通道暂不可用、模型服务瞬时故障）与评估者读不到节点的失败走这一种——
// 已累计的次数不得因此被清掉或改写。
//
// ReleaseHypothesisAfterFailure 记一次验证失败并交还：前置相同，成立时累计失败次数写成 attempts
// （跨 run 有效）。次数与交还在同一次写入里落定——分开写，交还之后被后继 run 重新认领的假设
// 会被这一轮迟到的计数改写。
//
// 两者都以「仍由 runID 认领」为前置：已被另一轮落定（verifying → confirmed/refuted/inconclusive）、
// 或已被交还并由后继 run 重新认领的，返回 false，什么都不写——后者的失败次数是它自己的。
func (s *Store) ReleaseHypothesis(ctx context.Context, taskID, nodeID, runID string) (bool, error) {
	return s.releaseHypothesis(ctx, taskID, nodeID, runID, nil)
}

func (s *Store) ReleaseHypothesisAfterFailure(ctx context.Context, taskID, nodeID, runID string, attempts int) (bool, error) {
	return s.releaseHypothesis(ctx, taskID, nodeID, runID, &attempts)
}

func (s *Store) releaseHypothesis(ctx context.Context, taskID, nodeID, runID string, attempts *int) (bool, error) {
	metadata := map[string]interface{}{
		metaVerification:    string(VerificationPending),
		metaVerifyClaimedBy: "",
	}
	if attempts != nil {
		metadata[metaVerifyAttempts] = *attempts
	}
	err := s.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{
		Annotations: []core.GraphNodeAnnotation{{
			TaskID:   taskID,
			NodeID:   nodeID,
			Metadata: metadata,
			Guard: map[string]string{
				metaVerification:    string(VerificationVerifying),
				metaVerifyClaimedBy: runID,
			},
		}},
	})
	if err != nil {
		if errors.Is(err, core.ErrGraphStateConflict) {
			return false, nil
		}
		return false, fmt.Errorf("交还假设 %s: %w", nodeID, err)
	}
	return true, nil
}

// ClaimedHypotheses 列出本任务中仍由 runID 认领的验证中假设：认领之后既没落定、也没交还的那些，
// 按认领先后至多 limit 条。评估者每轮轮询据此自愈——交还时写图失败（库故障）的假设停在这里，
// 而认领只取待验证，没有任何人会再验它。
func (s *Store) ClaimedHypotheses(ctx context.Context, taskID, runID string, limit int) ([]Node, error) {
	if runID == "" {
		return nil, fmt.Errorf("claimed hypotheses: run id is required")
	}
	nodes, err := s.graphStore.ListNodes(ctx, core.GraphNodeQuery{
		Kind: string(core.KindObservation),
		Filters: map[string]interface{}{
			"task_id":                         taskID,
			"metadata." + metaVerification:    string(VerificationVerifying),
			"metadata." + metaVerifyClaimedBy: runID,
		},
		OrderBy: "created_at",
		Limit:   limit,
	})
	if err != nil {
		return nil, fmt.Errorf("读取本轮认领的验证中假设: %w", err)
	}
	return s.convertGraphNodesToNodes(nodes), nil
}

// GeneratedResultOf 返回假设坐实时生成的那条结果节点（沿 generates 溯源边）：
// 跨 run 沿用坐实结论时，坐实事件与折叠审计都应指向这条结果而不是假设本身。
// 没有生成（证伪、无定论或边缺失）返回 nil。
func (s *Store) GeneratedResultOf(ctx context.Context, taskID, hypothesisID string) (*Node, error) {
	edges, err := s.ListEdgesByTask(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("读取任务边: %w", err)
	}
	for _, e := range edges {
		if e.SrcID != hypothesisID || e.Rel != RelGenerates {
			continue
		}
		return s.GetNode(ctx, e.DstID)
	}
	return nil, nil
}

// ErrHypothesisSettled 表示假设已不在本轮验证的名下：另一轮验证先落定了它的结论，或它已被交还、
// 由后继 run 重新认领（新旧 run 重叠）。本轮的结论整体作废，什么都没写。
var ErrHypothesisSettled = errors.New("假设已不在本轮验证的名下")

// ResultExistsError 表示同任务已有结果节点带着同一个唯一键值（见 HypothesisSettlement.
// ResultUniqueKey）：这次坐实是那条结果的再次确认，调用方应折叠到 ID 上重新落定。
type ResultExistsError struct{ ID string }

func (e *ResultExistsError) Error() string { return "同一主张的结果已存在: " + e.ID }

// HypothesisSettlement 是一条假设的验证结论：审计记录、假设节点上的结论批注，坐实新主张时
// 还有结果节点与「假设 →(generates)→ 结果」的溯源边。四者是同一个事实，一同落定或都不落定——
// 分开写时，库故障会留下「审计说坐实、假设仍待验证」或「假设已证伪、查不到审计」的图。
type HypothesisSettlement struct {
	// Verification 是这次验证的审计记录（NodeID 即被验证的假设）。
	Verification Verification
	// Mark 是写到假设节点上的结论键（verification_status 必有，证伪与无定论时另有原因）。
	Mark map[string]interface{}
	// Result 是坐实新主张时建的结果节点；nil 表示不建（证伪、或折叠为既有结果的佐证）。
	Result *Node
	// ResultUniqueKey 非空时，Result.Metadata 里这个键的值在同任务的结果节点中不得重复：
	// 并行的两轮验证各自判定「还没有这条主张」时，只有一轮能建出结果，另一轮得到
	// *ResultExistsError。
	ResultUniqueKey string
	// ClaimedBy 是认领这条假设的那一轮 run（agent_run.id）：结论只落在仍由它认领的假设上。
	ClaimedBy string
}

// SettleHypothesis 落定一条假设的验证结论（见 HypothesisSettlement），以「假设仍验证中、且仍由
// ClaimedBy 认领」为前置——与动作的结束同一个原则：被回收的旧 run 迟到的结论落空，不盖到后继
// run 正在验证的假设上。前置不成立（另一轮先落定了它，或它已被交还、由后继 run 重新认领）时
// 返回 ErrHypothesisSettled，什么都没写；同一主张的结果已存在时返回 *ResultExistsError。
//
// 评估者总是先认领（pending→verifying）再落定；还在待验证的假设不属于任何一轮，不能落定。
func (s *Store) SettleHypothesis(ctx context.Context, st HypothesisSettlement) error {
	v := st.Verification
	if v.ID == "" || v.TaskID == "" || v.NodeID == "" {
		return fmt.Errorf("verification id/task_id/node_id is required")
	}
	if st.ClaimedBy == "" {
		return fmt.Errorf("settlement claimed_by is required")
	}
	if len(st.Mark) == 0 {
		return fmt.Errorf("settlement mark is required")
	}
	changes := s.settlementChanges(st)
	if s.pool == nil {
		// 内存后端（测试用）：变更集在单锁内生效，审计记进内存
		if err := s.graphStore.ApplyChangeSet(ctx, changes); err != nil {
			return settleError(err, st.Verification.NodeID)
		}
		s.memVerifications.append(st.Verification)
		return nil
	}
	applier, ok := s.graphStore.(interface {
		ApplyChangeSetTx(ctx context.Context, tx pgx.Tx, changes core.GraphChangeSet) error
	})
	if !ok {
		return fmt.Errorf("SettleHypothesis requires a transactional graph store")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := applier.ApplyChangeSetTx(ctx, tx, changes); err != nil {
		return settleError(err, v.NodeID)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO exploration_verification (id, task_id, node_id, repro, outcome, evidence, duration_ms, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		v.ID, v.TaskID, v.NodeID, db.ScrubJSONB(v.Repro), string(v.Outcome), db.ScrubJSONB(v.Evidence), v.DurationMs, v.CreatedAt); err != nil {
		return fmt.Errorf("insert verification: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// settlementChanges 把结论译成图变更：假设节点的结论批注（以仍验证中、且仍由 ClaimedBy 认领
// 为前置）；坐实新主张时再加结果节点、溯源边与结果唯一键的前置。
func (s *Store) settlementChanges(st HypothesisSettlement) core.GraphChangeSet {
	v := st.Verification
	changes := core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{{
		TaskID:   v.TaskID,
		NodeID:   v.NodeID,
		Metadata: st.Mark,
		Guard: map[string]string{
			metaVerification:    string(VerificationVerifying),
			metaVerifyClaimedBy: st.ClaimedBy,
		},
	}}}
	if st.Result == nil {
		return changes
	}
	result := *st.Result
	// 结果不早于坐实它的验证：补交付按「结果建立之前最近一次坐实」追溯验证（ConfirmingVerification）
	if result.CreatedAt.Before(v.CreatedAt) {
		result.CreatedAt, result.UpdatedAt = v.CreatedAt, v.CreatedAt
	}
	changes.Nodes = []*core.GraphNode{s.nodeToGraphNode(result)}
	changes.Edges = []*core.GraphEdge{s.edgeToGraphEdge(&Edge{
		TaskID: v.TaskID, SrcID: v.NodeID, Rel: RelGenerates, DstID: result.ID, CreatedAt: result.CreatedAt,
	})}
	if st.ResultUniqueKey != "" {
		if value := metadataString(result.Metadata, st.ResultUniqueKey); value != "" {
			changes.Unique = []core.GraphUniqueConstraint{{
				TaskID: v.TaskID, Kind: string(core.KindResult), Key: st.ResultUniqueKey, Value: value,
			}}
		}
	}
	return changes
}

// settleError 把图层的前置冲突译成本包的语义：结论批注的前置不成立即假设已不在本轮验证的
// 名下（见 ErrHypothesisSettled），唯一前置不成立即同一主张的结果已存在。
func settleError(err error, hypothesisID string) error {
	var unique *core.GraphUniqueConflict
	if errors.As(err, &unique) {
		return &ResultExistsError{ID: unique.ExistingID}
	}
	if errors.Is(err, core.ErrGraphStateConflict) {
		return fmt.Errorf("%w: %s", ErrHypothesisSettled, hypothesisID)
	}
	return err
}

// metadataString 取节点 metadata（JSON 对象）里一个字符串键的值；不是对象、没有该键或不是
// 字符串时为空。
func metadataString(metadata json.RawMessage, key string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(metadata, &m) != nil {
		return ""
	}
	var v string
	if json.Unmarshal(m[key], &v) != nil {
		return ""
	}
	return v
}
