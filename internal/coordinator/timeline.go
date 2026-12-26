// timeline.go 工具过程事件：每次工具调用/结果落会话时间线并实时广播——
// 对话框可见「agent 正在对目标做什么」（调用 → 观测），与每一步的思考（为什么这么做，见
// reasoning.Stream 的 Step）互补构成完整过程面。错误随 tool_result 内联（err 字段），失败一眼可见。

package coordinator

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/approval"
	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/reasoning"
	"github.com/V3teran/liusha/internal/registry"
)

// 时间线事件的单字段窗口（args 与 result 各自适用，按字符计）：时间线要的是可读过程，不是全文。
// 超过时留开头与结尾、中间写明省略了多少字符——结尾必须留：命令结果的退出码、完整输出的
// 文件路径都在末尾（此前只取开头，一份长输出的末尾连同 exit code 一起被切掉，还看不出被切过）。
// 完整内容另有去处：每次调用的完整输出留在工具调用记录里（智能体经 invocation_read 按编号读）；命令输出
// 超过工具结果窗口时另由沙盒落盘到任务工作区，给后续的命令用。
const (
	maxToolEventRunes  = 4000 // 没超过就原样
	toolEventHeadRunes = 3000
	toolEventTailRunes = maxToolEventRunes - toolEventHeadRunes
)

// timelineWriter 时间线事件的落库通道（*conversation.Store 满足）。
type timelineWriter interface {
	AppendMessage(ctx context.Context, conversationID string, role conversation.Role, kind conversation.Kind, content string, metadata json.RawMessage) (conversation.Message, error)
}

// timelinePublisher 时间线事件的 SSE 广播通道（*convstream.Publisher 满足）。
type timelinePublisher interface {
	PublishMessage(ctx context.Context, conversationID string, msg any) error
}

// toolTimelineEvents 把工具过程事件接入会话时间线（落库 + 实时广播）。
type toolTimelineEvents struct {
	writer timelineWriter
	pub    timelinePublisher
	logger zerolog.Logger
}

// newToolTimelineEvents 构造事件出口（writer/pub 任一为 nil 时整体直通，不产生事件）。
func newToolTimelineEvents(w timelineWriter, p timelinePublisher, logger zerolog.Logger) *toolTimelineEvents {
	return &toolTimelineEvents{writer: w, pub: p, logger: logger}
}

// interceptor 返回接入工具执行链的事件拦截器。conversationID 为空（无会话的
// 后台扫描）时直通。
func (e *toolTimelineEvents) interceptor(conversationID string) registry.Interceptor {
	return func(ctx context.Context, t registry.Tool, args []byte, next registry.ExecuteFunc) (registry.ToolResult, error) {
		if conversationID == "" || e.writer == nil || e.pub == nil {
			return next(ctx, t, args)
		}
		// 发言与求答本身就是时间线消息，不再另记一对调用与结果
		if registry.IsQuiet(t) {
			return next(ctx, t, args)
		}
		agent := AgentFromContext(ctx)
		// call_id 贯穿本次调用的两个事件：并发执行同名工具时（多 action 并行）
		// result 完成序与 call 发起序可能交错，仅凭 (agent, tool) 的 FIFO 配对
		// 会把 result 配到 A 的卡上。事件内联身份后消费端按 ID 精确配对。
		callID := uuid.NewString()
		// round_id 把事件归到 agent 的当前一轮（与那一轮的终稿同一个标识）：同一 agent
		// 并行多轮时，时间线只凭先后顺序分不清事件属于哪一轮。step_id 再把它归到调起它的
		// 那一步（与那一步的思考同一个标识）：一轮里先想、再为此调工具，一步一步往下走。
		where := position{round: reasoning.RoundID(ctx), step: runtime.StepID(ctx)}
		e.emit(ctx, conversationID, where.mark(map[string]any{
			"kind":       "tool_call",
			"call_id":    callID,
			"agent_name": agent,
			"tool_name":  t.Name(),
			"args":       windowEventRunes(string(args)),
		}))

		start := time.Now()
		res, err := next(ctx, t, args)

		errMsg := ""
		if res.Error != "" {
			errMsg = res.Error
		} else if err != nil {
			errMsg = err.Error()
		}
		event := where.mark(map[string]any{
			"kind":        "tool_result",
			"call_id":     callID,
			"agent_name":  agent,
			"tool_name":   t.Name(),
			"result":      windowEventRunes(res.Output),
			"duration_ms": time.Since(start).Milliseconds(),
			"err":         windowEventRunes(errMsg),
		})
		// 让运行挂起的调用（须人批准）没有执行：结果事件带上 suspended，数「执行过几次」的一方
		// （剧本断言）据此把它排除
		if len(res.Suspend) > 0 {
			event["suspended"] = true
		}
		e.emit(ctx, conversationID, event)
		return res, err
	}
}

// position 是一次工具调用在时间线上的位置：属于哪一轮、哪一步。
type position struct{ round, step string }

// mark 把位置写进事件，没有的不写：不在任何一轮里的调用（没有 BeginRound 的调用方）时间线上
// 按 agent 与先后顺序归组；不在任何一步里的调用（循环之外执行的，如人批准之后补做的那一次）
// 在它那一轮里单独成组。
func (p position) mark(event map[string]any) map[string]any {
	if p.round != "" {
		event["round_id"] = p.round
	}
	if p.step != "" {
		event["step_id"] = p.step
	}
	return event
}

// eventWriteTimeout 是落一条事件并广播的时限。
const eventWriteTimeout = 5 * time.Second

// emit 落一条 agent 过程事件并广播 SSE（best-effort：失败仅告警，工具执行本体
// 不受影响——时间线是观测面，不构成执行依赖）。
//
// 写入与广播用自己的时限，不沿用传进来的 ctx：那是被观测的工具调用的 ctx，调用超时或被取消
// 之后它已经结束，拿它写库必然失败——超时的调用恰恰是最该留下过程的一类（实测：向量化接口超时
// 时 corpus_search 的结果事件每次都丢）。
func (e *toolTimelineEvents) emit(ctx context.Context, conversationID string, meta map[string]any) {
	raw, err := json.Marshal(meta)
	if err != nil {
		e.logger.Warn().Err(err).Msg("工具过程事件序列化失败")
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), eventWriteTimeout)
	defer cancel()
	msg, err := e.writer.AppendMessage(writeCtx, conversationID,
		conversation.RoleAssistant, conversation.KindEvent, "", raw)
	if err != nil {
		e.logger.Warn().Err(err).Str("conversation_id", conversationID).Msg("工具过程事件落库失败")
		return
	}
	if err := e.pub.PublishMessage(writeCtx, conversationID, msg); err != nil {
		e.logger.Warn().Err(err).Str("conversation_id", conversationID).Msg("工具过程事件广播失败（重连补历史可见）")
	}
}

// Emit 对外发射一条过程事件（发现卡等非工具事件与工具事件共用同一出口、
// 同一 best-effort 语义）。conversationID 为空或依赖缺位时 no-op。
func (e *toolTimelineEvents) Emit(ctx context.Context, conversationID string, meta map[string]any) {
	if conversationID == "" || e.writer == nil || e.pub == nil {
		return
	}
	e.emit(ctx, conversationID, meta)
}

// EmitTimelineEvent 向会话时间线发射一条过程事件（供外部交付管道的观察者复用，与工具过程
// 事件走同一落库时限与实时广播通道）。conversationID 为空或依赖缺位时 no-op。
// 依赖收窄为小接口（*conversation.Store / *convstream.Publisher 满足），测试用替身。
func EmitTimelineEvent(ctx context.Context, w timelineWriter, p timelinePublisher, logger zerolog.Logger, conversationID string, meta map[string]any) {
	newToolTimelineEvents(w, p, logger).Emit(ctx, conversationID, meta)
}

// approvalCard 返回系统发起审批之后在时间线上放审批卡片的通知（无会话时 nil）：卡片引用审批
// ID，状态由前端现取。卡片记在被拦下的一方名下——执行者或评估者（它们被拦下的方式相同）。
func (d *Deps) approvalCard(conversationID string) func(context.Context, approval.Request) {
	if conversationID == "" || d.Conversations == nil || d.EventPublisher == nil {
		return nil
	}
	return approvalCardWith(d.toolTimelineEvents(), conversationID)
}

// approvalCardWith 是审批卡片的内芯（依赖已就位），测试用替身直接打这里。
func approvalCardWith(events *toolTimelineEvents, conversationID string) func(context.Context, approval.Request) {
	return func(ctx context.Context, req approval.Request) {
		events.Emit(ctx, conversationID, approvalEvent(req))
	}
}

// approvalEvent 是审批卡片的元数据：引用审批，记在审批的申请方名下（agent_name 取申请方——
// 执行者与评估者的取值同各自的角色名）。
func approvalEvent(req approval.Request) map[string]any {
	meta := conversation.ApprovalMetaFields(req.ID, string(req.RequestedBy), req.NodeID, req.RuleCode, req.RuleName)
	meta["agent_name"] = string(req.RequestedBy)
	return meta
}

// toolTimelineInterceptor 从 Deps 装配工具过程事件拦截器（依赖缺位时整体直通）。
func (d *Deps) toolTimelineInterceptor(conversationID string) registry.Interceptor {
	return d.toolTimelineEvents().interceptor(conversationID)
}

// toolTimelineEvents 从 Deps 装配时间线事件出口（依赖缺位时各发射点 no-op）。
func (d *Deps) toolTimelineEvents() *toolTimelineEvents {
	var w timelineWriter
	if d.Conversations != nil {
		w = d.Conversations
	}
	var p timelinePublisher
	if d.EventPublisher != nil {
		p = d.EventPublisher
	}
	return newToolTimelineEvents(w, p, d.Logger)
}

// windowEventRunes 把时间线事件的一个字段收进 maxToolEventRunes 个字符：没超过原样；超过时开头
// 留 toolEventHeadRunes 个字符、结尾留 toolEventTailRunes 个字符，中间写明省略了多少字符。
func windowEventRunes(s string) string {
	runes := []rune(s)
	if len(runes) <= maxToolEventRunes {
		return s
	}
	omitted := len(runes) - toolEventHeadRunes - toolEventTailRunes
	return string(runes[:toolEventHeadRunes]) + fmt.Sprintf("…（中间省略 %d 字）…", omitted) + string(runes[len(runes)-toolEventTailRunes:])
}
