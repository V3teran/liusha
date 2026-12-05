package explorationgraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/framework/core"
)

// metaApprovalID 是动作上最近一次审批的 ID：挂起时写入，之后作为历史保留。
const metaApprovalID = "approval_id"

// RefuteNotApproved 是假设因人驳回了它的复现配方而出圈的原因：主张没有被检验——复现要做的
// 操作人不允许。规划者不得原方向重提。
const RefuteNotApproved = "not_approved"

// ApprovalID 返回动作最近一次审批的 ID（没有申请过为空）。
func (n *Node) ApprovalID() string { return metadataString(n.Metadata, metaApprovalID) }

// Approved 报告动作是否经人批准、还没做完：带着审批 ID、不在待批准，也没有结束——待批准的
// 动作只有人的决定能迁回待执行（驳回即否决，进入终态）。批准过的动作监察者不能否决，派发与
// 用户指派的动作同档。
func (n *Node) Approved() bool {
	return n.IsAction() && n.ApprovalID() != "" && n.State != nil &&
		*n.State != StateAwaitingApproval && !n.State.IsTerminal()
}

// ApprovalDecision 是人对一次审批的决定。
type ApprovalDecision struct {
	Approve bool
	By      string // 决定人
	Note    string // 批准时的批注（可空）；驳回时的理由（必填，调用方校验）
}

// SuspendForApproval 把本 run 持有的动作挂起等人批准：running → awaiting_approval，记下审批
// ID，同一事务里建审批（要执行的调用与挂起时的对话历史）。动作已不由本 run 持有时返回
// ErrActionNotHeld，什么都不写。
func (s *Store) SuspendForApproval(ctx context.Context, taskID, actionID, runID string, d approval.Draft) (approval.Request, error) {
	if d.Call == nil {
		return approval.Request{}, fmt.Errorf("执行前的申请须带要执行的调用（动作 %s）", actionID)
	}
	req := newApprovalRequest(taskID, actionID, approval.SubjectAction, d)
	changes := core.GraphChangeSet{
		Transitions: []core.GraphStateTransition{ownedTransition(taskID, actionID, runID, StateAwaitingApproval)},
		Annotations: []core.GraphNodeAnnotation{{
			TaskID: taskID, NodeID: actionID, Metadata: map[string]interface{}{metaApprovalID: req.ID},
		}},
	}
	if err := s.applyWithApproval(ctx, changes, req, d.Rule.ID, d.Checkpoint); err != nil {
		if errors.Is(err, core.ErrGraphStateConflict) {
			return approval.Request{}, fmt.Errorf("%w: %s", ErrActionNotHeld, actionID)
		}
		return approval.Request{}, err
	}
	return req, nil
}

// CreateClaimForApproval 在动作仍由本 run 持有的前提下建一条待批准的假设（验证状态
// awaiting_approval）与它的边，同一事务里建审批：复现配方含有规则所指的操作，人批准后才
// 进入待验证。已被收回时返回 ErrActionNotHeld，什么都不写。
func (s *Store) CreateClaimForApproval(ctx context.Context, node Node, edges []Edge, actionID, runID string, d approval.Draft) (approval.Request, error) {
	if !node.HasVerificationStatus(VerificationAwaitingApproval) {
		return approval.Request{}, fmt.Errorf("待批准的假设须以 awaiting_approval 写入（节点 %s）", node.ID)
	}
	req := newApprovalRequest(node.TaskID, node.ID, approval.SubjectClaim, approval.Draft{Rule: d.Rule, Reason: d.Reason})
	node.Metadata = withMetadataKey(node.Metadata, metaApprovalID, req.ID)
	graphEdges := make([]*core.GraphEdge, 0, len(edges))
	for i := range edges {
		graphEdges = append(graphEdges, s.edgeToGraphEdge(&edges[i]))
	}
	changes := core.GraphChangeSet{
		StatePreconditions: []core.GraphStatePrecondition{{
			TaskID: node.TaskID, NodeID: actionID, State: string(StateRunning),
			Guard: map[string]string{metaClaimedBy: runID},
		}},
		Nodes: []*core.GraphNode{s.nodeToGraphNode(node)},
		Edges: graphEdges,
	}
	if err := s.applyWithApproval(ctx, changes, req, d.Rule.ID, nil); err != nil {
		if errors.Is(err, core.ErrGraphStateConflict) {
			return approval.Request{}, fmt.Errorf("%w: %s", ErrActionNotHeld, actionID)
		}
		return approval.Request{}, err
	}
	return req, nil
}

func newApprovalRequest(taskID, nodeID string, subject approval.Subject, d approval.Draft) approval.Request {
	return approval.Request{
		ID: uuid.NewString(), TaskID: taskID, NodeID: nodeID, Subject: subject,
		RuleCode: d.Rule.Code, RuleName: d.Rule.Name, RuleCondition: d.Rule.Condition,
		Reason: d.Reason, Call: d.Call, Status: approval.StatusPending, CreatedAt: time.Now(),
	}
}

// applyWithApproval 在一个事务里应用图变更并建审批：节点进入等批准与审批待处理是同一个事实，
// 一同落定或都不落定。
func (s *Store) applyWithApproval(ctx context.Context, changes core.GraphChangeSet, req approval.Request, ruleID string, checkpoint json.RawMessage) error {
	if s.pool == nil {
		// 内存后端（测试用）：变更集在单锁内生效，审批记进内存
		if err := s.graphStore.ApplyChangeSet(ctx, changes); err != nil {
			return err
		}
		s.memApprovals.put(req, checkpoint)
		return nil
	}
	applier, ok := s.graphStore.(interface {
		ApplyChangeSetTx(ctx context.Context, tx pgx.Tx, changes core.GraphChangeSet) error
	})
	if !ok {
		return fmt.Errorf("审批需要支持事务的图存储")
	}
	var call []byte
	if req.Call != nil {
		b, err := json.Marshal(req.Call)
		if err != nil {
			return fmt.Errorf("编码审批的调用: %w", err)
		}
		call = b
	}
	var cp []byte
	if len(checkpoint) > 0 {
		cp = checkpoint
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := applier.ApplyChangeSetTx(ctx, tx, changes); err != nil {
			return err
		}
		return insertApproval(ctx, tx, req, ruleID, call, cp)
	})
}

// Resumption 是批准后从断点继续所需的一切：审批（含被批准的调用与人的批注）与挂起时的
// 对话历史。
type Resumption struct {
	Approval   approval.Request
	Checkpoint json.RawMessage
}

// TakeApprovedCall 取走本 run 刚认领的动作上已批准、还没执行的调用：记下执行时刻、清掉对话
// 历史，一并返回——被批准的调用至多执行一次，取走之后运行中断也不会重放。没有可取的（从未
// 申请，或已经取走）返回 nil。动作须仍由本 run 持有。
func (s *Store) TakeApprovedCall(ctx context.Context, taskID, actionID, runID string) (*Resumption, error) {
	if s.pool == nil {
		return s.memApprovals.take(actionID), nil
	}
	var res Resumption
	var checkpoint []byte
	var call []byte
	a := &res.Approval
	err := s.pool.QueryRow(ctx, `
		WITH target AS (
			SELECT ap.id, ap.checkpoint FROM approval ap
			 WHERE ap.task_id = $1 AND ap.node_id = $2 AND ap.subject = 'action' AND ap.status = 'approved'
			   AND ap.executed_at IS NULL
			   AND EXISTS (SELECT 1 FROM exploration_node n
			                WHERE n.id = $2 AND n.state = 'running' AND n.metadata->>'claimed_by' = $3)
			   FOR UPDATE OF ap
		)
		UPDATE approval ap SET executed_at = now(), checkpoint = NULL
		  FROM target WHERE ap.id = target.id
		RETURNING target.checkpoint, ap.id, ap.task_id, ap.node_id, ap.subject, ap.rule_code, ap.rule_name,
		          ap.rule_condition, ap.reason, ap.call, ap.status, ap.note, ap.decided_by, ap.decided_at,
		          ap.executed_at, ap.created_at`,
		taskID, actionID, runID).Scan(&checkpoint, &a.ID, &a.TaskID, &a.NodeID, &a.Subject, &a.RuleCode, &a.RuleName,
		&a.RuleCondition, &a.Reason, &call, &a.Status, &a.Note, &a.DecidedBy, &a.DecidedAt, &a.ExecutedAt, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("取走已批准的调用: %w", err)
	}
	if err := decodeCall(call, a); err != nil {
		return nil, err
	}
	res.Checkpoint = checkpoint
	return &res, nil
}

// ApprovedRules 返回节点上已批准的审批：规则编号 → 审批 ID（同一规则批准过多次取最近一次）。
func (s *Store) ApprovedRules(ctx context.Context, taskID, nodeID string) (map[string]string, error) {
	out := map[string]string{}
	if s.pool == nil {
		s.memApprovals.mu.Lock()
		defer s.memApprovals.mu.Unlock()
		for _, r := range s.memApprovals.byID {
			if r.NodeID == nodeID && r.Status == approval.StatusApproved {
				out[r.RuleCode] = r.ID
			}
		}
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT rule_code, id FROM approval
		 WHERE task_id = $1 AND node_id = $2 AND status = 'approved' ORDER BY created_at`, taskID, nodeID)
	if err != nil {
		return nil, fmt.Errorf("读取节点 %s 已批准的审批: %w", nodeID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var code, id string
		if err := rows.Scan(&code, &id); err != nil {
			return nil, fmt.Errorf("读取节点 %s 已批准的审批: %w", nodeID, err)
		}
		out[code] = id
	}
	return out, rows.Err()
}

// withMetadataKey 在节点的扩展元数据里设一个键（其余键保留）。
func withMetadataKey(raw json.RawMessage, key, value string) json.RawMessage {
	m := map[string]interface{}{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m) // 扩展元数据由本包写入，读不出时按空对象重建
	}
	m[key] = value
	return MustJSON(m)
}

// Approval 按 ID 读一次审批。不存在返回 approval.ErrNotFound。
func (s *Store) Approval(ctx context.Context, id string) (approval.Request, error) {
	if s.pool == nil {
		if r, ok := s.memApprovals.get(id); ok {
			return r, nil
		}
		return approval.Request{}, approval.ErrNotFound
	}
	var r approval.Request
	var call []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, task_id, node_id, subject, rule_code, rule_name, rule_condition, reason, call,
		       status, note, decided_by, decided_at, executed_at, created_at
		  FROM approval WHERE id = $1`, id).Scan(&r.ID, &r.TaskID, &r.NodeID, &r.Subject, &r.RuleCode, &r.RuleName,
		&r.RuleCondition, &r.Reason, &call, &r.Status, &r.Note, &r.DecidedBy, &r.DecidedAt, &r.ExecutedAt, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return approval.Request{}, approval.ErrNotFound
	}
	if err != nil {
		return approval.Request{}, fmt.Errorf("读取审批 %s: %w", id, err)
	}
	if err := decodeCall(call, &r); err != nil {
		return approval.Request{}, err
	}
	return r, nil
}

func decodeCall(raw []byte, r *approval.Request) error {
	if len(raw) == 0 {
		return nil
	}
	r.Call = &approval.Call{}
	if err := json.Unmarshal(raw, r.Call); err != nil {
		return fmt.Errorf("审批 %s 的调用无法解析: %w", r.ID, err)
	}
	return nil
}

// DecideApprovalTx 在调用方事务里落定人对一次审批的决定（调用方已锁住任务行）：先改审批，
// 再改节点——
//
//   - 批准动作：awaiting_approval → open，由执行者重新认领后原样执行被批准的调用、从断点继续；
//   - 驳回动作：→ rejected（否决方 user，只否决这一步），规划者不再提出等效动作；
//   - 批准假设：验证状态 → pending，评估者照常领取；
//   - 驳回假设：→ refuted（not_approved），对话历史不保留。
//
// 审批不存在或不属于该任务返回 approval.ErrNotFound；已决定、已收回或节点已不在等批准返回
// approval.ErrSettled。
func DecideApprovalTx(ctx context.Context, tx pgx.Tx, taskID, approvalID string, d ApprovalDecision) (approval.Request, error) {
	cur, err := lockApproval(ctx, tx, taskID, approvalID)
	if err != nil {
		return approval.Request{}, err
	}
	if cur.Status != approval.StatusPending {
		return approval.Request{}, fmt.Errorf("%w（%s）", approval.ErrSettled, cur.Status)
	}
	awaiting, err := nodeAwaiting(ctx, tx, cur)
	if err != nil {
		return approval.Request{}, err
	}
	if !awaiting {
		return approval.Request{}, fmt.Errorf("%w：节点已不在等批准", approval.ErrSettled)
	}
	status := approval.StatusRejected
	if d.Approve {
		status = approval.StatusApproved
	}
	decided, err := markDecided(ctx, tx, cur, status, d)
	if err != nil {
		return approval.Request{}, err
	}
	if err := applyDecisionToNode(ctx, tx, cur, d); err != nil {
		return approval.Request{}, err
	}
	return decided, nil
}

// memApprovalLog 是内存后端（pool 为 nil，测试用）的审批记录。
type memApprovalLog struct {
	mu          sync.Mutex
	byID        map[string]approval.Request
	checkpoints map[string]json.RawMessage
}

func (l *memApprovalLog) put(r approval.Request, checkpoint json.RawMessage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byID == nil {
		l.byID = map[string]approval.Request{}
		l.checkpoints = map[string]json.RawMessage{}
	}
	l.byID[r.ID] = r
	l.checkpoints[r.ID] = checkpoint
}

func (l *memApprovalLog) get(id string) (approval.Request, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, ok := l.byID[id]
	return r, ok
}

// decide 改内存审批的状态（测试模拟人的决定）。
func (l *memApprovalLog) decide(id string, status approval.Status, note string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r, ok := l.byID[id]; ok {
		now := time.Now()
		r.Status, r.Note, r.DecidedAt = status, note, &now
		l.byID[id] = r
	}
}

func (l *memApprovalLog) take(nodeID string) *Resumption {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, r := range l.byID {
		if r.NodeID == nodeID && r.Subject == approval.SubjectAction && r.Status == approval.StatusApproved && r.ExecutedAt == nil {
			now := time.Now()
			r.ExecutedAt = &now
			l.byID[id] = r
			cp := l.checkpoints[id]
			delete(l.checkpoints, id)
			return &Resumption{Approval: r, Checkpoint: cp}
		}
	}
	return nil
}

// DecideApprovalInMemory 只用于内存后端的测试：模拟人的决定（批准 → 动作回到待执行、假设
// 回到待验证；驳回 → 动作否决、假设出圈）。
func (s *Store) DecideApprovalInMemory(ctx context.Context, approvalID string, d ApprovalDecision) error {
	r, ok := s.memApprovals.get(approvalID)
	if !ok {
		return approval.ErrNotFound
	}
	status := approval.StatusRejected
	if d.Approve {
		status = approval.StatusApproved
	}
	s.memApprovals.decide(approvalID, status, d.Note)
	if r.Subject == approval.SubjectClaim {
		mark := map[string]interface{}{metaVerification: string(VerificationPending)}
		if !d.Approve {
			mark = map[string]interface{}{
				metaVerification: string(VerificationRefuted), "refute_reason": RefuteNotApproved, "refute_detail": d.Note,
			}
		}
		return s.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{{
			TaskID: r.TaskID, NodeID: r.NodeID, Metadata: mark,
			Guard: map[string]string{metaVerification: string(VerificationAwaitingApproval)},
		}}})
	}
	to := StateOpen
	changes := core.GraphChangeSet{}
	if !d.Approve {
		to = StateRejected
		changes.Annotations = []core.GraphNodeAnnotation{{TaskID: r.TaskID, NodeID: r.NodeID, Metadata: map[string]interface{}{
			"state_reason": d.Note, metaRejectedBy: string(SourceUser), metaRejectedScope: string(RejectStep),
		}}}
	}
	changes.Transitions = []core.GraphStateTransition{{
		TaskID: r.TaskID, NodeID: r.NodeID, From: string(StateAwaitingApproval), To: string(to),
	}}
	return s.graphStore.ApplyChangeSet(ctx, changes)
}
