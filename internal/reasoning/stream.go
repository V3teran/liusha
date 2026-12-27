// Package reasoning 聚合 agent 输出的流式增量并接入会话时间线：
//
//   - 增量按 agent × 轮次 × 通道双桶合批（150ms 窗口）经 convstream 实时广播——不持久化，
//     丢帧无害。通道分 two lanes：thinking（模型内部 CoT，先流）与 text
//     （ReAct thought 正文，后流），前端分两个展示区（思考折叠区 + 正文打字机）；
//   - Step 一步推理落定（模型写完这一步、执行它调起的工具之前）落 conversation message
//     （kind=event + metadata{kind:step, agent_name, round_id, step_id, thinking}，正文为消息内容）
//     并广播：这一步的工具过程事件（见 coordinator/timeline.go）带同一个 step_id，时间线据它把
//     「想了什么 → 为此调了哪些工具」排在一起；
//   - Done 终稿落 conversation message（kind=event + metadata{kind:reasoning,
//     agent_name, round_id, thinking}）并广播——PG 是断线重连的真相源，前端收到终态即清空
//     该 agent 的活动气泡。round_id 把终稿与本轮的步、工具过程事件归到一轮。
//
// 认知循环四个 agent 并发思考，Stream 按 agent 和轮次分桶合批、保序广播；
// conversationID 为空（纯后台扫描）时整体 no-op。
package reasoning

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/framework/runtime"
	"github.com/V3teran/liusha/internal/logx"
	"github.com/V3teran/liusha/internal/textx"
)

// flushInterval 是增量合批窗口：窗口内同 agent 同通道的 chunk 合并成一帧发布，
// 封顶 Redis/SSE 帧率（4 agent 并发 × 逐 token 帧会打爆实时通道）。
const flushInterval = 150 * time.Millisecond

// maxSummaryRunes 是一步、一轮终稿落库的长度上限（正文与思考各自截断）：planner 终稿可能
// 是完整 JSON 动作清单、思考可能长达数千 token，时间线只需要可读的过程与结论。
const maxSummaryRunes = 4000

// Round 是一个 agent 一轮的终态产出：正文与思考终稿 + 该轮用量元信息
// （token 累计与墙钟耗时，时间线每步 chip 的数据源）。正文约定为呈现就绪的
// 人读形态（已知协议在解析边界叙述）；协议原文的完整保存在 llm_invocation
// （审计面），时间线不重复携带。
type Round struct {
	OutputCheck runtime.OutputCheckResult
	Suspended   bool
	Summary     string
	Thinking    string
	InTokens    int
	OutTokens   int
	LatencyMs   int64
	// Subject 是这一轮的结论所归属的那件工作（执行者的一个动作、评估者验证的一条假设）；
	// 一轮结论对着整张图时没有（规划、巡查）。时间线据它把结论卡连到图上的节点。
	Subject *Subject
	// ReplyTo 是这一轮回应的那条消息的序号：被群里点名之后的回应轮才有（见 internal/discussion）。
	// 时间线据它把回应挂进那条消息的话题，卡上给出回到原消息的入口。
	ReplyTo int64
	// Mentions 是回应的结论里点到的成员（成员代码或 all）：回应里写的「@某成员」只标注写给谁看，
	// 不触发谁去处理。
	Mentions []string
}

// Subject 是一轮结论归属的工作项：Kind 与 ID 是探索图上的词汇与节点编号，Title 是节点当时的主文本
// （时间线上直接可读，不必先点进图里）。
type Subject struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Tap 是单个 agent 的输出流出口：它就是那个 agent 每次运行的讲述者（runtime.Narrator：正文与
// 扩展思考的增量、每一步落定），另加 Done 结束当前一轮——Round 携带终稿与用量（落库 + 广播，
// 前端据此清空气泡并渲染用量 chip）。全部方法并发安全。
type Tap interface {
	runtime.Narrator
	// Done 结束当前一轮。ctx 是这一轮运行的 ctx：只从它取轮次标识，落库与广播仍用流
	// 自己的 ctx——终稿是前端清空气泡的信号，不随这一轮被取消而丢。
	Done(ctx context.Context, round Round)
}

// roundKey 是当前轮标识的 context 键。
type roundKey struct{}

// BeginRound 在 ctx 上开始一轮，返回带轮次标识的 ctx。一轮是 agent 为一件事交出一份结论的推理，
// 通常就是一次 ReAct 运行；规划者的追问接着同一段对话补的是同一份结论，是同一轮里的第二次
// 运行，沿用同一个 ctx、不另开一轮。输出流按
// agent 分，而同一 agent 会并行跑多轮（执行者的几个动作、评估者的几条验证）：时间线上
// 只凭「同一 agent、上一条终稿之后」分不清一条工具过程事件属于哪一轮——本轮里发出的
// 工具事件与终稿带同一个标识。标识只是关联键，不承载语义。
func BeginRound(ctx context.Context) context.Context {
	return context.WithValue(ctx, roundKey{}, uuid.NewString())
}

// RoundID 返回 ctx 所在一轮的标识；不在任何一轮里时为空。
func RoundID(ctx context.Context) string {
	id, _ := ctx.Value(roundKey{}).(string)
	return id
}

// RoundOf 把 ReAct 运行终稿折成时间线一轮的载荷（四 agent 共用，字段映射单一出处）。
func RoundOf(res *runtime.ReActResult) Round {
	return Round{
		Summary:     res.FinalAnswer,
		OutputCheck: res.OutputCheck,
		Suspended:   res.Status == runtime.ReActStatusSuspended,
		Thinking:    res.FinalThinking,
		InTokens:    res.Usage.InTokens,
		OutTokens:   res.Usage.OutTokens,
		LatencyMs:   res.ElapsedMs,
	}
}

// Publisher 是增量与终态的实时广播通道（*convstream.Publisher 满足）。
type Publisher interface {
	PublishDelta(ctx context.Context, conversationID, agentName, roundID, channel, text string) error
	Publish(ctx context.Context, conversationID string, payload []byte) error
	PublishMessage(ctx context.Context, conversationID string, msg any) error
}

// Writer 是终态消息的落库通道（*conversation.Store 满足）。
type Writer interface {
	AppendMessage(ctx context.Context, conversationID string, role conversation.Role, kind conversation.Kind, content string, metadata json.RawMessage) (conversation.Message, error)
}

// finalWriteTimeout 是一轮终稿落库与广播的时限（与时间线工具事件同一口径）。
const finalWriteTimeout = 5 * time.Second

// laneBuffer 是单个 agent 的待发增量双通道桶。
type laneID struct{ agent, round string }

type laneBuffer struct {
	text     string
	thinking string
}

// Stream 是会话级的输出流聚合器：按 agent 和轮次分桶（桶内双通道），一个后台
// flusher 统一发布。
type Stream struct {
	pub            Publisher
	writer         Writer
	conversationID string
	logger         zerolog.Logger

	mu      sync.Mutex
	pending map[laneID]*laneBuffer // agent → 待发增量
	order   []laneID               // agent 首次出现序（发布与前端渲染保序）

	// publishMu 把「取走待发增量 → 发出」作为一个整体排队：合批冲刷与一轮的终态共用这一条
	// 发布序列。只锁 mu 时，冲刷取走增量、锁外发送的空当里终态可以先发出——前端清掉活动气泡
	// 之后，迟到的增量又把这一轮重新显示成活动中。
	publishMu sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// NewStream 构造会话输出流。conversationID 为空时返回 no-op 流（后台扫描无会话不发）。
func NewStream(pub Publisher, writer Writer, conversationID string, logger zerolog.Logger) *Stream {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Stream{
		pub: pub, writer: writer, conversationID: conversationID, logger: logger,
		pending: map[laneID]*laneBuffer{},
		ctx:     ctx, cancel: cancel, done: make(chan struct{}),
	}
	if conversationID == "" {
		close(s.done) // no-op：无 flusher 循环
		return s
	}
	go s.flushLoop()
	return s
}

// TapFor 返回指定 agent 的输出流出口。
func (s *Stream) TapFor(agent string) Tap { return agentTap{s: s, agent: agent} }

// Close 冲刷全部待发增量并停止 flusher（认知循环结束时调用）。
func (s *Stream) Close() {
	s.cancel()
	<-s.done
	s.flush()
}

func (s *Stream) flushLoop() {
	defer close(s.done)
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.flush()
		}
	}
}

// 每个发布窗口只登记一次；窗口关闭时连同顺序一起移走，不积累历史轮次。
func (s *Stream) lane(id laneID) *laneBuffer {
	if buf := s.pending[id]; buf != nil {
		return buf
	}
	buf := &laneBuffer{}
	s.pending[id] = buf
	s.order = append(s.order, id)
	return buf
}

// flush 把当前待发增量按 agent 快照后发布（锁内快照、锁外网络调用）。
// 同 agent 内先发 thinking 后发 text——与模型产出时序一致。
func (s *Stream) flush() {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	s.mu.Lock()
	if len(s.pending) == 0 {
		s.mu.Unlock()
		return
	}
	snapshot, order := s.pending, s.order
	s.order = nil
	s.pending = map[laneID]*laneBuffer{}
	s.mu.Unlock()

	for _, agent := range order {
		buf := snapshot[agent]
		if buf == nil {
			continue
		}
		s.publishLane(agent, buf)
	}
}

// publishLane 发布一个 agent 桶的双通道增量（thinking 先、text 后）。
// 本轮运行收尾时 ctx 已取消，最后一帧发不出去是正常的，不告警。
func (s *Stream) publishLane(id laneID, buf *laneBuffer) {
	agent := id.agent
	if buf.thinking != "" {
		if err := s.pub.PublishDelta(s.ctx, s.conversationID, agent, id.round, convstream.ChannelThinking, buf.thinking); err != nil {
			logx.WarnUnlessCanceled(s.logger, err).Err(err).Str("agent", agent).Msg("思考增量广播失败（丢帧无害）")
		}
	}
	if buf.text != "" {
		if err := s.pub.PublishDelta(s.ctx, s.conversationID, agent, id.round, convstream.ChannelText, buf.text); err != nil {
			logx.WarnUnlessCanceled(s.logger, err).Err(err).Str("agent", agent).Msg("正文增量广播失败（丢帧无害）")
		}
	}
}

// agentTap 绑定 agent 名的流出口。
type agentTap struct {
	s     *Stream
	agent string
}

// TextDelta 记一段正文增量，等待合批窗口发布。
func (t agentTap) TextDelta(ctx context.Context, chunk string) {
	if chunk == "" || t.s.conversationID == "" {
		return
	}
	t.s.mu.Lock()
	t.s.lane(laneID{t.agent, RoundID(ctx)}).text += chunk
	t.s.mu.Unlock()
}

// ThinkingDelta 记一段扩展思考增量，等待合批窗口发布。
func (t agentTap) ThinkingDelta(ctx context.Context, chunk string) {
	if chunk == "" || t.s.conversationID == "" {
		return
	}
	t.s.mu.Lock()
	t.s.lane(laneID{t.agent, RoundID(ctx)}).thinking += chunk
	t.s.mu.Unlock()
}

// Step 落下一步推理：先冲刷该 agent 的待发增量（保序），再落这一步的消息并广播——这一步的
// 增量已经发完，前端收到它即可把活动气泡里这一步的内容换成落了库的这一条。这一步既没写正文
// 也没有思考时不落：它的工具照样带着步标识，时间线上按步归组，只是这一步前面没有文字。
func (t agentTap) Step(ctx context.Context, step runtime.Step) {
	if t.s.conversationID == "" || (step.Text == "" && step.Thinking == "") {
		return
	}
	fields := map[string]any{
		"kind":     "step",
		"step_id":  step.ID,
		"thinking": textx.TruncateRunes(step.Thinking, maxSummaryRunes, "…（截断）"),
	}
	t.publishSettled(ctx, "step", step.Text, fields)
}

// Done 结束当前一轮：先冲刷该 agent 的待发增量（保序），再落终态消息并广播。终稿为空时仍落
// 一条终态——终态帧是前端清空气泡的信号，不可省。思考原文与用量随 metadata 携带（前端终态
// 卡以折叠区呈现思考、以 chip 呈现 token/耗时），正文以消息内容呈现。
func (t agentTap) Done(ctx context.Context, round Round) {
	if t.s.conversationID == "" {
		return
	}
	fields := map[string]any{
		"kind":       "reasoning",
		"thinking":   textx.TruncateRunes(round.Thinking, maxSummaryRunes, "…（截断）"),
		"in_tokens":  round.InTokens,
		"out_tokens": round.OutTokens,
		"latency_ms": round.LatencyMs,
	}
	if round.Suspended {
		fields["suspended"] = true
	} else if round.OutputCheck != "" {
		fields["output_check"] = round.OutputCheck
	}
	if round.Subject != nil {
		fields["subject"] = round.Subject
	}
	if round.ReplyTo > 0 {
		fields["reply_to"] = round.ReplyTo
	}
	if len(round.Mentions) > 0 {
		fields["mentions"] = round.Mentions
	}
	t.publishSettled(ctx, "reasoning", round.Summary, fields)
}

// publishSettled 落一条落定的消息（一步或一轮的终稿）并广播：先冲刷该 agent 的待发增量，整个
// 过程排在发布序列里（见 publishMu）——正在发出的那批增量一定先于它到达。ctx 是这一轮运行的
// ctx，只从它取轮次标识；落库与广播用自己的时限，不沿用流的生命周期：流关闭之后才落定的照样
// 落库（终态帧是前端清空气泡的信号），库卡住时也不把这一轮的 agent 一直挂住。
func (t agentTap) publishSettled(ctx context.Context, what, content string, fields map[string]any) {
	fields["agent_name"] = t.agent
	if id := RoundID(ctx); id != "" {
		fields["round_id"] = id
	}
	meta, err := json.Marshal(fields)
	if err != nil {
		t.s.logger.Warn().Err(err).Str("agent", t.agent).Str("what", what).Msg("时间线元数据序列化失败")
		return
	}

	t.s.publishMu.Lock()
	defer t.s.publishMu.Unlock()
	t.s.mu.Lock()
	id := laneID{t.agent, RoundID(ctx)}
	buf := t.s.pending[id]
	if buf != nil {
		delete(t.s.pending, id)
		t.s.order = slices.DeleteFunc(t.s.order, func(k laneID) bool { return k == id })
	}
	t.s.mu.Unlock()
	if buf != nil {
		t.s.publishLane(id, buf)
	}

	writeCtx, cancel := context.WithTimeout(context.Background(), finalWriteTimeout)
	defer cancel()
	msg, err := t.s.writer.AppendMessage(writeCtx, t.s.conversationID,
		conversation.RoleAssistant, conversation.KindEvent, textx.TruncateRunes(content, maxSummaryRunes, "…（截断）"), meta)
	if err != nil {
		t.s.logger.Warn().Err(err).Str("agent", t.agent).Str("what", what).Msg("时间线消息落库失败（气泡清理将延迟到重连）")
		return
	}
	if err := t.s.pub.PublishMessage(writeCtx, t.s.conversationID, msg); err != nil {
		t.s.logger.Warn().Err(err).Str("agent", t.agent).Str("what", what).Msg("时间线消息广播失败（重连补历史可见）")
	}
}

// 确认接口满足关系（编译期断言）。
var _ Tap = agentTap{}
