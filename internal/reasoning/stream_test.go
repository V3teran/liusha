package reasoning

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/V3teran/liusha/internal/conversation"
	"github.com/V3teran/liusha/internal/convstream"
	"github.com/V3teran/liusha/internal/framework/runtime"
)

// fakePub 记录全部广播调用（增量帧与终态帧），供断言合批与保序。
type fakePub struct {
	mu     sync.Mutex
	deltas []struct {
		agent, round, channel, text string
	}
	msgs     []any
	payloads [][]byte
}

func (f *fakePub) PublishDelta(_ context.Context, _, agent, round, channel, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deltas = append(f.deltas, struct{ agent, round, channel, text string }{agent, round, channel, text})
	return nil
}

// publishedDeltas 是到目前为止发出的增量帧。
func (f *fakePub) publishedDeltas() []struct{ agent, round, channel, text string } {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.deltas)
}

func (f *fakePub) Publish(_ context.Context, _ string, payload []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.payloads = append(f.payloads, payload)
	return nil
}

func (f *fakePub) PublishMessage(_ context.Context, _ string, msg any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, msg)
	return nil
}

// fakeWriter 记录终态落库调用。
type fakeWriter struct {
	mu       sync.Mutex
	appended []conversation.Message
	metas    []json.RawMessage
}

func (f *fakeWriter) AppendMessage(_ context.Context, _ string, role conversation.Role, kind conversation.Kind, content string, meta json.RawMessage) (conversation.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.appended = append(f.appended, conversation.Message{Role: role, Kind: kind, Content: content})
	f.metas = append(f.metas, meta)
	return conversation.Message{Seq: 1, Role: role, Kind: kind, Content: content, Metadata: meta}, nil
}

func newTestStream(conversationID string) (*Stream, *fakePub, *fakeWriter) {
	pub, w := &fakePub{}, &fakeWriter{}
	s := NewStream(pub, w, conversationID, zerolog.Nop())
	return s, pub, w
}

// 合批：同 agent 窗口内的增量合并成一帧；不同 agent 各一帧且保首现序。
func TestStream_FlushCoalescesPerAgent(t *testing.T) {
	s, pub, _ := newTestStream("c1")
	exec := s.TapFor("executor")
	planner := s.TapFor("planner")

	exec.TextDelta(t.Context(), "探")
	exec.TextDelta(t.Context(), "测目标")
	planner.TextDelta(t.Context(), "规划中")

	s.flush()

	if len(pub.deltas) != 2 {
		t.Fatalf("应按 agent 合批为 2 帧, got %d: %+v", len(pub.deltas), pub.deltas)
	}
	if pub.deltas[0].agent != "executor" || pub.deltas[0].text != "探测目标" {
		t.Fatalf("executor 帧 = %+v", pub.deltas[0])
	}
	if pub.deltas[1].agent != "planner" || pub.deltas[1].text != "规划中" {
		t.Fatalf("planner 帧 = %+v", pub.deltas[1])
	}
	s.Close()
}

// 合批窗口（出厂 150 毫秒）：窗口之内增量攒着不发——不逐 token 发；窗口一到，同 agent 的增量
// 合并成帧发出（思考一帧、正文一帧）；没有新增量的窗口不发空帧。
func TestStream_DeltasGoOutAtTheEndOfEachFlushWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, pub, _ := newTestStream("c1")
		tap := s.TapFor("executor")
		tap.ThinkingDelta(context.Background(), "想") //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		tap.TextDelta(context.Background(), "探")     //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		synctest.Sleep(flushInterval - time.Millisecond)
		assert.Empty(t, pub.publishedDeltas(), "窗口之内不逐 token 发")

		tap.TextDelta(context.Background(), "测") //nolint:usetesting // 气泡内的上下文必须诞生于气泡内：t.Context() 的取消发生在气泡外
		synctest.Sleep(time.Millisecond)
		frames := pub.publishedDeltas()
		require.Len(t, frames, 2, "窗口一到就发")
		assert.Equal(t, convstream.ChannelThinking, frames[0].channel)
		assert.Equal(t, "想", frames[0].text)
		assert.Equal(t, convstream.ChannelText, frames[1].channel)
		assert.Equal(t, "探测", frames[1].text, "窗口内同通道的增量合并成一帧")

		synctest.Sleep(10 * flushInterval)
		assert.Len(t, pub.publishedDeltas(), 2, "没有新增量就不发空帧")
		s.Close()
	})
}

func TestRoundCarriesOnlyRecordedOutputCheck(t *testing.T) {
	s, _, w := newTestStream("c1")
	defer s.Close()
	tap := s.TapFor("member")
	for i, check := range []runtime.OutputCheckResult{runtime.OutputPassed, runtime.OutputFailed, ""} {
		tap.Done(t.Context(), RoundOf(&runtime.ReActResult{FinalAnswer: "说明", OutputCheck: check}))
		var fields map[string]any
		if err := json.Unmarshal(w.metas[i], &fields); err != nil {
			t.Fatal(err)
		}
		got, ok := fields["output_check"].(string)
		if got != string(check) || ok != (check != "") {
			t.Fatalf("检查记录 %q 被写成 %v", check, fields)
		}
	}
}

func TestRoundRecordsSuspensionWithoutImplyingApproval(t *testing.T) {
	s, _, w := newTestStream("c1")
	defer s.Close()
	tap := s.TapFor("member")
	tap.Done(t.Context(), RoundOf(&runtime.ReActResult{Status: runtime.ReActStatusSuspended}))
	var meta map[string]any
	if err := json.Unmarshal(w.metas[0], &meta); err != nil {
		t.Fatal(err)
	}
	if meta["suspended"] != true || meta["output_check"] != nil {
		t.Fatalf("挂起不表示输出已验收: %v", meta)
	}
}

// Done：先冲刷待发增量，再落 kind=event + metadata{kind:reasoning,agent_name}
// 终态消息并广播；之后该 agent 的新增量进入新一轮。
func TestStream_DoneFlushesAndPersists(t *testing.T) {
	s, pub, w := newTestStream("c1")
	tap := s.TapFor("executor")

	tap.TextDelta(t.Context(), "思考片段")
	tap.Done(t.Context(), Round{Summary: "本轮结论", Thinking: "思考终稿", InTokens: 120, OutTokens: 80, LatencyMs: 2500})

	if len(pub.deltas) != 1 || pub.deltas[0].text != "思考片段" {
		t.Fatalf("Done 应先冲刷待发增量, got %+v", pub.deltas)
	}
	if len(w.appended) != 1 {
		t.Fatalf("应落一条终态消息, got %d", len(w.appended))
	}
	m := w.appended[0]
	if m.Role != conversation.RoleAssistant || m.Kind != conversation.KindEvent {
		t.Fatalf("终态消息 role/kind = %s/%s", m.Role, m.Kind)
	}
	var meta struct {
		Kind      string `json:"kind"`
		AgentName string `json:"agent_name"`
		InTokens  int    `json:"in_tokens"`
		OutTokens int    `json:"out_tokens"`
		LatencyMs int64  `json:"latency_ms"`
	}
	if err := json.Unmarshal(w.metas[0], &meta); err != nil {
		t.Fatalf("metadata 解析: %v", err)
	}
	if meta.Kind != "reasoning" || meta.AgentName != "executor" {
		t.Fatalf("metadata = %+v", meta)
	}
	// 用量元信息随终态落库（时间线每步 chip 的数据源）。
	if meta.InTokens != 120 || meta.OutTokens != 80 || meta.LatencyMs != 2500 {
		t.Fatalf("用量元信息 = %+v", meta)
	}
	if len(pub.msgs) != 1 {
		t.Fatalf("终态消息应广播, got %d", len(pub.msgs))
	}
	s.Close()
}

// 无会话（conversationID 空）：全链路 no-op。
func TestStream_DisabledWhenNoConversation(t *testing.T) {
	s, pub, w := newTestStream("")
	tap := s.TapFor("executor")
	tap.TextDelta(t.Context(), "x")
	tap.Done(t.Context(), Round{Summary: "y"})
	s.flush()
	s.Close()
	if len(pub.deltas) != 0 || len(pub.payloads) != 0 || len(w.appended) != 0 {
		t.Fatalf("无会话应 no-op, got deltas=%d payloads=%d appended=%d",
			len(pub.deltas), len(pub.payloads), len(w.appended))
	}
}

// Close：冲刷残留增量后停止。
func TestStream_CloseFlushesPending(t *testing.T) {
	s, pub, _ := newTestStream("c1")
	s.TapFor("monitor").TextDelta(t.Context(), "巡查")
	s.Close()
	if len(pub.deltas) != 1 || pub.deltas[0].text != "巡查" {
		t.Fatalf("Close 应冲刷残留增量, got %+v", pub.deltas)
	}
}

// 终稿超长截断。
func TestStream_SummaryTruncated(t *testing.T) {
	s, _, w := newTestStream("c1")
	long := make([]rune, maxSummaryRunes+100)
	for i := range long {
		long[i] = '字'
	}
	s.TapFor("planner").Done(t.Context(), Round{Summary: string(long)})
	got := []rune(w.appended[0].Content)
	if len(got) > maxSummaryRunes+10 {
		t.Fatalf("终稿应截断, got %d runes", len(got))
	}
	s.Close()
}

// 回归：flush 清空 pending 后，同 agent 下一窗口的增量只允许发布一帧。
func TestStream_FlushDoesNotAmplifyAcrossCycles(t *testing.T) {
	s, pub, _ := newTestStream("c1")
	tap := s.TapFor("monitor")

	tap.TextDelta(t.Context(), "第1周期")
	s.flush()
	tap.TextDelta(t.Context(), "第2周期")
	s.flush()
	tap.TextDelta(t.Context(), "第3周期")
	s.flush()

	if len(pub.deltas) != 3 {
		t.Fatalf("3 个周期应只发布 3 帧, got %d: %+v", len(pub.deltas), pub.deltas)
	}
	s.mu.Lock()
	order := slices.Clone(s.order)
	s.mu.Unlock()
	if len(order) != 0 {
		t.Fatalf("冲刷后不应保留已发布的轮次, got %v", order)
	}
	s.Close()
}

// 双通道：thinking 与 text 分道发布（thinking 先、text 后，与模型产出时序一致）；
// Done 终稿落库 metadata 携带 thinking 原文。
func TestStream_DualChannelThinkingAndText(t *testing.T) {
	s, pub, w := newTestStream("c1")
	tap := s.TapFor("executor")

	tap.ThinkingDelta(t.Context(), "先想")
	tap.ThinkingDelta(t.Context(), "一步")
	tap.TextDelta(t.Context(), "后说")
	s.flush()

	if len(pub.deltas) != 2 {
		t.Fatalf("双通道应发布 2 帧, got %d: %+v", len(pub.deltas), pub.deltas)
	}
	if pub.deltas[0].channel != "thinking" || pub.deltas[0].text != "先想一步" {
		t.Fatalf("thinking 帧 = %+v", pub.deltas[0])
	}
	if pub.deltas[1].channel != "text" || pub.deltas[1].text != "后说" {
		t.Fatalf("text 帧 = %+v", pub.deltas[1])
	}

	tap.Done(t.Context(), Round{Summary: "结论", Thinking: "完整思考"})
	var meta struct {
		Kind      string `json:"kind"`
		AgentName string `json:"agent_name"`
		Thinking  string `json:"thinking"`
	}
	if err := json.Unmarshal(w.metas[len(w.metas)-1], &meta); err != nil {
		t.Fatalf("metadata 解析: %v", err)
	}
	if meta.Kind != "reasoning" || meta.AgentName != "executor" || meta.Thinking != "完整思考" {
		t.Fatalf("metadata = %+v", meta)
	}
	s.Close()
}

// 轮次标识：BeginRound 给 ctx 一个新标识，RoundID 在轮外为空。
func TestBeginRound(t *testing.T) {
	if RoundID(t.Context()) != "" {
		t.Fatal("轮外不应有标识")
	}
	a, b := BeginRound(t.Context()), BeginRound(t.Context())
	if RoundID(a) == "" || RoundID(a) == RoundID(b) {
		t.Fatalf("每一轮一个新标识, a=%q b=%q", RoundID(a), RoundID(b))
	}
	otherKey := &struct{ n int }{}
	if RoundID(context.WithValue(a, otherKey, 0)) != RoundID(a) {
		t.Fatal("标识应沿 ctx 派生下去（工具在派生的 ctx 上执行）")
	}
}

// 终稿带本轮的标识：时间线据它把本轮的工具过程事件归到这条终稿名下——同一 agent 并行
// 多轮时（执行者的几个动作、评估者的几条验证），只凭「同一 agent、上一条终稿之后」分不开。
// 不在任何一轮里（ctx 没经 BeginRound）就不写这个键。
func TestStream_DoneCarriesRoundID(t *testing.T) {
	s, _, w := newTestStream("c1")
	ctx := BeginRound(t.Context())
	s.TapFor("executor").Done(ctx, Round{Summary: "结论"})
	s.TapFor("executor").Done(t.Context(), Round{Summary: "不在轮里"})

	var first, second map[string]any
	if err := json.Unmarshal(w.metas[0], &first); err != nil {
		t.Fatalf("metadata 解析: %v", err)
	}
	if err := json.Unmarshal(w.metas[1], &second); err != nil {
		t.Fatalf("metadata 解析: %v", err)
	}
	if first["round_id"] != RoundID(ctx) {
		t.Fatalf("终稿应带本轮标识, metadata = %v", first)
	}
	if _, ok := second["round_id"]; ok {
		t.Fatalf("不在轮里的终稿不应带标识, metadata = %v", second)
	}
	s.Close()
}

// 终稿带着这一轮结论归属的工作项（执行者的动作、评估者验证的假设）：时间线上读到结论就知道
// 它说的是哪一件事，点一下到图上的那个节点。结论对着整张图的轮（规划、巡查）没有归属，不写这个键。
func TestStream_DoneCarriesSubject(t *testing.T) {
	s, _, w := newTestStream("c1")
	s.TapFor("executor").Done(t.Context(), Round{Summary: "结论",
		Subject: &Subject{Kind: "action", ID: "a1", Title: "核对订单导出与页面统计是否一致"}})
	s.TapFor("planner").Done(t.Context(), Round{Summary: "规划"})

	var first, second map[string]any
	if err := json.Unmarshal(w.metas[0], &first); err != nil {
		t.Fatalf("metadata 解析: %v", err)
	}
	if err := json.Unmarshal(w.metas[1], &second); err != nil {
		t.Fatalf("metadata 解析: %v", err)
	}
	subject, _ := first["subject"].(map[string]any)
	if subject["id"] != "a1" || subject["kind"] != "action" || subject["title"] != "核对订单导出与页面统计是否一致" {
		t.Fatalf("终稿应带归属的工作项, metadata = %v", first)
	}
	if _, ok := second["subject"]; ok {
		t.Fatalf("没有归属的轮不应写这个键, metadata = %v", second)
	}
	s.Close()
}

// ctxWriter 记录终态落库时拿到的 ctx 状态。
type ctxWriter struct {
	fakeWriter
	ctxErr      error
	hasDeadline bool
}

func (w *ctxWriter) AppendMessage(ctx context.Context, id string, role conversation.Role, kind conversation.Kind, content string, meta json.RawMessage) (conversation.Message, error) {
	w.ctxErr = ctx.Err()
	_, w.hasDeadline = ctx.Deadline()
	return w.fakeWriter.AppendMessage(ctx, id, role, kind, content, meta)
}

// 终稿落库用自己的时限：不沿用流的生命周期——流关闭之后才结束的一轮（循环收尾与在途的
// 一轮交错）照样落库；库卡住时也不会把这一轮的 agent 一直挂住。
func TestStream_FinalWriteHasOwnDeadline(t *testing.T) {
	pub, w := &fakePub{}, &ctxWriter{}
	s := NewStream(pub, w, "c1", zerolog.Nop())
	s.Close()

	s.TapFor("executor").Done(t.Context(), Round{Summary: "结论"})

	if w.ctxErr != nil {
		t.Fatalf("终稿落库的 ctx 不应已结束: %v", w.ctxErr)
	}
	if !w.hasDeadline {
		t.Fatal("终稿落库应带时限")
	}
	if len(w.appended) != 1 {
		t.Fatalf("应落一条终态，得 %d", len(w.appended))
	}
}

// gatedPub 的增量广播在 gate 放行前阻塞，记下增量与终态帧的发布先后。
type gatedPub struct {
	fakePub
	entered chan struct{}
	gate    chan struct{}
	seqMu   sync.Mutex
	seq     []string
}

func (p *gatedPub) PublishDelta(ctx context.Context, id, agent, round, channel, text string) error {
	p.entered <- struct{}{}
	<-p.gate
	p.seqMu.Lock()
	p.seq = append(p.seq, "delta")
	p.seqMu.Unlock()
	return p.fakePub.PublishDelta(ctx, id, agent, round, channel, text)
}

func (p *gatedPub) PublishMessage(ctx context.Context, id string, msg any) error {
	p.seqMu.Lock()
	p.seq = append(p.seq, "final")
	p.seqMu.Unlock()
	return p.fakePub.PublishMessage(ctx, id, msg)
}

func (p *gatedPub) published(kind string) bool {
	p.seqMu.Lock()
	defer p.seqMu.Unlock()
	return slices.Contains(p.seq, kind)
}

// 合批冲刷已取走待发增量、尚未发出时这一轮结束：终态帧必须排在这批增量之后。先发终态，
// 前端清掉活动气泡之后，迟到的增量又把这一轮重新显示成活动中。
func TestStream_FinalNeverOvertakesInFlightDeltas(t *testing.T) {
	pub := &gatedPub{entered: make(chan struct{}), gate: make(chan struct{})}
	s := &Stream{
		pub: pub, writer: &fakeWriter{}, conversationID: "c1", logger: zerolog.Nop(),
		pending: map[laneID]*laneBuffer{}, ctx: t.Context(),
	}
	tap := s.TapFor("executor")
	tap.TextDelta(t.Context(), "半句")

	flushed := make(chan struct{})
	go func() { s.flush(); close(flushed) }()
	<-pub.entered // 冲刷已取走增量，阻塞在广播里

	done := make(chan struct{})
	go func() { tap.Done(t.Context(), Round{Summary: "结论"}); close(done) }()
	// 给终态一个抢跑的机会：没有排在增量之后的话，它会在这段时间里发出
	deadline := time.After(200 * time.Millisecond)
	for !pub.published("final") {
		select {
		case <-deadline:
		case <-time.After(time.Millisecond):
			continue
		}
		break
	}
	close(pub.gate)
	<-flushed
	<-done

	if got := strings.Join(pub.seq, ","); got != "delta,final" {
		t.Fatalf("终态帧应在已取走的增量之后发布，得 %s", got)
	}
}

// 一步推理落定时落一条 step 消息：正文是消息内容，带思考、轮次与步标识；落之前先冲刷这个
// agent 的待发增量（保序）。既没写正文也没有思考的一步不落——它的工具照样带步标识。
func TestStream_StepPersistsBeforeItsTools(t *testing.T) {
	s, pub, w := newTestStream("c1")
	ctx := BeginRound(t.Context())
	tap := s.TapFor("executor")
	tap.TextDelta(ctx, "先看两处")
	tap.Step(ctx, runtime.Step{ID: "step-1", Text: "先看两处", Thinking: "要确认入口"})
	tap.Step(ctx, runtime.Step{ID: "step-2"})

	if len(w.appended) != 1 {
		t.Fatalf("应只落一条 step 消息（空的一步不落），got %d", len(w.appended))
	}
	if w.appended[0].Content != "先看两处" {
		t.Fatalf("step 正文应为消息内容, got %q", w.appended[0].Content)
	}
	var meta map[string]any
	if err := json.Unmarshal(w.metas[0], &meta); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{"kind": "step", "agent_name": "executor", "step_id": "step-1", "thinking": "要确认入口", "round_id": RoundID(ctx)} {
		if meta[k] != want {
			t.Fatalf("metadata[%s] = %v, want %v（%v）", k, meta[k], want, meta)
		}
	}
	if len(pub.deltas) != 1 || pub.deltas[0].text != "先看两处" {
		t.Fatalf("落 step 之前应先冲刷这个 agent 的增量, got %v", pub.deltas)
	}
	s.Close()
}

func TestConcurrentRoundsAreSeparate(t *testing.T) {
	s, pub, _ := newTestStream("c")
	tap := s.TapFor("member")
	a, b := BeginRound(t.Context()), BeginRound(t.Context())
	tap.TextDelta(a, "A")
	tap.TextDelta(b, "B")
	tap.Done(b, Round{Summary: "B"})
	s.flush()
	s.Close()
	got := map[string]string{}
	for _, frame := range pub.deltas {
		got[frame.round] += frame.text
	}
	if len(got) != 2 || got[RoundID(a)] != "A" || got[RoundID(b)] != "B" {
		t.Fatalf("不同轮次的输出混合：%v", got)
	}
}
