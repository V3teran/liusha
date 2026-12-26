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

// metaApprovalID 是动作或假设上最近一次审批的 ID：挂起时写入，之后作为历史保留。
const metaApprovalID = "approval_id"

// ApprovalID 返回动作或假设最近一次审批的 ID（没有为空）。
func (n *Node) ApprovalID() string { return metadataString(n.Metadata, metaApprovalID) }

// Reviewed 报告动作是否经人审过、还没做完：带着审批 ID、不在待批准，也没有结束——人决定过它
// 被拦下的调用，执行者从断点继续（批准，或只驳回那一调用；连动作一起否决的回到待执行，交回
// 已经查明的事实后以否决收尾，同样只认人的决定）。人看过这个动作，监察者不能否决它；它带着
// 断点在等，派发与用户指派的动作同档。
func (n *Node) Reviewed() bool {
	return n.IsAction() && n.ApprovalID() != "" && n.State != nil &&
		*n.State != StateAwaitingApproval && !n.State.IsTerminal()
}

// AwaitingApproval 报告动作是否在等人的批准（审批已建、人还没有决定）。
func (n *Node) AwaitingApproval() bool {
	return n.State != nil && *n.State == StateAwaitingApproval
}

// WithdrawableByPlanner 报告规划者能否单方面收回这个动作（收尾、关闭方向）：只有它自己
// 排出、人没有介入过的。用户指派的与经人审过的动作照常做完——人介入过的工作不由智能体单方面
// 丢掉（实测驳回后任务被唤醒，规划者读到「人驳回的操作」随即停止探索，把正从断点续跑的动作
// 连同挂起前查明的事实一起收回了）。待批准的同样收不得：审批在等人的决定，规划者收尾把它
// 收回等于悄悄取消一次「要先问人」的操作——收尾时它留在图上，运行协调器按停驻收场，等人的决定。
func (n *Node) WithdrawableByPlanner() bool {
	return n.SourceType == SourcePlanner && !n.Reviewed() && !n.AwaitingApproval()
}

// SuspendAction 把本 run 持有的动作挂起等人批准：running → awaiting_approval，记下审批 ID，同一
// 事务里建审批（被拦下的调用、比中规则的操作与挂起时运行时交出的检查点）。动作已不由本 run
// 持有时返回 ErrActionNotHeld，什么都不写。
func (s *Store) SuspendAction(ctx context.Context, taskID, actionID, runID string, d approval.Draft) (approval.Request, error) {
	req := newApprovalRequest(taskID, actionID, approval.RequestedByExecutor, d)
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

// SuspendVerification 把 runID 认领的一条验证中的假设挂起等人批准：验证要做的一次调用被拦下，
// 假设转为待批准，同一事务里建审批（检查点为空表示验证还没开始——复现之前的机器预跑被拦下，
// 批准后从头验证）。以「仍验证中、且仍由 runID 认领」为前置，与 SettleHypothesis 同一个原则：
// 前提不成立（另一轮先落定了它，或它已被交还、由后继 run 重新认领）时返回 ErrHypothesisSettled，
// 什么都不写。
func (s *Store) SuspendVerification(ctx context.Context, taskID, hypothesisID, runID string, d approval.Draft) (approval.Request, error) {
	req := newApprovalRequest(taskID, hypothesisID, approval.RequestedByEvaluator, d)
	changes := core.GraphChangeSet{Annotations: []core.GraphNodeAnnotation{{
		TaskID: taskID, NodeID: hypothesisID,
		Metadata: map[string]interface{}{
			metaVerification: string(VerificationAwaitingApproval),
			metaApprovalID:   req.ID,
		},
		Guard: map[string]string{
			metaVerification:    string(VerificationVerifying),
			metaVerifyClaimedBy: runID,
		},
	}}}
	if err := s.applyWithApproval(ctx, changes, req, d.Rule.ID, d.Checkpoint); err != nil {
		if errors.Is(err, core.ErrGraphStateConflict) {
			return approval.Request{}, fmt.Errorf("%w: %s", ErrHypothesisSettled, hypothesisID)
		}
		return approval.Request{}, err
	}
	return req, nil
}

func newApprovalRequest(taskID, nodeID string, by approval.Requester, d approval.Draft) approval.Request {
	return approval.Request{
		ID: uuid.NewString(), TaskID: taskID, NodeID: nodeID, RequestedBy: by,
		RuleCode: d.Rule.Code, RuleName: d.Rule.Name, Reason: d.Reason,
		Call: d.Call, Operations: d.Operations, Status: approval.StatusPending, CreatedAt: time.Now(),
	}
}

// applyWithApproval 在一个事务里应用图变更并建审批：节点进入等批准与审批待批准是同一个事实，
// 一同落定或都不落定。
func (s *Store) applyWithApproval(ctx context.Context, changes core.GraphChangeSet, req approval.Request, ruleID string, checkpoint json.RawMessage) error {
	if len(req.Operations) == 0 {
		return fmt.Errorf("审批须带比中规则的操作（节点 %s）", req.NodeID)
	}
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
	call, err := json.Marshal(req.Call)
	if err != nil {
		return fmt.Errorf("编码审批的调用: %w", err)
	}
	ops, err := json.Marshal(req.Operations)
	if err != nil {
		return fmt.Errorf("编码审批的操作: %w", err)
	}
	var cp []byte
	if len(checkpoint) > 0 {
		cp = checkpoint
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := applier.ApplyChangeSetTx(ctx, tx, changes); err != nil {
			return err
		}
		return insertApproval(ctx, tx, req, ruleID, call, ops, cp)
	})
}

// Resumption 是人决定后从断点继续所需的一切：审批（含被拦下的调用、决定与人的批注或理由）与
// 挂起时的检查点（运行时交出，对这里不透明；为空表示被拦下时运行还没开始，从头开始）。
type Resumption struct {
	Approval   approval.Request
	Checkpoint json.RawMessage
}

// heldByRun 报告动作是否正由 runID 持有（running 且认领者是它）。
func (s *Store) heldByRun(ctx context.Context, actionID, runID string) bool {
	n, err := s.GetNode(ctx, actionID)
	if err != nil || n.State == nil || *n.State != StateRunning {
		return false
	}
	return metadataString(n.Metadata, metaClaimedBy) == runID
}

// awaitingVerification 报告假设是否可继续验证（人批准后回到 pending，评估者抢占后为 verifying）。
func (s *Store) awaitingVerification(ctx context.Context, hypothesisID string) bool {
	n, err := s.GetNode(ctx, hypothesisID)
	return err == nil && (n.HasVerificationStatus(VerificationPending) || n.HasVerificationStatus(VerificationVerifying))
}

// sqlTakeDecision 取走节点上人已决定、还没续跑的审批：动作须正由本 run 持有（running 且认领者是
// 它），假设须回到待验证。记下续跑时刻、清掉检查点，一并返回旧的检查点。只取最近决定的那一条：
// 调用方只接得住一个决定，一次改掉多条而只交回其中一条，其余的断点就悄悄丢了。
var sqlTakeDecision = `
	WITH target AS (
		SELECT ap.id, ap.checkpoint FROM approval ap
		 WHERE ap.task_id = $1 AND ap.node_id = $2
		   AND ap.status IN ('approved', 'rejected') AND ap.resumed_at IS NULL
		   AND EXISTS (SELECT 1 FROM exploration_node n
		                WHERE n.id = $2
		                  AND ((n.kind = 'action' AND n.state = 'running' AND n.metadata->>'claimed_by' = $3)
		                    OR (n.kind = 'observation'
		                        AND n.metadata->>'verification_status' IN ('pending', 'verifying'))))
		 ORDER BY ap.decided_at DESC
		 LIMIT 1
		   FOR UPDATE OF ap
	)
	UPDATE approval ap SET resumed_at = now(), checkpoint = NULL
	  FROM target WHERE ap.id = target.id
	RETURNING target.checkpoint, ` + approval.Columns("ap")

// TakeDecision 取走节点上人已决定、还没续跑的审批：记下续跑时刻、清掉检查点，一并返回——每个
// 决定至多续跑一次。动作须仍由 runID 持有；假设须回到待验证（runID 不用）。没有可取的（没有
// 已决定的审批，或已经取走）返回 nil。
func (s *Store) TakeDecision(ctx context.Context, taskID, nodeID, runID string) (*Resumption, error) {
	if s.pool == nil {
		if !s.heldByRun(ctx, nodeID, runID) && !s.awaitingVerification(ctx, nodeID) {
			return nil, nil
		}
		s.memWithdrawStale(ctx, taskID)
		return s.memApprovals.take(taskID, nodeID), nil
	}
	var res Resumption
	var checkpoint []byte
	dest, decode := approval.ScanInto(&res.Approval)
	err := s.pool.QueryRow(ctx, sqlTakeDecision, taskID, nodeID, runID).Scan(append([]any{&checkpoint}, dest...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("取走人对审批的决定: %w", err)
	}
	if err := decode(); err != nil {
		return nil, err
	}
	res.Checkpoint = checkpoint
	return &res, nil
}

// TaskApprovals 返回任务的全部审批（按建立的先后）。工具链上的拦截据其中已决定的那些判断人对同一个
// 操作决定过没有（approval.Assess）；执行者、评估者与规划者据它知道哪些操作人驳回了
// （approval.RejectedInForce）。
func (s *Store) TaskApprovals(ctx context.Context, taskID string) ([]approval.Request, error) {
	if s.pool == nil {
		s.memWithdrawStale(ctx, taskID)
		return s.memApprovals.ofTask(taskID), nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+approval.Columns("")+`
		  FROM approval WHERE task_id = $1
		 ORDER BY created_at`, taskID)
	if err != nil {
		return nil, fmt.Errorf("读取任务 %s 的审批: %w", taskID, err)
	}
	defer rows.Close()
	var out []approval.Request
	for rows.Next() {
		var r approval.Request
		dest, decode := approval.ScanInto(&r)
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("读取任务 %s 的审批: %w", taskID, err)
		}
		if err := decode(); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Approval 按 ID 读一次审批。不存在返回 approval.ErrNotFound。
func (s *Store) Approval(ctx context.Context, id string) (approval.Request, error) {
	if s.pool == nil {
		r, ok := s.memApprovals.get(id)
		if !ok {
			return approval.Request{}, approval.ErrNotFound
		}
		s.memWithdrawStale(ctx, r.TaskID)
		r, _ = s.memApprovals.get(id)
		return r, nil
	}
	var r approval.Request
	dest, decode := approval.ScanInto(&r)
	err := s.pool.QueryRow(ctx, `SELECT `+approval.Columns("")+` FROM approval WHERE id = $1`, id).Scan(dest...)
	if errors.Is(err, pgx.ErrNoRows) {
		return approval.Request{}, approval.ErrNotFound
	}
	if err != nil {
		return approval.Request{}, fmt.Errorf("读取审批 %s: %w", id, err)
	}
	return r, decode()
}

// NodeApprovals 返回任务里有过审批的节点各自最近一次的那次审批（节点上记着的审批 ID 指向
// 的），按节点 ID 索引。探索图接口据此在节点上带出审批：图上只看得见节点此刻等不等批准，人
// 决定过没有、决定是什么，只在审批表里。
func (s *Store) NodeApprovals(ctx context.Context, taskID string) (map[string]approval.Request, error) {
	out := make(map[string]approval.Request)
	if s.pool == nil {
		s.memWithdrawStale(ctx, taskID)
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
		SELECT n.id, `+approval.Columns("a")+`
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
		dest, decode := approval.ScanInto(&r)
		if err := rows.Scan(append([]any{&nodeID}, dest...)...); err != nil {
			return nil, fmt.Errorf("读取任务 %s 节点上的审批: %w", taskID, err)
		}
		if err := decode(); err != nil {
			return nil, err
		}
		out[nodeID] = r
	}
	return out, rows.Err()
}

// DecideApprovalTx 在调用方事务里落定人对一次审批的决定（调用方已锁住任务行）：先改审批，
// 再改节点——
//
//   - 动作（批准或驳回）：awaiting_approval → open，由执行者重新认领后从断点继续——批准则原样
//     执行被拦下的调用、交还它的结果，驳回则不执行、交还人的理由。驳回的是那一次调用而不是
//     动作：动作已经做的不丢，其余部分照常做完；人连动作一起否决的（VetoAction）记在审批上，
//     执行者认领后据此只交回已查明的事实（见 executor）；
//   - 假设批准：验证状态 → pending，评估者领取后从断点继续（没有断点的从头验证）；
//   - 假设驳回：→ inconclusive（not_approved）：验证要的正是这一步，主张没有被检验，不是被证伪。
//
// 审批不存在或不属于该任务返回 approval.ErrNotFound；已决定、已收回或节点已不在等批准返回
// approval.ErrSettled；连动作一起否决用在了批准或假设的申请上返回 approval.ErrVetoNotAllowed。
//
// 拿锁的顺序是先节点行、再审批行，与收回的路径一致：收回是「节点状态变化 → 触发器把审批落成
// 已收回」，先拿节点行的锁、再去改审批行。规划者的收尾与关闭方向不经过任务行锁，可以和人的
// 决定并发；两边锁序相反时撞上就互相等死锁，数据库会中止其中一方。所以这里读审批时不加行锁
// （readApproval），先锁节点（nodeAwaiting），审批行的锁留给落决定的那次更新（markDecided）。
func DecideApprovalTx(ctx context.Context, tx pgx.Tx, taskID, approvalID string, d approval.Decision) (approval.Request, error) {
	cur, err := readApproval(ctx, tx, taskID, approvalID)
	if err != nil {
		return approval.Request{}, err
	}
	if cur.Status != approval.StatusPending {
		return approval.Request{}, fmt.Errorf("%w（%s）", approval.ErrSettled, cur.Status)
	}
	if err := d.Validate(cur); err != nil {
		return approval.Request{}, err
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

// SettledTogether 从 pending（本任务其余待批准的审批）里挑出随 decided 这次决定一并落定的：人对
// 一个操作的决定在本任务里作数，同一个操作的别的申请不再问第二遍。一次申请比中规则的操作，人最近
// 一次的决定（history 加上这一次）里有一个是驳回，它就随之驳回；全都批准过，它就随之批准；还有
// 人没决定过的操作，它留着等人。
func SettledTogether(decided approval.Request, history, pending []approval.Request) map[string]bool {
	all := append(append([]approval.Request{}, history...), decided)
	out := map[string]bool{}
	for _, p := range pending {
		if p.ID == decided.ID || p.Status != approval.StatusPending {
			continue
		}
		approveAll, rejectOne := true, false
		for _, op := range p.Operations {
			last, ok := approval.LatestDecision(all, op)
			switch {
			case !ok:
				approveAll = false
			case last.Status == approval.StatusRejected:
				rejectOne = true
			}
		}
		switch {
		case rejectOne:
			out[p.ID] = false
		case approveAll:
			out[p.ID] = true
		}
	}
	return out
}

// memApprovalLog 是内存后端（pool 为 nil，测试用）的审批记录。
type memApprovalLog struct {
	mu   sync.Mutex
	byID map[string]approval.Request
	// order 是审批建立的先后，与 byID 的键一一对应。
	order       []string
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
	l.order = append(l.order, r.ID)
	l.checkpoints[r.ID] = checkpoint
}

func (l *memApprovalLog) get(id string) (approval.Request, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, ok := l.byID[id]
	return r, ok
}

// ofTask 按建立的先后给出一个任务的审批。先后按记下的建立顺序，不按 CreatedAt 排：时钟粒度粗的
// 平台（Windows）上连续建立的两条审批时刻相同，按时刻排先后就不确定。
func (l *memApprovalLog) ofTask(taskID string) []approval.Request {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []approval.Request
	for _, id := range l.order {
		if r := l.byID[id]; r.TaskID == taskID {
			out = append(out, r)
		}
	}
	return out
}

// decide 改内存审批的状态（测试模拟人的决定）。决定的时刻严格递增，与真实后端同一口径：先后
// 以生效的先后为准——时钟粒度粗的平台（Windows）上连续两次取到的时刻可能相同。
func (l *memApprovalLog) decide(id string, status approval.Status, note string, vetoAction bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r, ok := l.byID[id]; ok {
		now := time.Now()
		if l.lastDecided != nil && !now.After(*l.lastDecided) {
			now = l.lastDecided.Add(time.Nanosecond)
		}
		l.lastDecided = &now
		r.Status, r.Note, r.DecidedAt, r.VetoAction = status, note, &now, vetoAction
		l.byID[id] = r
	}
}

// take 取走节点上最近决定、还没续跑的那一条（与 sqlTakeDecision 同一口径）。
func (l *memApprovalLog) take(taskID, nodeID string) *Resumption {
	l.mu.Lock()
	defer l.mu.Unlock()
	pick := ""
	for _, id := range l.order {
		r := l.byID[id]
		if r.TaskID != taskID || r.NodeID != nodeID || !r.Decided() || r.ResumedAt != nil {
			continue
		}
		if pick == "" || r.DecidedAt.After(*l.byID[pick].DecidedAt) {
			pick = id
		}
	}
	if pick == "" {
		return nil
	}
	r := l.byID[pick]
	now := time.Now()
	r.ResumedAt = &now
	l.byID[pick] = r
	cp := l.checkpoints[pick]
	delete(l.checkpoints, pick)
	return &Resumption{Approval: r, Checkpoint: cp}
}

// withdraw 把仍待批准的审批落成已收回。
func (l *memApprovalLog) withdraw(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r, ok := l.byID[id]; ok && r.Status == approval.StatusPending {
		r.Status = approval.StatusWithdrawn
		l.byID[id] = r
	}
}

// memWithdrawStale 是内存后端对触发器 trg_expl_node_withdraw_approval 的对应：节点经任何路径离开
// 待批准（收尾、关闭方向、目标调整撤回、任务结束），它上面待批准的审批就是已收回。触发器在写节点
// 的同一事务里落定，内存后端在读审批之前补上——不补的话测试里收回过的审批还是待批准，能被批准、
// 能被取走，测的是生产里走不到的状态。
func (s *Store) memWithdrawStale(ctx context.Context, taskID string) {
	for _, r := range s.memApprovals.ofTask(taskID) {
		if r.Status != approval.StatusPending {
			continue
		}
		if !s.memNodeAwaiting(ctx, r) {
			s.memApprovals.withdraw(r.ID)
		}
	}
}

// memNodeAwaiting 报告审批的节点是否还在等批准：动作在 awaiting_approval，假设的验证状态是待批准。
func (s *Store) memNodeAwaiting(ctx context.Context, r approval.Request) bool {
	n, err := s.GetNode(ctx, r.NodeID)
	if err != nil {
		return false
	}
	if r.RequestedBy == approval.RequestedByEvaluator {
		return n.HasVerificationStatus(VerificationAwaitingApproval)
	}
	return n.State != nil && *n.State == StateAwaitingApproval
}

// DecideApprovalInMemory 只用于内存后端的测试：模拟人的决定（动作回到待执行；假设批准回到
// 待验证、驳回落为无定论）。与 DecideApprovalTx 同样把关：审批须仍待批准、节点须仍在等批准，
// 否则按已处理报（approval.ErrSettled）、什么都不改；先改节点，节点改成了才记下决定——不留
// 「审批已决定、节点没跟上」的半状态。
func (s *Store) DecideApprovalInMemory(ctx context.Context, approvalID string, d approval.Decision) error {
	r, ok := s.memApprovals.get(approvalID)
	if !ok {
		return approval.ErrNotFound
	}
	s.memWithdrawStale(ctx, r.TaskID)
	if r, _ = s.memApprovals.get(approvalID); r.Status != approval.StatusPending {
		return fmt.Errorf("%w：审批已不在待批准", approval.ErrSettled)
	}
	if err := d.Validate(r); err != nil {
		return err
	}
	status := approval.StatusRejected
	if d.Approve {
		status = approval.StatusApproved
	}
	var change core.GraphChangeSet
	if r.RequestedBy == approval.RequestedByEvaluator {
		mark := map[string]interface{}{metaVerification: string(VerificationPending)}
		if !d.Approve {
			mark = map[string]interface{}{
				metaVerification: string(VerificationInconclusive), "inconclusive_reason": InconclusiveNotApproved, "inconclusive_detail": d.Note,
			}
		}
		change.Annotations = []core.GraphNodeAnnotation{{
			TaskID: r.TaskID, NodeID: r.NodeID, Metadata: mark,
			Guard: map[string]string{metaVerification: string(VerificationAwaitingApproval)},
		}}
	} else {
		change.Transitions = []core.GraphStateTransition{{
			TaskID: r.TaskID, NodeID: r.NodeID, From: string(StateAwaitingApproval), To: string(StateOpen),
		}}
	}
	if err := s.graphStore.ApplyChangeSet(ctx, change); err != nil {
		return fmt.Errorf("%w：节点已不在等批准（%w）", approval.ErrSettled, err)
	}
	s.memApprovals.decide(approvalID, status, d.Note, d.VetoAction)
	return nil
}
