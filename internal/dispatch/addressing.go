package dispatch

// addressing.go 群里消息的调度链路：一条消息到了，谁该处理它。
//
// 提及是投递地址。消息的用途定它按哪一类处理，点名定谁来处理：
//   - 问助手、公开讨论：按提问处理，不判意图、不执行、不改变任务。被点到的工作成员公开回应（只读的
//     一轮，结论就是它的回应）；助手只在自己被点到、或没有点到工作成员时回答——一个问题不得到两份
//     回答。
//   - 任务 / 自动识别：先判意图。要执行的，按点到了谁走正式的入口——点到执行者是指派给它一个动作
//     （立刻做，不重规划）；只点到监察者是请它立刻复核；其余（规划者、评估者、没有点名）是补充要求，
//     追加到目标、规划者立刻重规划。提问的，同样由被点到的工作成员回应，没有点名时助手回答。
//   - @所有人 是通知全体：要执行时是对团队的要求，提问时由助手汇总回应——不要求四个成员各回一句。
//   - 回复一条还在等回应的求答是在作答：等着的那个成员自己会读到，不再分派。
//
// 工作成员在群里的发言不走到这里：它们只是送达，不触发谁去处理（见 internal/discussion）。正式的
// 入口只有既有的两个（指派动作、补充要求）加监察者的复核，审批与约束照常管着它们：@ 不带来任何
// 权限。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/V3teran/liusha/internal/agent"
	"github.com/V3teran/liusha/internal/agentrun"
	"github.com/V3teran/liusha/internal/assistant"
	"github.com/V3teran/liusha/internal/attachment"
	"github.com/V3teran/liusha/internal/audit"
	"github.com/V3teran/liusha/internal/constants"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/explorationgraph"
	"github.com/V3teran/liusha/internal/framework/workgroup"
	"github.com/V3teran/liusha/internal/task"
	"github.com/V3teran/liusha/internal/taskwake"
	"github.com/V3teran/liusha/internal/worker"
)

// workingMembers 是会被点名唤起的工作成员（四个工作成员，名册的固定次序）。助手的代码与叫法出自
// internal/assistant，与名册上它那一行同一个来源。
var workingMembers = agent.TeamCodes()

// group 是消息所在工作群的可点名范围：成员在正文里的叫法，与会被唤起的工作成员。普通会话里只有
// 助手，点名不到工作成员。
type group struct {
	names   workgroup.Names
	working []string
}

// groupOf 按任务取可点名范围：四个工作成员的显示名取自它们的生效配置——与工作群名册、@ 选择器同一个
// 来源。读取失败时按成员代码名认：芯片点的名照样送得到，手敲的点名也认得出。
func (s *Service) groupOf(ctx context.Context, hasTask bool) group {
	g := group{names: workgroup.Names{assistant.MemberCode: assistant.MemberName, workgroup.MentionAll: workgroup.MentionAllName}}
	if hasTask {
		g.working = workingMembers
		for _, code := range workingMembers {
			g.names[code] = code
		}
	}
	team, err := s.team(ctx)
	if err != nil {
		conversationLog.Warn().Err(err).Msg("读取成员显示名失败：手敲的点名按成员代码名识别")
		return g
	}
	for _, a := range team {
		if a.Name != "" {
			g.names[a.Code] = a.Name
		}
	}
	return g
}

// addressed 是一条消息点到了谁：输入框的提及芯片与正文里手敲的点名合在一起算。
type addressed struct {
	// found 是这条消息写下的全部点名（成员代码与 all；芯片与手敲的合在一起，去重、按出现的先后）。只留
	// 本群点得到的：普通会话里点到工作成员的芯片不随消息留下。
	found []string
	// broadcast 是 @所有人。
	broadcast bool
	// responders 是该公开回应的工作成员（@所有人 不在其列：通知全体不等于逐个回应）。
	responders []string
	// assistant 是助手该不该回答这条消息：点到了助手、点了所有人、或没有点到任何工作成员。
	assistant bool
}

// 一条要执行的消息进的正式入口。
type handling int

const (
	// handleAssign：点到执行者是指派给它一个动作，立刻做、不重规划。
	handleAssign handling = iota + 1
	// handleReview：只点到监察者是请它立刻复核当前的工作。
	handleReview
	// handleRequire：其余是补充要求，追加到目标、规划者重规划。
	handleRequire
)

// formal 是一条要执行的消息进的正式入口。
func (a addressed) formal() handling {
	switch {
	case slices.Contains(a.responders, constants.AgentCodeExecutor):
		return handleAssign
	case len(a.responders) == 1 && a.responders[0] == constants.AgentCodeMonitor:
		return handleReview
	default:
		return handleRequire
	}
}

// address 算一条消息的点名。
func (g group) address(mentions []string, content string) addressed {
	var found []string
	for _, code := range append(slices.Clone(mentions), workgroup.ExtractMentions(content, g.names)...) {
		if _, known := g.names[code]; known && !slices.Contains(found, code) {
			found = append(found, code)
		}
	}
	a := addressed{found: found, broadcast: slices.Contains(found, workgroup.MentionAll), responders: workgroup.Addressees(found, g.working)}
	if a.broadcast || len(a.responders) == 0 {
		a.responders = nil
	}
	a.assistant = a.broadcast || len(a.responders) == 0 || slices.Contains(found, assistant.MemberCode)
	return a
}

// body 是消息本身要说的话：去掉正文里的点名标记。点名是写给谁看的，不是要他们做的内容，不进动作
// 指令，也不进任务目标。
func (g group) body(content string) string {
	return workgroup.StripMentions(content, g.names)
}

// requestRespond 请成员在群里公开回应一条消息：排进回应队列，由 runner 跑一轮只读的回应。排不上就
// 往时间线落一条提示。
func (s *Service) requestRespond(ctx context.Context, conversationID, taskID, member string, replyTo int64) {
	if s.Enq == nil {
		return
	}
	if err := s.Enq.EnqueueRespond(ctx, worker.RespondRequest{
		ConversationID: conversationID, TaskID: taskID, Member: member, ReplyTo: replyTo,
	}); err != nil {
		dispatchLog.Warn().Err(err).Str("conversation_id", conversationID).Str("member", member).Msg("回应没能排进队列")
		s.publishNotice(ctx, conversationID, fmt.Sprintf("（没能请到%s回应：%v）", s.memberName(ctx, member), err))
	}
}

func (s *Service) memberName(ctx context.Context, code string) string {
	team, err := s.team(ctx)
	if err == nil {
		for _, a := range team {
			if a.Code == code && a.Name != "" {
				return a.Name
			}
		}
	}
	return code
}

// notify 在任务的唤醒频道上发一条事件：正在跑这个任务的那一轮立刻做出反应。发不出去只记日志——
// 操作已经落库，丢了事件只是慢一个轮询周期。
func (s *Service) notify(ctx context.Context, taskID string, ev taskwake.Event) {
	if err := s.Wakes.Publish(ctx, taskID, ev); err != nil {
		dispatchLog.Warn().Err(err).Str("task", taskID).Str("kind", ev.Kind).Msg("任务唤醒事件发送失败（由轮询兜底）")
	}
}

// assignFromMessage 是点名执行者、要执行的消息的处理：指派给执行者一个动作（来源 user），不进目标、
// 不重规划——执行者按指令做，排在规划者排出的动作之前。收尾与补充要求同一套：附件搬进任务、已结束
// 的任务重开续接、回执与审计；运行中的循环经唤醒事件立刻认领。
func (s *Service) assignFromMessage(ctx context.Context, taskID, instruction string, attachments []attachment.Ref, userMsgSeq int64, sentAt time.Time) error {
	tk, err := s.Tasks.GetByID(ctx, taskID)
	if err != nil {
		return fmt.Errorf("read task: %w", err)
	}
	if stoppedAfter(tk, sentAt) {
		return errStoppedAfterMessage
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
		instruction += manifest
		s.relinkMessageAttachments(ctx, convID, userMsgSeq, materialized)
	}

	reopened := false
	var actionID string
	err = s.steer(ctx, taskID, func(tx pgx.Tx, convID string) (*conversation.Message, error) {
		locked, err := task.Lock(ctx, tx, taskID)
		if err != nil {
			return nil, err
		}
		if stoppedAfter(locked, sentAt) {
			return nil, errStoppedAfterMessage
		}
		if locked.Status != task.StatusActive {
			if err := task.ReopenTx(ctx, tx, taskID); err != nil {
				return nil, err
			}
			reopened = true
		}
		id, err := explorationgraph.AssignAction(ctx, tx, taskID, instruction)
		if err != nil {
			return nil, err
		}
		actionID = id
		return s.receipt(ctx, tx, convID, instruction, conversation.SteeringActionAssigned,
			map[string]any{"action_id": id, "message_seq": userMsgSeq})
	})
	if err != nil {
		return err
	}
	s.auditTask(ctx, audit.ActionTaskAssignAction, taskID, map[string]any{
		"action_id": actionID, "via": "conversation", "reopened": reopened,
		audit.RequirementPreviewKey: audit.Preview(instruction),
	})
	if reopened {
		if _, err := s.enqueuePlannerRun(ctx, taskID, convID); err != nil && !errors.Is(err, agentrun.ErrLiveRunExists) {
			return err
		}
		if convID != "" {
			s.appendTaskStatus(ctx, convID, conversation.TaskStatusDispatched, "任务已续接", nil)
		}
	}
	s.notify(ctx, taskID, taskwake.Event{Kind: taskwake.KindActionAssigned, ActionID: actionID})
	s.wake(ctx, taskID)
	return nil
}

// reviewFromMessage 是只点名监察者、要执行的消息的处理：请监察者立刻复核当前的工作。有在跑的那
// 一轮、图上有在途动作，就落回执、经唤醒事件请它在运行里复核（复核的结论是它的一轮，进时间线）；
// 任务没有在跑（已结束、停驻、暂停），或图上没有在途动作（复核没有对象——监察者对静止的图不评估），
// 让监察者以回应轮按当前图面给出意见。事件带着这条消息作落点：请求到了运行里却没能复核（轮到它时
// 动作已经落定、运行先结束了、复核没出结论），监察者改以回应轮答复——两条路群主都得到回应，不会有
// 落了回执却没有下文的时候。
func (s *Service) reviewFromMessage(ctx context.Context, conversationID, taskID, reason string, userMsgSeq int64) {
	if s.runLive(ctx, taskID) && s.actionsInFlight(ctx, taskID) {
		err := s.steer(ctx, taskID, func(tx pgx.Tx, convID string) (*conversation.Message, error) {
			if _, err := task.LockActive(ctx, tx, taskID); err != nil {
				return nil, err
			}
			return s.receipt(ctx, tx, convID, reason, conversation.SteeringReviewRequested, map[string]any{"message_seq": userMsgSeq})
		})
		if err != nil {
			conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("请监察者复核的回执没有落下")
		}
		s.notify(ctx, taskID, taskwake.Event{
			Kind: taskwake.KindReviewRequested, Reason: reason, ConversationID: conversationID, ReplyTo: userMsgSeq,
		})
		return
	}
	s.requestRespond(ctx, conversationID, taskID, constants.AgentCodeMonitor, userMsgSeq)
}

// actionsInFlight 报告图上有没有在途动作。读不到时按有处理：与监察者自己的保守方向一致——宁可
// 请它白看一眼（它发现没有对象会跳过），不可把该复核的在途动作漏成一句意见。
func (s *Service) actionsInFlight(ctx context.Context, taskID string) bool {
	if s.ActionStates == nil {
		return true
	}
	inFlight, err := s.ActionStates.ActionsInFlight(ctx, taskID)
	return err != nil || inFlight
}

// runLive 报告任务是不是有一轮正在跑（任务进行中、没暂停、有存活 run）。
func (s *Service) runLive(ctx context.Context, taskID string) bool {
	tk, err := s.Tasks.GetByID(ctx, taskID)
	if err != nil || tk.Status != task.StatusActive || tk.Paused {
		return false
	}
	latest, err := s.AgentRuns.LatestByTask(ctx, taskID)
	return err == nil && (latest.Status == agentrun.StatusPending || latest.Status == agentrun.StatusRunning)
}

// DiscussionPosted 是群里发布了一条讨论之后的事：被点到的工作成员公开回应，被点到的助手回答。
// 请求路径只落库与广播，这里异步处理。
func (s *Service) DiscussionPosted(ctx context.Context, conversationID string, msg conversation.Message) {
	actor, _ := audit.ActorFromContext(ctx)
	ctx, cancel := followUpContext(conversationID, actor) //nolint:gosec // G118：分发独立于请求生命周期
	go s.addressDiscussion(ctx, cancel, msg)
}

func (s *Service) addressDiscussion(ctx context.Context, cancel context.CancelFunc, msg conversation.Message) {
	defer cancel()
	conversationID := msg.ConversationID
	var meta struct {
		Mentions []string        `json:"mentions"`
		ReplyTo  *int64          `json:"reply_to"`
		Refs     []workgroup.Ref `json:"refs"`
	}
	_ = json.Unmarshal(msg.Metadata, &meta)
	// 回复一条还在等回应的求答是在作答：等着的那个成员自己会读到，不再分派
	if meta.ReplyTo != nil {
		if waiting, err := s.Conversations.AskWaiting(ctx, conversationID, *meta.ReplyTo); err != nil || waiting {
			return
		}
	}
	fetched, err := s.Conversations.GetConversation(ctx, conversationID)
	if err != nil {
		return
	}
	who := s.groupOf(ctx, fetched.TaskID != "").address(meta.Mentions, msg.Content)
	for _, member := range who.responders {
		s.requestRespond(ctx, conversationID, fetched.TaskID, member, msg.Seq)
	}
	if !who.assistant {
		return
	}
	var sc *task.Scenario
	reply := func(a *assistant.Service) error {
		return a.Answer(ctx, conversationID, msg.Seq, withRefs(msg.Content, meta.Refs), assistant.AsReply())
	}
	if fetched.TaskID != "" {
		tk, err := s.Tasks.GetByID(ctx, fetched.TaskID)
		if err != nil {
			conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("读取 task 失败")
			return
		}
		sc = tk.Scenario
		reply = func(a *assistant.Service) error {
			return a.AnswerTask(ctx, conversationID, fetched.TaskID, msg.Seq, withRefs(msg.Content, meta.Refs), assistant.AsReply())
		}
	}
	if err := s.answer(ctx, conversationID, fetched.TaskID, sc, reply); err != nil {
		conversationLog.Warn().Err(err).Str("conversation_id", conversationID).Msg("助手回答失败")
		s.publishNotice(ctx, conversationID, answerFailureNotice(err))
	}
}
