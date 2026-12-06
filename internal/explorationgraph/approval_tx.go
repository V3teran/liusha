package explorationgraph

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/approval"
)

// 审批的事务内读写。审批与节点状态同属一个事实，写在调用方的事务里（建审批随图变更一同提交；
// 人的决定在锁住任务行的事务里先改审批、再改节点）。

// insertApproval 建一次待批准的审批。规则在申请与写入之间被删除时不关联规则（申请时的规则
// 原文快照照常记下）。
func insertApproval(ctx context.Context, tx pgx.Tx, req approval.Request, ruleID string, call, checkpoint []byte) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO approval (id, task_id, node_id, subject, requested_by, rule_id, rule_code, rule_name, rule_condition,
		                      reason, call, checkpoint, created_at)
		VALUES ($1, $2, $3, $4, $5, (SELECT id FROM approval_rule WHERE id::text = $6), $7, $8, $9, $10, $11, $12, $13)`,
		req.ID, req.TaskID, req.NodeID, string(req.Subject), string(req.RequestedBy), ruleID, req.RuleCode, req.RuleName,
		req.RuleCondition, req.Reason, call, checkpoint, req.CreatedAt)
	if err != nil {
		return fmt.Errorf("建审批: %w", err)
	}
	return nil
}

// readApproval 读出任务名下的一次审批，不加行锁：它只用来知道审批挂在哪个节点上，真正的锁在
// 后面按「先节点、再审批」的顺序拿（见 DecideApprovalTx）。不存在返回 approval.ErrNotFound。
func readApproval(ctx context.Context, tx pgx.Tx, taskID, approvalID string) (approval.Request, error) {
	var r approval.Request
	var call []byte
	err := tx.QueryRow(ctx, `
		SELECT id, task_id, node_id, subject, requested_by, rule_code, rule_name, rule_condition, reason, call,
		       status, note, decided_by, decided_at, resumed_at, created_at
		  FROM approval WHERE id::text = $1 AND task_id = $2`, approvalID, taskID).
		Scan(&r.ID, &r.TaskID, &r.NodeID, &r.Subject, &r.RequestedBy, &r.RuleCode, &r.RuleName, &r.RuleCondition, &r.Reason, &call,
			&r.Status, &r.Note, &r.DecidedBy, &r.DecidedAt, &r.ResumedAt, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return approval.Request{}, approval.ErrNotFound
	}
	if err != nil {
		return approval.Request{}, fmt.Errorf("读取审批 %s: %w", approvalID, err)
	}
	if err := decodeCall(call, &r); err != nil {
		return approval.Request{}, err
	}
	return r, nil
}

// nodeAwaiting 锁住审批所属的节点，报告它是否还在等批准。
func nodeAwaiting(ctx context.Context, tx pgx.Tx, r approval.Request) (bool, error) {
	var awaiting bool
	err := tx.QueryRow(ctx, `
		SELECT CASE WHEN $2 = 'action' THEN coalesce(state = 'awaiting_approval', false)
		            ELSE coalesce(metadata->>'verification_status' = 'awaiting_approval', false) END
		  FROM exploration_node WHERE id = $1 FOR UPDATE`, r.NodeID, string(r.Subject)).Scan(&awaiting)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("读取审批的节点 %s: %w", r.NodeID, err)
	}
	return awaiting, nil
}

// markDecided 记下决定。审批行的锁在这里才拿（更新时）：只改仍是待批准的那一行，读出之后被别的
// 路径落定了（收回）就没有行可改，按已处理报。决定的时刻取写入时的时钟，不取事务开始的时刻：先后
// 以生效的先后为准——RejectedCalls 据此判断一次驳回是否被后来的批准解除，而两个决定并发时事务
// 开始的先后可能与生效的先后相反（它们在任务行锁上串行，写入有先后）。检查点留着：无论批准还是
// 驳回，执行者都从断点继续（见 TakeDecision）。
func markDecided(ctx context.Context, tx pgx.Tx, r approval.Request, status approval.Status, d ApprovalDecision) (approval.Request, error) {
	var out approval.Request
	var call []byte
	err := tx.QueryRow(ctx, `
		UPDATE approval
		   SET status = $2, note = $3, decided_by = $4, decided_at = clock_timestamp()
		 WHERE id = $1 AND status = 'pending'
		RETURNING id, task_id, node_id, subject, requested_by, rule_code, rule_name, rule_condition, reason, call,
		          status, note, decided_by, decided_at, resumed_at, created_at`,
		r.ID, string(status), d.Note, d.By).
		Scan(&out.ID, &out.TaskID, &out.NodeID, &out.Subject, &out.RequestedBy, &out.RuleCode, &out.RuleName, &out.RuleCondition, &out.Reason, &call,
			&out.Status, &out.Note, &out.DecidedBy, &out.DecidedAt, &out.ResumedAt, &out.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return approval.Request{}, fmt.Errorf("%w：审批已不在待批准", approval.ErrSettled)
	}
	if err != nil {
		return approval.Request{}, fmt.Errorf("记下审批 %s 的决定: %w", r.ID, err)
	}
	if err := decodeCall(call, &out); err != nil {
		return approval.Request{}, err
	}
	return out, nil
}

// 节点跟随决定的三种写法（见 DecideApprovalTx）：动作无论批准还是驳回都回到待执行，由执行者
// 重新认领后从断点继续——决定只改变交还给它的那条工具结果。
const (
	sqlResumeAction = `UPDATE exploration_node SET state = 'open' WHERE id = $1 AND state = 'awaiting_approval'`
	sqlApproveClaim = `UPDATE exploration_node SET metadata = metadata || jsonb_build_object('verification_status', $2::text)
		 WHERE id = $1 AND metadata->>'verification_status' = 'awaiting_approval'`
	sqlRejectClaim = `UPDATE exploration_node SET metadata = metadata || jsonb_build_object(
	       'verification_status', $2::text, 'inconclusive_reason', $3::text, 'inconclusive_detail', $4::text)
		 WHERE id = $1 AND metadata->>'verification_status' = 'awaiting_approval'`
)

// applyDecisionToNode 让节点跟随决定（见 DecideApprovalTx）。
func applyDecisionToNode(ctx context.Context, tx pgx.Tx, r approval.Request, d ApprovalDecision) error {
	var sql string
	var args []any
	switch {
	case r.Subject == approval.SubjectAction:
		sql, args = sqlResumeAction, []any{r.NodeID}
	case d.Approve:
		sql, args = sqlApproveClaim, []any{r.NodeID, string(VerificationPending)}
	default:
		sql, args = sqlRejectClaim, []any{r.NodeID, string(VerificationInconclusive), InconclusiveNotApproved, d.Note}
	}
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("节点 %s 跟随审批决定: %w", r.NodeID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w：节点已不在等批准", approval.ErrSettled)
	}
	return nil
}
