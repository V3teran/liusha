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
)

// 人工审批与批次约束的修改都是人对进行中任务的引导，与调整目标、指派、否决同一写法：锁住任务
// 行、要求任务进行中（暂停中也可以，且保持暂停），写图与审批，连同时间线回执一起提交；提交后
// 推送回执，并唤醒没有在跑的任务（见 wake）。

// DecideApproval 落定人对一次审批的决定（见 explorationgraph.DecideApprovalTx），返回决定后的
// 审批。任务已结束返回 task.ErrNotActive；审批不存在返回 approval.ErrNotFound；已决定或已收回
// 返回 approval.ErrSettled。
func (s *Service) DecideApproval(ctx context.Context, taskID, approvalID string, approve bool, by, note string) (approval.Request, error) {
	note, err := approval.NormalizeNote(note)
	if err != nil {
		return approval.Request{}, err
	}
	if !approve && note == "" {
		return approval.Request{}, approval.ErrNoteRequired
	}
	var decided approval.Request
	err = s.steer(ctx, taskID, func(tx pgx.Tx, convID string) (*conversation.Message, error) {
		if _, err := task.LockActive(ctx, tx, taskID); err != nil {
			return nil, err
		}
		r, err := explorationgraph.DecideApprovalTx(ctx, tx, taskID, approvalID, explorationgraph.ApprovalDecision{
			Approve: approve, By: by, Note: note,
		})
		if err != nil {
			return nil, err
		}
		decided = r
		op, content := conversation.SteeringApprovalRejected, note
		if approve {
			op = conversation.SteeringApprovalApproved
			if content == "" {
				content = "批准（" + r.RuleCode + "「" + r.RuleName + "」）"
			}
		}
		return s.receipt(ctx, tx, convID, content, op, map[string]any{"approval_id": r.ID, "rule_code": r.RuleCode})
	})
	if err != nil {
		return approval.Request{}, err
	}
	s.wake(ctx, taskID)
	return decided, nil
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
// 停驻的任务（只剩等人批准的事）只由人的操作唤醒——恢复监控不重投它们；其余没有 run 的任务
// 恢复监控本来也会重投，这里只是让引导即刻生效。失败只记日志：引导本身已经落定。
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
		dispatchLog.Warn().Err(err).Str("task", taskID).Msg("读取任务的运行失败，不唤醒（由恢复监控兜底）")
		return
	}
	convID, _ := s.Conversations.ResolveConversationByTask(ctx, taskID)
	if _, err := s.enqueuePlannerRun(ctx, taskID, convID); err != nil && !errors.Is(err, agentrun.ErrLiveRunExists) {
		dispatchLog.Warn().Err(err).Str("task", taskID).Msg("唤醒任务失败（由恢复监控兜底）")
	}
}
