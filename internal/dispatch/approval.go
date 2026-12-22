package dispatch

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/assignment"
	"github.com/V3teran/liusha/internal/constraint"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/taskwake"
)

// 人工审批与批次约束的修改都是人对进行中任务的引导，与调整目标、指派、否决同一写法：锁住任务
// 行、要求任务进行中（暂停中也可以，且保持暂停），写图与审批，连同时间线回执一起提交；提交后
// 推送回执，并唤醒没有在跑的任务（见 wake）。

// DecideApproval 落定人对一次审批的决定（见 explorationgraph.DecideApprovalTx），返回决定后的
// 审批。人对一个操作的决定在本任务里作数：同一个操作的别的申请（两个动作卡在同一个操作上）一并
// 落定，不再问第二遍（见 explorationgraph.SettledTogether）——连动作一起否决只落在人看着的这一
// 次申请上，一并落定的那几个只驳回调用，它们的动作照常做完。任务已结束返回 task.ErrNotActive；
// 审批不存在返回 approval.ErrNotFound；已决定或已收回返回 approval.ErrSettled；连动作一起否决
// 用在了批准或假设的申请上返回 approval.ErrVetoNotAllowed。
func (s *Service) DecideApproval(ctx context.Context, taskID, approvalID string, d approval.Decision) (approval.Request, error) {
	note, err := approval.NormalizeNote(d.Note)
	if err != nil {
		return approval.Request{}, err
	}
	d.Note = note
	if !d.Approve && note == "" {
		return approval.Request{}, approval.ErrNoteRequired
	}
	var decided approval.Request
	err = s.steer(ctx, taskID, func(tx pgx.Tx, convID string) (*conversation.Message, error) {
		if _, err := task.LockActive(ctx, tx, taskID); err != nil {
			return nil, err
		}
		r, err := explorationgraph.DecideApprovalTx(ctx, tx, taskID, approvalID, d)
		if err != nil {
			return nil, err
		}
		decided = r
		together, err := s.decideTogether(ctx, tx, r, d)
		if err != nil {
			return nil, err
		}
		op, content := conversation.SteeringApprovalRejected, note
		fields := map[string]any{"approval_id": r.ID, "rule_code": r.RuleCode}
		if d.Approve {
			op = conversation.SteeringApprovalApproved
			if content == "" {
				content = "批准（" + r.RuleCode + "「" + r.RuleName + "」）"
			}
		}
		if r.VetoAction {
			fields["veto_action"] = true
		}
		if together > 0 {
			content += fmt.Sprintf("（同一操作的另外 %d 个申请一并处理）", together)
		}
		return s.receipt(ctx, tx, convID, content, op, fields)
	})
	if err != nil {
		return approval.Request{}, err
	}
	// 被拦下的动作或假设回到了待处理：在跑的那一轮现在就认领，不等下一个轮询周期
	s.notify(ctx, taskID, taskwake.Event{Kind: taskwake.KindApprovalDecided})
	s.wake(ctx, taskID)
	return decided, nil
}

// decideTogether 在同一事务里落定随这次决定一并落定的申请，返回落定了几个。任务行已锁：本任务的
// 决定都排在这把锁后面，此刻读到的（连接池上已提交的）审批不会被别的决定改动；刚落定的这一次还没
// 提交，单独补进来。期间已被收回的跳过。一并落定的申请不连动作一起否决：人否决的是他看着的
// 那一个动作，其余的动作只被告知这个操作不能做。
func (s *Service) decideTogether(ctx context.Context, tx pgx.Tx, decided approval.Request, d approval.Decision) (int, error) {
	if s.Approvals == nil {
		return 0, nil
	}
	all, err := s.Approvals.TaskApprovals(ctx, decided.TaskID)
	if err != nil {
		return 0, fmt.Errorf("读取任务的审批: %w", err)
	}
	var history, pending []approval.Request
	for _, r := range all {
		switch {
		case r.ID == decided.ID:
		case r.Decided():
			history = append(history, r)
		case r.Status == approval.StatusPending:
			pending = append(pending, r)
		}
	}
	d.VetoAction = false
	n := 0
	for id, approve := range explorationgraph.SettledTogether(decided, history, pending) {
		_, err := explorationgraph.DecideApprovalTx(ctx, tx, decided.TaskID, id, approval.Decision{
			Approve: approve, By: d.By, Note: d.Note,
		})
		if errors.Is(err, approval.ErrSettled) {
			continue
		}
		if err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// UpdateBatchConstraints 改写任务所属批次的约束：同一批的全部任务从下一次推理起按新约束做。
// 回执写进这一批每个进行中任务的时间线。批次不存在返回 pgx.ErrNoRows。
func (s *Service) UpdateBatchConstraints(ctx context.Context, assignmentID, text string) error {
	text, err := constraint.NormalizeBatch(text)
	if err != nil {
		return err
	}
	var receipts []struct {
		convID string
		msg    conversation.Message
	}
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if err := assignment.SetConstraintsTx(ctx, tx, assignmentID, text); err != nil {
			return err
		}
		convIDs, err := conversation.ActiveConversationsOfBatchTx(ctx, tx, assignmentID)
		if err != nil {
			return err
		}
		content := text
		if content == "" {
			content = "（已清空批次约束）"
		}
		for _, convID := range convIDs {
			m, err := conversation.AppendMessageTx(ctx, tx, convID, conversation.RoleUser, conversation.KindEvent,
				content, conversation.SteeringMeta(conversation.SteeringConstraintsUpdated, nil))
			if err != nil {
				return err
			}
			receipts = append(receipts, struct {
				convID string
				msg    conversation.Message
			}{convID, m})
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("批次 %s 约束: %w", assignmentID, err)
	}
	for _, r := range receipts {
		if err := s.Publisher.PublishMessage(ctx, r.convID, &r.msg); err != nil {
			dispatchLog.Warn().Err(err).Str("conversation_id", r.convID).Msg("推送批次约束回执失败（已落库，刷新可见）")
		}
	}
	return nil
}

// wake 在人的引导之后唤醒没有在跑的任务：任务进行中、没有暂停、没有存活的 run 时投递新 run。
// 停驻的任务（只剩等人批准的事）只由人的操作唤醒——运行恢复器不重投它们；其余没有 run 的任务
// 运行恢复器本来也会重投，这里只是让引导即刻生效。失败只记日志：引导本身已经落定。
func (s *Service) wake(ctx context.Context, taskID string) {
	tk, err := s.Tasks.GetByID(ctx, taskID)
	if err != nil || tk.Status != task.StatusActive || tk.Paused {
		return
	}
	if latest, err := s.AgentRuns.LatestByTask(ctx, taskID); err == nil {
		if latest.Status == agentrun.StatusPending || latest.Status == agentrun.StatusRunning {
			return
		}
	} else if !errors.Is(err, agentrun.ErrNoRun) {
		dispatchLog.Warn().Err(err).Str("task", taskID).Msg("读取任务的运行失败，不唤醒（由运行恢复器兜底）")
		return
	}
	convID, _ := s.Conversations.ResolveConversationByTask(ctx, taskID)
	if _, err := s.enqueuePlannerRun(ctx, taskID, convID); err != nil && !errors.Is(err, agentrun.ErrLiveRunExists) {
		dispatchLog.Warn().Err(err).Str("task", taskID).Msg("唤醒任务失败（由运行恢复器兜底）")
	}
}
