package explorationgraph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/framework/core"
)

// metaApprovalID 是动作上最近一次审批的 ID：挂起时写入，之后作为历史保留。
const metaApprovalID = "approval_id"

// InconclusiveNotApproved 是假设无定论的一种原因：人驳回了它的复现配方——复现要做的操作人
// 不允许，主张没有被检验。规划者不得原方向重提。
const InconclusiveNotApproved = "not_approved"

// ApprovalID 返回动作最近一次审批的 ID（没有申请过为空）。
func (n *Node) ApprovalID() string { return metadataString(n.Metadata, metaApprovalID) }

// Reviewed 报告动作是否经人审过、还没做完：带着审批 ID、不在待批准，也没有结束——待批准的
// 动作只有人的决定（批准或驳回）能迁回待执行，执行者从断点继续。人看过这个动作、让它往下做，
// 监察者不能否决它；它带着断点在等，派发与用户指派的动作同档。
func (n *Node) Reviewed() bool {
	return n.IsAction() && n.ApprovalID() != "" && n.State != nil &&
		*n.State != StateAwaitingApproval && !n.State.IsTerminal()
}

// WithdrawableByPlanner 报告规划者能否单方面收回这个动作（停止探索、关闭方向）：只有它自己
// 排出、人没有介入过的。用户指派的与经人审过的动作照常做完——人介入过的工作不由智能体单方面
// 丢掉（实测驳回后任务被唤醒，规划者读到「人驳回的操作」随即停止探索，把正从断点续跑的动作
// 连同挂起前查明的事实一起收回了）。
func (n *Node) WithdrawableByPlanner() bool {
	return n.SourceType == SourcePlanner && !n.Reviewed()
}

// ApprovalDecision 是人对一次审批的决定。
type ApprovalDecision struct {
	Approve bool
	By      string // 决定人
	Note    string // 批准时的批注（可空）；驳回时的理由（必填，调用方校验）
}

// SuspendForApproval 把本 run 持有的动作挂起等人批准：running → awaiting_approval，记下审批
// ID，同一事务里建审批（要执行的调用与挂起时运行时交出的检查点）。动作已不由本 run 持有时
// 返回 ErrActionNotHeld，什么都不写。
func (s *Store) SuspendForApproval(ctx context.Context, taskID, actionID, runID string, d approval.Draft) (approval.Request, error) {
	if d.Call == nil {
		return approval.Request{}, fmt.Errorf("执行前的申请须带要执行的调用（动作 %s）", actionID)
	}
	req := newApprovalRequest(taskID, actionID, approval.SubjectAction, approval.RequestedByExecutor, d)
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
	req := newApprovalRequest(node.TaskID, node.ID, approval.SubjectClaim, approval.RequestedByExecutor,
		approval.Draft{Rule: d.Rule, Reason: d.Reason})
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

func newApprovalRequest(taskID, nodeID string, subject approval.Subject, by approval.Requester, d approval.Draft) approval.Request {
	return approval.Request{
		ID: uuid.NewString(), TaskID: taskID, NodeID: nodeID, Subject: subject, RequestedBy: by,
		RuleCode: d.Rule.Code, RuleName: d.Rule.Name, RuleCondition: d.Rule.Condition,
		Reason: d.Reason, Call: d.Call, Status: approval.StatusPending, CreatedAt: time.Now(),
	}
}

// HoldClaimForApproval 把一条待验证的假设转为待批准，同一事务里建审批：评估者在复现之前核对
// 配方，发现含审批规则所指的操作、而执行者没有为它申请——人批准之前不复现。申请方记为评估者。
// 假设已不在待验证（另一轮验证先落定了它）时返回 ErrHypothesisSettled，什么都不写。
func (s *Store) HoldClaimForApproval(ctx context.Context, taskID, claimID string, d approval.Draft) (approval.Request, error) {
	req := newApprovalRequest(taskID, claimID, approval.SubjectClaim, approval.RequestedByEvaluator,
		approval.Draft{Rule: d.Rule, Reason: d.Reason})
	changes := core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{{
		TaskID: taskID, NodeID: claimID,
		Metadata: map[string]interface{}{
			metaVerification: string(VerificationAwaitingApproval),
			metaApprovalID:   req.ID,
		},
		Guard: map[string]string{metaVerification: string(VerificationPending)},
	}}}
	if err := s.applyWithApproval(ctx, changes, req, d.Rule.ID, nil); err != nil {
		if errors.Is(err, core.ErrGraphStateConflict) {
			return approval.Request{}, fmt.Errorf("%w: %s", ErrHypothesisSettled, claimID)
		}
		return approval.Request{}, err
	}
	return req, nil
}

// applyWithApproval 在一个事务里应用图变更并建审批：节点进入等批准与审批待批准是同一个事实，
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

// Resumption 是人决定后从断点继续所需的一切：审批（含申请的调用、决定与人的批注或理由）与
// 挂起时的检查点（运行时交出，对这里不透明）。
type Resumption struct {
	Approval   approval.Request
	Checkpoint json.RawMessage
}

// heldByRun 报告动作是否正由 runID 持有（running 且认领者是它）。内存后端取走决定的前置，与 PG
// 上 TakeDecision 语句里的核对同一口径：只有持有动作的 run 取得到。
func (s *Store) heldByRun(ctx context.Context, actionID, runID string) bool {
	n, err := s.GetNode(ctx, actionID)
	if err != nil || n.State == nil || *n.State != StateRunning {
		return false
	}
	return metadataString(n.Metadata, metaClaimedBy) == runID
}

// TakeDecision 取走本 run 刚认领的动作上人已决定、还没续跑的审批：记下续跑时刻、清掉检查点，
// 一并返回——每个决定至多续跑一次，被批准的调用至多执行一次，取走之后运行中断也不会
// 重放。没有可取的（从未申请，或已经取走）返回 nil。动作须仍由本 run 持有。
func (s *Store) TakeDecision(ctx context.Context, taskID, actionID, runID string) (*Resumption, error) {
	if s.pool == nil {
		if !s.heldByRun(ctx, actionID, runID) {
			return nil, nil
		}
		return s.memApprovals.take(taskID, actionID), nil
	}
	var res Resumption
	var checkpoint []byte
	var call []byte
	a := &res.Approval
	err := s.pool.QueryRow(ctx, `
		WITH target AS (
			SELECT ap.id, ap.checkpoint FROM approval ap
			 WHERE ap.task_id = $1 AND ap.node_id = $2 AND ap.subject = 'action'
			   AND ap.status IN ('approved', 'rejected') AND ap.resumed_at IS NULL
			   AND EXISTS (SELECT 1 FROM exploration_node n
			                WHERE n.id = $2 AND n.state = 'running' AND n.metadata->>'claimed_by' = $3)
			   FOR UPDATE OF ap
		)
		UPDATE approval ap SET resumed_at = now(), checkpoint = NULL
		  FROM target WHERE ap.id = target.id
		RETURNING target.checkpoint, ap.id, ap.task_id, ap.node_id, ap.subject, ap.requested_by, ap.rule_code, ap.rule_name,
		          ap.rule_condition, ap.reason, ap.call, ap.status, ap.note, ap.decided_by, ap.decided_at,
		          ap.resumed_at, ap.created_at`,
		taskID, actionID, runID).Scan(&checkpoint, &a.ID, &a.TaskID, &a.NodeID, &a.Subject, &a.RequestedBy, &a.RuleCode, &a.RuleName,
		&a.RuleCondition, &a.Reason, &call, &a.Status, &a.Note, &a.DecidedBy, &a.DecidedAt, &a.ResumedAt, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("取走人对审批的决定: %w", err)
	}
	if err := decodeCall(call, a); err != nil {
		return nil, err
	}
	res.Checkpoint = checkpoint
	return &res, nil
}

// RejectedCalls 返回任务里人驳回过、至今仍然作数的执行前申请（按申请先后）：驳回的是那一次
// 调用，动作照常做完，规划者据此知道哪些操作人不允许、不再安排需要它或等效操作的动作。
// 人的最新决定作数：同一次调用后来又被批准（如用户指派的动作里再申请），先前的驳回不再列。
// 先后按决定时刻比，决定时刻取的是写入时的时钟（见 markDecided）：先后即生效的先后。
func (s *Store) RejectedCalls(ctx context.Context, taskID string) ([]approval.Request, error) {
	if s.pool == nil {
		s.memApprovals.mu.Lock()
		defer s.memApprovals.mu.Unlock()
		var all []approval.Request
		for _, r := range s.memApprovals.byID {
			if r.TaskID == taskID && r.Subject == approval.SubjectAction {
				all = append(all, r)
			}
		}
		sort.Slice(all, func(i, j int) bool { return all[i].CreatedAt.Before(all[j].CreatedAt) })
		var out []approval.Request
		for _, r := range all {
			if r.Status == approval.StatusRejected && !liftedByLaterApproval(all, r) {
				out = append(out, r)
			}
		}
		return out, nil
	}
	// 驳回之后（按决定的时间）同一调用又被批准的，不再列。
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.task_id, a.node_id, a.subject, a.requested_by, a.rule_code, a.rule_name, a.rule_condition, a.reason, a.call,
		       a.status, a.note, a.decided_by, a.decided_at, a.resumed_at, a.created_at
		  FROM approval a
		 WHERE a.task_id = $1 AND a.subject = 'action' AND a.status = 'rejected'
		   AND NOT EXISTS (
		       SELECT 1 FROM approval b
		        WHERE b.task_id = a.task_id AND b.subject = 'action' AND b.status = 'approved'
		          AND b.decided_at > a.decided_at
		          AND b.call->>'tool' = a.call->>'tool' AND b.call->'arguments' = a.call->'arguments')
		 ORDER BY a.created_at`, taskID)
	if err != nil {
		return nil, fmt.Errorf("读取任务 %s 人驳回的申请: %w", taskID, err)
	}
	defer rows.Close()
	var out []approval.Request
	for rows.Next() {
		var r approval.Request
		var call []byte
		if err := rows.Scan(&r.ID, &r.TaskID, &r.NodeID, &r.Subject, &r.RequestedBy, &r.RuleCode, &r.RuleName, &r.RuleCondition,
			&r.Reason, &call, &r.Status, &r.Note, &r.DecidedBy, &r.DecidedAt, &r.ResumedAt, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("读取任务 %s 人驳回的申请: %w", taskID, err)
		}
		if err := decodeCall(call, &r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// liftedByLaterApproval 报告一次被驳回的申请是否已被其后的批准解除：同一任务里同一次调用在它
// 之后（按决定的时间）获准。
func liftedByLaterApproval(all []approval.Request, rejected approval.Request) bool {
	for _, later := range all {
		if later.Status == approval.StatusApproved && later.DecidedAt != nil && rejected.DecidedAt != nil &&
			later.DecidedAt.After(*rejected.DecidedAt) && later.Call.Equal(rejected.Call) {
			return true
		}
	}
	return false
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
		SELECT id, task_id, node_id, subject, requested_by, rule_code, rule_name, rule_condition, reason, call,
		       status, note, decided_by, decided_at, resumed_at, created_at
		  FROM approval WHERE id = $1`, id).Scan(&r.ID, &r.TaskID, &r.NodeID, &r.Subject, &r.RequestedBy, &r.RuleCode, &r.RuleName,
		&r.RuleCondition, &r.Reason, &call, &r.Status, &r.Note, &r.DecidedBy, &r.DecidedAt, &r.ResumedAt, &r.CreatedAt)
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

// NodeApprovals 返回任务里申请过审批的节点各自最近一次的那次审批（节点上记着的审批 ID 指向
// 的），按节点 ID 索引。探索图接口据此在节点上带出审批：图上只看得见节点此刻等不等批准，人
// 决定过没有、决定是什么，只在审批表里。
func (s *Store) NodeApprovals(ctx context.Context, taskID string) (map[string]approval.Request, error) {
	out := make(map[string]approval.Request)
	if s.pool == nil {
		nodes, err := s.ListNodesByTask(ctx, taskID, "")
		if err != nil {
			return nil, err
		}
		for i := range nodes {
			if id := nodes[i].ApprovalID(); id != "" {
				if r, ok := s.memApprovals.get(id); ok {
					out[nodes[i].ID] = r
				}
			}
		}
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT n.id, a.id, a.task_id, a.node_id, a.subject, a.requested_by, a.rule_code, a.rule_name, a.rule_condition, a.reason, a.call,
		       a.status, a.note, a.decided_by, a.decided_at, a.resumed_at, a.created_at
		  FROM approval a
		  JOIN exploration_node n ON n.id = a.node_id AND n.metadata->>'approval_id' = a.id::text
		 WHERE a.task_id = $1`, taskID)
	if err != nil {
		return nil, fmt.Errorf("读取任务 %s 节点上的审批: %w", taskID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var nodeID string
		var r approval.Request
		var call []byte
		if err := rows.Scan(&nodeID, &r.ID, &r.TaskID, &r.NodeID, &r.Subject, &r.RequestedBy, &r.RuleCode, &r.RuleName,
			&r.RuleCondition, &r.Reason, &call, &r.Status, &r.Note, &r.DecidedBy, &r.DecidedAt, &r.ResumedAt, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("读取任务 %s 节点上的审批: %w", taskID, err)
		}
		if err := decodeCall(call, &r); err != nil {
			return nil, err
		}
		out[nodeID] = r
	}
	return out, rows.Err()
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
//   - 动作（批准或驳回）：awaiting_approval → open，由执行者重新认领后从断点继续——批准则原样
//     执行被批准的调用、交还它的结果，驳回则不执行、交还人的理由。驳回的是那一次调用而不是
//     动作：动作已经做的不丢，其余部分照常做完；规划者从「人驳回的操作」得知不得再安排等效操作；
//   - 批准假设：验证状态 → pending，评估者照常领取；
//   - 驳回假设：→ inconclusive（not_approved）：主张没有被检验，不是被证伪。
//
// 审批不存在或不属于该任务返回 approval.ErrNotFound；已决定、已收回或节点已不在等批准返回
// approval.ErrSettled。
//
// 拿锁的顺序是先节点行、再审批行，与收回的路径一致：收回是「节点状态变化 → 触发器把审批落成
// 已收回」，先拿节点行的锁、再去改审批行。规划者的停止探索与关闭方向不经过任务行锁，可以和人的
// 决定并发；两边锁序相反时撞上就互相等死锁，数据库会中止其中一方。所以这里读审批时不加行锁
// （readApproval），先锁节点（nodeAwaiting），审批行的锁留给落决定的那次更新（markDecided）。
func DecideApprovalTx(ctx context.Context, tx pgx.Tx, taskID, approvalID string, d ApprovalDecision) (approval.Request, error) {
	cur, err := readApproval(ctx, tx, taskID, approvalID)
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
	// lastDecided 是最近一次决定的时刻：下一次决定的时刻取严格更晚的值。
	lastDecided *time.Time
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

// decide 改内存审批的状态（测试模拟人的决定）。决定的时刻严格递增，与真实后端同一口径：先后
// 以生效的先后为准——时钟粒度粗的平台（Windows）上连续两次取到的时刻可能相同。
func (l *memApprovalLog) decide(id string, status approval.Status, note string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r, ok := l.byID[id]; ok {
		now := time.Now()
		if l.lastDecided != nil && !now.After(*l.lastDecided) {
			now = l.lastDecided.Add(time.Nanosecond)
		}
		l.lastDecided = &now
		r.Status, r.Note, r.DecidedAt = status, note, &now
		l.byID[id] = r
	}
}

func (l *memApprovalLog) take(taskID, nodeID string) *Resumption {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, r := range l.byID {
		decided := r.Status == approval.StatusApproved || r.Status == approval.StatusRejected
		if r.TaskID == taskID && r.NodeID == nodeID && r.Subject == approval.SubjectAction && decided && r.ResumedAt == nil {
			now := time.Now()
			r.ResumedAt = &now
			l.byID[id] = r
			cp := l.checkpoints[id]
			delete(l.checkpoints, id)
			return &Resumption{Approval: r, Checkpoint: cp}
		}
	}
	return nil
}

// DecideApprovalInMemory 只用于内存后端的测试：模拟人的决定（动作回到待执行；假设批准回到
// 待验证、驳回出圈）。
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
				metaVerification: string(VerificationInconclusive), "inconclusive_reason": InconclusiveNotApproved, "inconclusive_detail": d.Note,
			}
		}
		return s.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{{
			TaskID: r.TaskID, NodeID: r.NodeID, Metadata: mark,
			Guard: map[string]string{metaVerification: string(VerificationAwaitingApproval)},
		}}})
	}
	return s.graphStore.ApplyChangeSet(ctx, core.GraphChangeSet{Transitions: []core.GraphStateTransition{{
		TaskID: r.TaskID, NodeID: r.NodeID, From: string(StateAwaitingApproval), To: string(StateOpen),
	}}})
}
