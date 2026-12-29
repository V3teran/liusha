package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/taskwake"
)

// 运行中引导：人在任务运行中修正方向，不停任务。它与生命周期控制（暂停 / 继续 / 停止，
// 决定跑不跑）是两回事，决定的是往哪跑——调整目标作用于目标层，指派与否决作用于动作层。
//
// 每个操作一个事务：锁住任务行、要求任务进行中（暂停中也可以，且保持暂停），写任务行
// 与探索图，连同时间线回执一起提交；提交后才推送回执。智能体只靠读图感知变化（图与
// 任务行是唯一事实源）；运行中的循环另由任务状态监视器在进程内通知规划者与监察者，让变化
// 更快生效（见 coordinator 的 TaskStateWatcher）。没有在跑的任务（停驻在等人批准、或刚结束一轮）
// 由 wake 投递新 run——停驻的任务只由人的操作唤醒。

// withdrawReason 是目标调整时撤回未开始的规划动作所记的原因。
const withdrawReason = "目标已调整，撤回未执行的规划"

// AdjustGoal 调整进行中任务的目标：任务行与根目标一同改写（task.SetGoalTx），规划者排好、
// 还没开始或停在等批准的动作撤回为已中止——它们按旧目标排出（见 explorationgraph.WithdrawPlannedActions）；
// 用户指派的动作与执行中的动作不动（执行中的由监察者按新目标复核）。内容不变什么都不做，
// 返回 false——没有发生的调整不落操作审计。任务已结束返回 task.ErrNotActive。
func (s *Service) AdjustGoal(ctx context.Context, taskID, goal string) (adjusted bool, err error) {
	defer s.wake(ctx, taskID)
	defer s.notify(ctx, taskID, taskwake.Event{Kind: taskwake.KindGoalChanged})
	err = s.steer(ctx, taskID, func(tx pgx.Tx, convID string) (*conversation.Message, error) {
		changed, err := task.SetGoalTx(ctx, tx, taskID, goal)
		if err != nil || !changed {
			return nil, err
		}
		adjusted = true
		withdrawn, err := explorationgraph.WithdrawPlannedActions(ctx, tx, taskID, withdrawReason)
		if err != nil {
			return nil, err
		}
		return s.receipt(ctx, tx, convID, goal, conversation.SteeringGoalAdjusted, map[string]any{"withdrawn": withdrawn})
	})
	if err != nil {
		// 没提交成功就什么都没发生，不让调用方读到一个「改了」
		return false, err
	}
	return adjusted, nil
}

// AssignAction 在进行中任务的根目标下指派一个动作（来源 user，内容只有指令），返回动作 ID。
// 用户指派的动作先于规划者排出的动作被认领；监察者不能否决它。任务已结束返回 task.ErrNotActive。
func (s *Service) AssignAction(ctx context.Context, taskID, instruction string) (string, error) {
	defer s.wake(ctx, taskID)
	var actionID string
	defer func() { s.notify(ctx, taskID, taskwake.Event{Kind: taskwake.KindActionAssigned, ActionID: actionID}) }()
	err := s.steer(ctx, taskID, func(tx pgx.Tx, convID string) (*conversation.Message, error) {
		if _, err := task.LockActive(ctx, tx, taskID); err != nil {
			return nil, err
		}
		id, err := explorationgraph.AssignAction(ctx, tx, taskID, instruction)
		if err != nil {
			return nil, err
		}
		actionID = id
		return s.receipt(ctx, tx, convID, instruction, conversation.SteeringActionAssigned, map[string]any{"action_id": id})
	})
	return actionID, err
}

// RejectAction 否决进行中任务的一个待执行或执行中的动作（否决方 user）：执行中的动作由
// 执行者的取消开关立即中断，规划者不得重提等效动作。任务已结束返回 task.ErrNotActive；
// 动作已结束返回 explorationgraph.ErrActionSettled；不是本任务的动作返回
// explorationgraph.ErrActionNotFound。
func (s *Service) RejectAction(ctx context.Context, taskID, actionID, reason string) error {
	defer s.wake(ctx, taskID)
	return s.steer(ctx, taskID, func(tx pgx.Tx, convID string) (*conversation.Message, error) {
		if _, err := task.LockActive(ctx, tx, taskID); err != nil {
			return nil, err
		}
		if err := explorationgraph.RejectActionTx(ctx, tx, taskID, actionID, explorationgraph.SourceUser, explorationgraph.RejectStep, reason); err != nil {
			return nil, err
		}
		return s.receipt(ctx, tx, convID, reason, conversation.SteeringActionRejected, map[string]any{"action_id": actionID})
	})
}

// requirementPrefix 标出对话里追加到目标的要求。
const requirementPrefix = "补充要求："

// requirementBody 是追加到目标里的正文：人自己以「补充要求：」开头的，去掉这一层——系统会再写一遍
// 同名前缀，留着就成了「补充要求：补充要求：…」（实测里照着回执的写法发消息，目标与回执都叠了一层）。
func requirementBody(content string) string {
	body := strings.TrimSpace(content)
	body = strings.TrimPrefix(body, requirementPrefix)
	return strings.TrimSpace(body)
}

// errGoalTooLong 表示追加后任务目标超过长度契约（task.MaxGoalRunes），本次追加未写入。
var errGoalTooLong = errors.New("追加后任务目标过长")

// errStoppedAfterMessage 表示人在消息发出之后停止了任务：这条要求不追加，也不把任务重新打开。
var errStoppedAfterMessage = errors.New("任务在这条消息之后被停止")

// stoppedAfter 判定任务是不是被人在 sentAt 这一刻之后停止的（见 appendRequirement）：只认人停止，
// 其余结束原因不算；先后按任务结束时刻与消息落库时刻比，两者都是数据库时钟。sentAt 为零
// （没有对应的消息）不判。
func stoppedAfter(tk task.Task, sentAt time.Time) bool {
	return !sentAt.IsZero() &&
		tk.Ending == task.EndingStopped && tk.EndedAt != nil && !tk.EndedAt.Before(sentAt)
}

// appendRequirement 把对话里要执行的消息（连同附件清单）以「补充要求：…」追加到任务目标
// 末尾——与调整目标同一语义（撤回尚未开始的规划动作、回执与变更同事务）：
//   - 任务进行中（含暂停中）：原地追加，暂停保持；运行中的循环由任务状态监视器感知目标变化；
//   - 任务已结束：同一事务里重开任务并追加，提交后起新一轮 run 从探索图续跑；
//   - 任务是被人在这条消息之后停止的：什么都不写，返回 errStoppedAfterMessage。消息的意图
//     判定是异步的（见 dispatchFollowUp），人发出消息、几秒内又点了停止时，追加落在停止
//     之后——不设这一条，慢一拍的追加会把刚停下的任务重新打开接着跑。
//
// sentAt 是这条消息落库的时刻。判定做两次：搬附件之前先按不锁行的读判一次（注定不追加的
// 消息不为它搬附件），锁住任务行之后终判。
// 追加生效后落操作审计（task.goal_append）：对话是这条路径的唯一入口，审计就写在这里，
// 与建任务的审计同一层；操作者由 dispatchFollowUp 从请求上下文带进来。运行中的循环经唤醒事件
// 立刻知道目标变了，不等任务状态监视器的下一个周期。
func (s *Service) appendRequirement(ctx context.Context, taskID, content string, attachments []attachment.Ref, userMsgSeq int64, sentAt time.Time) error {
	tk, err := s.Tasks.GetByID(ctx, taskID)
	if err != nil {
		return fmt.Errorf("read task: %w", err)
	}
	if stoppedAfter(tk, sentAt) {
		return errStoppedAfterMessage
	}
	addition := requirementPrefix + requirementBody(content)
	// 先按现有目标预判长度，避免为注定被拒的追加搬动附件；事务内按锁定时的目标终判。
	if len([]rune(tk.Goal))+len([]rune(addition))+2 > task.MaxGoalRunes {
		return errGoalTooLong
	}
	convID, _ := s.Conversations.ResolveConversationByTask(ctx, taskID)
	if len(attachments) > 0 {
		dest := attachment.Dest{ConversationID: convID, AssignmentID: tk.AssignmentID, TaskID: taskID, Sandbox: tk.Sandbox}
		materialized, err := s.materialize(ctx, dest, attachments)
		if err != nil {
			return err
		}
		manifest, err := s.Attachments.Manifest(ctx, dest, materialized)
		if err != nil {
			return err
		}
		addition += manifest
		s.relinkMessageAttachments(ctx, convID, userMsgSeq, materialized)
	}

	reopened := false
	err = s.steer(ctx, taskID, func(tx pgx.Tx, convID string) (*conversation.Message, error) {
		locked, err := task.Lock(ctx, tx, taskID)
		if err != nil {
			return nil, err
		}
		if stoppedAfter(locked, sentAt) {
			return nil, errStoppedAfterMessage
		}
		goal := locked.Goal + "\n\n" + addition
		if len([]rune(goal)) > task.MaxGoalRunes {
			return nil, errGoalTooLong
		}
		if locked.Status != task.StatusActive {
			if err := task.ReopenTx(ctx, tx, taskID); err != nil {
				return nil, err
			}
			reopened = true
		}
		if _, err := task.SetGoalTx(ctx, tx, taskID, goal); err != nil {
			return nil, err
		}
		withdrawn, err := explorationgraph.WithdrawPlannedActions(ctx, tx, taskID, withdrawReason)
		if err != nil {
			return nil, err
		}
		// 回执记下它来自群里的哪条消息（message_seq）：时间线上从回执回到那句话
		return s.receipt(ctx, tx, convID, addition, conversation.SteeringGoalAppended,
			map[string]any{"withdrawn": withdrawn, "message_seq": userMsgSeq})
	})
	if err != nil {
		return err
	}
	// 追加已经生效，审计紧跟提交落：后面给重开的任务起 run 成不成，都不改变「目标被改了」这件事。
	// 没追加成的（人在消息之后停了任务、超出长度上限）走不到这里。
	s.auditTask(ctx, audit.ActionTaskGoalAppend, taskID, map[string]any{
		audit.RequirementPreviewKey: audit.Preview(strings.TrimPrefix(addition, requirementPrefix)),
		"reopened":                  reopened,
	})
	s.notify(ctx, taskID, taskwake.Event{Kind: taskwake.KindGoalChanged})
	if !reopened {
		return nil
	}
	if _, err := s.enqueuePlannerRun(ctx, taskID, convID); err != nil {
		if !errors.Is(err, agentrun.ErrLiveRunExists) {
			return err
		}
		// 与运行恢复器的同 tick 重投竞争（毫秒级窗口）：任务已被拉起，新 run 照样读到追加后的目标。
		conversationLog.Info().Str("task", taskID).Msg("续接与并发重投竞争，复用已存活 run")
	}
	if convID != "" {
		s.appendTaskStatus(ctx, convID, conversation.TaskStatusDispatched, "任务已续接", nil)
	}
	return nil
}

// steer 在一个事务内执行一次引导写入，提交后推送它的时间线回执（无回执时不推送）。
func (s *Service) steer(ctx context.Context, taskID string, write func(tx pgx.Tx, convID string) (*conversation.Message, error)) error {
	// 会话与任务的关联建好后不变，事务外解析即可。
	convID, err := s.Conversations.ResolveConversationByTask(ctx, taskID)
	if err != nil {
		dispatchLog.Warn().Err(err).Str("task", taskID).Msg("解析任务会话失败（引导照常生效，不写时间线回执）")
		convID = ""
	}
	var msg *conversation.Message
	if err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		// 先锁会话行、再进写入（写入里先锁任务行、末了往会话里写回执）：与删除会话同序——它先锁
		// 会话行、再以共享锁读任务行。反过来的话，停掉任务之后紧接着删会话、又补发一条指令，两边
		// 各持一把锁互等，由数据库判死锁回滚一方。任务没有会话时无可锁，照常只写任务。
		if convID != "" {
			if err := conversation.LockTx(ctx, tx, convID); err != nil {
				return err
			}
		}
		m, err := write(tx, convID)
		msg = m
		return err
	}); err != nil {
		return fmt.Errorf("任务 %s 引导: %w", taskID, err)
	}
	if msg != nil {
		if err := s.Publisher.PublishMessage(ctx, convID, msg); err != nil {
			dispatchLog.Warn().Err(err).Str("conversation_id", convID).Msg("推送引导回执失败（已落库，刷新可见）")
		}
	}
	return nil
}

// receipt 在事务内写一条引导回执（任务没有会话时不写）。正文是实际写入的内容。
func (s *Service) receipt(ctx context.Context, tx pgx.Tx, convID, content, op string, fields map[string]any) (*conversation.Message, error) {
	if convID == "" {
		return nil, nil
	}
	m, err := conversation.AppendMessageTx(ctx, tx, convID, conversation.RoleUser, conversation.KindEvent,
		content, conversation.SteeringMeta(op, fields))
	if err != nil {
		return nil, err
	}
	return &m, nil
}
