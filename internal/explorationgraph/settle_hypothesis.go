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

// ReleaseVerifyingHypotheses 把本任务中由 runID 认领的 verifying 假设交还 pending。
// 新 run 开始时调用（同动作的 ReclaimRunningActions），守夜者把它算作在途，不会重投。
func (s *Store) ReleaseVerifyingHypotheses(ctx context.Context, taskID, runID string) (int, error) {
	hyps, err := s.ListHypotheses(ctx, taskID, VerificationVerifying, 500)
	if err != nil {
		return 0, fmt.Errorf("读取验证中假设: %w", err)
	}
	released := 0
	for _, h := range hyps {
		// 只交还属于本 run 认领的：新旧 run 短暂重叠时，新 run 不打断旧 run 仍在进行中的验证
		if h.VerifyClaimedBy != runID {
			continue
		}
		err := s.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{
			Annotations: []core.GraphNodeAnnotation{{
				TaskID:   taskID,
				NodeID:   h.ID,
				Metadata: map[string]interface{}{metaVerification: string(VerificationPending), metaVerifyClaimedBy: ""},
				Guard:    map[string]string{metaVerification: string(VerificationVerifying), metaVerifyClaimedBy: runID},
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

// ReleaseHypothesis 把单个 verifying 假设交还 pending，并记下本次失败后的累计次数。
// 评估者每次非终止性失败调用（见 recordVerifyFailure）：次数记在节点上，跨 run 有效。
// 已被另一轮落定（verifying → confirmed/refuted/inconclusive）返回 false，不改写。
// 节点已是 pending（未经 ClaimHypothesis 的直接调用路径）时也接受，只更新 verify_attempts。
func (s *Store) ReleaseHypothesis(ctx context.Context, taskID, nodeID, runID string, newAttempts int) (bool, error) {
	for _, guard := range []map[string]string{
		{metaVerification: string(VerificationVerifying), metaVerifyClaimedBy: runID},
		{metaVerification: string(VerificationPending)},
	} {
		err := s.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{
			Annotations: []core.GraphNodeAnnotation{{
				TaskID: taskID,
				NodeID: nodeID,
				Metadata: map[string]interface{}{
					metaVerification:    string(VerificationPending),
					metaVerifyClaimedBy: "",
					metaVerifyAttempts:  newAttempts,
				},
				Guard: guard,
			}},
		})
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, core.ErrGraphStateConflict) {
			return false, fmt.Errorf("交还假设 %s: %w", nodeID, err)
		}
	}
	return false, nil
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

// ErrHypothesisSettled 表示假设已不在待验证状态：另一轮验证先落定了它的结论（新旧 run 重叠、
// 验证锁被强制释放后重复派发）。本轮的结论整体作废，什么都没写。
var ErrHypothesisSettled = errors.New("假设已不在待验证状态")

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
}

// SettleHypothesis 落定一条假设的验证结论（见 HypothesisSettlement），以假设仍验证中为前置：
// 已被另一轮落定时返回 ErrHypothesisSettled；同一主张的结果已存在时返回 *ResultExistsError。
//
// 正常路径由评估者先 ClaimHypothesis（pending→verifying）再落定；为向后兼容测试与直接调用路径，
// 也接受节点仍在 pending 状态（先尝试 verifying 守卫，失败再尝试 pending 守卫）。
func (s *Store) SettleHypothesis(ctx context.Context, st HypothesisSettlement) error {
	v := st.Verification
	if v.ID == "" || v.TaskID == "" || v.NodeID == "" {
		return fmt.Errorf("verification id/task_id/node_id is required")
	}
	if len(st.Mark) == 0 {
		return fmt.Errorf("settlement mark is required")
	}
	for _, guard := range []VerificationStatus{VerificationVerifying, VerificationPending} {
		err := s.settleWithGuard(ctx, st, guard)
		if err == nil {
			return nil
		}
		if !errors.Is(err, core.ErrGraphStateConflict) {
			return err
		}
	}
	return fmt.Errorf("%w: %s", ErrHypothesisSettled, v.NodeID)
}

// settleWithGuard 是 SettleHypothesis 的单次尝试（给定守卫状态）。守卫不满足时返回原始
// core.ErrGraphStateConflict（不经 settleError 包装），让调用方重试另一个守卫。
func (s *Store) settleWithGuard(ctx context.Context, st HypothesisSettlement, guard VerificationStatus) error {
	changes := s.settlementChanges(st, guard)
	if s.pool == nil {
		// 内存后端（测试用）：变更集在单锁内生效，审计记进内存
		if err := s.graphStore.ApplyChangeSet(ctx, changes); err != nil {
			if errors.Is(err, core.ErrGraphStateConflict) {
				return err // 原始冲突，让 SettleHypothesis 重试下一个守卫
			}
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
		if errors.Is(err, core.ErrGraphStateConflict) {
			return err // 原始冲突，让 SettleHypothesis 重试下一个守卫
		}
		return settleError(err, st.Verification.NodeID)
	}
	v := st.Verification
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

// settlementChanges 把结论译成图变更：假设节点的结论批注（以仍验证中为前置）；坐实新主张时
// 再加结果节点、溯源边与结果唯一键的前置。评估者从 pending 抢占到 verifying 后才落定，
// 因此前置从 pending 改为 verifying。
func (s *Store) settlementChanges(st HypothesisSettlement, guard VerificationStatus) core.GraphChangeSet {
	v := st.Verification
	changes := core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{{
		TaskID:   v.TaskID,
		NodeID:   v.NodeID,
		Metadata: st.Mark,
		Guard:    map[string]string{metaVerification: string(guard)},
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

// settleError 把图层的前置冲突译成本包的语义：结论批注的前置不成立即假设已被落定，唯一前置
// 不成立即同一主张的结果已存在。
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
