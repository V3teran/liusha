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

// SettleHypothesis 落定一条假设的验证结论（见 HypothesisSettlement），以假设仍待验证为前置：
// 已被另一轮落定时返回 ErrHypothesisSettled；同一主张的结果已存在时返回 *ResultExistsError。
func (s *Store) SettleHypothesis(ctx context.Context, st HypothesisSettlement) error {
	v := st.Verification
	if v.ID == "" || v.TaskID == "" || v.NodeID == "" {
		return fmt.Errorf("verification id/task_id/node_id is required")
	}
	if len(st.Mark) == 0 {
		return fmt.Errorf("settlement mark is required")
	}
	changes := s.settlementChanges(st)
	if s.pool == nil {
		// 内存后端（测试用）：变更集在单锁内生效，审计记进内存
		if err := s.graphStore.ApplyChangeSet(ctx, changes); err != nil {
			return settleError(err, v.NodeID)
		}
		s.memVerifications.append(v)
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

// settlementChanges 把结论译成图变更：假设节点的结论批注（以仍待验证为前置）；坐实新主张时
// 再加结果节点、溯源边与结果唯一键的前置。
func (s *Store) settlementChanges(st HypothesisSettlement) core.GraphChangeSet {
	v := st.Verification
	changes := core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{{
		TaskID: v.TaskID, NodeID: v.NodeID, Metadata: st.Mark,
		Guard: map[string]string{metaVerification: string(VerificationPending)},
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
